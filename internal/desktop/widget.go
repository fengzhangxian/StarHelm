package desktop

import (
	"log"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

const widgetFrontendURL = "mygo://localhost/widget.html"

// WidgetOptions configures the native desktop sticky widget window.
type WidgetOptions struct {
	Enabled   bool
	PinMode   string // desktop | topmost | normal
	Locked    bool
	Opacity   int
	X         int
	Y         int
	Width     int
	Height    int
	HasBounds bool
	ColorMode string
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
			applyWidgetNativeStyle(existing, opts.PinMode)
			existing.ShowInactive()
			_ = appEvent.Emit(existing, AppEventPayload{Event: "widget:config", Payload: opts})
			return
		}

		x, y, w, h := clampWidgetBounds(opts.X, opts.Y, opts.Width, opts.Height, opts.HasBounds)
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
					if ww == nil || ww.IsDestroyed() {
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
			c.widgetTrusted.Store(false)
			if c.widgetWin.Load() == win {
				c.widgetWin.Store(nil)
			}
			c.widgetMu.Lock()
			cb := c.onWidgetClosed
			c.widgetMu.Unlock()
			if !c.quitting.Load() && cb != nil {
				go cb()
			}
		})

		var showOnce sync.Once
		var fallback *time.Timer
		showWidget := func() {
			showOnce.Do(func() {
				if fallback != nil {
					fallback.Stop()
				}
				if c.quitting.Load() {
					return
				}
				mygo.RunOnMain(func() {
					ww := c.widgetWin.Load()
					if ww == nil || ww.IsDestroyed() {
						return
					}
					c.widgetMu.Lock()
					cur := c.widgetCfg
					c.widgetMu.Unlock()
					applyWidgetNativeStyle(ww, cur.PinMode)
					ww.ShowInactive()
				})
			})
		}
		win.OnReadyToShow(showWidget)

		c.widgetWin.Store(win)
		c.widgetTrusted.Store(true)
		if err := win.Page().LoadURL(widgetFrontendURL); err != nil {
			c.widgetTrusted.Store(false)
			c.widgetWin.Store(nil)
			win.Destroy()
			log.Printf("StarHelm desktop widget load failed: %v", err)
			return
		}
		fallback = time.AfterFunc(1400*time.Millisecond, showWidget)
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

// ApplyWidgetOptions updates pin mode, lock state, and appearance on an open desktop widget.
func (c *Controller) ApplyWidgetOptions(opts WidgetOptions) {
	if c == nil {
		return
	}
	opts.PinMode = normalizeWidgetPinMode(opts.PinMode)
	c.widgetMu.Lock()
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
	mygo.RunOnMain(func() {
		ww := c.widgetWin.Load()
		if ww == nil || ww.IsDestroyed() {
			return
		}
		ww.SetResizable(!opts.Locked)
		ww.SetMovable(!opts.Locked)
		applyWidgetNativeStyle(ww, opts.PinMode)
		_ = appEvent.Emit(ww, AppEventPayload{Event: "widget:config", Payload: opts})
	})
}
