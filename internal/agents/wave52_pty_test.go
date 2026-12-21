package agents

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/pty"
)

func TestWave52ScanTerminalQueriesSplitBoundariesAndNoDoubleTrigger(t *testing.T) {
	cases := []struct {
		name  string
		query string
		reply string
	}{
		{name: "CPR", query: "\x1b[6n", reply: "\x1b[1;1R"},
		{name: "OSC11", query: "\x1b]11;?", reply: "\x1b]11;rgb:0d0d/1111/1717\x1b\\"},
		{name: "OSC10", query: "\x1b]10;?", reply: "\x1b]10;rgb:e6e6/eded/f3f3\x1b\\"},
	}

	// 1. Every possible 2-way split boundary + trailing chunks must trigger reply exactly once.
	for _, tc := range cases {
		for split := 1; split < len(tc.query); split++ {
			var tail []byte
			var got [][]byte
			chunks := [][]byte{
				[]byte("prefix-text-" + tc.query[:split]),
				[]byte(tc.query[split:]),
				[]byte("follow-up-1"),
				nil,
				[]byte("follow-up-2"),
			}
			for _, ch := range chunks {
				var reps [][]byte
				reps, tail = scanTerminalQueries(tail, ch)
				if len(tail) > terminalQueryTailBytes {
					t.Fatalf("%s split=%d: nextTail len=%d exceeds %d", tc.name, split, len(tail), terminalQueryTailBytes)
				}
				got = append(got, reps...)
			}
			if len(got) != 1 || string(got[0]) != tc.reply {
				t.Fatalf("%s split=%d: expected exactly 1 reply %q, got %q", tc.name, split, tc.reply, got)
			}
		}
	}

	// 2. Byte-by-byte streaming of all 3 queries back-to-back and with noise must answer each once in order.
	stream := []byte("boot\x1b[6n\x1b]11;?\x1b]10;?mid\x1b[6nend")
	var tail []byte
	var got []string
	for i := 0; i < len(stream); i++ {
		reps, next := scanTerminalQueries(tail, stream[i:i+1])
		tail = next
		for _, r := range reps {
			got = append(got, string(r))
		}
	}
	want := []string{
		"\x1b[1;1R",
		"\x1b]11;rgb:0d0d/1111/1717\x1b\\",
		"\x1b]10;rgb:e6e6/eded/f3f3\x1b\\",
		"\x1b[1;1R",
	}
	if len(got) != len(want) {
		t.Fatalf("byte-by-byte replies count mismatch: got %d (%q), want %d (%q)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("reply[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	// 3. Query sitting completely at the end of chunk 1 must NOT re-trigger on chunk 2.
	reps1, tail1 := scanTerminalQueries(nil, []byte("hello\x1b[6n"))
	if len(reps1) != 1 || string(reps1[0]) != "\x1b[1;1R" {
		t.Fatalf("chunk1 expected 1 CPR reply, got %q", reps1)
	}
	reps2, _ := scanTerminalQueries(tail1, []byte("world"))
	if len(reps2) != 0 {
		t.Fatalf("chunk2 must not double-trigger CPR from tail, got %q", reps2)
	}
}

func TestWave52AppendCappedPendingRetainsNewestTailAndNoAlias(t *testing.T) {
	if maxRawPendingBytes != 2<<20 {
		t.Fatalf("expected maxRawPendingBytes == 2MiB, got %d", maxRawPendingBytes)
	}

	// Incremental appends beyond limit retain newest limit bytes.
	var pending []byte
	pending = appendCappedPending(pending, []byte("0123456789"), 10)
	if string(pending) != "0123456789" {
		t.Fatalf("unexpected pending: %q", string(pending))
	}
	pending = appendCappedPending(pending, []byte("abcd"), 10)
	if string(pending) != "456789abcd" {
		t.Fatalf("expected newest 10 bytes, got %q", string(pending))
	}
	pending = appendCappedPending(pending, []byte("EFGHIJ"), 10)
	if string(pending) != "abcdEFGHIJ" {
		t.Fatalf("expected newest 10 bytes after second overflow, got %q", string(pending))
	}

	// Single chunk larger than limit keeps newest tail and MUST NOT alias caller's read buffer.
	readBuf := []byte("0123456789ABCDEF")
	capped := appendCappedPending(pending, readBuf, 6)
	if string(capped) != "ABCDEF" {
		t.Fatalf("expected newest 6 bytes, got %q", string(capped))
	}
	readBuf[len(readBuf)-1] = 'Z'
	if string(capped) != "ABCDEF" {
		t.Fatalf("appendCappedPending aliased caller read buffer: got %q", string(capped))
	}
}

type wave52StreamingPTY struct {
	mu       sync.Mutex
	chunks   [][]byte
	idx      int
	written  bytes.Buffer
	exitGate chan struct{}
}

func (f *wave52StreamingPTY) Read(p []byte) (int, error) {
	f.mu.Lock()
	if f.idx >= len(f.chunks) {
		f.mu.Unlock()
		return 0, io.EOF
	}
	ch := f.chunks[f.idx]
	f.idx++
	f.mu.Unlock()
	n := copy(p, ch)
	return n, nil
}

func (f *wave52StreamingPTY) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.written.Write(p)
}
func (f *wave52StreamingPTY) Close() error                     { return nil }
func (f *wave52StreamingPTY) Resize(int, int) error            { return nil }
func (f *wave52StreamingPTY) Wait() (int, error)               { <-f.exitGate; return 0, nil }
func (f *wave52StreamingPTY) GracefulStop(time.Duration) error { return nil }
func (f *wave52StreamingPTY) Kill() error                      { return nil }
func (f *wave52StreamingPTY) PID() int                         { return 52 }
func (f *wave52StreamingPTY) Written() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.written.String()
}

func TestWave52PTYSessionRunSplitQueriesIntegration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fp := &wave52StreamingPTY{
		chunks: [][]byte{
			[]byte("boot\x1b["),
			[]byte("6n\x1b]11;"),
			[]byte("?\x1b]10"),
			[]byte(";?ready\r\n"),
		},
		exitGate: make(chan struct{}),
	}
	sess := &ptySession{
		spec:         RunSpec{TaskID: "tsk_w52_pty_split", StationID: domain.StationCodex},
		emit:         func(AgentEvent) {},
		proc:         fp,
		ring:         pty.NewRingBuffer(64 * 1024),
		vt:           pty.NewVTScreen(120, 36, 100),
		tailer:       newLocalTranscriptTailer(domain.StationCodex, "tsk_w52_pty_split", t.TempDir(), "", time.Now()),
		alive:        true,
		ctx:          ctx,
		cancel:       cancel,
		doneCh:       make(chan struct{}),
		screenNotify: make(chan struct{}, 1),
		syncNotify:   make(chan struct{}, 1),
		ctrlEvCh:     make(chan AgentEvent, 16),
		ctrlEvDone:   make(chan struct{}),
	}
	go func() {
		defer close(sess.ctrlEvDone)
		for ev := range sess.ctrlEvCh {
			sess.emit(ev)
		}
	}()

	go sess.run("", false)

	want := "\x1b[1;1R\x1b]11;rgb:0d0d/1111/1717\x1b\\\x1b]10;rgb:e6e6/eded/f3f3\x1b\\"
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fp.Written() == want {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(fp.exitGate)
	select {
	case <-sess.doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ptySession.run to exit")
	}

	if got := fp.Written(); got != want {
		t.Fatalf("unexpected auto-replies written to PTY:\n got: %q\nwant: %q", got, want)
	}
}
