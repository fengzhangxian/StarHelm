import React, { useEffect, useState } from 'react';
import {
  Pressable,
  ScrollView,
  StyleSheet,
  Switch,
  Text,
  TextInput,
  View,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { BottomSheet } from './BottomSheet';
import type { ThemePalette } from '../theme';
import type { MobileBootstrapData, MobileTaskSummary } from '../types';

export interface DispatchPayload {
  taskIds: string[];
  stationId: string;
  strategy: 'single';
  subAgent?: string;
  model?: string;
  effort?: string;
  repoPath?: string;
  useWorktree?: boolean;
  extraNotes?: string;
}

interface DispatchSheetProps {
  visible: boolean;
  theme: ThemePalette;
  task: MobileTaskSummary | null;
  bootstrap: MobileBootstrapData | null;
  submitting: boolean;
  onClose: () => void;
  onSubmit: (payload: DispatchPayload) => void;
}

const EFFORTS = [
  { id: '', label: '默认' },
  { id: 'low', label: '低' },
  { id: 'medium', label: '中' },
  { id: 'high', label: '高' },
];

export function DispatchSheet({
  visible,
  theme,
  task,
  bootstrap,
  submitting,
  onClose,
  onSubmit,
}: DispatchSheetProps) {
  const stations = bootstrap?.stations || [];
  const repos = bootstrap?.repos || [];

  const [stationId, setStationId] = useState('');
  const [subAgent, setSubAgent] = useState('');
  const [model, setModel] = useState('');
  const [effort, setEffort] = useState('');
  const [repoPath, setRepoPath] = useState('');
  const [useWorktree, setUseWorktree] = useState(true);
  const [extraNotes, setExtraNotes] = useState('');
  const [showAdvanced, setShowAdvanced] = useState(false);

  useEffect(() => {
    if (!visible || !task) return;
    const defSt = task.stationId || stations[0]?.id || '';
    const stObj = stations.find(s => s.id === defSt) || stations[0];
    setStationId(stObj?.id || '');
    setSubAgent(stObj?.subAgents?.find(a => a.default)?.id || '');
    setModel(task.model || stObj?.defaultModel || '');
    setEffort('');
    setRepoPath(task.repoPath || bootstrap?.defaultWorkspace || repos[0]?.path || '');
    setUseWorktree(true);
    setExtraNotes('');
    setShowAdvanced(false);
  }, [visible, task?.id]);

  const curStation = stations.find(s => s.id === stationId);
  const subAgents = curStation?.subAgents || [];
  const curSub = subAgents.find(a => a.id === subAgent) || subAgents.find(a => a.default);
  const models = curSub?.availableModels?.length
    ? curSub.availableModels
    : curStation?.availableModels || [];

  const handleDispatch = () => {
    if (!task || !stationId || submitting) return;
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
    onSubmit({
      taskIds: [task.id],
      stationId,
      strategy: 'single',
      subAgent: subAgent || undefined,
      model: model || undefined,
      effort: effort || undefined,
      repoPath: repoPath || undefined,
      useWorktree,
      extraNotes: extraNotes.trim() || undefined,
    });
  };

  return (
    <BottomSheet visible={visible} title="派发任务" theme={theme} onClose={onClose}>
      <ScrollView showsVerticalScrollIndicator={false} keyboardShouldPersistTaps="handled">
        {task && (
          <Text style={[styles.taskTitle, { color: theme.text1 }]} numberOfLines={2}>
            {task.title}
          </Text>
        )}

        <Text style={[styles.lbl, { color: theme.text3 }]}>执行工位</Text>
        <View style={styles.chipWrap}>
          {stations.map(st => {
            const active = st.id === stationId;
            return (
              <Pressable
                key={st.id}
                style={[
                  styles.chip,
                  {
                    backgroundColor: active ? theme.accent : theme.sub,
                    borderColor: active ? theme.accent : theme.border,
                  },
                ]}
                onPress={() => {
                  setStationId(st.id);
                  setSubAgent(st.subAgents?.find(a => a.default)?.id || '');
                  setModel(st.defaultModel || '');
                }}
              >
                <Text style={{ color: active ? theme.accentFg : theme.text1, fontSize: 13, fontWeight: '600' }}>
                  {st.name}
                </Text>
              </Pressable>
            );
          })}
          {stations.length === 0 && (
            <Text style={{ color: theme.warn, fontSize: 13 }}>桌面端暂无就绪工位</Text>
          )}
        </View>

        <TextInput
          style={[
            styles.input,
            { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
          ]}
          value={extraNotes}
          onChangeText={setExtraNotes}
          placeholder="补充一句指令（可选，如：先跑单测确认范围）"
          placeholderTextColor={theme.text3}
          multiline
        />

        <Pressable style={styles.advToggle} onPress={() => setShowAdvanced(v => !v)}>
          <Text style={{ color: theme.accent, fontSize: 13, fontWeight: '600' }}>
            {showAdvanced ? '收起更多选项 ▲' : '切换子体 / 模型 / 项目 / Worktree ▾'}
          </Text>
        </Pressable>

        {showAdvanced && (
          <View style={styles.advBox}>
            {subAgents.length > 0 && (
              <>
                <Text style={[styles.lbl, { color: theme.text3 }]}>宿主子体</Text>
                <View style={styles.chipWrap}>
                  {subAgents.map(sa => {
                    const active = sa.id === subAgent;
                    return (
                      <Pressable
                        key={sa.id}
                        style={[
                          styles.chip,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accent : theme.border,
                          },
                        ]}
                        onPress={() => {
                          setSubAgent(sa.id);
                          if (sa.defaultModel) setModel(sa.defaultModel);
                        }}
                      >
                        <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                          {sa.name}
                        </Text>
                      </Pressable>
                    );
                  })}
                </View>
              </>
            )}

            {models.length > 0 && (
              <>
                <Text style={[styles.lbl, { color: theme.text3 }]}>模型</Text>
                <View style={styles.chipWrap}>
                  <Pressable
                    style={[
                      styles.chip,
                      {
                        backgroundColor: !model ? theme.accentSoft : theme.sub,
                        borderColor: !model ? theme.accent : theme.border,
                      },
                    ]}
                    onPress={() => setModel('')}
                  >
                    <Text style={{ color: !model ? theme.accent : theme.text2, fontSize: 12 }}>默认</Text>
                  </Pressable>
                  {models.slice(0, 8).map(m => {
                    const active = m === model;
                    return (
                      <Pressable
                        key={m}
                        style={[
                          styles.chip,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accent : theme.border,
                          },
                        ]}
                        onPress={() => setModel(m)}
                      >
                        <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>{m}</Text>
                      </Pressable>
                    );
                  })}
                </View>
              </>
            )}

            <Text style={[styles.lbl, { color: theme.text3 }]}>思考深度</Text>
            <View style={styles.chipWrap}>
              {EFFORTS.map(ef => {
                const active = ef.id === effort;
                return (
                  <Pressable
                    key={ef.id || 'def'}
                    style={[
                      styles.chip,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accent : theme.border,
                      },
                    ]}
                    onPress={() => setEffort(ef.id)}
                  >
                    <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>{ef.label}</Text>
                  </Pressable>
                );
              })}
            </View>

            {repos.length > 0 && (
              <>
                <Text style={[styles.lbl, { color: theme.text3 }]}>目标项目</Text>
                <View style={styles.chipWrap}>
                  {repos.slice(0, 10).map(r => {
                    const active = r.path === repoPath;
                    return (
                      <Pressable
                        key={r.path}
                        style={[
                          styles.chip,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accent : theme.border,
                          },
                        ]}
                        onPress={() => setRepoPath(r.path)}
                      >
                        <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>{r.name}</Text>
                      </Pressable>
                    );
                  })}
                </View>
              </>
            )}

            <View style={styles.swRow}>
              <Text style={{ color: theme.text1, fontSize: 13 }}>启用独立 Worktree 隔离</Text>
              <Switch value={useWorktree} onValueChange={setUseWorktree} />
            </View>
          </View>
        )}

        <Pressable
          style={[
            styles.submitBtn,
            { backgroundColor: stationId && !submitting ? theme.accent : theme.sub },
          ]}
          disabled={!stationId || submitting}
          onPress={handleDispatch}
        >
          <Text style={{ color: stationId && !submitting ? theme.accentFg : theme.text3, fontSize: 15, fontWeight: '600' }}>
            {submitting ? '派发中…' : '开始派发'}
          </Text>
        </Pressable>
      </ScrollView>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  taskTitle: { fontSize: 14, fontWeight: '600', marginBottom: 12, lineHeight: 20 },
  lbl: { fontSize: 12, fontWeight: '600', marginBottom: 6, marginTop: 6 },
  chipWrap: { flexDirection: 'row', flexWrap: 'wrap', gap: 7, marginBottom: 10 },
  chip: { paddingHorizontal: 11, paddingVertical: 6, borderRadius: 8, borderWidth: 1 },
  input: {
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 56,
    fontSize: 13.5,
    marginTop: 4,
  },
  advToggle: { paddingVertical: 10, alignSelf: 'flex-start' },
  advBox: { paddingBottom: 8 },
  swRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    marginTop: 8,
    marginBottom: 6,
  },
  submitBtn: {
    height: 46,
    borderRadius: 12,
    alignItems: 'center',
    justifyContent: 'center',
    marginTop: 10,
    marginBottom: 8,
  },
});
