package desktop

import "testing"

func TestWave36DetailCompanionLifecycleGuards(t *testing.T) {
	c := NewController()

	// 1. Open -> Close while window creation is in flight: stale Open must NOT show/emit and MUST hide.
	gen1, wasOpen := c.beginWidgetDetailOpen("task-1")
	if wasOpen || gen1 == 0 {
		t.Fatalf("expected first detail open gen>0 wasOpen=false, got gen=%d wasOpen=%v", gen1, wasOpen)
	}
	closeGen1, closeWasOpen := c.beginWidgetDetailClose()
	if !closeWasOpen || closeGen1 <= gen1 {
		t.Fatalf("expected detail close wasOpen=true closeGen>%d, got wasOpen=%v closeGen=%d", gen1, closeWasOpen, closeGen1)
	}

	var hideCalled, commitCalled bool
	if ok := c.commitWidgetDetailOpen(gen1, func() { hideCalled = true }, func(bool, WidgetOptions) { commitCalled = true }); ok {
		t.Fatalf("expected stale detail open after close to abort")
	}
	if !hideCalled || commitCalled {
		t.Fatalf("expected stale detail open after close to hide=true commit=false, got hide=%v commit=%v", hideCalled, commitCalled)
	}
	if c.widgetDetailOpenFlag.Load() {
		t.Fatalf("expected widgetDetailOpenFlag to stay false after close")
	}

	// Normal Close commits cleanly when no intervening Open happened.
	var closedExec bool
	if ok := c.commitWidgetDetailClose(closeGen1, func() { closedExec = true }); !ok || !closedExec {
		t.Fatalf("expected matching detail close to execute, ok=%v closedExec=%v", ok, closedExec)
	}

	// 2. Close -> Open before Close's RunOnMain executes: stale Close must NOT hide/emit closed!
	gen2, _ := c.beginWidgetDetailOpen("task-2")
	closeGen2, _ := c.beginWidgetDetailClose()
	gen3, _ := c.beginWidgetDetailOpen("task-3")
	if gen3 <= closeGen2 {
		t.Fatalf("expected monotonic detail gen: gen3=%d <= closeGen2=%d", gen3, closeGen2)
	}

	var staleCloseCalled bool
	if ok := c.commitWidgetDetailClose(closeGen2, func() { staleCloseCalled = true }); ok || staleCloseCalled {
		t.Fatalf("expected stale detail close after reopen to be ignored, ok=%v called=%v", ok, staleCloseCalled)
	}

	// Stale Open (gen2) superseded by Open (gen3) must NOT commit AND must NOT hide gen3's window.
	var hideSuperseded, commitSuperseded bool
	if ok := c.commitWidgetDetailOpen(gen2, func() { hideSuperseded = true }, func(bool, WidgetOptions) { commitSuperseded = true }); ok {
		t.Fatalf("expected superseded detail open gen2 to abort")
	}
	if hideSuperseded || commitSuperseded {
		t.Fatalf("expected superseded detail open to neither hide nor commit, got hide=%v commit=%v", hideSuperseded, commitSuperseded)
	}

	// Stale rollback for gen2 must NOT clear gen3's open state.
	c.rollbackWidgetDetailOpen(gen2)
	var commitGen3 bool
	if ok := c.commitWidgetDetailOpen(gen3, func() { t.Fatalf("unexpected hide on active gen3") }, func(bool, WidgetOptions) { commitGen3 = true }); !ok || !commitGen3 {
		t.Fatalf("expected active detail open gen3 to commit, ok=%v commit=%v", ok, commitGen3)
	}
}

func TestWave36CreateCompanionLifecycleGuards(t *testing.T) {
	c := NewController()

	// 1. Open -> Close during ensure: stale Open aborts, hides, does not show/emit.
	gen1, wasOpen := c.beginWidgetCreateOpen(map[string]any{"title": "draft-1"})
	if wasOpen || gen1 == 0 {
		t.Fatalf("expected first create open gen>0 wasOpen=false, got gen=%d wasOpen=%v", gen1, wasOpen)
	}
	closeGen1, closeWasOpen, _ := c.beginWidgetCreateClose()
	if !closeWasOpen || closeGen1 <= gen1 {
		t.Fatalf("expected create close wasOpen=true closeGen>%d, got wasOpen=%v closeGen=%d", gen1, closeWasOpen, closeGen1)
	}

	var hideCalled, commitCalled bool
	if ok := c.commitWidgetCreateOpen(gen1, func() { hideCalled = true }, func(bool, WidgetOptions) { commitCalled = true }); ok {
		t.Fatalf("expected stale create open after close to abort")
	}
	if !hideCalled || commitCalled {
		t.Fatalf("expected stale create open after close to hide=true commit=false, got hide=%v commit=%v", hideCalled, commitCalled)
	}

	var normalCloseCalled bool
	if ok := c.commitWidgetCreateClose(closeGen1, func() { normalCloseCalled = true }); !ok || !normalCloseCalled {
		t.Fatalf("expected matching create close to execute, ok=%v called=%v", ok, normalCloseCalled)
	}

	// 2. Close -> Open race: stale Close must NOT hide freshly reopened Create window.
	gen2, _ := c.beginWidgetCreateOpen(map[string]any{"title": "draft-2"})
	closeGen2, _, _ := c.beginWidgetCreateClose()
	gen3, _ := c.beginWidgetCreateOpen(map[string]any{"title": "draft-3"})
	if gen3 <= closeGen2 {
		t.Fatalf("expected monotonic create gen: gen3=%d <= closeGen2=%d", gen3, closeGen2)
	}

	var staleCloseCalled bool
	if ok := c.commitWidgetCreateClose(closeGen2, func() { staleCloseCalled = true }); ok || staleCloseCalled {
		t.Fatalf("expected stale create close after reopen to be ignored, ok=%v called=%v", ok, staleCloseCalled)
	}

	// Superseded gen2 must neither hide nor commit, and stale rollback must not clobber gen3.
	var hideSuperseded, commitSuperseded bool
	if ok := c.commitWidgetCreateOpen(gen2, func() { hideSuperseded = true }, func(bool, WidgetOptions) { commitSuperseded = true }); ok {
		t.Fatalf("expected superseded create open gen2 to abort")
	}
	if hideSuperseded || commitSuperseded {
		t.Fatalf("expected superseded create open to neither hide nor commit, got hide=%v commit=%v", hideSuperseded, commitSuperseded)
	}
	c.rollbackWidgetCreateOpen(gen2)
	var commitGen3 bool
	if ok := c.commitWidgetCreateOpen(gen3, func() { t.Fatalf("unexpected hide on active gen3") }, func(bool, WidgetOptions) { commitGen3 = true }); !ok || !commitGen3 {
		t.Fatalf("expected active create open gen3 to commit, ok=%v commit=%v", ok, commitGen3)
	}
}

func TestWave36LightboxCompanionLifecycleGuards(t *testing.T) {
	c := NewController()

	// 1. Open -> Close during ensure: stale Open aborts, hides, does not show/emit.
	gen1, wasOpen := c.beginWidgetLightboxOpen(map[string]any{"url": "https://example.com/1.png"})
	if wasOpen || gen1 == 0 {
		t.Fatalf("expected first lightbox open gen>0 wasOpen=false, got gen=%d wasOpen=%v", gen1, wasOpen)
	}
	closeGen1 := c.beginWidgetLightboxClose()
	if closeGen1 <= gen1 {
		t.Fatalf("expected lightbox closeGen>%d, got %d", gen1, closeGen1)
	}

	var hideCalled, commitCalled bool
	if ok := c.commitWidgetLightboxOpen(gen1, func() { hideCalled = true }, func(bool) { commitCalled = true }); ok {
		t.Fatalf("expected stale lightbox open after close to abort")
	}
	if !hideCalled || commitCalled {
		t.Fatalf("expected stale lightbox open after close to hide=true commit=false, got hide=%v commit=%v", hideCalled, commitCalled)
	}

	var normalCloseCalled bool
	if ok := c.commitWidgetLightboxClose(closeGen1, func() { normalCloseCalled = true }); !ok || !normalCloseCalled {
		t.Fatalf("expected matching lightbox close to execute, ok=%v called=%v", ok, normalCloseCalled)
	}

	// 2. Close -> Open race: stale Close must NOT hide or emit lightbox-closed on freshly reopened window.
	gen2, _ := c.beginWidgetLightboxOpen(map[string]any{"url": "https://example.com/2.png"})
	closeGen2 := c.beginWidgetLightboxClose()
	gen3, _ := c.beginWidgetLightboxOpen(map[string]any{"url": "https://example.com/3.png"})
	if gen3 <= closeGen2 {
		t.Fatalf("expected monotonic lightbox gen: gen3=%d <= closeGen2=%d", gen3, closeGen2)
	}

	var staleCloseCalled bool
	if ok := c.commitWidgetLightboxClose(closeGen2, func() { staleCloseCalled = true }); ok || staleCloseCalled {
		t.Fatalf("expected stale lightbox close after reopen to be ignored, ok=%v called=%v", ok, staleCloseCalled)
	}

	var hideSuperseded, commitSuperseded bool
	if ok := c.commitWidgetLightboxOpen(gen2, func() { hideSuperseded = true }, func(bool) { commitSuperseded = true }); ok {
		t.Fatalf("expected superseded lightbox open gen2 to abort")
	}
	if hideSuperseded || commitSuperseded {
		t.Fatalf("expected superseded lightbox open to neither hide nor commit, got hide=%v commit=%v", hideSuperseded, commitSuperseded)
	}
	c.rollbackWidgetLightboxOpen(gen2)
	var commitGen3 bool
	if ok := c.commitWidgetLightboxOpen(gen3, func() { t.Fatalf("unexpected hide on active gen3") }, func(bool) { commitGen3 = true }); !ok || !commitGen3 {
		t.Fatalf("expected active lightbox open gen3 to commit, ok=%v commit=%v", ok, commitGen3)
	}
}

func TestWave36DispatchCompanionLifecycleGuards(t *testing.T) {
	c := NewController()

	// Helper simulating OpenWidgetDispatch state transition under widgetMu without calling mygo.RunOnMain.
	beginDispatchOpen := func() (uint64, chan struct{}) {
		c.widgetMu.Lock()
		defer c.widgetMu.Unlock()
		if c.widgetDispatchStopCh != nil {
			close(c.widgetDispatchStopCh)
			c.widgetDispatchStopCh = nil
		}
		c.widgetDispatchGen++
		gen := c.widgetDispatchGen
		c.widgetDispatchOpen = true
		c.widgetDispatchOpenFlag.Store(true)
		c.widgetDispatchNoAct = true
		c.widgetDispatchReady = true
		stopCh := make(chan struct{})
		c.widgetDispatchStopCh = stopCh
		return gen, stopCh
	}

	// 1. Open -> Close during ensureWidgetDispatchWindowMain:
	// stale Open must NOT show/emit/spawn drag tracker and MUST ensure window stays hidden.
	gen1, stopCh1 := beginDispatchOpen()
	c.widgetMu.Lock()
	closeGen1 := c.closeWidgetDispatchLocked()
	c.widgetMu.Unlock()
	if closeGen1 <= gen1 {
		t.Fatalf("expected dispatch closeGen>%d, got %d", gen1, closeGen1)
	}

	// stopCh1 must already be closed by closeWidgetDispatchLocked.
	select {
	case <-stopCh1:
	default:
		t.Fatalf("expected closeWidgetDispatchLocked to close drag tracker stopCh1")
	}

	var hideCalled, showOrTrackCalled bool
	if ok := c.commitWidgetDispatchOpen(gen1, func() { hideCalled = true }, func(bool, WidgetOptions) { showOrTrackCalled = true }); ok {
		t.Fatalf("expected stale dispatch open after close to abort")
	}
	if !hideCalled || showOrTrackCalled {
		t.Fatalf("expected stale dispatch open after close to hide=true showOrTrack=false, got hide=%v showOrTrack=%v", hideCalled, showOrTrackCalled)
	}

	var normalCloseCalled bool
	if ok := c.commitWidgetDispatchClose(closeGen1, func() { normalCloseCalled = true }); !ok || !normalCloseCalled {
		t.Fatalf("expected matching dispatch close to execute, ok=%v called=%v", ok, normalCloseCalled)
	}

	// 2. Close -> Open race: stale hideWidgetDispatchOnMain must NOT hide freshly reopened dispatch dock.
	gen2, _ := beginDispatchOpen()
	c.widgetMu.Lock()
	closeGen2 := c.closeWidgetDispatchLocked()
	c.widgetMu.Unlock()
	gen3, stopCh3 := beginDispatchOpen()
	if gen3 <= closeGen2 {
		t.Fatalf("expected monotonic dispatch gen: gen3=%d <= closeGen2=%d", gen3, closeGen2)
	}

	var staleCloseCalled bool
	if ok := c.commitWidgetDispatchClose(closeGen2, func() { staleCloseCalled = true }); ok || staleCloseCalled {
		t.Fatalf("expected stale dispatch close after reopen to be ignored, ok=%v called=%v", ok, staleCloseCalled)
	}

	// Superseded Open (gen2) must neither hide nor commit/spawn tracker.
	var hideSuperseded, commitSuperseded bool
	if ok := c.commitWidgetDispatchOpen(gen2, func() { hideSuperseded = true }, func(bool, WidgetOptions) { commitSuperseded = true }); ok {
		t.Fatalf("expected superseded dispatch open gen2 to abort")
	}
	if hideSuperseded || commitSuperseded {
		t.Fatalf("expected superseded dispatch open to neither hide nor commit, got hide=%v commit=%v", hideSuperseded, commitSuperseded)
	}

	// Active Open (gen3) commits cleanly and its drag tracker channel remains active.
	var commitGen3 bool
	if ok := c.commitWidgetDispatchOpen(gen3, func() { t.Fatalf("unexpected hide on active gen3") }, func(ready bool, _ WidgetOptions) {
		if !ready {
			t.Fatalf("expected ready=true on active gen3")
		}
		commitGen3 = true
	}); !ok || !commitGen3 {
		t.Fatalf("expected active dispatch open gen3 to commit, ok=%v commit=%v", ok, commitGen3)
	}
	c.widgetMu.Lock()
	canTrack := c.widgetDispatchOpen && c.widgetDispatchGen == gen3 && c.widgetDispatchStopCh == stopCh3
	c.widgetMu.Unlock()
	if !canTrack {
		t.Fatalf("expected active gen3 drag tracker guard to pass")
	}
}
