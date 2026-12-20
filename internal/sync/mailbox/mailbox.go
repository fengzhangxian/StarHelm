package mailbox

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound           = errors.New("mailbox: object not found")
	ErrNotModified        = errors.New("mailbox: not modified (304)")
	ErrPreconditionFailed = errors.New("mailbox: precondition failed (etag conflict)")
	ErrQuotaExceeded      = errors.New("mailbox: space quota exceeded")
	ErrSpaceFrozen        = errors.New("mailbox: space is frozen by administrator")
	ErrRateLimited        = errors.New("mailbox: rate limited (429)")
	ErrForbidden          = errors.New("mailbox: forbidden")
	ErrClockSkew          = errors.New("mailbox: clock skew")
)

// MailboxObject describes one object stored inside a Sync Space mailbox.
type MailboxObject struct {
	Key     string    `json:"key"`
	ETag    string    `json:"etag"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

// PutOptions carries optional metadata hints for relay/storage backends.
type PutOptions struct {
	LeaseTTLSec  int  // sets X-Lease-TTL-Sec for server-side stale lease cleanup
	IsCompaction bool // sets X-Sync-Compaction: 1 for 10% elastic compaction headroom
}

// QuotaInfo reports current storage usage returned by supporting backends (e.g. starhelm-relay).
type QuotaInfo struct {
	UsedBytes  int64 `json:"usedBytes"`
	QuotaBytes int64 `json:"quotaBytes"`
}

// SyncMailbox is the minimal 6-method dumb storage abstraction from Section 4.4.
type SyncMailbox interface {
	List(ctx context.Context, prefix string) ([]MailboxObject, error)
	Get(ctx context.Context, key string) (data []byte, etag string, err error)
	Put(ctx context.Context, key string, data []byte) (etag string, err error)
	// PutIfMatch performs optimistic concurrency control:
	// expectedETag == "" means create-only (If-None-Match: *).
	PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (newETag string, err error)
	Delete(ctx context.Context, key string, expectedETag string) error
	SupportsCAS() bool
}

// ExtendedMailbox is optionally implemented by backends supporting hints (lease TTL, compaction headroom, quota, WS wake).
type ExtendedMailbox interface {
	SyncMailbox
	PutWithOptions(ctx context.Context, key string, data []byte, expectedETag string, checkCAS bool, opts PutOptions) (string, error)
	LastQuota() QuotaInfo
}

// IncrementalLister is optionally implemented by backends supporting ETag / cursor-based incremental listings.
type IncrementalLister interface {
	ListWithOptions(ctx context.Context, prefix, after, ifNoneMatch string) (entries []MailboxObject, etag string, notModified bool, err error)
}

// ConditionalGetter is optionally implemented by backends supporting conditional GET via If-None-Match.
type ConditionalGetter interface {
	GetIfModified(ctx context.Context, key, ifNoneMatch string) (data []byte, etag string, notModified bool, err error)
}

// WakeEvent is emitted by Relay WebSocket wake stream when another device updates an object in the space.
type WakeEvent struct {
	Type    string `json:"type"`
	SpaceID string `json:"spaceId"`
	Key     string `json:"key"`
	HostID  string `json:"hostId"`
	TsMs    int64  `json:"tsMs"`
}
