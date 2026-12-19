package mailbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"
)

type memObj struct {
	data    []byte
	etag    string
	modTime time.Time
}

// MemoryMailbox is an in-memory SyncMailbox implementation for deterministic unit & multi-host E2E testing.
type MemoryMailbox struct {
	mu          sync.RWMutex
	objs        map[string]memObj
	supportsCAS bool
	frozen      bool
	quotaBytes  int64
	usedBytes   int64
	onWake      func(WakeEvent)
}

// NewMemoryMailbox creates a MemoryMailbox. Set supportsCAS=false to test WebDAV non-CAS fallback.
func NewMemoryMailbox(supportsCAS bool) *MemoryMailbox {
	return &MemoryMailbox{
		objs:        make(map[string]memObj),
		supportsCAS: supportsCAS,
	}
}

func (m *MemoryMailbox) SetQuota(bytes int64) {
	m.mu.Lock()
	m.quotaBytes = bytes
	m.mu.Unlock()
}

func (m *MemoryMailbox) SetFrozen(frozen bool) {
	m.mu.Lock()
	m.frozen = frozen
	m.mu.Unlock()
}

func (m *MemoryMailbox) SetOnWake(fn func(WakeEvent)) {
	m.mu.Lock()
	m.onWake = fn
	m.mu.Unlock()
}

func (m *MemoryMailbox) SupportsCAS() bool { return m.supportsCAS }

func (m *MemoryMailbox) LastQuota() QuotaInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return QuotaInfo{UsedBytes: m.usedBytes, QuotaBytes: m.quotaBytes}
}

func cleanKey(k string) string {
	return strings.TrimLeft(strings.TrimSpace(k), "/")
}

func computeETag(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

func (m *MemoryMailbox) List(_ context.Context, prefix string) ([]MailboxObject, error) {
	p := cleanKey(prefix)
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]MailboxObject, 0, len(m.objs))
	for k, v := range m.objs {
		if p == "" || strings.HasPrefix(k, p) {
			out = append(out, MailboxObject{
				Key:     k,
				ETag:    v.etag,
				Size:    int64(len(v.data)),
				ModTime: v.modTime,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m *MemoryMailbox) Get(_ context.Context, key string) ([]byte, string, error) {
	k := cleanKey(key)
	m.mu.RLock()
	defer m.mu.RUnlock()
	obj, ok := m.objs[k]
	if !ok {
		return nil, "", ErrNotFound
	}
	cp := append([]byte(nil), obj.data...)
	return cp, obj.etag, nil
}

func (m *MemoryMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	return m.PutWithOptions(ctx, key, data, "", false, PutOptions{})
}

func (m *MemoryMailbox) PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (string, error) {
	return m.PutWithOptions(ctx, key, data, expectedETag, true, PutOptions{})
}

func (m *MemoryMailbox) PutWithOptions(_ context.Context, key string, data []byte, expectedETag string, checkCAS bool, opts PutOptions) (string, error) {
	k := cleanKey(key)
	m.mu.Lock()
	if m.frozen {
		m.mu.Unlock()
		return "", ErrSpaceFrozen
	}
	existing, exists := m.objs[k]
	if checkCAS && m.supportsCAS {
		if expectedETag == "" {
			if exists {
				m.mu.Unlock()
				return "", ErrPreconditionFailed
			}
		} else {
			if !exists || existing.etag != strings.Trim(expectedETag, `"`) {
				m.mu.Unlock()
				return "", ErrPreconditionFailed
			}
		}
	}
	delta := int64(len(data))
	if exists {
		delta -= int64(len(existing.data))
	}
	isLease := strings.HasPrefix(k, "leases/")
	if !isLease && m.quotaBytes > 0 {
		limit := m.quotaBytes
		if opts.IsCompaction {
			limit = m.quotaBytes * 110 / 100
		}
		if m.usedBytes+delta > limit {
			m.mu.Unlock()
			return "", ErrQuotaExceeded
		}
	}
	etag := computeETag(data)
	cp := append([]byte(nil), data...)
	m.objs[k] = memObj{data: cp, etag: etag, modTime: time.Now().UTC()}
	m.usedBytes += delta
	cb := m.onWake
	m.mu.Unlock()
	if cb != nil {
		cb(WakeEvent{Type: "wake", Key: k, TsMs: time.Now().UnixMilli()})
	}
	return etag, nil
}

func (m *MemoryMailbox) Delete(_ context.Context, key string, expectedETag string) error {
	k := cleanKey(key)
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, exists := m.objs[k]
	if !exists {
		return nil
	}
	if expectedETag != "" && m.supportsCAS && existing.etag != strings.Trim(expectedETag, `"`) {
		return ErrPreconditionFailed
	}
	delete(m.objs, k)
	m.usedBytes -= int64(len(existing.data))
	if m.usedBytes < 0 {
		m.usedBytes = 0
	}
	return nil
}
