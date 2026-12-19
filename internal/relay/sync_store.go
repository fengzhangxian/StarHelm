package relay

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

const (
	SyncInitRateLimitPerMin   = 5
	MaxSyncObjectBytes        = 32 * 1024 * 1024 // 32MB per object safety ceiling
	MaxLeaseObjectBytes       = 64 * 1024        // 64KB max size for lease objects
	MaxLeaseTTLSec            = 3600             // 1 hour max lease TTL for quota exemption
	MaxActiveLeasesPerSpace   = 256              // max concurrent quota-exempt lease objects per space
	MaxExemptLeaseTotalBytes  = 2 * 1024 * 1024  // 2MB total quota-exempt lease bytes per space
	DefaultLeaseSweepInterval = 15 * time.Second
	DefaultMetaFlushInterval  = 30 * time.Second
	DefaultSyncWSPingInterval = 30 * time.Second
	DefaultSyncWSPingTimeout  = 10 * time.Second

	RegistrationModeInviteOnly = "invite_only"
	RegistrationModeOpen       = "open"
	RegistrationModeClosed     = "closed"
)

var (
	syncB32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

	errSyncSpaceNotFound      = errors.New("space not found")
	errSyncSpaceExists        = errors.New("space already exists")
	errSyncRegistrationClosed = errors.New("registration is closed")
	errSyncInvalidInvite      = errors.New("invalid or expired invite token")
	errSyncForbidden          = errors.New("forbidden")
	errSyncForbiddenRole      = errors.New("forbidden role")
	errSyncSpaceFrozen        = errors.New("space frozen")
	errSyncPreconditionFailed = errors.New("precondition failed")
	errSyncNotFound           = errors.New("object not found")
	errSyncInvalidGroup       = errors.New("invalid group manifest")
	errSyncEpochRegression    = errors.New("group epoch must strictly increase")
	errSyncInvalidSignature   = errors.New("invalid signature")
)

type syncQuotaError struct {
	usedBytes  int64
	quotaBytes int64
}

func (e *syncQuotaError) Error() string {
	return "quota exceeded"
}

// DeriveSpaceID derives the self-certifying 20-char lowercase base32 spaceId from SpacePubKey.
func DeriveSpaceID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return strings.ToLower(syncB32NoPad.EncodeToString(sum[:]))[:20]
}

type canonicalGroupSignStruct struct {
	ProtocolMajor    int                               `json:"protocolMajor"`
	ProtocolMinor    int                               `json:"protocolMinor"`
	SpaceID          string                            `json:"spaceId"`
	SpacePubKey      string                            `json:"spacePubKey"`
	RecoveryXPub     string                            `json:"recoveryXPub"`
	Epoch            int                               `json:"epoch"`
	AccountID        string                            `json:"accountId,omitempty"`
	Members          []domain.SyncGroupMember          `json:"members"`
	WrappedEpochKeys map[string]domain.WrappedEpochKey `json:"wrappedEpochKeys"`
	SignerHostID     string                            `json:"signerHostId"`
	SignerPubKey     string                            `json:"signerPubKey"`
	SignedAt         string                            `json:"signedAt"`
}

// CanonicalGroupSignPayload returns the canonical JSON signing payload for domain.SyncSpaceGroup
// (all fields in exact SyncSpaceGroup declaration order/JSON tags minus Signature, with SignedAt in UTC RFC3339Nano).
func CanonicalGroupSignPayload(g domain.SyncSpaceGroup) ([]byte, error) {
	return json.Marshal(canonicalGroupSignStruct{
		ProtocolMajor:    g.ProtocolMajor,
		ProtocolMinor:    g.ProtocolMinor,
		SpaceID:          g.SpaceID,
		SpacePubKey:      g.SpacePubKey,
		RecoveryXPub:     g.RecoveryXPub,
		Epoch:            g.Epoch,
		AccountID:        g.AccountID,
		Members:          g.Members,
		WrappedEpochKeys: g.WrappedEpochKeys,
		SignerHostID:     g.SignerHostID,
		SignerPubKey:     g.SignerPubKey,
		SignedAt:         g.SignedAt.UTC().Format(time.RFC3339Nano),
	})
}

// CanonicalSyncRequestURI strips any reverse-proxy subpath prefix before "/v1/sync/spaces/"
// so clients behind subpath proxies (e.g. https://example.com/starhelm-relay/v1/sync/spaces/...)
// compute the exact same signing input as the relay server.
func CanonicalSyncRequestURI(requestURI string) string {
	pathPart := requestURI
	if qIdx := strings.IndexByte(requestURI, '?'); qIdx >= 0 {
		pathPart = requestURI[:qIdx]
	}
	if idx := strings.Index(pathPart, "/v1/sync/spaces/"); idx >= 0 {
		return requestURI[idx:]
	}
	return requestURI
}

// SyncAuthMessage formats the canonical Ed25519 signing message for blind mailbox edge authentication.
func SyncAuthMessage(method, requestURI string, body []byte, tsMs int64, nonce string) []byte {
	return []byte(fmt.Sprintf("starhelm-sync-v1|%s|%s|%s|%d|%s", method, CanonicalSyncRequestURI(requestURI), sha256Hex(body), tsMs, nonce))
}

// SignSyncRequest signs a blind mailbox HTTP/WS request using an Ed25519 private key.
func SignSyncRequest(priv ed25519.PrivateKey, method, requestURI string, body []byte, tsMs int64, nonce string) string {
	sig := ed25519.Sign(priv, SyncAuthMessage(method, requestURI, body, tsMs, nonce))
	return connectproto.EncodeB64(sig)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func isValidSpaceID(id string) bool {
	if len(id) != 20 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= '2' && c <= '7')) {
			return false
		}
	}
	return true
}

func normalizeETag(etag string) string {
	s := strings.TrimSpace(etag)
	s = strings.TrimPrefix(s, "W/")
	s = strings.TrimPrefix(s, "w/")
	s = strings.Trim(s, "\"")
	return strings.TrimSpace(s)
}

func formatQuotedETag(etag string) string {
	clean := normalizeETag(etag)
	if clean == "" {
		return ""
	}
	return `"` + clean + `"`
}

func etagMatchesHeader(headerVal, etag string) bool {
	headerVal = strings.TrimSpace(headerVal)
	if headerVal == "" || etag == "" {
		return false
	}
	if headerVal == "*" {
		return true
	}
	cleanTarget := normalizeETag(etag)
	for _, part := range strings.Split(headerVal, ",") {
		if normalizeETag(part) == cleanTarget {
			return true
		}
	}
	return false
}

// shouldBroadcastSyncWake restricts WebSocket wake fan-out to state-changing objects so
// heartbeat/profile/lease writes never trigger an infinite wake ping-pong storm across devices.
func shouldBroadcastSyncWake(key string) bool {
	if key == "group.json" || key == "mailbox_migrated.json" {
		return true
	}
	if strings.HasPrefix(key, "leases/") || strings.HasSuffix(key, "/profile.enc") || key == "profile.enc" || strings.HasPrefix(key, "blobs/") {
		return false
	}
	if strings.HasPrefix(key, "hosts/") {
		return strings.Contains(key, "/ops/") || strings.Contains(key, "/snapshots/")
	}
	return false
}

func sanitizeObjectKey(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") {
		return "", errors.New("invalid object key")
	}
	trimmed := strings.TrimLeft(raw, "/")
	if trimmed == "" {
		return "", errors.New("empty object key")
	}
	parts := strings.Split(trimmed, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.HasPrefix(p, ".starhelm-tmp-") {
			return "", errors.New("invalid path segment in object key")
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", errors.New("path traversal rejected")
	}
	return cleaned, nil
}

func sanitizePrefix(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") {
		return "", errors.New("invalid prefix")
	}
	trimmed := strings.TrimLeft(raw, "/")
	if trimmed == "" {
		return "", nil
	}
	for _, p := range strings.Split(trimmed, "/") {
		if p == ".." {
			return "", errors.New("path traversal rejected")
		}
	}
	return trimmed, nil
}

// Wire DTOs for Blind Mailbox API.
type SyncSpaceInitRequest struct {
	Group       domain.SyncSpaceGroup `json:"group"`
	InviteToken string                `json:"inviteToken,omitempty"`
}

type SyncSpaceInitResponse struct {
	OK         bool   `json:"ok"`
	SpaceID    string `json:"spaceId"`
	ETag       string `json:"etag"`
	QuotaBytes int64  `json:"quotaBytes"`
}

type SyncObjectInfo struct {
	Key     string    `json:"key"`
	Size    int64     `json:"size"`
	ETag    string    `json:"etag"`
	ModTime time.Time `json:"modTime"`
}

type SyncObjectsListResponse struct {
	Objects    []SyncObjectInfo `json:"objects"`
	UsedBytes  int64            `json:"usedBytes"`
	QuotaBytes int64            `json:"quotaBytes"`
}

type SyncWakeEvent struct {
	Type    string `json:"type"`
	SpaceID string `json:"spaceId"`
	Key     string `json:"key"`
	HostID  string `json:"hostId"`
	TsMs    int64  `json:"tsMs"`
}

// Admin & persistence metadata types.
type SyncInviteToken struct {
	Token         string     `json:"token"`
	Note          string     `json:"note,omitempty"`
	QuotaBytes    int64      `json:"quotaBytes,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	UsedAt        *time.Time `json:"usedAt,omitempty"`
	UsedBySpaceID string     `json:"usedBySpaceId,omitempty"`
	Revoked       bool       `json:"revoked"`
	Status        string     `json:"status,omitempty"` // computed for API output: active | used | expired | revoked
}

type syncAdminStateFile struct {
	RegistrationMode string                     `json:"registrationMode"`
	Invites          map[string]*SyncInviteToken `json:"invites"`
}

type syncSpaceAdminMeta struct {
	SpaceID       string           `json:"spaceId"`
	Remark        string           `json:"remark,omitempty"`
	QuotaBytes    int64            `json:"quotaBytes"`
	Frozen        bool             `json:"frozen"`
	InviteToken   string           `json:"inviteToken,omitempty"`
	CreatedAt     time.Time        `json:"createdAt"`
	LastActiveAt  time.Time        `json:"lastActiveAt"`
	LeaseExpiries map[string]int64 `json:"leaseExpiries,omitempty"` // key -> unix ms expiry
}

type SyncObjectBreakdown struct {
	Ops       int `json:"ops"`
	Snapshots int `json:"snapshots"`
	Blobs     int `json:"blobs"`
	Leases    int `json:"leases"`
	Other     int `json:"other"`
	Total     int `json:"total"`
}

type SyncSpaceAdminSummary struct {
	SpaceID        string              `json:"spaceId"`
	Remark         string              `json:"remark"`
	Epoch          int                 `json:"epoch"`
	MemberCount    int                 `json:"memberCount"`
	DesktopMembers int                 `json:"desktopMembers"`
	MobileMembers  int                 `json:"mobileMembers"`
	OnlineDesktop  int                 `json:"onlineDesktop"`
	OnlineMobile   int                 `json:"onlineMobile"`
	UsedBytes      int64               `json:"usedBytes"`
	QuotaBytes     int64               `json:"quotaBytes"`
	Objects        SyncObjectBreakdown `json:"objects"`
	Frozen         bool                `json:"frozen"`
	CreatedAt      time.Time           `json:"createdAt"`
	LastActiveAt   time.Time           `json:"lastActiveAt"`
	Requests24h    int64               `json:"requests24h"`
}

// SyncSpaceMemberDetail exposes zero-knowledge member metadata and live WS presence.
type SyncSpaceMemberDetail struct {
	HostID  string    `json:"hostId"`
	Role    string    `json:"role"`
	PubKey  string    `json:"pubKey"`
	AddedAt time.Time `json:"addedAt"`
	Online  bool      `json:"online"`
}

// SyncLeaseDetail exposes metadata for an active lease object (never inspects ciphertext).
type SyncLeaseDetail struct {
	Key          string `json:"key"`
	ExpiresAtMs  int64  `json:"expiresAtMs"`
	RemainingSec int64  `json:"remainingSec"`
	SizeBytes    int64  `json:"sizeBytes"`
}

// SyncSpaceAdminDetail provides deep zero-knowledge metadata for one sync space.
type SyncSpaceAdminDetail struct {
	SyncSpaceAdminSummary
	ProtocolMajor   int                     `json:"protocolMajor"`
	ProtocolMinor   int                     `json:"protocolMinor"`
	ProtocolVersion string                  `json:"protocolVersion"`
	AccountID       string                  `json:"accountId,omitempty"`
	InviteToken     string                  `json:"inviteToken,omitempty"`
	Members         []SyncSpaceMemberDetail `json:"members"`
	ActiveLeases    []SyncLeaseDetail       `json:"activeLeases"`
	ObjectBreakdown SyncObjectBreakdown     `json:"objectBreakdown"`
	ObjectsSample   []SyncObjectInfo        `json:"objectsSample"`
}

type hourBucket struct {
	hourUnix int64
	count    int64
}

type rolling24hCounter struct {
	mu      sync.Mutex
	buckets [24]hourBucket
}

func (c *rolling24hCounter) Inc(now time.Time) {
	h := now.Unix() / 3600
	idx := ((h % 24) + 24) % 24
	c.mu.Lock()
	if c.buckets[idx].hourUnix != h {
		c.buckets[idx] = hourBucket{hourUnix: h, count: 1}
	} else {
		c.buckets[idx].count++
	}
	c.mu.Unlock()
}

func (c *rolling24hCounter) Sum(now time.Time) int64 {
	h := now.Unix() / 3600
	var total int64
	c.mu.Lock()
	for _, b := range c.buckets {
		diff := h - b.hourUnix
		if b.hourUnix > 0 && diff >= 0 && diff < 24 {
			total += b.count
		}
	}
	c.mu.Unlock()
	return total
}

type syncObjectMeta struct {
	Key     string
	Size    int64
	ETag    string
	ModTime time.Time
}

func classifyObjectCategory(key string, b *SyncObjectBreakdown, delta int) {
	b.Total += delta
	switch {
	case strings.Contains(key, "/ops/"):
		b.Ops += delta
	case strings.Contains(key, "/snapshots/"):
		b.Snapshots += delta
	case strings.HasPrefix(key, "blobs/"):
		b.Blobs += delta
	case strings.HasPrefix(key, "leases/"):
		b.Leases += delta
	default:
		b.Other += delta
	}
}

type syncWSSubscriber struct {
	pub    ed25519.PublicKey
	pubB64 string
	hostID string
	role   string
	isRoot bool
	ch     chan []byte
	close  func(code websocket.StatusCode, reason string)
}

type syncSpaceEntry struct {
	mu      sync.RWMutex
	spaceID string
	group   domain.SyncSpaceGroup
	meta    syncSpaceAdminMeta
	reqs24h rolling24hCounter

	objectsLoaded bool
	objects       map[string]syncObjectMeta
	usedBytes     int64
	breakdown     SyncObjectBreakdown

	lastActiveUnixNs atomic.Int64
	lastMetaFlushNs  atomic.Int64

	subMu sync.RWMutex
	subs  map[*syncWSSubscriber]struct{}
}

func (e *syncSpaceEntry) touchActivity(now time.Time) {
	ns := now.UTC().UnixNano()
	for {
		prev := e.lastActiveUnixNs.Load()
		if ns <= prev {
			return
		}
		if e.lastActiveUnixNs.CompareAndSwap(prev, ns) {
			return
		}
	}
}

func (e *syncSpaceEntry) effectiveLastActive() time.Time {
	t := e.meta.LastActiveAt
	if ns := e.lastActiveUnixNs.Load(); ns > 0 {
		at := time.Unix(0, ns).UTC()
		if at.After(t) {
			return at
		}
	}
	return t
}

func (e *syncSpaceEntry) syncLastActiveFromAtomicLocked() {
	if ns := e.lastActiveUnixNs.Load(); ns > 0 {
		at := time.Unix(0, ns).UTC()
		if at.After(e.meta.LastActiveAt) {
			e.meta.LastActiveAt = at
		}
	}
}

func (e *syncSpaceEntry) indexPutLocked(meta syncObjectMeta) {
	if !e.objectsLoaded {
		return
	}
	if e.objects == nil {
		e.objects = make(map[string]syncObjectMeta)
	}
	if old, exists := e.objects[meta.Key]; exists {
		e.usedBytes -= old.Size
	} else {
		classifyObjectCategory(meta.Key, &e.breakdown, 1)
	}
	e.objects[meta.Key] = meta
	e.usedBytes += meta.Size
}

func (e *syncSpaceEntry) indexDeleteLocked(key string) {
	if !e.objectsLoaded {
		return
	}
	if old, exists := e.objects[key]; exists {
		e.usedBytes -= old.Size
		classifyObjectCategory(key, &e.breakdown, -1)
		delete(e.objects, key)
	}
}

func (e *syncSpaceEntry) addSubscriber(sub *syncWSSubscriber) {
	e.subMu.Lock()
	if e.subs == nil {
		e.subs = make(map[*syncWSSubscriber]struct{})
	}
	e.subs[sub] = struct{}{}
	e.subMu.Unlock()
}

func (e *syncSpaceEntry) removeSubscriber(sub *syncWSSubscriber) {
	e.subMu.Lock()
	delete(e.subs, sub)
	e.subMu.Unlock()
}

func (e *syncSpaceEntry) broadcast(msg []byte) {
	e.subMu.RLock()
	for sub := range e.subs {
		select {
		case sub.ch <- msg:
		default:
			// drop oldest/slow subscriber wake to avoid blocking PUT
		}
	}
	e.subMu.RUnlock()
}

func (e *syncSpaceEntry) closeRevokedSubscribers(nextGroup domain.SyncSpaceGroup) int {
	e.subMu.Lock()
	var revoked []*syncWSSubscriber
	for sub := range e.subs {
		caller, err := resolveCallerInGroup(nextGroup, sub.pub, sub.pubB64)
		stillAuthorized := err == nil && caller != nil
		if stillAuthorized && !caller.isRoot {
			if caller.hostID != sub.hostID {
				stillAuthorized = false
			} else if caller.member != nil && caller.member.HostID != "" && caller.member.HostID != sub.hostID {
				stillAuthorized = false
			} else {
				sub.role = caller.role
			}
		}
		if !stillAuthorized {
			delete(e.subs, sub)
			revoked = append(revoked, sub)
		}
	}
	e.subMu.Unlock()
	for _, sub := range revoked {
		if sub.close != nil {
			sub.close(websocket.StatusPolicyViolation, "member revoked")
		}
	}
	return len(revoked)
}

func (e *syncSpaceEntry) closeAllSubscribers() {
	e.subMu.Lock()
	subs := make([]*syncWSSubscriber, 0, len(e.subs))
	for sub := range e.subs {
		subs = append(subs, sub)
	}
	e.subs = make(map[*syncWSSubscriber]struct{})
	e.subMu.Unlock()
	for _, sub := range subs {
		if sub.close != nil {
			sub.close(websocket.StatusGoingAway, "space closed")
		}
	}
}

func (e *syncSpaceEntry) onlineCounts() (desktop, mobile int) {
	e.subMu.RLock()
	defer e.subMu.RUnlock()
	deskSet := make(map[string]struct{})
	mobSet := make(map[string]struct{})
	for sub := range e.subs {
		switch sub.role {
		case domain.SyncRoleDesktopAdmin:
			deskSet[sub.hostID] = struct{}{}
		case domain.SyncRoleMobileClient:
			mobSet[sub.hostID] = struct{}{}
		}
	}
	return len(deskSet), len(mobSet)
}

func (e *syncSpaceEntry) onlineHostSet() map[string]struct{} {
	e.subMu.RLock()
	defer e.subMu.RUnlock()
	set := make(map[string]struct{}, len(e.subs))
	for sub := range e.subs {
		if sub.hostID != "" {
			set[sub.hostID] = struct{}{}
		}
		if sub.pubB64 != "" {
			set[sub.pubB64] = struct{}{}
		}
	}
	return set
}

type syncCaller struct {
	pub    ed25519.PublicKey
	pubB64 string
	hostID string
	role   string // desktop_admin | mobile_client | root
	isRoot bool
	member *domain.SyncGroupMember
}

// syncStore implements persistent blind mailbox storage, quota enforcement, CAS, lease TTL sweeping, and admin metadata.
type syncStore struct {
	dataDir       string
	nowFn         func() time.Time
	sweepInterval time.Duration

	mu               sync.RWMutex
	registrationMode string
	invites          map[string]*SyncInviteToken
	spaces           map[string]*syncSpaceEntry

	globalReqs       rolling24hCounter
	globalRateLimits rolling24hCounter
	globalErrors     rolling24hCounter
	diskScanCount    atomic.Int64

	stopOnce sync.Once
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

func newSyncStore(dataDir string, nowFn func() time.Time, sweepInterval time.Duration) (*syncStore, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, nil
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	if sweepInterval <= 0 {
		sweepInterval = DefaultLeaseSweepInterval
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "spaces"), 0o755); err != nil {
		return nil, fmt.Errorf("create spaces dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "admin", "spaces"), 0o755); err != nil {
		return nil, fmt.Errorf("create admin dir: %w", err)
	}
	st := &syncStore{
		dataDir:          dataDir,
		nowFn:            nowFn,
		sweepInterval:    sweepInterval,
		registrationMode: RegistrationModeInviteOnly,
		invites:          make(map[string]*SyncInviteToken),
		spaces:           make(map[string]*syncSpaceEntry),
		stopCh:           make(chan struct{}),
	}
	if err := st.loadFromDisk(); err != nil {
		return nil, err
	}
	st.wg.Add(1)
	go st.leaseSweepLoop()
	return st, nil
}

func (st *syncStore) Close() error {
	if st == nil {
		return nil
	}
	st.stopOnce.Do(func() {
		close(st.stopCh)
	})
	st.wg.Wait()
	st.mu.RLock()
	entries := make([]*syncSpaceEntry, 0, len(st.spaces))
	for _, e := range st.spaces {
		entries = append(entries, e)
	}
	st.mu.RUnlock()
	for _, e := range entries {
		e.mu.Lock()
		if e.lastActiveUnixNs.Load() > e.lastMetaFlushNs.Load() {
			e.syncLastActiveFromAtomicLocked()
			if err := st.saveSpaceMetaLocked(e.meta); err == nil {
				e.lastMetaFlushNs.Store(e.meta.LastActiveAt.UnixNano())
			}
		}
		e.mu.Unlock()
		e.closeAllSubscribers()
	}
	return nil
}

func (st *syncStore) leaseSweepLoop() {
	defer st.wg.Done()
	ticker := time.NewTicker(st.sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-st.stopCh:
			return
		case <-ticker.C:
			st.SweepExpiredLeases()
		}
	}
}

func (st *syncStore) adminStatePath() string {
	return filepath.Join(st.dataDir, "admin", "state.json")
}

func (st *syncStore) spaceAdminMetaPath(spaceID string) string {
	return filepath.Join(st.dataDir, "admin", "spaces", spaceID+".json")
}

func (st *syncStore) spaceDir(spaceID string) string {
	return filepath.Join(st.dataDir, "spaces", spaceID)
}

func (st *syncStore) objectFullPath(spaceID, key string) (string, error) {
	base := st.spaceDir(spaceID)
	full := filepath.Join(base, filepath.FromSlash(key))
	rel, err := filepath.Rel(base, full)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("path escapes space directory")
	}
	return full, nil
}

func atomicWriteFile(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".starhelm-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		// ignore chmod error on filesystems that don't support POSIX modes
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (st *syncStore) saveAdminStateLocked() error {
	raw, err := json.MarshalIndent(syncAdminStateFile{
		RegistrationMode: st.registrationMode,
		Invites:          st.invites,
	}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(st.adminStatePath(), raw, 0o600)
}

func (st *syncStore) saveSpaceMetaLocked(meta syncSpaceAdminMeta) error {
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(st.spaceAdminMetaPath(meta.SpaceID), raw, 0o600)
}

func (st *syncStore) loadFromDisk() error {
	if raw, err := os.ReadFile(st.adminStatePath()); err == nil {
		var sf syncAdminStateFile
		if err := json.Unmarshal(raw, &sf); err == nil {
			if isValidRegistrationMode(sf.RegistrationMode) {
				st.registrationMode = sf.RegistrationMode
			}
			if sf.Invites != nil {
				st.invites = sf.Invites
			}
		}
	}

	dirEntries, err := os.ReadDir(filepath.Join(st.dataDir, "spaces"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, de := range dirEntries {
		if !de.IsDir() {
			continue
		}
		spaceID := de.Name()
		if !isValidSpaceID(spaceID) {
			continue
		}
		groupBytes, err := os.ReadFile(filepath.Join(st.spaceDir(spaceID), "group.json"))
		if err != nil {
			continue
		}
		var grp domain.SyncSpaceGroup
		if err := json.Unmarshal(groupBytes, &grp); err != nil {
			continue
		}
		meta := syncSpaceAdminMeta{
			SpaceID:      spaceID,
			QuotaBytes:   domain.DefaultSyncQuotaBytes,
			CreatedAt:    st.nowFn().UTC(),
			LastActiveAt: st.nowFn().UTC(),
		}
		if rawMeta, err := os.ReadFile(st.spaceAdminMetaPath(spaceID)); err == nil {
			_ = json.Unmarshal(rawMeta, &meta)
			meta.SpaceID = spaceID
			if meta.QuotaBytes <= 0 {
				meta.QuotaBytes = domain.DefaultSyncQuotaBytes
			}
		}
		entry := &syncSpaceEntry{
			spaceID: spaceID,
			group:   grp,
			meta:    meta,
			subs:    make(map[*syncWSSubscriber]struct{}),
		}
		entry.lastActiveUnixNs.Store(meta.LastActiveAt.UnixNano())
		entry.lastMetaFlushNs.Store(meta.LastActiveAt.UnixNano())
		st.spaces[spaceID] = entry
	}
	return nil
}

func isValidRegistrationMode(mode string) bool {
	switch mode {
	case RegistrationModeInviteOnly, RegistrationModeOpen, RegistrationModeClosed:
		return true
	default:
		return false
	}
}

func (st *syncStore) getSpace(spaceID string) *syncSpaceEntry {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.spaces[spaceID]
}

// SweepExpiredLeases removes expired lease files across all spaces without inspecting ciphertext.
func (st *syncStore) SweepExpiredLeases() int {
	if st == nil {
		return 0
	}
	st.mu.RLock()
	entries := make([]*syncSpaceEntry, 0, len(st.spaces))
	for _, e := range st.spaces {
		entries = append(entries, e)
	}
	st.mu.RUnlock()

	nowMs := st.nowFn().UnixMilli()
	removed := 0
	for _, e := range entries {
		e.mu.Lock()
		removed += st.sweepSpaceLeasesLocked(e, nowMs)
		e.mu.Unlock()
	}
	return removed
}

func (st *syncStore) sweepSpaceLeasesLocked(e *syncSpaceEntry, nowMs int64) int {
	if len(e.meta.LeaseExpiries) == 0 {
		return 0
	}
	removed := 0
	dirty := false
	for key, expMs := range e.meta.LeaseExpiries {
		if expMs > 0 && nowMs >= expMs {
			if full, err := st.objectFullPath(e.spaceID, key); err == nil {
				if err := os.Remove(full); err == nil || errors.Is(err, os.ErrNotExist) {
					removed++
				}
			}
			e.indexDeleteLocked(key)
			delete(e.meta.LeaseExpiries, key)
			dirty = true
		}
	}
	if dirty {
		e.syncLastActiveFromAtomicLocked()
		if err := st.saveSpaceMetaLocked(e.meta); err == nil {
			e.lastMetaFlushNs.Store(st.nowFn().UTC().UnixNano())
		}
	}
	return removed
}

func hasExpiredLeasesRLocked(e *syncSpaceEntry, nowMs int64) bool {
	for _, expMs := range e.meta.LeaseExpiries {
		if expMs > 0 && nowMs >= expMs {
			return true
		}
	}
	return false
}

func (st *syncStore) loadSpaceObjectsLocked(e *syncSpaceEntry, nowMs int64) error {
	st.diskScanCount.Add(1)
	st.sweepSpaceLeasesLocked(e, nowMs)

	base := st.spaceDir(e.spaceID)
	objects := make(map[string]syncObjectMeta)
	var totalBytes int64
	var breakdown SyncObjectBreakdown

	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".starhelm-tmp-") {
			return nil
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return nil
		}
		key := filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		h := sha256.New()
		size, copyErr := io.Copy(h, f)
		_ = f.Close()
		if copyErr != nil {
			return copyErr
		}
		totalBytes += size
		classifyObjectCategory(key, &breakdown, 1)
		objects[key] = syncObjectMeta{
			Key:     key,
			Size:    size,
			ETag:    hex.EncodeToString(h.Sum(nil)),
			ModTime: info.ModTime().UTC(),
		}
		return nil
	})
	if err != nil {
		return err
	}
	e.objects = objects
	e.usedBytes = totalBytes
	e.breakdown = breakdown
	e.objectsLoaded = true
	return nil
}

func (st *syncStore) ensureObjectsLoadedLocked(e *syncSpaceEntry, nowMs int64) error {
	if e.objectsLoaded {
		return nil
	}
	return st.loadSpaceObjectsLocked(e, nowMs)
}

// acquireSpaceRLockReady ensures e.objects is lazily loaded and expired leases are swept,
// returning with e.mu.RLock() held on success.
func (st *syncStore) acquireSpaceRLockReady(e *syncSpaceEntry, nowMs int64) error {
	for {
		e.mu.RLock()
		if e.objectsLoaded && !hasExpiredLeasesRLocked(e, nowMs) {
			return nil
		}
		e.mu.RUnlock()

		e.mu.Lock()
		if !e.objectsLoaded {
			if err := st.loadSpaceObjectsLocked(e, nowMs); err != nil {
				e.mu.Unlock()
				return err
			}
		} else if hasExpiredLeasesRLocked(e, nowMs) {
			st.sweepSpaceLeasesLocked(e, nowMs)
		}
		e.mu.Unlock()
	}
}

func (st *syncStore) listSpaceObjects(e *syncSpaceEntry, prefix string, now time.Time) ([]SyncObjectInfo, int64, int64, error) {
	if err := st.acquireSpaceRLockReady(e, now.UnixMilli()); err != nil {
		return nil, 0, 0, err
	}
	objects := make([]SyncObjectInfo, 0, len(e.objects))
	for _, meta := range e.objects {
		if prefix == "" || strings.HasPrefix(meta.Key, prefix) {
			objects = append(objects, SyncObjectInfo{
				Key:     meta.Key,
				Size:    meta.Size,
				ETag:    meta.ETag,
				ModTime: meta.ModTime,
			})
		}
	}
	usedBytes := e.usedBytes
	quotaBytes := e.meta.QuotaBytes
	e.mu.RUnlock()

	if quotaBytes <= 0 {
		quotaBytes = domain.DefaultSyncQuotaBytes
	}
	sort.Slice(objects, func(i, j int) bool {
		return objects[i].Key < objects[j].Key
	})
	return objects, usedBytes, quotaBytes, nil
}

func (st *syncStore) maybeFlushSpaceMetaLocked(e *syncSpaceEntry, now time.Time) {
	lastNs := e.lastMetaFlushNs.Load()
	if lastNs > 0 && now.Sub(time.Unix(0, lastNs)) < DefaultMetaFlushInterval {
		return
	}
	e.syncLastActiveFromAtomicLocked()
	if err := st.saveSpaceMetaLocked(e.meta); err == nil {
		e.lastMetaFlushNs.Store(now.UTC().UnixNano())
	}
}

func (st *syncStore) maybeFlushSpaceMeta(e *syncSpaceEntry, now time.Time) {
	lastNs := e.lastMetaFlushNs.Load()
	if lastNs > 0 && now.Sub(time.Unix(0, lastNs)) < DefaultMetaFlushInterval {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	st.maybeFlushSpaceMetaLocked(e, now)
}

func verifyInitGroup(spaceID string, g domain.SyncSpaceGroup) (ed25519.PublicKey, error) {
	if !isValidSpaceID(spaceID) || g.SpaceID != spaceID {
		return nil, fmt.Errorf("%w: spaceId mismatch", errSyncInvalidGroup)
	}
	if g.Epoch < 1 {
		return nil, fmt.Errorf("%w: epoch must be >= 1", errSyncInvalidGroup)
	}
	pubBytes, err := connectproto.DecodeB64(g.SpacePubKey)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: invalid spacePubKey", errSyncInvalidGroup)
	}
	spacePub := ed25519.PublicKey(pubBytes)
	if DeriveSpaceID(spacePub) != spaceID {
		return nil, fmt.Errorf("%w: spaceId does not match spacePubKey", errSyncInvalidGroup)
	}
	if strings.TrimSpace(g.SignerPubKey) == "" {
		return nil, fmt.Errorf("%w: signerPubKey is required", errSyncInvalidGroup)
	}
	signerBytes, err := connectproto.DecodeB64(g.SignerPubKey)
	if err != nil || !bytes.Equal(signerBytes, spacePub) {
		return nil, fmt.Errorf("%w: signerPubKey must match spacePubKey on init", errSyncInvalidSignature)
	}
	sigBytes, err := connectproto.DecodeB64(g.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return nil, errSyncInvalidSignature
	}
	payload, err := CanonicalGroupSignPayload(g)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errSyncInvalidGroup, err)
	}
	if !ed25519.Verify(spacePub, payload, sigBytes) {
		return nil, errSyncInvalidSignature
	}
	return spacePub, nil
}

func (st *syncStore) InitSpace(spaceID string, req SyncSpaceInitRequest) (SyncSpaceInitResponse, error) {
	if _, err := verifyInitGroup(spaceID, req.Group); err != nil {
		return SyncSpaceInitResponse{}, err
	}
	groupBytes, err := json.Marshal(req.Group)
	if err != nil {
		return SyncSpaceInitResponse{}, err
	}
	etag := sha256Hex(groupBytes)
	now := st.nowFn().UTC()

	st.mu.Lock()
	defer st.mu.Unlock()

	if _, exists := st.spaces[spaceID]; exists {
		return SyncSpaceInitResponse{}, errSyncSpaceExists
	}

	quotaBytes := domain.DefaultSyncQuotaBytes
	var usedInvite *SyncInviteToken
	switch st.registrationMode {
	case RegistrationModeClosed:
		return SyncSpaceInitResponse{}, errSyncRegistrationClosed
	case RegistrationModeInviteOnly:
		tok := strings.TrimSpace(req.InviteToken)
		inv, ok := st.invites[tok]
		if !ok || inv == nil || inv.Revoked || inv.UsedAt != nil || (inv.ExpiresAt != nil && now.After(*inv.ExpiresAt)) {
			return SyncSpaceInitResponse{}, errSyncInvalidInvite
		}
		usedInvite = inv
		if inv.QuotaBytes > 0 {
			quotaBytes = inv.QuotaBytes
		}
	case RegistrationModeOpen:
		// optional invite token quota override if valid? No, open mode uses default quota unless invite provided and valid
		if tok := strings.TrimSpace(req.InviteToken); tok != "" {
			if inv, ok := st.invites[tok]; ok && inv != nil && !inv.Revoked && inv.UsedAt == nil && (inv.ExpiresAt == nil || !now.After(*inv.ExpiresAt)) {
				usedInvite = inv
				if inv.QuotaBytes > 0 {
					quotaBytes = inv.QuotaBytes
				}
			}
		}
	default:
		return SyncSpaceInitResponse{}, errSyncRegistrationClosed
	}

	groupPath, err := st.objectFullPath(spaceID, "group.json")
	if err != nil {
		return SyncSpaceInitResponse{}, err
	}
	if err := atomicWriteFile(groupPath, groupBytes, 0o600); err != nil {
		return SyncSpaceInitResponse{}, err
	}

	meta := syncSpaceAdminMeta{
		SpaceID:      spaceID,
		QuotaBytes:   quotaBytes,
		Frozen:       false,
		CreatedAt:    now,
		LastActiveAt: now,
	}
	if usedInvite != nil {
		usedAt := now
		usedInvite.UsedAt = &usedAt
		usedInvite.UsedBySpaceID = spaceID
		meta.InviteToken = usedInvite.Token
		if err := st.saveAdminStateLocked(); err != nil {
			// roll back group file on metadata failure
			_ = os.RemoveAll(st.spaceDir(spaceID))
			usedInvite.UsedAt = nil
			usedInvite.UsedBySpaceID = ""
			return SyncSpaceInitResponse{}, err
		}
	}
	if err := st.saveSpaceMetaLocked(meta); err != nil {
		_ = os.RemoveAll(st.spaceDir(spaceID))
		return SyncSpaceInitResponse{}, err
	}

	groupSize := int64(len(groupBytes))
	entry := &syncSpaceEntry{
		spaceID:       spaceID,
		group:         req.Group,
		meta:          meta,
		objectsLoaded: true,
		objects: map[string]syncObjectMeta{
			"group.json": {
				Key:     "group.json",
				Size:    groupSize,
				ETag:    etag,
				ModTime: now,
			},
		},
		usedBytes: groupSize,
		breakdown: SyncObjectBreakdown{Other: 1, Total: 1},
		subs:      make(map[*syncWSSubscriber]struct{}),
	}
	entry.lastActiveUnixNs.Store(now.UnixNano())
	entry.lastMetaFlushNs.Store(now.UnixNano())
	entry.reqs24h.Inc(now)
	st.spaces[spaceID] = entry
	st.globalReqs.Inc(now)

	return SyncSpaceInitResponse{
		OK:         true,
		SpaceID:    spaceID,
		ETag:       etag,
		QuotaBytes: quotaBytes,
	}, nil
}

func resolveCallerInGroup(g domain.SyncSpaceGroup, pub ed25519.PublicKey, pubB64 string) (*syncCaller, error) {
	hostID := connectproto.DeriveHostID(pub)
	var isRoot bool
	if rootBytes, err := connectproto.DecodeB64(g.SpacePubKey); err == nil && bytes.Equal(rootBytes, pub) {
		isRoot = true
	}
	for i := range g.Members {
		m := g.Members[i]
		mBytes, err := connectproto.DecodeB64(m.PubKey)
		if err == nil && bytes.Equal(mBytes, pub) {
			mc := m
			return &syncCaller{
				pub:    pub,
				pubB64: pubB64,
				hostID: hostID,
				role:   m.Role,
				isRoot: isRoot,
				member: &mc,
			}, nil
		}
	}
	if isRoot {
		return &syncCaller{
			pub:    pub,
			pubB64: pubB64,
			hostID: "root",
			role:   "root",
			isRoot: true,
		}, nil
	}
	return nil, errSyncForbidden
}

// HTTP routing and handlers on Server.
func (s *Server) handleSyncSpaces(w http.ResponseWriter, r *http.Request) {
	if s.syncStore == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": "sync blind mailbox disabled",
			"code":  "not_found",
		})
		return
	}

	// Path: [subpath]/v1/sync/spaces/{spaceId}/...
	reqPath := r.URL.Path
	if idx := strings.Index(reqPath, "/v1/sync/spaces/"); idx >= 0 {
		reqPath = reqPath[idx:]
	}
	rest := strings.TrimPrefix(reqPath, "/v1/sync/spaces/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}
	spaceID := rest[:slash]
	sub := rest[slash+1:]
	if !isValidSpaceID(spaceID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid spaceId", "code": "invalid_space_id"})
		return
	}

	if sub == "init" {
		s.handleSyncSpaceInit(w, r, spaceID)
		return
	}
	if sub == "ws" {
		s.handleSyncSpaceWS(w, r, spaceID)
		return
	}
	if sub == "objects" || sub == "objects/" {
		if r.Method == http.MethodGet {
			s.handleSyncListObjects(w, r, spaceID)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if strings.HasPrefix(sub, "objects/") {
		rawKey := strings.TrimPrefix(sub, "objects/")
		// Also guard against encoded traversal in RawPath
		if r.URL.RawPath != "" {
			if strings.Contains(strings.ToLower(r.URL.RawPath), "%2e%2e") || strings.Contains(r.URL.RawPath, "..") {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "path traversal rejected", "code": "invalid_key"})
				return
			}
		}
		switch r.Method {
		case http.MethodGet:
			s.handleSyncGetObject(w, r, spaceID, rawKey)
		case http.MethodPut:
			s.handleSyncPutObject(w, r, spaceID, rawKey)
		case http.MethodDelete:
			s.handleSyncDeleteObject(w, r, spaceID, rawKey)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
}

func (s *Server) handleSyncSpaceInit(w http.ResponseWriter, r *http.Request, spaceID string) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	now := s.nowFn()
	if !s.syncInitRL.Allow(clientIP(r), now.UnixMilli()) {
		s.syncStore.globalRateLimits.Inc(now)
		s.runtimeEvents.Record("warn", "rate_limit", clientIP(r), "sync_init_rate_limited", "Sync space init rate limit exceeded")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "rate limit exceeded",
			"code":  "rate_limited",
		})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, connectproto.MaxHTTPBodyBytes+1))
	if err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "failed to read body", "code": "bad_request"})
		return
	}
	if int64(len(body)) > connectproto.MaxHTTPBodyBytes {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request body too large", "code": "body_too_large"})
		return
	}
	var req SyncSpaceInitRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json", "code": "bad_request"})
		return
	}

	res, err := s.syncStore.InitSpace(spaceID, req)
	if err != nil {
		s.syncStore.globalErrors.Inc(now)
		switch {
		case errors.Is(err, errSyncSpaceExists):
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "space_exists"})
		case errors.Is(err, errSyncRegistrationClosed):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "code": "registration_closed"})
		case errors.Is(err, errSyncInvalidInvite):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "code": "invalid_invite"})
		case errors.Is(err, errSyncInvalidSignature):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "code": "invalid_signature"})
		case errors.Is(err, errSyncInvalidGroup):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_group"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		}
		return
	}

	w.Header().Set("ETag", formatQuotedETag(res.ETag))
	writeJSON(w, http.StatusCreated, res)
}

// precheckSyncPutAuth validates required headers, clock skew, key/signature format,
// space existence, and group membership before reading potentially large PUT bodies into RAM.
// It does not consume replay nonces; full Ed25519 signature + replay verification still runs after reading the body.
func (s *Server) precheckSyncPutAuth(r *http.Request, spaceID string) (int, map[string]any) {
	pubB64 := strings.TrimSpace(r.Header.Get("X-StarHelm-Pub"))
	tsStr := strings.TrimSpace(r.Header.Get("X-StarHelm-Ts"))
	nonce := strings.TrimSpace(r.Header.Get("X-StarHelm-Nonce"))
	sigB64 := strings.TrimSpace(r.Header.Get("X-StarHelm-Sig"))

	tsMs, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil || pubB64 == "" || nonce == "" || sigB64 == "" {
		return http.StatusUnauthorized, map[string]any{
			"error": "missing sync auth headers",
			"code":  "unauthorized",
		}
	}

	nowMs := s.nowMs()
	if abs64(nowMs-tsMs) > connectproto.MaxClockSkewMs {
		return http.StatusUnauthorized, map[string]any{
			"error":        "clock_skew",
			"code":         "clock_skew",
			"serverTimeMs": nowMs,
		}
	}

	pubBytes, err := connectproto.DecodeB64(pubB64)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return http.StatusForbidden, map[string]any{
			"error": "invalid public key",
			"code":  "invalid_signature",
		}
	}
	sigBytes, err := connectproto.DecodeB64(sigB64)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return http.StatusForbidden, map[string]any{
			"error": "invalid signature",
			"code":  "invalid_signature",
		}
	}

	entry := s.syncStore.getSpace(spaceID)
	if entry == nil {
		return http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		}
	}

	entry.mu.RLock()
	grp := entry.group
	entry.mu.RUnlock()

	if _, err := resolveCallerInGroup(grp, ed25519.PublicKey(pubBytes), pubB64); err != nil {
		return http.StatusForbidden, map[string]any{
			"error": "not a member of space",
			"code":  "forbidden",
		}
	}
	return 0, nil
}

func (s *Server) authenticateSyncRequest(r *http.Request, spaceID string, body []byte, allowQueryAuth bool) (*syncSpaceEntry, *syncCaller, int, map[string]any) {
	pubB64 := strings.TrimSpace(r.Header.Get("X-StarHelm-Pub"))
	tsStr := strings.TrimSpace(r.Header.Get("X-StarHelm-Ts"))
	nonce := strings.TrimSpace(r.Header.Get("X-StarHelm-Nonce"))
	sigB64 := strings.TrimSpace(r.Header.Get("X-StarHelm-Sig"))
	signedURI := CanonicalSyncRequestURI(r.URL.RequestURI())

	if pubB64 == "" && allowQueryAuth {
		q := r.URL.Query()
		pubB64 = strings.TrimSpace(q.Get("pub"))
		tsStr = strings.TrimSpace(q.Get("ts"))
		nonce = strings.TrimSpace(q.Get("nonce"))
		sigB64 = strings.TrimSpace(q.Get("sig"))
		// Strip auth query parameters from signed URI so clients can sign before sig exists.
		uCopy := *r.URL
		qCopy := uCopy.Query()
		qCopy.Del("pub")
		qCopy.Del("ts")
		qCopy.Del("nonce")
		qCopy.Del("sig")
		uCopy.RawQuery = qCopy.Encode()
		signedURI = CanonicalSyncRequestURI(uCopy.RequestURI())
	}

	tsMs, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil || pubB64 == "" || nonce == "" || sigB64 == "" {
		return nil, nil, http.StatusUnauthorized, map[string]any{
			"error": "missing sync auth headers",
			"code":  "unauthorized",
		}
	}

	nowMs := s.nowMs()
	if abs64(nowMs-tsMs) > connectproto.MaxClockSkewMs {
		s.runtimeEvents.Record("warn", "replay", clientIP(r), "clock_skew", fmt.Sprintf("Sync auth clock skew on space %s", spaceID))
		return nil, nil, http.StatusUnauthorized, map[string]any{
			"error":        "clock_skew",
			"code":         "clock_skew",
			"serverTimeMs": nowMs,
		}
	}

	pubBytes, err := connectproto.DecodeB64(pubB64)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		s.runtimeEvents.Record("warn", "auth", clientIP(r), "invalid_signature", fmt.Sprintf("Sync auth invalid public key on space %s", spaceID))
		return nil, nil, http.StatusForbidden, map[string]any{
			"error": "invalid public key",
			"code":  "invalid_signature",
		}
	}
	sigBytes, err := connectproto.DecodeB64(sigB64)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		s.runtimeEvents.Record("warn", "auth", clientIP(r), "invalid_signature", fmt.Sprintf("Sync auth invalid signature on space %s", spaceID))
		return nil, nil, http.StatusForbidden, map[string]any{
			"error": "invalid signature",
			"code":  "invalid_signature",
		}
	}
	pub := ed25519.PublicKey(pubBytes)
	msg := SyncAuthMessage(r.Method, signedURI, body, tsMs, nonce)
	if !ed25519.Verify(pub, msg, sigBytes) {
		s.runtimeEvents.Record("warn", "auth", clientIP(r), "invalid_signature", fmt.Sprintf("Sync signature verification failed on space %s", spaceID))
		return nil, nil, http.StatusForbidden, map[string]any{
			"error": "signature verification failed",
			"code":  "invalid_signature",
		}
	}

	replayKey := "sync:" + spaceID + ":" + nonce
	if len(replayKey) > 128 {
		replayKey = "sync:" + sha256Hex([]byte(spaceID + ":" + nonce))
	}
	if err := s.replay.CheckAt(nowMs, tsMs, replayKey); err != nil {
		if errors.Is(err, connectproto.ErrClockSkew) {
			s.runtimeEvents.Record("warn", "replay", clientIP(r), "clock_skew", fmt.Sprintf("Sync replay guard clock skew on space %s", spaceID))
			return nil, nil, http.StatusUnauthorized, map[string]any{
				"error":        "clock_skew",
				"code":         "clock_skew",
				"serverTimeMs": nowMs,
			}
		}
		s.runtimeEvents.Record("warn", "replay", clientIP(r), "replay_detected", fmt.Sprintf("Sync replay detected on space %s", spaceID))
		return nil, nil, http.StatusForbidden, map[string]any{
			"error": err.Error(),
			"code":  "replay_detected",
		}
	}

	entry := s.syncStore.getSpace(spaceID)
	if entry == nil {
		return nil, nil, http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		}
	}

	entry.mu.RLock()
	grp := entry.group
	entry.mu.RUnlock()

	caller, err := resolveCallerInGroup(grp, pub, pubB64)
	if err != nil {
		return nil, nil, http.StatusForbidden, map[string]any{
			"error": "not a member of space",
			"code":  "forbidden",
		}
	}
	return entry, caller, 0, nil
}

func (s *Server) recordSpaceActivity(entry *syncSpaceEntry) {
	now := s.nowFn().UTC()
	s.syncStore.globalReqs.Inc(now)
	entry.reqs24h.Inc(now)
	entry.touchActivity(now)
	s.syncStore.maybeFlushSpaceMeta(entry, now)
}

func (s *Server) handleSyncListObjects(w http.ResponseWriter, r *http.Request, spaceID string) {
	entry, _, errStatus, errBody := s.authenticateSyncRequest(r, spaceID, nil, false)
	if errStatus != 0 {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, errStatus, errBody)
		return
	}
	prefix, err := sanitizePrefix(r.URL.Query().Get("prefix"))
	if err != nil {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_prefix"})
		return
	}

	now := s.nowFn().UTC()
	objects, usedBytes, quotaBytes, err := s.syncStore.listSpaceObjects(entry, prefix, now)
	if err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}

	s.syncStore.globalReqs.Inc(now)
	entry.reqs24h.Inc(now)
	entry.touchActivity(now)
	s.syncStore.maybeFlushSpaceMeta(entry, now)

	writeJSON(w, http.StatusOK, SyncObjectsListResponse{
		Objects:    objects,
		UsedBytes:  usedBytes,
		QuotaBytes: quotaBytes,
	})
}

func (s *Server) handleSyncGetObject(w http.ResponseWriter, r *http.Request, spaceID, rawKey string) {
	entry, _, errStatus, errBody := s.authenticateSyncRequest(r, spaceID, nil, false)
	if errStatus != 0 {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, errStatus, errBody)
		return
	}
	key, err := sanitizeObjectKey(rawKey)
	if err != nil {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_key"})
		return
	}

	now := s.nowFn().UTC()
	nowMs := now.UnixMilli()
	if err := s.syncStore.acquireSpaceRLockReady(entry, nowMs); err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}

	meta, exists := entry.objects[key]
	if !exists {
		entry.mu.RUnlock()
		s.syncStore.globalReqs.Inc(now)
		entry.reqs24h.Inc(now)
		entry.touchActivity(now)
		s.syncStore.maybeFlushSpaceMeta(entry, now)
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "object not found", "code": "not_found"})
		return
	}

	if etagMatchesHeader(r.Header.Get("If-None-Match"), meta.ETag) {
		etag := meta.ETag
		entry.mu.RUnlock()
		s.syncStore.globalReqs.Inc(now)
		entry.reqs24h.Inc(now)
		entry.touchActivity(now)
		s.syncStore.maybeFlushSpaceMeta(entry, now)
		w.Header().Set("ETag", formatQuotedETag(etag))
		w.WriteHeader(http.StatusNotModified)
		return
	}

	fullPath, err := s.syncStore.objectFullPath(spaceID, key)
	if err != nil {
		entry.mu.RUnlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_key"})
		return
	}
	f, openErr := os.Open(fullPath)
	etag := meta.ETag
	size := meta.Size
	entry.mu.RUnlock()

	s.syncStore.globalReqs.Inc(now)
	entry.reqs24h.Inc(now)
	entry.touchActivity(now)
	s.syncStore.maybeFlushSpaceMeta(entry, now)

	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "object not found", "code": "not_found"})
			return
		}
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": openErr.Error(), "code": "internal_error"})
		return
	}
	defer f.Close()

	w.Header().Set("ETag", formatQuotedETag(etag))
	if key == "group.json" {
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func (s *Server) handleSyncPutObject(w http.ResponseWriter, r *http.Request, spaceID, rawKey string) {
	if r.ContentLength > MaxSyncObjectBytes {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "object exceeds maximum size", "code": "body_too_large"})
		return
	}
	if errStatus, errBody := s.precheckSyncPutAuth(r, spaceID); errStatus != 0 {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, errStatus, errBody)
		return
	}
	key, err := sanitizeObjectKey(rawKey)
	if err != nil {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_key"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, MaxSyncObjectBytes+1))
	if err != nil {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "failed to read body", "code": "bad_request"})
		return
	}
	if int64(len(body)) > MaxSyncObjectBytes {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "object exceeds maximum size", "code": "body_too_large"})
		return
	}

	entry, caller, errStatus, errBody := s.authenticateSyncRequest(r, spaceID, body, false)
	if errStatus != 0 {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, errStatus, errBody)
		return
	}

	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	ifNoneMatch := strings.TrimSpace(r.Header.Get("If-None-Match"))
	compaction := strings.TrimSpace(r.Header.Get("X-Sync-Compaction")) == "1" || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Sync-Compaction")), "true")
	var leaseTTLSec int64
	if ttlStr := strings.TrimSpace(r.Header.Get("X-Lease-TTL-Sec")); ttlStr != "" {
		if parsed, err := strconv.ParseInt(ttlStr, 10, 64); err == nil && parsed > 0 {
			leaseTTLSec = parsed
		}
	}

	now := s.nowFn().UTC()
	nowMs := now.UnixMilli()

	entry.mu.Lock()
	defer entry.mu.Unlock()

	// 1) Frozen check
	if entry.meta.Frozen {
		s.syncStore.globalErrors.Inc(now)
		s.runtimeEvents.Record("warn", "sync", spaceID, "space_frozen", fmt.Sprintf("Write rejected on frozen space %s by %s", spaceID, caller.hostID))
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "space frozen",
			"code":  "space_frozen",
		})
		return
	}

	// 2) Role & path isolation checks
	var updatedGroup *domain.SyncSpaceGroup
	switch {
	case key == "group.json":
		if caller.role == domain.SyncRoleMobileClient {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden for mobile_client",
				"code":  "forbidden_role",
			})
			return
		}
		if caller.role != domain.SyncRoleDesktopAdmin && !caller.isRoot {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden role",
				"code":  "forbidden_role",
			})
			return
		}
		var newGrp domain.SyncSpaceGroup
		if err := json.Unmarshal(body, &newGrp); err != nil {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid group.json", "code": "invalid_group"})
			return
		}
		if newGrp.SpaceID != spaceID {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "spaceId mismatch", "code": "invalid_group"})
			return
		}
		curRootBytes, _ := connectproto.DecodeB64(entry.group.SpacePubKey)
		newRootBytes, err := connectproto.DecodeB64(newGrp.SpacePubKey)
		if err != nil || !bytes.Equal(curRootBytes, newRootBytes) {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "spacePubKey cannot change", "code": "invalid_group"})
			return
		}
		if newGrp.RecoveryXPub != entry.group.RecoveryXPub {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "recoveryXPub cannot change", "code": "invalid_group"})
			return
		}
		if newGrp.Epoch <= entry.group.Epoch {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": "group epoch must strictly increase",
				"code":  "epoch_regression",
			})
			return
		}
		if strings.TrimSpace(newGrp.SignerPubKey) == "" {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "signerPubKey is required", "code": "invalid_group"})
			return
		}
		signerBytes, err := connectproto.DecodeB64(newGrp.SignerPubKey)
		if err != nil || !bytes.Equal(signerBytes, caller.pub) {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "signerPubKey mismatch", "code": "invalid_signature"})
			return
		}
		sigBytes, err := connectproto.DecodeB64(newGrp.Signature)
		if err != nil || len(sigBytes) != ed25519.SignatureSize {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "invalid group signature", "code": "invalid_signature"})
			return
		}
		payload, err := CanonicalGroupSignPayload(newGrp)
		if err != nil || !ed25519.Verify(caller.pub, payload, sigBytes) {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "group signature verification failed", "code": "invalid_signature"})
			return
		}
		updatedGroup = &newGrp

	case strings.HasPrefix(key, "leases/"):
		if caller.role == domain.SyncRoleMobileClient {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden for mobile_client",
				"code":  "forbidden_role",
			})
			return
		}
		if caller.role != domain.SyncRoleDesktopAdmin {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden role",
				"code":  "forbidden_role",
			})
			return
		}
		if int64(len(body)) > MaxLeaseObjectBytes {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
				"error": "lease object exceeds maximum size",
				"code":  "body_too_large",
			})
			return
		}

	case strings.HasPrefix(key, "hosts/"):
		if caller.member == nil {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden for non-member root key",
				"code":  "forbidden_role",
			})
			return
		}
		rest := strings.TrimPrefix(key, "hosts/")
		slash := strings.IndexByte(rest, '/')
		if slash <= 0 || slash == len(rest)-1 {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid host object key", "code": "invalid_key"})
			return
		}
		targetHostID := rest[:slash]
		if connectproto.DeriveHostID(caller.pub) != targetHostID {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "cannot write to another host directory",
				"code":  "forbidden_host",
			})
			return
		}

	default:
		if caller.member == nil {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden for non-member root key",
				"code":  "forbidden_role",
			})
			return
		}
		if caller.role == domain.SyncRoleMobileClient && !strings.HasPrefix(key, "blobs/") {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden for mobile_client",
				"code":  "forbidden_role",
			})
			return
		}
	}

	// 3) Ensure object index loaded & sweep expired leases before CAS/quota check
	if err := s.syncStore.ensureObjectsLoadedLocked(entry, nowMs); err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	s.syncStore.sweepSpaceLeasesLocked(entry, nowMs)

	fullPath, err := s.syncStore.objectFullPath(spaceID, key)
	if err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_key"})
		return
	}

	var existingSize int64
	var existingETag string
	existingMeta, exists := entry.objects[key]
	if exists {
		existingSize = existingMeta.Size
		existingETag = existingMeta.ETag
	}

	// 4) CAS preconditions
	if ifNoneMatch != "" {
		if ifNoneMatch == "*" && exists {
			writeJSON(w, http.StatusPreconditionFailed, map[string]any{
				"error": "object already exists",
				"code":  "precondition_failed",
			})
			return
		}
		if ifNoneMatch != "*" && exists && normalizeETag(ifNoneMatch) == existingETag {
			writeJSON(w, http.StatusPreconditionFailed, map[string]any{
				"error": "etag already matches",
				"code":  "precondition_failed",
			})
			return
		}
	}
	if ifMatch != "" {
		if !exists || normalizeETag(ifMatch) != existingETag {
			writeJSON(w, http.StatusPreconditionFailed, map[string]any{
				"error": "etag mismatch",
				"code":  "precondition_failed",
			})
			return
		}
	}

	// 5) Quota enforcement (leases/* with valid bounded TTL exempt; compaction gets 10% elastic buffer)
	quotaBytes := entry.meta.QuotaBytes
	if quotaBytes <= 0 {
		quotaBytes = domain.DefaultSyncQuotaBytes
	}
	leaseQuotaExempt := strings.HasPrefix(key, "leases/") && leaseTTLSec > 0 && leaseTTLSec <= MaxLeaseTTLSec
	if leaseQuotaExempt {
		activeLeaseCount := 0
		activeLeaseBytes := int64(0)
		for k, obj := range entry.objects {
			if strings.HasPrefix(k, "leases/") {
				activeLeaseCount++
				activeLeaseBytes += obj.Size
			}
		}
		newLeaseCount := activeLeaseCount
		if !exists {
			newLeaseCount++
		}
		newLeaseBytes := activeLeaseBytes - existingSize + int64(len(body))
		if newLeaseCount > MaxActiveLeasesPerSpace || newLeaseBytes > MaxExemptLeaseTotalBytes {
			leaseQuotaExempt = false
		}
	}
	if !leaseQuotaExempt {
		usedBytes := entry.usedBytes
		effectiveQuota := quotaBytes
		if compaction {
			effectiveQuota = quotaBytes * 110 / 100
		}
		projected := usedBytes - existingSize + int64(len(body))
		if projected > effectiveQuota {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusInsufficientStorage, map[string]any{
				"error":      "quota exceeded",
				"code":       "quota_exceeded",
				"usedBytes":  usedBytes,
				"quotaBytes": quotaBytes,
			})
			return
		}
	}

	// 6) Atomic write
	if err := atomicWriteFile(fullPath, body, 0o600); err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}

	newETag := sha256Hex(body)
	entry.indexPutLocked(syncObjectMeta{
		Key:     key,
		Size:    int64(len(body)),
		ETag:    newETag,
		ModTime: now,
	})

	if updatedGroup != nil {
		entry.group = *updatedGroup
		entry.closeRevokedSubscribers(*updatedGroup)
	}
	if strings.HasPrefix(key, "leases/") {
		if leaseTTLSec > 0 {
			if entry.meta.LeaseExpiries == nil {
				entry.meta.LeaseExpiries = make(map[string]int64)
			}
			entry.meta.LeaseExpiries[key] = nowMs + leaseTTLSec*1000
		} else if entry.meta.LeaseExpiries != nil {
			delete(entry.meta.LeaseExpiries, key)
		}
	}
	entry.touchActivity(now)
	if strings.HasPrefix(key, "leases/") || key == "group.json" {
		entry.syncLastActiveFromAtomicLocked()
		if err := s.syncStore.saveSpaceMetaLocked(entry.meta); err == nil {
			entry.lastMetaFlushNs.Store(now.UnixNano())
		}
	} else {
		s.syncStore.maybeFlushSpaceMetaLocked(entry, now)
	}

	s.syncStore.globalReqs.Inc(now)
	entry.reqs24h.Inc(now)

	if shouldBroadcastSyncWake(key) {
		wakePayload, _ := json.Marshal(SyncWakeEvent{
			Type:    "wake",
			SpaceID: spaceID,
			Key:     key,
			HostID:  caller.hostID,
			TsMs:    nowMs,
		})
		entry.broadcast(wakePayload)
	}

	w.Header().Set("ETag", formatQuotedETag(newETag))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"etag": newETag,
		"size": len(body),
	})
}

func (s *Server) handleSyncDeleteObject(w http.ResponseWriter, r *http.Request, spaceID, rawKey string) {
	entry, caller, errStatus, errBody := s.authenticateSyncRequest(r, spaceID, nil, false)
	if errStatus != 0 {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, errStatus, errBody)
		return
	}

	key, err := sanitizeObjectKey(rawKey)
	if err != nil {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_key"})
		return
	}

	now := s.nowFn().UTC()
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))

	entry.mu.Lock()
	defer entry.mu.Unlock()

	// DELETE is always exempt from quota!
	switch {
	case key == "group.json":
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "cannot delete group.json",
			"code":  "forbidden_role",
		})
		return

	case strings.HasPrefix(key, "leases/"):
		if caller.role == domain.SyncRoleMobileClient {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden for mobile_client",
				"code":  "forbidden_role",
			})
			return
		}
		if caller.role != domain.SyncRoleDesktopAdmin {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden role",
				"code":  "forbidden_role",
			})
			return
		}

	case strings.HasPrefix(key, "hosts/"):
		if caller.member == nil {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden for non-member root key",
				"code":  "forbidden_role",
			})
			return
		}
		rest := strings.TrimPrefix(key, "hosts/")
		slash := strings.IndexByte(rest, '/')
		if slash <= 0 || slash == len(rest)-1 {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid host object key", "code": "invalid_key"})
			return
		}
		targetHostID := rest[:slash]
		// hosts/{targetHostId}/* deletable by targetHostId OR by any desktop_admin
		if connectproto.DeriveHostID(caller.pub) != targetHostID && caller.role != domain.SyncRoleDesktopAdmin {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "cannot delete another host directory",
				"code":  "forbidden_host",
			})
			return
		}

	default:
		if caller.role != domain.SyncRoleDesktopAdmin {
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden role",
				"code":  "forbidden_role",
			})
			return
		}
	}

	nowMs := now.UnixMilli()
	if err := s.syncStore.ensureObjectsLoadedLocked(entry, nowMs); err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	s.syncStore.sweepSpaceLeasesLocked(entry, nowMs)

	fullPath, err := s.syncStore.objectFullPath(spaceID, key)
	if err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_key"})
		return
	}

	if ifMatch != "" {
		existingMeta, exists := entry.objects[key]
		if !exists || normalizeETag(ifMatch) != existingMeta.ETag {
			writeJSON(w, http.StatusPreconditionFailed, map[string]any{
				"error": "etag mismatch",
				"code":  "precondition_failed",
			})
			return
		}
	}

	if err := os.Remove(fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	entry.indexDeleteLocked(key)
	leaseMetaChanged := false
	if entry.meta.LeaseExpiries != nil {
		if _, hadLease := entry.meta.LeaseExpiries[key]; hadLease {
			delete(entry.meta.LeaseExpiries, key)
			leaseMetaChanged = true
		}
	}
	entry.touchActivity(now)
	if leaseMetaChanged || strings.HasPrefix(key, "leases/") || key == "group.json" {
		entry.syncLastActiveFromAtomicLocked()
		if err := s.syncStore.saveSpaceMetaLocked(entry.meta); err == nil {
			entry.lastMetaFlushNs.Store(now.UnixNano())
		}
	} else {
		s.syncStore.maybeFlushSpaceMetaLocked(entry, now)
	}

	s.syncStore.globalReqs.Inc(now)
	entry.reqs24h.Inc(now)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSyncSpaceWS(w http.ResponseWriter, r *http.Request, spaceID string) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	entry, caller, errStatus, errBody := s.authenticateSyncRequest(r, spaceID, nil, true)
	if errStatus != 0 {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, errStatus, errBody)
		return
	}

	wsConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	wsConn.SetReadLimit(64 * 1024)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var closeOnce sync.Once
	sub := &syncWSSubscriber{
		pub:    caller.pub,
		pubB64: caller.pubB64,
		hostID: caller.hostID,
		role:   caller.role,
		isRoot: caller.isRoot,
		ch:     make(chan []byte, 64),
		close: func(code websocket.StatusCode, reason string) {
			closeOnce.Do(func() {
				go func() {
					_ = wsConn.Close(code, reason)
					cancel()
				}()
			})
		},
	}

	// Re-verify membership right before registering subscriber to close handshake race with revocation.
	entry.mu.RLock()
	_, stillMemberErr := resolveCallerInGroup(entry.group, caller.pub, caller.pubB64)
	if stillMemberErr == nil {
		entry.addSubscriber(sub)
	}
	entry.mu.RUnlock()
	if stillMemberErr != nil {
		_ = wsConn.Close(websocket.StatusPolicyViolation, "member revoked")
		return
	}
	defer func() {
		entry.removeSubscriber(sub)
		_ = wsConn.CloseNow()
	}()

	s.recordSpaceActivity(entry)

	// Writer goroutine delivers wake events to client.
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-sub.ch:
				wCtx, wCancel := context.WithTimeout(ctx, 5*time.Second)
				err := wsConn.Write(wCtx, websocket.MessageText, msg)
				wCancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	// Keepalive ping goroutine promptly evicts dead half-open TCP clients from entry.subs.
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		ticker := time.NewTicker(DefaultSyncWSPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pCtx, pCancel := context.WithTimeout(ctx, DefaultSyncWSPingTimeout)
				err := wsConn.Ping(pCtx)
				pCancel()
				if err != nil {
					cancel()
					_ = wsConn.CloseNow()
					return
				}
			}
		}
	}()

	// Reader loop detects client disconnect (and ignores/answers lightweight client pings).
	for {
		_, _, err := wsConn.Read(ctx)
		if err != nil {
			cancel()
			break
		}
	}
	<-writeDone
	<-pingDone
}
