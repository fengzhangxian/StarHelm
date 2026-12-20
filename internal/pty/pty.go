package pty

import (
	"errors"
	"io"
	"sync"
	"time"
)

// ErrClosed is returned when writing to or resizing a closed PTY.
var ErrClosed = errors.New("pty: terminal closed")

// Options configures a cross-platform interactive PTY process.
type Options struct {
	Path string   // Executable path (on Windows, .cmd/.bat wrappers are automatically launched via cmd.exe)
	Args []string // Arguments excluding argv[0]
	Dir  string   // Working directory
	Env  []string // Full environment (nil inherits current process env + TERM defaults)
	Cols int      // Initial columns (default 120)
	Rows int      // Initial rows (default 36)
}

// Process represents a running interactive pseudo-terminal process.
type Process interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
	Wait() (int, error)
	// GracefulStop sends interrupt/EOF and waits up to timeout before force-killing the process tree.
	GracefulStop(timeout time.Duration) error
	Kill() error
	PID() int
}

// Start spawns an interactive process attached to a native OS pseudo-terminal
// (Windows ConPTY or Unix/macOS /dev/ptmx) with zero CGO dependencies.
func Start(opts Options) (Process, error) {
	if opts.Cols <= 0 {
		opts.Cols = 120
	}
	if opts.Rows <= 0 {
		opts.Rows = 36
	}
	return startPlatform(opts)
}

// RingBuffer stores a bounded trailing byte stream with a monotonic byte sequence number
// so frontend terminals can replay missed bytes seamlessly on card switch or window restore.
type RingBuffer struct {
	mu   sync.Mutex
	buf  []byte
	cap  int
	head int    // next write position inside buf when full
	full bool
	seq  uint64 // total bytes ever written
}

// NewRingBuffer allocates a RingBuffer with the given byte capacity (default 512 KiB).
func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = 512 * 1024
	}
	return &RingBuffer{
		buf: make([]byte, capacity),
		cap: capacity,
	}
}

// Write appends p into the circular buffer and returns the new monotonic byte sequence.
func (r *RingBuffer) Write(p []byte) uint64 {
	if len(p) == 0 {
		r.mu.Lock()
		seq := r.seq
		r.mu.Unlock()
		return seq
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq += uint64(len(p))
	if len(p) >= r.cap {
		copy(r.buf, p[len(p)-r.cap:])
		r.head = 0
		r.full = true
		return r.seq
	}
	first := min(len(p), r.cap-r.head)
	copy(r.buf[r.head:], p[:first])
	if first < len(p) {
		copy(r.buf[0:], p[first:])
	}
	next := r.head + len(p)
	if next >= r.cap {
		r.full = true
		next %= r.cap
	}
	r.head = next
	return r.seq
}

// Snapshot returns a linear copy of the buffered bytes and the current sequence number.
func (r *RingBuffer) Snapshot() ([]byte, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.full {
		out := make([]byte, r.head)
		copy(out, r.buf[:r.head])
		return out, r.seq
	}
	out := make([]byte, r.cap)
	n := copy(out, r.buf[r.head:])
	copy(out[n:], r.buf[:r.head])
	// Advance past up to 3 leading UTF-8 continuation bytes so wrapped CJK/UTF-8
	// snapshots never begin with orphaned continuation bytes (\uFFFD).
	skip := 0
	for skip < len(out) && skip < 3 && out[skip]&0xC0 == 0x80 {
		skip++
	}
	if skip > 0 {
		out = out[skip:]
	}
	return out, r.seq
}

// Seq returns the current monotonic byte sequence number.
func (r *RingBuffer) Seq() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seq
}

// Reset clears the buffered data while advancing sequence monotonicity.
func (r *RingBuffer) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.head = 0
	r.full = false
}
