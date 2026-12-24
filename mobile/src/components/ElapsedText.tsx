import React, { useEffect, useState } from 'react';
import { Text, type StyleProp, type TextStyle } from 'react-native';

function formatElapsed(startedAt?: string, nowMs = Date.now()): string {
  if (!startedAt) return '00:00';
  const ts = new Date(startedAt).getTime();
  if (!Number.isFinite(ts)) return '00:00';
  const sec = Math.max(0, Math.floor((nowMs - ts) / 1000));
  const m = String(Math.floor(sec / 60)).padStart(2, '0');
  const s = String(sec % 60).padStart(2, '0');
  return `${m}:${s}`;
}

export function ElapsedText({
  startedAt,
  prefix = '',
  style,
  numberOfLines,
  active = true,
}: {
  startedAt?: string;
  prefix?: string;
  style?: StyleProp<TextStyle>;
  numberOfLines?: number;
  active?: boolean;
}) {
  const [nowMs, setNowMs] = useState(() => Date.now());

  useEffect(() => {
    if (!startedAt || !active) return;
    setNowMs(Date.now());
    const t = setInterval(() => setNowMs(Date.now()), 1000);
    return () => clearInterval(t);
  }, [startedAt, active]);

  return (
    <Text style={style} numberOfLines={numberOfLines}>
      {prefix}
      {formatElapsed(startedAt, nowMs)}
    </Text>
  );
}
