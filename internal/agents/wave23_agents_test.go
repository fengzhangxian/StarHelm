package agents

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/pty"
)

func TestPTYSessionEmitEventCloseCtrlEventsNoDeadlockOrPanic(t *testing.T) {
	t.Run("full_channel_blocked_emitters_unblock_on_close", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		sess := &ptySession{
			spec:     RunSpec{TaskID: "tsk_w23_full", RunID: "run_w23_full", StationID: domain.StationClaude},
			runID:    "run_w23_full",
			emit:     func(AgentEvent) {},
			ctx:      ctx,
			cancel:   cancel,
			evStopCh: make(chan struct{}),
			ctrlEvCh: make(chan AgentEvent, 256),
		}

		// Fill ctrlEvCh completely (256/256) with no consumer reading it.
		for i := 0; i < cap(sess.ctrlEvCh); i++ {
			sess.emitEvent(AgentEvent{Kind: EventTurnActive, Phase: "fill"})
		}
		if len(sess.ctrlEvCh) != 256 {
			t.Fatalf("expected ctrlEvCh to be full (256), got %d", len(sess.ctrlEvCh))
		}

		// Launch multiple concurrent emitters that will block waiting to send on full ctrlEvCh.
		const workers = 16
		var started atomic.Int32
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			idx := i
			go func() {
				defer wg.Done()
				started.Add(1)
				if idx%3 == 0 {
					sess.emitEvent(AgentEvent{Kind: EventTermScreen, Screen: "screen"})
				}
				sess.emitEvent(AgentEvent{Kind: EventStep, Step: &domain.StepEvent{Kind: "TOOL", Title: "blocked"}})
			}()
		}

		deadline := time.Now().Add(time.Second)
		for started.Load() < workers && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		// Give blocked senders a brief moment to enter the channel select under evMu.RLock().
		time.Sleep(15 * time.Millisecond)

		closedDone := make(chan struct{})
		go func() {
			defer close(closedDone)
			sess.closeCtrlEvents()
		}()

		select {
		case <-closedDone:
		case <-time.After(2 * time.Second):
			t.Fatal("closeCtrlEvents deadlocked while ctrlEvCh was full and emitters were blocked")
		}

		emittersDone := make(chan struct{})
		go func() {
			wg.Wait()
			close(emittersDone)
		}()
		select {
		case <-emittersDone:
		case <-time.After(2 * time.Second):
			t.Fatal("blocked emitEvent goroutines did not exit after closeCtrlEvents")
		}

		// Subsequent emitEvent and idempotent closeCtrlEvents must never panic.
		sess.emitEvent(AgentEvent{Kind: EventCompleted, Summary: "after-close"})
		sess.emitEvent(AgentEvent{Kind: EventTermScreen, Screen: "after-close"})
		sess.closeCtrlEvents()
	})

	t.Run("concurrent_emitters_and_close_stress_zero_panic", func(t *testing.T) {
		for round := 0; round < 20; round++ {
			ctx, cancel := context.WithCancel(context.Background())
			var received atomic.Int64
			sess := &ptySession{
				spec:       RunSpec{TaskID: "tsk_w23_stress", RunID: "run_w23_stress", StationID: domain.StationCodex},
				runID:      "run_w23_stress",
				emit:       func(AgentEvent) { received.Add(1) },
				ctx:        ctx,
				cancel:     cancel,
				evStopCh:   make(chan struct{}),
				ctrlEvCh:   make(chan AgentEvent, 8),
				ctrlEvDone: make(chan struct{}),
			}
			go func() {
				defer close(sess.ctrlEvDone)
				for ev := range sess.ctrlEvCh {
					sess.emit(ev)
				}
			}()

			var wg sync.WaitGroup
			for w := 0; w < 8; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for j := 0; j < 40; j++ {
						sess.emitEvent(AgentEvent{Kind: EventTurnActive, Phase: "work"})
						sess.emitEvent(AgentEvent{Kind: EventTermScreen, Screen: "frame"})
					}
				}()
			}

			time.Sleep(time.Millisecond)
			sess.closeCtrlEvents()
			cancel()
			wg.Wait()
		}
	})
}

type cprBlockingPTYProcess struct {
	mu           sync.Mutex
	reads        [][]byte
	readIdx      int
	readDoneCh   chan struct{}
	writeStarted chan struct{}
	writeGate    chan struct{}
	writes       []string
	exitCh       chan int
	closed       bool
}

func (p *cprBlockingPTYProcess) Read(b []byte) (int, error) {
	p.mu.Lock()
	if p.readIdx < len(p.reads) {
		chunk := p.reads[p.readIdx]
		p.readIdx++
		p.mu.Unlock()
		n := copy(b, chunk)
		return n, nil
	}
	if p.readDoneCh != nil {
		select {
		case <-p.readDoneCh:
		default:
			close(p.readDoneCh)
		}
	}
	p.mu.Unlock()
	return 0, io.EOF
}

func (p *cprBlockingPTYProcess) Write(data []byte) (int, error) {
	if p.writeStarted != nil {
		select {
		case <-p.writeStarted:
		default:
			close(p.writeStarted)
		}
	}
	if p.writeGate != nil {
		<-p.writeGate
	}
	p.mu.Lock()
	p.writes = append(p.writes, string(data))
	p.mu.Unlock()
	return len(data), nil
}

func (p *cprBlockingPTYProcess) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return nil
}
func (p *cprBlockingPTYProcess) Resize(int, int) error            { return nil }
func (p *cprBlockingPTYProcess) Wait() (int, error)               { return <-p.exitCh, nil }
func (p *cprBlockingPTYProcess) GracefulStop(time.Duration) error { return nil }
func (p *cprBlockingPTYProcess) Kill() error                      { return nil }
func (p *cprBlockingPTYProcess) PID() int                         { return 4242 }

func TestPTYSessionCPRAutoReplyAsyncAndSerializedWithWriteMu(t *testing.T) {
	proc := &cprBlockingPTYProcess{
		reads: [][]byte{
			[]byte("boot\x1b[6n"),
			[]byte("after-cpr-stdout-still-flows\r\n"),
		},
		readDoneCh:   make(chan struct{}),
		writeStarted: make(chan struct{}),
		writeGate:    make(chan struct{}),
		exitCh:       make(chan int, 1),
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sess := &ptySession{
		spec:         RunSpec{TaskID: "tsk_w23_cpr", RunID: "run_w23_cpr", StationID: domain.StationCodex},
		runID:        "run_w23_cpr",
		emit:         func(AgentEvent) {},
		proc:         proc,
		ring:         pty.NewRingBuffer(64 * 1024),
		vt:           pty.NewVTScreen(120, 36, 100),
		tailer:       newLocalTranscriptTailer(domain.StationCodex, "tsk_w23_cpr", t.TempDir(), "sid", time.Now()),
		ctx:          ctx,
		cancel:       cancel,
		alive:        true,
		lastOutputAt: time.Now(),
		doneCh:       make(chan struct{}),
		screenNotify: make(chan struct{}, 1),
		syncNotify:   make(chan struct{}, 1),
		evStopCh:     make(chan struct{}),
		ctrlEvCh:     make(chan AgentEvent, 32),
		ctrlEvDone:   make(chan struct{}),
	}
	go func() {
		defer close(sess.ctrlEvDone)
		for ev := range sess.ctrlEvCh {
			sess.emit(ev)
		}
	}()

	// Hold writeMu BEFORE starting run(): CPR auto-reply must wait for writeMu while stdout reader
	// finishes draining all stdout chunks without stalling!
	sess.writeMu.Lock()
	go sess.run("", false)

	// Stdout reader must finish reading both chunks even though writeMu is held and proc.Write is gated.
	select {
	case <-proc.readDoneCh:
	case <-time.After(2 * time.Second):
		sess.writeMu.Unlock()
		close(proc.writeGate)
		proc.exitCh <- 0
		t.Fatal("stdout reader stalled while writeMu was held during CPR query")
	}

	// Because writeMu is still held, proc.Write must NOT have been entered yet!
	select {
	case <-proc.writeStarted:
		sess.writeMu.Unlock()
		close(proc.writeGate)
		proc.exitCh <- 0
		t.Fatal("CPR auto-reply bypassed writeMu and called proc.Write while writeMu was held")
	case <-time.After(40 * time.Millisecond):
	}

	// Release writeMu and gate: CPR reply must now be written cleanly.
	sess.writeMu.Unlock()
	close(proc.writeGate)

	deadline := time.Now().Add(2 * time.Second)
	for {
		proc.mu.Lock()
		got := append([]string(nil), proc.writes...)
		proc.mu.Unlock()
		if len(got) > 0 {
			if got[0] != "\x1b[1;1R" {
				proc.exitCh <- 0
				t.Fatalf("expected CPR reply \\x1b[1;1R, got %q", got[0])
			}
			break
		}
		if time.Now().After(deadline) {
			proc.exitCh <- 0
			t.Fatal("timed out waiting for async CPR auto-reply after releasing writeMu")
		}
		time.Sleep(10 * time.Millisecond)
	}

	proc.exitCh <- 0
	select {
	case <-sess.doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("ptySession.run did not exit cleanly")
	}
}

func TestLocalTranscriptTailerOver4MBLineAdvancesOffsetAccurately(t *testing.T) {
	claudeRoot := t.TempDir()
	workDir := `D:\repo`
	claudeSID := "w23-oversized-sid"
	projDir := filepath.Join(claudeRoot, claudeProjectDirSlug(workDir))
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	logFile := filepath.Join(projDir, claudeSID+".jsonl")

	// Build a single JSONL line strictly > 4 MB (5 MB + 321 bytes), followed by a valid JSONL line.
	hugePayload := strings.Repeat("x", 5*1024*1024+321)
	hugeLine := `{"type":"user","message":{"role":"user","content":"` + hugePayload + `"}}` + "\n"
	validLine1 := `{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"oversized-line-recovery-ok"}]}}` + "\n"

	if err := os.WriteFile(logFile, []byte(hugeLine+validLine1), 0o600); err != nil {
		t.Fatalf("write initial jsonl failed: %v", err)
	}

	tailer := newLocalTranscriptTailer(domain.StationClaude, "tsk_w23_tail", workDir, claudeSID, time.Now().Add(-time.Second))
	tailer.claudeRoot = claudeRoot

	d1 := tailer.Poll("run_w23_1", false)
	wantOffset1 := int64(len(hugeLine) + len(validLine1))
	if tailer.offset != wantOffset1 {
		t.Fatalf("offset under-advanced after >4MB line: got %d, want %d (delta=%d)", tailer.offset, wantOffset1, wantOffset1-tailer.offset)
	}
	if !d1.TurnDone || len(d1.Steps) != 1 || d1.Steps[0].Kind != "OUT" || d1.LastReply != "oversized-line-recovery-ok" {
		t.Fatalf("expected valid line after >4MB line to parse cleanly, got %+v", d1)
	}

	// Second poll with no new data must be a clean no-op (proves offset did not lag inside the 5MB line).
	dIdle := tailer.Poll("run_w23_1", false)
	if len(dIdle.Steps) != 0 || dIdle.TurnDone || tailer.offset != wantOffset1 {
		t.Fatalf("expected clean no-op poll after >4MB line, got delta=%+v offset=%d", dIdle, tailer.offset)
	}

	// Append a partial >4MB line (without trailing '\n' yet): offset must NOT advance prematurely.
	partialHuge := `{"type":"user","message":{"role":"user","content":"` + strings.Repeat("y", 4*1024*1024+777)
	f, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open append failed: %v", err)
	}
	if _, err := f.WriteString(partialHuge); err != nil {
		_ = f.Close()
		t.Fatalf("append partial huge line failed: %v", err)
	}
	_ = f.Close()

	dPartial := tailer.Poll("run_w23_1", false)
	if tailer.offset != wantOffset1 || len(dPartial.Steps) != 0 {
		t.Fatalf("expected incomplete >4MB line not to advance offset or emit steps, got offset=%d (want %d) delta=%+v", tailer.offset, wantOffset1, dPartial)
	}

	// Finish the >4MB line with closing JSON + '\n', followed by another valid JSONL line.
	hugeTail := `"}}` + "\n"
	validLine2 := `{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"second-append-after-huge-ok"}]}}` + "\n"
	f, err = os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open append 2 failed: %v", err)
	}
	if _, err := f.WriteString(hugeTail + validLine2); err != nil {
		_ = f.Close()
		t.Fatalf("append huge tail + valid line 2 failed: %v", err)
	}
	_ = f.Close()

	d2 := tailer.Poll("run_w23_1", false)
	wantOffset2 := wantOffset1 + int64(len(partialHuge)+len(hugeTail)+len(validLine2))
	if tailer.offset != wantOffset2 {
		t.Fatalf("offset mismatch after completing second >4MB line: got %d, want %d", tailer.offset, wantOffset2)
	}
	if !d2.TurnDone || len(d2.Steps) != 1 || d2.LastReply != "second-append-after-huge-ok" {
		t.Fatalf("expected valid line 2 to parse cleanly, got %+v", d2)
	}
}
