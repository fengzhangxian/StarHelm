package desktop

import (
	"log"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/egoist/mygo"
)

const (
	widgetFrontendURL         = "mygo://localhost/widget.html"
	widgetDetailFrontendURL   = "mygo://localhost/widget.html?pane=detail"
	widgetCreateFrontendURL   = "mygo://localhost/widget.html?pane=create"
	widgetLightboxFrontendURL = "mygo://localhost/widget.html?pane=lightbox"
	widgetDispatchFrontendURL = "mygo://localhost/widget.html?pane=dispatch"
	widgetDetailDockGapDIP    = 8
)

// WidgetDispatchCardRect describes a station drop-card's normalized [0..1] bounds inside the floating Station Dock.
type WidgetDispatchCardRect struct {
	StationID   string  `json:"stationId"`
	StationName string  `json:"stationName"`
	Ready       bool    `json:"ready"`
	U0          float64 `json:"u0"`
	V0          float64 `json:"v0"`
	U1          float64 `json:"u1"`
	V1          float64 `json:"v1"`
}

// WidgetDispatchBox describes the centered dock card's normalized [0..1] bounds inside the overlay window.
type WidgetDispatchBox struct {
	U0 float64 `json:"u0"`
	V0 float64 `json:"v0"`
	U1 float64 `json:"u1"`
	V1 float64 `json:"v1"`
}

// WidgetOptions configures the native desktop sticky widget window.
type WidgetOptions struct {
	Enabled       bool   `json:"enabled"`
	PinMode       string `json:"pinMode"` // desktop | topmost | normal
	Locked        bool   `json:"locked"`
	Opacity       int    `json:"opacity"`
	View          string `json:"view,omitempty"`
	StatusFilter  string `json:"statusFilter,omitempty"`
	Mode          string `json:"mode,omitempty"`
	DrawerWidth   int    `json:"drawerWidth,omitempty"`
	FontSize      string `json:"fontSize,omitempty"`
	ThemeMode     string `json:"themeMode,omitempty"`
	ShowCompleted bool   `json:"showCompleted"`
	X               int    `json:"x"`
	Y               int    `json:"y"`
	Width           int    `json:"width"`
	Height          int    `json:"height"`
	HasBounds       bool   `json:"hasBounds,omitempty"`
	CreateX           int    `json:"createX,omitempty"`
	CreateY           int    `json:"createY,omitempty"`
	CreateWidth       int    `json:"createWidth,omitempty"`
	CreateHeight      int    `json:"createHeight,omitempty"`
	HasCreateBounds   bool   `json:"hasCreateBounds,omitempty"`
	DispatchX         int    `json:"dispatchX,omitempty"`
	DispatchY         int    `json:"dispatchY,omitempty"`
	DispatchWidth     int    `json:"dispatchWidth,omitempty"`
	DispatchHeight    int    `json:"dispatchHeight,omitempty"`
	HasDispatchBounds bool   `json:"hasDispatchBounds,omitempty"`
	BoundsExplicit    bool   `json:"-"`
	ColorMode       string `json:"colorMode,omitempty"`
}

func normalizeWidgetPinMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "topmost", "normal", "desktop":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "desktop"
	}
}

func shouldForwardEventToWidget(ev string) bool {
	switch ev {
	case "state:changed", "widget:config", "widget:opacity", "widget:detail-open", "widget:detail-closed", "task:due-reminder", "tasks:incoming", "sync:status":
		return true
	default:
		return false
	}
}

func clampRectToDisplayWorkArea(x, y, w, h int, a mygo.Rectangle) (int, int, int, int) {
	if a.Width > 0 {
		w = minInt(w, a.Width)
	}
	if a.Height > 0 {
		h = minInt(h, a.Height)
	}
	if y < a.Y {
		y = a.Y
	}
	if a.Height > 0 {
		minVisH := minInt(h, 120)
		if y+minVisH > a.Y+a.Height {
			y = a.Y + a.Height - minVisH
		}
		if y < a.Y {
			y = a.Y
		}
	}
	if a.Width > 0 {
		minVisW := minInt(w, 220)
		if x > a.X+a.Width-minVisW {
			x = a.X + a.Width - minVisW
		}
		if x+w < a.X+minVisW {
			x = a.X + minVisW - w
		}
	}
	return x, y, w, h
}

func clampWidgetBoundsDIP(x, y, w, h int, hasBounds bool) (int, int, int, int) {
	primary := mygo.Screen.PrimaryDisplay()
	displays := mygo.Screen.Displays()
	return clampWidgetBoundsAgainstDisplays(x, y, w, h, hasBounds, primary, displays)
}

func clampWidgetBoundsAgainstDisplays(x, y, w, h int, hasBounds bool, primary mygo.Display, displays []mygo.Display) (int, int, int, int) {
	if w < 300 {
		w = 380
	} else if w > 2400 {
		w = 2400
	}
	if h < 320 {
		h = 620
	} else if h > 1800 {
		h = 1800
	}
	wa := primary.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	}
	if !hasBounds {
		w = minInt(w, wa.Width)
		h = minInt(h, wa.Height)
		defX := wa.X + wa.Width - w - 28
		defY := wa.Y + 56
		if defX < wa.X+16 {
			defX = wa.X + 16
		}
		if defY+h > wa.Y+wa.Height-16 {
			h = wa.Y + wa.Height - defY - 16
			if h < 360 {
				h = minInt(360, wa.Height)
			}
		}
		return clampRectToDisplayWorkArea(defX, defY, w, h, wa)
	}

	if len(displays) == 0 {
		displays = []mygo.Display{primary}
	}
	for _, d := range displays {
		a := d.WorkArea
		if a.Width <= 0 || a.Height <= 0 {
			a = d.Bounds
		}
		ix1 := maxInt(x, a.X)
		iy1 := maxInt(y, a.Y)
		ix2 := minInt(x+w, a.X+a.Width)
		iy2 := minInt(y+h, a.Y+a.Height)
		if ix2-ix1 >= 80 && iy2-iy1 >= 60 {
			return clampRectToDisplayWorkArea(x, y, w, h, a)
		}
	}
	w = minInt(w, wa.Width)
	h = minInt(h, wa.Height)
	defX := wa.X + wa.Width - w - 28
	defY := wa.Y + 56
	if defX < wa.X+16 {
		defX = wa.X + 16
	}
	if defY+h > wa.Y+wa.Height-16 {
		h = maxInt(320, wa.Height-72)
		h = minInt(h, wa.Height)
		defY = wa.Y + maxInt(16, (wa.Height-h)/2)
	}
	return clampRectToDisplayWorkArea(defX, defY, w, h, wa)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampDetailWidthDIP(w int) int {
	if w < 280 {
		return 380
	}
	if w > 960 {
		return 960
	}
	return w
}

func (c *Controller) recordWidgetCreateBoundsLocked(x, y, w, h int) {
	c.widgetCreateUserX = x
	c.widgetCreateUserY = y
	c.widgetCreateUserW = w
	c.widgetCreateUserH = h
	c.widgetCreateHasPos = true
	c.widgetCfg.CreateX = x
	c.widgetCfg.CreateY = y
	c.widgetCfg.CreateWidth = w
	c.widgetCfg.CreateHeight = h
	c.widgetCfg.HasCreateBounds = true
}

func (c *Controller) rollbackWidgetCreateOpenLocked() {
	c.widgetCreateOpen = false
	c.widgetCreateMax = false
	c.widgetCreatePayload = nil
}

func (c *Controller) rollbackWidgetLightboxOpenLocked() {
	c.widgetLightboxOpen = false
	c.widgetLightboxMax = false
	c.widgetLightboxPayload = nil
}

// widgetCompanionGens holds monotonic open/close generation counters for the companion windows
// that do not have a dedicated field on Controller (widgetDispatchGen already lives on Controller).
// All field accesses are serialized by the owning Controller's widgetMu.
type widgetCompanionGens struct {
	detail   uint64
	create   uint64
	lightbox uint64
}

var (
	widgetCompanionGensMu sync.Mutex
	widgetCompanionGensBy = make(map[weak.Pointer[Controller]]*widgetCompanionGens)
)

func (c *Controller) companionGensLocked() *widgetCompanionGens {
	wp := weak.Make(c)
	widgetCompanionGensMu.Lock()
	g, ok := widgetCompanionGensBy[wp]
	if !ok {
		g = &widgetCompanionGens{}
		widgetCompanionGensBy[wp] = g
		runtime.AddCleanup(c, func(key weak.Pointer[Controller]) {
			widgetCompanionGensMu.Lock()
			delete(widgetCompanionGensBy, key)
			widgetCompanionGensMu.Unlock()
		}, wp)
	}
	widgetCompanionGensMu.Unlock()
	return g
}

func (c *Controller) widgetDetailGenLocked() uint64 { return c.companionGensLocked().detail }

func (c *Controller) bumpWidgetDetailGenLocked() uint64 {
	g := c.companionGensLocked()
	g.detail++
	return g.detail
}

func (c *Controller) widgetCreateGenLocked() uint64 { return c.companionGensLocked().create }

func (c *Controller) bumpWidgetCreateGenLocked() uint64 {
	g := c.companionGensLocked()
	g.create++
	return g.create
}

func (c *Controller) widgetLightboxGenLocked() uint64 { return c.companionGensLocked().lightbox }

func (c *Controller) bumpWidgetLightboxGenLocked() uint64 {
	g := c.companionGensLocked()
	g.lightbox++
	return g.lightbox
}

func (c *Controller) beginWidgetDetailOpen(taskID string) (gen uint64, wasOpen bool) {
	c.widgetMu.Lock()
	wasOpen = c.widgetDetailOpen
	gen = c.bumpWidgetDetailGenLocked()
	c.widgetDetailOpen = true
	c.widgetDetailOpenFlag.Store(true)
	c.widgetDetailTaskID = taskID
	c.widgetSuppressUntil = time.Now().Add(350 * time.Millisecond)
	c.widgetMu.Unlock()
	return gen, wasOpen
}

func (c *Controller) canCommitWidgetDetailOpen(gen uint64) (stillValid, shouldHide, ready bool, curOpts WidgetOptions) {
	c.widgetMu.Lock()
	stillValid = c.widgetDetailOpen && c.widgetDetailGenLocked() == gen
	shouldHide = !c.widgetDetailOpen
	ready = c.widgetDetailReady
	curOpts = c.widgetCfg
	c.widgetMu.Unlock()
	return stillValid, shouldHide, ready, curOpts
}

func (c *Controller) commitWidgetDetailOpen(gen uint64, onHide func(), onCommit func(ready bool, curOpts WidgetOptions)) bool {
	stillValid, shouldHide, ready, curOpts := c.canCommitWidgetDetailOpen(gen)
	if !stillValid {
		if shouldHide && onHide != nil {
			onHide()
		}
		return false
	}
	if onCommit != nil {
		onCommit(ready, curOpts)
	}
	return true
}

func (c *Controller) rollbackWidgetDetailOpen(gen uint64) {
	c.widgetMu.Lock()
	if c.widgetDetailGenLocked() == gen {
		c.widgetDetailOpen = false
		c.widgetDetailOpenFlag.Store(false)
		c.widgetDetailTaskID = ""
	}
	c.widgetMu.Unlock()
}

func (c *Controller) beginWidgetDetailClose() (closeGen uint64, wasOpen bool) {
	c.widgetMu.Lock()
	wasOpen = c.widgetDetailOpen
	closeGen = c.bumpWidgetDetailGenLocked()
	c.widgetDetailOpen = false
	c.widgetDetailOpenFlag.Store(false)
	c.widgetDetailTaskID = ""
	c.widgetMu.Unlock()
	return closeGen, wasOpen
}

func (c *Controller) canCommitWidgetDetailClose(closeGen uint64) bool {
	c.widgetMu.Lock()
	stillClosed := !c.widgetDetailOpen && c.widgetDetailGenLocked() == closeGen
	c.widgetMu.Unlock()
	return stillClosed
}

func (c *Controller) commitWidgetDetailClose(closeGen uint64, onClose func()) bool {
	if !c.canCommitWidgetDetailClose(closeGen) {
		return false
	}
	if onClose != nil {
		onClose()
	}
	return true
}

func (c *Controller) beginWidgetCreateOpen(payload map[string]any) (gen uint64, wasOpen bool) {
	c.widgetMu.Lock()
	wasOpen = c.widgetCreateOpen
	gen = c.bumpWidgetCreateGenLocked()
	c.widgetCreateOpen = true
	c.widgetCreateMax = false
	c.widgetCreatePayload = payload
	c.widgetMu.Unlock()
	return gen, wasOpen
}

func (c *Controller) canCommitWidgetCreateOpen(gen uint64) (stillValid, shouldHide, ready bool, curOpts WidgetOptions) {
	c.widgetMu.Lock()
	stillValid = c.widgetCreateOpen && c.widgetCreateGenLocked() == gen
	shouldHide = !c.widgetCreateOpen
	ready = c.widgetCreateReady
	curOpts = c.widgetCfg
	c.widgetMu.Unlock()
	return stillValid, shouldHide, ready, curOpts
}

func (c *Controller) commitWidgetCreateOpen(gen uint64, onHide func(), onCommit func(ready bool, curOpts WidgetOptions)) bool {
	stillValid, shouldHide, ready, curOpts := c.canCommitWidgetCreateOpen(gen)
	if !stillValid {
		if shouldHide && onHide != nil {
			onHide()
		}
		return false
	}
	if onCommit != nil {
		onCommit(ready, curOpts)
	}
	return true
}

func (c *Controller) rollbackWidgetCreateOpen(gen uint64) {
	c.widgetMu.Lock()
	if c.widgetCreateGenLocked() == gen {
		c.rollbackWidgetCreateOpenLocked()
	}
	c.widgetMu.Unlock()
}

func (c *Controller) beginWidgetCreateClose() (closeGen uint64, wasOpen, wasMax bool) {
	c.widgetMu.Lock()
	wasOpen = c.widgetCreateOpen
	wasMax = c.widgetCreateMax
	closeGen = c.bumpWidgetCreateGenLocked()
	c.widgetCreateOpen = false
	c.widgetCreateMax = false
	c.widgetCreatePayload = nil
	c.widgetMu.Unlock()
	return closeGen, wasOpen, wasMax
}

func (c *Controller) canCommitWidgetCreateClose(closeGen uint64) bool {
	c.widgetMu.Lock()
	stillClosed := !c.widgetCreateOpen && c.widgetCreateGenLocked() == closeGen
	c.widgetMu.Unlock()
	return stillClosed
}

func (c *Controller) commitWidgetCreateClose(closeGen uint64, onClose func()) bool {
	if !c.canCommitWidgetCreateClose(closeGen) {
		return false
	}
	if onClose != nil {
		onClose()
	}
	return true
}

func (c *Controller) beginWidgetLightboxOpen(payload map[string]any) (gen uint64, wasOpen bool) {
	c.widgetMu.Lock()
	wasOpen = c.widgetLightboxOpen
	gen = c.bumpWidgetLightboxGenLocked()
	c.widgetLightboxOpen = true
	c.widgetLightboxMax = false
	c.widgetLightboxPayload = payload
	c.widgetMu.Unlock()
	return gen, wasOpen
}

func (c *Controller) canCommitWidgetLightboxOpen(gen uint64) (stillValid, shouldHide, ready bool) {
	c.widgetMu.Lock()
	stillValid = c.widgetLightboxOpen && c.widgetLightboxGenLocked() == gen
	shouldHide = !c.widgetLightboxOpen
	ready = c.widgetLightboxReady
	c.widgetMu.Unlock()
	return stillValid, shouldHide, ready
}

func (c *Controller) commitWidgetLightboxOpen(gen uint64, onHide func(), onCommit func(ready bool)) bool {
	stillValid, shouldHide, ready := c.canCommitWidgetLightboxOpen(gen)
	if !stillValid {
		if shouldHide && onHide != nil {
			onHide()
		}
		return false
	}
	if onCommit != nil {
		onCommit(ready)
	}
	return true
}

func (c *Controller) markWidgetLightboxReady() (open bool, gen uint64) {
	c.widgetMu.Lock()
	c.widgetLightboxReady = true
	open = c.widgetLightboxOpen
	gen = c.widgetLightboxGenLocked()
	c.widgetMu.Unlock()
	return open, gen
}

func (c *Controller) consumeWidgetLightboxPayload(gen uint64) (payload map[string]any, shouldHide bool) {
	c.widgetMu.Lock()
	defer c.widgetMu.Unlock()
	if !c.widgetLightboxOpen || c.widgetLightboxGenLocked() != gen {
		return nil, !c.widgetLightboxOpen
	}
	payload = c.widgetLightboxPayload
	c.widgetLightboxPayload = nil
	return payload, false
}

func (c *Controller) rollbackWidgetLightboxOpen(gen uint64) {
	c.widgetMu.Lock()
	if c.widgetLightboxGenLocked() == gen {
		c.rollbackWidgetLightboxOpenLocked()
	}
	c.widgetMu.Unlock()
}

func (c *Controller) beginWidgetLightboxClose() (closeGen uint64) {
	c.widgetMu.Lock()
	closeGen = c.bumpWidgetLightboxGenLocked()
	c.widgetLightboxOpen = false
	c.widgetLightboxMax = false
	c.widgetLightboxPayload = nil
	c.widgetMu.Unlock()
	return closeGen
}

func (c *Controller) canCommitWidgetLightboxClose(closeGen uint64) bool {
	c.widgetMu.Lock()
	stillClosed := !c.widgetLightboxOpen && c.widgetLightboxGenLocked() == closeGen
	c.widgetMu.Unlock()
	return stillClosed
}

func (c *Controller) commitWidgetLightboxClose(closeGen uint64, onClose func()) bool {
	if !c.canCommitWidgetLightboxClose(closeGen) {
		return false
	}
	if onClose != nil {
		onClose()
	}
	return true
}

func (c *Controller) canCommitWidgetDispatchOpen(gen uint64) (stillValid, shouldHide, ready bool, cfgSnap WidgetOptions) {
	c.widgetMu.Lock()
	stillValid = c.widgetDispatchOpen && c.widgetDispatchGen == gen
	shouldHide = !c.widgetDispatchOpen
	ready = c.widgetDispatchReady
	cfgSnap = c.widgetCfg
	c.widgetMu.Unlock()
	return stillValid, shouldHide, ready, cfgSnap
}

func (c *Controller) commitWidgetDispatchOpen(gen uint64, onHide func(), onCommit func(ready bool, cfgSnap WidgetOptions)) bool {
	stillValid, shouldHide, ready, cfgSnap := c.canCommitWidgetDispatchOpen(gen)
	if !stillValid {
		if shouldHide && onHide != nil {
			onHide()
		}
		return false
	}
	if onCommit != nil {
		onCommit(ready, cfgSnap)
	}
	return true
}

func (c *Controller) canCommitWidgetDispatchClose(closeGen uint64) bool {
	c.widgetMu.Lock()
	stillClosed := !c.widgetDispatchOpen && c.widgetDispatchGen == closeGen
	c.widgetMu.Unlock()
	return stillClosed
}

func (c *Controller) commitWidgetDispatchClose(closeGen uint64, onClose func()) bool {
	if !c.canCommitWidgetDispatchClose(closeGen) {
		return false
	}
	if onClose != nil {
		onClose()
	}
	return true
}

// CurrentWidgetBounds returns the latest known live bounds (and detail drawer width) of the desktop widget.
func (c *Controller) CurrentWidgetBounds() (x, y, w, h int, hasBounds bool, drawerW int) {
	if c == nil {
		return 0, 0, 0, 0, false, 0
	}
	c.widgetMu.Lock()
	defer c.widgetMu.Unlock()
	return c.widgetCfg.X, c.widgetCfg.Y, c.widgetCfg.Width, c.widgetCfg.Height, c.widgetCfg.HasBounds, c.widgetDetailW
}

// flushWidgetGeometryMain captures live bounds from open widget windows and persists them synchronously
// (or asynchronously when syncSave is false) so closing/quitting right after a drag or resize never loses geometry.
// Must be called on the main thread.
func (c *Controller) flushWidgetGeometryMain(syncSave bool) {
	if c == nil {
		return
	}
	var (
		hasMain           bool
		mx, my, mw, mh    int
		mainCB            func(x, y, w, h int)
		hasDetail         bool
		detailW           int
		detailCB          func(width int)
		hasCreate         bool
		cx, cy, cw, ch    int
		createCB          func(x, y, w, h int)
		hasDispatch       bool
		dx, dy, dw, dh    int
		dispatchCB        func(x, y, w, h int)
	)

	c.widgetMu.Lock()
	if c.widgetBoundTmr != nil {
		c.widgetBoundTmr.Stop()
		c.widgetBoundTmr = nil
	}
	if c.widgetDetailBoundTmr != nil {
		c.widgetDetailBoundTmr.Stop()
		c.widgetDetailBoundTmr = nil
	}
	if c.widgetCreateBoundTmr != nil {
		c.widgetCreateBoundTmr.Stop()
		c.widgetCreateBoundTmr = nil
	}
	if c.widgetDispatchBoundTmr != nil {
		c.widgetDispatchBoundTmr.Stop()
		c.widgetDispatchBoundTmr = nil
	}
	modalExtraW := c.widgetModalExtraW
	modalExtraH := c.widgetModalExtraH
	modalSide := c.widgetModalSide
	detailOpen := c.widgetDetailOpen
	createOpen := c.widgetCreateOpen
	createMax := c.widgetCreateMax
	dispatchOpen := c.widgetDispatchOpen
	dispatchPreflight := c.widgetDispatchPreflight
	dispatchMax := c.widgetDispatchMax
	suppressActive := time.Now().Before(c.widgetSuppressUntil)
	mainCB = c.onWidgetBounds
	detailCB = c.onWidgetDetailWidth
	createCB = c.onWidgetCreateBounds
	dispatchCB = c.onWidgetDispatchBounds
	c.widgetMu.Unlock()

	if ww := c.widgetWin.Load(); ww != nil && !ww.IsDestroyed() && !suppressActive {
		b := ww.Bounds()
		if modalExtraW > 0 {
			b.Width -= modalExtraW
			if modalSide == "left" {
				b.X += modalExtraW
			}
		}
		if modalExtraH > 0 {
			b.Height -= modalExtraH
		}
		if b.Width >= 280 && b.Height >= 280 {
			mx, my, mw, mh = b.X, b.Y, b.Width, b.Height
			hasMain = true
			c.widgetMu.Lock()
			c.widgetCfg.X = mx
			c.widgetCfg.Y = my
			c.widgetCfg.Width = mw
			c.widgetCfg.Height = mh
			c.widgetCfg.HasBounds = true
			c.widgetMu.Unlock()
		}
	}
	if wd := c.widgetDetailWin.Load(); wd != nil && !wd.IsDestroyed() && detailOpen && !suppressActive {
		b := wd.Bounds()
		if b.Width >= 280 && b.Width <= 960 {
			detailW = b.Width
			hasDetail = true
			c.widgetMu.Lock()
			c.widgetDetailW = detailW
			c.widgetCfg.DrawerWidth = detailW
			c.widgetMu.Unlock()
		}
	}
	if wc := c.widgetCreateWin.Load(); wc != nil && !wc.IsDestroyed() && createOpen && !createMax {
		b := wc.Bounds()
		if b.Width >= 480 && b.Height >= 420 {
			cx, cy, cw, ch = b.X, b.Y, b.Width, b.Height
			hasCreate = true
			c.widgetMu.Lock()
			c.recordWidgetCreateBoundsLocked(cx, cy, cw, ch)
			c.widgetMu.Unlock()
		}
	}
	if wdp := c.widgetDispatchWin.Load(); wdp != nil && !wdp.IsDestroyed() && dispatchOpen && dispatchPreflight && !dispatchMax {
		b := wdp.Bounds()
		if b.Width >= 560 && b.Height >= 460 {
			dx, dy, dw, dh = b.X, b.Y, b.Width, b.Height
			hasDispatch = true
			c.widgetMu.Lock()
			c.widgetDispatchUserX = dx
			c.widgetDispatchUserY = dy
			c.widgetDispatchUserW = dw
			c.widgetDispatchUserH = dh
			c.widgetDispatchHasPos = true
			c.widgetCfg.DispatchX = dx
			c.widgetCfg.DispatchY = dy
			c.widgetCfg.DispatchWidth = dw
			c.widgetCfg.DispatchHeight = dh
			c.widgetCfg.HasDispatchBounds = true
			c.widgetMu.Unlock()
		}
	}

	if hasMain && mainCB != nil {
		if syncSave {
			mainCB(mx, my, mw, mh)
		} else {
			go mainCB(mx, my, mw, mh)
		}
	}
	if hasDetail && detailCB != nil {
		if syncSave {
			detailCB(detailW)
		} else {
			go detailCB(detailW)
		}
	}
	if hasCreate && createCB != nil {
		if syncSave {
			createCB(cx, cy, cw, ch)
		} else {
			go createCB(cx, cy, cw, ch)
		}
	}
	if hasDispatch && dispatchCB != nil {
		if syncSave {
			dispatchCB(dx, dy, dw, dh)
		} else {
			go dispatchCB(dx, dy, dw, dh)
		}
	}
}

// findWidgetDisplayWorkArea returns the DIP work area of the monitor containing the rect's center.
// Must be called on the main thread.
func findWidgetDisplayWorkArea(r mygo.Rectangle) mygo.Rectangle {
	cx := r.X + r.Width/2
	cy := r.Y + r.Height/2
	displays := mygo.Screen.Displays()
	for _, d := range displays {
		a := d.WorkArea
		if a.Width <= 0 || a.Height <= 0 {
			a = d.Bounds
		}
		if cx >= a.X && cx < a.X+a.Width && cy >= a.Y && cy < a.Y+a.Height {
			return a
		}
	}
	primary := mygo.Screen.PrimaryDisplay()
	if primary.WorkArea.Width > 0 && primary.WorkArea.Height > 0 {
		return primary.WorkArea
	}
	return mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
}

func clampDockedDetailX(x, w int, wa mygo.Rectangle) int {
	minX := wa.X + 6
	maxX := wa.X + wa.Width - 6 - w
	if maxX < minX {
		if w <= wa.Width {
			if x < wa.X {
				x = wa.X
			}
			if x+w > wa.X+wa.Width {
				x = wa.X + wa.Width - w
			}
			return x
		}
		return wa.X
	}
	if x < minX {
		return minX
	}
	if x > maxX {
		return maxX
	}
	return x
}

func computeDockedDetailBoundsInWorkArea(mainRect, wa mygo.Rectangle, detailW int, preferredSide string) (mygo.Rectangle, string) {
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	}
	w := clampDetailWidthDIP(detailW)
	maxDockedW := maxInt(300, wa.Width-mainRect.Width-widgetDetailDockGapDIP-16)
	if wa.Width > 12 {
		maxDockedW = minInt(maxDockedW, wa.Width-12)
	} else {
		maxDockedW = minInt(maxDockedW, wa.Width)
	}
	w = minInt(w, maxDockedW)
	if w > wa.Width {
		w = wa.Width
	}

	rightSpace := (wa.X + wa.Width) - (mainRect.X + mainRect.Width + widgetDetailDockGapDIP)
	leftSpace := (mainRect.X - widgetDetailDockGapDIP) - wa.X

	side := preferredSide
	if side != "left" && side != "right" {
		if rightSpace >= w+8 {
			side = "right"
		} else if leftSpace >= w+8 {
			side = "left"
		} else if rightSpace >= leftSpace {
			side = "right"
		} else {
			side = "left"
		}
	}

	var x int
	if side == "left" {
		x = mainRect.X - widgetDetailDockGapDIP - w
	} else {
		x = mainRect.X + mainRect.Width + widgetDetailDockGapDIP
	}
	x = clampDockedDetailX(x, w, wa)

	h := mainRect.Height
	if h < 320 {
		h = 320
	}
	h = minInt(h, wa.Height)
	y := mainRect.Y
	maxY := wa.Y + wa.Height - h
	if y > maxY {
		y = maxY
	}
	if y < wa.Y {
		y = wa.Y
	}
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}, side
}

// computeSyncedDetailDockBoundsInWorkArea keeps the companion detail window docked beside mainRect
// while preserving its independent width up to the current monitor work area and clamping X/Y/Height
// so the detail window never overflows wa.
func computeSyncedDetailDockBoundsInWorkArea(mainRect, wa mygo.Rectangle, detailW int, preferredSide string) (mygo.Rectangle, string) {
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	}
	w := clampDetailWidthDIP(detailW)
	maxW := maxInt(280, wa.Width-12)
	if wa.Width < 280 {
		maxW = wa.Width
	}
	w = minInt(w, maxW)

	target, side := computeDockedDetailBoundsInWorkArea(mainRect, wa, w, preferredSide)
	target.Width = w
	if side == "left" {
		target.X = mainRect.X - widgetDetailDockGapDIP - w
	} else {
		target.X = mainRect.X + mainRect.Width + widgetDetailDockGapDIP
	}
	target.X = clampDockedDetailX(target.X, w, wa)
	return target, side
}

// computeDockedDetailBounds positions the independent companion detail window flush beside mainRect
// on whichever side (right or left) has comfortable monitor space, keeping mainRect untouched!
// Must be called on the main thread.
func computeDockedDetailBounds(mainRect mygo.Rectangle, detailW int, preferredSide string) (mygo.Rectangle, string) {
	wa := findWidgetDisplayWorkArea(mainRect)
	return computeDockedDetailBoundsInWorkArea(mainRect, wa, detailW, preferredSide)
}

// ensureWidgetDetailWindowLocked creates (if absent) the pre-warmed independent companion detail window.
// Must be called on the main thread.
func (c *Controller) ensureWidgetDetailWindowMain(initialBounds mygo.Rectangle, opts WidgetOptions) *mygo.Window {
	if existing := c.widgetDetailWin.Load(); existing != nil && !existing.IsDestroyed() {
		return existing
	}
	if c.quitting.Load() {
		return nil
	}

	winOpts := mygo.WindowOptions{
		Title:             "星舵任务详情",
		X:                 initialBounds.X,
		Y:                 initialBounds.Y,
		Width:             clampDetailWidthDIP(initialBounds.Width),
		Height:            maxInt(320, initialBounds.Height),
		MinWidth:          280,
		MinHeight:         320,
		MaxWidth:          960,
		MaxHeight:         1800,
		Frameless:         true,
		Transparent:       true,
		DisableShadow:     true,
		SkipTaskbar:       true,
		DisableMinimize:   true,
		DisableMaximize:   true,
		DisableFullScreen: true,
		DisableMove:       opts.Locked,
		DisableResize:     opts.Locked,
		AlwaysOnTop:       opts.PinMode == "topmost",
		Hidden:            true,
		Page: mygo.PageOptions{
			PreloadScript: bridgeScript,
			DevTools:      mygo.DevToolsDisabled,
		},
	}

	wd, err := createWindowSafe(winOpts)
	if err != nil {
		log.Printf("StarHelm desktop widget detail window: %v", err)
		return nil
	}
	wd.SetSkipTaskbar(true)
	wd.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
		if !isFrontendURL(e.URL) {
			e.PreventDefault()
		}
	})
	wd.Page().SetWindowOpenHandler(func(mygo.WindowOpenRequest) *mygo.WindowOptions { return nil })

	wd.OnClose(func(e *mygo.CloseEvent) {
		if c.quitting.Load() {
			return
		}
		if e != nil {
			e.PreventDefault()
		}
		c.CloseWidgetDetail()
	})

	// Independent detail window resize: updates ONLY detail width, NEVER resizes the main widget!
	wd.OnResize(func() {
		if c.quitting.Load() || wd.IsDestroyed() {
			return
		}
		c.widgetMu.Lock()
		if !c.widgetDetailOpen || time.Now().Before(c.widgetSuppressUntil) {
			c.widgetMu.Unlock()
			return
		}
		b := wd.Bounds()
		if b.Width >= 280 && b.Width <= 960 {
			c.widgetDetailW = b.Width
			c.widgetCfg.DrawerWidth = b.Width
			if c.widgetDetailBoundTmr != nil {
				c.widgetDetailBoundTmr.Stop()
			}
			cb := c.onWidgetDetailWidth
			savedW := b.Width
			c.widgetDetailBoundTmr = time.AfterFunc(220*time.Millisecond, func() {
				if c.quitting.Load() || cb == nil {
					return
				}
				cb(savedW)
			})
		}
		c.widgetMu.Unlock()
	})

	wd.OnReadyToShow(func() {
		c.widgetMu.Lock()
		c.widgetDetailReady = true
		open := c.widgetDetailOpen
		gen := c.widgetDetailGenLocked()
		tid := c.widgetDetailTaskID
		side := c.widgetDetailSide
		c.widgetMu.Unlock()

		if open && tid != "" && !wd.IsDestroyed() {
			mygo.RunOnMain(func() {
				if wd.IsDestroyed() {
					return
				}
				c.widgetMu.Lock()
				stillOpen := c.widgetDetailOpen && c.widgetDetailGenLocked() == gen && c.widgetDetailTaskID == tid
				latestCfg := c.widgetCfg
				c.widgetMu.Unlock()
				if !stillOpen {
					return
				}
				wd.ShowInactive()
				applyWidgetNativeStyle(wd, latestCfg.PinMode)
				_ = appEvent.Emit(wd, AppEventPayload{Event: "widget:config", Payload: latestCfg})
				_ = appEvent.Emit(wd, AppEventPayload{
					Event:   "widget:detail-open",
					Payload: map[string]any{"taskId": tid, "side": side},
				})
			})
		}
	})

	wd.OnClosed(func() {
		if !c.widgetDetailWin.CompareAndSwap(wd, nil) {
			return
		}
		c.widgetDetailTrusted.Store(false)
		c.widgetDetailOpenFlag.Store(false)
		c.widgetMu.Lock()
		c.bumpWidgetDetailGenLocked()
		c.widgetDetailOpen = false
		c.widgetDetailReady = false
		c.widgetDetailTaskID = ""
		c.widgetMu.Unlock()
	})

	c.widgetMu.Lock()
	c.widgetDetailReady = false
	c.widgetMu.Unlock()
	c.widgetDetailWin.Store(wd)
	c.widgetDetailTrusted.Store(true)
	if err := wd.Page().LoadURL(widgetDetailFrontendURL); err != nil {
		c.widgetDetailWin.CompareAndSwap(wd, nil)
		c.widgetDetailTrusted.Store(false)
		wd.Destroy()
		log.Printf("StarHelm desktop widget detail load failed: %v", err)
		return nil
	}
	return wd
}

// OpenWidgetDetail opens (or switches task in) the independent companion detail window docked beside widgetWin.
// widgetWin itself is NEVER resized or moved — eliminating 100% of swapchain resize jitter!
func (c *Controller) OpenWidgetDetail(taskID string, drawerW int) string {
	if c == nil || c.quitting.Load() || strings.TrimSpace(taskID) == "" {
		return "right"
	}
	gen, wasOpen := c.beginWidgetDetailOpen(taskID)
	sideCh := make(chan string, 1)
	mygo.RunOnMain(func() {
		stillValid, _, _, _ := c.canCommitWidgetDetailOpen(gen)
		if !stillValid {
			sideCh <- "right"
			return
		}
		ww := c.widgetWin.Load()
		if ww == nil || ww.IsDestroyed() {
			c.rollbackWidgetDetailOpen(gen)
			sideCh <- "right"
			return
		}
		mainRect := ww.Bounds()

		c.widgetMu.Lock()
		curOpts := c.widgetCfg
		w := c.widgetDetailW
		if existingWd := c.widgetDetailWin.Load(); existingWd != nil && !existingWd.IsDestroyed() && wasOpen {
			if curW := existingWd.Bounds().Width; curW >= 280 {
				w = curW
			}
		}
		if w < 280 {
			if drawerW >= 280 {
				w = drawerW
			} else if curOpts.DrawerWidth >= 280 {
				w = curOpts.DrawerWidth
			} else {
				w = 380
			}
		}
		prefSide := ""
		if wasOpen {
			prefSide = c.widgetDetailSide
		}
		c.widgetMu.Unlock()

		target, side := computeDockedDetailBounds(mainRect, w, prefSide)

		c.widgetMu.Lock()
		if !c.widgetDetailOpen || c.widgetDetailGenLocked() != gen {
			c.widgetMu.Unlock()
			sideCh <- side
			return
		}
		c.widgetDetailSide = side
		c.widgetDetailW = target.Width
		c.widgetSuppressUntil = time.Now().Add(350 * time.Millisecond)
		c.widgetMu.Unlock()

		wd := c.ensureWidgetDetailWindowMain(target, curOpts)
		if wd == nil || wd.IsDestroyed() {
			c.rollbackWidgetDetailOpen(gen)
			sideCh <- side
			return
		}
		c.commitWidgetDetailOpen(gen, func() {
			wd.Hide()
		}, func(ready bool, latestOpts WidgetOptions) {
			if !wasOpen || wd.Bounds() != target {
				wd.SetBounds(target)
			}
			wd.SetResizable(!latestOpts.Locked)
			wd.SetMovable(!latestOpts.Locked)

			if ready || wasOpen {
				if !wasOpen {
					wd.ShowInactive()
					applyWidgetNativeStyle(wd, latestOpts.PinMode)
				}
				_ = appEvent.Emit(wd, AppEventPayload{Event: "widget:config", Payload: latestOpts})
				_ = appEvent.Emit(wd, AppEventPayload{
					Event:   "widget:detail-open",
					Payload: map[string]any{"taskId": taskID, "side": side},
				})
			}
		})
		sideCh <- side
	})

	select {
	case s := <-sideCh:
		return s
	case <-time.After(1200 * time.Millisecond):
		return "right"
	}
}

// CloseWidgetDetail hides the companion detail window cleanly (kept pre-warmed for instant next open).
func (c *Controller) CloseWidgetDetail() {
	if c == nil {
		return
	}
	closeGen, wasOpen := c.beginWidgetDetailClose()
	if !wasOpen {
		return
	}
	mygo.RunOnMain(func() {
		c.commitWidgetDetailClose(closeGen, func() {
			if wd := c.widgetDetailWin.Load(); wd != nil && !wd.IsDestroyed() {
				b := wd.Bounds()
				if b.Width >= 280 && b.Width <= 960 {
					c.widgetMu.Lock()
					c.widgetDetailW = b.Width
					c.widgetCfg.DrawerWidth = b.Width
					if c.widgetDetailBoundTmr != nil {
						c.widgetDetailBoundTmr.Stop()
						c.widgetDetailBoundTmr = nil
					}
					cb := c.onWidgetDetailWidth
					c.widgetMu.Unlock()
					if cb != nil {
						go cb(b.Width)
					}
				}
				wd.Hide()
				if c.widgetDetailTrusted.Load() {
					_ = appEvent.Emit(wd, AppEventPayload{Event: "widget:detail-closed", Payload: nil})
				}
			}
			if ww := c.widgetWin.Load(); ww != nil && !ww.IsDestroyed() && c.widgetTrusted.Load() {
				_ = appEvent.Emit(ww, AppEventPayload{Event: "widget:detail-closed", Payload: nil})
			}
		})
	})
}

func computeCreateBoundsAgainstDisplays(wa mygo.Rectangle, ux, uy, uw, uh int, hasPos bool, displays []mygo.Display) (mygo.Rectangle, mygo.Rectangle) {
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	}
	w := 740
	h := 640
	if uw >= 480 && uw <= 2200 {
		w = uw
	}
	if uh >= 420 && uh <= 1600 {
		h = uh
	}
	if hasPos {
		for _, d := range displays {
			a := d.WorkArea
			if a.Width <= 0 || a.Height <= 0 {
				a = d.Bounds
			}
			ix1 := maxInt(ux, a.X)
			iy1 := maxInt(uy, a.Y)
			ix2 := minInt(ux+w, a.X+a.Width)
			iy2 := minInt(uy+h, a.Y+a.Height)
			if ix2-ix1 >= 100 && iy2-iy1 >= 80 {
				cx, cy, cw, ch := clampRectToDisplayWorkArea(ux, uy, w, h, a)
				return mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch}, a
			}
		}
	}
	if w > wa.Width-48 {
		w = maxInt(480, wa.Width-48)
	}
	if h > wa.Height-48 {
		h = maxInt(420, wa.Height-48)
	}
	x := wa.X + (wa.Width-w)/2
	y := wa.Y + (wa.Height-h)/2
	x, y, w, h = clampRectToDisplayWorkArea(x, y, w, h, wa)
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}, wa
}

// computeCreateBounds restores user-positioned/resized New Task window geometry across opens and restarts,
// or centers a generous resizable New Task window on the active monitor work area when unset or off-screen.
func (c *Controller) computeCreateBounds() (mygo.Rectangle, mygo.Rectangle) {
	var ref mygo.Rectangle
	if ww := c.widgetWin.Load(); ww != nil && !ww.IsDestroyed() {
		ref = ww.Bounds()
	}
	wa := findWidgetDisplayWorkArea(ref)
	c.widgetMu.Lock()
	ux, uy := c.widgetCreateUserX, c.widgetCreateUserY
	uw, uh := c.widgetCreateUserW, c.widgetCreateUserH
	hasPos := c.widgetCreateHasPos
	c.widgetMu.Unlock()

	var displays []mygo.Display
	if hasPos {
		displays = mygo.Screen.Displays()
	}
	return computeCreateBoundsAgainstDisplays(wa, ux, uy, uw, uh, hasPos, displays)
}

func (c *Controller) ensureWidgetCreateWindowMain(bounds mygo.Rectangle) *mygo.Window {
	if existing := c.widgetCreateWin.Load(); existing != nil && !existing.IsDestroyed() {
		return existing
	}
	if c.quitting.Load() {
		return nil
	}
	wc, err := createWindowSafe(mygo.WindowOptions{
		Title:             "星舵新建任务",
		X:                 bounds.X,
		Y:                 bounds.Y,
		Width:             bounds.Width,
		Height:            bounds.Height,
		MinWidth:          480,
		MinHeight:         420,
		Frameless:         true,
		Transparent:       true,
		DisableShadow:     true,
		SkipTaskbar:       true,
		DisableMinimize:   true,
		DisableMaximize:   false,
		DisableFullScreen: true,
		AlwaysOnTop:       true,
		Hidden:            true,
		Page: mygo.PageOptions{
			PreloadScript: bridgeScript,
			DevTools:      mygo.DevToolsDisabled,
		},
	})
	if err != nil {
		log.Printf("StarHelm desktop widget create window: %v", err)
		return nil
	}
	wc.SetSkipTaskbar(true)
	wc.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
		if !isFrontendURL(e.URL) {
			e.PreventDefault()
		}
	})
	wc.Page().SetWindowOpenHandler(func(mygo.WindowOpenRequest) *mygo.WindowOptions { return nil })

	wc.OnClose(func(e *mygo.CloseEvent) {
		if c.quitting.Load() {
			return
		}
		if e != nil {
			e.PreventDefault()
		}
		c.CloseWidgetCreate()
	})

	saveCreateGeometry := func() {
		if c.quitting.Load() || wc.IsDestroyed() {
			return
		}
		c.widgetMu.Lock()
		open := c.widgetCreateOpen
		isMax := c.widgetCreateMax
		if open && !isMax {
			b := wc.Bounds()
			if b.Width >= 480 && b.Height >= 420 {
				c.recordWidgetCreateBoundsLocked(b.X, b.Y, b.Width, b.Height)
				if c.widgetCreateBoundTmr != nil {
					c.widgetCreateBoundTmr.Stop()
				}
				cb := c.onWidgetCreateBounds
				bx, by, bw, bh := b.X, b.Y, b.Width, b.Height
				c.widgetCreateBoundTmr = time.AfterFunc(220*time.Millisecond, func() {
					if c.quitting.Load() || cb == nil {
						return
					}
					cb(bx, by, bw, bh)
				})
			}
		}
		c.widgetMu.Unlock()
	}
	wc.OnMove(saveCreateGeometry)
	wc.OnResize(saveCreateGeometry)

	wc.OnReadyToShow(func() {
		c.widgetMu.Lock()
		c.widgetCreateReady = true
		open := c.widgetCreateOpen
		gen := c.widgetCreateGenLocked()
		c.widgetMu.Unlock()
		if open && !wc.IsDestroyed() {
			mygo.RunOnMain(func() {
				if wc.IsDestroyed() {
					return
				}
				c.widgetMu.Lock()
				stillOpen := c.widgetCreateOpen && c.widgetCreateGenLocked() == gen
				cfgSnap := c.widgetCfg
				payload := c.widgetCreatePayload
				if stillOpen {
					c.widgetCreatePayload = nil
				}
				c.widgetMu.Unlock()
				if !stillOpen {
					return
				}
				wc.Show()
				wc.Focus()
				applyWidgetNativeStyle(wc, "topmost")
				_ = appEvent.Emit(wc, AppEventPayload{Event: "widget:config", Payload: cfgSnap})
				_ = appEvent.Emit(wc, AppEventPayload{Event: "widget:create-open", Payload: payload})
			})
		}
	})

	wc.OnClosed(func() {
		if !c.widgetCreateWin.CompareAndSwap(wc, nil) {
			return
		}
		c.widgetCreateTrusted.Store(false)
		c.widgetMu.Lock()
		c.bumpWidgetCreateGenLocked()
		c.widgetCreateOpen = false
		c.widgetCreateReady = false
		c.widgetCreateMax = false
		c.widgetCreatePayload = nil
		c.widgetMu.Unlock()
	})

	c.widgetMu.Lock()
	c.widgetCreateReady = false
	c.widgetMu.Unlock()
	c.widgetCreateWin.Store(wc)
	c.widgetCreateTrusted.Store(true)
	if err := wc.Page().LoadURL(widgetCreateFrontendURL); err != nil {
		c.widgetCreateWin.CompareAndSwap(wc, nil)
		c.widgetCreateTrusted.Store(false)
		wc.Destroy()
		log.Printf("StarHelm desktop widget create window load failed: %v", err)
		return nil
	}
	return wc
}

// OpenWidgetCreate opens the centered, freely resizable native New Task window.
func (c *Controller) OpenWidgetCreate(payload map[string]any) {
	if c == nil || c.quitting.Load() {
		return
	}
	if payload == nil {
		payload = map[string]any{}
	}
	gen, wasOpen := c.beginWidgetCreateOpen(payload)
	mygo.RunOnMain(func() {
		stillValid, _, _, _ := c.canCommitWidgetCreateOpen(gen)
		if !stillValid {
			return
		}
		bounds, _ := c.computeCreateBounds()
		c.widgetMu.Lock()
		if !c.widgetCreateOpen || c.widgetCreateGenLocked() != gen {
			c.widgetMu.Unlock()
			return
		}
		c.widgetCreateRestore = bounds
		c.widgetMu.Unlock()

		wc := c.ensureWidgetCreateWindowMain(bounds)
		if wc == nil || wc.IsDestroyed() {
			c.rollbackWidgetCreateOpen(gen)
			return
		}
		c.commitWidgetCreateOpen(gen, func() {
			wc.Hide()
		}, func(ready bool, cfgSnap WidgetOptions) {
			if !wasOpen {
				wc.SetBounds(bounds)
			}
			if ready || wasOpen {
				c.widgetMu.Lock()
				if !c.widgetCreateOpen || c.widgetCreateGenLocked() != gen {
					shouldHide := !c.widgetCreateOpen
					c.widgetMu.Unlock()
					if shouldHide {
						wc.Hide()
					}
					return
				}
				cfgSnap = c.widgetCfg
				c.widgetCreatePayload = nil
				c.widgetMu.Unlock()
				wc.Show()
				wc.Focus()
				applyWidgetNativeStyle(wc, "topmost")
				_ = appEvent.Emit(wc, AppEventPayload{Event: "widget:config", Payload: cfgSnap})
				_ = appEvent.Emit(wc, AppEventPayload{Event: "widget:create-open", Payload: payload})
			}
		})
	})
}

// CloseWidgetCreate hides the New Task window cleanly (kept pre-warmed for instant reopen).
func (c *Controller) CloseWidgetCreate() {
	if c == nil {
		return
	}
	closeGen, wasOpen, wasMax := c.beginWidgetCreateClose()
	mygo.RunOnMain(func() {
		c.commitWidgetCreateClose(closeGen, func() {
			if wc := c.widgetCreateWin.Load(); wc != nil && !wc.IsDestroyed() {
				if wasOpen && !wasMax {
					b := wc.Bounds()
					if b.Width >= 480 && b.Height >= 420 {
						c.widgetMu.Lock()
						c.recordWidgetCreateBoundsLocked(b.X, b.Y, b.Width, b.Height)
						if c.widgetCreateBoundTmr != nil {
							c.widgetCreateBoundTmr.Stop()
							c.widgetCreateBoundTmr = nil
						}
						cb := c.onWidgetCreateBounds
						c.widgetMu.Unlock()
						if cb != nil {
							go cb(b.X, b.Y, b.Width, b.Height)
						}
					}
				}
				wc.Hide()
			}
		})
	})
}

func clampCreateRestoreBoundsAgainstDisplays(restore, fallbackWA mygo.Rectangle, displays []mygo.Display) mygo.Rectangle {
	hasPos := restore.Width >= 480 && restore.Height >= 420
	rect, _ := computeCreateBoundsAgainstDisplays(fallbackWA, restore.X, restore.Y, restore.Width, restore.Height, hasPos, displays)
	return rect
}

// ToggleWidgetCreateMaximize switches the centered New Task window between generous 88% screen size and restored bounds.
func (c *Controller) ToggleWidgetCreateMaximize() bool {
	if c == nil || c.quitting.Load() {
		return false
	}
	done := make(chan bool, 1)
	mygo.RunOnMain(func() {
		wc := c.widgetCreateWin.Load()
		if wc == nil || wc.IsDestroyed() {
			done <- false
			return
		}
		c.widgetMu.Lock()
		isMax := c.widgetCreateMax
		restore := c.widgetCreateRestore
		c.widgetMu.Unlock()
		if !isMax {
			cur := wc.Bounds()
			wa := findWidgetDisplayWorkArea(cur)
			maxRect := mygo.Rectangle{
				X:      wa.X + int(float64(wa.Width)*0.06),
				Y:      wa.Y + int(float64(wa.Height)*0.06),
				Width:  maxInt(640, int(float64(wa.Width)*0.88)),
				Height: maxInt(520, int(float64(wa.Height)*0.88)),
			}
			c.widgetMu.Lock()
			c.widgetCreateRestore = cur
			c.widgetCreateMax = true
			c.widgetMu.Unlock()
			wc.SetBounds(maxRect)
			done <- true
		} else {
			if restore.Width < 480 || restore.Height < 420 {
				restore, _ = c.computeCreateBounds()
			} else {
				wa := findWidgetDisplayWorkArea(wc.Bounds())
				restore = clampCreateRestoreBoundsAgainstDisplays(restore, wa, mygo.Screen.Displays())
			}
			c.widgetMu.Lock()
			c.widgetCreateMax = false
			c.widgetCreateRestore = restore
			c.widgetMu.Unlock()
			wc.SetBounds(restore)
			done <- false
		}
	})
	select {
	case v := <-done:
		return v
	case <-time.After(3 * time.Second):
		return false
	}
}

func computeLightboxBoundsForWorkArea(wa mygo.Rectangle) mygo.Rectangle {
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	}
	w := minInt(1520, maxInt(880, int(float64(wa.Width)*0.86)))
	h := minInt(1020, maxInt(600, int(float64(wa.Height)*0.86)))
	if w > wa.Width-24 {
		w = maxInt(640, wa.Width-24)
	}
	if h > wa.Height-24 {
		h = maxInt(480, wa.Height-24)
	}
	w = minInt(w, wa.Width)
	h = minInt(h, wa.Height)
	x := wa.X + (wa.Width-w)/2
	y := wa.Y + (wa.Height-h)/2
	x, y, w, h = clampRectToDisplayWorkArea(x, y, w, h, wa)
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
}

func clampLightboxRestoreBoundsAgainstDisplays(restore, fallbackWA mygo.Rectangle, displays []mygo.Display) mygo.Rectangle {
	if restore.Width < 640 || restore.Height < 440 {
		return computeLightboxBoundsForWorkArea(fallbackWA)
	}
	for _, d := range displays {
		a := d.WorkArea
		if a.Width <= 0 || a.Height <= 0 {
			a = d.Bounds
		}
		ix1 := maxInt(restore.X, a.X)
		iy1 := maxInt(restore.Y, a.Y)
		ix2 := minInt(restore.X+restore.Width, a.X+a.Width)
		iy2 := minInt(restore.Y+restore.Height, a.Y+a.Height)
		if ix2-ix1 >= 100 && iy2-iy1 >= 80 {
			cx, cy, cw, ch := clampRectToDisplayWorkArea(restore.X, restore.Y, restore.Width, restore.Height, a)
			return mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch}
		}
	}
	return computeLightboxBoundsForWorkArea(fallbackWA)
}

// computeLightboxBounds centers a generous full-size image viewer (86% of active monitor work area).
// Must be called on the main thread.
func (c *Controller) computeLightboxBounds() (mygo.Rectangle, mygo.Rectangle) {
	var ref mygo.Rectangle
	if wd := c.widgetDetailWin.Load(); wd != nil && !wd.IsDestroyed() {
		ref = wd.Bounds()
	} else if ww := c.widgetWin.Load(); ww != nil && !ww.IsDestroyed() {
		ref = ww.Bounds()
	}
	wa := findWidgetDisplayWorkArea(ref)
	return computeLightboxBoundsForWorkArea(wa), wa
}

func (c *Controller) ensureWidgetLightboxWindowMain(bounds mygo.Rectangle) *mygo.Window {
	if existing := c.widgetLightboxWin.Load(); existing != nil && !existing.IsDestroyed() {
		return existing
	}
	if c.quitting.Load() {
		return nil
	}
	wl, err := createWindowSafe(mygo.WindowOptions{
		Title:             "星舵图片预览",
		X:                 bounds.X,
		Y:                 bounds.Y,
		Width:             bounds.Width,
		Height:            bounds.Height,
		MinWidth:          640,
		MinHeight:         440,
		Frameless:         true,
		Transparent:       true,
		DisableShadow:     true,
		SkipTaskbar:       true,
		DisableMinimize:   true,
		DisableMaximize:   false,
		DisableFullScreen: true,
		AlwaysOnTop:       true,
		Hidden:            true,
		Page: mygo.PageOptions{
			PreloadScript: bridgeScript,
			DevTools:      mygo.DevToolsDisabled,
		},
	})
	if err != nil {
		log.Printf("StarHelm desktop widget lightbox window: %v", err)
		return nil
	}
	wl.SetSkipTaskbar(true)
	wl.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
		if !isFrontendURL(e.URL) {
			e.PreventDefault()
		}
	})
	wl.Page().SetWindowOpenHandler(func(mygo.WindowOpenRequest) *mygo.WindowOptions { return nil })

	wl.OnClose(func(e *mygo.CloseEvent) {
		if c.quitting.Load() {
			return
		}
		if e != nil {
			e.PreventDefault()
		}
		c.CloseWidgetLightbox()
	})

	wl.OnReadyToShow(func() {
		open, gen := c.markWidgetLightboxReady()
		if open && !wl.IsDestroyed() {
			mygo.RunOnMain(func() {
				if wl.IsDestroyed() || c.quitting.Load() {
					return
				}
				payload, _ := c.consumeWidgetLightboxPayload(gen)
				if payload == nil {
					return
				}
				wl.Show()
				wl.Focus()
				applyWidgetNativeStyle(wl, "topmost")
				_ = appEvent.Emit(wl, AppEventPayload{Event: "widget:lightbox-open", Payload: payload})
			})
		}
	})

	wl.OnClosed(func() {
		if !c.widgetLightboxWin.CompareAndSwap(wl, nil) {
			return
		}
		c.widgetLightboxTrusted.Store(false)
		c.widgetMu.Lock()
		c.bumpWidgetLightboxGenLocked()
		c.widgetLightboxOpen = false
		c.widgetLightboxReady = false
		c.widgetLightboxMax = false
		c.widgetLightboxPayload = nil
		c.widgetMu.Unlock()
	})

	c.widgetMu.Lock()
	c.widgetLightboxReady = false
	c.widgetMu.Unlock()
	c.widgetLightboxWin.Store(wl)
	c.widgetLightboxTrusted.Store(true)
	if err := wl.Page().LoadURL(widgetLightboxFrontendURL); err != nil {
		c.widgetLightboxWin.CompareAndSwap(wl, nil)
		c.widgetLightboxTrusted.Store(false)
		wl.Destroy()
		log.Printf("StarHelm desktop widget lightbox load failed: %v", err)
		return nil
	}
	return wl
}

// OpenWidgetLightbox opens a generous centered frameless image viewer window with zoom, rotate, pan, and gallery controls.
func (c *Controller) OpenWidgetLightbox(payload map[string]any) {
	if c == nil || c.quitting.Load() || payload == nil {
		return
	}
	gen, wasOpen := c.beginWidgetLightboxOpen(payload)
	mygo.RunOnMain(func() {
		stillValid, _, _ := c.canCommitWidgetLightboxOpen(gen)
		if !stillValid {
			return
		}
		bounds, _ := c.computeLightboxBounds()
		c.widgetMu.Lock()
		if !c.widgetLightboxOpen || c.widgetLightboxGenLocked() != gen {
			c.widgetMu.Unlock()
			return
		}
		c.widgetLightboxRestore = bounds
		c.widgetMu.Unlock()

		wl := c.ensureWidgetLightboxWindowMain(bounds)
		if wl == nil || wl.IsDestroyed() {
			c.rollbackWidgetLightboxOpen(gen)
			return
		}
		c.commitWidgetLightboxOpen(gen, func() {
			wl.Hide()
		}, func(ready bool) {
			if !wasOpen {
				wl.SetBounds(bounds)
			}
			if ready || wasOpen {
				openPayload, shouldHide := c.consumeWidgetLightboxPayload(gen)
				if openPayload == nil {
					if shouldHide {
						wl.Hide()
					}
					return
				}
				wl.Show()
				wl.Focus()
				applyWidgetNativeStyle(wl, "topmost")
				_ = appEvent.Emit(wl, AppEventPayload{Event: "widget:lightbox-open", Payload: openPayload})
			}
		})
	})
}

// CloseWidgetLightbox hides the full-size image viewer window cleanly (kept pre-warmed for instant reopen).
func (c *Controller) CloseWidgetLightbox() {
	if c == nil {
		return
	}
	closeGen := c.beginWidgetLightboxClose()
	mygo.RunOnMain(func() {
		c.commitWidgetLightboxClose(closeGen, func() {
			if wl := c.widgetLightboxWin.Load(); wl != nil && !wl.IsDestroyed() {
				wl.Hide()
				if c.widgetLightboxTrusted.Load() {
					_ = appEvent.Emit(wl, AppEventPayload{Event: "widget:lightbox-closed", Payload: nil})
				}
			}
		})
	})
}

// ToggleWidgetLightboxMaximize toggles the image viewer between centered 86% size and full monitor work area.
func (c *Controller) ToggleWidgetLightboxMaximize() bool {
	if c == nil || c.quitting.Load() {
		return false
	}
	ch := make(chan bool, 1)
	mygo.RunOnMain(func() {
		wl := c.widgetLightboxWin.Load()
		if wl == nil || wl.IsDestroyed() {
			ch <- false
			return
		}
		c.widgetMu.Lock()
		isMax := c.widgetLightboxMax
		restore := c.widgetLightboxRestore
		c.widgetMu.Unlock()

		if isMax {
			if restore.Width < 640 || restore.Height < 440 {
				restore, _ = c.computeLightboxBounds()
			} else {
				wa := findWidgetDisplayWorkArea(wl.Bounds())
				restore = clampLightboxRestoreBoundsAgainstDisplays(restore, wa, mygo.Screen.Displays())
			}
			wl.SetBounds(restore)
			c.widgetMu.Lock()
			c.widgetLightboxMax = false
			c.widgetLightboxRestore = restore
			c.widgetMu.Unlock()
			ch <- false
		} else {
			cur := wl.Bounds()
			wa := findWidgetDisplayWorkArea(cur)
			c.widgetMu.Lock()
			c.widgetLightboxRestore = cur
			c.widgetLightboxMax = true
			c.widgetMu.Unlock()
			wl.SetBounds(mygo.Rectangle{X: wa.X + 8, Y: wa.Y + 8, Width: maxInt(640, wa.Width-16), Height: maxInt(480, wa.Height-16)})
			ch <- true
		}
	})
	select {
	case v := <-ch:
		return v
	case <-time.After(800 * time.Millisecond):
		return false
	}
}

// computeDispatchBounds returns either the full monitor work area (for seamless cross-window drag overlay)
// or a compact centered rectangle (for click-to-pick mode).
func (c *Controller) computeDispatchBounds(stationCount int, fullWorkArea bool) mygo.Rectangle {
	var ref mygo.Rectangle
	if ww := c.widgetWin.Load(); ww != nil && !ww.IsDestroyed() {
		ref = ww.Bounds()
	}
	wa := findWidgetDisplayWorkArea(ref)
	if fullWorkArea {
		return wa
	}
	if stationCount < 1 {
		stationCount = 3
	}
	cols := stationCount
	if cols > 4 {
		cols = 4
	}
	rows := (stationCount + 3) / 4
	if rows > 2 {
		rows = 2
	}
	w := cols*176 + 56
	if w < 460 {
		w = 460
	}
	if w > 780 {
		w = 780
	}
	if w > wa.Width-48 {
		w = maxInt(420, wa.Width-48)
	}
	h := 148 + rows*106
	if h > wa.Height-64 {
		h = maxInt(240, wa.Height-64)
	}
	x := wa.X + (wa.Width-w)/2
	y := wa.Y + (wa.Height-h)/2
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
}

func (c *Controller) ensureWidgetDispatchWindowMain(bounds mygo.Rectangle) *mygo.Window {
	if existing := c.widgetDispatchWin.Load(); existing != nil && !existing.IsDestroyed() {
		return existing
	}
	if c.quitting.Load() {
		return nil
	}
	wdp, err := createWindowSafe(mygo.WindowOptions{
		Title:             "星舵工位派发",
		X:                 bounds.X,
		Y:                 bounds.Y,
		Width:             bounds.Width,
		Height:            bounds.Height,
		MinWidth:          560,
		MinHeight:         460,
		Frameless:         true,
		Transparent:       true,
		DisableShadow:     true,
		SkipTaskbar:       true,
		DisableMinimize:   true,
		DisableMaximize:   false,
		DisableFullScreen: true,
		AlwaysOnTop:       true,
		Hidden:            true,
		Page: mygo.PageOptions{
			PreloadScript: bridgeScript,
			DevTools:      mygo.DevToolsDisabled,
		},
	})
	if err != nil {
		log.Printf("StarHelm desktop widget dispatch dock window: %v", err)
		return nil
	}
	wdp.SetSkipTaskbar(true)
	c.widgetMu.Lock()
	isPreflight := c.widgetDispatchPreflight
	c.widgetMu.Unlock()
	wdp.SetResizable(isPreflight)
	wdp.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
		if !isFrontendURL(e.URL) {
			e.PreventDefault()
		}
	})
	wdp.Page().SetWindowOpenHandler(func(mygo.WindowOpenRequest) *mygo.WindowOptions { return nil })

	wdp.OnClose(func(e *mygo.CloseEvent) {
		if c.quitting.Load() {
			return
		}
		if e != nil {
			e.PreventDefault()
		}
		c.CloseWidgetDispatch(0)
	})

	saveDispatchGeometry := func() {
		if c.quitting.Load() || wdp.IsDestroyed() {
			return
		}
		c.widgetMu.Lock()
		if c.widgetDispatchOpen && c.widgetDispatchPreflight && !c.widgetDispatchMax && time.Now().After(c.widgetSuppressUntil) {
			b := wdp.Bounds()
			if b.Width >= 560 && b.Height >= 460 {
				c.widgetDispatchUserX = b.X
				c.widgetDispatchUserY = b.Y
				c.widgetDispatchUserW = b.Width
				c.widgetDispatchUserH = b.Height
				c.widgetDispatchHasPos = true
				c.widgetCfg.DispatchX = b.X
				c.widgetCfg.DispatchY = b.Y
				c.widgetCfg.DispatchWidth = b.Width
				c.widgetCfg.DispatchHeight = b.Height
				c.widgetCfg.HasDispatchBounds = true
				if c.widgetDispatchBoundTmr != nil {
					c.widgetDispatchBoundTmr.Stop()
				}
				cb := c.onWidgetDispatchBounds
				bx, by, bw, bh := b.X, b.Y, b.Width, b.Height
				c.widgetDispatchBoundTmr = time.AfterFunc(220*time.Millisecond, func() {
					if c.quitting.Load() || cb == nil {
						return
					}
					cb(bx, by, bw, bh)
				})
			}
		}
		c.widgetMu.Unlock()
	}
	wdp.OnMove(saveDispatchGeometry)
	wdp.OnResize(saveDispatchGeometry)

	// In click-to-pick mode (noActivate=false, preflight=false), clicking outside automatically dismisses the dock.
	// In preflight confirmation mode, keep open on blur so user can copy-paste text from other windows!
	wdp.OnBlur(func() {
		if c.quitting.Load() {
			return
		}
		c.widgetMu.Lock()
		shouldClose := c.widgetDispatchOpen && !c.widgetDispatchNoAct && !c.widgetDispatchPreflight && !c.widgetDispatchDialogOpen.Load()
		c.widgetMu.Unlock()
		if shouldClose {
			c.CloseWidgetDispatch(0)
		}
	})

	wdp.OnReadyToShow(func() {
		c.widgetMu.Lock()
		c.widgetDispatchReady = true
		open := c.widgetDispatchOpen
		gen := c.widgetDispatchGen
		c.widgetMu.Unlock()
		if open && !wdp.IsDestroyed() {
			mygo.RunOnMain(func() {
				if wdp.IsDestroyed() {
					return
				}
				c.widgetMu.Lock()
				stillValid := c.widgetDispatchOpen && c.widgetDispatchGen == gen
				noAct := c.widgetDispatchNoAct
				isPreflight := c.widgetDispatchPreflight
				payload := c.widgetDispatchPayload
				c.widgetDispatchPayload = nil
				cfgSnap := c.widgetCfg
				c.widgetMu.Unlock()
				if !stillValid {
					return
				}
				showWidgetDispatchNative(wdp, noAct)
				rc, ok := getWindowPhysicalRectMain(wdp)
				c.widgetMu.Lock()
				stillSame := c.widgetDispatchOpen && c.widgetDispatchGen == gen
				if stillSame {
					c.widgetDispatchPhysRect = rc
					c.widgetDispatchPhysValid = ok
				}
				c.widgetMu.Unlock()
				if !stillSame {
					return
				}
				_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:config", Payload: cfgSnap})
				evName := "widget:dispatch-open"
				if isPreflight {
					evName = "widget:dispatch-preflight"
				}
				_ = appEvent.Emit(wdp, AppEventPayload{Event: evName, Payload: payload})
			})
		}
	})

	wdp.OnClosed(func() {
		if !c.widgetDispatchWin.CompareAndSwap(wdp, nil) {
			return
		}
		c.widgetDispatchTrusted.Store(false)
		c.widgetDispatchDragGen.Store(0)
		c.widgetMu.Lock()
		c.widgetDispatchGen++
		c.widgetDispatchOpen = false
		c.widgetDispatchOpenFlag.Store(false)
		c.widgetDispatchReady = false
		c.widgetDispatchNoAct = false
		c.widgetDispatchPreflight = false
		c.widgetDispatchMax = false
		c.widgetDispatchTaskIDs = nil
		c.widgetDispatchPayload = nil
		c.widgetDispatchCards = nil
		c.widgetDispatchPhysValid = false
		c.widgetDispatchLastHover = ""
		c.widgetDispatchOnDrop = nil
		if c.widgetDispatchBoundTmr != nil {
			c.widgetDispatchBoundTmr.Stop()
			c.widgetDispatchBoundTmr = nil
		}
		if c.widgetDispatchHideTmr != nil {
			c.widgetDispatchHideTmr.Stop()
			c.widgetDispatchHideTmr = nil
		}
		if c.widgetDispatchStopCh != nil {
			close(c.widgetDispatchStopCh)
			c.widgetDispatchStopCh = nil
		}
		c.widgetMu.Unlock()
	})

	c.widgetMu.Lock()
	c.widgetDispatchReady = false
	c.widgetMu.Unlock()
	c.widgetDispatchWin.Store(wdp)
	c.widgetDispatchTrusted.Store(true)
	if err := wdp.Page().LoadURL(widgetDispatchFrontendURL); err != nil {
		c.widgetDispatchWin.CompareAndSwap(wdp, nil)
		c.widgetDispatchTrusted.Store(false)
		wdp.Destroy()
		log.Printf("StarHelm desktop widget dispatch dock load failed: %v", err)
		return nil
	}
	return wdp
}

// EmitWidgetEvent pushes a real-time event directly to the primary desktop widget window.
func (c *Controller) EmitWidgetEvent(event string, payload any) {
	if c == nil || c.quitting.Load() {
		return
	}
	ww := c.widgetWin.Load()
	if ww == nil || ww.IsDestroyed() || !c.widgetTrusted.Load() {
		return
	}
	_ = appEvent.Emit(ww, AppEventPayload{Event: event, Payload: payload})
}

func (c *Controller) startWidgetDispatchDragTracker(gen uint64, stopCh chan struct{}) {
	ticker := time.NewTicker(16 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			if c.quitting.Load() {
				return
			}
			c.widgetMu.Lock()
			valid := c.widgetDispatchOpen && c.widgetDispatchGen == gen && c.widgetDispatchNoAct
			physOK := c.widgetDispatchPhysValid
			physRc := c.widgetDispatchPhysRect
			cards := c.widgetDispatchCards
			dockBox := c.widgetDispatchDockBox
			c.widgetMu.Unlock()
			if !valid {
				return
			}
			if !isLeftMouseButtonDown() {
				// User physically released left mouse button ANYWHERE on the screen!
				inside, stID, stName, ready := false, "", "", false
				if physOK {
					if inWin, u, v := getCursorNormalizedInRect(physRc); inWin {
						inside, _, stID, stName, ready = hitTestCardsNorm(cards, dockBox, u, v)
					}
				}
				c.widgetMu.Lock()
				if c.widgetDispatchGen != gen || !c.widgetDispatchOpen || c.widgetDispatchOnDrop == nil {
					c.widgetMu.Unlock()
					return
				}
				cb := c.widgetDispatchOnDrop
				c.widgetDispatchOnDrop = nil
				ids := append([]string(nil), c.widgetDispatchTaskIDs...)
				c.widgetMu.Unlock()
				if cb != nil {
					cb(ids, inside, stID, stName, ready)
				}
				return
			}
			if !physOK {
				continue
			}
			inWin, u, v := getCursorNormalizedInRect(physRc)
			_, inDockBox, stID, _, _ := hitTestCardsNorm(cards, dockBox, u, v)
			if !inWin {
				stID = ""
				inDockBox = false
			}
			uQ := int(u * 1000)
			vQ := int(v * 1000)
			hoverKey := stID
			if !inWin {
				hoverKey = "__out__"
			}
			c.widgetMu.Lock()
			moved := c.widgetDispatchOpen && c.widgetDispatchGen == gen &&
				(hoverKey != c.widgetDispatchLastHover || absInt(uQ-c.widgetDispatchLastU) >= 2 || absInt(vQ-c.widgetDispatchLastV) >= 2)
			if moved {
				c.widgetDispatchLastHover = hoverKey
				c.widgetDispatchLastU = uQ
				c.widgetDispatchLastV = vQ
			}
			c.widgetMu.Unlock()
			if moved {
				wdp := c.widgetDispatchWin.Load()
				if wdp != nil && !wdp.IsDestroyed() && c.widgetDispatchTrusted.Load() && c.widgetDispatchOpenFlag.Load() && c.widgetDispatchDragGen.Load() == gen {
					p := map[string]any{
						"inside":    inWin,
						"inDockBox": inDockBox,
						"u":         u,
						"v":         v,
						"stationId": stID,
					}
					_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:dispatch-hover", Payload: p})
				}
			}
		}
	}
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func hitTestCardsNorm(cards []WidgetDispatchCardRect, dockBox WidgetDispatchBox, u, v float64) (hitCard bool, inDockBox bool, stationID string, stationName string, ready bool) {
	if dockBox.U1 > dockBox.U0 && dockBox.V1 > dockBox.V0 {
		inDockBox = u >= dockBox.U0 && u <= dockBox.U1 && v >= dockBox.V0 && v <= dockBox.V1
	}
	const pad = 0.008
	for _, card := range cards {
		if u >= card.U0-pad && u <= card.U1+pad && v >= card.V0-pad && v <= card.V1+pad {
			return true, true, card.StationID, card.StationName, card.Ready
		}
	}
	return false, inDockBox, "", "", false
}

// OpenWidgetDispatch shows the centered floating AI Station Dock without ever showing or focusing the main StarHelm window.
func (c *Controller) OpenWidgetDispatch(seq uint64, payload map[string]any, stationCount int, taskIDs []string, noActivate bool, onDrop func(taskIDs []string, inside bool, stationID, stationName string, ready bool)) {
	if c == nil || c.quitting.Load() {
		return
	}
	if payload == nil {
		payload = map[string]any{}
	}
	c.widgetMu.Lock()
	if seq > 0 && seq < c.widgetDispatchSeq {
		c.widgetMu.Unlock()
		return
	}
	if seq > c.widgetDispatchSeq {
		c.widgetDispatchSeq = seq
	}
	if c.widgetDispatchHideTmr != nil {
		c.widgetDispatchHideTmr.Stop()
		c.widgetDispatchHideTmr = nil
	}
	if c.widgetDispatchStopCh != nil {
		close(c.widgetDispatchStopCh)
		c.widgetDispatchStopCh = nil
	}
	c.widgetDispatchGen++
	gen := c.widgetDispatchGen
	c.widgetDispatchOpen = true
	c.widgetDispatchOpenFlag.Store(true)
	c.widgetDispatchNoAct = noActivate
	c.widgetDispatchPreflight = false
	c.widgetDispatchMax = false
	if noActivate && supportsNativeDispatchTracker() {
		c.widgetDispatchDragGen.Store(gen)
	} else {
		c.widgetDispatchDragGen.Store(0)
	}
	c.widgetDispatchTaskIDs = append([]string(nil), taskIDs...)
	c.widgetDispatchPayload = payload
	c.widgetDispatchCards = nil
	c.widgetDispatchDockBox = WidgetDispatchBox{}
	c.widgetDispatchPhysValid = false
	c.widgetDispatchLastHover = ""
	c.widgetDispatchLastU = -1
	c.widgetDispatchLastV = -1
	c.widgetDispatchOnDrop = onDrop
	var stopCh chan struct{}
	if noActivate && supportsNativeDispatchTracker() {
		stopCh = make(chan struct{})
		c.widgetDispatchStopCh = stopCh
	}
	c.widgetMu.Unlock()

	mygo.RunOnMain(func() {
		stillValid, _, _, _ := c.canCommitWidgetDispatchOpen(gen)
		if !stillValid {
			return
		}
		bounds := c.computeDispatchBounds(stationCount, noActivate)
		wdp := c.ensureWidgetDispatchWindowMain(bounds)
		if wdp == nil || wdp.IsDestroyed() {
			c.widgetMu.Lock()
			if c.widgetDispatchGen == gen {
				c.widgetDispatchOpen = false
				c.widgetDispatchOpenFlag.Store(false)
				c.widgetDispatchDragGen.Store(0)
				c.widgetDispatchNoAct = false
				c.widgetDispatchTaskIDs = nil
				c.widgetDispatchPayload = nil
				if c.widgetDispatchStopCh != nil {
					close(c.widgetDispatchStopCh)
					c.widgetDispatchStopCh = nil
				}
			}
			c.widgetMu.Unlock()
			return
		}
		c.commitWidgetDispatchOpen(gen, func() {
			wdp.Hide()
		}, func(ready bool, latestCfg WidgetOptions) {
			wdp.SetResizable(false)
			wdp.SetBounds(bounds)
			if ready {
				showWidgetDispatchNative(wdp, noActivate)
				rc, ok := getWindowPhysicalRectMain(wdp)
				c.widgetMu.Lock()
				stillSame := c.widgetDispatchOpen && c.widgetDispatchGen == gen
				if stillSame {
					c.widgetDispatchPhysRect = rc
					c.widgetDispatchPhysValid = ok
					c.widgetDispatchPayload = nil
				}
				c.widgetMu.Unlock()
				if !stillSame {
					return
				}
				_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:config", Payload: latestCfg})
				_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:dispatch-open", Payload: payload})
			}
			if stopCh != nil {
				c.widgetMu.Lock()
				canTrack := c.widgetDispatchOpen && c.widgetDispatchGen == gen && c.widgetDispatchStopCh == stopCh
				c.widgetMu.Unlock()
				if canTrack {
					go c.startWidgetDispatchDragTracker(gen, stopCh)
				}
			}
		})
	})
}

// CloseWidgetDispatch hides the centered floating Station Dock cleanly (kept pre-warmed for instant drag-open).
func (c *Controller) CloseWidgetDispatch(seq uint64) {
	if c == nil {
		return
	}
	c.widgetMu.Lock()
	if seq > 0 && (seq < c.widgetDispatchSeq || c.widgetDispatchPreflight) {
		c.widgetMu.Unlock()
		return
	}
	if seq > c.widgetDispatchSeq {
		c.widgetDispatchSeq = seq
	}
	wasPreflight := c.widgetDispatchOpen && c.widgetDispatchPreflight && !c.widgetDispatchMax
	closeGen := c.closeWidgetDispatchLocked()
	c.widgetMu.Unlock()
	c.hideWidgetDispatchOnMain(closeGen, wasPreflight)
}

func (c *Controller) closeWidgetDispatchLocked() uint64 {
	if c.widgetDispatchHideTmr != nil {
		c.widgetDispatchHideTmr.Stop()
		c.widgetDispatchHideTmr = nil
	}
	if c.widgetDispatchStopCh != nil {
		close(c.widgetDispatchStopCh)
		c.widgetDispatchStopCh = nil
	}
	c.widgetDispatchGen++
	closeGen := c.widgetDispatchGen
	c.widgetDispatchOpen = false
	c.widgetDispatchOpenFlag.Store(false)
	c.widgetDispatchDragGen.Store(0)
	c.widgetDispatchNoAct = false
	c.widgetDispatchPreflight = false
	c.widgetDispatchMax = false
	c.widgetDispatchTaskIDs = nil
	c.widgetDispatchPayload = nil
	c.widgetDispatchCards = nil
	c.widgetDispatchDockBox = WidgetDispatchBox{}
	c.widgetDispatchPhysValid = false
	c.widgetDispatchLastHover = ""
	c.widgetDispatchOnDrop = nil
	return closeGen
}

func (c *Controller) hideWidgetDispatchOnMain(closeGen uint64, wasPreflight bool) {
	mygo.RunOnMain(func() {
		if !c.canCommitWidgetDispatchClose(closeGen) {
			return
		}
		if wdp := c.widgetDispatchWin.Load(); wdp != nil && !wdp.IsDestroyed() {
			if c.widgetDispatchDialogOpen.Load() {
				return
			}
			if wasPreflight {
				b := wdp.Bounds()
				if b.Width >= 560 && b.Height >= 460 {
					c.widgetMu.Lock()
					c.widgetDispatchUserX = b.X
					c.widgetDispatchUserY = b.Y
					c.widgetDispatchUserW = b.Width
					c.widgetDispatchUserH = b.Height
					c.widgetDispatchHasPos = true
					c.widgetCfg.DispatchX = b.X
					c.widgetCfg.DispatchY = b.Y
					c.widgetCfg.DispatchWidth = b.Width
					c.widgetCfg.DispatchHeight = b.Height
					c.widgetCfg.HasDispatchBounds = true
					if c.widgetDispatchBoundTmr != nil {
						c.widgetDispatchBoundTmr.Stop()
						c.widgetDispatchBoundTmr = nil
					}
					cb := c.onWidgetDispatchBounds
					c.widgetMu.Unlock()
					if cb != nil {
						go cb(b.X, b.Y, b.Width, b.Height)
					}
				}
			}
			if c.widgetDispatchTrusted.Load() {
				_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:dispatch-closed", Payload: nil})
			}
			wdp.SetIgnoreMouseEvents(false)
			wdp.Hide()
		}
	})
}

// SetWidgetDispatchCards caches the normalized [0..1] station card hit-test rectangles and dock box reported by the Dock UI.
func (c *Controller) SetWidgetDispatchCards(cards []WidgetDispatchCardRect, dockBox WidgetDispatchBox) {
	if c == nil {
		return
	}
	cp := make([]WidgetDispatchCardRect, len(cards))
	copy(cp, cards)
	c.widgetMu.Lock()
	c.widgetDispatchCards = cp
	c.widgetDispatchDockBox = dockBox
	c.widgetMu.Unlock()
}

func (c *Controller) hitTestWidgetDispatchCursor() (inside bool, inDockBox bool, stationID string, stationName string, ready bool) {
	if c == nil {
		return false, false, "", "", false
	}
	c.widgetMu.Lock()
	open := c.widgetDispatchOpen
	physOK := c.widgetDispatchPhysValid
	physRc := c.widgetDispatchPhysRect
	cards := c.widgetDispatchCards
	dockBox := c.widgetDispatchDockBox
	c.widgetMu.Unlock()
	if !open || !physOK {
		return false, false, "", "", false
	}
	inWin, u, v := getCursorNormalizedInRect(physRc)
	if !inWin {
		return false, false, "", "", false
	}
	hitCard, inBox, stID, stName, stReady := hitTestCardsNorm(cards, dockBox, u, v)
	return hitCard, inBox, stID, stName, stReady
}

// UpdateWidgetDispatchHover checks live OS cursor position against cached Station Dock geometry (0 main-thread hops on steady state).
func (c *Controller) UpdateWidgetDispatchHover() (inside bool, inDockBox bool, stationID string, stationName string, ready bool) {
	return c.hitTestWidgetDispatchCursor()
}

// ClaimWidgetDispatchDrop atomically claims a pending drag drop (deduplicated with the native Win32 drag tracker).
func (c *Controller) ClaimWidgetDispatchDrop() (claimed bool, inside bool, stationID string, stationName string, ready bool) {
	if c == nil {
		return false, false, "", "", false
	}
	hitCard, _, stID, stName, stReady := c.hitTestWidgetDispatchCursor()
	c.widgetMu.Lock()
	if !c.widgetDispatchOpen || c.widgetDispatchOnDrop == nil {
		c.widgetMu.Unlock()
		return false, false, "", "", false
	}
	// Claim ownership so the native tracker won't also fire onDrop!
	c.widgetDispatchOnDrop = nil
	if c.widgetDispatchStopCh != nil {
		close(c.widgetDispatchStopCh)
		c.widgetDispatchStopCh = nil
	}
	c.widgetMu.Unlock()
	return true, hitCard, stID, stName, stReady
}

func computeDispatchPreflightBoundsAgainstDisplays(wa mygo.Rectangle, ux, uy, uw, uh int, hasPos bool, displays []mygo.Display) (mygo.Rectangle, mygo.Rectangle) {
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	}
	w := 880
	h := 630
	if uw >= 560 && uw <= 2400 {
		w = uw
	}
	if uh >= 460 && uh <= 1600 {
		h = uh
	}
	if hasPos {
		for _, d := range displays {
			a := d.WorkArea
			if a.Width <= 0 || a.Height <= 0 {
				a = d.Bounds
			}
			ix1 := maxInt(ux, a.X)
			iy1 := maxInt(uy, a.Y)
			ix2 := minInt(ux+w, a.X+a.Width)
			iy2 := minInt(uy+h, a.Y+a.Height)
			if ix2-ix1 >= 100 && iy2-iy1 >= 80 {
				cx, cy, cw, ch := clampRectToDisplayWorkArea(ux, uy, w, h, a)
				return mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch}, a
			}
		}
	}
	if w > wa.Width-40 {
		w = maxInt(560, wa.Width-40)
	}
	if h > wa.Height-40 {
		h = maxInt(460, wa.Height-40)
	}
	x := wa.X + (wa.Width-w)/2
	y := wa.Y + (wa.Height-h)/2
	x, y, w, h = clampRectToDisplayWorkArea(x, y, w, h, wa)
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}, wa
}

// computeDispatchPreflightBounds restores user-positioned/resized Dispatch Preflight window geometry across opens and restarts,
// or centers a generous interactive Dispatch Preflight modal on the active screen when unset or off-screen.
func (c *Controller) computeDispatchPreflightBounds() (mygo.Rectangle, mygo.Rectangle) {
	var ref mygo.Rectangle
	if ww := c.widgetWin.Load(); ww != nil && !ww.IsDestroyed() {
		ref = ww.Bounds()
	}
	wa := findWidgetDisplayWorkArea(ref)
	c.widgetMu.Lock()
	ux, uy := c.widgetDispatchUserX, c.widgetDispatchUserY
	uw, uh := c.widgetDispatchUserW, c.widgetDispatchUserH
	hasPos := c.widgetDispatchHasPos
	c.widgetMu.Unlock()

	var displays []mygo.Display
	if hasPos {
		displays = mygo.Screen.Displays()
	}
	return computeDispatchPreflightBoundsAgainstDisplays(wa, ux, uy, uw, uh, hasPos, displays)
}

// TransitionWidgetDispatchToPreflight switches the centered Floating Station Dock into the interactive
// StarHelm-matched "派发前补充信息" confirmation dialog without ever opening the main StarHelm window!
func (c *Controller) TransitionWidgetDispatchToPreflight(payload map[string]any) {
	if c == nil || c.quitting.Load() {
		return
	}
	if payload == nil {
		payload = map[string]any{}
	}
	c.widgetMu.Lock()
	if c.widgetDispatchHideTmr != nil {
		c.widgetDispatchHideTmr.Stop()
		c.widgetDispatchHideTmr = nil
	}
	if c.widgetDispatchStopCh != nil {
		close(c.widgetDispatchStopCh)
		c.widgetDispatchStopCh = nil
	}
	c.widgetDispatchGen++
	gen := c.widgetDispatchGen
	c.widgetDispatchOpen = true
	c.widgetDispatchOpenFlag.Store(true)
	c.widgetDispatchDragGen.Store(0)
	c.widgetDispatchNoAct = false
	c.widgetDispatchPreflight = true
	c.widgetDispatchMax = false
	c.widgetDispatchTaskIDs = nil
	c.widgetDispatchPayload = payload
	c.widgetDispatchCards = nil
	c.widgetDispatchDockBox = WidgetDispatchBox{}
	c.widgetDispatchPhysValid = false
	c.widgetDispatchLastHover = ""
	c.widgetDispatchOnDrop = nil
	c.widgetMu.Unlock()

	mygo.RunOnMain(func() {
		stillValid, _, _, _ := c.canCommitWidgetDispatchOpen(gen)
		if !stillValid {
			return
		}
		bounds, _ := c.computeDispatchPreflightBounds()
		wdp := c.ensureWidgetDispatchWindowMain(bounds)
		if wdp == nil || wdp.IsDestroyed() {
			c.widgetMu.Lock()
			if c.widgetDispatchGen == gen {
				c.widgetDispatchOpen = false
				c.widgetDispatchOpenFlag.Store(false)
				c.widgetDispatchPreflight = false
				c.widgetDispatchMax = false
				c.widgetDispatchPayload = nil
				c.widgetDispatchTaskIDs = nil
			}
			c.widgetMu.Unlock()
			return
		}
		c.commitWidgetDispatchOpen(gen, func() {
			wdp.Hide()
		}, func(ready bool, latestCfg WidgetOptions) {
			c.widgetMu.Lock()
			if !c.widgetDispatchOpen || c.widgetDispatchGen != gen {
				shouldHide := !c.widgetDispatchOpen
				c.widgetMu.Unlock()
				if shouldHide {
					wdp.Hide()
				}
				return
			}
			c.widgetDispatchRestore = bounds
			c.widgetSuppressUntil = time.Now().Add(220 * time.Millisecond)
			c.widgetMu.Unlock()
			wdp.SetResizable(true)
			wdp.SetBounds(bounds)
			if ready {
				c.widgetMu.Lock()
				stillSame := c.widgetDispatchOpen && c.widgetDispatchGen == gen
				if stillSame {
					c.widgetDispatchPayload = nil
				}
				c.widgetMu.Unlock()
				if !stillSame {
					return
				}
				showWidgetDispatchNative(wdp, false)
				_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:config", Payload: latestCfg})
				_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:dispatch-preflight", Payload: payload})
			}
		})
	})
}

func clampDispatchRestoreBoundsAgainstDisplays(restore, fallbackWA mygo.Rectangle, displays []mygo.Display) mygo.Rectangle {
	hasPos := restore.Width >= 560 && restore.Height >= 460
	rect, _ := computeDispatchPreflightBoundsAgainstDisplays(fallbackWA, restore.X, restore.Y, restore.Width, restore.Height, hasPos, displays)
	return rect
}

// ToggleWidgetDispatchMaximize switches the Dispatch Preflight window between generous 88% screen size and restored bounds.
func (c *Controller) ToggleWidgetDispatchMaximize() bool {
	if c == nil || c.quitting.Load() {
		return false
	}
	done := make(chan bool, 1)
	mygo.RunOnMain(func() {
		wdp := c.widgetDispatchWin.Load()
		if wdp == nil || wdp.IsDestroyed() {
			done <- false
			return
		}
		c.widgetMu.Lock()
		if !c.widgetDispatchOpen || !c.widgetDispatchPreflight {
			c.widgetMu.Unlock()
			done <- false
			return
		}
		isMax := c.widgetDispatchMax
		restore := c.widgetDispatchRestore
		c.widgetMu.Unlock()
		if !isMax {
			cur := wdp.Bounds()
			wa := findWidgetDisplayWorkArea(cur)
			maxRect := mygo.Rectangle{
				X:      wa.X + int(float64(wa.Width)*0.06),
				Y:      wa.Y + int(float64(wa.Height)*0.06),
				Width:  maxInt(640, int(float64(wa.Width)*0.88)),
				Height: maxInt(520, int(float64(wa.Height)*0.88)),
			}
			c.widgetMu.Lock()
			c.widgetDispatchRestore = cur
			c.widgetDispatchMax = true
			c.widgetSuppressUntil = time.Now().Add(220 * time.Millisecond)
			c.widgetMu.Unlock()
			wdp.SetBounds(maxRect)
			done <- true
		} else {
			if restore.Width < 560 || restore.Height < 460 {
				restore, _ = c.computeDispatchPreflightBounds()
			} else {
				wa := findWidgetDisplayWorkArea(wdp.Bounds())
				restore = clampDispatchRestoreBoundsAgainstDisplays(restore, wa, mygo.Screen.Displays())
			}
			c.widgetMu.Lock()
			c.widgetDispatchMax = false
			c.widgetDispatchRestore = restore
			c.widgetSuppressUntil = time.Now().Add(220 * time.Millisecond)
			c.widgetMu.Unlock()
			wdp.SetBounds(restore)
			done <- false
		}
	})
	select {
	case v := <-done:
		return v
	case <-time.After(3 * time.Second):
		return false
	}
}

// FlashWidgetDispatchResultAndClose displays a crisp dispatch confirmation pulse inside the Dock, then hides it cleanly (generation-guarded!).
func (c *Controller) FlashWidgetDispatchResultAndClose(payload map[string]any, delay time.Duration) {
	if c == nil {
		return
	}
	if delay <= 0 {
		c.CloseWidgetDispatch(0)
		return
	}
	c.widgetMu.Lock()
	gen := c.widgetDispatchGen
	if c.widgetDispatchStopCh != nil {
		close(c.widgetDispatchStopCh)
		c.widgetDispatchStopCh = nil
	}
	c.widgetDispatchOnDrop = nil
	if c.widgetDispatchHideTmr != nil {
		c.widgetDispatchHideTmr.Stop()
	}
	c.widgetDispatchHideTmr = time.AfterFunc(delay, func() {
		c.widgetMu.Lock()
		if c.widgetDispatchGen != gen {
			c.widgetMu.Unlock()
			return
		}
		wasPreflight := c.widgetDispatchOpen && c.widgetDispatchPreflight && !c.widgetDispatchMax
		closeGen := c.closeWidgetDispatchLocked()
		c.widgetMu.Unlock()
		c.hideWidgetDispatchOnMain(closeGen, wasPreflight)
	})
	c.widgetMu.Unlock()

	wdp := c.widgetDispatchWin.Load()
	if wdp != nil && !wdp.IsDestroyed() && c.widgetDispatchTrusted.Load() {
		mygo.RunOnMain(func() {
			c.widgetMu.Lock()
			sameGen := c.widgetDispatchGen == gen && c.widgetDispatchOpen
			c.widgetMu.Unlock()
			if sameGen && !wdp.IsDestroyed() {
				_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:dispatch-result", Payload: payload})
			}
		})
	}
}

// syncDetailDockMain keeps the companion detail window neatly docked beside widgetWin when widgetWin moves or resizes,
// while strictly preserving widgetDetailWin's own independent width!
// Must be called on the main thread.
func (c *Controller) syncDetailDockMain(mainRect mygo.Rectangle) {
	c.widgetMu.Lock()
	open := c.widgetDetailOpen
	side := c.widgetDetailSide
	detailW := c.widgetDetailW
	c.widgetMu.Unlock()
	if !open {
		return
	}
	wd := c.widgetDetailWin.Load()
	if wd == nil || wd.IsDestroyed() {
		return
	}
	curWd := wd.Bounds()
	if curWd.Width >= 280 {
		detailW = curWd.Width
	}
	wa := findWidgetDisplayWorkArea(mainRect)
	target, _ := computeSyncedDetailDockBoundsInWorkArea(mainRect, wa, detailW, side)
	if target != curWd {
		c.widgetMu.Lock()
		c.widgetSuppressUntil = time.Now().Add(200 * time.Millisecond)
		c.widgetMu.Unlock()
		wd.SetBounds(target)
	}
}

// SetWidgetLayout now ONLY handles temporary modal enlargement (e.g., clicking ⤢ in the Create Task Modal).
// Switching List <-> Calendar or opening Task Detail NEVER jerks/resizes widgetWin!
func (c *Controller) SetWidgetLayout(mode string, drawerOpen bool, drawerW int, modalExpanded bool) (string, int) {
	if c == nil || c.quitting.Load() {
		return "right", clampDetailWidthDIP(drawerW)
	}

	resCh := make(chan struct {
		side string
		w    int
	}, 1)
	mygo.RunOnMain(func() {
		ww := c.widgetWin.Load()
		if ww == nil || ww.IsDestroyed() {
			resCh <- struct {
				side string
				w    int
			}{"right", clampDetailWidthDIP(drawerW)}
			return
		}
		cur := ww.Bounds()

		c.widgetMu.Lock()
		base := cur
		if c.widgetModalExtraW > 0 {
			base.Width -= c.widgetModalExtraW
			if c.widgetModalSide == "left" {
				base.X += c.widgetModalExtraW
			}
		}
		if c.widgetModalExtraH > 0 {
			base.Height -= c.widgetModalExtraH
		}
		if base.Width < 300 {
			base.Width = 380
		}
		if base.Height < 320 {
			base.Height = 620
		}

		wa := findWidgetDisplayWorkArea(base)
		target := base
		modalExtraW := 0
		modalExtraH := 0
		modalSide := "right"
		if modalExpanded {
			const modalMinW = 720
			const modalMinH = 640
			if target.Width < modalMinW {
				modalExtraW = minInt(modalMinW-target.Width, maxInt(0, wa.Width-target.Width-20))
				rightAvail := (wa.X + wa.Width) - (target.X + target.Width)
				leftAvail := target.X - wa.X
				if rightAvail >= modalExtraW+8 || rightAvail >= leftAvail {
					modalSide = "right"
					target.Width += modalExtraW
				} else {
					modalSide = "left"
					target.X = maxInt(wa.X+8, target.X-modalExtraW)
					target.Width += modalExtraW
				}
			}
			if target.Height < modalMinH {
				modalExtraH = minInt(modalMinH-target.Height, maxInt(0, wa.Height-target.Height-20))
				target.Height += modalExtraH
				if target.Y+target.Height > wa.Y+wa.Height-8 {
					target.Y = maxInt(wa.Y+8, wa.Y+wa.Height-8-target.Height)
				}
			}
		}

		c.widgetModalExpanded = modalExpanded
		c.widgetModalExtraW = modalExtraW
		c.widgetModalExtraH = modalExtraH
		c.widgetModalSide = modalSide
		c.widgetSuppressUntil = time.Now().Add(600 * time.Millisecond)
		sideOut := c.widgetDetailSide
		if sideOut == "" {
			sideOut = "right"
		}
		dwOut := c.widgetDetailW
		if dwOut < 300 {
			dwOut = clampDetailWidthDIP(drawerW)
		}
		c.widgetMu.Unlock()

		if target != cur {
			ww.SetBounds(target)
		}
		resCh <- struct {
			side string
			w    int
		}{sideOut, dwOut}
	})

	select {
	case r := <-resCh:
		return r.side, r.w
	case <-time.After(1200 * time.Millisecond):
		return "right", clampDetailWidthDIP(drawerW)
	}
}

// IsWidgetOpen reports whether the desktop sticky widget window is currently open.
func (c *Controller) IsWidgetOpen() bool {
	if c == nil {
		return false
	}
	w := c.widgetWin.Load()
	return w != nil && !w.IsDestroyed()
}

// OpenWidget creates (or updates and shows) the frameless translucent desktop sticky widget
// and pre-warms its independent companion detail window so clicking any task opens with zero jitter.
func (c *Controller) OpenWidget(opts WidgetOptions) {
	if c == nil || c.quitting.Load() {
		return
	}
	opts.PinMode = normalizeWidgetPinMode(opts.PinMode)
	if opts.Width < 300 {
		opts.Width = 380
	}
	if opts.Height < 320 {
		opts.Height = 620
	}
	if opts.Opacity < 55 || opts.Opacity > 100 {
		opts.Opacity = 90
	}
	opts.DrawerWidth = clampDetailWidthDIP(opts.DrawerWidth)

	c.widgetMu.Lock()
	c.widgetCfg = opts
	c.widgetDetailW = opts.DrawerWidth
	if opts.CreateWidth >= 480 {
		c.widgetCreateUserW = opts.CreateWidth
	}
	if opts.CreateHeight >= 420 {
		c.widgetCreateUserH = opts.CreateHeight
	}
	if opts.HasCreateBounds {
		c.widgetCreateUserX = opts.CreateX
		c.widgetCreateUserY = opts.CreateY
		c.widgetCreateHasPos = true
	}
	if opts.DispatchWidth >= 560 {
		c.widgetDispatchUserW = opts.DispatchWidth
	}
	if opts.DispatchHeight >= 460 {
		c.widgetDispatchUserH = opts.DispatchHeight
	}
	if opts.HasDispatchBounds {
		c.widgetDispatchUserX = opts.DispatchX
		c.widgetDispatchUserY = opts.DispatchY
		c.widgetDispatchHasPos = true
	}
	c.widgetSuppressUntil = time.Now().Add(700 * time.Millisecond)
	c.widgetMu.Unlock()

	mygo.RunOnMain(func() {
		if c.quitting.Load() {
			return
		}
		if existing := c.widgetWin.Load(); existing != nil && !existing.IsDestroyed() {
			existing.SetResizable(!opts.Locked)
			existing.SetMovable(!opts.Locked)
			if opts.HasBounds {
				cx, cy, cw, ch := clampWidgetBoundsDIP(opts.X, opts.Y, opts.Width, opts.Height, true)
				c.widgetMu.Lock()
				c.widgetSuppressUntil = time.Now().Add(450 * time.Millisecond)
				c.widgetMu.Unlock()
				existing.SetBounds(mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch})
			}
			existing.ShowInactive()
			applyWidgetNativeStyle(existing, opts.PinMode)
			if opts.HasBounds {
				cx, cy, cw, ch := clampWidgetBoundsDIP(opts.X, opts.Y, opts.Width, opts.Height, true)
				existing.SetBounds(mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch})
			}
			_ = appEvent.Emit(existing, AppEventPayload{Event: "widget:config", Payload: opts})
			return
		}

		c.widgetMu.Lock()
		c.widgetDispatchSeq = 0
		c.widgetSuppressUntil = time.Now().Add(900 * time.Millisecond)
		c.widgetMu.Unlock()
		x, y, w, h := clampWidgetBoundsDIP(opts.X, opts.Y, opts.Width, opts.Height, opts.HasBounds)
		winOpts := mygo.WindowOptions{
			Title:             "星舵桌面待办",
			X:                 x,
			Y:                 y,
			Width:             w,
			Height:            h,
			MinWidth:          300,
			MinHeight:         320,
			MaxWidth:          2400,
			MaxHeight:         1800,
			Frameless:         true,
			Transparent:       true,
			DisableShadow:     true,
			SkipTaskbar:       true,
			DisableMinimize:   true,
			DisableMaximize:   true,
			DisableFullScreen: true,
			DisableMove:       opts.Locked,
			DisableResize:     opts.Locked,
			AlwaysOnTop:       opts.PinMode == "topmost",
			Hidden:            true,
			Page: mygo.PageOptions{
				PreloadScript: bridgeScript,
				DevTools:      mygo.DevToolsDisabled,
			},
		}

		win, err := createWindowSafe(winOpts)
		if err != nil {
			log.Printf("StarHelm desktop widget: %v", err)
			return
		}
		win.SetSkipTaskbar(true)
		win.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
			if !isFrontendURL(e.URL) {
				e.PreventDefault()
			}
		})
		win.Page().SetWindowOpenHandler(func(mygo.WindowOpenRequest) *mygo.WindowOptions { return nil })

		win.OnClose(func(e *mygo.CloseEvent) {
			if c.quitting.Load() {
				return
			}
			c.widgetMu.Lock()
			locked := c.widgetCfg.Locked
			c.widgetMu.Unlock()
			if locked && e != nil {
				e.PreventDefault()
			}
		})

		scheduleBoundsSave := func() {
			if c.quitting.Load() || win.IsDestroyed() {
				return
			}
			// Immediately keep companion detail window docked cleanly beside main widget (without altering detail width!)
			curB := win.Bounds()
			c.syncDetailDockMain(curB)

			c.widgetMu.Lock()
			if time.Now().Before(c.widgetSuppressUntil) {
				c.widgetMu.Unlock()
				return
			}
			// Update in-memory live bounds immediately so any concurrent config update (mode/view/opacity/lock)
			// never snaps the window back to stale SQLite bounds before the debounce timer fires!
			liveB := curB
			if c.widgetModalExtraW > 0 {
				liveB.Width -= c.widgetModalExtraW
				if c.widgetModalSide == "left" {
					liveB.X += c.widgetModalExtraW
				}
			}
			if c.widgetModalExtraH > 0 {
				liveB.Height -= c.widgetModalExtraH
			}
			if liveB.Width >= 280 && liveB.Height >= 280 {
				c.widgetCfg.X = liveB.X
				c.widgetCfg.Y = liveB.Y
				c.widgetCfg.Width = liveB.Width
				c.widgetCfg.Height = liveB.Height
				c.widgetCfg.HasBounds = true
			}
			if c.widgetBoundTmr != nil {
				c.widgetBoundTmr.Stop()
			}
			cb := c.onWidgetBounds
			c.widgetBoundTmr = time.AfterFunc(220*time.Millisecond, func() {
				if c.quitting.Load() || cb == nil {
					return
				}
				mygo.RunOnMain(func() {
					ww := c.widgetWin.Load()
					if ww == nil || ww != win || ww.IsDestroyed() {
						return
					}
					c.widgetMu.Lock()
					if time.Now().Before(c.widgetSuppressUntil) {
						c.widgetMu.Unlock()
						return
					}
					modalExtraW := c.widgetModalExtraW
					modalExtraH := c.widgetModalExtraH
					modalSide := c.widgetModalSide
					c.widgetMu.Unlock()

					b := ww.Bounds()
					if modalExtraW > 0 {
						b.Width -= modalExtraW
						if modalSide == "left" {
							b.X += modalExtraW
						}
					}
					if modalExtraH > 0 {
						b.Height -= modalExtraH
					}
					if b.Width >= 280 && b.Height >= 280 {
						c.widgetMu.Lock()
						c.widgetCfg.X = b.X
						c.widgetCfg.Y = b.Y
						c.widgetCfg.Width = b.Width
						c.widgetCfg.Height = b.Height
						c.widgetCfg.HasBounds = true
						c.widgetMu.Unlock()
						go cb(b.X, b.Y, b.Width, b.Height)
					}
				})
			})
			c.widgetMu.Unlock()
		}
		win.OnMove(scheduleBoundsSave)
		win.OnResize(scheduleBoundsSave)
		win.OnClosed(func() {
			if !c.widgetWin.CompareAndSwap(win, nil) {
				return
			}
			c.widgetTrusted.Store(false)
			c.widgetDetailTrusted.Store(false)
			c.widgetCreateTrusted.Store(false)
			c.widgetLightboxTrusted.Store(false)
			c.widgetDispatchTrusted.Store(false)
			if wdp := c.widgetDispatchWin.Swap(nil); wdp != nil && !wdp.IsDestroyed() {
				wdp.Destroy()
			}
			if wl := c.widgetLightboxWin.Swap(nil); wl != nil && !wl.IsDestroyed() {
				wl.Destroy()
			}
			if wc := c.widgetCreateWin.Swap(nil); wc != nil && !wc.IsDestroyed() {
				wc.Destroy()
			}
			if wd := c.widgetDetailWin.Swap(nil); wd != nil && !wd.IsDestroyed() {
				wd.Destroy()
			}
			c.widgetMu.Lock()
			c.widgetDispatchGen++
			c.widgetDispatchOpen = false
			c.widgetDispatchOpenFlag.Store(false)
			c.widgetDispatchDragGen.Store(0)
			c.widgetDispatchReady = false
			c.widgetDispatchNoAct = false
			c.widgetDispatchPreflight = false
			c.widgetDispatchSeq = 0
			c.widgetDispatchTaskIDs = nil
			c.widgetDispatchPayload = nil
			c.widgetDispatchCards = nil
			c.widgetDispatchPhysValid = false
			c.widgetDispatchOnDrop = nil
			if c.widgetDispatchHideTmr != nil {
				c.widgetDispatchHideTmr.Stop()
				c.widgetDispatchHideTmr = nil
			}
			if c.widgetDispatchStopCh != nil {
				close(c.widgetDispatchStopCh)
				c.widgetDispatchStopCh = nil
			}
			c.bumpWidgetCreateGenLocked()
			c.widgetCreateOpen = false
			c.widgetCreateReady = false
			c.widgetCreateMax = false
			c.widgetCreatePayload = nil
			c.bumpWidgetLightboxGenLocked()
			c.widgetLightboxOpen = false
			c.widgetLightboxReady = false
			c.widgetLightboxMax = false
			c.widgetLightboxPayload = nil
			c.bumpWidgetDetailGenLocked()
			c.widgetDetailOpen = false
			c.widgetDetailOpenFlag.Store(false)
			c.widgetDetailReady = false
			c.widgetDetailTaskID = ""
			c.widgetModalExpanded = false
			c.widgetModalExtraW = 0
			c.widgetModalExtraH = 0
			c.widgetModalSide = ""
			if c.widgetBoundTmr != nil {
				c.widgetBoundTmr.Stop()
				c.widgetBoundTmr = nil
			}
			if c.widgetDetailBoundTmr != nil {
				c.widgetDetailBoundTmr.Stop()
				c.widgetDetailBoundTmr = nil
			}
			if c.widgetCreateBoundTmr != nil {
				c.widgetCreateBoundTmr.Stop()
				c.widgetCreateBoundTmr = nil
			}
			if c.widgetDispatchBoundTmr != nil {
				c.widgetDispatchBoundTmr.Stop()
				c.widgetDispatchBoundTmr = nil
			}
			if c.widgetDetailTmr != nil {
				c.widgetDetailTmr.Stop()
				c.widgetDetailTmr = nil
			}
			cb := c.onWidgetClosed
			c.widgetMu.Unlock()
			if !c.quitting.Load() && cb != nil {
				go cb()
			}
		})

		var showOnce sync.Once
		var fallbackPtr atomic.Pointer[time.Timer]
		showWidget := func() {
			showOnce.Do(func() {
				if t := fallbackPtr.Swap(nil); t != nil {
					t.Stop()
				}
				if c.quitting.Load() {
					return
				}
				mygo.RunOnMain(func() {
					ww := c.widgetWin.Load()
					if ww == nil || ww != win || ww.IsDestroyed() {
						return
					}
					c.widgetMu.Lock()
					cur := c.widgetCfg
					c.widgetSuppressUntil = time.Now().Add(450 * time.Millisecond)
					c.widgetMu.Unlock()
					ww.ShowInactive()
					applyWidgetNativeStyle(ww, cur.PinMode)
					// Re-apply saved bounds after WS_CAPTION removal + SWP_FRAMECHANGED so neither
					// DWM frame recalculation nor mygo's (0,0)->Center default ever shifts a saved widget!
					if cur.HasBounds {
						cx, cy, cw, ch := clampWidgetBoundsDIP(cur.X, cur.Y, cur.Width, cur.Height, true)
						ww.SetBounds(mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch})
					}
					// Companion detail / create / dispatch windows are created lazily on first open
					// to save 100-200 MB of WebView2 RAM and avoid cold-boot UI stalls.
				})
			})
		}
		win.OnReadyToShow(showWidget)

		c.widgetWin.Store(win)
		c.widgetTrusted.Store(true)
		if err := win.Page().LoadURL(widgetFrontendURL); err != nil {
			c.widgetWin.CompareAndSwap(win, nil)
			c.widgetTrusted.Store(false)
			win.Destroy()
			log.Printf("StarHelm desktop widget load failed: %v", err)
			return
		}
		fallbackPtr.Store(time.AfterFunc(1400*time.Millisecond, showWidget))
	})
}

// CloseWidget destroys both the desktop sticky widget window and its companion detail window cleanly.
func (c *Controller) CloseWidget() {
	if c == nil {
		return
	}
	c.widgetMu.Lock()
	c.widgetCfg.Enabled = false
	c.widgetMu.Unlock()

	mygo.RunOnMain(func() {
		// Flush live geometry BEFORE zeroing detail/create/modal expansion state so closing
		// while a detail drawer, create modal, or expanded modal is open persists the true
		// base widget bounds and companion geometry instead of dropping or inflating them.
		c.flushWidgetGeometryMain(false)

		c.widgetMu.Lock()
		c.bumpWidgetDetailGenLocked()
		c.widgetDetailOpen = false
		c.widgetDetailOpenFlag.Store(false)
		c.widgetDetailReady = false
		c.widgetDetailTaskID = ""
		c.bumpWidgetCreateGenLocked()
		c.widgetCreateOpen = false
		c.widgetCreateReady = false
		c.widgetCreateMax = false
		c.widgetCreatePayload = nil
		c.bumpWidgetLightboxGenLocked()
		c.widgetLightboxOpen = false
		c.widgetLightboxReady = false
		c.widgetLightboxMax = false
		c.widgetLightboxPayload = nil
		c.widgetDispatchOpen = false
		c.widgetDispatchOpenFlag.Store(false)
		c.widgetDispatchDragGen.Store(0)
		c.widgetDispatchReady = false
		c.widgetDispatchNoAct = false
		c.widgetDispatchPreflight = false
		c.widgetDispatchMax = false
		c.widgetDispatchSeq = 0
		c.widgetDispatchGen++
		c.widgetDispatchTaskIDs = nil
		c.widgetDispatchPayload = nil
		c.widgetDispatchCards = nil
		c.widgetDispatchPhysValid = false
		c.widgetDispatchLastHover = ""
		c.widgetDispatchOnDrop = nil
		if c.widgetDispatchHideTmr != nil {
			c.widgetDispatchHideTmr.Stop()
			c.widgetDispatchHideTmr = nil
		}
		if c.widgetDispatchStopCh != nil {
			close(c.widgetDispatchStopCh)
			c.widgetDispatchStopCh = nil
		}
		c.widgetModalExpanded = false
		c.widgetModalExtraW = 0
		c.widgetModalExtraH = 0
		c.widgetModalSide = ""
		if c.widgetBoundTmr != nil {
			c.widgetBoundTmr.Stop()
			c.widgetBoundTmr = nil
		}
		if c.widgetDetailBoundTmr != nil {
			c.widgetDetailBoundTmr.Stop()
			c.widgetDetailBoundTmr = nil
		}
		if c.widgetCreateBoundTmr != nil {
			c.widgetCreateBoundTmr.Stop()
			c.widgetCreateBoundTmr = nil
		}
		if c.widgetDispatchBoundTmr != nil {
			c.widgetDispatchBoundTmr.Stop()
			c.widgetDispatchBoundTmr = nil
		}
		if c.widgetDetailTmr != nil {
			c.widgetDetailTmr.Stop()
			c.widgetDetailTmr = nil
		}
		c.widgetMu.Unlock()

		c.widgetTrusted.Store(false)
		c.widgetDetailTrusted.Store(false)
		c.widgetCreateTrusted.Store(false)
		c.widgetLightboxTrusted.Store(false)
		c.widgetDispatchTrusted.Store(false)
		if wdp := c.widgetDispatchWin.Swap(nil); wdp != nil && !wdp.IsDestroyed() {
			wdp.Destroy()
		}
		if wl := c.widgetLightboxWin.Swap(nil); wl != nil && !wl.IsDestroyed() {
			wl.Destroy()
		}
		if wc := c.widgetCreateWin.Swap(nil); wc != nil && !wc.IsDestroyed() {
			wc.Destroy()
		}
		if wd := c.widgetDetailWin.Swap(nil); wd != nil && !wd.IsDestroyed() {
			wd.Destroy()
		}
		if ww := c.widgetWin.Swap(nil); ww != nil && !ww.IsDestroyed() {
			ww.Destroy()
		}
	})
}

// PreviewWidgetOpacity coalesces live opacity drags and broadcasts latest value to visible companion windows
// with zero SQLite disk writes, zero main-window reload, and zero out-of-order races.
func (c *Controller) PreviewWidgetOpacity(opacity int) {
	if c == nil || c.quitting.Load() {
		return
	}
	if opacity < 55 {
		opacity = 55
	} else if opacity > 100 {
		opacity = 100
	}
	c.widgetMu.Lock()
	c.widgetCfg.Opacity = opacity
	needEmit := c.widgetDetailOpen || c.widgetCreateOpen || c.widgetDispatchOpen
	c.widgetMu.Unlock()
	if !needEmit || !c.widgetOpacityPending.CompareAndSwap(false, true) {
		return
	}
	mygo.RunOnMain(func() {
		c.widgetOpacityPending.Store(false)
		if c.quitting.Load() {
			return
		}
		c.widgetMu.Lock()
		latestOp := c.widgetCfg.Opacity
		detailOpen := c.widgetDetailOpen
		createOpen := c.widgetCreateOpen
		dispatchOpen := c.widgetDispatchOpen
		c.widgetMu.Unlock()
		payload := map[string]any{"opacity": latestOp}
		if detailOpen {
			if wd := c.widgetDetailWin.Load(); wd != nil && !wd.IsDestroyed() && c.widgetDetailTrusted.Load() {
				_ = appEvent.Emit(wd, AppEventPayload{Event: "widget:opacity", Payload: payload})
			}
		}
		if createOpen {
			if wc := c.widgetCreateWin.Load(); wc != nil && !wc.IsDestroyed() && c.widgetCreateTrusted.Load() {
				_ = appEvent.Emit(wc, AppEventPayload{Event: "widget:opacity", Payload: payload})
			}
		}
		if dispatchOpen {
			if wdp := c.widgetDispatchWin.Load(); wdp != nil && !wdp.IsDestroyed() && c.widgetDispatchTrusted.Load() {
				_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:opacity", Payload: payload})
			}
		}
	})
}

func mergeWidgetOptions(prev, opts WidgetOptions, liveDetailW int) WidgetOptions {
	opts.PinMode = normalizeWidgetPinMode(opts.PinMode)
	opts.DrawerWidth = clampDetailWidthDIP(opts.DrawerWidth)
	if !opts.BoundsExplicit && prev.HasBounds {
		// Preserve live dragged/resized bounds so non-geometry config patches never snap back!
		opts.X = prev.X
		opts.Y = prev.Y
		opts.Width = prev.Width
		opts.Height = prev.Height
		opts.HasBounds = true
	}
	if !opts.HasCreateBounds && prev.HasCreateBounds {
		opts.CreateX = prev.CreateX
		opts.CreateY = prev.CreateY
		opts.CreateWidth = prev.CreateWidth
		opts.CreateHeight = prev.CreateHeight
		opts.HasCreateBounds = true
	}
	if !opts.HasDispatchBounds && prev.HasDispatchBounds {
		opts.DispatchX = prev.DispatchX
		opts.DispatchY = prev.DispatchY
		opts.DispatchWidth = prev.DispatchWidth
		opts.DispatchHeight = prev.DispatchHeight
		opts.HasDispatchBounds = true
	}
	if liveDetailW >= 280 && opts.DrawerWidth == prev.DrawerWidth {
		opts.DrawerWidth = liveDetailW
	}
	return opts
}

// ApplyWidgetOptions updates pin mode, lock state, bounds, and appearance on both main and detail windows.
func (c *Controller) ApplyWidgetOptions(opts WidgetOptions) {
	if c == nil {
		return
	}
	c.widgetMu.Lock()
	prev := c.widgetCfg
	opts = mergeWidgetOptions(prev, opts, c.widgetDetailW)
	c.widgetCfg = opts
	c.widgetDetailW = opts.DrawerWidth
	c.widgetMu.Unlock()

	if !opts.Enabled {
		c.CloseWidget()
		return
	}
	if !c.IsWidgetOpen() {
		c.OpenWidget(opts)
		return
	}
	boundsChanged := opts.BoundsExplicit && opts.HasBounds && (opts.X != prev.X || opts.Y != prev.Y || opts.Width != prev.Width || opts.Height != prev.Height)
	pinChanged := opts.PinMode != prev.PinMode
	lockChanged := opts.Locked != prev.Locked
	mygo.RunOnMain(func() {
		ww := c.widgetWin.Load()
		if ww == nil || ww.IsDestroyed() {
			return
		}
		if lockChanged {
			ww.SetResizable(!opts.Locked)
			ww.SetMovable(!opts.Locked)
		}
		c.widgetMu.Lock()
		latestOpts := c.widgetCfg
		modalExpanded := c.widgetModalExpanded
		detailOpen := c.widgetDetailOpen
		createOpen := c.widgetCreateOpen
		if boundsChanged && !modalExpanded {
			c.widgetSuppressUntil = time.Now().Add(450 * time.Millisecond)
		}
		c.widgetMu.Unlock()
		if boundsChanged && !modalExpanded {
			cx, cy, cw, ch := clampWidgetBoundsDIP(latestOpts.X, latestOpts.Y, latestOpts.Width, latestOpts.Height, true)
			ww.SetBounds(mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch})
			c.syncDetailDockMain(ww.Bounds())
		}
		if pinChanged {
			applyWidgetNativeStyle(ww, latestOpts.PinMode)
		}
		_ = appEvent.Emit(ww, AppEventPayload{Event: "widget:config", Payload: latestOpts})

		if wd := c.widgetDetailWin.Load(); wd != nil && !wd.IsDestroyed() {
			if lockChanged {
				wd.SetResizable(!latestOpts.Locked)
				wd.SetMovable(!latestOpts.Locked)
			}
			if pinChanged && detailOpen {
				applyWidgetNativeStyle(wd, latestOpts.PinMode)
			}
			if detailOpen && c.widgetDetailTrusted.Load() {
				_ = appEvent.Emit(wd, AppEventPayload{Event: "widget:config", Payload: latestOpts})
			}
		}
		if createOpen {
			if wc := c.widgetCreateWin.Load(); wc != nil && !wc.IsDestroyed() && c.widgetCreateTrusted.Load() {
				_ = appEvent.Emit(wc, AppEventPayload{Event: "widget:config", Payload: latestOpts})
			}
		}
		if c.widgetDispatchOpenFlag.Load() {
			if wdp := c.widgetDispatchWin.Load(); wdp != nil && !wdp.IsDestroyed() && c.widgetDispatchTrusted.Load() {
				_ = appEvent.Emit(wdp, AppEventPayload{Event: "widget:config", Payload: latestOpts})
			}
		}
	})
}
