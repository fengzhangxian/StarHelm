package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/sync/mailbox"
)

// DefaultNonCASQuietWindow is the confirmation wait used when a WebDAV server does not support ETag CAS (§7.1).
const DefaultNonCASQuietWindow = 1500 * time.Millisecond

// LeasePayload is the encrypted content inside leases/<hmac24>.lease.enc.
type LeasePayload struct {
	OwnerHostID   string `json:"ownerHostId"`
	OwnerHostName string `json:"ownerHostName,omitempty"`
	RunID         string `json:"runId,omitempty"`
	ClaimID       string `json:"claimId"`
	HLC           string `json:"hlc"`
	AcquiredAtMs  int64  `json:"acquiredAtMs"`
	ExpiresAtMs   int64  `json:"expiresAtMs"`
}

// LeaseHandle tracks an acquired distributed lease for renewal and release.
type LeaseHandle struct {
	LogicalName string
	ObjectKey   string
	ETag        string
	Payload     LeasePayload
}

// LeaseHeldError indicates another active host currently owns the lease.
type LeaseHeldError struct {
	LogicalName string
	Holder      LeasePayload
	Cause       error
}

func (e *LeaseHeldError) Error() string {
	name := e.Holder.OwnerHostName
	if name == "" {
		name = e.Holder.OwnerHostID
	}
	if name == "" {
		return fmt.Sprintf("租约 %s 已失效或由其他主机持有", e.LogicalName)
	}
	return fmt.Sprintf("租约 %s 当前正由主机 %s 持有", e.LogicalName, name)
}

func (e *LeaseHeldError) Unwrap() error {
	return e.Cause
}

// LeaseManager coordinates encrypted, zero-knowledge leases over any SyncMailbox (CAS or non-CAS).
type LeaseManager struct {
	mb                mailbox.SyncMailbox
	spaceID           string
	epoch             int
	hostID            string
	hostName          string
	subkeys           *EpochSubkeys
	clock             *Clock
	nowFn             func() time.Time
	nonCASQuietWindow time.Duration
}

// NewLeaseManager constructs a LeaseManager bound to the active sync space epoch.
func NewLeaseManager(mb mailbox.SyncMailbox, spaceID string, epoch int, hostID, hostName string, subkeys *EpochSubkeys, clock *Clock) *LeaseManager {
	return &LeaseManager{
		mb:                mb,
		spaceID:           spaceID,
		epoch:             epoch,
		hostID:            hostID,
		hostName:          hostName,
		subkeys:           subkeys,
		clock:             clock,
		nowFn:             time.Now,
		nonCASQuietWindow: DefaultNonCASQuietWindow,
	}
}

// SetNonCASQuietWindow overrides the quiet confirmation delay (useful in unit tests).
func (m *LeaseManager) SetNonCASQuietWindow(d time.Duration) {
	m.nonCASQuietWindow = d
}

// SetNowFunc injects a deterministic clock for tests.
func (m *LeaseManager) SetNowFunc(fn func() time.Time) {
	if fn != nil {
		m.nowFn = fn
	}
}

func (m *LeaseManager) objectKey(logicalName string) string {
	return LeaseObjectKey(m.subkeys.MetaKey, logicalName)
}

func (m *LeaseManager) encryptLease(objKey string, p LeasePayload) ([]byte, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if m.subkeys.LeaseAEAD != nil {
		return EncryptObjectWithAEAD(m.subkeys.LeaseAEAD, m.spaceID, m.epoch, "lease", objKey, raw)
	}
	return EncryptObject(m.subkeys.LeaseKey, m.spaceID, m.epoch, "lease", objKey, raw)
}

func (m *LeaseManager) decryptLease(objKey string, ct []byte) (LeasePayload, error) {
	var (
		pt  []byte
		err error
	)
	if m.subkeys.LeaseAEAD != nil {
		pt, err = DecryptObjectWithAEAD(m.subkeys.LeaseAEAD, m.spaceID, m.epoch, "lease", objKey, ct)
	} else {
		pt, err = DecryptObject(m.subkeys.LeaseKey, m.spaceID, m.epoch, "lease", objKey, ct)
	}
	if err != nil {
		return LeasePayload{}, err
	}
	var p LeasePayload
	if err := json.Unmarshal(pt, &p); err != nil {
		return LeasePayload{}, err
	}
	return p, nil
}

// Inspect reads and decrypts the current lease state without modifying it.
// Returns (payload, etag, exists, err).
func (m *LeaseManager) Inspect(ctx context.Context, logicalName string) (LeasePayload, string, bool, error) {
	objKey := m.objectKey(logicalName)
	raw, etag, err := m.mb.Get(ctx, objKey)
	if errors.Is(err, mailbox.ErrNotFound) {
		return LeasePayload{}, "", false, nil
	}
	if err != nil {
		return LeasePayload{}, "", false, err
	}
	p, err := m.decryptLease(objKey, raw)
	if err != nil {
		// Corrupted or old-epoch lease is treated as expired/replaceable.
		return LeasePayload{}, etag, false, nil
	}
	return p, etag, true, nil
}

// Acquire attempts to atomically acquire a lease for logicalName with ttl duration.
// Returns LeaseHeldError if another host holds a non-expired lease.
func (m *LeaseManager) Acquire(ctx context.Context, logicalName, runID string, ttl time.Duration) (*LeaseHandle, error) {
	if ttl <= 0 {
		ttl = 90 * time.Second
	}
	objKey := m.objectKey(logicalName)
	nowMs := m.nowFn().UTC().UnixMilli()

	existing, existingETag, exists, err := m.Inspect(ctx, logicalName)
	if err != nil {
		return nil, err
	}
	if exists && existing.ExpiresAtMs > nowMs && existing.OwnerHostID != m.hostID {
		return nil, &LeaseHeldError{LogicalName: logicalName, Holder: existing}
	}

	claimID, err := connectproto.RandomToken(12)
	if err != nil {
		return nil, err
	}
	payload := LeasePayload{
		OwnerHostID:   m.hostID,
		OwnerHostName: m.hostName,
		RunID:         strings.TrimSpace(runID),
		ClaimID:       claimID,
		HLC:           m.clock.Next(),
		AcquiredAtMs:  nowMs,
		ExpiresAtMs:   nowMs + ttl.Milliseconds(),
	}
	ct, err := m.encryptLease(objKey, payload)
	if err != nil {
		return nil, err
	}
	ttlSec := int(ttl.Seconds())
	if ttlSec < 10 {
		ttlSec = 10
	}

	if prober, ok := m.mb.(interface{ ProbeCAS(context.Context) bool }); ok {
		prober.ProbeCAS(ctx)
	}
	if m.mb.SupportsCAS() {
		expected := ""
		if exists || existingETag != "" {
			expected = existingETag
		}
		var newETag string
		if ext, ok := m.mb.(mailbox.ExtendedMailbox); ok {
			newETag, err = ext.PutWithOptions(ctx, objKey, ct, expected, true, mailbox.PutOptions{LeaseTTLSec: ttlSec})
		} else {
			newETag, err = m.mb.PutIfMatch(ctx, objKey, ct, expected)
		}
		if errors.Is(err, mailbox.ErrPreconditionFailed) {
			holder, _, ok, _ := m.Inspect(ctx, logicalName)
			if ok && holder.OwnerHostID != "" {
				return nil, &LeaseHeldError{LogicalName: logicalName, Holder: holder}
			}
			return nil, &LeaseHeldError{LogicalName: logicalName}
		}
		if err != nil {
			return nil, err
		}
		return &LeaseHandle{
			LogicalName: logicalName,
			ObjectKey:   objKey,
			ETag:        newETag,
			Payload:     payload,
		}, nil
	}

	// Non-CAS fallback (Section 7.1): write encrypted lease with unique claimId, wait quiet window, re-read & verify.
	etag, err := m.mb.Put(ctx, objKey, ct)
	if err != nil {
		return nil, err
	}
	if m.nonCASQuietWindow > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(m.nonCASQuietWindow):
		}
	}
	confirm, confirmETag, ok, err := m.Inspect(ctx, logicalName)
	if err != nil {
		return nil, err
	}
	if !ok || confirm.ClaimID != claimID {
		return nil, &LeaseHeldError{LogicalName: logicalName, Holder: confirm}
	}
	if confirmETag != "" {
		etag = confirmETag
	}
	return &LeaseHandle{
		LogicalName: logicalName,
		ObjectKey:   objKey,
		ETag:        etag,
		Payload:     payload,
	}, nil
}

// Renew extends an active lease held by this host.
func (m *LeaseManager) Renew(ctx context.Context, h *LeaseHandle, ttl time.Duration) error {
	if h == nil {
		return nil
	}
	if ttl <= 0 {
		ttl = 90 * time.Second
	}
	nowMs := m.nowFn().UTC().UnixMilli()
	updated := h.Payload
	updated.ExpiresAtMs = nowMs + ttl.Milliseconds()
	updated.HLC = m.clock.Next()
	ct, err := m.encryptLease(h.ObjectKey, updated)
	if err != nil {
		return err
	}
	ttlSec := int(ttl.Seconds())
	if ttlSec < 10 {
		ttlSec = 10
	}
	var newETag string
	if m.mb.SupportsCAS() {
		if strings.TrimSpace(h.ETag) == "" {
			return &LeaseHeldError{LogicalName: h.LogicalName}
		}
		if ext, ok := m.mb.(mailbox.ExtendedMailbox); ok {
			newETag, err = ext.PutWithOptions(ctx, h.ObjectKey, ct, h.ETag, true, mailbox.PutOptions{LeaseTTLSec: ttlSec})
		} else {
			newETag, err = m.mb.PutIfMatch(ctx, h.ObjectKey, ct, h.ETag)
		}
		if errors.Is(err, mailbox.ErrPreconditionFailed) {
			holder, _, ok, _ := m.Inspect(ctx, h.LogicalName)
			if ok && holder.OwnerHostID != "" {
				return &LeaseHeldError{LogicalName: h.LogicalName, Holder: holder, Cause: err}
			}
			return &LeaseHeldError{LogicalName: h.LogicalName, Cause: err}
		}
	} else {
		// Non-CAS safety: verify we still hold the lease before renewing so we never clobber a new owner or resurrect a deleted/newer-epoch lease (§7.1).
		cur, _, ok, iErr := m.Inspect(ctx, h.LogicalName)
		if iErr != nil {
			return iErr
		}
		if !ok || cur.ClaimID != updated.ClaimID {
			return &LeaseHeldError{LogicalName: h.LogicalName, Holder: cur}
		}
		newETag, err = m.mb.Put(ctx, h.ObjectKey, ct)
	}
	if err != nil {
		return err
	}
	h.Payload = updated
	h.ETag = newETag
	return nil
}

// Release frees an active lease when a task finishes, pauses, or hands off.
func (m *LeaseManager) Release(ctx context.Context, h *LeaseHandle) error {
	if h == nil {
		return nil
	}
	etag := ""
	if m.mb.SupportsCAS() {
		etag = h.ETag
	} else {
		// Non-CAS safety: never delete a lease that has already been taken over by another host.
		cur, _, ok, err := m.Inspect(ctx, h.LogicalName)
		if err != nil || !ok || cur.ClaimID != h.Payload.ClaimID {
			return nil
		}
	}
	err := m.mb.Delete(ctx, h.ObjectKey, etag)
	if errors.Is(err, mailbox.ErrNotFound) || errors.Is(err, mailbox.ErrPreconditionFailed) {
		return nil
	}
	return err
}

// DualRunResolution describes the deterministic outcome of an offline dual-dispatch conflict circuit breaker (§5.2).
type DualRunResolution struct {
	HasConflict bool
	Winner      domain.TaskRunProjection
	Losers      []domain.TaskRunProjection
}

// ResolveDualRunConflict inspects active TaskRunProjections for a single sync_key.
// If >=2 DISTINCT hosts concurrently ran the same task while offline, the earliest HLC wins and all later
// distinct hosts' runs are returned as Losers (to be paused with Git Push & external writeback locked).
// Multiple active rows from the SAME OwnerHostID (e.g., an abrupt restart/upgrade leaving a <90s zombie
// row from the previous process alongside the freshly reattached run) are collapsed to that host's newest
// run and NEVER trigger a self-conflict.
func ResolveDualRunConflict(runs []domain.TaskRunProjection, now time.Time, activeWindow time.Duration) DualRunResolution {
	if activeWindow <= 0 {
		activeWindow = 90 * time.Second
	}
	byHost := make(map[string]domain.TaskRunProjection, len(runs))
	hostOrder := make([]string, 0, len(runs))
	isNewerRun := func(cand, cur domain.TaskRunProjection) bool {
		if (cand.HLC != "") != (cur.HLC != "") {
			return cand.HLC != ""
		}
		if cand.HLC != cur.HLC {
			return cand.HLC > cur.HLC
		}
		if !cand.UpdatedAt.Equal(cur.UpdatedAt) {
			return cand.UpdatedAt.After(cur.UpdatedAt)
		}
		if !cand.HeartbeatAt.Equal(cur.HeartbeatAt) {
			return cand.HeartbeatAt.After(cur.HeartbeatAt)
		}
		return cand.RunID > cur.RunID
	}
	for _, r := range runs {
		if r.Status != domain.StatusRunning && r.Status != domain.StatusNeedsMe {
			continue
		}
		if r.ConflictPaused {
			continue
		}
		if !r.HeartbeatAt.IsZero() && now.Sub(r.HeartbeatAt) > activeWindow {
			continue
		}
		hostKey := strings.TrimSpace(r.OwnerHostID)
		if hostKey == "" {
			hostKey = "anon:" + strings.TrimSpace(r.RunID)
		}
		if prev, exists := byHost[hostKey]; !exists {
			byHost[hostKey] = r
			hostOrder = append(hostOrder, hostKey)
		} else if isNewerRun(r, prev) {
			byHost[hostKey] = r
		}
	}
	active := make([]domain.TaskRunProjection, 0, len(hostOrder))
	for _, hk := range hostOrder {
		active = append(active, byHost[hk])
	}
	if len(active) <= 1 {
		res := DualRunResolution{}
		if len(active) == 1 {
			res.Winner = active[0]
		}
		return res
	}
	// Deterministic strict weak ordering across distinct hosts: non-empty HLC precedes empty HLC;
	// earliest HLC wins; tie-break by UpdatedAt, OwnerHostID, then RunID.
	sort.Slice(active, func(i, j int) bool {
		hi, hj := active[i].HLC, active[j].HLC
		if (hi != "") != (hj != "") {
			return hi != ""
		}
		if hi != hj {
			return hi < hj
		}
		if !active[i].UpdatedAt.Equal(active[j].UpdatedAt) {
			return active[i].UpdatedAt.Before(active[j].UpdatedAt)
		}
		if active[i].OwnerHostID != active[j].OwnerHostID {
			return active[i].OwnerHostID < active[j].OwnerHostID
		}
		return active[i].RunID < active[j].RunID
	})
	return DualRunResolution{
		HasConflict: true,
		Winner:      active[0],
		Losers:      active[1:],
	}
}
