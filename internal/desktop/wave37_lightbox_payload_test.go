package desktop

import "testing"

func TestWave37LightboxPayloadClearedOnReadyToShow(t *testing.T) {
	c := NewController()
	payload := map[string]any{
		"images": []string{"data:image/png;base64,AAA", "data:image/png;base64,BBB"},
		"index":  0,
	}

	gen, wasOpen := c.beginWidgetLightboxOpen(payload)
	if wasOpen || gen == 0 {
		t.Fatalf("expected first lightbox open gen>0 wasOpen=false, got gen=%d wasOpen=%v", gen, wasOpen)
	}

	// Window not ready yet: OpenWidgetLightbox commit does NOT consume payload yet.
	var commitReady bool
	if ok := c.commitWidgetLightboxOpen(gen, func() { t.Fatalf("unexpected hide") }, func(ready bool) {
		commitReady = ready
	}); !ok || commitReady {
		t.Fatalf("expected commit ok=true ready=false before OnReadyToShow, got ok=%v ready=%v", ok, commitReady)
	}
	c.widgetMu.Lock()
	stillStored := c.widgetLightboxPayload != nil
	c.widgetMu.Unlock()
	if !stillStored {
		t.Fatalf("expected payload retained until OnReadyToShow consumes it")
	}

	// OnReadyToShow fires and consumes the payload once.
	open, readyGen := c.markWidgetLightboxReady()
	if !open || readyGen != gen {
		t.Fatalf("expected open=true readyGen=%d, got open=%v readyGen=%d", gen, open, readyGen)
	}
	got, shouldHide := c.consumeWidgetLightboxPayload(readyGen)
	if got == nil || shouldHide {
		t.Fatalf("expected non-nil payload and shouldHide=false, got payload=%v shouldHide=%v", got, shouldHide)
	}
	c.widgetMu.Lock()
	afterConsume := c.widgetLightboxPayload
	c.widgetMu.Unlock()
	if afterConsume != nil {
		t.Fatalf("expected widgetLightboxPayload cleared to nil after OnReadyToShow consume, got %v", afterConsume)
	}

	// Re-consuming the same generation must yield nil (no double-emit).
	if second, hide2 := c.consumeWidgetLightboxPayload(readyGen); second != nil || hide2 {
		t.Fatalf("expected second consume to return nil,false, got %v,%v", second, hide2)
	}
}

func TestWave37LightboxPayloadClearedOnImmediateOpen(t *testing.T) {
	c := NewController()
	c.markWidgetLightboxReady()

	payload := map[string]any{"url": "data:image/png;base64,IMMEDIATE"}
	gen, wasOpen := c.beginWidgetLightboxOpen(payload)
	if wasOpen {
		t.Fatalf("expected wasOpen=false on first open after pre-warm ready")
	}

	var emitted map[string]any
	ok := c.commitWidgetLightboxOpen(gen, func() { t.Fatalf("unexpected hide") }, func(ready bool) {
		if !ready && !wasOpen {
			t.Fatalf("expected ready=true")
		}
		got, shouldHide := c.consumeWidgetLightboxPayload(gen)
		if shouldHide {
			t.Fatalf("unexpected shouldHide=true on active open")
		}
		// Payload MUST already be cleared in controller state BEFORE emitting!
		c.widgetMu.Lock()
		remaining := c.widgetLightboxPayload
		c.widgetMu.Unlock()
		if remaining != nil {
			t.Fatalf("expected widgetLightboxPayload cleared before emit, got %v", remaining)
		}
		emitted = got
	})
	if !ok || emitted == nil || emitted["url"] != payload["url"] {
		t.Fatalf("expected immediate open to commit and emit payload, ok=%v emitted=%v", ok, emitted)
	}
}

func TestWave37LightboxRacingReadyToShowNoDoubleEmit(t *testing.T) {
	t.Run("open_wins_race_when_wasOpen_true", func(t *testing.T) {
		c := NewController()
		_, _ = c.beginWidgetLightboxOpen(map[string]any{"url": "data:image/png;base64,FIRST"})

		// Second open while already open (wasOpen == true), before OnReadyToShow's RunOnMain executes.
		p2 := map[string]any{"url": "data:image/png;base64,SECOND"}
		gen2, wasOpen := c.beginWidgetLightboxOpen(p2)
		if !wasOpen {
			t.Fatalf("expected wasOpen=true on second open")
		}

		// Racing OnReadyToShow marks ready and captures gen2 before queuing RunOnMain.
		open, readyGen := c.markWidgetLightboxReady()
		if !open || readyGen != gen2 {
			t.Fatalf("expected racing OnReadyToShow to observe open=true gen=%d, got open=%v gen=%d", gen2, open, readyGen)
		}

		emitCount := 0
		// 1. OpenWidgetLightbox runs commit callback first (ready || wasOpen is true).
		c.commitWidgetLightboxOpen(gen2, func() { t.Fatalf("unexpected hide") }, func(ready bool) {
			if ready || wasOpen {
				if got, shouldHide := c.consumeWidgetLightboxPayload(gen2); got != nil && !shouldHide {
					emitCount++
				}
			}
		})

		// 2. Racing OnReadyToShow RunOnMain runs second: must NOT double-emit!
		if got, _ := c.consumeWidgetLightboxPayload(readyGen); got != nil {
			emitCount++
		}

		if emitCount != 1 {
			t.Fatalf("expected exactly 1 widget:lightbox-open emit, got %d", emitCount)
		}
		c.widgetMu.Lock()
		remaining := c.widgetLightboxPayload
		c.widgetMu.Unlock()
		if remaining != nil {
			t.Fatalf("expected widgetLightboxPayload to be nil, got %v", remaining)
		}
	})

	t.Run("readyToShow_wins_race_when_wasOpen_true", func(t *testing.T) {
		c := NewController()
		_, _ = c.beginWidgetLightboxOpen(map[string]any{"url": "data:image/png;base64,FIRST"})

		p2 := map[string]any{"url": "data:image/png;base64,SECOND"}
		gen2, wasOpen := c.beginWidgetLightboxOpen(p2)
		if !wasOpen {
			t.Fatalf("expected wasOpen=true on second open")
		}

		open, readyGen := c.markWidgetLightboxReady()
		if !open || readyGen != gen2 {
			t.Fatalf("expected open=true gen=%d, got open=%v gen=%d", gen2, open, readyGen)
		}

		emitCount := 0
		hideCount := 0
		// 1. Racing OnReadyToShow RunOnMain runs first and consumes payload.
		if got, _ := c.consumeWidgetLightboxPayload(readyGen); got != nil {
			emitCount++
		}

		// 2. OpenWidgetLightbox commit runs second: must NOT double-emit AND must NOT hide!
		c.commitWidgetLightboxOpen(gen2, func() { hideCount++ }, func(ready bool) {
			if ready || wasOpen {
				got, shouldHide := c.consumeWidgetLightboxPayload(gen2)
				if got == nil {
					if shouldHide {
						hideCount++
					}
					return
				}
				emitCount++
			}
		})

		if emitCount != 1 || hideCount != 0 {
			t.Fatalf("expected emitCount=1 hideCount=0, got emitCount=%d hideCount=%d", emitCount, hideCount)
		}
	})

	t.Run("stale_gen_does_not_clobber_newer_payload", func(t *testing.T) {
		c := NewController()
		gen1, _ := c.beginWidgetLightboxOpen(map[string]any{"url": "old"})
		p2 := map[string]any{"url": "new"}
		gen2, _ := c.beginWidgetLightboxOpen(p2)

		if got, shouldHide := c.consumeWidgetLightboxPayload(gen1); got != nil || shouldHide {
			t.Fatalf("expected stale gen1 consume to return nil,false, got %v,%v", got, shouldHide)
		}
		// gen2's payload must still be intact and consumable once.
		got, shouldHide := c.consumeWidgetLightboxPayload(gen2)
		if got == nil || got["url"] != "new" || shouldHide {
			t.Fatalf("expected gen2 payload intact, got %v shouldHide=%v", got, shouldHide)
		}
		c.widgetMu.Lock()
		remaining := c.widgetLightboxPayload
		c.widgetMu.Unlock()
		if remaining != nil {
			t.Fatalf("expected payload cleared after gen2 consume, got %v", remaining)
		}
	})

	t.Run("close_before_consume_signals_shouldHide", func(t *testing.T) {
		c := NewController()
		gen, _ := c.beginWidgetLightboxOpen(map[string]any{"url": "closing"})
		_ = c.beginWidgetLightboxClose()

		got, shouldHide := c.consumeWidgetLightboxPayload(gen)
		if got != nil || !shouldHide {
			t.Fatalf("expected nil,shouldHide=true after close, got %v,%v", got, shouldHide)
		}
	})
}
