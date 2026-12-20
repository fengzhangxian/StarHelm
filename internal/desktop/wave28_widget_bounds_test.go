package desktop

import (
	"testing"

	"github.com/egoist/mygo"
)

func TestWave28RestoreBoundsClampedWhenSecondaryMonitorUnplugged(t *testing.T) {
	primaryWA := mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1040}
	primary := mygo.Display{
		Bounds:   mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1080},
		WorkArea: primaryWA,
	}
	displays := []mygo.Display{primary}

	// Create window saved on unplugged secondary monitor at X=2560.
	createRestore := mygo.Rectangle{X: 2560, Y: 120, Width: 800, Height: 640}
	gotCreate := clampCreateRestoreBoundsAgainstDisplays(createRestore, primaryWA, displays)
	if gotCreate.X < primaryWA.X || gotCreate.X+gotCreate.Width > primaryWA.X+primaryWA.Width ||
		gotCreate.Y < primaryWA.Y || gotCreate.Y+gotCreate.Height > primaryWA.Y+primaryWA.Height {
		t.Fatalf("expected create restore clamped inside %+v, got %+v", primaryWA, gotCreate)
	}
	if gotCreate.Width != 800 || gotCreate.Height != 640 {
		t.Fatalf("expected create restore to keep size 800x640, got %+v", gotCreate)
	}

	// Dispatch preflight window saved on unplugged secondary monitor at X=2560.
	dispatchRestore := mygo.Rectangle{X: 2560, Y: 140, Width: 960, Height: 680}
	gotDispatch := clampDispatchRestoreBoundsAgainstDisplays(dispatchRestore, primaryWA, displays)
	if gotDispatch.X < primaryWA.X || gotDispatch.X+gotDispatch.Width > primaryWA.X+primaryWA.Width ||
		gotDispatch.Y < primaryWA.Y || gotDispatch.Y+gotDispatch.Height > primaryWA.Y+primaryWA.Height {
		t.Fatalf("expected dispatch restore clamped inside %+v, got %+v", primaryWA, gotDispatch)
	}
	if gotDispatch.Width != 960 || gotDispatch.Height != 680 {
		t.Fatalf("expected dispatch restore to keep size 960x680, got %+v", gotDispatch)
	}

	// Lightbox window saved on unplugged secondary monitor at X=2560.
	lightboxRestore := mygo.Rectangle{X: 2560, Y: 100, Width: 1200, Height: 800}
	gotLightbox := clampLightboxRestoreBoundsAgainstDisplays(lightboxRestore, primaryWA, displays)
	if gotLightbox.X < primaryWA.X || gotLightbox.X+gotLightbox.Width > primaryWA.X+primaryWA.Width ||
		gotLightbox.Y < primaryWA.Y || gotLightbox.Y+gotLightbox.Height > primaryWA.Y+primaryWA.Height {
		t.Fatalf("expected lightbox restore clamped inside %+v, got %+v", primaryWA, gotLightbox)
	}
	if gotLightbox.Width < 640 || gotLightbox.Height < 480 {
		t.Fatalf("expected lightbox restore sensible fallback dimensions, got %+v", gotLightbox)
	}
}

func TestWave28RestoreBoundsClampedWhenMonitorShrunkOrInvalid(t *testing.T) {
	smallWA := mygo.Rectangle{X: 0, Y: 40, Width: 1024, Height: 600}
	smallDisplay := mygo.Display{
		Bounds:   mygo.Rectangle{X: 0, Y: 0, Width: 1024, Height: 640},
		WorkArea: smallWA,
	}
	displays := []mygo.Display{smallDisplay}

	// Oversized restore with negative Y on shrunk display must clamp width/height and top edge for all 3 windows.
	gotCreate := clampCreateRestoreBoundsAgainstDisplays(mygo.Rectangle{X: 80, Y: -30, Width: 1400, Height: 900}, smallWA, displays)
	if gotCreate.Width != 1024 || gotCreate.Height != 600 || gotCreate.Y != smallWA.Y {
		t.Fatalf("expected shrunk create restore clamped to 1024x600 at y=%d, got %+v", smallWA.Y, gotCreate)
	}

	gotDispatch := clampDispatchRestoreBoundsAgainstDisplays(mygo.Rectangle{X: 60, Y: -20, Width: 1400, Height: 900}, smallWA, displays)
	if gotDispatch.Width != 1024 || gotDispatch.Height != 600 || gotDispatch.Y != smallWA.Y {
		t.Fatalf("expected shrunk dispatch restore clamped to 1024x600 at y=%d, got %+v", smallWA.Y, gotDispatch)
	}

	gotLightbox := clampLightboxRestoreBoundsAgainstDisplays(mygo.Rectangle{X: 60, Y: -40, Width: 1400, Height: 900}, smallWA, displays)
	if gotLightbox.Width != 1024 || gotLightbox.Height != 600 || gotLightbox.Y != smallWA.Y {
		t.Fatalf("expected shrunk lightbox restore clamped to 1024x600 at y=%d, got %+v", smallWA.Y, gotLightbox)
	}

	// Connected secondary monitor must remain preserved.
	secondaryWA := mygo.Rectangle{X: 1920, Y: 40, Width: 1920, Height: 1000}
	multi := []mygo.Display{
		smallDisplay,
		{Bounds: mygo.Rectangle{X: 1920, Y: 0, Width: 1920, Height: 1080}, WorkArea: secondaryWA},
	}
	lbSec := clampLightboxRestoreBoundsAgainstDisplays(mygo.Rectangle{X: 2100, Y: 80, Width: 1100, Height: 760}, smallWA, multi)
	if lbSec.X != 2100 || lbSec.Y != 80 || lbSec.Width != 1100 || lbSec.Height != 760 {
		t.Fatalf("expected connected secondary lightbox restore preserved, got %+v", lbSec)
	}

	// Undersized/invalid restore falls back cleanly into work area.
	lbFallback := clampLightboxRestoreBoundsAgainstDisplays(mygo.Rectangle{X: 2560, Y: 0, Width: 100, Height: 100}, smallWA, displays)
	if lbFallback.X < smallWA.X || lbFallback.X+lbFallback.Width > smallWA.X+smallWA.Width ||
		lbFallback.Y < smallWA.Y || lbFallback.Y+lbFallback.Height > smallWA.Y+smallWA.Height {
		t.Fatalf("expected invalid lightbox restore fallback inside %+v, got %+v", smallWA, lbFallback)
	}
}

func TestWave28ComputeDockedDetailBoundsVerticalAndHorizontalClamping(t *testing.T) {
	// 1. mainRect taller than work area height must clamp Height to wa.Height and Y to wa.Y.
	waShort := mygo.Rectangle{X: 0, Y: 40, Width: 1920, Height: 720}
	tallMain := mygo.Rectangle{X: 100, Y: 80, Width: 380, Height: 960}
	rect, side := computeDockedDetailBoundsInWorkArea(tallMain, waShort, 460, "right")
	if side != "right" {
		t.Fatalf("expected right side, got %q", side)
	}
	if rect.Height != waShort.Height || rect.Y != waShort.Y {
		t.Fatalf("expected height clamped to %d and Y=%d, got %+v", waShort.Height, waShort.Y, rect)
	}

	// 2. mainRect pushed near bottom edge must pull Y upward so Y+Height <= wa.Y+wa.Height.
	wa := mygo.Rectangle{X: 0, Y: 40, Width: 1920, Height: 1000}
	lowMain := mygo.Rectangle{X: 100, Y: 700, Width: 380, Height: 620}
	rect2, _ := computeDockedDetailBoundsInWorkArea(lowMain, wa, 460, "right")
	if rect2.Height != 620 || rect2.Y != 420 || rect2.Y+rect2.Height != wa.Y+wa.Height {
		t.Fatalf("expected Y clamped to 420 with height 620 inside %+v, got %+v", wa, rect2)
	}

	// 3. mainRect above top edge must clamp Y to wa.Y.
	highMain := mygo.Rectangle{X: 100, Y: -50, Width: 380, Height: 620}
	rect3, _ := computeDockedDetailBoundsInWorkArea(highMain, wa, 460, "right")
	if rect3.Y != wa.Y || rect3.Height != 620 {
		t.Fatalf("expected Y clamped to wa.Y=%d, got %+v", wa.Y, rect3)
	}

	// 4. Tiny monitor height must never exceed wa.Height even when smaller than 320.
	waTiny := mygo.Rectangle{X: 0, Y: 0, Width: 300, Height: 260}
	rect4, _ := computeDockedDetailBoundsInWorkArea(mygo.Rectangle{X: 10, Y: 20, Width: 280, Height: 400}, waTiny, 460, "right")
	if rect4.Height != waTiny.Height || rect4.Y != waTiny.Y {
		t.Fatalf("expected height clamped to tiny wa.Height=260, got %+v", rect4)
	}
	if rect4.X < waTiny.X || rect4.X+rect4.Width > waTiny.X+waTiny.Width {
		t.Fatalf("expected horizontal bounds inside tiny wa %+v, got %+v", waTiny, rect4)
	}

	// 5. Left side when mainRect is past right edge must not overflow right edge; right side near left edge must not overflow left edge.
	rectLeft, _ := computeDockedDetailBoundsInWorkArea(mygo.Rectangle{X: 2100, Y: 100, Width: 380, Height: 600}, wa, 460, "left")
	if rectLeft.X < wa.X+6 || rectLeft.X+rectLeft.Width > wa.X+wa.Width-6 {
		t.Fatalf("expected left-docked detail clamped within [%d,%d], got %+v", wa.X+6, wa.X+wa.Width-6, rectLeft)
	}
	rectRight, _ := computeDockedDetailBoundsInWorkArea(mygo.Rectangle{X: -500, Y: 100, Width: 380, Height: 600}, wa, 460, "right")
	if rectRight.X < wa.X+6 || rectRight.X+rectRight.Width > wa.X+wa.Width-6 {
		t.Fatalf("expected right-docked detail clamped within [%d,%d], got %+v", wa.X+6, wa.X+wa.Width-6, rectRight)
	}
}

func TestWave28SyncedDetailDockBoundsNeverOverflowsNarrowOrEdgeMonitor(t *testing.T) {
	// Wide main widget near right edge: preserving detailW=500 must re-clamp X instead of overflowing right edge!
	wa := mygo.Rectangle{X: 0, Y: 0, Width: 1600, Height: 900}
	mainNearRight := mygo.Rectangle{X: 1000, Y: 100, Width: 580, Height: 620}
	target, side := computeSyncedDetailDockBoundsInWorkArea(mainNearRight, wa, 500, "right")
	if side != "right" {
		t.Fatalf("expected side right, got %q", side)
	}
	if target.Width != 500 {
		t.Fatalf("expected independent detail width 500 preserved, got %d", target.Width)
	}
	if target.X != 1094 || target.X+target.Width > wa.X+wa.Width-6 {
		t.Fatalf("expected X re-clamped to 1094 so X+W<=1594, got %+v", target)
	}

	// Narrow monitor where detailW exceeds wa.Width-12 must cap width and clamp X/Y/Height strictly inside wa.
	narrowWA := mygo.Rectangle{X: 0, Y: 0, Width: 640, Height: 480}
	targetNarrow, _ := computeSyncedDetailDockBoundsInWorkArea(mygo.Rectangle{X: 40, Y: 20, Width: 420, Height: 600}, narrowWA, 800, "right")
	if targetNarrow.Width != 628 {
		t.Fatalf("expected width capped to wa.Width-12=628, got %+v", targetNarrow)
	}
	if targetNarrow.X != 6 || targetNarrow.X+targetNarrow.Width != 634 {
		t.Fatalf("expected X clamped to [6..634], got %+v", targetNarrow)
	}
	if targetNarrow.Y != 0 || targetNarrow.Height != 480 {
		t.Fatalf("expected Y=0 Height=480 clamped to narrowWA, got %+v", targetNarrow)
	}

	// Secondary monitor left-side sync near left & bottom edges must remain strictly inside secondary work area.
	secWA := mygo.Rectangle{X: 1920, Y: 40, Width: 1280, Height: 720}
	targetSec, sideSec := computeSyncedDetailDockBoundsInWorkArea(mygo.Rectangle{X: 1940, Y: 500, Width: 380, Height: 500}, secWA, 460, "left")
	if sideSec != "left" {
		t.Fatalf("expected side left, got %q", sideSec)
	}
	if targetSec.Width != 460 || targetSec.X != secWA.X+6 || targetSec.X+targetSec.Width > secWA.X+secWA.Width-6 {
		t.Fatalf("expected left-docked sync within secondary horizontal bounds, got %+v", targetSec)
	}
	if targetSec.Y != 260 || targetSec.Height != 500 || targetSec.Y+targetSec.Height != secWA.Y+secWA.Height {
		t.Fatalf("expected left-docked sync within secondary vertical bounds, got %+v", targetSec)
	}

	// Ultra-narrow monitor (width 285): width capped to 280 and X clamped within [0..5].
	ultraNarrow := mygo.Rectangle{X: 0, Y: 0, Width: 285, Height: 500}
	targetUltra, _ := computeSyncedDetailDockBoundsInWorkArea(mygo.Rectangle{X: 10, Y: 20, Width: 260, Height: 400}, ultraNarrow, 500, "right")
	if targetUltra.Width > ultraNarrow.Width || targetUltra.X < ultraNarrow.X || targetUltra.X+targetUltra.Width > ultraNarrow.X+ultraNarrow.Width {
		t.Fatalf("expected ultra-narrow sync inside %+v, got %+v", ultraNarrow, targetUltra)
	}
}

func TestWave28RecordCreateBoundsAndOpenRollbackState(t *testing.T) {
	c := NewController()

	c.widgetMu.Lock()
	c.recordWidgetCreateBoundsLocked(320, 180, 820, 680)
	c.widgetMu.Unlock()

	c.widgetMu.Lock()
	if !c.widgetCreateHasPos || c.widgetCreateUserX != 320 || c.widgetCreateUserY != 180 || c.widgetCreateUserW != 820 || c.widgetCreateUserH != 680 {
		c.widgetMu.Unlock()
		t.Fatalf("expected user create bounds recorded, got pos=%v (%d,%d,%dx%d)", c.widgetCreateHasPos, c.widgetCreateUserX, c.widgetCreateUserY, c.widgetCreateUserW, c.widgetCreateUserH)
	}
	if !c.widgetCfg.HasCreateBounds || c.widgetCfg.CreateX != 320 || c.widgetCfg.CreateY != 180 || c.widgetCfg.CreateWidth != 820 || c.widgetCfg.CreateHeight != 680 {
		c.widgetMu.Unlock()
		t.Fatalf("expected widgetCfg create bounds mirrored, got %+v", c.widgetCfg)
	}

	c.widgetCreateOpen = true
	c.widgetCreateMax = true
	c.widgetCreatePayload = map[string]any{"title": "draft"}
	c.rollbackWidgetCreateOpenLocked()
	if c.widgetCreateOpen || c.widgetCreateMax || c.widgetCreatePayload != nil {
		c.widgetMu.Unlock()
		t.Fatalf("expected create open state rolled back, got open=%v max=%v payload=%v", c.widgetCreateOpen, c.widgetCreateMax, c.widgetCreatePayload)
	}

	c.widgetLightboxOpen = true
	c.widgetLightboxMax = true
	c.widgetLightboxPayload = map[string]any{"url": "https://example.com/a.png"}
	c.rollbackWidgetLightboxOpenLocked()
	if c.widgetLightboxOpen || c.widgetLightboxMax || c.widgetLightboxPayload != nil {
		c.widgetMu.Unlock()
		t.Fatalf("expected lightbox open state rolled back, got open=%v max=%v payload=%v", c.widgetLightboxOpen, c.widgetLightboxMax, c.widgetLightboxPayload)
	}
	c.widgetMu.Unlock()
}
