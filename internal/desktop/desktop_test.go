//go:build windows

package desktop

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAppIconAndFrontendURLAllowlist(t *testing.T) {
	normal := AppIcon(false)
	badged := AppIcon(true)
	if len(normal) == 0 || len(badged) == 0 {
		t.Fatalf("expected non-empty icon PNGs")
	}
	if bytes.Equal(normal, badged) {
		t.Fatalf("expected attention badge icon to differ from normal icon")
	}
	img, err := png.Decode(bytes.NewReader(badged))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if img.Bounds().Dx() != 256 || img.Bounds().Dy() != 256 {
		t.Fatalf("expected 256x256 icon, got %v", img.Bounds())
	}

	if !isFrontendURL("mygo://localhost/") || !isFrontendURL("http://mygo.localhost/index.html") {
		t.Fatalf("expected embedded frontend URLs to be allowed")
	}
	for _, bad := range []string{"https://evil.example/", "file:///C:/Windows/win.ini", "mygo://user@localhost/"} {
		if isFrontendURL(bad) {
			t.Fatalf("expected URL %q to be rejected", bad)
		}
	}
}

func TestAcquireSingleInstanceWakeLoopback(t *testing.T) {
	root := t.TempDir()
	var woken atomic.Bool
	first, already, err := AcquireSingleInstance(root, func() {
		woken.Store(true)
	})
	if err != nil || already || first == nil {
		t.Fatalf("first AcquireSingleInstance: already=%v err=%v", already, err)
	}
	defer first.Close()

	// Second acquisition on the same dataRoot should detect alreadyRunning and trigger wake callback
	second, already2, err := AcquireSingleInstance(root, nil)
	if err != nil || !already2 || second != nil {
		t.Fatalf("second AcquireSingleInstance: already=%v err=%v", already2, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for !woken.Load() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !woken.Load() {
		t.Fatalf("expected second launch to invoke onWake callback")
	}
}

func TestSoundPresetWAVGeneration(t *testing.T) {
	for _, p := range []string{"duang", "chime", "pop", "success", "bell", "radar", "alert"} {
		wav := buildPresetWAV(p, 80)
		if len(wav) <= 44 {
			t.Fatalf("preset %q produced empty WAV (%d bytes)", p, len(wav))
		}
		if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[36:40]) != "data" {
			t.Fatalf("preset %q has invalid WAV header", p)
		}
	}
	if wav := buildPresetWAV("none", 80); wav != nil {
		t.Fatalf("expected nil WAV for preset=none")
	}
	if wav := buildPresetWAV("system", 80); wav != nil {
		t.Fatalf("expected nil WAV for preset=system")
	}
	if wav := buildPresetWAV("chime", 0); wav != nil {
		t.Fatalf("expected nil WAV for volume=0")
	}
	// Verify volume scaling lowers peak amplitude
	peak := func(wav []byte) int {
		maxV := 0
		for i := 44; i+1 < len(wav); i += 2 {
			v := int(int16(uint16(wav[i]) | uint16(wav[i+1])<<8))
			if v < 0 {
				v = -v
			}
			if v > maxV {
				maxV = v
			}
		}
		return maxV
	}
	pLow := peak(buildPresetWAV("success", 30))
	pHigh := peak(buildPresetWAV("success", 90))
	if pLow == 0 || pLow >= pHigh {
		t.Fatalf("expected higher volume to have larger peak: low=%d high=%d", pLow, pHigh)
	}
}

func TestEvalEventPriorityCoalescing(t *testing.T) {
	c := NewController()
	c.evalMu.Lock()
	c.evalStateChanged = true
	c.evalScreens["t1"] = queuedScreen{payload: map[string]any{"taskId": "t1", "screen": "hello"}, prepend: true}
	c.evalScreenOrder = append(c.evalScreenOrder, "t1")
	c.evalSteps = append(c.evalSteps, AppEventPayload{Event: "task:step", Payload: map[string]any{"taskId": "t1"}})
	c.evalQueue = append(c.evalQueue, AppEventPayload{Event: "app:quit-prompt"})
	c.evalMu.Unlock()

	// Priority order: critical control queue -> state:changed -> coalesced screen (preserving prepend) -> task:step
	ev1, ok1 := c.popNextEvalEvent()
	ev2, ok2 := c.popNextEvalEvent()
	ev3, ok3 := c.popNextEvalEvent()
	ev4, ok4 := c.popNextEvalEvent()
	_, ok5 := c.popNextEvalEvent()
	if !ok1 || ev1.Event != "app:quit-prompt" || !ok2 || ev2.Event != "state:changed" ||
		!ok3 || ev3.Event != "task:screen" || !ok4 || ev4.Event != "task:step" || ok5 {
		t.Fatalf("unexpected priority pop sequence: %+v %+v %+v %+v ok5=%v", ev1, ev2, ev3, ev4, ok5)
	}
	scrMap, _ := ev3.Payload.(map[string]any)
	if scrMap["prepend"] != true {
		t.Fatalf("expected coalesced screen to preserve prepend=true, got %+v", scrMap)
	}
}

func TestEvalScreenCoalescingNeverDropsFullFrameBehindDockOnly(t *testing.T) {
	c := NewController()
	if !c.enqueueTaskScreen(map[string]any{"taskId": "t1", "screen": "full screen body", "mainHash": "H2"}) {
		t.Fatal("expected full frame enqueue")
	}
	// Simulate a 16ms dockOnly tick arriving before the queued full frame has been popped.
	if !c.enqueueTaskScreen(map[string]any{"taskId": "t1", "dockOnly": true, "mainHash": "H2", "dockScreen": "spinner", "summary": "Working..."}) {
		t.Fatal("expected dockOnly tick enqueue")
	}

	// Also verify visibility coalescing always emits the latest live winVisible value!
	c.winVisible.Store(false)
	c.evalMu.Lock()
	c.evalVisDirty = true
	c.evalMu.Unlock()
	c.winVisible.Store(true)

	evVis, okVis := c.popNextEvalEvent()
	if !okVis || evVis.Event != "window:visibility" {
		t.Fatalf("expected coalesced window:visibility first, got %+v ok=%v", evVis, okVis)
	}
	visMap, _ := evVis.Payload.(map[string]bool)
	if !visMap["visible"] {
		t.Fatalf("expected visibility event to reflect latest live winVisible=true, got %+v", visMap)
	}

	evScr, okScr := c.popNextEvalEvent()
	if !okScr || evScr.Event != "task:screen" {
		t.Fatalf("expected task:screen, got %+v ok=%v", evScr, okScr)
	}
	m, _ := evScr.Payload.(map[string]any)
	if m["dockOnly"] == true || m["screen"] != "full screen body" || m["summary"] != "Working..." {
		t.Fatalf("full frame must never be overwritten by dockOnly tick, got %+v", m)
	}
}

func TestResolveWebViewUserDataFallbackWhenLocked(t *testing.T) {
	tmp := t.TempDir()
	lockDir := filepath.Join(tmp, "星舵 StarHelm", "WebView2", "EBWebView", "Default")
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	lockPath := filepath.Join(lockDir, "LOCK")
	if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
		t.Fatalf("write lock: %v", err)
	}
	if got := resolveWebViewUserDataFallback(tmp, "星舵 StarHelm", 150*time.Millisecond); got != "" {
		t.Fatalf("expected empty fallback when LOCK is free, got %q", got)
	}
	fh, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer fh.Close()
	got := resolveWebViewUserDataFallback(tmp, "星舵 StarHelm", 250*time.Millisecond)
	if got == "" || !strings.Contains(got, "WebView2-recovery-") {
		t.Fatalf("expected recovery fallback dir when LOCK is held, got %q", got)
	}
}

func TestEvalScreenCoalescingMergesLineDeltas(t *testing.T) {
	c := NewController()
	// 1) Full frame (seq 1) + Delta (baseSeq 1 -> seq 2) folds cleanly onto the full frame
	c.enqueueTaskScreen(map[string]any{"taskId": "t1", "seq": uint64(1), "screen": "line0\nline1\nline2\nline3"})
	c.enqueueTaskScreen(map[string]any{"taskId": "t1", "delta": true, "baseSeq": uint64(1), "seq": uint64(2), "keepLines": 3, "tail": "line3-edit\nline4"})
	ev1, ok1 := c.popNextEvalEvent()
	if !ok1 {
		t.Fatal("expected folded full frame")
	}
	m1 := ev1.Payload.(map[string]any)
	if m1["delta"] == true || m1["seq"] != uint64(2) || m1["screen"] != "line0\nline1\nline2\nline3-edit\nline4" {
		t.Fatalf("unexpected folded full frame: %+v", m1)
	}

	// 2) Delta (baseSeq 2 -> seq 3) + Delta (baseSeq 3 -> seq 4) + dockOnly merges into one valid delta (baseSeq 2 -> seq 4)!
	c.enqueueTaskScreen(map[string]any{"taskId": "t1", "delta": true, "baseSeq": uint64(2), "seq": uint64(3), "keepLines": 4, "tail": "line4-v2\nline5"})
	c.enqueueTaskScreen(map[string]any{"taskId": "t1", "delta": true, "baseSeq": uint64(3), "seq": uint64(4), "keepLines": 5, "tail": "line5-v2\nline6"})
	c.enqueueTaskScreen(map[string]any{"taskId": "t1", "dockOnly": true, "dockScreen": "spinner", "summary": "Streaming..."})
	ev2, ok2 := c.popNextEvalEvent()
	if !ok2 {
		t.Fatal("expected merged delta frame")
	}
	m2 := ev2.Payload.(map[string]any)
	if m2["delta"] != true || m2["baseSeq"] != uint64(2) || m2["seq"] != uint64(4) || m2["keepLines"] != 4 || m2["tail"] != "line4-v2\nline5-v2\nline6" || m2["summary"] != "Streaming..." {
		t.Fatalf("unexpected merged delta frame: %+v", m2)
	}

	// 3) Out-of-order older frame (seq 3 < queued seq 5) MUST be dropped; mismatched delta MUST NOT clobber queued FULL frame!
	c.enqueueTaskScreen(map[string]any{"taskId": "t2", "seq": uint64(5), "screen": "fresh-full-screen"})
	c.enqueueTaskScreen(map[string]any{"taskId": "t2", "seq": uint64(3), "screen": "stale-old-screen"})
	c.enqueueTaskScreen(map[string]any{"taskId": "t2", "delta": true, "baseSeq": uint64(9), "seq": uint64(10), "keepLines": 1, "tail": "mismatched-delta"})
	ev3, ok3 := c.popNextEvalEvent()
	if !ok3 {
		t.Fatal("expected preserved full frame")
	}
	m3 := ev3.Payload.(map[string]any)
	if m3["delta"] == true || m3["seq"] != uint64(5) || m3["screen"] != "fresh-full-screen" {
		t.Fatalf("expected queued FULL frame seq=5 preserved against stale/mismatched frames, got %+v", m3)
	}
}

func TestChatStreamCoalescingNeverDropsCriticalControlEvents(t *testing.T) {
	c := NewController()
	// Enqueue critical control events first.
	c.evalMu.Lock()
	c.evalQueue = append(c.evalQueue,
		AppEventPayload{Event: "app:quit-prompt"},
		AppEventPayload{Event: "update:progress", Payload: map[string]any{"percent": 50}},
	)
	c.evalMu.Unlock()

	// Flood 500 chat:stream updates across two sessions; they must coalesce latest-wins per sessionId
	// and NEVER enter or overflow evalQueue.
	for i := 0; i < 500; i++ {
		c.enqueueChatStream(map[string]any{"sessionId": "s1", "text": "s1-chunk", "seq": i})
		c.enqueueChatStream(map[string]any{"sessionId": "s2", "text": "s2-chunk", "seq": i})
	}

	ev1, ok1 := c.popNextEvalEvent()
	ev2, ok2 := c.popNextEvalEvent()
	ev3, ok3 := c.popNextEvalEvent()
	ev4, ok4 := c.popNextEvalEvent()
	_, ok5 := c.popNextEvalEvent()

	if !ok1 || ev1.Event != "app:quit-prompt" || !ok2 || ev2.Event != "update:progress" {
		t.Fatalf("critical control events were dropped or reordered: ev1=%+v ev2=%+v", ev1, ev2)
	}
	if !ok3 || ev3.Event != "chat:stream" || !ok4 || ev4.Event != "chat:stream" || ok5 {
		t.Fatalf("expected exactly 2 coalesced chat:stream events, got ev3=%+v ev4=%+v ok5=%v", ev3, ev4, ok5)
	}
	m3 := ev3.Payload.(map[string]any)
	m4 := ev4.Payload.(map[string]any)
	if m3["sessionId"] != "s1" || m3["seq"] != 499 || m4["sessionId"] != "s2" || m4["seq"] != 499 {
		t.Fatalf("expected latest-wins seq=499 per session, got m3=%+v m4=%+v", m3, m4)
	}
}

func TestAcquireSingleInstanceWaitOnlyNeverWakesOrTerminates(t *testing.T) {
	root := t.TempDir()
	var woken atomic.Bool
	first, already, err := AcquireSingleInstance(root, func() {
		woken.Store(true)
	})
	if err != nil || already || first == nil {
		t.Fatalf("first AcquireSingleInstance: already=%v err=%v", already, err)
	}
	defer first.Close()

	second, already2, err := AcquireSingleInstanceWithOptions(root, nil, true)
	if err != nil || !already2 || second != nil {
		t.Fatalf("waitOnly AcquireSingleInstanceWithOptions: already=%v err=%v second=%v", already2, err, second)
	}
	time.Sleep(100 * time.Millisecond)
	if woken.Load() {
		t.Fatalf("waitOnly acquisition must NEVER POST /wake to the exiting instance")
	}
}

func TestIsDesktopUIPIBlockedFastNoPanic(t *testing.T) {
	_ = IsDesktopUIPIBlocked()
}
