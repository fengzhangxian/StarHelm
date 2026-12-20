package desktop

import (
	"testing"

	"github.com/egoist/mygo"
	"starhelm/internal/domain"
)

func TestDesktopWidgetConfigPersistenceRanges(t *testing.T) {
	cfg := domain.NormalizeDesktopWidgetConfig(&domain.DesktopWidgetConfig{
		Enabled:         true,
		X:               2304,
		Y:               60,
		Width:           1680,
		Height:          1340,
		HasBounds:       true,
		DrawerWidth:     820,
		CreateX:         900,
		CreateY:         240,
		CreateWidth:     1120,
		CreateHeight:    880,
		HasCreateBounds: true,
	})
	if cfg.Width != 1680 || cfg.Height != 1340 {
		t.Fatalf("expected wide/tall bounds 1680x1340 to be preserved, got %dx%d", cfg.Width, cfg.Height)
	}
	if cfg.DrawerWidth != 820 {
		t.Fatalf("expected drawer width 820 to be preserved, got %d", cfg.DrawerWidth)
	}
	if cfg.CreateX != 900 || cfg.CreateY != 240 || cfg.CreateWidth != 1120 || cfg.CreateHeight != 880 || !cfg.HasCreateBounds {
		t.Fatalf("expected create window geometry preserved, got %+v", cfg)
	}

	clamped := domain.NormalizeDesktopWidgetConfig(&domain.DesktopWidgetConfig{
		Width:        9999,
		Height:       9999,
		DrawerWidth:  9999,
		CreateWidth:  9999,
		CreateHeight: 9999,
	})
	if clamped.Width != 2400 || clamped.Height != 1800 {
		t.Fatalf("expected max clamp 2400x1800, got %dx%d", clamped.Width, clamped.Height)
	}
	if clamped.DrawerWidth != 960 {
		t.Fatalf("expected drawer max clamp 960, got %d", clamped.DrawerWidth)
	}
	if clamped.CreateWidth != 2200 || clamped.CreateHeight != 1600 {
		t.Fatalf("expected create max clamp 2200x1600, got %dx%d", clamped.CreateWidth, clamped.CreateHeight)
	}
}

func TestMergeWidgetOptionsPreservesLiveBoundsWhenNonExplicit(t *testing.T) {
	prev := WidgetOptions{
		Enabled:     true,
		PinMode:     "desktop",
		Opacity:     90,
		X:           1850,
		Y:           140,
		Width:       720,
		Height:      960,
		HasBounds:   true,
		DrawerWidth: 460,
	}

	// Simulate a non-bounds config update (e.g. switching mode/opacity) arriving with stale SQLite bounds.
	merged := mergeWidgetOptions(prev, WidgetOptions{
		Enabled:        true,
		PinMode:        "topmost",
		Opacity:        85,
		Mode:           "calendar",
		X:              2304,
		Y:              60,
		Width:          698,
		Height:         978,
		HasBounds:      true,
		DrawerWidth:    460,
		BoundsExplicit: false,
	}, 510)

	if !merged.HasBounds || merged.X != 1850 || merged.Y != 140 || merged.Width != 720 || merged.Height != 960 {
		t.Fatalf("expected live bounds (1850,140,720x960) preserved on non-explicit update, got (%d,%d,%dx%d,has=%v)", merged.X, merged.Y, merged.Width, merged.Height, merged.HasBounds)
	}
	if merged.DrawerWidth != 510 {
		t.Fatalf("expected live drawerWidth 510 preserved, got %d", merged.DrawerWidth)
	}

	// Explicit bounds update must take effect (including (0, 0) top-left corner).
	explicit := mergeWidgetOptions(prev, WidgetOptions{
		Enabled:        true,
		PinMode:        "topmost",
		Opacity:        85,
		X:              0,
		Y:              0,
		Width:          520,
		Height:         780,
		HasBounds:      true,
		DrawerWidth:    520,
		BoundsExplicit: true,
	}, 510)
	if !explicit.HasBounds || explicit.X != 0 || explicit.Y != 0 || explicit.Width != 520 || explicit.Height != 780 || explicit.DrawerWidth != 520 {
		t.Fatalf("expected explicit bounds (0,0,520x780,drawer=520) applied, got (%d,%d,%dx%d,has=%v,drawer=%d)", explicit.X, explicit.Y, explicit.Width, explicit.Height, explicit.HasBounds, explicit.DrawerWidth)
	}
}

func TestClampWidgetBoundsPreventsTopEdgeEscape(t *testing.T) {
	primary := mygo.Display{
		Bounds:   mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1080},
		WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1040},
	}
	secondary := mygo.Display{
		Bounds:   mygo.Rectangle{X: 1920, Y: 100, Width: 1920, Height: 1080},
		WorkArea: mygo.Rectangle{X: 1920, Y: 140, Width: 1920, Height: 1000},
	}
	displays := []mygo.Display{primary, secondary}

	// Dragging partially above the primary monitor top edge (y = -40) must clamp y to a.Y (0).
	x, y, w, h := clampWidgetBoundsAgainstDisplays(500, -40, 400, 620, true, primary, displays)
	if x != 500 || y != 0 || w != 400 || h != 620 {
		t.Fatalf("expected y clamped to 0 on primary monitor, got (%d,%d,%dx%d)", x, y, w, h)
	}

	// Dragging above secondary monitor work area top edge (a.Y = 140) must clamp y to 140.
	x2, y2, w2, h2 := clampWidgetBoundsAgainstDisplays(2100, 80, 420, 640, true, primary, displays)
	if x2 != 2100 || y2 != 140 || w2 != 420 || h2 != 640 {
		t.Fatalf("expected y clamped to 140 on secondary monitor, got (%d,%d,%dx%d)", x2, y2, w2, h2)
	}
}

func TestToggleWidgetCreateMaximizeReturnsImmediatelyWhenQuitting(t *testing.T) {
	c := NewController()
	c.quitting.Store(true)
	if c.ToggleWidgetCreateMaximize() {
		t.Fatalf("expected ToggleWidgetCreateMaximize to return false immediately when quitting")
	}
}

func TestDesktopWidgetConfigDispatchBoundsClamping(t *testing.T) {
	preserved := domain.NormalizeDesktopWidgetConfig(&domain.DesktopWidgetConfig{
		DispatchX:         640,
		DispatchY:         180,
		DispatchWidth:     1180,
		DispatchHeight:    760,
		HasDispatchBounds: true,
	})
	if preserved.DispatchX != 640 || preserved.DispatchY != 180 || preserved.DispatchWidth != 1180 || preserved.DispatchHeight != 760 || !preserved.HasDispatchBounds {
		t.Fatalf("expected dispatch window geometry preserved, got %+v", preserved)
	}

	minClamped := domain.NormalizeDesktopWidgetConfig(&domain.DesktopWidgetConfig{
		DispatchWidth:  320,
		DispatchHeight: 240,
	})
	if minClamped.DispatchWidth != 560 || minClamped.DispatchHeight != 460 {
		t.Fatalf("expected dispatch min clamp 560x460, got %dx%d", minClamped.DispatchWidth, minClamped.DispatchHeight)
	}

	maxClamped := domain.NormalizeDesktopWidgetConfig(&domain.DesktopWidgetConfig{
		DispatchWidth:  9999,
		DispatchHeight: 9999,
	})
	if maxClamped.DispatchWidth != 2400 || maxClamped.DispatchHeight != 1600 {
		t.Fatalf("expected dispatch max clamp 2400x1600, got %dx%d", maxClamped.DispatchWidth, maxClamped.DispatchHeight)
	}

	unset := domain.NormalizeDesktopWidgetConfig(&domain.DesktopWidgetConfig{})
	if unset.DispatchWidth != 0 || unset.DispatchHeight != 0 || unset.HasDispatchBounds {
		t.Fatalf("expected unset dispatch bounds to remain zero, got %+v", unset)
	}
}

func TestMergeWidgetOptionsPreservesCreateAndDispatchBounds(t *testing.T) {
	prev := WidgetOptions{
		Enabled:           true,
		PinMode:           "desktop",
		Opacity:           90,
		CreateX:           320,
		CreateY:           160,
		CreateWidth:       820,
		CreateHeight:      680,
		HasCreateBounds:   true,
		DispatchX:         500,
		DispatchY:         220,
		DispatchWidth:     1040,
		DispatchHeight:    720,
		HasDispatchBounds: true,
	}

	merged := mergeWidgetOptions(prev, WidgetOptions{
		Enabled: true,
		PinMode: "topmost",
		Opacity: 85,
	}, 380)
	if !merged.HasCreateBounds || merged.CreateX != 320 || merged.CreateY != 160 || merged.CreateWidth != 820 || merged.CreateHeight != 680 {
		t.Fatalf("expected create bounds preserved when unset in patch, got %+v", merged)
	}
	if !merged.HasDispatchBounds || merged.DispatchX != 500 || merged.DispatchY != 220 || merged.DispatchWidth != 1040 || merged.DispatchHeight != 720 {
		t.Fatalf("expected dispatch bounds preserved when unset in patch, got %+v", merged)
	}

	updated := mergeWidgetOptions(prev, WidgetOptions{
		Enabled:           true,
		PinMode:           "topmost",
		Opacity:           85,
		DispatchX:         720,
		DispatchY:         140,
		DispatchWidth:     1200,
		DispatchHeight:    840,
		HasDispatchBounds: true,
	}, 380)
	if !updated.HasDispatchBounds || updated.DispatchX != 720 || updated.DispatchY != 140 || updated.DispatchWidth != 1200 || updated.DispatchHeight != 840 {
		t.Fatalf("expected explicit dispatch bounds applied, got %+v", updated)
	}
}

func TestComputeDispatchPreflightBoundsAgainstDisplays(t *testing.T) {
	primary := mygo.Display{
		Bounds:   mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1080},
		WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1040},
	}
	secondary := mygo.Display{
		Bounds:   mygo.Rectangle{X: 1920, Y: 0, Width: 1920, Height: 1080},
		WorkArea: mygo.Rectangle{X: 1920, Y: 40, Width: 1920, Height: 1000},
	}
	displays := []mygo.Display{primary, secondary}

	// Default centering when unset.
	defRect, defWA := computeDispatchPreflightBoundsAgainstDisplays(primary.WorkArea, 0, 0, 0, 0, false, displays)
	if defRect.Width != 880 || defRect.Height != 630 || defRect.X != (1920-880)/2 || defRect.Y != (1040-630)/2 || defWA != primary.WorkArea {
		t.Fatalf("expected centered default 880x630 on primary, got rect=%+v wa=%+v", defRect, defWA)
	}

	// Remembered restore on matching secondary monitor (with top-edge clamping to secondary WorkArea.Y=40).
	restored, restWA := computeDispatchPreflightBoundsAgainstDisplays(primary.WorkArea, 2100, 10, 1120, 740, true, displays)
	if restored.X != 2100 || restored.Y != 40 || restored.Width != 1120 || restored.Height != 740 || restWA != secondary.WorkArea {
		t.Fatalf("expected restored bounds on secondary monitor clamped to y=40, got rect=%+v wa=%+v", restored, restWA)
	}

	// Smaller display clamping when work area is tighter than remembered/default size.
	smallWA := mygo.Rectangle{X: 0, Y: 0, Width: 800, Height: 540}
	smallDisplay := mygo.Display{Bounds: smallWA, WorkArea: smallWA}
	clampedDefault, _ := computeDispatchPreflightBoundsAgainstDisplays(smallWA, 0, 0, 0, 0, false, []mygo.Display{smallDisplay})
	if clampedDefault.Width != 760 || clampedDefault.Height != 500 || clampedDefault.X != 20 || clampedDefault.Y != 20 {
		t.Fatalf("expected default centered & clamped to 760x500 on 800x540 display, got %+v", clampedDefault)
	}
	clampedSaved, _ := computeDispatchPreflightBoundsAgainstDisplays(smallWA, 50, -30, 1200, 900, true, []mygo.Display{smallDisplay})
	if clampedSaved.Width != 800 || clampedSaved.Height != 540 || clampedSaved.X != 50 || clampedSaved.Y != 0 {
		t.Fatalf("expected saved bounds clamped to small display 800x540 at y=0, got %+v", clampedSaved)
	}

	// Off-screen fallback centers cleanly on active work area while keeping remembered valid size.
	fallback, fbWA := computeDispatchPreflightBoundsAgainstDisplays(primary.WorkArea, 9000, 9000, 1000, 700, true, displays)
	if fallback.Width != 1000 || fallback.Height != 700 || fallback.X != (1920-1000)/2 || fallback.Y != (1040-700)/2 || fbWA != primary.WorkArea {
		t.Fatalf("expected off-screen fallback centered with remembered 1000x700 on primary, got rect=%+v wa=%+v", fallback, fbWA)
	}
}

func TestToggleWidgetDispatchMaximizeReturnsImmediatelyWhenQuitting(t *testing.T) {
	c := NewController()
	c.quitting.Store(true)
	if c.ToggleWidgetDispatchMaximize() {
		t.Fatalf("expected ToggleWidgetDispatchMaximize to return false immediately when quitting")
	}
}
