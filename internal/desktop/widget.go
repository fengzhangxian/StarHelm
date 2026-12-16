package desktop

import (
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
)

const (
	widgetFrontendURL       = "mygo://localhost/widget.html"
	widgetDetailFrontendURL = "mygo://localhost/widget.html?pane=detail"
	widgetDetailDockGapDIP  = 8
)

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
	case "state:changed", "widget:config", "widget:detail-open", "widget:detail-closed", "task:due-reminder", "tasks:incoming":
		return true
	default:
		return false
	}
}

func clampWidgetBoundsDIP(x, y, w, h int, hasBounds bool) (int, int, int, int) {
	if w < 300 {
		w = 380
	} else if w > 960 {
		w = 960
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

func clampDetailWidthDIP(w int) int {
	if w < 300 {
		return 400
	}
	if w > 720 {
		return 720
	}
	return w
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

// computeDockedDetailBounds positions the independent companion detail window flush beside mainRect
// on whichever side (right or left) has comfortable monitor space, keeping mainRect untouched!
// Must be called on the main thread.
func computeDockedDetailBounds(mainRect mygo.Rectangle, detailW int, preferredSide string) (mygo.Rectangle, string) {
	wa := findWidgetDisplayWorkArea(mainRect)
	w := clampDetailWidthDIP(detailW)
	w = minInt(w, maxInt(300, wa.Width-mainRect.Width-widgetDetailDockGapDIP-16))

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
		if x < wa.X+6 {
			x = wa.X + 6
		}
	} else {
		x = mainRect.X + mainRect.Width + widgetDetailDockGapDIP
		if x+w > wa.X+wa.Width-6 {
			x = maxInt(wa.X+6, wa.X+wa.Width-6-w)
		}
	}
	return mygo.Rectangle{X: x, Y: mainRect.Y, Width: w, Height: mainRect.Height}, side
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
		MinWidth:          300,
		MinHeight:         320,
		MaxWidth:          760,
		MaxHeight:         1200,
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
		if b.Width >= 280 && b.Width <= 760 {
			c.widgetDetailW = b.Width
			c.widgetCfg.DrawerWidth = b.Width
		}
		c.widgetMu.Unlock()
	})

	wd.OnReadyToShow(func() {
		c.widgetMu.Lock()
		c.widgetDetailReady = true
		open := c.widgetDetailOpen
		tid := c.widgetDetailTaskID
		side := c.widgetDetailSide
		pin := c.widgetCfg.PinMode
		c.widgetMu.Unlock()

		if open && tid != "" && !wd.IsDestroyed() {
			mygo.RunOnMain(func() {
				if wd.IsDestroyed() {
					return
				}
				wd.ShowInactive()
				applyWidgetNativeStyle(wd, pin)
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
		c.widgetMu.Lock()
		c.widgetDetailOpen = false
		c.widgetDetailReady = false
		c.widgetDetailTaskID = ""
		c.widgetMu.Unlock()
	})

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
	sideCh := make(chan string, 1)
	mygo.RunOnMain(func() {
		ww := c.widgetWin.Load()
		if ww == nil || ww.IsDestroyed() {
			sideCh <- "right"
			return
		}
		mainRect := ww.Bounds()

		c.widgetMu.Lock()
		curOpts := c.widgetCfg
		w := c.widgetDetailW
		if existingWd := c.widgetDetailWin.Load(); existingWd != nil && !existingWd.IsDestroyed() && c.widgetDetailOpen {
			if curW := existingWd.Bounds().Width; curW >= 300 {
				w = curW
			}
		}
		if w < 300 {
			if drawerW >= 300 {
				w = drawerW
			} else if curOpts.DrawerWidth >= 300 {
				w = curOpts.DrawerWidth
			} else {
				w = 400
			}
		}
		prefSide := ""
		if c.widgetDetailOpen {
			prefSide = c.widgetDetailSide
		}
		c.widgetMu.Unlock()

		target, side := computeDockedDetailBounds(mainRect, w, prefSide)

		c.widgetMu.Lock()
		wasOpen := c.widgetDetailOpen
		c.widgetDetailOpen = true
		c.widgetDetailSide = side
		c.widgetDetailW = target.Width
		c.widgetDetailTaskID = taskID
		c.widgetSuppressUntil = time.Now().Add(350 * time.Millisecond)
		ready := c.widgetDetailReady
		c.widgetMu.Unlock()

		wd := c.ensureWidgetDetailWindowMain(target, curOpts)
		if wd == nil || wd.IsDestroyed() {
			sideCh <- side
			return
		}
		if !wasOpen || wd.Bounds() != target {
			wd.SetBounds(target)
		}
		wd.SetResizable(!curOpts.Locked)
		wd.SetMovable(!curOpts.Locked)

		if ready || wasOpen {
			if !wasOpen {
				wd.ShowInactive()
				applyWidgetNativeStyle(wd, curOpts.PinMode)
			}
			_ = appEvent.Emit(wd, AppEventPayload{
				Event:   "widget:detail-open",
				Payload: map[string]any{"taskId": taskID, "side": side},
			})
		}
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
	c.widgetMu.Lock()
	wasOpen := c.widgetDetailOpen
	c.widgetDetailOpen = false
	c.widgetDetailTaskID = ""
	c.widgetMu.Unlock()
	if !wasOpen {
		return
	}
	mygo.RunOnMain(func() {
		if wd := c.widgetDetailWin.Load(); wd != nil && !wd.IsDestroyed() {
			wd.Hide()
		}
		if ww := c.widgetWin.Load(); ww != nil && !ww.IsDestroyed() && c.widgetTrusted.Load() {
			_ = appEvent.Emit(ww, AppEventPayload{Event: "widget:detail-closed", Payload: nil})
		}
	})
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
	target, _ := computeDockedDetailBounds(mainRect, detailW, side)
	// Never alter detail window width when main widget resizes!
	target.Width = detailW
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
			MaxWidth:          1200,
			MaxHeight:         1200,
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
			if wd := c.widgetDetailWin.Swap(nil); wd != nil && !wd.IsDestroyed() {
				wd.Destroy()
			}
			c.widgetMu.Lock()
			c.widgetDetailOpen = false
			c.widgetDetailReady = false
			c.widgetDetailTaskID = ""
			c.widgetModalExpanded = false
			c.widgetModalExtraW = 0
			c.widgetModalExtraH = 0
			c.widgetModalSide = ""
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
					ww.ShowInactive()
					applyWidgetNativeStyle(ww, cur.PinMode)

					// Pre-warm hidden companion detail window shortly after main widget appears
					// so the very first task click opens instantaneously with silky zero-jitter animation!
					time.AfterFunc(450*time.Millisecond, func() {
						if c.quitting.Load() {
							return
						}
						mygo.RunOnMain(func() {
							mw := c.widgetWin.Load()
							if mw == nil || mw.IsDestroyed() {
								return
							}
							c.widgetMu.Lock()
							latest := c.widgetCfg
							c.widgetMu.Unlock()
							dockRect, _ := computeDockedDetailBounds(mw.Bounds(), latest.DrawerWidth, "")
							c.ensureWidgetDetailWindowMain(dockRect, latest)
						})
					})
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
	c.widgetDetailOpen = false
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
	if c.widgetDetailTmr != nil {
		c.widgetDetailTmr.Stop()
		c.widgetDetailTmr = nil
	}
	c.widgetMu.Unlock()

	mygo.RunOnMain(func() {
		c.widgetTrusted.Store(false)
		c.widgetDetailTrusted.Store(false)
		if wd := c.widgetDetailWin.Swap(nil); wd != nil && !wd.IsDestroyed() {
			wd.Destroy()
		}
		if ww := c.widgetWin.Swap(nil); ww != nil && !ww.IsDestroyed() {
			ww.Destroy()
		}
	})
}

// ApplyWidgetOptions updates pin mode, lock state, bounds, and appearance on both main and detail windows.
func (c *Controller) ApplyWidgetOptions(opts WidgetOptions) {
	if c == nil {
		return
	}
	opts.PinMode = normalizeWidgetPinMode(opts.PinMode)
	opts.DrawerWidth = clampDetailWidthDIP(opts.DrawerWidth)
	c.widgetMu.Lock()
	prev := c.widgetCfg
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
	boundsChanged := opts.HasBounds && (opts.X != prev.X || opts.Y != prev.Y || opts.Width != prev.Width || opts.Height != prev.Height)
	pinChanged := opts.PinMode != prev.PinMode
	mygo.RunOnMain(func() {
		ww := c.widgetWin.Load()
		if ww == nil || ww.IsDestroyed() {
			return
		}
		ww.SetResizable(!opts.Locked)
		ww.SetMovable(!opts.Locked)
		c.widgetMu.Lock()
		modalExpanded := c.widgetModalExpanded
		detailOpen := c.widgetDetailOpen
		c.widgetMu.Unlock()
		if boundsChanged && !modalExpanded {
			cx, cy, cw, ch := clampWidgetBoundsDIP(opts.X, opts.Y, opts.Width, opts.Height, true)
			ww.SetBounds(mygo.Rectangle{X: cx, Y: cy, Width: cw, Height: ch})
			c.syncDetailDockMain(ww.Bounds())
		}
		if pinChanged {
			applyWidgetNativeStyle(ww, opts.PinMode)
		}
		_ = appEvent.Emit(ww, AppEventPayload{Event: "widget:config", Payload: opts})

		if wd := c.widgetDetailWin.Load(); wd != nil && !wd.IsDestroyed() {
			wd.SetResizable(!opts.Locked)
			wd.SetMovable(!opts.Locked)
			if pinChanged && detailOpen {
				applyWidgetNativeStyle(wd, opts.PinMode)
			}
			if c.widgetDetailTrusted.Load() {
				_ = appEvent.Emit(wd, AppEventPayload{Event: "widget:config", Payload: opts})
			}
		}
	})
}
