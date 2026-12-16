package desktop

import (
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
)

const widgetFrontendURL = "mygo://localhost/widget.html"

// WidgetOptions configures the native desktop sticky widget window.
type WidgetOptions struct {
	Enabled       bool   `json:"enabled"`
	PinMode       string `json:"pinMode"` // desktop | topmost | normal
	Locked        bool   `json:"locked"`
	Opacity       int    `json:"opacity"`
	View          string `json:"view,omitempty"`
	ShowCompleted bool   `json:"showCompleted"`
	X             int    `json:"x"`
	Y             int    `json:"y"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	HasBounds     bool   `json:"hasBounds,omitempty"`
	ColorMode     string `json:"colorMode,omitempty"`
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
	case "state:changed", "widget:config", "task:due-reminder", "tasks:incoming":
		return true
	default:
		return false
	}
}

// clampWidgetBoundsDIP uses mygo.Screen (DIP coordinates on all platforms & DPI scales 100%-250%)
// so the widget never spawns off-screen on HiDPI or multi-monitor setups.
// Must be called on the main thread.
func clampWidgetBoundsDIP(x, y, w, h int, hasBounds bool) (int, int, int, int) {
	if w < 300 {
		w = 380
	} else if w > 760 {
		w = 760
	}
	if h < 320 {
		h = 620
	} else if h > 1200 {
		h = 1200
	}
	primary := mygo.Screen.PrimaryDisplay()
	wa := primary.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	}
	if !hasBounds {
		defX := wa.X + wa.Width - w - 28
		defY := wa.Y + 56
		if defX < wa.X+16 {
			defX = wa.X + 16
		}
		if defY+h > wa.Y+wa.Height-16 {
			h = wa.Y + wa.Height - defY - 16
			if h < 360 {
				h = 360
			}
		}
		return defX, defY, w, h
	}

	displays := mygo.Screen.Displays()
	if len(displays) == 0 {
		displays = []mygo.Display{primary}
	}
	// Accept coordinates if at least 120x80 DIPs intersect any connected display work area.
	for _, d := range displays {
		a := d.WorkArea
		if a.Width <= 0 || a.Height <= 0 {
			a = d.Bounds
		}
		ix1 := maxInt(x, a.X)
		iy1 := maxInt(y, a.Y)
		ix2 := minInt(x+w, a.X+a.Width)
		iy2 := minInt(y+h, a.Y+a.Height)
		if ix2-ix1 >= 120 && iy2-iy1 >= 80 {
			return x, y, w, h
		}
	}
	// Off-screen (e.g. disconnected external monitor) -> gracefully dock back onto primary display.
	defX := wa.X + wa.Width - w - 28
	defY := wa.Y + 56
	if defX < wa.X+16 {
		defX = wa.X + 16
	}
	return defX, defY, w, h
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

// IsWidgetOpen reports whether the desktop sticky widget window is currently open.
func (c *Controller) IsWidgetOpen() bool {
	if c == nil {
		return false
	}
	w := c.widgetWin.Load()
	return w != nil && !w.IsDestroyed()
}

// OpenWidget creates (or updates and shows) the frameless translucent desktop sticky widget.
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

	c.widgetMu.Lock()
	c.widgetCfg = opts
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
				existing.SetBounds(mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch})
			}
			existing.ShowInactive()
			applyWidgetNativeStyle(existing, opts.PinMode)
			_ = appEvent.Emit(existing, AppEventPayload{Event: "widget:config", Payload: opts})
			return
		}

		x, y, w, h := clampWidgetBoundsDIP(opts.X, opts.Y, opts.Width, opts.Height, opts.HasBounds)
		winOpts := mygo.WindowOptions{
			Title:             "星舵桌面待办",
			X:                 x,
			Y:                 y,
			Width:             w,
			Height:            h,
			MinWidth:          300,
			MinHeight:         320,
			MaxWidth:          760,
			MaxHeight:         1200,
			TitleBarStyle:     mygo.TitleBarHidden,
			TitleBarHeight:    44,
			HideWindowButtons: true,
			Transparent:       true,
			CornerRadius:      14,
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

		// Prevent accidental Alt+F4 destruction while the widget is locked.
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
			c.widgetMu.Lock()
			if c.widgetBoundTmr != nil {
				c.widgetBoundTmr.Stop()
			}
			cb := c.onWidgetBounds
			c.widgetBoundTmr = time.AfterFunc(450*time.Millisecond, func() {
				if c.quitting.Load() || cb == nil {
					return
				}
				mygo.RunOnMain(func() {
					ww := c.widgetWin.Load()
					if ww == nil || ww != win || ww.IsDestroyed() {
						return
					}
					b := ww.Bounds()
					if b.Width >= 280 && b.Height >= 280 {
						go cb(b.X, b.Y, b.Width, b.Height)
					}
				})
			})
			c.widgetMu.Unlock()
		}
		win.OnMove(scheduleBoundsSave)
		win.OnResize(scheduleBoundsSave)
		win.OnClosed(func() {
			// Only user-initiated closes (when c.widgetWin still points to this exact window)
			// should clear trust and persist Enabled=false; programmatic CloseWidget/LoadURL-error
			// swaps c.widgetWin before Destroy() to eliminate stale async races.
			if !c.widgetWin.CompareAndSwap(win, nil) {
				return
			}
			c.widgetTrusted.Store(false)
			c.widgetMu.Lock()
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
					c.widgetMu.Unlock()
					// ShowInactive BEFORE sinking to desktop Z-order so SW_SHOWNOACTIVATE doesn't undo HWND_BOTTOM!
					ww.ShowInactive()
					applyWidgetNativeStyle(ww, cur.PinMode)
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

// CloseWidget destroys the desktop sticky widget window cleanly.
func (c *Controller) CloseWidget() {
	if c == nil {
		return
	}
	c.widgetMu.Lock()
	c.widgetCfg.Enabled = false
	if c.widgetBoundTmr != nil {
		c.widgetBoundTmr.Stop()
		c.widgetBoundTmr = nil
	}
	c.widgetMu.Unlock()

	mygo.RunOnMain(func() {
		c.widgetTrusted.Store(false)
		if ww := c.widgetWin.Swap(nil); ww != nil && !ww.IsDestroyed() {
			ww.Destroy()
		}
	})
}

// ApplyWidgetOptions updates pin mode, lock state, bounds, and appearance on an open desktop widget.
func (c *Controller) ApplyWidgetOptions(opts WidgetOptions) {
	if c == nil {
		return
	}
	opts.PinMode = normalizeWidgetPinMode(opts.PinMode)
	c.widgetMu.Lock()
	prev := c.widgetCfg
	c.widgetCfg = opts
	c.widgetMu.Unlock()

	if !opts.Enabled {
		c.CloseWidget()
		return
	}
	if !c.IsWidgetOpen() {
		c.OpenWidget(opts)
		return
	}
	boundsChanged := opts.HasBounds && (opts.X != prev.X || opts.Y != prev.Y || opts.Width != prev.Width || opts.Height != prev.Height)
	pinChanged := opts.PinMode != prev.PinMode
	mygo.RunOnMain(func() {
		ww := c.widgetWin.Load()
		if ww == nil || ww.IsDestroyed() {
			return
		}
		ww.SetResizable(!opts.Locked)
		ww.SetMovable(!opts.Locked)
		if boundsChanged {
			cx, cy, cw, ch := clampWidgetBoundsDIP(opts.X, opts.Y, opts.Width, opts.Height, true)
			ww.SetBounds(mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch})
		}
		if pinChanged {
			applyWidgetNativeStyle(ww, opts.PinMode)
		}
		_ = appEvent.Emit(ww, AppEventPayload{Event: "widget:config", Payload: opts})
	})
}
