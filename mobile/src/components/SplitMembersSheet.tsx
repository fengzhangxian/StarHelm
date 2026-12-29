import React, { useMemo, useRef, useState } from 'react';
import {
  Alert,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
  useWindowDimensions,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { GlassButton } from './LiquidGlass';
import { fuzzyMatchMemberScore, splitRoleToneColor, type SplitRoleOption } from '../utils/splitHelpers';
import { RADIUS, type ThemePalette } from '../theme';
import type { SplitMemberProfile, TaskMemberOption } from '../types';

type MemberDraftEntry = SplitMemberProfile & { _key: string };

export interface SplitMembersSheetProps {
  theme: ThemePalette;
  initialProfiles: SplitMemberProfile[];
  roleOptions: SplitRoleOption[];
  projectMembers: TaskMemberOption[];
  onSave: (profiles: SplitMemberProfile[]) => Promise<void>;
}

export const SplitMembersSheet = React.memo(function SplitMembersSheet({
  theme,
  initialProfiles,
  roleOptions,
  projectMembers,
  onSave,
}: SplitMembersSheetProps) {
  const { height: winHeight } = useWindowDimensions();
  const listMaxH = Math.max(220, Math.min(420, Math.round(winHeight * 0.44)));
  const scrollRef = useRef<ScrollView | null>(null);
  const keySeqRef = useRef(0);
  const nextKey = () => `mem_${++keySeqRef.current}`;

  const [draft, setDraft] = useState<MemberDraftEntry[]>(() =>
    initialProfiles.map(p => ({
      _key: nextKey(),
      id: String(p.id || ''),
      name: String(p.name || ''),
      roles: Array.isArray(p.roles) ? [...p.roles] : [],
      responsibility: String(p.responsibility || ''),
    })),
  );
  const [search, setSearch] = useState('');
  const [roleFilter, setRoleFilter] = useState<string>('all');
  const [expandedKey, setExpandedKey] = useState<string | null>(null);
  const [incompleteKey, setIncompleteKey] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);

  const qTrim = search.trim();
  const qLow = qTrim.toLowerCase();

  const usedKeys = useMemo(() => {
    const s = new Set<string>();
    draft.forEach(d => {
      const kid = String(d.id || '').trim().toLowerCase();
      const knm = String(d.name || '').trim().toLowerCase();
      if (kid) s.add(kid);
      if (knm) s.add(knm);
    });
    return s;
  }, [draft]);

  const yxByName = useMemo(() => {
    const map = new Map<string, TaskMemberOption>();
    projectMembers.forEach(m => {
      const nm = String(m?.name || '').trim().toLowerCase();
      if (nm && m.id && !map.has(nm)) map.set(nm, m);
    });
    return map;
  }, [projectMembers]);

  const availMembers = useMemo(
    () =>
      projectMembers
        .filter(m => {
          if (!m || (!m.id && !m.name)) return false;
          const mid = String(m.id || '').trim().toLowerCase();
          const mnm = String(m.name || '').trim().toLowerCase();
          if ((mid && usedKeys.has(mid)) || (mnm && usedKeys.has(mnm))) return false;
          if (!qLow) return true;
          return fuzzyMatchMemberScore(qLow, m.name, m.id) > 0;
        })
        .sort((a, b) => (qLow ? fuzzyMatchMemberScore(qLow, b.name, b.id) - fuzzyMatchMemberScore(qLow, a.name, a.id) : 0)),
    [projectMembers, usedKeys, qLow],
  );

  const shownQuick = qLow ? availMembers : availMembers.slice(0, 12);
  const exactAvailHit = Boolean(
    qLow && availMembers.some(m => String(m.name || '').trim().toLowerCase() === qLow),
  );
  const alreadyInDraft = Boolean(qLow && usedKeys.has(qLow));

  const roleCounts = useMemo(() => {
    const counts = new Map<string, number>();
    draft.forEach(d => {
      (d.roles || []).forEach(rk => {
        const k = String(rk || '').toLowerCase();
        counts.set(k, (counts.get(k) || 0) + 1);
      });
    });
    return counts;
  }, [draft]);

  const visibleEntries = useMemo(
    () =>
      draft.filter(mp => {
        if (roleFilter !== 'all' && !(mp.roles || []).some(rk => String(rk).toLowerCase() === roleFilter)) {
          return false;
        }
        if (!qLow) return true;
        return fuzzyMatchMemberScore(qLow, mp.name, mp.responsibility, mp.id) > 0;
      }),
    [draft, roleFilter, qLow],
  );

  const addMemberEntry = (id: string, name: string) => {
    if (draft.length >= 60) {
      Alert.alert('提示', '最多支持 60 条成员分工');
      return;
    }
    Haptics.selectionAsync().catch(() => {});
    const k = nextKey();
    setDraft(prev => [...prev, { _key: k, id, name, roles: [], responsibility: '' }]);
    setSearch('');
    setRoleFilter('all');
    setIncompleteKey(null);
    setExpandedKey(k);
    setTimeout(() => scrollRef.current?.scrollToEnd({ animated: true }), 80);
  };

  const handleQuickTopAdd = () => {
    if (qLow) {
      const existing = draft.find(
        d =>
          String(d.name || '').trim().toLowerCase() === qLow ||
          String(d.id || '').trim().toLowerCase() === qLow,
      );
      if (existing) {
        setSearch('');
        setRoleFilter('all');
        setExpandedKey(existing._key);
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Warning).catch(() => {});
        Alert.alert('提示', `「${existing.name || existing.id}」已在成员分工列表中`);
        return;
      }
      const match = yxByName.get(qLow);
      if (match) {
        addMemberEntry(match.id, match.name);
        return;
      }
    }
    addMemberEntry('', qTrim);
  };

  const handleSave = async () => {
    const noName = draft.find(p => {
      const hasIdentity = Boolean(String(p.name || '').trim() || String(p.id || '').trim());
      const hasRoles = Array.isArray(p.roles) && p.roles.filter(Boolean).length > 0;
      const hasResp = Boolean(String(p.responsibility || '').trim());
      return !hasIdentity && (hasRoles || hasResp);
    });
    if (noName) {
      setIncompleteKey(noName._key);
      setExpandedKey(noName._key);
      setRoleFilter('all');
      setSearch('');
      Alert.alert('信息不完整', '请填写成员姓名');
      return;
    }
    const bad = draft.find(p => {
      const hasIdentity = Boolean(String(p.name || '').trim() || String(p.id || '').trim());
      const hasRoles = Array.isArray(p.roles) && p.roles.filter(Boolean).length > 0;
      const hasResp = Boolean(String(p.responsibility || '').trim());
      return hasIdentity && !hasRoles && !hasResp;
    });
    if (bad) {
      setIncompleteKey(bad._key);
      setExpandedKey(bad._key);
      setRoleFilter('all');
      setSearch('');
      Alert.alert('信息不完整', `请为「${bad.name || bad.id}」勾选负责端或填写职责说明`);
      return;
    }
    const cleaned = draft
      .map(p => ({
        id: String(p.id || '').trim(),
        name: String(p.name || '').trim(),
        roles: Array.isArray(p.roles) ? p.roles.filter(Boolean) : [],
        responsibility: String(p.responsibility || '').trim(),
      }))
      .filter(p => (p.name || p.id) && (p.responsibility || p.roles.length > 0));
    setSaving(true);
    try {
      await onSave(cleaned);
    } finally {
      setSaving(false);
    }
  };

  return (
    <View style={{ gap: 10, paddingBottom: 12, flexShrink: 1 }}>
      {/* Search + Manual Add */}
      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
        <View
          style={[
            styles.searchWrap,
            { flex: 1, backgroundColor: theme.sub, borderColor: theme.border },
          ]}
        >
          <Ionicons name="search-outline" size={14} color={theme.text3} />
          <TextInput
            style={[styles.searchInput, { color: theme.text1 }]}
            value={search}
            onChangeText={setSearch}
            placeholder={(() => {
              if (!projectMembers.length) return '搜索或添加成员…';
              const projCnt = projectMembers.filter(m => m?.role !== '组织成员').length;
              const orgCnt = projectMembers.length - projCnt;
              return orgCnt > 0
                ? `搜索本项目 ${projCnt} 人（含组织共 ${projectMembers.length} 人）…`
                : `搜索 ${projectMembers.length} 位成员添加或筛选…`;
            })()}
            placeholderTextColor={theme.text3}
          />
          {search.length > 0 && (
            <Pressable onPress={() => setSearch('')} hitSlop={6}>
              <Ionicons name="close-circle" size={14} color={theme.text3} />
            </Pressable>
          )}
        </View>
        <Pressable
          onPress={handleQuickTopAdd}
          hitSlop={6}
          style={[styles.addChip, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
        >
          <Ionicons name="add" size={14} color={theme.accent} />
          <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>添加</Text>
        </Pressable>
      </View>

      {/* Quick-Add Yunxiao Members */}
      {(shownQuick.length > 0 || (qTrim.length > 0 && !exactAvailHit && !alreadyInDraft)) && (
        <ScrollView horizontal showsHorizontalScrollIndicator={false}>
          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, paddingVertical: 1 }}>
            {shownQuick.map(m => (
              <Pressable
                key={`add_mem_${m.id || m.name}`}
                onPress={() => addMemberEntry(m.id || '', m.name || m.id)}
                style={[styles.quickChip, { backgroundColor: theme.sub, borderColor: theme.border }]}
              >
                <Ionicons name="add" size={12} color={theme.accent} />
                <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>
                  {m.name || m.id}
                </Text>
              </Pressable>
            ))}
            {!qLow && availMembers.length > 12 && (
              <Text style={{ color: theme.text3, fontSize: 11, paddingHorizontal: 4 }}>
                +{availMembers.length - 12} 人，输入搜索
              </Text>
            )}
            {qTrim.length > 0 && !exactAvailHit && !alreadyInDraft && (
              <Pressable
                onPress={() => addMemberEntry('', qTrim)}
                style={[
                  styles.quickChip,
                  { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                ]}
              >
                <Ionicons name="add" size={12} color={theme.accent} />
                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                  手动添加「{qTrim}」
                </Text>
              </Pressable>
            )}
          </View>
        </ScrollView>
      )}

      {/* Role Filter Bar (>=4 configured members) */}
      {draft.length >= 4 && (
        <ScrollView horizontal showsHorizontalScrollIndicator={false}>
          <View style={{ flexDirection: 'row', gap: 6 }}>
            <Pressable
              onPress={() => setRoleFilter('all')}
              style={[
                styles.filterChip,
                {
                  backgroundColor: roleFilter === 'all' ? theme.accentSoft : theme.sub,
                  borderColor: roleFilter === 'all' ? theme.accent : theme.border,
                },
              ]}
            >
              <Text
                style={{
                  color: roleFilter === 'all' ? theme.accent : theme.text2,
                  fontSize: 11,
                  fontWeight: '600',
                }}
              >
                全部 ({draft.length})
              </Text>
            </Pressable>
            {roleOptions
              .filter(r => (roleCounts.get(r.value) || 0) > 0)
              .map(r => {
                const active = roleFilter === r.value;
                const dotColor = splitRoleToneColor(r.tone, theme.mode);
                return (
                  <Pressable
                    key={`flt_${r.value}`}
                    onPress={() => setRoleFilter(active ? 'all' : r.value)}
                    style={[
                      styles.filterChip,
                      {
                        backgroundColor: active ? `${dotColor}22` : theme.sub,
                        borderColor: active ? dotColor : theme.border,
                      },
                    ]}
                  >
                    <View style={{ width: 5, height: 5, borderRadius: 2.5, backgroundColor: dotColor }} />
                    <Text
                      style={{
                        color: active ? dotColor : theme.text2,
                        fontSize: 11,
                        fontWeight: active ? '700' : '500',
                      }}
                    >
                      {r.label} ({roleCounts.get(r.value)})
                    </Text>
                  </Pressable>
                );
              })}
          </View>
        </ScrollView>
      )}

      {/* Configured Member Accordion Cards */}
      <ScrollView
        ref={scrollRef}
        style={{ maxHeight: listMaxH, flexShrink: 1 }}
        nestedScrollEnabled
        keyboardShouldPersistTaps="handled"
      >
        <View style={{ gap: 8, paddingBottom: 8 }}>
          {visibleEntries.length === 0 ? (
            <Text style={{ color: theme.text3, fontSize: 12.5, paddingVertical: 14, textAlign: 'center' }}>
              {draft.length === 0 ? '暂无成员分工' : '无匹配成员'}
            </Text>
          ) : (
            visibleEntries.map(mp => {
              const rSet = new Set((mp.roles || []).map(x => String(x).toLowerCase()));
              const isExpanded = expandedKey === mp._key || draft.length <= 2;
              const isBound = Boolean(String(mp.id || '').trim());
              const matchYx = !isBound && mp.name ? yxByName.get(mp.name.trim().toLowerCase()) : undefined;
              const isIncomplete = incompleteKey === mp._key;
              const matchedRoleObjs = roleOptions.filter(r => rSet.has(r.value));

              return (
                <View
                  key={mp._key}
                  style={[
                    styles.card,
                    {
                      borderColor: isIncomplete
                        ? theme.warn
                        : isExpanded
                          ? theme.accentBorder
                          : theme.border,
                      backgroundColor: theme.sub,
                    },
                  ]}
                >
                  {!isExpanded ? (
                    <Pressable
                      onPress={() => setExpandedKey(mp._key)}
                      style={{ gap: 5 }}
                    >
                      <View style={styles.summaryTop}>
                        <Text
                          style={{
                            color: theme.text1,
                            fontSize: 13.5,
                            fontWeight: '700',
                            flexShrink: 1,
                            maxWidth: '42%',
                          }}
                          numberOfLines={1}
                        >
                          {mp.name || '未命名成员'}
                        </Text>
                        <View
                          style={[
                            styles.badge,
                            {
                              backgroundColor: isBound ? theme.okSoft : theme.card,
                              borderColor: isBound ? theme.okBorder : theme.border,
                            },
                          ]}
                        >
                          <Text
                            style={{
                              fontSize: 10,
                              fontWeight: '600',
                              color: isBound ? theme.ok : theme.text3,
                            }}
                          >
                            {isBound ? '云效' : '未关联'}
                          </Text>
                        </View>
                        <View style={{ flex: 1, flexDirection: 'row', flexWrap: 'wrap', gap: 4 }}>
                          {matchedRoleObjs.slice(0, 3).map(r => {
                            const c = splitRoleToneColor(r.tone, theme.mode);
                            return (
                              <View
                                key={r.value}
                                style={[
                                  styles.miniRolePill,
                                  { backgroundColor: `${c}1f`, borderColor: `${c}66` },
                                ]}
                              >
                                <View style={{ width: 4, height: 4, borderRadius: 2, backgroundColor: c }} />
                                <Text style={{ color: c, fontSize: 10, fontWeight: '600' }}>
                                  {r.label}
                                </Text>
                              </View>
                            );
                          })}
                        </View>
                        <Ionicons name="chevron-down" size={14} color={theme.text3} />
                      </View>
                      {mp.responsibility ? (
                        <Text style={{ color: theme.text2, fontSize: 12 }} numberOfLines={1}>
                          {mp.responsibility}
                        </Text>
                      ) : null}
                    </Pressable>
                  ) : (
                    <View style={{ gap: 8 }}>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                        <TextInput
                          style={[
                            styles.nameInput,
                            { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                          ]}
                          value={mp.name}
                          onChangeText={v => {
                            setDraft(prev =>
                              prev.map(x =>
                                x._key === mp._key
                                  ? { ...x, id: x.name === v ? x.id : '', name: v }
                                  : x,
                              ),
                            );
                            if (incompleteKey === mp._key && v.trim()) setIncompleteKey(null);
                          }}
                          placeholder="成员姓名"
                          placeholderTextColor={theme.text3}
                          maxLength={32}
                        />
                        {isBound ? (
                          <View
                            style={[
                              styles.badge,
                              { backgroundColor: theme.okSoft, borderColor: theme.okBorder },
                            ]}
                          >
                            <Text style={{ fontSize: 10.5, fontWeight: '600', color: theme.ok }}>云效</Text>
                          </View>
                        ) : matchYx ? (
                          <Pressable
                            onPress={() => {
                              Haptics.selectionAsync().catch(() => {});
                              setDraft(prev =>
                                prev.map(x => (x._key === mp._key ? { ...x, id: matchYx.id } : x)),
                              );
                            }}
                            style={[
                              styles.badge,
                              { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                            ]}
                          >
                            <Text style={{ fontSize: 10.5, fontWeight: '600', color: theme.accent }}>
                              关联云效
                            </Text>
                          </Pressable>
                        ) : (
                          <View
                            style={[
                              styles.badge,
                              { backgroundColor: theme.card, borderColor: theme.border },
                            ]}
                          >
                            <Text style={{ fontSize: 10.5, fontWeight: '500', color: theme.text3 }}>未关联</Text>
                          </View>
                        )}
                        {draft.length > 2 && (
                          <Pressable onPress={() => setExpandedKey(null)} hitSlop={6} style={{ padding: 2 }}>
                            <Ionicons name="chevron-up" size={15} color={theme.text3} />
                          </Pressable>
                        )}
                        <Pressable
                          onPress={() => {
                            const removeNow = () => {
                              setDraft(prev => prev.filter(x => x._key !== mp._key));
                              if (expandedKey === mp._key) setExpandedKey(null);
                              if (incompleteKey === mp._key) setIncompleteKey(null);
                            };
                            if (String(mp.responsibility || '').trim()) {
                              Alert.alert('确认移除成员分工', `确定移除「${mp.name || '该成员'}」的分工配置吗？`, [
                                { text: '取消', style: 'cancel' },
                                { text: '移除', style: 'destructive', onPress: removeNow },
                              ]);
                            } else {
                              removeNow();
                            }
                          }}
                          hitSlop={6}
                          style={{ padding: 2 }}
                        >
                          <Ionicons name="trash-outline" size={15} color={theme.err} />
                        </Pressable>
                      </View>

                      <View style={styles.chipWrap}>
                        {roleOptions.map(r => {
                          const on = rSet.has(r.value);
                          const dotColor = splitRoleToneColor(r.tone, theme.mode);
                          return (
                            <Pressable
                              key={r.value}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                setDraft(prev =>
                                  prev.map(x => {
                                    if (x._key !== mp._key) return x;
                                    const cur = Array.isArray(x.roles) ? [...x.roles] : [];
                                    const pos = cur.indexOf(r.value);
                                    if (pos >= 0) cur.splice(pos, 1);
                                    else cur.push(r.value);
                                    return { ...x, roles: cur };
                                  }),
                                );
                                if (incompleteKey === mp._key) setIncompleteKey(null);
                              }}
                              style={[
                                styles.roleChip,
                                {
                                  backgroundColor: on ? `${dotColor}22` : theme.card,
                                  borderColor: on ? dotColor : theme.border,
                                },
                              ]}
                            >
                              <View style={{ width: 5, height: 5, borderRadius: 2.5, backgroundColor: dotColor }} />
                              <Text
                                style={{
                                  color: on ? dotColor : theme.text2,
                                  fontSize: 11,
                                  fontWeight: on ? '700' : '500',
                                }}
                              >
                                {r.label}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>

                      <TextInput
                        style={[
                          styles.respInput,
                          { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                        ]}
                        multiline
                        value={mp.responsibility}
                        onChangeText={v => {
                          setDraft(prev =>
                            prev.map(x => (x._key === mp._key ? { ...x, responsibility: v } : x)),
                          );
                          if (incompleteKey === mp._key && v.trim()) setIncompleteKey(null);
                        }}
                        placeholder="负责的模块或服务，如：OONA 社区内容、模板发布"
                        placeholderTextColor={theme.text3}
                        maxLength={240}
                      />
                    </View>
                  )}
                </View>
              );
            })
          )}
        </View>
      </ScrollView>

      <GlassButton
        theme={theme}
        variant="primary"
        size="sm"
        label={saving ? '保存中…' : '保存'}
        disabled={saving}
        onPress={() => void handleSave()}
      />
    </View>
  );
});

const styles = StyleSheet.create({
  searchWrap: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    minHeight: 38,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 9,
  },
  searchInput: {
    flex: 1,
    minHeight: 36,
    paddingVertical: 0,
    fontSize: 13,
    lineHeight: 18,
    textAlignVertical: 'center',
    includeFontPadding: false,
  },
  addChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    height: 34,
    paddingHorizontal: 10,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  quickChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 9,
    paddingVertical: 5,
    borderRadius: 999,
    borderWidth: StyleSheet.hairlineWidth,
  },
  filterChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: 999,
    borderWidth: StyleSheet.hairlineWidth,
  },
  card: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 10,
  },
  summaryTop: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  nameInput: {
    flex: 1,
    minHeight: 38,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 10,
    paddingVertical: 0,
    fontSize: 13.5,
    lineHeight: 19,
    fontWeight: '600',
    textAlignVertical: 'center',
    includeFontPadding: false,
  },
  badge: {
    paddingHorizontal: 6,
    paddingVertical: 2,
    borderRadius: 5,
  },
  miniRolePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 5,
    paddingVertical: 2,
    borderRadius: 999,
  },
  chipWrap: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 6,
  },
  roleChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingVertical: 4,
    paddingHorizontal: 8,
    borderRadius: 999,
    borderWidth: StyleSheet.hairlineWidth,
  },
  respInput: {
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 10,
    paddingVertical: 8,
    minHeight: 62,
    maxHeight: 130,
    fontSize: 12.5,
    lineHeight: 18,
    textAlignVertical: 'top',
  },
});
