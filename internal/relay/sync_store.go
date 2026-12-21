package relay

import (
	"bytes"
	"compress/gzip"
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
	MaxWSSubscribersPerHost   = 4
	MaxWSSubscribersPerSpace  = 64

	RegistrationModeInviteOnly = "invite_only"
	RegistrationModeOpen       = "open"
	RegistrationModeClosed     = "closed"

	syncSpaceIndexFilename     = "_index.json"
	syncSpaceIndexWALFilename  = "_index.wal"
	syncSpaceIndexVersion      = 1
	syncIndexWALCompactOps     = 256
	syncIndexWALCompactMaxAge  = 30 * time.Second
	syncLeaseMetaFlushInterval = 5 * time.Second
	syncListCacheMaxEntries    = 16
	emptyBodySHA256Hex         = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

var syncListGzipPool = sync.Pool{
	New: func() any {
		gw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return gw
	},
}

var syncListBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 4096))
	},
}

func isReservedSpaceIndexFile(key string) bool {
	return key == syncSpaceIndexFilename || key == syncSpaceIndexWALFilename
}

func acceptsGzip(headerVal string) bool {
	if headerVal == "" {
		return false
	}
	for _, part := range strings.Split(headerVal, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		coding := part
		params := ""
		if semi := strings.IndexByte(part, ';'); semi >= 0 {
			coding = strings.TrimSpace(part[:semi])
			params = strings.TrimSpace(part[semi+1:])
		}
		if !strings.EqualFold(coding, "gzip") {
			continue
		}
		if params == "" {
			return true
		}
		rejected := false
		for _, p := range strings.Split(params, ";") {
			p = strings.TrimSpace(p)
			if len(p) >= 2 && (p[0] == 'q' || p[0] == 'Q') && p[1] == '=' {
				if q, err := strconv.ParseFloat(strings.TrimSpace(p[2:]), 64); err == nil && q <= 0 {
					rejected = true
				}
			}
		}
		if !rejected {
			return true
		}
	}
	return false
}

var (
	syncB32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

	errSyncSpaceNotFound      = errors.New("space not found")
	errSyncSpaceExists        = errors.New("space already exists")
	errSyncSpaceDeleting      = errors.New("space is being deleted; retry shortly")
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
	return syncAuthMessageWithBodyHash(method, CanonicalSyncRequestURI(requestURI), sha256Hex(body), tsMs, nonce)
}

func syncAuthMessageWithBodyHash(method, canonicalURI, bodyHash string, tsMs int64, nonce string) []byte {
	buf := make([]byte, 0, 16+len(method)+len(canonicalURI)+len(bodyHash)+24+len(nonce))
	buf = append(buf, "starhelm-sync-v1|"...)
	buf = append(buf, method...)
	buf = append(buf, '|')
	buf = append(buf, canonicalURI...)
	buf = append(buf, '|')
	buf = append(buf, bodyHash...)
	buf = append(buf, '|')
	buf = strconv.AppendInt(buf, tsMs, 10)
	buf = append(buf, '|')
	buf = append(buf, nonce...)
	return buf
}

// SignSyncRequest signs a blind mailbox HTTP/WS request using an Ed25519 private key.
func SignSyncRequest(priv ed25519.PrivateKey, method, requestURI string, body []byte, tsMs int64, nonce string) string {
	sig := ed25519.Sign(priv, SyncAuthMessage(method, requestURI, body, tsMs, nonce))
	return connectproto.EncodeB64(sig)
}

func sha256Hex(data []byte) string {
	if len(data) == 0 {
		return emptyBodySHA256Hex
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sha256FileHex(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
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
	s = strings.Trim(s, "\"")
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
	if cleanTarget == "" {
		return false
	}
	for _, part := range strings.Split(headerVal, ",") {
		if normalizeETag(part) == cleanTarget {
			return true
		}
	}
	return false
}

// etagMatchesStrong implements RFC 9110 §13.1.1 / §8.8.3.2 strong comparison for If-Match:
// rejects weak W/ and w/ entity-tags, matches "*" iff the object exists (etag != ""),
// splits comma-separated entity-tags, and compares exact strong entity-tag values.
func etagMatchesStrong(headerVal, etag string) bool {
	headerVal = strings.TrimSpace(headerVal)
	etag = strings.TrimSpace(etag)
	if headerVal == "" || etag == "" {
		return false
	}
	if headerVal == "*" {
		return true
	}
	if strings.HasPrefix(etag, "W/") || strings.HasPrefix(etag, "w/") {
		return false
	}
	cleanTarget := etag
	if len(cleanTarget) >= 2 && cleanTarget[0] == '"' && cleanTarget[len(cleanTarget)-1] == '"' {
		cleanTarget = cleanTarget[1 : len(cleanTarget)-1]
	} else if strings.ContainsRune(cleanTarget, '"') {
		return false
	}
	if cleanTarget == "" {
		return false
	}
	for _, part := range strings.Split(headerVal, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "W/") || strings.HasPrefix(p, "w/") {
			continue
		}
		if len(p) >= 2 && p[0] == '"' && p[len(p)-1] == '"' {
			p = p[1 : len(p)-1]
		} else if strings.ContainsRune(p, '"') {
			continue
		}
		if p == cleanTarget {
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
	if cleaned == "." || cleaned == ".." || isReservedSpaceIndexFile(cleaned) || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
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
	Key     string    `json:"key"`
	Size    int64     `json:"size"`
	ETag    string    `json:"etag"`
	ModTime time.Time `json:"modTime"`
}

type syncSpaceIndexFile struct {
	Version     int              `json:"version"`
	SpaceID     string           `json:"spaceId"`
	GroupEpoch  int              `json:"groupEpoch"`
	GroupETag   string           `json:"groupEtag"`
	GroupSize   int64            `json:"groupSize"`
	ListVersion uint64           `json:"listVersion"`
	Objects     []syncObjectMeta `json:"objects"`
}

type syncIndexWALEntry struct {
	Op      string `json:"op"`
	Key     string `json:"k"`
	Size    int64  `json:"s,omitempty"`
	ETag    string `json:"e,omitempty"`
	ModUnix int64  `json:"u,omitempty"`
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
	seq    uint64
	ch     chan []byte
	close  func(code websocket.StatusCode, reason string)
}

type syncListCacheKey struct {
	prefix     string
	after      string
	ver        uint64
	usedBytes  int64
	quotaBytes int64
}

type syncCachedListResp struct {
	rawJSON  []byte
	gzipJSON []byte
}

type syncSpaceEntry struct {
	mu       sync.RWMutex
	spaceID  string
	deleted  bool
	deleting atomic.Bool
	group    domain.SyncSpaceGroup
	meta    syncSpaceAdminMeta
	reqs24h rolling24hCounter

	memberByPub map[string]*syncCaller // raw 32-byte pubkey string -> cached immutable syncCaller
	knownDirs   map[string]struct{}
	walFile     *os.File

	listCacheMu sync.Mutex
	listCache   map[syncListCacheKey]*syncCachedListResp
	listOrder   []syncListCacheKey

	objectsLoaded      bool
	objects            map[string]syncObjectMeta
	sortedKeys         []string
	sortedDirty        bool
	usedBytes          int64
	breakdown          SyncObjectBreakdown
	activeLeaseCount   int
	activeLeaseBytes   int64
	baseVersion        uint64
	listVersion        uint64
	hostsVersion       uint64
	perHostVersion     map[string]uint64
	perHostOpsVersion  map[string]uint64
	perHostSnapVersion map[string]uint64
	blobsVersion       uint64
	leasesVersion      uint64
	walOps             int
	walFirstWrite      time.Time
	leaseMetaDirty     bool
	bootGroupETag      string
	bootGroupSize      int64

	lastActiveUnixNs atomic.Int64
	lastMetaFlushNs  atomic.Int64

	subMu  sync.RWMutex
	subSeq uint64
	subs   map[*syncWSSubscriber]struct{}
}

func (e *syncSpaceEntry) closeWALFileLocked() {
	if e.walFile != nil {
		_ = e.walFile.Close()
		e.walFile = nil
	}
}

func (e *syncSpaceEntry) clearListCacheLocked() {
	e.listCacheMu.Lock()
	e.listCache = nil
	e.listOrder = nil
	e.listCacheMu.Unlock()
}

func (e *syncSpaceEntry) rebuildMemberIndexLocked() {
	idx := make(map[string]*syncCaller, len(e.group.Members)+1)
	var rootPubBytes []byte
	if b, err := connectproto.DecodeB64(e.group.SpacePubKey); err == nil && len(b) == ed25519.PublicKeySize {
		rootPubBytes = b
	}
	for i := range e.group.Members {
		m := e.group.Members[i]
		mBytes, err := connectproto.DecodeB64(m.PubKey)
		if err != nil || len(mBytes) != ed25519.PublicKeySize {
			continue
		}
		pub := ed25519.PublicKey(mBytes)
		mc := m
		isRoot := len(rootPubBytes) == ed25519.PublicKeySize && bytes.Equal(rootPubBytes, mBytes)
		idx[string(mBytes)] = &syncCaller{
			pub:    pub,
			pubB64: strings.TrimSpace(m.PubKey),
			hostID: connectproto.DeriveHostID(pub),
			role:   m.Role,
			isRoot: isRoot,
			member: &mc,
		}
	}
	if len(rootPubBytes) == ed25519.PublicKeySize {
		if _, exists := idx[string(rootPubBytes)]; !exists {
			idx[string(rootPubBytes)] = &syncCaller{
				pub:    ed25519.PublicKey(rootPubBytes),
				pubB64: strings.TrimSpace(e.group.SpacePubKey),
				hostID: "root",
				role:   "root",
				isRoot: true,
			}
		}
	}
	e.memberByPub = idx
}

func (e *syncSpaceEntry) resolveCallerRLocked(pub ed25519.PublicKey, pubB64 string) (*syncCaller, error) {
	if e.memberByPub != nil {
		c, ok := e.memberByPub[string(pub)]
		if !ok || c == nil {
			return nil, errSyncForbidden
		}
		if c.pubB64 == pubB64 {
			return c, nil
		}
		cp := *c
		cp.pubB64 = pubB64
		return &cp, nil
	}
	return resolveCallerInGroup(e.group, pub, pubB64)
}

func (e *syncSpaceEntry) ensureDirLocked(dir string) error {
	if e.knownDirs != nil {
		if _, ok := e.knownDirs[dir]; ok {
			return nil
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if e.knownDirs == nil {
		e.knownDirs = make(map[string]struct{}, 16)
	}
	e.knownDirs[dir] = struct{}{}
	return nil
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

func (e *syncSpaceEntry) resetPrefixVersionsLocked() {
	e.hostsVersion = 0
	e.perHostVersion = nil
	e.perHostOpsVersion = nil
	e.perHostSnapVersion = nil
	e.blobsVersion = 0
	e.leasesVersion = 0
}

func (e *syncSpaceEntry) bumpKeyVersionLocked(key string) {
	e.listVersion++
	switch {
	case strings.HasPrefix(key, "leases/"):
		e.leasesVersion++
	case strings.HasPrefix(key, "blobs/"):
		e.blobsVersion++
	case strings.HasPrefix(key, "hosts/"):
		e.hostsVersion++
		rest := strings.TrimPrefix(key, "hosts/")
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			hid := rest[:slash]
			sub := rest[slash+1:]
			if e.perHostVersion == nil {
				e.perHostVersion = make(map[string]uint64)
			}
			e.perHostVersion[hid]++
			switch {
			case strings.HasPrefix(sub, "ops/"):
				if e.perHostOpsVersion == nil {
					e.perHostOpsVersion = make(map[string]uint64)
				}
				e.perHostOpsVersion[hid]++
			case strings.HasPrefix(sub, "snapshots/"):
				if e.perHostSnapVersion == nil {
					e.perHostSnapVersion = make(map[string]uint64)
				}
				e.perHostSnapVersion[hid]++
			}
		}
	}
}

func (e *syncSpaceEntry) versionForPrefixRLocked(prefix string) uint64 {
	base := e.baseVersion
	if base == 0 {
		base = 1
	}
	switch {
	case strings.HasPrefix(prefix, "leases/"):
		return base + e.leasesVersion
	case strings.HasPrefix(prefix, "blobs/"):
		return base + e.blobsVersion
	case strings.HasPrefix(prefix, "hosts/"):
		rest := strings.TrimPrefix(prefix, "hosts/")
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			hid := rest[:slash]
			sub := rest[slash+1:]
			switch {
			case strings.HasPrefix(sub, "ops/"):
				return base + e.perHostOpsVersion[hid]
			case strings.HasPrefix(sub, "snapshots/"):
				return base + e.perHostSnapVersion[hid]
			default:
				return base + e.perHostVersion[hid]
			}
		}
		return base + e.hostsVersion
	default:
		if e.listVersion == 0 {
			return base
		}
		return e.listVersion
	}
}

func (e *syncSpaceEntry) rebuildSortedKeysLocked() {
	keys := make([]string, 0, len(e.objects))
	for k := range e.objects {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	e.sortedKeys = keys
	e.sortedDirty = false
}

func (e *syncSpaceEntry) indexPutLocked(meta syncObjectMeta) {
	if !e.objectsLoaded {
		return
	}
	if e.objects == nil {
		e.objects = make(map[string]syncObjectMeta)
	}
	isLease := strings.HasPrefix(meta.Key, "leases/")
	if old, exists := e.objects[meta.Key]; exists {
		e.usedBytes -= old.Size
		if isLease {
			e.activeLeaseBytes -= old.Size
		}
	} else {
		classifyObjectCategory(meta.Key, &e.breakdown, 1)
		if isLease {
			e.activeLeaseCount++
		}
		e.sortedDirty = true
	}
	e.objects[meta.Key] = meta
	e.usedBytes += meta.Size
	if isLease {
		e.activeLeaseBytes += meta.Size
	}
	e.bumpKeyVersionLocked(meta.Key)
}

func (e *syncSpaceEntry) indexDeleteLocked(key string) bool {
	if !e.objectsLoaded {
		return false
	}
	if old, exists := e.objects[key]; exists {
		e.usedBytes -= old.Size
		classifyObjectCategory(key, &e.breakdown, -1)
		if strings.HasPrefix(key, "leases/") {
			e.activeLeaseCount--
			e.activeLeaseBytes -= old.Size
			if e.activeLeaseCount < 0 {
				e.activeLeaseCount = 0
			}
			if e.activeLeaseBytes < 0 {
				e.activeLeaseBytes = 0
			}
		}
		delete(e.objects, key)
		e.sortedDirty = true
		e.bumpKeyVersionLocked(key)
		return true
	}
	return false
}

func (e *syncSpaceEntry) wouldExceedSubscriberCap(hostID string) bool {
	e.subMu.RLock()
	defer e.subMu.RUnlock()
	if len(e.subs) < MaxWSSubscribersPerSpace {
		return false
	}
	sameHost := 0
	for existing := range e.subs {
		if existing.hostID == hostID {
			sameHost++
		}
	}
	evictCount := sameHost - (MaxWSSubscribersPerHost - 1)
	if evictCount < 0 {
		evictCount = 0
	}
	return len(e.subs)-evictCount+1 > MaxWSSubscribersPerSpace
}

// addSubscriber registers a WebSocket subscriber, enforcing per-host (evicting oldest for same hostID)
// and per-space caps. Returns evicted subscribers to close outside locks and whether registration succeeded.
func (e *syncSpaceEntry) addSubscriber(sub *syncWSSubscriber) ([]*syncWSSubscriber, bool) {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	if e.subs == nil {
		e.subs = make(map[*syncWSSubscriber]struct{})
	}
	var sameHost []*syncWSSubscriber
	for existing := range e.subs {
		if existing.hostID == sub.hostID {
			sameHost = append(sameHost, existing)
		}
	}
	evictCount := len(sameHost) - (MaxWSSubscribersPerHost - 1)
	if evictCount < 0 {
		evictCount = 0
	}
	if len(e.subs)-evictCount+1 > MaxWSSubscribersPerSpace {
		return nil, false
	}
	var evicted []*syncWSSubscriber
	if evictCount > 0 {
		sort.Slice(sameHost, func(i, j int) bool {
			return sameHost[i].seq < sameHost[j].seq
		})
		evicted = make([]*syncWSSubscriber, 0, evictCount)
		for i := 0; i < evictCount; i++ {
			delete(e.subs, sameHost[i])
			evicted = append(evicted, sameHost[i])
		}
	}
	e.subSeq++
	sub.seq = e.subSeq
	e.subs[sub] = struct{}{}
	return evicted, true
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
	syncReplay    *connectproto.ReplayGuard

	mu               sync.RWMutex
	registrationMode string
	invites          map[string]*SyncInviteToken
	spaces           map[string]*syncSpaceEntry

	globalReqs        rolling24hCounter
	globalListReqs    rolling24hCounter
	globalLeaseReqs   rolling24hCounter
	globalObjectReqs  rolling24hCounter
	globalRateLimits  rolling24hCounter
	globalErrors      rolling24hCounter
	diskScanCount          atomic.Int64
	diskFullWalkCount      atomic.Int64
	indexManifestHits      atomic.Int64
	putFastPathRejectCount atomic.Int64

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
		syncReplay:       connectproto.NewReplayGuard(connectproto.MaxClockSkewMs),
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
		if !e.deleted {
			if e.objectsLoaded && e.walOps > 0 {
				_ = st.compactSpaceIndexLocked(e)
			} else {
				e.closeWALFileLocked()
			}
			if e.leaseMetaDirty || e.lastActiveUnixNs.Load() > e.lastMetaFlushNs.Load() {
				e.syncLastActiveFromAtomicLocked()
				if err := st.saveSpaceMetaLocked(e.meta); err == nil {
					e.lastMetaFlushNs.Store(e.meta.LastActiveAt.UnixNano())
					e.leaseMetaDirty = false
				}
			}
		} else {
			e.closeWALFileLocked()
		}
		e.mu.Unlock()
		e.closeAllSubscribers()
	}
	return nil
}

// closeWALFilesWithoutCompaction closes open WAL file descriptors without compacting _index.json,
// faithfully simulating OS FD cleanup after SIGKILL in crash-recovery tests on Windows.
func (st *syncStore) closeWALFilesWithoutCompaction() {
	if st == nil {
		return
	}
	st.mu.RLock()
	entries := make([]*syncSpaceEntry, 0, len(st.spaces))
	for _, e := range st.spaces {
		entries = append(entries, e)
	}
	st.mu.RUnlock()
	for _, e := range entries {
		e.mu.Lock()
		e.closeWALFileLocked()
		e.mu.Unlock()
	}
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

func (st *syncStore) spaceIndexPath(spaceID string) string {
	return filepath.Join(st.spaceDir(spaceID), syncSpaceIndexFilename)
}

func (st *syncStore) spaceIndexWALPath(spaceID string) string {
	return filepath.Join(st.spaceDir(spaceID), syncSpaceIndexWALFilename)
}

func (st *syncStore) appendIndexWALLocked(e *syncSpaceEntry, entry syncIndexWALEntry) error {
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if e.walFile == nil {
		walPath := st.spaceIndexWALPath(e.spaceID)
		f, err := os.OpenFile(walPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		e.walFile = f
	}
	if _, wErr := e.walFile.Write(line); wErr != nil {
		e.closeWALFileLocked()
		return wErr
	}
	return nil
}

func (st *syncStore) compactSpaceIndexLocked(e *syncSpaceEntry) error {
	if !e.objectsLoaded {
		e.closeWALFileLocked()
		return nil
	}
	if err := st.saveSpaceIndexLocked(e); err != nil {
		return err
	}
	e.closeWALFileLocked()
	_ = os.Remove(st.spaceIndexWALPath(e.spaceID))
	e.walOps = 0
	e.walFirstWrite = time.Time{}
	return nil
}

func (st *syncStore) recordIndexPutLocked(e *syncSpaceEntry, meta syncObjectMeta, now time.Time, forceCompact bool) error {
	if !e.objectsLoaded {
		return nil
	}
	if forceCompact {
		return st.compactSpaceIndexLocked(e)
	}
	err := st.appendIndexWALLocked(e, syncIndexWALEntry{
		Op:      "+",
		Key:     meta.Key,
		Size:    meta.Size,
		ETag:    meta.ETag,
		ModUnix: meta.ModTime.UTC().UnixNano(),
	})
	if err != nil {
		return st.compactSpaceIndexLocked(e)
	}
	if e.walOps == 0 {
		e.walFirstWrite = now
	}
	e.walOps++
	if e.walOps >= syncIndexWALCompactOps || (!e.walFirstWrite.IsZero() && now.Sub(e.walFirstWrite) >= syncIndexWALCompactMaxAge) {
		return st.compactSpaceIndexLocked(e)
	}
	return nil
}

func (st *syncStore) recordIndexDeleteLocked(e *syncSpaceEntry, key string, now time.Time) error {
	if !e.objectsLoaded {
		return nil
	}
	err := st.appendIndexWALLocked(e, syncIndexWALEntry{
		Op:  "-",
		Key: key,
	})
	if err != nil {
		return st.compactSpaceIndexLocked(e)
	}
	if e.walOps == 0 {
		e.walFirstWrite = now
	}
	e.walOps++
	if e.walOps >= syncIndexWALCompactOps || (!e.walFirstWrite.IsZero() && now.Sub(e.walFirstWrite) >= syncIndexWALCompactMaxAge) {
		return st.compactSpaceIndexLocked(e)
	}
	return nil
}

func writeTempFileInDir(dir string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, ".starhelm-tmp-*")
	if err != nil {
		return "", err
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
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	cleanup = false
	return tmpName, nil
}

func writeNewFileExcl(fullPath string, data []byte) error {
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, wErr := f.Write(data); wErr != nil {
		_ = f.Close()
		_ = os.Remove(fullPath)
		return wErr
	}
	if cErr := f.Close(); cErr != nil {
		_ = os.Remove(fullPath)
		return cErr
	}
	return nil
}

func (st *syncStore) saveSpaceIndexLocked(e *syncSpaceEntry) error {
	if !e.objectsLoaded {
		return nil
	}
	objs := make([]syncObjectMeta, 0, len(e.objects))
	for _, meta := range e.objects {
		objs = append(objs, meta)
	}
	groupMeta := e.objects["group.json"]
	idx := syncSpaceIndexFile{
		Version:     syncSpaceIndexVersion,
		SpaceID:     e.spaceID,
		GroupEpoch:  e.group.Epoch,
		GroupETag:   groupMeta.ETag,
		GroupSize:   groupMeta.Size,
		ListVersion: e.listVersion,
		Objects:     objs,
	}
	raw, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	return atomicWriteFile(st.spaceIndexPath(e.spaceID), raw, 0o600)
}

func (st *syncStore) tryLoadSpaceIndexLocked(e *syncSpaceEntry, nowMs int64) bool {
	raw, err := os.ReadFile(st.spaceIndexPath(e.spaceID))
	if err != nil {
		return false
	}
	var idx syncSpaceIndexFile
	if err := json.Unmarshal(raw, &idx); err != nil {
		return false
	}
	if idx.Version != syncSpaceIndexVersion || idx.SpaceID != e.spaceID || idx.GroupEpoch != e.group.Epoch {
		return false
	}
	objects := make(map[string]syncObjectMeta, len(idx.Objects))
	for _, meta := range idx.Objects {
		if meta.Key == "" || isReservedSpaceIndexFile(meta.Key) || meta.ETag == "" || meta.Size < 0 {
			return false
		}
		if _, dup := objects[meta.Key]; dup {
			return false
		}
		objects[meta.Key] = meta
	}

	walCount := 0
	walPutKeys := make(map[string]struct{})
	walDeleteKeys := make(map[string]struct{})
	walRaw, walErr := os.ReadFile(st.spaceIndexWALPath(e.spaceID))
	if walErr == nil {
		for _, rawLine := range bytes.Split(walRaw, []byte{'\n'}) {
			line := bytes.TrimSpace(rawLine)
			if len(line) == 0 {
				continue
			}
			var we syncIndexWALEntry
			if err := json.Unmarshal(line, &we); err != nil {
				return false
			}
			if we.Key == "" || isReservedSpaceIndexFile(we.Key) {
				return false
			}
			switch we.Op {
			case "+":
				if we.ETag == "" || we.Size < 0 {
					return false
				}
				var modTime time.Time
				if we.ModUnix > 0 {
					modTime = time.Unix(0, we.ModUnix).UTC()
				}
				objects[we.Key] = syncObjectMeta{
					Key:     we.Key,
					Size:    we.Size,
					ETag:    we.ETag,
					ModTime: modTime,
				}
				walPutKeys[we.Key] = struct{}{}
				delete(walDeleteKeys, we.Key)
				walCount++
			case "-":
				delete(objects, we.Key)
				delete(walPutKeys, we.Key)
				walDeleteKeys[we.Key] = struct{}{}
				walCount++
			default:
				return false
			}
		}
		// Verify final WAL-added objects exist on disk with matching sizes AND SHA-256 ETags
		// (handles SIGKILL between pre-rename WAL and os.Rename, including same-size overwrites).
		for key := range walPutKeys {
			meta := objects[key]
			fullPath, pErr := st.objectFullPath(e.spaceID, key)
			if pErr != nil {
				return false
			}
			fi, sErr := os.Stat(fullPath)
			if sErr != nil {
				if errors.Is(sErr, os.ErrNotExist) {
					delete(objects, key)
					continue
				}
				return false
			}
			if fi.Size() != meta.Size {
				return false
			}
			diskETag, hErr := sha256FileHex(fullPath)
			if hErr != nil || diskETag != meta.ETag {
				return false
			}
		}
		// Verify final WAL-deleted objects are absent on disk
		// (handles SIGKILL between pre-remove WAL and os.Remove by falling back to a full disk walk).
		for key := range walDeleteKeys {
			fullPath, pErr := st.objectFullPath(e.spaceID, key)
			if pErr != nil {
				return false
			}
			if _, sErr := os.Stat(fullPath); sErr == nil || !errors.Is(sErr, os.ErrNotExist) {
				return false
			}
		}
	} else if !errors.Is(walErr, os.ErrNotExist) {
		return false
	}

	groupMeta, hasGroup := objects["group.json"]
	if !hasGroup {
		return false
	}
	if e.bootGroupETag != "" {
		if groupMeta.ETag != e.bootGroupETag || groupMeta.Size != e.bootGroupSize {
			return false
		}
	} else if idx.GroupETag != "" && (groupMeta.ETag != idx.GroupETag || groupMeta.Size != idx.GroupSize) {
		return false
	}

	var totalBytes int64
	var breakdown SyncObjectBreakdown
	activeLeaseCount := 0
	var activeLeaseBytes int64
	for _, meta := range objects {
		totalBytes += meta.Size
		classifyObjectCategory(meta.Key, &breakdown, 1)
		if strings.HasPrefix(meta.Key, "leases/") {
			activeLeaseCount++
			activeLeaseBytes += meta.Size
		}
	}

	e.objects = objects
	e.sortedKeys = nil
	e.sortedDirty = true
	e.usedBytes = totalBytes
	e.breakdown = breakdown
	e.activeLeaseCount = activeLeaseCount
	e.activeLeaseBytes = activeLeaseBytes
	e.walOps = walCount
	if walCount > 0 {
		e.walFirstWrite = st.nowFn().UTC()
	} else {
		e.walFirstWrite = time.Time{}
	}
	nextVer := idx.ListVersion + uint64(walCount)
	if nextVer == 0 {
		nextVer = 1
	}
	nextVer++
	e.baseVersion = nextVer
	e.listVersion = nextVer
	e.resetPrefixVersionsLocked()
	e.objectsLoaded = true
	st.sweepSpaceLeasesLocked(e, nowMs)
	st.indexManifestHits.Add(1)
	return true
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
			spaceID:       spaceID,
			group:         grp,
			meta:          meta,
			baseVersion:   1,
			listVersion:   1,
			bootGroupETag: sha256Hex(groupBytes),
			bootGroupSize: int64(len(groupBytes)),
			subs:          make(map[*syncWSSubscriber]struct{}),
		}
		entry.rebuildMemberIndexLocked()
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
		if !e.deleted {
			removed += st.sweepSpaceLeasesLocked(e, nowMs)
		}
		e.mu.Unlock()
	}
	return removed
}

func (st *syncStore) sweepSpaceLeasesLocked(e *syncSpaceEntry, nowMs int64) int {
	if len(e.meta.LeaseExpiries) == 0 {
		return 0
	}
	var expiredKeys []string
	for key, expMs := range e.meta.LeaseExpiries {
		if expMs <= 0 || nowMs >= expMs {
			expiredKeys = append(expiredKeys, key)
		}
	}
	if len(expiredKeys) == 0 {
		return 0
	}
	now := st.nowFn().UTC()
	removed := 0
	needCompact := false
	hasDiskIndex := false
	if !e.objectsLoaded {
		if _, statErr := os.Stat(st.spaceIndexPath(e.spaceID)); statErr == nil {
			hasDiskIndex = true
		}
	}
	for _, key := range expiredKeys {
		full, pathErr := st.objectFullPath(e.spaceID, key)
		if pathErr != nil {
			continue
		}
		preLoggedWAL := false
		if e.objectsLoaded {
			if _, exists := e.objects[key]; exists {
				if wErr := st.appendIndexWALLocked(e, syncIndexWALEntry{
					Op:  "-",
					Key: key,
				}); wErr == nil {
					preLoggedWAL = true
				} else {
					needCompact = true
				}
			}
		} else if hasDiskIndex {
			if wErr := st.appendIndexWALLocked(e, syncIndexWALEntry{
				Op:  "-",
				Key: key,
			}); wErr != nil {
				// Avoid leaving a stale _index.json that would resurrect the swept lease on lazy load.
				e.closeWALFileLocked()
				_ = os.Remove(st.spaceIndexPath(e.spaceID))
				hasDiskIndex = false
			}
		}
		rmErr := os.Remove(full)
		if rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			// Preserve LeaseExpiries and in-memory index state so a later sweep retries cleanly.
			if e.objectsLoaded && preLoggedWAL {
				needCompact = true
			}
			continue
		}
		removed++
		if e.objectsLoaded {
			if e.indexDeleteLocked(key) && preLoggedWAL {
				if e.walOps == 0 {
					e.walFirstWrite = now
				}
				e.walOps++
				if e.walOps >= syncIndexWALCompactOps || (!e.walFirstWrite.IsZero() && now.Sub(e.walFirstWrite) >= syncIndexWALCompactMaxAge) {
					needCompact = true
				}
			}
		} else {
			e.bumpKeyVersionLocked(key)
		}
		delete(e.meta.LeaseExpiries, key)
	}
	if e.objectsLoaded {
		if needCompact {
			_ = st.compactSpaceIndexLocked(e)
		}
	} else {
		e.closeWALFileLocked()
	}
	if removed > 0 {
		e.syncLastActiveFromAtomicLocked()
		if err := st.saveSpaceMetaLocked(e.meta); err == nil {
			e.lastMetaFlushNs.Store(now.UnixNano())
			e.leaseMetaDirty = false
		}
	}
	return removed
}

func hasExpiredLeasesRLocked(e *syncSpaceEntry, nowMs int64) bool {
	for _, expMs := range e.meta.LeaseExpiries {
		if expMs <= 0 || nowMs >= expMs {
			return true
		}
	}
	return false
}

func (st *syncStore) loadSpaceObjectsLocked(e *syncSpaceEntry, nowMs int64) error {
	st.diskScanCount.Add(1)
	if st.tryLoadSpaceIndexLocked(e, nowMs) {
		return nil
	}
	st.diskFullWalkCount.Add(1)
	st.sweepSpaceLeasesLocked(e, nowMs)

	base := st.spaceDir(e.spaceID)
	objects := make(map[string]syncObjectMeta)
	var totalBytes int64
	var breakdown SyncObjectBreakdown
	activeLeaseCount := 0
	var activeLeaseBytes int64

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
		if isReservedSpaceIndexFile(key) {
			return nil
		}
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
		if strings.HasPrefix(key, "leases/") {
			activeLeaseCount++
			activeLeaseBytes += size
		}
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
	e.sortedKeys = nil
	e.sortedDirty = true
	e.usedBytes = totalBytes
	e.breakdown = breakdown
	e.activeLeaseCount = activeLeaseCount
	e.activeLeaseBytes = activeLeaseBytes
	if e.listVersion == 0 {
		e.listVersion = 1
	} else {
		e.listVersion++
	}
	e.baseVersion = e.listVersion
	e.resetPrefixVersionsLocked()
	e.objectsLoaded = true
	_ = st.compactSpaceIndexLocked(e)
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
	sweptOnce := false
	for {
		e.mu.RLock()
		if e.deleted {
			e.mu.RUnlock()
			return errSyncSpaceNotFound
		}
		if e.objectsLoaded && (sweptOnce || !hasExpiredLeasesRLocked(e, nowMs)) {
			return nil
		}
		e.mu.RUnlock()

		e.mu.Lock()
		if e.deleted {
			e.mu.Unlock()
			return errSyncSpaceNotFound
		}
		if !e.objectsLoaded {
			if err := st.loadSpaceObjectsLocked(e, nowMs); err != nil {
				e.mu.Unlock()
				return err
			}
			sweptOnce = true
		} else if !sweptOnce && hasExpiredLeasesRLocked(e, nowMs) {
			st.sweepSpaceLeasesLocked(e, nowMs)
			sweptOnce = true
		}
		e.mu.Unlock()
	}
}

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
			continue
		}
		if i > start {
			dst = append(dst, s[start:i]...)
		}
		switch c {
		case '"':
			dst = append(dst, `\"`...)
		case '\\':
			dst = append(dst, `\\`...)
		case '\n':
			dst = append(dst, `\n`...)
		case '\r':
			dst = append(dst, `\r`...)
		case '\t':
			dst = append(dst, `\t`...)
		default:
			const hexChars = "0123456789abcdef"
			dst = append(dst, `\u00`...)
			dst = append(dst, hexChars[c>>4], hexChars[c&0x0f])
		}
		start = i + 1
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	dst = append(dst, '"')
	return dst
}

func encodeListResponseJSON(e *syncSpaceEntry, prefix, after string, usedBytes, quotaBytes int64) []byte {
	keys := e.sortedKeys
	startKey := prefix
	if after > startKey {
		startKey = after
	}
	startIdx := 0
	if startKey != "" {
		startIdx = sort.SearchStrings(keys, startKey)
	}

	buf := syncListBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	b := buf.AvailableBuffer()
	b = append(b, `{"objects":[`...)
	first := true
	for i := startIdx; i < len(keys); i++ {
		k := keys[i]
		if prefix != "" && !strings.HasPrefix(k, prefix) {
			break
		}
		if after != "" && k <= after {
			continue
		}
		meta, ok := e.objects[k]
		if !ok {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = append(b, `{"key":`...)
		b = appendJSONString(b, meta.Key)
		b = append(b, `,"size":`...)
		b = strconv.AppendInt(b, meta.Size, 10)
		b = append(b, `,"etag":`...)
		b = appendJSONString(b, meta.ETag)
		b = append(b, `,"modTime":"`...)
		b = meta.ModTime.AppendFormat(b, time.RFC3339Nano)
		b = append(b, `"}`...)
	}
	b = append(b, `],"usedBytes":`...)
	b = strconv.AppendInt(b, usedBytes, 10)
	b = append(b, `,"quotaBytes":`...)
	b = strconv.AppendInt(b, quotaBytes, 10)
	b = append(b, '}')

	out := make([]byte, len(b))
	copy(out, b)
	buf.Reset()
	syncListBufPool.Put(buf)
	return out
}

func gzipBytesPooled(raw []byte) ([]byte, bool) {
	buf := syncListBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	gw := syncListGzipPool.Get().(*gzip.Writer)
	gw.Reset(buf)
	_, wErr := gw.Write(raw)
	cErr := gw.Close()
	gw.Reset(io.Discard)
	syncListGzipPool.Put(gw)
	if wErr != nil || cErr != nil {
		buf.Reset()
		syncListBufPool.Put(buf)
		return nil, false
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	buf.Reset()
	syncListBufPool.Put(buf)
	return out, true
}

func (st *syncStore) listSpaceObjectsEncoded(e *syncSpaceEntry, prefix, after, ifNoneMatch string, wantGzip bool, now time.Time) (payload []byte, isGzip bool, listETag string, notModified bool, err error) {
	nowMs := now.UnixMilli()
	for {
		if err := st.acquireSpaceRLockReady(e, nowMs); err != nil {
			return nil, false, "", false, err
		}
		ver := e.versionForPrefixRLocked(prefix)
		etag := fmt.Sprintf(`W/"v%d:%s:%s"`, ver, prefix, after)
		if ifNoneMatch != "" && (strings.TrimSpace(ifNoneMatch) == etag || etagMatchesHeader(ifNoneMatch, etag)) {
			e.mu.RUnlock()
			return nil, false, etag, true, nil
		}
		if e.sortedDirty {
			e.mu.RUnlock()
			e.mu.Lock()
			if e.deleted {
				e.mu.Unlock()
				return nil, false, "", false, errSyncSpaceNotFound
			}
			if e.objectsLoaded && e.sortedDirty {
				e.rebuildSortedKeysLocked()
			}
			e.mu.Unlock()
			continue
		}

		usedBytes := e.usedBytes
		quotaBytes := e.meta.QuotaBytes
		if quotaBytes <= 0 {
			quotaBytes = domain.DefaultSyncQuotaBytes
		}
		ck := syncListCacheKey{
			prefix:     prefix,
			after:      after,
			ver:        ver,
			usedBytes:  usedBytes,
			quotaBytes: quotaBytes,
		}

		e.listCacheMu.Lock()
		cached := e.listCache[ck]
		var rawJSON, gzJSON []byte
		if cached != nil {
			rawJSON = cached.rawJSON
			gzJSON = cached.gzipJSON
		}
		e.listCacheMu.Unlock()

		if rawJSON == nil {
			rawJSON = encodeListResponseJSON(e, prefix, after, usedBytes, quotaBytes)
		}
		e.mu.RUnlock()

		if wantGzip && len(rawJSON) > 1024 {
			if gzJSON == nil {
				if gz, ok := gzipBytesPooled(rawJSON); ok {
					gzJSON = gz
				}
			}
		}

		e.listCacheMu.Lock()
		if e.listCache == nil {
			e.listCache = make(map[syncListCacheKey]*syncCachedListResp, syncListCacheMaxEntries)
		}
		if existing := e.listCache[ck]; existing != nil {
			if existing.gzipJSON == nil && gzJSON != nil {
				existing.gzipJSON = gzJSON
			}
		} else {
			if len(e.listCache) >= syncListCacheMaxEntries && len(e.listOrder) > 0 {
				oldest := e.listOrder[0]
				e.listOrder = e.listOrder[1:]
				delete(e.listCache, oldest)
			}
			e.listCache[ck] = &syncCachedListResp{
				rawJSON:  rawJSON,
				gzipJSON: gzJSON,
			}
			e.listOrder = append(e.listOrder, ck)
		}
		e.listCacheMu.Unlock()

		if wantGzip && gzJSON != nil {
			return gzJSON, true, etag, false, nil
		}
		return rawJSON, false, etag, false, nil
	}
}

func (st *syncStore) listSpaceObjects(e *syncSpaceEntry, prefix, after, ifNoneMatch string, now time.Time) ([]SyncObjectInfo, int64, int64, string, bool, error) {
	nowMs := now.UnixMilli()
	for {
		if err := st.acquireSpaceRLockReady(e, nowMs); err != nil {
			return nil, 0, 0, "", false, err
		}
		ver := e.versionForPrefixRLocked(prefix)
		etag := fmt.Sprintf(`W/"v%d:%s:%s"`, ver, prefix, after)
		if ifNoneMatch != "" && (strings.TrimSpace(ifNoneMatch) == etag || etagMatchesHeader(ifNoneMatch, etag)) {
			e.mu.RUnlock()
			return nil, 0, 0, etag, true, nil
		}
		if e.sortedDirty {
			e.mu.RUnlock()
			e.mu.Lock()
			if e.objectsLoaded && e.sortedDirty {
				e.rebuildSortedKeysLocked()
			}
			e.mu.Unlock()
			continue
		}

		keys := e.sortedKeys
		startKey := prefix
		if after > startKey {
			startKey = after
		}
		startIdx := 0
		if startKey != "" {
			startIdx = sort.SearchStrings(keys, startKey)
		}

		initCap := 16
		if prefix == "" && len(keys)-startIdx > initCap {
			initCap = len(keys) - startIdx
		}
		objects := make([]SyncObjectInfo, 0, initCap)
		for i := startIdx; i < len(keys); i++ {
			k := keys[i]
			if prefix != "" && !strings.HasPrefix(k, prefix) {
				break
			}
			if after != "" && k <= after {
				continue
			}
			if meta, ok := e.objects[k]; ok {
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
		return objects, usedBytes, quotaBytes, etag, false, nil
	}
}

func (st *syncStore) maybeFlushLeaseMetaLocked(e *syncSpaceEntry, now time.Time) {
	if e.deleted {
		return
	}
	lastNs := e.lastMetaFlushNs.Load()
	if lastNs > 0 && now.Sub(time.Unix(0, lastNs)) < syncLeaseMetaFlushInterval {
		return
	}
	e.syncLastActiveFromAtomicLocked()
	if err := st.saveSpaceMetaLocked(e.meta); err == nil {
		e.lastMetaFlushNs.Store(now.UTC().UnixNano())
		e.leaseMetaDirty = false
	}
}

func (st *syncStore) maybeFlushSpaceMetaLocked(e *syncSpaceEntry, now time.Time) {
	if e.deleted {
		return
	}
	interval := DefaultMetaFlushInterval
	if e.leaseMetaDirty {
		interval = syncLeaseMetaFlushInterval
	}
	lastNs := e.lastMetaFlushNs.Load()
	if lastNs > 0 && now.Sub(time.Unix(0, lastNs)) < interval {
		return
	}
	e.syncLastActiveFromAtomicLocked()
	if err := st.saveSpaceMetaLocked(e.meta); err == nil {
		e.lastMetaFlushNs.Store(now.UTC().UnixNano())
		e.leaseMetaDirty = false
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

	if existing, exists := st.spaces[spaceID]; exists {
		if existing.deleting.Load() {
			return SyncSpaceInitResponse{}, errSyncSpaceDeleting
		}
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
		if usedInvite != nil {
			usedInvite.UsedAt = nil
			usedInvite.UsedBySpaceID = ""
			_ = st.saveAdminStateLocked()
		}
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
		sortedKeys:    []string{"group.json"},
		sortedDirty:   false,
		usedBytes:     groupSize,
		breakdown:     SyncObjectBreakdown{Other: 1, Total: 1},
		baseVersion:   1,
		listVersion:   1,
		bootGroupETag: etag,
		bootGroupSize: groupSize,
		subs:          make(map[*syncWSSubscriber]struct{}),
	}
	entry.rebuildMemberIndexLocked()
	_ = st.compactSpaceIndexLocked(entry)
	entry.lastActiveUnixNs.Store(now.UnixNano())
	entry.lastMetaFlushNs.Store(now.UnixNano())
	entry.reqs24h.Inc(now)
	st.spaces[spaceID] = entry
	st.globalReqs.Inc(now)
	st.globalObjectReqs.Inc(now)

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
	clearDeadline := withBodyReadDeadline(w, defaultBodyReadDeadline)
	body, err := io.ReadAll(io.LimitReader(r.Body, connectproto.MaxHTTPBodyBytes+1))
	if err != nil {
		s.syncStore.globalErrors.Inc(now)
		if os.IsTimeout(err) {
			w.Header().Set("Connection", "close")
			writeJSON(w, http.StatusRequestTimeout, map[string]any{"error": "request body read timeout", "code": "request_timeout"})
			return
		}
		clearDeadline()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "failed to read body", "code": "bad_request"})
		return
	}
	clearDeadline()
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
		case errors.Is(err, errSyncSpaceDeleting):
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "space_deleting"})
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

type syncParsedAuth struct {
	entry     *syncSpaceEntry
	caller    *syncCaller
	pub       ed25519.PublicKey
	pubB64    string
	sigBytes  []byte
	tsMs      int64
	nonce     string
	signedURI string
}

// precheckSyncPutAuth validates required headers, clock skew, key/signature format,
// space existence, and group membership before reading potentially large PUT bodies into RAM.
// It returns parsed auth metadata so handleSyncPutObject never parses headers or decodes keys twice.
// It does not consume replay nonces; full Ed25519 signature + replay verification still runs after reading the body.
func (s *Server) precheckSyncPutAuth(r *http.Request, spaceID string) (*syncParsedAuth, int, map[string]any) {
	pubB64 := strings.TrimSpace(r.Header.Get("X-StarHelm-Pub"))
	tsStr := strings.TrimSpace(r.Header.Get("X-StarHelm-Ts"))
	nonce := strings.TrimSpace(r.Header.Get("X-StarHelm-Nonce"))
	sigB64 := strings.TrimSpace(r.Header.Get("X-StarHelm-Sig"))

	tsMs, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil || pubB64 == "" || nonce == "" || sigB64 == "" {
		return nil, http.StatusUnauthorized, map[string]any{
			"error": "missing sync auth headers",
			"code":  "unauthorized",
		}
	}

	nowMs := s.nowMs()
	if err := s.syncStore.syncReplay.ValidateClock(nowMs, tsMs); err != nil {
		return nil, http.StatusUnauthorized, map[string]any{
			"error":        "clock_skew",
			"code":         "clock_skew",
			"serverTimeMs": nowMs,
		}
	}

	pubBytes, err := connectproto.DecodeB64(pubB64)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return nil, http.StatusForbidden, map[string]any{
			"error": "invalid public key",
			"code":  "invalid_signature",
		}
	}
	sigBytes, err := connectproto.DecodeB64(sigB64)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return nil, http.StatusForbidden, map[string]any{
			"error": "invalid signature",
			"code":  "invalid_signature",
		}
	}

	entry := s.syncStore.getSpace(spaceID)
	if entry == nil {
		return nil, http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		}
	}

	pub := ed25519.PublicKey(pubBytes)
	entry.mu.RLock()
	if entry.deleted {
		entry.mu.RUnlock()
		return nil, http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		}
	}
	caller, memberErr := entry.resolveCallerRLocked(pub, pubB64)
	entry.mu.RUnlock()
	if memberErr != nil {
		return nil, http.StatusForbidden, map[string]any{
			"error": "not a member of space",
			"code":  "forbidden",
		}
	}
	return &syncParsedAuth{
		entry:     entry,
		caller:    caller,
		pub:       pub,
		pubB64:    pubB64,
		sigBytes:  sigBytes,
		tsMs:      tsMs,
		nonce:     nonce,
		signedURI: CanonicalSyncRequestURI(r.URL.RequestURI()),
	}, 0, nil
}

func (s *Server) completeSyncPutAuth(r *http.Request, spaceID string, parsed *syncParsedAuth, bodyHash string) (int, map[string]any) {
	nowMs := s.nowMs()
	if err := s.syncStore.syncReplay.ValidateClock(nowMs, parsed.tsMs); err != nil {
		s.runtimeEvents.Record("warn", "replay", clientIP(r), "clock_skew", fmt.Sprintf("Sync auth clock skew on space %s", spaceID))
		return http.StatusUnauthorized, map[string]any{
			"error":        "clock_skew",
			"code":         "clock_skew",
			"serverTimeMs": nowMs,
		}
	}
	msg := syncAuthMessageWithBodyHash(r.Method, parsed.signedURI, bodyHash, parsed.tsMs, parsed.nonce)
	if !ed25519.Verify(parsed.pub, msg, parsed.sigBytes) {
		s.runtimeEvents.Record("warn", "auth", clientIP(r), "invalid_signature", fmt.Sprintf("Sync signature verification failed on space %s", spaceID))
		return http.StatusForbidden, map[string]any{
			"error": "signature verification failed",
			"code":  "invalid_signature",
		}
	}
	// Record replay nonce strictly AFTER membership + Ed25519 signature verification succeed.
	replayKey := "sync:" + spaceID + ":" + parsed.nonce
	if len(replayKey) > 128 {
		replayKey = "sync:" + sha256Hex([]byte(spaceID+":"+parsed.nonce))
	}
	if err := s.syncStore.syncReplay.CheckAt(nowMs, parsed.tsMs, replayKey); err != nil {
		if errors.Is(err, connectproto.ErrClockSkew) {
			s.runtimeEvents.Record("warn", "replay", clientIP(r), "clock_skew", fmt.Sprintf("Sync replay guard clock skew on space %s", spaceID))
			return http.StatusUnauthorized, map[string]any{
				"error":        "clock_skew",
				"code":         "clock_skew",
				"serverTimeMs": nowMs,
			}
		}
		s.runtimeEvents.Record("warn", "replay", clientIP(r), "replay_detected", fmt.Sprintf("Sync replay detected on space %s", spaceID))
		return http.StatusForbidden, map[string]any{
			"error": err.Error(),
			"code":  "replay_detected",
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
	if err := s.syncStore.syncReplay.ValidateClock(nowMs, tsMs); err != nil {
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

	entry := s.syncStore.getSpace(spaceID)
	if entry == nil {
		return nil, nil, http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		}
	}

	pub := ed25519.PublicKey(pubBytes)
	entry.mu.RLock()
	if entry.deleted {
		entry.mu.RUnlock()
		return nil, nil, http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		}
	}
	caller, memberErr := entry.resolveCallerRLocked(pub, pubB64)
	entry.mu.RUnlock()
	if memberErr != nil {
		return nil, nil, http.StatusForbidden, map[string]any{
			"error": "not a member of space",
			"code":  "forbidden",
		}
	}

	msg := syncAuthMessageWithBodyHash(r.Method, signedURI, sha256Hex(body), tsMs, nonce)
	if !ed25519.Verify(pub, msg, sigBytes) {
		s.runtimeEvents.Record("warn", "auth", clientIP(r), "invalid_signature", fmt.Sprintf("Sync signature verification failed on space %s", spaceID))
		return nil, nil, http.StatusForbidden, map[string]any{
			"error": "signature verification failed",
			"code":  "invalid_signature",
		}
	}

	// Record replay nonce strictly AFTER space lookup + membership + Ed25519 signature verification succeed.
	replayKey := "sync:" + spaceID + ":" + nonce
	if len(replayKey) > 128 {
		replayKey = "sync:" + sha256Hex([]byte(spaceID+":"+nonce))
	}
	if err := s.syncStore.syncReplay.CheckAt(nowMs, tsMs, replayKey); err != nil {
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
	return entry, caller, 0, nil
}

func (st *syncStore) incObjectReqCategory(key string, now time.Time) {
	if strings.HasPrefix(key, "leases/") {
		st.globalLeaseReqs.Inc(now)
	} else {
		st.globalObjectReqs.Inc(now)
	}
}

func (s *Server) recordSpaceActivity(entry *syncSpaceEntry) {
	now := s.nowFn().UTC()
	s.syncStore.globalReqs.Inc(now)
	s.syncStore.globalObjectReqs.Inc(now)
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
	after, err := sanitizePrefix(r.URL.Query().Get("after"))
	if err != nil {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_after"})
		return
	}

	now := s.nowFn().UTC()
	wantGzip := acceptsGzip(r.Header.Get("Accept-Encoding"))
	payload, isGzip, listETag, notModified, err := s.syncStore.listSpaceObjectsEncoded(entry, prefix, after, r.Header.Get("If-None-Match"), wantGzip, now)
	if err != nil {
		if errors.Is(err, errSyncSpaceNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "space not found", "code": "space_not_found"})
			return
		}
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}

	s.syncStore.globalReqs.Inc(now)
	s.syncStore.globalListReqs.Inc(now)
	entry.reqs24h.Inc(now)
	entry.touchActivity(now)
	s.syncStore.maybeFlushSpaceMeta(entry, now)

	w.Header().Set("ETag", listETag)
	if notModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if isGzip {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Vary", "Accept-Encoding")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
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
		if errors.Is(err, errSyncSpaceNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "space not found", "code": "space_not_found"})
			return
		}
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}

	meta, exists := entry.objects[key]
	if !exists {
		entry.mu.RUnlock()
		s.syncStore.globalReqs.Inc(now)
		s.syncStore.incObjectReqCategory(key, now)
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
		s.syncStore.incObjectReqCategory(key, now)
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
	s.syncStore.incObjectReqCategory(key, now)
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

func checkSyncPutPermission(caller *syncCaller, key string, bodySize int64) (int, map[string]any) {
	switch {
	case key == "group.json":
		if caller.role == domain.SyncRoleMobileClient {
			return http.StatusForbidden, map[string]any{
				"error": "forbidden for mobile_client",
				"code":  "forbidden_role",
			}
		}
		if caller.role != domain.SyncRoleDesktopAdmin && !caller.isRoot {
			return http.StatusForbidden, map[string]any{
				"error": "forbidden role",
				"code":  "forbidden_role",
			}
		}
	case strings.HasPrefix(key, "leases/"):
		if caller.role == domain.SyncRoleMobileClient {
			return http.StatusForbidden, map[string]any{
				"error": "forbidden for mobile_client",
				"code":  "forbidden_role",
			}
		}
		if caller.role != domain.SyncRoleDesktopAdmin {
			return http.StatusForbidden, map[string]any{
				"error": "forbidden role",
				"code":  "forbidden_role",
			}
		}
		if bodySize > MaxLeaseObjectBytes {
			return http.StatusRequestEntityTooLarge, map[string]any{
				"error": "lease object exceeds maximum size",
				"code":  "body_too_large",
			}
		}
	case strings.HasPrefix(key, "hosts/"):
		if caller.member == nil {
			return http.StatusForbidden, map[string]any{
				"error": "forbidden for non-member root key",
				"code":  "forbidden_role",
			}
		}
		rest := strings.TrimPrefix(key, "hosts/")
		slash := strings.IndexByte(rest, '/')
		if slash <= 0 || slash == len(rest)-1 {
			return http.StatusBadRequest, map[string]any{
				"error": "invalid host object key",
				"code":  "invalid_key",
			}
		}
		targetHostID := rest[:slash]
		if caller.hostID != targetHostID {
			return http.StatusForbidden, map[string]any{
				"error": "cannot write to another host directory",
				"code":  "forbidden_host",
			}
		}
	default:
		if caller.member == nil {
			return http.StatusForbidden, map[string]any{
				"error": "forbidden for non-member root key",
				"code":  "forbidden_role",
			}
		}
		if caller.role == domain.SyncRoleMobileClient && !strings.HasPrefix(key, "blobs/") {
			return http.StatusForbidden, map[string]any{
				"error": "forbidden for mobile_client",
				"code":  "forbidden_role",
			}
		}
	}
	return 0, nil
}

// precheckSyncPutRLocked performs a fast-path read-locked rejection check before staging any
// temp file on disk so frozen spaces, unauthorized writes, deduped If-None-Match: * blobs,
// and obvious quota overflows fail with zero disk I/O. The authoritative check still runs
// under entry.mu.Lock().
func (s *Server) precheckSyncPutRLocked(
	entry *syncSpaceEntry,
	caller *syncCaller,
	key string,
	targetDir string,
	bodySize int64,
	ifMatch, ifNoneMatch string,
	compaction bool,
	leaseTTLSec int64,
	nowMs int64,
) (status int, errBody map[string]any, incError bool, recordFrozen bool, dirKnown bool, canDirectWrite bool) {
	entry.mu.RLock()
	defer entry.mu.RUnlock()

	if entry.deleted {
		return http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		}, true, false, false, false
	}

	freshCaller, authErr := entry.resolveCallerRLocked(caller.pub, caller.pubB64)
	if authErr != nil {
		return http.StatusForbidden, map[string]any{
			"error": "forbidden",
			"code":  "forbidden",
		}, true, false, false, false
	}
	if entry.meta.Frozen {
		return http.StatusForbidden, map[string]any{
			"error": "space frozen",
			"code":  "space_frozen",
		}, true, true, false, false
	}
	if st, body := checkSyncPutPermission(freshCaller, key, bodySize); st != 0 {
		return st, body, true, false, false, false
	}

	if entry.knownDirs != nil {
		_, dirKnown = entry.knownDirs[targetDir]
	}

	if !entry.objectsLoaded {
		return 0, nil, false, false, dirKnown, false
	}

	existingMeta, exists := entry.objects[key]
	isLeaseKey := strings.HasPrefix(key, "leases/")
	keyLeaseExpired := false
	if isLeaseKey && exists && entry.meta.LeaseExpiries != nil {
		if expMs, hasExp := entry.meta.LeaseExpiries[key]; hasExp && (expMs <= 0 || nowMs >= expMs) {
			keyLeaseExpired = true
		}
	}
	effectiveExists := exists && !keyLeaseExpired

	if key != "group.json" {
		if ifNoneMatch != "" && effectiveExists {
			if ifNoneMatch == "*" {
				return http.StatusPreconditionFailed, map[string]any{
					"error": "object already exists",
					"code":  "precondition_failed",
				}, false, false, dirKnown, false
			}
			if etagMatchesHeader(ifNoneMatch, existingMeta.ETag) {
				return http.StatusPreconditionFailed, map[string]any{
					"error": "etag already matches",
					"code":  "precondition_failed",
				}, false, false, dirKnown, false
			}
		}
		if ifMatch != "" && (!effectiveExists || !etagMatchesStrong(ifMatch, existingMeta.ETag)) {
			return http.StatusPreconditionFailed, map[string]any{
				"error": "etag mismatch",
				"code":  "precondition_failed",
			}, false, false, dirKnown, false
		}
	}

	if bodySize > 0 && !hasExpiredLeasesRLocked(entry, nowMs) {
		quotaBytes := entry.meta.QuotaBytes
		if quotaBytes <= 0 {
			quotaBytes = domain.DefaultSyncQuotaBytes
		}
		var existingSize int64
		if effectiveExists {
			existingSize = existingMeta.Size
		}
		leaseQuotaExempt := isLeaseKey && leaseTTLSec > 0 && leaseTTLSec <= MaxLeaseTTLSec
		if leaseQuotaExempt {
			newLeaseCount := entry.activeLeaseCount
			if !effectiveExists {
				newLeaseCount++
			}
			newLeaseBytes := entry.activeLeaseBytes - existingSize + bodySize
			if newLeaseCount > MaxActiveLeasesPerSpace || newLeaseBytes > MaxExemptLeaseTotalBytes {
				leaseQuotaExempt = false
			}
		}
		if !leaseQuotaExempt {
			effectiveQuota := quotaBytes
			if compaction {
				effectiveQuota = quotaBytes * 110 / 100
			}
			projected := entry.usedBytes - existingSize + bodySize
			if projected > effectiveQuota {
				return http.StatusInsufficientStorage, map[string]any{
					"error":      "quota exceeded",
					"code":       "quota_exceeded",
					"usedBytes":  entry.usedBytes,
					"quotaBytes": quotaBytes,
				}, true, false, dirKnown, false
			}
		}
	}

	canDirectWrite = ifNoneMatch == "*" && !effectiveExists && strings.HasPrefix(key, "hosts/") && strings.Contains(key, "/ops/")
	return 0, nil, false, false, dirKnown, canDirectWrite
}

func (s *Server) handleSyncPutObject(w http.ResponseWriter, r *http.Request, spaceID, rawKey string) {
	if r.ContentLength > MaxSyncObjectBytes {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "object exceeds maximum size", "code": "body_too_large"})
		return
	}
	parsedAuth, errStatus, errBody := s.precheckSyncPutAuth(r, spaceID)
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

	clearDeadline := withBodyReadDeadline(w, defaultBodyReadDeadline)
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxSyncObjectBytes+1))
	if err != nil {
		s.syncStore.globalErrors.Inc(s.nowFn())
		if os.IsTimeout(err) {
			w.Header().Set("Connection", "close")
			writeJSON(w, http.StatusRequestTimeout, map[string]any{"error": "request body read timeout", "code": "request_timeout"})
			return
		}
		clearDeadline()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "failed to read body", "code": "bad_request"})
		return
	}
	clearDeadline()
	if int64(len(body)) > MaxSyncObjectBytes {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "object exceeds maximum size", "code": "body_too_large"})
		return
	}

	// Compute SHA-256 once and reuse for both Ed25519 signature verification and object ETag.
	newETag := sha256Hex(body)
	if errStatus, errBody := s.completeSyncPutAuth(r, spaceID, parsedAuth, newETag); errStatus != 0 {
		s.syncStore.globalErrors.Inc(s.nowFn())
		writeJSON(w, errStatus, errBody)
		return
	}
	entry := parsedAuth.entry
	caller := parsedAuth.caller

	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	ifNoneMatch := strings.TrimSpace(r.Header.Get("If-None-Match"))
	compaction := strings.TrimSpace(r.Header.Get("X-Sync-Compaction")) == "1" || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Sync-Compaction")), "true")
	var leaseTTLSec int64
	if ttlStr := strings.TrimSpace(r.Header.Get("X-Lease-TTL-Sec")); ttlStr != "" {
		if parsed, err := strconv.ParseInt(ttlStr, 10, 64); (err == nil || errors.Is(err, strconv.ErrRange)) && parsed > 0 {
			leaseTTLSec = parsed
		}
	}

	now := s.nowFn().UTC()
	nowMs := now.UnixMilli()

	// Fast-path RLock pre-check BEFORE staging any temp file to disk.
	fullPath, err := s.syncStore.objectFullPath(spaceID, key)
	if err != nil {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_key"})
		return
	}
	targetDir := filepath.Dir(fullPath)
	preStatus, preBody, incErr, recordFrozen, dirKnown, canDirectWrite := s.precheckSyncPutRLocked(
		entry, caller, key, targetDir, int64(len(body)), ifMatch, ifNoneMatch, compaction, leaseTTLSec, nowMs,
	)
	if preStatus != 0 {
		s.syncStore.putFastPathRejectCount.Add(1)
		if incErr {
			s.syncStore.globalErrors.Inc(now)
		}
		if recordFrozen {
			s.runtimeEvents.Record("warn", "sync", spaceID, "space_frozen", fmt.Sprintf("Write rejected on frozen space %s by %s", spaceID, caller.hostID))
		}
		writeJSON(w, preStatus, preBody)
		return
	}

	// Stage body into targetDir BEFORE acquiring entry.mu.Lock() only when targetDir is already known
	// (never call os.MkdirAll outside entry.mu.Lock() so a racing DeleteSpaceAdmin can never have its directory resurrected).
	var tmpPath string
	cleanupTmp := false
	if !canDirectWrite && dirKnown {
		if staged, sErr := writeTempFileInDir(targetDir, body); sErr == nil {
			tmpPath = staged
			cleanupTmp = true
		}
		// If staging failed (e.g. dir not yet created or space concurrently deleted),
		// defer directory creation & staging until after entry.mu.Lock() + entry.deleted check.
	}
	defer func() {
		if cleanupTmp && tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	entry.mu.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			entry.mu.Unlock()
		}
	}
	defer unlock()

	// Reject immediately if space was deleted while waiting for entry.mu.Lock().
	if entry.deleted {
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		})
		return
	}

	// 0) Re-verify membership under entry.mu.Lock() to close TOCTOU revocation race.
	freshCaller, authErr := entry.resolveCallerRLocked(caller.pub, caller.pubB64)
	if authErr != nil {
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "forbidden",
			"code":  "forbidden",
		})
		return
	}
	caller = freshCaller

	// 1) Frozen check
	if entry.meta.Frozen {
		callerHostID := caller.hostID
		unlock()
		s.syncStore.globalErrors.Inc(now)
		s.runtimeEvents.Record("warn", "sync", spaceID, "space_frozen", fmt.Sprintf("Write rejected on frozen space %s by %s", spaceID, callerHostID))
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "space frozen",
			"code":  "space_frozen",
		})
		return
	}

	// 2) Role & path isolation checks
	if permStatus, permBody := checkSyncPutPermission(caller, key, int64(len(body))); permStatus != 0 {
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, permStatus, permBody)
		return
	}
	var updatedGroup *domain.SyncSpaceGroup
	if key == "group.json" {
		var newGrp domain.SyncSpaceGroup
		if err := json.Unmarshal(body, &newGrp); err != nil {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid group.json", "code": "invalid_group"})
			return
		}
		if newGrp.SpaceID != spaceID {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "spaceId mismatch", "code": "invalid_group"})
			return
		}
		curRootBytes, _ := connectproto.DecodeB64(entry.group.SpacePubKey)
		newRootBytes, err := connectproto.DecodeB64(newGrp.SpacePubKey)
		if err != nil || !bytes.Equal(curRootBytes, newRootBytes) {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "spacePubKey cannot change", "code": "invalid_group"})
			return
		}
		if newGrp.RecoveryXPub != entry.group.RecoveryXPub {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "recoveryXPub cannot change", "code": "invalid_group"})
			return
		}
		if newGrp.Epoch <= entry.group.Epoch {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": "group epoch must strictly increase",
				"code":  "epoch_regression",
			})
			return
		}
		if strings.TrimSpace(newGrp.SignerPubKey) == "" {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "signerPubKey is required", "code": "invalid_group"})
			return
		}
		signerBytes, err := connectproto.DecodeB64(newGrp.SignerPubKey)
		if err != nil || !bytes.Equal(signerBytes, caller.pub) {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "signerPubKey mismatch", "code": "invalid_signature"})
			return
		}
		sigBytes, err := connectproto.DecodeB64(newGrp.Signature)
		if err != nil || len(sigBytes) != ed25519.SignatureSize {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "invalid group signature", "code": "invalid_signature"})
			return
		}
		payload, err := CanonicalGroupSignPayload(newGrp)
		if err != nil || !ed25519.Verify(caller.pub, payload, sigBytes) {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "group signature verification failed", "code": "invalid_signature"})
			return
		}
		updatedGroup = &newGrp
	}

	// 3) Ensure object index loaded & sweep expired leases before CAS/quota check
	if err := s.syncStore.ensureObjectsLoadedLocked(entry, nowMs); err != nil {
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	s.syncStore.sweepSpaceLeasesLocked(entry, nowMs)

	var existingSize int64
	var existingETag string
	existingMeta, exists := entry.objects[key]
	if exists {
		existingSize = existingMeta.Size
		existingETag = existingMeta.ETag
	}

	// 4) CAS preconditions
	if key == "group.json" && exists && ifMatch == "" {
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusPreconditionFailed, map[string]any{
			"error": "If-Match header is required when updating group.json",
			"code":  "precondition_failed",
		})
		return
	}
	if ifNoneMatch != "" && exists {
		if ifNoneMatch == "*" {
			unlock()
			writeJSON(w, http.StatusPreconditionFailed, map[string]any{
				"error": "object already exists",
				"code":  "precondition_failed",
			})
			return
		}
		if etagMatchesHeader(ifNoneMatch, existingETag) {
			unlock()
			writeJSON(w, http.StatusPreconditionFailed, map[string]any{
				"error": "etag already matches",
				"code":  "precondition_failed",
			})
			return
		}
	}
	if ifMatch != "" {
		if !exists || !etagMatchesStrong(ifMatch, existingETag) {
			unlock()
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
		newLeaseCount := entry.activeLeaseCount
		if !exists {
			newLeaseCount++
		}
		newLeaseBytes := entry.activeLeaseBytes - existingSize + int64(len(body))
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
			unlock()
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

	// 6) Write-ahead index journal before atomic rename so SIGKILL after rename never drops the object.
	putMeta := syncObjectMeta{
		Key:     key,
		Size:    int64(len(body)),
		ETag:    newETag,
		ModTime: now,
	}
	preLoggedWAL := false
	if updatedGroup == nil && key != "group.json" && entry.objectsLoaded {
		if wErr := s.syncStore.appendIndexWALLocked(entry, syncIndexWALEntry{
			Op:      "+",
			Key:     putMeta.Key,
			Size:    putMeta.Size,
			ETag:    putMeta.ETag,
			ModUnix: putMeta.ModTime.UTC().UnixNano(),
		}); wErr == nil {
			preLoggedWAL = true
		}
	}
	if err := entry.ensureDirLocked(targetDir); err != nil {
		if preLoggedWAL {
			_ = s.syncStore.compactSpaceIndexLocked(entry)
		}
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	if canDirectWrite && !exists && tmpPath == "" {
		if wErr := writeNewFileExcl(fullPath, body); wErr != nil {
			if errors.Is(wErr, os.ErrExist) {
				// Fallback to atomic temp-rename if an untracked stale file exists on disk.
				if staged, sErr := writeTempFileInDir(targetDir, body); sErr == nil {
					if rErr := os.Rename(staged, fullPath); rErr != nil {
						_ = os.Remove(staged)
						wErr = rErr
					} else {
						wErr = nil
					}
				} else {
					wErr = sErr
				}
			}
			if wErr != nil {
				if preLoggedWAL {
					_ = s.syncStore.compactSpaceIndexLocked(entry)
				}
				unlock()
				s.syncStore.globalErrors.Inc(now)
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": wErr.Error(), "code": "internal_error"})
				return
			}
		}
	} else {
		if tmpPath == "" {
			var sErr error
			tmpPath, sErr = writeTempFileInDir(targetDir, body)
			if sErr != nil {
				if preLoggedWAL {
					_ = s.syncStore.compactSpaceIndexLocked(entry)
				}
				unlock()
				s.syncStore.globalErrors.Inc(now)
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": sErr.Error(), "code": "internal_error"})
				return
			}
			cleanupTmp = true
		}
		if err := os.Rename(tmpPath, fullPath); err != nil {
			if preLoggedWAL {
				_ = s.syncStore.compactSpaceIndexLocked(entry)
			}
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
			return
		}
		cleanupTmp = false
	}

	entry.indexPutLocked(putMeta)

	if updatedGroup != nil {
		entry.group = *updatedGroup
		entry.rebuildMemberIndexLocked()
		entry.bootGroupETag = newETag
		entry.bootGroupSize = int64(len(body))
		entry.closeRevokedSubscribers(*updatedGroup)
	}
	if preLoggedWAL {
		if entry.walOps == 0 {
			entry.walFirstWrite = now
		}
		entry.walOps++
		if entry.walOps >= syncIndexWALCompactOps || (!entry.walFirstWrite.IsZero() && now.Sub(entry.walFirstWrite) >= syncIndexWALCompactMaxAge) {
			_ = s.syncStore.compactSpaceIndexLocked(entry)
		}
	} else {
		_ = s.syncStore.recordIndexPutLocked(entry, putMeta, now, updatedGroup != nil || key == "group.json")
	}
	isLease := strings.HasPrefix(key, "leases/")
	if isLease {
		if leaseTTLSec > 0 {
			effectiveTTLSec := leaseTTLSec
			if effectiveTTLSec > MaxLeaseTTLSec {
				effectiveTTLSec = MaxLeaseTTLSec
			}
			if entry.meta.LeaseExpiries == nil {
				entry.meta.LeaseExpiries = make(map[string]int64)
			}
			entry.meta.LeaseExpiries[key] = nowMs + effectiveTTLSec*1000
		} else if entry.meta.LeaseExpiries != nil {
			delete(entry.meta.LeaseExpiries, key)
		}
		entry.leaseMetaDirty = true
	}
	entry.touchActivity(now)
	if key == "group.json" {
		entry.syncLastActiveFromAtomicLocked()
		if err := s.syncStore.saveSpaceMetaLocked(entry.meta); err == nil {
			entry.lastMetaFlushNs.Store(now.UnixNano())
			entry.leaseMetaDirty = false
		}
	} else if isLease {
		s.syncStore.maybeFlushLeaseMetaLocked(entry, now)
	} else {
		s.syncStore.maybeFlushSpaceMetaLocked(entry, now)
	}

	callerHostID := caller.hostID
	unlock()

	s.syncStore.globalReqs.Inc(now)
	s.syncStore.incObjectReqCategory(key, now)
	entry.reqs24h.Inc(now)

	if shouldBroadcastSyncWake(key) {
		wakePayload, _ := json.Marshal(SyncWakeEvent{
			Type:    "wake",
			SpaceID: spaceID,
			Key:     key,
			HostID:  callerHostID,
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
	locked := true
	unlock := func() {
		if locked {
			locked = false
			entry.mu.Unlock()
		}
	}
	defer unlock()

	// Reject immediately if space was deleted while waiting for entry.mu.Lock().
	if entry.deleted {
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		})
		return
	}

	// Re-verify membership under entry.mu.Lock() to close TOCTOU revocation race.
	freshCaller, authErr := entry.resolveCallerRLocked(caller.pub, caller.pubB64)
	if authErr != nil {
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "forbidden",
			"code":  "forbidden",
		})
		return
	}
	caller = freshCaller

	if entry.meta.Frozen {
		callerHostID := caller.hostID
		unlock()
		s.syncStore.globalErrors.Inc(now)
		s.runtimeEvents.Record("warn", "sync", spaceID, "space_frozen", fmt.Sprintf("Delete rejected on frozen space %s by %s", spaceID, callerHostID))
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "space frozen",
			"code":  "space_frozen",
		})
		return
	}

	// DELETE is always exempt from quota!
	switch {
	case key == "group.json":
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "cannot delete group.json",
			"code":  "forbidden_role",
		})
		return

	case strings.HasPrefix(key, "leases/"):
		if caller.role == domain.SyncRoleMobileClient {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden for mobile_client",
				"code":  "forbidden_role",
			})
			return
		}
		if caller.role != domain.SyncRoleDesktopAdmin {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden role",
				"code":  "forbidden_role",
			})
			return
		}

	case strings.HasPrefix(key, "hosts/"):
		if caller.member == nil {
			unlock()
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
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid host object key", "code": "invalid_key"})
			return
		}
		targetHostID := rest[:slash]
		// hosts/{targetHostId}/* deletable by targetHostId OR by any desktop_admin
		if caller.hostID != targetHostID && caller.role != domain.SyncRoleDesktopAdmin {
			unlock()
			s.syncStore.globalErrors.Inc(now)
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "cannot delete another host directory",
				"code":  "forbidden_host",
			})
			return
		}

	default:
		if caller.role != domain.SyncRoleDesktopAdmin {
			unlock()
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
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	s.syncStore.sweepSpaceLeasesLocked(entry, nowMs)

	fullPath, err := s.syncStore.objectFullPath(spaceID, key)
	if err != nil {
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_key"})
		return
	}

	if ifMatch != "" {
		existingMeta, exists := entry.objects[key]
		if !exists || !etagMatchesStrong(ifMatch, existingMeta.ETag) {
			unlock()
			writeJSON(w, http.StatusPreconditionFailed, map[string]any{
				"error": "etag mismatch",
				"code":  "precondition_failed",
			})
			return
		}
	}

	// Write-ahead "-" journal entry before os.Remove so SIGKILL after remove never leaves ghost index entries.
	_, hadIndexed := entry.objects[key]
	preLoggedWAL := false
	if entry.objectsLoaded && hadIndexed {
		if wErr := s.syncStore.appendIndexWALLocked(entry, syncIndexWALEntry{
			Op:  "-",
			Key: key,
		}); wErr == nil {
			preLoggedWAL = true
		}
	}
	if err := os.Remove(fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		if preLoggedWAL {
			_ = s.syncStore.compactSpaceIndexLocked(entry)
		}
		unlock()
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
		return
	}
	if entry.indexDeleteLocked(key) {
		if preLoggedWAL {
			if entry.walOps == 0 {
				entry.walFirstWrite = now
			}
			entry.walOps++
			if entry.walOps >= syncIndexWALCompactOps || (!entry.walFirstWrite.IsZero() && now.Sub(entry.walFirstWrite) >= syncIndexWALCompactMaxAge) {
				_ = s.syncStore.compactSpaceIndexLocked(entry)
			}
		} else {
			_ = s.syncStore.recordIndexDeleteLocked(entry, key, now)
		}
	}
	isLease := strings.HasPrefix(key, "leases/")
	leaseMetaChanged := false
	if entry.meta.LeaseExpiries != nil {
		if _, hadLease := entry.meta.LeaseExpiries[key]; hadLease {
			delete(entry.meta.LeaseExpiries, key)
			leaseMetaChanged = true
		}
	}
	if leaseMetaChanged || isLease {
		entry.leaseMetaDirty = true
	}
	entry.touchActivity(now)
	if key == "group.json" {
		entry.syncLastActiveFromAtomicLocked()
		if err := s.syncStore.saveSpaceMetaLocked(entry.meta); err == nil {
			entry.lastMetaFlushNs.Store(now.UnixNano())
			entry.leaseMetaDirty = false
		}
	} else if leaseMetaChanged || isLease {
		s.syncStore.maybeFlushLeaseMetaLocked(entry, now)
	} else {
		s.syncStore.maybeFlushSpaceMetaLocked(entry, now)
	}

	unlock()

	s.syncStore.globalReqs.Inc(now)
	s.syncStore.incObjectReqCategory(key, now)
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

	now := s.nowFn().UTC()
	entry.mu.Lock()
	deleted := entry.deleted
	frozen := entry.meta.Frozen
	spaceCapExceeded := !deleted && !frozen && entry.wouldExceedSubscriberCap(caller.hostID)
	entry.mu.Unlock()
	if deleted {
		s.syncStore.globalErrors.Inc(now)
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": "space not found",
			"code":  "space_not_found",
		})
		return
	}
	if frozen {
		s.syncStore.globalErrors.Inc(now)
		s.runtimeEvents.Record("warn", "sync", spaceID, "space_frozen", fmt.Sprintf("WebSocket rejected on frozen space %s by %s", spaceID, caller.hostID))
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "space frozen",
			"code":  "space_frozen",
		})
		return
	}
	if spaceCapExceeded {
		s.syncStore.globalRateLimits.Inc(now)
		s.runtimeEvents.Record("warn", "rate_limit", spaceID, "ws_space_cap_exceeded", fmt.Sprintf("WebSocket rejected on space %s: subscriber cap (%d) reached", spaceID, MaxWSSubscribersPerSpace))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "too many websocket subscribers for space",
			"code":  "too_many_subscribers",
		})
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

	// Re-verify membership, deleted & frozen state right before registering subscriber to close handshake race with deletion/revocation/freeze.
	entry.mu.Lock()
	deletedAfter := entry.deleted
	frozenAfter := entry.meta.Frozen
	_, stillMemberErr := entry.resolveCallerRLocked(caller.pub, caller.pubB64)
	var evicted []*syncWSSubscriber
	added := false
	if !deletedAfter && !frozenAfter && stillMemberErr == nil {
		evicted, added = entry.addSubscriber(sub)
	}
	entry.mu.Unlock()
	for _, oldSub := range evicted {
		if oldSub != nil && oldSub.close != nil {
			oldSub.close(websocket.StatusGoingAway, "per-host subscriber limit exceeded")
		}
	}
	if deletedAfter {
		_ = wsConn.Close(websocket.StatusGoingAway, "space deleted")
		return
	}
	if frozenAfter {
		_ = wsConn.Close(websocket.StatusPolicyViolation, "space frozen")
		return
	}
	if stillMemberErr != nil {
		_ = wsConn.Close(websocket.StatusPolicyViolation, "member revoked")
		return
	}
	if !added {
		s.syncStore.globalRateLimits.Inc(s.nowFn().UTC())
		_ = wsConn.Close(websocket.StatusTryAgainLater, "too many subscribers")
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
