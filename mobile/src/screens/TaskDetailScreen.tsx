import React, { useEffect, useState } from 'react';
import {
  BackHandler,
  Image,
  KeyboardAvoidingView,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import { LinearGradient } from 'expo-linear-gradient';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { GlassButton, GlassSurface } from '../components/LiquidGlass';
import { InlineMarkdownText, InlinePreviewImage, MarkdownView } from '../components/MarkdownView';
import { AgentStepTimeline, AgentTerminalView } from '../components/AgentOutputView';
import { usePreview } from '../context/PreviewContext';
import { isHtmlExt, isImageExt, extractExt, formatFileSize } from '../utils/fileRef';
import { pickCompressedScreenshot, type PickedImageAttachment } from '../utils/media';
import { RADIUS, type ThemePalette } from '../theme';
import type { MobileTaskDetail } from '../types';

interface TaskDetailScreenProps {
  theme: ThemePalette;
  task: MobileTaskDetail;
  online: boolean;
  screenText: string;
  loadingScreen: boolean;
  busy: boolean;
  onBack: () => void;
  onLoadScreen: () => void;
  onOpenDispatch: () => void;
  onOpenCheckpoint: () => void;
  onReviewAccept: () => void;
  onReviewRework: (reason: string) => void;
  onCancelTurn: () => void;
  onAbortTask: () => void;
  onWithdrawQueued: () => void;
  onCloseTask: () => void;
  onSendMessage: (text: string, mode: 'steer' | 'queue', image: PickedImageAttachment | null) => Promise<void>;
}

const TASK_STATUS_LABEL: Record<string, string> = {
  needs_me: '待审批',
  review: '待验收',
  running: '执行中',
  queued: '排队中',
  inbox: '待派发',
  done: '已完成',
  failed: '失败',
  cancelled: '已取消',
  shelved: '已搁置',
};

export function TaskDetailScreen({
  theme,
  task,
  online,
  screenText,
  loadingScreen,
  busy,
  onBack,
  onLoadScreen,
  onOpenDispatch,
  onOpenCheckpoint,
  onReviewAccept,
  onReviewRework,
  onCancelTurn,
  onAbortTask,
  onWithdrawQueued,
  onCloseTask,
  onSendMessage,
}: TaskDetailScreenProps) {
  const [termOpen, setTermOpen] = useState(false);
  const [input, setInput] = useState('');
  const [sendMode, setSendMode] = useState<'queue' | 'steer'>('queue');
  const [image, setImage] = useState<PickedImageAttachment | null>(null);
  const [reworkOpen, setReworkOpen] = useState(false);
  const [reworkReason, setReworkReason] = useState('');
  const { openFilePreview } = usePreview();

  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      onBack();
      return true;
    });
    return () => sub.remove();
  }, [onBack]);

  const isRunning = task.st === 'running';
  const isQueued = task.st === 'queued';
  const isReview = task.st === 'review';
  const isInbox = task.st === 'inbox';
  const hasCP = Boolean(task.activeCheckpoint && !task.activeCheckpoint.resolvedAt);

  const toggleTerminal = () => {
    Haptics.selectionAsync().catch(() => {});
    const next = !termOpen;
    setTermOpen(next);
    if (next) onLoadScreen();
  };

  const handleSend = async () => {
    if ((!input.trim() && !image) || !online || busy) return;
    const text = input.trim();
    const img = image;
    setInput('');
    setImage(null);
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
    await onSendMessage(text, isRunning ? sendMode : 'steer', img);
  };

  const handlePickImage = async () => {
    try {
      const picked = await pickCompressedScreenshot();
      if (picked) setImage(picked);
    } catch {}
  };

  return (
    <KeyboardAvoidingView
      style={styles.root}
      behavior={Platform.OS === 'ios' ? 'padding' : undefined}
    >
      {/* Floating Liquid Glass Nav */}
      <View style={styles.nav}>
        <Pressable onPress={onBack} hitSlop={10}>
          <GlassSurface theme={theme} strong radius={RADIUS.pill}>
            <View style={styles.backPill}>
              <Ionicons name="chevron-back" size={16} color={theme.text1} />
              <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '600' }}>返回</Text>
            </View>
          </GlassSurface>
        </Pressable>
        <Text style={[styles.navTitle, { color: theme.text1 }]} numberOfLines={1}>
          任务详情
        </Text>
        <View style={{ width: 68 }} />
      </View>

      <ScrollView
        contentContainerStyle={styles.body}
        keyboardShouldPersistTaps="handled"
        showsVerticalScrollIndicator={false}
      >
        <GlassSurface theme={theme} strong radius={RADIUS.lg}>
          <View style={styles.cardInner}>
            <InlineMarkdownText
              theme={theme}
              content={task.title}
              taskId={task.id}
              style={{ ...styles.title, color: theme.text1 }}
            />
            <View style={styles.metaRow}>
              <View style={[styles.chip, { backgroundColor: theme.accentSoft }]}>
                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                  {TASK_STATUS_LABEL[task.st] || task.st}
                </Text>
              </View>
              {task.repo ? (
                <View style={[styles.chip, { backgroundColor: theme.sub }]}>
                  <Ionicons name="git-branch-outline" size={11.5} color={theme.text3} />
                  <Text style={{ color: theme.text2, fontSize: 11.5 }}>{task.repo}</Text>
                </View>
              ) : null}
              {task.bay ? (
                <View style={[styles.chip, { backgroundColor: theme.sub }]}>
                  <Ionicons name="hardware-chip-outline" size={11.5} color={theme.text3} />
                  <Text style={{ color: theme.text2, fontSize: 11.5 }}>
                    {task.bay}
                    {task.model ? ` · ${task.model}` : ''}
                  </Text>
                </View>
              ) : null}
            </View>

            {task.description ? (
              <View style={{ marginTop: 2 }}>
                <MarkdownView theme={theme} content={task.description} taskId={task.id} />
              </View>
            ) : null}

            <View style={styles.actions}>
              {hasCP && (
                <GlassButton
                  theme={theme}
                  variant="warn"
                  size="sm"
                  icon="hand-left-outline"
                  label="立即审批检查点"
                  disabled={!online || busy}
                  onPress={onOpenCheckpoint}
                />
              )}
              {(isInbox || task.st === 'failed') && (
                <GlassButton
                  theme={theme}
                  variant="primary"
                  size="sm"
                  icon="paper-plane-outline"
                  label="派发给智能体"
                  disabled={!online || busy}
                  onPress={onOpenDispatch}
                />
              )}
              {isReview && (
                <>
                  <GlassButton
                    theme={theme}
                    variant="success"
                    size="sm"
                    icon="checkmark-circle-outline"
                    label="验收通过"
                    disabled={!online || busy}
                    onPress={onReviewAccept}
                  />
                  <GlassButton
                    theme={theme}
                    variant="warn"
                    size="sm"
                    icon="refresh-outline"
                    label="打回返工"
                    disabled={!online || busy}
                    onPress={() => setReworkOpen(v => !v)}
                  />
                </>
              )}
              {isRunning && (
                <>
                  <GlassButton
                    theme={theme}
                    variant="warn"
                    size="sm"
                    icon="pause-circle-outline"
                    label="停止本轮"
                    disabled={!online || busy}
                    onPress={onCancelTurn}
                  />
                  <GlassButton
                    theme={theme}
                    variant="danger"
                    size="sm"
                    icon="stop-circle-outline"
                    label="彻底中止"
                    disabled={!online || busy}
                    onPress={onAbortTask}
                  />
                </>
              )}
              {isQueued && (
                <GlassButton
                  theme={theme}
                  variant="glass"
                  size="sm"
                  label="撤回排队"
                  disabled={!online || busy}
                  onPress={onWithdrawQueued}
                />
              )}
              {task.st !== 'done' && !isRunning && (
                <GlassButton
                  theme={theme}
                  variant="glass"
                  size="sm"
                  icon="checkmark-done-outline"
                  label="标记完成"
                  disabled={!online || busy}
                  onPress={onCloseTask}
                />
              )}
            </View>

            {reworkOpen && (
              <View style={styles.reworkBox}>
                <TextInput
                  style={[styles.reworkInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                  value={reworkReason}
                  onChangeText={setReworkReason}
                  placeholder="输入返工修改意见"
                  placeholderTextColor={theme.text3}
                />
                <GlassButton
                  theme={theme}
                  variant="warn"
                  size="sm"
                  label="确认返工"
                  onPress={() => {
                    if (!reworkReason.trim()) return;
                    onReviewRework(reworkReason.trim());
                    setReworkReason('');
                    setReworkOpen(false);
                  }}
                />
              </View>
            )}
          </View>
        </GlassSurface>

        {(task.summary || task.verifyResult || task.caveats || task.latestProgress) ? (
          <GlassSurface theme={theme} radius={RADIUS.lg}>
            <View style={styles.cardInner}>
              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                <Ionicons name="sparkles-outline" size={14} color={theme.accent} />
                <Text style={[styles.secLbl, { color: theme.text3 }]}>
                  {task.summary ? '交付摘要' : '最新进展'}
                </Text>
              </View>
              {task.summary ? (
                <MarkdownView theme={theme} content={task.summary} taskId={task.id} />
              ) : task.latestProgress ? (
                <MarkdownView theme={theme} content={task.latestProgress} taskId={task.id} />
              ) : null}
              {task.verifyResult ? (
                <View style={[styles.subSec, { borderTopColor: theme.border }]}>
                  <Text style={[styles.subSecLbl, { color: theme.ok }]}>验证结果</Text>
                  <MarkdownView theme={theme} content={task.verifyResult} compact taskId={task.id} />
                </View>
              ) : null}
              {task.caveats ? (
                <View style={[styles.subSec, { borderTopColor: theme.border }]}>
                  <Text style={[styles.subSecLbl, { color: theme.warn }]}>注意事项</Text>
                  <MarkdownView theme={theme} content={task.caveats} compact taskId={task.id} />
                </View>
              ) : null}
            </View>
          </GlassSurface>
        ) : null}

        {((task.attachments && task.attachments.length > 0) || (task.sourceMedia && task.sourceMedia.length > 0)) ? (
          <GlassSurface theme={theme} radius={RADIUS.lg}>
            <View style={styles.cardInner}>
              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                <Ionicons name="attach-outline" size={15} color={theme.accent} />
                <Text style={[styles.secLbl, { color: theme.text3 }]}>
                  附件与图片（{(task.attachments?.length || 0) + (task.sourceMedia?.length || 0)}）
                </Text>
              </View>
              <View style={{ gap: 8 }}>
                {(task.attachments || []).map((att, idx) => {
                  const ext = extractExt(att.path || att.name);
                  const isImg = isImageExt(ext) || Boolean(att.mimeType?.startsWith('image/'));
                  const isHtml = isHtmlExt(ext);
                  if (isImg) {
                    return (
                      <InlinePreviewImage
                        key={att.id || `att_${idx}`}
                        theme={theme}
                        target={att.path}
                        alt={att.name}
                        taskId={task.id}
                        compact
                      />
                    );
                  }
                  return (
                    <Pressable
                      key={att.id || `att_${idx}`}
                      onPress={() => openFilePreview(att.path, { title: att.name, taskId: task.id })}
                      style={[
                        styles.fileRow,
                        {
                          backgroundColor: isHtml ? theme.okSoft : theme.sub,
                          borderColor: theme.border,
                        },
                      ]}
                    >
                      <Ionicons
                        name={isHtml ? 'globe-outline' : 'document-text-outline'}
                        size={16}
                        color={isHtml ? theme.ok : theme.accent}
                      />
                      <View style={{ flex: 1 }}>
                        <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }} numberOfLines={1}>
                          {att.name}
                        </Text>
                        {att.size ? (
                          <Text style={{ color: theme.text3, fontSize: 11 }}>{formatFileSize(att.size)}</Text>
                        ) : null}
                      </View>
                      <Text style={{ color: isHtml ? theme.ok : theme.accent, fontSize: 12, fontWeight: '600' }}>
                        {isHtml ? '网页预览' : '预览'}
                      </Text>
                    </Pressable>
                  );
                })}
                {(task.sourceMedia || []).map((sm, idx) => {
                  const ext = extractExt(sm.localPath || sm.name || '');
                  const isImg =
                    sm.kind === 'image' ||
                    isImageExt(ext) ||
                    Boolean(sm.mimeType?.startsWith('image/'));
                  if (isImg) {
                    const target = sm.localPath || `source-media:${sm.id}`;
                    return (
                      <InlinePreviewImage
                        key={sm.id || `sm_${idx}`}
                        theme={theme}
                        target={target}
                        alt={sm.name || '来源图片'}
                        taskId={task.id}
                        compact
                      />
                    );
                  }
                  const target = sm.localPath || '';
                  if (!target) return null;
                  const isHtml = isHtmlExt(ext);
                  return (
                    <Pressable
                      key={sm.id || `sm_${idx}`}
                      onPress={() => openFilePreview(target, { title: sm.name || '来源文件', taskId: task.id })}
                      style={[styles.fileRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                    >
                      <Ionicons
                        name={isHtml ? 'globe-outline' : 'document-text-outline'}
                        size={16}
                        color={isHtml ? theme.ok : theme.accent}
                      />
                      <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600', flex: 1 }} numberOfLines={1}>
                        {sm.name || target}
                      </Text>
                      <Text style={{ color: isHtml ? theme.ok : theme.accent, fontSize: 12, fontWeight: '600' }}>
                        {isHtml ? '网页预览' : '预览'}
                      </Text>
                    </Pressable>
                  );
                })}
              </View>
            </View>
          </GlassSurface>
        ) : null}

        {task.files && task.files.length > 0 ? (
          <GlassSurface theme={theme} radius={RADIUS.lg}>
            <View style={styles.cardInner}>
              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                <Ionicons name="code-slash-outline" size={15} color={theme.accent} />
                <Text style={[styles.secLbl, { color: theme.text3 }]}>
                  涉及文件（{task.files.length} · 点击预览）
                </Text>
              </View>
              <View style={{ gap: 6 }}>
                {task.files.slice(0, 20).map((f, idx) => {
                  const isHtml = isHtmlExt(extractExt(f.path));
                  return (
                    <Pressable
                      key={`${f.path}_${idx}`}
                      onPress={() => openFilePreview(f.path, { taskId: task.id })}
                      style={[styles.fileRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                    >
                      <Ionicons
                        name={isHtml ? 'globe-outline' : 'document-text-outline'}
                        size={14}
                        color={isHtml ? theme.ok : theme.accent}
                      />
                      <Text style={{ color: theme.text1, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                        {f.path}
                      </Text>
                      {(f.added || f.deleted) ? (
                        <Text style={{ fontSize: 11, fontWeight: '600', color: theme.text3 }}>
                          {f.added ? `+${f.added}` : ''}
                          {f.added && f.deleted ? ' / ' : ''}
                          {f.deleted ? `-${f.deleted}` : ''}
                        </Text>
                      ) : null}
                    </Pressable>
                  );
                })}
              </View>
            </View>
          </GlassSurface>
        ) : null}

        {task.lastError ? (
          <GlassSurface theme={theme} radius={RADIUS.lg} style={{ borderColor: 'rgba(251,113,133,0.4)' }}>
            <View style={styles.cardInner}>
              <MarkdownView theme={theme} content={task.lastError} compact taskId={task.id} />
            </View>
          </GlassSurface>
        ) : null}

        {task.comments && task.comments.length > 0 ? (
          <GlassSurface theme={theme} radius={RADIUS.lg}>
            <View style={styles.cardInner}>
              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                <Ionicons name="chatbubbles-outline" size={14} color={theme.accent} />
                <Text style={[styles.secLbl, { color: theme.text3 }]}>
                  备注与进展记录（{task.comments.length}）
                </Text>
              </View>
              <View style={{ gap: 10 }}>
                {task.comments.slice(-15).map((cm, idx) => (
                  <View
                    key={cm.id || idx}
                    style={[
                      styles.commentItem,
                      idx > 0 && { borderTopColor: theme.border, borderTopWidth: StyleSheet.hairlineWidth, paddingTop: 10 },
                    ]}
                  >
                    <View style={{ flexDirection: 'row', justifyContent: 'space-between', marginBottom: 4 }}>
                      <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '700' }}>
                        {cm.author || '记录'}
                      </Text>
                      {cm.createdAt ? (
                        <Text style={{ color: theme.text3, fontSize: 11 }}>{cm.createdAt}</Text>
                      ) : null}
                    </View>
                    <MarkdownView theme={theme} content={cm.content} compact taskId={task.id} />
                  </View>
                ))}
              </View>
            </View>
          </GlassSurface>
        ) : null}

        <GlassSurface theme={theme} radius={RADIUS.lg}>
          <View style={styles.cardInner}>
            <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
              <Ionicons name="pulse-outline" size={15} color={theme.accent} />
              <Text style={[styles.secLbl, { color: theme.text3 }]}>
                智能体执行输出（{(task.steps || []).length}）
              </Text>
            </View>
            <AgentStepTimeline theme={theme} steps={task.steps || []} taskId={task.id} />
          </View>
        </GlassSurface>

        <GlassSurface theme={theme} radius={RADIUS.lg}>
          <View style={styles.cardInner}>
            <Pressable style={styles.termToggle} onPress={toggleTerminal}>
              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 7 }}>
                <Ionicons name="terminal-outline" size={15} color={theme.text2} />
                <Text style={[styles.secLbl, { color: theme.text2, marginBottom: 0 }]}>实时终端输出</Text>
              </View>
              <Text style={{ color: theme.accent, fontSize: 12.5, fontWeight: '600' }}>
                {termOpen ? '收起 ▲' : '展开查看 ▾'}
              </Text>
            </Pressable>
            {termOpen && (
              <AgentTerminalView
                theme={theme}
                text={screenText || task.liveScreen || ''}
                loading={loadingScreen}
                taskId={task.id}
              />
            )}
          </View>
        </GlassSurface>
      </ScrollView>

      {/* Floating Liquid Glass Composer */}
      <View style={styles.composerWrap}>
        <GlassSurface theme={theme} strong radius={RADIUS.xl}>
          <View style={styles.composer}>
            {image && (
              <View style={styles.imgPreviewRow}>
                <Image source={{ uri: image.uri }} style={styles.imgThumb} />
                <Text style={{ color: theme.text2, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                  {image.name} ({Math.max(1, Math.round((image.dataBase64.length * 3) / 4 / 1024))} KB)
                </Text>
                <Pressable onPress={() => setImage(null)} hitSlop={8}>
                  <Ionicons name="close-circle" size={18} color={theme.err} />
                </Pressable>
              </View>
            )}
            {isRunning && (
              <View style={styles.modeRow}>
                <Pressable
                  style={[
                    styles.modeChip,
                    { backgroundColor: sendMode === 'queue' ? theme.accentSoft : theme.sub },
                  ]}
                  onPress={() => setSendMode('queue')}
                >
                  <Text style={{ color: sendMode === 'queue' ? theme.accent : theme.text3, fontSize: 12, fontWeight: '600' }}>
                    排队等待本轮结束
                  </Text>
                </Pressable>
                <Pressable
                  style={[
                    styles.modeChip,
                    { backgroundColor: sendMode === 'steer' ? theme.warnSoft : theme.sub },
                  ]}
                  onPress={() => setSendMode('steer')}
                >
                  <Text style={{ color: sendMode === 'steer' ? theme.warn : theme.text3, fontSize: 12, fontWeight: '600' }}>
                    立即插话打断
                  </Text>
                </Pressable>
              </View>
            )}
            <View style={styles.inputRow}>
              <Pressable
                style={[styles.iconBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
                disabled={!online || busy}
                onPress={handlePickImage}
              >
                <Ionicons name="image-outline" size={18} color={theme.text2} />
              </Pressable>
              <TextInput
                style={[styles.input, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={input}
                onChangeText={setInput}
                placeholder={isRunning ? '给执行中的智能体发指令…' : '补充要求或继续追问…'}
                placeholderTextColor={theme.text3}
                editable={online && !busy}
                multiline
              />
              <Pressable
                disabled={(!input.trim() && !image) || !online || busy}
                onPress={handleSend}
                style={[
                  styles.sendBtn,
                  { opacity: (input.trim() || image) && online && !busy ? 1 : 0.4 },
                ]}
              >
                <LinearGradient
                  colors={[theme.accent, theme.accent2]}
                  start={{ x: 0, y: 0 }}
                  end={{ x: 1, y: 1 }}
                  style={[StyleSheet.absoluteFill, { borderRadius: 19 }]}
                />
                <Ionicons name="arrow-up" size={19} color={theme.accentFg} />
              </Pressable>
            </View>
          </View>
        </GlassSurface>
      </View>
    </KeyboardAvoidingView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  nav: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 18,
    paddingTop: 10,
    paddingBottom: 10,
  },
  backPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 2,
    paddingHorizontal: 11,
    paddingVertical: 7,
  },
  navTitle: { fontSize: 16.5, fontWeight: '700', letterSpacing: -0.2 },
  body: { paddingHorizontal: 18, paddingTop: 4, paddingBottom: 24, gap: 12 },
  cardInner: { padding: 16, gap: 11 },
  title: { fontSize: 17.5, fontWeight: '700', lineHeight: 24, letterSpacing: -0.3 },
  metaRow: { flexDirection: 'row', gap: 7, flexWrap: 'wrap' },
  chip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
  },
  desc: { fontSize: 14, lineHeight: 21 },
  actions: { flexDirection: 'row', flexWrap: 'wrap', gap: 8, marginTop: 4 },
  reworkBox: { flexDirection: 'row', gap: 8, marginTop: 6, alignItems: 'center' },
  reworkInput: {
    flex: 1,
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    height: 38,
    fontSize: 13.5,
  },
  secLbl: { fontSize: 12.5, fontWeight: '700', letterSpacing: 0.2 },
  subSec: {
    marginTop: 6,
    paddingTop: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
    gap: 6,
  },
  subSecLbl: { fontSize: 12, fontWeight: '700' },
  fileRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 11,
    paddingVertical: 9,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  commentItem: { gap: 2 },
  stepRow: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 9,
    paddingTop: 9,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  stepTag: { paddingHorizontal: 7, paddingVertical: 2.5, borderRadius: 6 },
  stepTitle: { flex: 1, fontSize: 13.5, lineHeight: 19 },
  termToggle: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center' },
  termBox: { borderRadius: RADIUS.md, borderWidth: 1, padding: 12, marginTop: 4 },
  termTxt: {
    fontSize: 11.5,
    lineHeight: 17,
    fontFamily: Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' }),
  },
  composerWrap: {
    paddingHorizontal: 14,
    paddingBottom: Platform.OS === 'ios' ? 20 : 12,
    paddingTop: 4,
  },
  composer: { padding: 12, gap: 9 },
  imgPreviewRow: { flexDirection: 'row', alignItems: 'center', gap: 10 },
  imgThumb: { width: 38, height: 38, borderRadius: 9 },
  modeRow: { flexDirection: 'row', gap: 8 },
  modeChip: { paddingHorizontal: 11, paddingVertical: 5, borderRadius: RADIUS.pill },
  inputRow: { flexDirection: 'row', alignItems: 'flex-end', gap: 8 },
  iconBtn: {
    width: 38,
    height: 38,
    borderRadius: 19,
    borderWidth: 1,
    alignItems: 'center',
    justifyContent: 'center',
  },
  input: {
    flex: 1,
    borderWidth: 1,
    borderRadius: 18,
    paddingHorizontal: 14,
    paddingVertical: 9,
    maxHeight: 100,
    fontSize: 14,
  },
  sendBtn: {
    width: 38,
    height: 38,
    borderRadius: 19,
    alignItems: 'center',
    justifyContent: 'center',
    overflow: 'hidden',
  },
});
