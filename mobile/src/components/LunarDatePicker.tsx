import React, { useEffect, useMemo, useState } from 'react';
import { Pressable, StyleSheet, Text, View } from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { getCalendarDayMeta } from '../utils/lunar';
import { addDaysLocalDate, formatYmdLocal } from '../utils/taskBuckets';
import { RADIUS, type ThemePalette } from '../theme';

const WEEKDAYS = ['一', '二', '三', '四', '五', '六', '日'] as const;

export type DatePickerTarget = 'start' | 'due';

interface LunarDatePickerProps {
  theme: ThemePalette;
  startYmd: string;
  dueYmd: string;
  enableRange?: boolean;
  initialTarget?: DatePickerTarget;
  onChangeStartYmd?: (ymd: string) => void;
  onChangeDueYmd: (ymd: string) => void;
  onSelectComplete?: (target: DatePickerTarget, ymd: string) => void;
}

function extractYmd(raw?: string): string {
  const m = String(raw || '').trim().match(/^(\d{4}-\d{2}-\d{2})/);
  return m ? m[1] : '';
}

function parseYmdDate(ymd: string): Date | null {
  const m = ymd.match(/^(\d{4})-(\d{2})-(\d{2})$/);
  if (!m) return null;
  return new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]), 12, 0, 0, 0);
}

export const LunarDatePicker = React.memo(function LunarDatePicker({
  theme,
  startYmd: startYmdProp,
  dueYmd: dueYmdProp,
  enableRange = true,
  initialTarget = 'due',
  onChangeStartYmd,
  onChangeDueYmd,
  onSelectComplete,
}: LunarDatePickerProps) {
  const startYmd = extractYmd(startYmdProp);
  const dueYmd = extractYmd(dueYmdProp);

  const [rawActiveTarget, setActiveTarget] = useState<DatePickerTarget>(enableRange ? initialTarget : 'due');
  const activeTarget: DatePickerTarget = enableRange ? rawActiveTarget : 'due';
  const [dpYmMode, setDpYmMode] = useState(false);

  useEffect(() => {
    if (!enableRange) {
      setActiveTarget('due');
    }
  }, [enableRange]);

  const activeYmd = enableRange && activeTarget === 'start' ? startYmd : dueYmd;
  const initialFocus =
    parseYmdDate(activeYmd) ||
    parseYmdDate(dueYmd) ||
    (enableRange ? parseYmdDate(startYmd) : null) ||
    new Date();
  const [dpYear, setDpYear] = useState(() => initialFocus.getFullYear());
  const [dpMonth, setDpMonth] = useState(() => initialFocus.getMonth());

  // Sync displayed month when active date changes externally
  useEffect(() => {
    const focus = parseYmdDate(activeYmd);
    if (focus) {
      setDpYear(focus.getFullYear());
      setDpMonth(focus.getMonth());
    }
  }, [activeYmd]);

  const todayYmd = formatYmdLocal(new Date());

  const cells = useMemo(() => {
    const first = new Date(dpYear, dpMonth, 1);
    const startWd = (first.getDay() + 6) % 7;
    const daysInMonth = new Date(dpYear, dpMonth + 1, 0).getDate();
    const total = startWd + daysInMonth > 35 ? 42 : 35;
    const gridStart = addDaysLocalDate(first, -startWd);
    return Array.from({ length: total }, (_, i) => {
      const d = addDaysLocalDate(gridStart, i);
      const ymd = formatYmdLocal(d);
      return {
        ymd,
        day: d.getDate(),
        inMonth: d.getMonth() === dpMonth,
        meta: getCalendarDayMeta(d, ymd),
      };
    });
  }, [dpYear, dpMonth]);

  const handlePickDay = (ymd: string) => {
    Haptics.selectionAsync().catch(() => {});
    if (enableRange && activeTarget === 'start' && onChangeStartYmd) {
      onChangeStartYmd(ymd);
      if (dueYmd && ymd > dueYmd) {
        onChangeDueYmd(ymd);
      }
      onSelectComplete?.('start', ymd);
      return;
    }
    onChangeDueYmd(ymd);
    if (enableRange && startYmd && ymd < startYmd && onChangeStartYmd) {
      onChangeStartYmd(ymd);
    }
    onSelectComplete?.('due', ymd);
  };

  const focusedYmd = activeYmd || dueYmd || (enableRange ? startYmd : '') || todayYmd;
  const focusedDate = parseYmdDate(focusedYmd) || new Date();
  const focusedMeta = getCalendarDayMeta(focusedDate, focusedYmd);
  const hasRange = Boolean(enableRange && startYmd && dueYmd && startYmd < dueYmd);

  const lunarColorForKind = (kind: string, selected: boolean) => {
    if (selected) return theme.accentFg;
    if (kind === 'holiday') return theme.err;
    if (kind === 'festival') return theme.accent;
    if (kind === 'term') return theme.ok;
    if (kind === 'lunar-month') return theme.warn;
    return theme.text3;
  };

  return (
    <View style={[styles.card, { backgroundColor: theme.sub, borderColor: theme.border }]}>
      {/* Dual Start / Due Range Switcher */}
      {enableRange && onChangeStartYmd && (
        <View style={styles.rangeRow}>
          <Pressable
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setActiveTarget('start');
              setDpYmMode(false);
            }}
            style={[
              styles.rangePill,
              {
                backgroundColor: activeTarget === 'start' ? theme.accentSoft : theme.bg,
                borderColor: activeTarget === 'start' ? theme.accent : theme.border,
              },
            ]}
          >
            <View style={{ flex: 1, minWidth: 0 }}>
              <Text style={{ color: activeTarget === 'start' ? theme.accent : theme.text3, fontSize: 10, fontWeight: '600' }}>
                开始日期
              </Text>
              <Text
                style={{
                  color: startYmd ? (activeTarget === 'start' ? theme.accent : theme.text1) : theme.text3,
                  fontSize: 12,
                  fontWeight: startYmd ? '700' : '500',
                  fontVariant: ['tabular-nums'],
                }}
                numberOfLines={1}
              >
                {startYmd || '点击选择'}
              </Text>
            </View>
            {startYmd ? (
              <Pressable
                accessibilityRole="button"
                accessibilityLabel="清除开始日期"
                hitSlop={8}
                onPress={e => {
                  e.stopPropagation();
                  onChangeStartYmd('');
                }}
              >
                <Ionicons name="close-circle" size={14} color={theme.text3} />
              </Pressable>
            ) : null}
          </Pressable>

          <Ionicons name="arrow-forward" size={12} color={theme.text3} />

          <Pressable
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setActiveTarget('due');
              setDpYmMode(false);
            }}
            style={[
              styles.rangePill,
              {
                backgroundColor: activeTarget === 'due' ? theme.accentSoft : theme.bg,
                borderColor: activeTarget === 'due' ? theme.accent : theme.border,
              },
            ]}
          >
            <View style={{ flex: 1, minWidth: 0 }}>
              <Text style={{ color: activeTarget === 'due' ? theme.accent : theme.text3, fontSize: 10, fontWeight: '600' }}>
                截止日期
              </Text>
              <Text
                style={{
                  color: dueYmd ? (activeTarget === 'due' ? theme.accent : theme.text1) : theme.text3,
                  fontSize: 12,
                  fontWeight: dueYmd ? '700' : '500',
                  fontVariant: ['tabular-nums'],
                }}
                numberOfLines={1}
              >
                {dueYmd || '点击选择'}
              </Text>
            </View>
            {dueYmd ? (
              <Pressable
                accessibilityRole="button"
                accessibilityLabel="清除截止日期"
                hitSlop={8}
                onPress={e => {
                  e.stopPropagation();
                  onChangeDueYmd('');
                }}
              >
                <Ionicons name="close-circle" size={14} color={theme.text3} />
              </Pressable>
            ) : null}
          </Pressable>
        </View>
      )}

      {/* Symmetric Month Header */}
      <View style={styles.hd}>
        <Pressable
          accessibilityRole="button"
          accessibilityLabel={dpYmMode ? '返回日历视图' : '切换年月选择'}
          style={{ flexDirection: 'row', alignItems: 'center', gap: 4 }}
          onPress={() => setDpYmMode(v => !v)}
        >
          <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '700' }}>
            {dpYmMode ? `${dpYear}年` : `${dpYear}年${dpMonth + 1}月`}
          </Text>
          <Ionicons name={dpYmMode ? 'chevron-up' : 'chevron-down'} size={13} color={theme.text3} />
        </Pressable>

        <View style={[styles.navGroup, { backgroundColor: theme.bg, borderColor: theme.border }]}>
          <Pressable
            accessibilityRole="button"
            accessibilityLabel={dpYmMode ? '上一年' : '上个月'}
            style={styles.navBtn}
            hitSlop={6}
            onPress={() => {
              if (dpYmMode) setDpYear(y => y - 1);
              else if (dpMonth === 0) {
                setDpYear(y => y - 1);
                setDpMonth(11);
              } else {
                setDpMonth(m => m - 1);
              }
            }}
          >
            <Ionicons name="chevron-back" size={14} color={theme.text2} />
          </Pressable>
          <Pressable
            accessibilityRole="button"
            accessibilityLabel="回到今天"
            style={styles.todayBtn}
            onPress={() => {
              const now = new Date();
              setDpYear(now.getFullYear());
              setDpMonth(now.getMonth());
              setDpYmMode(false);
              handlePickDay(formatYmdLocal(now));
            }}
          >
            <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>今天</Text>
          </Pressable>
          <Pressable
            accessibilityRole="button"
            accessibilityLabel={dpYmMode ? '下一年' : '下个月'}
            style={styles.navBtn}
            hitSlop={6}
            onPress={() => {
              if (dpYmMode) setDpYear(y => y + 1);
              else if (dpMonth === 11) {
                setDpYear(y => y + 1);
                setDpMonth(0);
              } else {
                setDpMonth(m => m + 1);
              }
            }}
          >
            <Ionicons name="chevron-forward" size={14} color={theme.text2} />
          </Pressable>
        </View>
      </View>

      {dpYmMode ? (
        <View style={styles.monthGrid}>
          {Array.from({ length: 12 }, (_, m) => {
            const active = m === dpMonth;
            return (
              <Pressable
                key={m}
                style={[styles.monthCell, { backgroundColor: active ? theme.accent : theme.bg }]}
                onPress={() => {
                  setDpMonth(m);
                  setDpYmMode(false);
                }}
              >
                <Text
                  style={{
                    color: active ? theme.accentFg : theme.text1,
                    fontSize: 12,
                    fontWeight: active ? '700' : '500',
                  }}
                >
                  {m + 1}月
                </Text>
              </Pressable>
            );
          })}
        </View>
      ) : (
        <>
          <View style={styles.weekRow}>
            {WEEKDAYS.map(w => (
              <Text key={w} style={[styles.weekTxt, { color: theme.text3 }]}>
                {w}
              </Text>
            ))}
          </View>
          <View style={styles.grid}>
            {cells.map(cell => {
              const isStart = Boolean(enableRange && startYmd && cell.ymd === startYmd);
              const isDue = Boolean(dueYmd && cell.ymd === dueYmd);
              const isEndpoint = isStart || isDue;
              const isInRange = Boolean(hasRange && cell.ymd > startYmd && cell.ymd < dueYmd);
              const isToday = cell.ymd === todayYmd;
              const restType = cell.meta.restType;
              const restColor = restType === 'off' ? theme.ok : theme.err;

              return (
                <Pressable
                  key={cell.ymd}
                  style={[
                    styles.cell,
                    isInRange && { backgroundColor: theme.accentSoft, borderRadius: 4 },
                    isEndpoint && { backgroundColor: theme.accent, borderRadius: 8 },
                    !isEndpoint && isToday && { borderWidth: StyleSheet.hairlineWidth, borderColor: theme.accent, borderRadius: 8 },
                  ]}
                  onPress={() => handlePickDay(cell.ymd)}
                >
                  {restType ? (
                    <Text
                      style={[
                        styles.restTag,
                        {
                          color: isEndpoint ? theme.accentFg : restColor,
                          opacity: isEndpoint ? 0.88 : cell.inMonth ? 1 : 0.45,
                        },
                      ]}
                    >
                      {restType === 'off' ? '休' : '班'}
                    </Text>
                  ) : null}
                  <Text
                    style={{
                      color: isEndpoint
                        ? theme.accentFg
                        : cell.inMonth
                          ? isToday
                            ? theme.accent
                            : theme.text1
                          : theme.text3,
                      opacity: cell.inMonth || isEndpoint ? 1 : 0.38,
                      fontSize: 12.5,
                      fontWeight: isEndpoint || isToday ? '700' : '500',
                      lineHeight: 15,
                    }}
                  >
                    {cell.day}
                  </Text>
                  {cell.meta.label ? (
                    <Text
                      style={[
                        styles.lunarTxt,
                        {
                          color: lunarColorForKind(cell.meta.kind, isEndpoint),
                          opacity: isEndpoint ? 0.88 : cell.inMonth ? 1 : 0.4,
                          fontWeight:
                            cell.meta.kind === 'holiday' || cell.meta.kind === 'festival'
                              ? '600'
                              : '400',
                        },
                      ]}
                      numberOfLines={1}
                    >
                      {cell.meta.label}
                    </Text>
                  ) : null}
                </Pressable>
              );
            })}
          </View>
        </>
      )}

      {/* Compact Lunar Footer Hint */}
      {focusedMeta.lunarFull || focusedMeta.solarTerm || focusedMeta.restType ? (
        <View style={[styles.lunarFoot, { borderTopColor: theme.border }]}>
          <Text style={{ color: theme.text3, fontSize: 11, flex: 1 }} numberOfLines={1}>
            {focusedYmd}
            {focusedMeta.lunarFull ? ` · 农历${focusedMeta.lunarFull}` : ''}
            {focusedMeta.solarTerm ? ` · ${focusedMeta.solarTerm}` : ''}
          </Text>
          {focusedMeta.restType ? (
            <View
              style={[
                styles.restFootBadge,
                {
                  backgroundColor:
                    focusedMeta.restType === 'off' ? theme.okSoft : theme.errSoft,
                },
              ]}
            >
              <Text
                style={{
                  color: focusedMeta.restType === 'off' ? theme.ok : theme.err,
                  fontSize: 10,
                  fontWeight: '700',
                }}
              >
                {focusedMeta.restType === 'off' ? '法定休假' : '调休上班'}
              </Text>
            </View>
          ) : null}
        </View>
      ) : null}
    </View>
  );
});

const styles = StyleSheet.create({
  card: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    padding: 10,
  },
  rangeRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    marginBottom: 8,
  },
  rangePill: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 9,
    paddingVertical: 6,
    borderRadius: 8,
    borderWidth: StyleSheet.hairlineWidth,
  },
  hd: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    marginBottom: 8,
  },
  navGroup: {
    flexDirection: 'row',
    alignItems: 'center',
    borderRadius: 7,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 2,
  },
  navBtn: {
    paddingHorizontal: 5,
    paddingVertical: 2,
  },
  todayBtn: {
    paddingHorizontal: 7,
    paddingVertical: 2,
  },
  weekRow: {
    flexDirection: 'row',
    marginBottom: 4,
  },
  weekTxt: {
    flex: 1,
    textAlign: 'center',
    fontSize: 11,
    fontWeight: '600',
  },
  grid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
  },
  cell: {
    width: '14.285%',
    height: 44,
    borderRadius: 7,
    alignItems: 'center',
    justifyContent: 'center',
    position: 'relative',
    paddingVertical: 2,
  },
  restTag: {
    position: 'absolute',
    top: 2,
    right: 3,
    fontSize: 8.5,
    fontWeight: '800',
    lineHeight: 10,
  },
  lunarTxt: {
    fontSize: 9.5,
    lineHeight: 11.5,
    marginTop: 1,
    maxWidth: '94%',
    textAlign: 'center',
  },
  monthGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 6,
    marginBottom: 4,
  },
  monthCell: {
    width: '23%',
    height: 30,
    borderRadius: 7,
    alignItems: 'center',
    justifyContent: 'center',
  },
  lunarFoot: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    marginTop: 6,
    paddingTop: 6,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  restFootBadge: {
    paddingHorizontal: 6,
    paddingVertical: 2,
    borderRadius: 5,
  },
});
