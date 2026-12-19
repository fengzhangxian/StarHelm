package sync

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// MaxForwardClockDriftMs caps how far ahead a remote peer's physical clock may advance local HLC (5 minutes).
	MaxForwardClockDriftMs int64 = 5 * 60 * 1000
)

// HLC is a Hybrid Logical Clock formatted as fixed-width lexicographically sortable string:
// <16-hex-physicalMs>-<4-hex-counter>-<hostId>.
type HLC struct {
	PhysicalMs int64
	Counter    uint16
	HostID     string
}

// String encodes HLC in fixed-width lexicographical form so SQLite TEXT ordering matches causal ordering.
func (h HLC) String() string {
	ms := h.PhysicalMs
	if ms < 0 {
		ms = 0
	}
	return fmt.Sprintf("%016x-%04x-%s", uint64(ms), h.Counter, h.HostID)
}

// ParseHLC decodes a formatted HLC string.
func ParseHLC(s string) (HLC, error) {
	s = strings.TrimSpace(s)
	parts := strings.SplitN(s, "-", 3)
	if len(parts) != 3 || len(parts[0]) != 16 || len(parts[1]) != 4 || parts[2] == "" {
		return HLC{}, fmt.Errorf("sync: invalid HLC %q", s)
	}
	ms, err := strconv.ParseUint(parts[0], 16, 64)
	if err != nil || ms > math.MaxInt64 {
		return HLC{}, fmt.Errorf("sync: invalid HLC physicalMs %q", s)
	}
	ctr, err := strconv.ParseUint(parts[1], 16, 16)
	if err != nil {
		return HLC{}, fmt.Errorf("sync: invalid HLC counter %q: %w", s, err)
	}
	return HLC{
		PhysicalMs: int64(ms),
		Counter:    uint16(ctr),
		HostID:     parts[2],
	}, nil
}

// CompareHLC compares two formatted HLC strings (-1, 0, +1).
func CompareHLC(a, b string) int {
	if a == b {
		return 0
	}
	if a < b {
		return -1
	}
	return 1
}

// HLCFromTime creates a deterministic historical HLC from an existing record's UpdatedAt timestamp.
func HLCFromTime(t time.Time, hostID string) string {
	ms := t.UTC().UnixMilli()
	if ms < 0 {
		ms = 0
	}
	return HLC{
		PhysicalMs: ms,
		Counter:    0,
		HostID:     strings.TrimSpace(hostID),
	}.String()
}

// Clock is a thread-safe HLC generator with remote drift protection.
type Clock struct {
	mu           sync.Mutex
	hostID       string
	lastPhysical int64
	lastCounter  uint16
	nowFn        func() time.Time
	onDriftWarn  func(msg string)
}

// NewClock constructs an HLC Clock bound to hostID.
func NewClock(hostID string, nowFn func() time.Time) *Clock {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Clock{
		hostID: strings.TrimSpace(hostID),
		nowFn:  nowFn,
	}
}

// SetDriftWarningHandler registers a callback invoked when a remote HLC exceeds MaxForwardClockDriftMs.
func (c *Clock) SetDriftWarningHandler(fn func(string)) {
	c.mu.Lock()
	c.onDriftWarn = fn
	c.mu.Unlock()
}

// Next advances the local clock monotonically and returns the formatted HLC string.
func (c *Clock) Next() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	wall := c.nowFn().UTC().UnixMilli()
	if wall > c.lastPhysical {
		c.lastPhysical = wall
		c.lastCounter = 0
	} else {
		c.lastCounter++
		if c.lastCounter == 0 {
			c.lastPhysical++
		}
	}
	return HLC{
		PhysicalMs: c.lastPhysical,
		Counter:    c.lastCounter,
		HostID:     c.hostID,
	}.String()
}

// Receive merges a remote peer's HLC into the local clock, rejecting excessive forward clock drift (>5m).
// Returns driftExceeded=true if the remote physical clock exceeded MaxForwardClockDriftMs.
func (c *Clock) Receive(remoteStr string) (driftExceeded bool, err error) {
	remote, err := ParseHLC(remoteStr)
	if err != nil {
		return false, err
	}
	c.mu.Lock()
	wall := c.nowFn().UTC().UnixMilli()
	var warnFn func(string)
	var warnMsg string

	if remote.PhysicalMs-wall > MaxForwardClockDriftMs {
		driftExceeded = true
		warnFn = c.onDriftWarn
		warnMsg = fmt.Sprintf("远端主机 %s 时钟超前本机超过 5 分钟（偏差约 %d 秒），已拒绝污染本地时钟上限", remote.HostID, (remote.PhysicalMs-wall)/1000)
		// Still advance local clock safely using local wall time without adopting the bogus future timestamp.
		if wall > c.lastPhysical {
			c.lastPhysical = wall
			c.lastCounter = 0
		}
		c.mu.Unlock()
		if warnFn != nil {
			warnFn(warnMsg)
		}
		return true, nil
	}

	maxPhys := wall
	if c.lastPhysical > maxPhys {
		maxPhys = c.lastPhysical
	}
	if remote.PhysicalMs > maxPhys {
		maxPhys = remote.PhysicalMs
	}

	switch {
	case maxPhys == c.lastPhysical && maxPhys == remote.PhysicalMs:
		if remote.Counter > c.lastCounter {
			c.lastCounter = remote.Counter
		}
		c.lastCounter++
	case maxPhys == c.lastPhysical:
		c.lastCounter++
	case maxPhys == remote.PhysicalMs:
		c.lastCounter = remote.Counter + 1
	default:
		c.lastCounter = 0
	}
	if c.lastCounter == 0 && (maxPhys == c.lastPhysical || maxPhys == remote.PhysicalMs) {
		maxPhys++
	}
	c.lastPhysical = maxPhys
	c.mu.Unlock()
	return false, nil
}
