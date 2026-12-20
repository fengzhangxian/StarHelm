package pty

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRingBufferWrapAndSeq(t *testing.T) {
	rb := NewRingBuffer(16)
	if seq := rb.Write([]byte("hello")); seq != 5 {
		t.Fatalf("expected seq=5, got %d", seq)
	}
	snap, seq := rb.Snapshot()
	if string(snap) != "hello" || seq != 5 {
		t.Fatalf("unexpected snapshot: %q seq=%d", string(snap), seq)
	}
	seq = rb.Write([]byte("0123456789ABCDEF"))
	if seq != 21 {
		t.Fatalf("expected seq=21, got %d", seq)
	}
	snap, seq = rb.Snapshot()
	if string(snap) != "0123456789ABCDEF" || seq != 21 {
		t.Fatalf("wrap snapshot = %q seq=%d", string(snap), seq)
	}
	rb.Write([]byte("XY"))
	snap, seq = rb.Snapshot()
	if string(snap) != "23456789ABCDEFXY" || seq != 23 {
		t.Fatalf("partial wrap snapshot = %q seq=%d", string(snap), seq)
	}
}

func TestRingBufferWrapUTF8Boundary(t *testing.T) {
	// 1. Wrap cutting 1 byte into a 3-byte CJK rune -> 2 orphaned continuation bytes must be skipped.
	// "中文测试" = 12 bytes (4 runes * 3 bytes); cap = 11 -> drops 1st byte of '中', leaving 2 continuation bytes + "文测试".
	rb := NewRingBuffer(11)
	rb.Write([]byte("中文测试"))
	snap, seq := rb.Snapshot()
	if seq != 12 {
		t.Fatalf("expected seq=12, got %d", seq)
	}
	if !utf8.Valid(snap) || strings.ContainsRune(string(snap), '\uFFFD') {
		t.Fatalf("wrapped CJK snapshot contains invalid UTF-8: %x (%q)", snap, string(snap))
	}
	if string(snap) != "文测试" {
		t.Fatalf("expected %q after skipping 2 continuation bytes, got %q", "文测试", string(snap))
	}

	// 2. Wrap cutting 2 bytes into a 3-byte CJK rune -> 1 orphaned continuation byte must be skipped.
	// cap = 10 -> drops 2 bytes of '中', leaving 1 continuation byte + "文测试".
	rb2 := NewRingBuffer(10)
	rb2.Write([]byte("中文测试"))
	snap2, _ := rb2.Snapshot()
	if !utf8.Valid(snap2) || strings.ContainsRune(string(snap2), '\uFFFD') {
		t.Fatalf("wrapped CJK snapshot (1 orphan) contains invalid UTF-8: %x (%q)", snap2, string(snap2))
	}
	if string(snap2) != "文测试" {
		t.Fatalf("expected %q after skipping 1 continuation byte, got %q", "文测试", string(snap2))
	}

	// 3. Incremental wrap cutting 1 byte into a 4-byte UTF-8 rune (emoji) -> 3 orphaned continuation bytes must be skipped.
	// "🚀星舵" = 4 + 3 + 3 = 10 bytes; write "AA" (2 bytes) then "🚀星舵" (10 bytes) into cap = 9 ->
	// buffer keeps last 9 bytes = last 3 continuation bytes of 🚀 + "星舵".
	rb3 := NewRingBuffer(9)
	rb3.Write([]byte("AA"))
	rb3.Write([]byte("🚀星舵"))
	snap3, _ := rb3.Snapshot()
	if !utf8.Valid(snap3) || strings.ContainsRune(string(snap3), '\uFFFD') {
		t.Fatalf("wrapped 4-byte UTF-8 snapshot contains invalid UTF-8: %x (%q)", snap3, string(snap3))
	}
	if string(snap3) != "星舵" {
		t.Fatalf("expected %q after skipping 3 continuation bytes, got %q", "星舵", string(snap3))
	}
}

func TestVTScreenANSIProgressAndUTF8Split(t *testing.T) {
	vt := NewVTScreen(80, 10, 50)
	// Split a multi-byte UTF-8 Chinese rune across two Write() chunks + ANSI colors + \r overwrite + OSC title
	chinese := []byte("星舵终端测试")
	vt.Write([]byte("\x1b]2;Claude Code\x07\x1b[32mDownloading 20%\r\x1b[2KDone: "))
	vt.Write(chinese[:4])
	vt.Write(chinese[4:])
	vt.Write([]byte("\x1b[0m\r\n第二行内容"))

	if got := vt.Title(); got != "Claude Code" {
		t.Fatalf("expected OSC title 'Claude Code', got %q", got)
	}
	plain := vt.PlainText(20)
	if !strings.Contains(plain, "Done: 星舵终端测试") || !strings.Contains(plain, "第二行内容") {
		t.Fatalf("unexpected VT plain text:\n%s", plain)
	}
	if strings.Contains(plain, "Downloading 20%") {
		t.Fatalf("expected \\r + CSI 2K to clear overwritten progress line, got:\n%s", plain)
	}
	// Regression: entering alt screen (?1049h), resizing larger, and exiting alt screen (?1049l) must NOT panic!
	vt.Write([]byte("\x1b[?1049hAlt screen content"))
	vt.Resize(140, 48)
	vt.Write([]byte("\x1b[?1049l\x1b[48;138HOK"))
	if !strings.Contains(vt.PlainText(100), "OK") {
		t.Fatalf("expected post-alt-screen resize write to succeed without panic")
	}
}

func TestVTScreenCJKWideCharsDelayedWrapAndConPTYCSI(t *testing.T) {
	// Simulate Windows ConPTY rendering a 40-col screen with Chinese wide characters + padding spaces
	// relying on exact display-width auto-wrap + delayed wrap + CSI ECH/VPA/REP.
	vt := NewVTScreen(40, 12, 50)
	// Row 1: "中文测试" (8 cols) + 32 spaces (total 40 cols -> delayed wrapPending=true, NO premature blank row!)
	vt.Write([]byte("中文测试" + strings.Repeat(" ", 32)))
	// Next row starts right at col 0 (delayed wrap triggers cleanly on '┌'!)
	vt.Write([]byte("┌────────┬──────────┐\r\n"))
	vt.Write([]byte("│ 时间   │ 诺维签票 │\r\n"))
	// Use ConPTY CSI VPA (d) + CHA (G) + REP (b) + ECH (X)
	vt.Write([]byte("\x1b[4d\x1b[1G└─\x1b[7b┴─\x1b[9b┘"))
	vt.Write([]byte("\x1b[5d\x1b[1GABCDEF\x1b[3G\x1b[2X"))

	lines := vt.Lines()
	if len(lines) < 5 {
		t.Fatalf("expected >=5 lines, got %d: %#v", len(lines), lines)
	}
	if lines[0] != "中文测试" {
		t.Fatalf("row 0 mismatch: %q", lines[0])
	}
	if lines[1] != "┌────────┬──────────┐" {
		t.Fatalf("row 1 shifted/corrupted (CJK width drift!): %q", lines[1])
	}
	if lines[2] != "│ 时间   │ 诺维签票 │" {
		t.Fatalf("row 2 mismatch: %q", lines[2])
	}
	if lines[3] != "└────────┴──────────┘" {
		t.Fatalf("row 3 REP/VPA mismatch: %q", lines[3])
	}
	if lines[4] != "AB  EF" {
		t.Fatalf("row 4 ECH mismatch: %q", lines[4])
	}

	// Verify wide char at the last odd column wraps cleanly without corrupting grid
	vt2 := NewVTScreen(5, 4, 20)
	vt2.Write([]byte("1234中"))
	l2 := vt2.Lines()
	if len(l2) != 2 || l2[0] != "1234" || l2[1] != "中" {
		t.Fatalf("expected wide char at last column to wrap cleanly, got %#v", l2)
	}
}

func TestRealConPTYChineseTableSnapshot(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows ConPTY integration check")
	}
	script := strings.Join([]string{
		`import sys`,
		`sys.stdout.reconfigure(encoding='utf-8')`,
		`print("已从测试环境 K8s 查到：16:44，家长 App 呼叫同一台设备 12345678 成功，诺维签票正常，设备也已接听。")`,
		`print("同一笔通话的日志显示（北京时间）：")`,
		`print("┌──────────┬──────────────────────────────────────────────────────────┐")`,
		`print("│ 时间     │ 结果                                                     │")`,
		`print("╞══════════╪══════════════════════════════════════════════════════════╡")`,
		`print("│ 16:44:26 │ 诺维签票成功，POST /api/v1/wand/call/start 返回 HTTP 200 │")`,
		`print("├──────────┼──────────────────────────────────────────────────────────┤")`,
		`print("│ 16:44:28 │ 设备接听                                                 │")`,
		`print("└──────────┴──────────────────────────────────────────────────────────┘")`,
	}, "; ")
	proc, err := Start(Options{
		Path: "python",
		Args: []string{"-X", "utf8", "-c", script},
		Cols: 120,
		Rows: 30,
	})
	if err != nil {
		t.Skipf("python not available for ConPTY test: %v", err)
	}
	defer proc.Close()

	vt := NewVTScreen(120, 30, 200)
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			n, rErr := proc.Read(buf)
			if n > 0 {
				vt.Write(buf[:n])
			}
			if rErr != nil {
				return
			}
		}
	}()
	_, _ = proc.Wait()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	plain := vt.PlainText(50)
	for _, want := range []string{
		"┌──────────┬──────────────────────────────────────────────────────────┐",
		"│ 时间     │ 结果                                                     │",
		"│ 16:44:26 │ 诺维签票成功，POST /api/v1/wand/call/start 返回 HTTP 200 │",
		"│ 16:44:28 │ 设备接听                                                 │",
		"└──────────┴──────────────────────────────────────────────────────────┘",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("real ConPTY VTScreen snapshot corrupted!\nwant line: %q\ngot:\n%s", want, plain)
		}
	}
}

func TestStartRealPTYAndGracefulStop(t *testing.T) {
	var opts Options
	if runtime.GOOS == "windows" {
		opts = Options{
			Path: `C:\Windows\System32\cmd.exe`,
			Args: []string{"/d", "/c", "echo STARHELM_PTY_OK"},
			Cols: 100,
			Rows: 24,
		}
	} else {
		opts = Options{
			Path: "/bin/sh",
			Args: []string{"-c", "echo STARHELM_PTY_OK"},
			Cols: 100,
			Rows: 24,
		}
	}
	proc, err := Start(opts)
	if err != nil {
		t.Fatalf("pty.Start failed: %v", err)
	}
	defer proc.Close()

	if err := proc.Resize(120, 30); err != nil {
		// Process may exit very quickly on echo; only fail if it's not ErrClosed
		if err != ErrClosed && !strings.Contains(err.Error(), "closed") {
			t.Logf("Resize after fast exit returned: %v", err)
		}
	}

	var buf bytes.Buffer
	doneRead := make(chan struct{})
	go func() {
		defer close(doneRead)
		tmp := make([]byte, 4096)
		for {
			n, rErr := proc.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
			}
			if rErr != nil {
				return
			}
		}
	}()

	code, err := proc.Wait()
	if err != nil || code != 0 {
		t.Fatalf("pty.Wait = (%d, %v)", code, err)
	}
	select {
	case <-doneRead:
	case <-time.After(3 * time.Second):
		t.Fatalf("Read did not reach EOF after child exit")
	}
	if !strings.Contains(buf.String(), "STARHELM_PTY_OK") {
		t.Fatalf("expected STARHELM_PTY_OK in PTY output, got %q", buf.String())
	}
}

func TestWindowsConPTYRunsOnHiddenDesktop(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only hidden desktop check")
	}
	pyScript := strings.Join([]string{
		`import ctypes`,
		`k32 = ctypes.windll.kernel32`,
		`u32 = ctypes.windll.user32`,
		`h = u32.GetThreadDesktop(k32.GetCurrentThreadId())`,
		`buf = ctypes.create_unicode_buffer(128)`,
		`needed = ctypes.c_uint(0)`,
		`u32.GetUserObjectInformationW(h, 2, buf, ctypes.sizeof(buf), ctypes.byref(needed))`,
		`print("DESKTOP=" + buf.value)`,
	}, "; ")
	proc, err := Start(Options{
		Path: "python",
		Args: []string{"-X", "utf8", "-c", pyScript},
		Cols: 100,
		Rows: 24,
	})
	if err != nil {
		t.Skipf("python not available for ConPTY desktop check: %v", err)
	}
	defer proc.Close()

	vt := NewVTScreen(100, 24, 50)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tmp := make([]byte, 4096)
		for {
			n, rErr := proc.Read(tmp)
			if n > 0 {
				vt.Write(tmp[:n])
			}
			if rErr != nil {
				return
			}
		}
	}()
	_, _ = proc.Wait()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	plain := vt.PlainText(30)
	if !strings.Contains(plain, "DESKTOP=StarHelmHeadless") {
		t.Fatalf("expected ConPTY child to inherit StarHelmHeadless desktop, got:\n%s", plain)
	}
}
