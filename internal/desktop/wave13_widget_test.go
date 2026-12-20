package desktop

import (
	"testing"

	"github.com/egoist/mygo"
)

func TestWave13ClampWidgetBoundsAgainstSmallerDisplay(t *testing.T) {
	smallPrimary := mygo.Display{
		Bounds:   mygo.Rectangle{X: 0, Y: 0, Width: 1280, Height: 760},
		WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1280, Height: 720},
	}
	displays := []mygo.Display{smallPrimary}

	// Oversized saved 4K widget bounds (1600x1000) with top edge above monitor must clamp width/height and top edge.
	x, y, w, h := clampWidgetBoundsAgainstDisplays(100, -40, 1600, 1000, true, smallPrimary, displays)
	if w != 1280 || h != 720 {
		t.Fatalf("expected dimensions clamped to display work area 1280x720, got %dx%d", w, h)
	}
	if y != 0 {
		t.Fatalf("expected top edge clamped to 0, got y=%d", y)
	}
	if x < 0+minInt(w, 220)-w || x > 1280-minInt(w, 220) {
		t.Fatalf("expected horizontal header overlap >= 220 DIP, got x=%d w=%d", x, w)
	}

	// Widget pushed near bottom edge (y=680 on height 720) must pull up so top 120 DIP header stays reachable.
	_, y2, _, h2 := clampWidgetBoundsAgainstDisplays(400, 680, 400, 500, true, smallPrimary, displays)
	if y2+minInt(h2, 120) > 720 {
		t.Fatalf("expected header bar reachable within work area bottom (y+120 <= 720), got y=%d h=%d", y2, h2)
	}

	// Widget pushed far right (only 80 DIP visible) must pull left so at least 220 DIP stays inside [0, 1280].
	x3, _, w3, _ := clampWidgetBoundsAgainstDisplays(1200, 100, 400, 500, true, smallPrimary, displays)
	if x3 > 1280-minInt(w3, 220) {
		t.Fatalf("expected right-edge header overlap >= 220 DIP (x <= 1060), got x=%d w=%d", x3, w3)
	}

	// Widget pushed far left (only 80 DIP visible) must pull right so at least 220 DIP stays inside [0, 1280].
	x4, _, w4, _ := clampWidgetBoundsAgainstDisplays(-320, 100, 400, 500, true, smallPrimary, displays)
	if x4+w4 < minInt(w4, 220) {
		t.Fatalf("expected left-edge header overlap >= 220 DIP (x+w >= 220), got x=%d w=%d", x4, w4)
	}
}

func TestWave13ComputeCreateBoundsAgainstSmallerDisplay(t *testing.T) {
	smallWA := mygo.Rectangle{X: 0, Y: 40, Width: 1024, Height: 600}
	displays := []mygo.Display{{
		Bounds:   mygo.Rectangle{X: 0, Y: 0, Width: 1024, Height: 640},
		WorkArea: smallWA,
	}}

	// Restoring oversized user-saved Create modal (1400x900) above work area top must clamp cleanly.
	rect, wa := computeCreateBoundsAgainstDisplays(smallWA, 80, -20, 1400, 900, true, displays)
	if wa != smallWA {
		t.Fatalf("expected matched display work area %+v, got %+v", smallWA, wa)
	}
	if rect.Width != 1024 || rect.Height != 600 {
		t.Fatalf("expected create modal clamped to 1024x600, got %dx%d", rect.Width, rect.Height)
	}
	if rect.Y != smallWA.Y {
		t.Fatalf("expected create modal Y clamped to work area top %d, got %d", smallWA.Y, rect.Y)
	}

	// Create modal pushed far right & near bottom on smaller display must remain draggable.
	rect2, _ := computeCreateBoundsAgainstDisplays(smallWA, 900, 560, 740, 500, true, displays)
	if rect2.Y+minInt(rect2.Height, 120) > smallWA.Y+smallWA.Height {
		t.Fatalf("expected create modal titlebar reachable vertically, got %+v in %+v", rect2, smallWA)
	}
	if rect2.X > smallWA.X+smallWA.Width-minInt(rect2.Width, 220) {
		t.Fatalf("expected create modal header >= 220 DIP visible horizontally, got %+v in %+v", rect2, smallWA)
	}
}

func TestWave13ShouldForwardEventToWidgetIncludesSyncStatus(t *testing.T) {
	if !shouldForwardEventToWidget("sync:status") {
		t.Fatalf("expected shouldForwardEventToWidget(\"sync:status\") to be true")
	}
	if shouldForwardEventToWidget("task:screen") {
		t.Fatalf("expected high-frequency task:screen not to be forwarded to widget")
	}
}
