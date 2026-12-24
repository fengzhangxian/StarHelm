import React, {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import { BackHandler, StyleSheet, View } from 'react-native';

interface PortalEntry {
  key: string;
  zIndex: number;
  order: number;
  node: React.ReactNode;
  onRequestCloseRef: React.MutableRefObject<(() => void) | undefined>;
}

interface OverlayPortalAPI {
  upsert: (
    key: string,
    zIndex: number,
    node: React.ReactNode,
    onRequestCloseRef: React.MutableRefObject<(() => void) | undefined>,
  ) => void;
  remove: (key: string) => void;
  subscribe: (listener: () => void) => () => void;
  getSortedEntries: () => PortalEntry[];
}

const OverlayPortalCtx = createContext<OverlayPortalAPI | null>(null);

/**
 * In-tree root overlay portal host.
 *
 * Replaces Android React Native Fabric `<Modal>` Dialog windows with pure root-level
 * Views inside the single Activity ReactRootView. Eliminates Fabric Dialog touch-swallowing
 * freezes, Modal A->B swap lockups, and stacked Dialog deadlocks while preserving
 * deterministic z-ordering and hardware Back button interception.
 */
export function OverlayPortalProvider({ children }: { children: React.ReactNode }) {
  const entriesRef = useRef<Map<string, PortalEntry>>(new Map());
  const listenersRef = useRef<Set<() => void>>(new Set());
  const seqRef = useRef(0);

  const notify = useCallback(() => {
    listenersRef.current.forEach(fn => fn());
  }, []);

  const api = useMemo<OverlayPortalAPI>(
    () => ({
      upsert: (key, zIndex, node, onRequestCloseRef) => {
        const prev = entriesRef.current.get(key);
        if (prev && prev.zIndex === zIndex && prev.node === node && prev.onRequestCloseRef === onRequestCloseRef) {
          return;
        }
        const order = prev ? prev.order : ++seqRef.current;
        entriesRef.current.set(key, { key, zIndex, order, node, onRequestCloseRef });
        notify();
      },
      remove: key => {
        if (entriesRef.current.delete(key)) {
          notify();
        }
      },
      subscribe: listener => {
        listenersRef.current.add(listener);
        return () => {
          listenersRef.current.delete(listener);
        };
      },
      getSortedEntries: () =>
        Array.from(entriesRef.current.values()).sort((a, b) =>
          a.zIndex !== b.zIndex ? a.zIndex - b.zIndex : a.order - b.order,
        ),
    }),
    [notify],
  );

  return <OverlayPortalCtx.Provider value={api}>{children}</OverlayPortalCtx.Provider>;
}

export function OverlayPortalHost() {
  const api = useContext(OverlayPortalCtx);
  const [, setVersion] = useState(0);

  useEffect(() => {
    if (!api) return undefined;
    return api.subscribe(() => {
      setVersion(v => v + 1);
    });
  }, [api]);

  const entries = api ? api.getSortedEntries() : [];
  const topKey = entries.length > 0 ? entries[entries.length - 1].key : '';

  // Always keep a fresh BackHandler listener on top of any screen-level BackHandler
  // whenever at least one overlay is visible.
  useEffect(() => {
    if (!api || !topKey) return undefined;
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      const current = api.getSortedEntries();
      if (current.length === 0) return false;
      const top = current[current.length - 1];
      top.onRequestCloseRef.current?.();
      return true;
    });
    return () => sub.remove();
  }, [api, topKey, entries.length]);

  if (entries.length === 0) return null;

  return (
    <View pointerEvents="box-none" style={[StyleSheet.absoluteFill, styles.hostRoot]}>
      {entries.map(entry => (
        <View
          key={entry.key}
          pointerEvents="box-none"
          style={[StyleSheet.absoluteFill, { zIndex: entry.zIndex }]}
        >
          {entry.node}
        </View>
      ))}
    </View>
  );
}

export function OverlayPortal({
  visible,
  zIndex = 100,
  onRequestClose,
  children,
}: {
  visible: boolean;
  zIndex?: number;
  onRequestClose?: () => void;
  children: React.ReactNode;
}) {
  const api = useContext(OverlayPortalCtx);
  const key = useId();
  const closeRef = useRef<(() => void) | undefined>(onRequestClose);
  closeRef.current = onRequestClose;

  useLayoutEffect(() => {
    if (!api) return undefined;
    if (visible) {
      api.upsert(key, zIndex, children, closeRef);
    } else {
      api.remove(key);
    }
    return undefined;
  }, [api, key, visible, zIndex, children]);

  useLayoutEffect(() => {
    if (!api) return undefined;
    return () => {
      api.remove(key);
    };
  }, [api, key]);

  // Fallback when rendered outside OverlayPortalProvider (e.g. standalone unit tests)
  if (!api) {
    if (!visible) return null;
    return (
      <View pointerEvents="box-none" style={[StyleSheet.absoluteFill, { zIndex }]}>
        {children}
      </View>
    );
  }

  return null;
}

const styles = StyleSheet.create({
  hostRoot: {
    zIndex: 1000,
    elevation: 1000,
  },
});
