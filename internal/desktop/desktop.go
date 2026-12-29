package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
)

const (
	frontendURL       = "mygo://localhost/"
	defaultMainWidth  = 1380
	defaultMainHeight = 860
	minMainWidth      = 960
	minMainHeight     = 520
)

// MainWindowBounds stores the main desktop window's logical DIP bounds and maximized state.
type MainWindowBounds struct {
	X         int  `json:"x"`
	Y         int  `json:"y"`
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	HasBounds bool `json:"hasBounds,omitempty"`
	Maximized bool `json:"maximized,omitempty"`
}

// PtyChunkPayload streams coalesced raw ANSI/UTF-8 bytes from a StarHelm-managed ConPTY/PTY to xterm.js
// via mygo.Event (fire-and-forget Window.enqueue batching, zero CDP Page.Eval round-trip blocking).
type PtyChunkPayload struct {
	TaskID string `json:"taskId"`
	Seq    uint64 `json:"seq"`
	Data   string `json:"data"`
	Reset  bool   `json:"reset,omitempty"`
}

var ptyChunkEvent = mygo.NewEvent[PtyChunkPayload]("starhelm:pty")

// AppEventPayload streams non-PTY UI events via mygo.Event (fire-and-forget Window.enqueue batching),
// eliminating blocking CDP Page.Eval round-trips that could stall permanently on renderer hiccups or modal loops.
type AppEventPayload struct {
	Event   string `json:"event"`
	Payload any    `json:"payload,omitempty"`
}

var appEvent = mygo.NewEvent[AppEventPayload]("starhelm:event")

// Preload bridge exposing window.starhelmCall and window.starhelmOnPty strictly to the embedded mygo://localhost/ page (§4.9).
const bridgeScript = `
(() => {
  if (window !== window.top || !window.mygo) return;
  if (!((location.protocol === 'mygo:' && location.host === 'localhost') ||
        (location.protocol === 'http:' && location.host === 'mygo.localhost'))) return;
  Object.defineProperty(window, 'starhelmCall', {
    value: (action, payload) => window.mygo.call('StarHelm.Call', action, payload ?? null)
  });
  Object.defineProperty(window, 'starhelmOnPty', {
    value: (listener) => typeof window.mygo.on === 'function' ? window.mygo.on('starhelm:pty', listener) : () => {}
  });
  if (typeof window.mygo.on === 'function') {
    window.mygo.on('starhelm:event', (ev) => {
      if (!ev || !ev.event) return;
      if (typeof window.__starhelmEvent === 'function') {
        try { window.__starhelmEvent(ev.event, ev.payload ?? null); } catch (_) {}
      } else {
        const q = window.__starhelmEventBacklog || (window.__starhelmEventBacklog = []);
        if (q.length < 64) q.push(ev);
      }
    });
  }
})();`

type Options struct {
	StartSilent    bool
	CloseToTray    bool
	MinimizeToTray bool
	GlassEnabled   bool
	BlurStrength       string
	ColorMode          string // dark | light | system
	QuickCaptureHotkey string // e.g. "Alt+Shift+N"
	MainBounds         MainWindowBounds
	OnMainBounds       func(MainWindowBounds)
	Widget             WidgetOptions
	OnSyncTray         func()
	OnToggleDND        func()
	OnToggleWidget       func()
	OnWidgetBounds         func(x, y, w, h int)
	OnWidgetDetailWidth    func(width int)
	OnWidgetCreateBounds   func(x, y, w, h int)
	OnWidgetDispatchBounds func(x, y, w, h int)
	OnWidgetClosed         func()
	OnBeforeExit       func() bool // lock-free check; returns true if quit can proceed immediately
	OnSessionEnding    func()      // optional bounded synchronous flush invoked on OS shutdown/reboot/logoff (WM_ENDSESSION)
}

type queuedScreen struct {
	payload map[string]any
	prepend bool
}

// Controller exposes native desktop window, tray, dialog, and notification operations to the business layer.
type Controller struct {
	window                atomic.Pointer[mygo.Window]
	widgetWin             atomic.Pointer[mygo.Window]
	widgetDetailWin       atomic.Pointer[mygo.Window]
	widgetCreateWin       atomic.Pointer[mygo.Window]
	widgetLightboxWin     atomic.Pointer[mygo.Window]
	widgetDispatchWin     atomic.Pointer[mygo.Window]
	tray                  atomic.Pointer[mygo.Tray]
	hotkeyMu              sync.Mutex
	hotkey                atomic.Pointer[GlobalHotkey]
	closeToTray           atomic.Bool
	minimizeToTray        atomic.Bool
	quitting              atomic.Bool
	winVisible            atomic.Bool
	winFocused            atomic.Bool
	lastBadge             atomic.Bool
	dialogBusy            atomic.Bool
	pendingShow           atomic.Bool
	pageTrusted           atomic.Bool
	widgetTrusted         atomic.Bool
	widgetDetailTrusted   atomic.Bool
	widgetDetailOpenFlag  atomic.Bool
	widgetOpacityPending  atomic.Bool
	widgetCreateTrusted    atomic.Bool
	widgetLightboxTrusted  atomic.Bool
	widgetDispatchTrusted    atomic.Bool
	widgetDispatchOpenFlag   atomic.Bool
	widgetDispatchDialogOpen atomic.Bool
	widgetDispatchDragGen    atomic.Uint64
	mainPendingMax           atomic.Bool
	mainWinReady             atomic.Bool

	mainBoundsMu        sync.Mutex
	mainBounds          MainWindowBounds
	lastSavedMainBounds MainWindowBounds
	mainBoundTmr        *time.Timer
	onMainBounds        func(MainWindowBounds)

	widgetMu              sync.Mutex
	widgetCfg             WidgetOptions
	widgetBoundTmr         *time.Timer
	widgetDetailBoundTmr   *time.Timer
	widgetCreateBoundTmr   *time.Timer
	widgetDispatchBoundTmr *time.Timer
	widgetDetailOpen      bool
	widgetDetailReady     bool
	widgetDetailSide      string
	widgetDetailW         int
	widgetDetailTaskID    string
	widgetDetailTmr       *time.Timer
	widgetCreateOpen      bool
	widgetCreateReady     bool
	widgetCreateMax       bool
	widgetCreateRestore   mygo.Rectangle
	widgetCreateUserX     int
	widgetCreateUserY     int
	widgetCreateUserW     int
	widgetCreateUserH     int
	widgetCreateHasPos    bool
	widgetCreatePayload   map[string]any
	widgetLightboxOpen    bool
	widgetLightboxReady   bool
	widgetLightboxMax     bool
	widgetLightboxRestore   mygo.Rectangle
	widgetLightboxPayload   map[string]any
	widgetDispatchOpen      bool
	widgetDispatchReady     bool
	widgetDispatchNoAct     bool
	widgetDispatchPreflight bool
	widgetDispatchMax       bool
	widgetDispatchRestore   mygo.Rectangle
	widgetDispatchUserX     int
	widgetDispatchUserY     int
	widgetDispatchUserW     int
	widgetDispatchUserH     int
	widgetDispatchHasPos    bool
	widgetDispatchGen       uint64
	widgetDispatchSeq       uint64
	widgetDispatchTaskIDs   []string
	widgetDispatchPayload   map[string]any
	widgetDispatchCards     []WidgetDispatchCardRect
	widgetDispatchDockBox   WidgetDispatchBox
	widgetDispatchPhysRect  widgetRect
	widgetDispatchPhysValid bool
	widgetDispatchLastHover string
	widgetDispatchLastU     int
	widgetDispatchLastV     int
	widgetDispatchHideTmr   *time.Timer
	widgetDispatchStopCh    chan struct{}
	widgetDispatchOnDrop    func(taskIDs []string, inside bool, stationID, stationName string, ready bool)
	widgetModalExpanded bool
	widgetModalExtraW   int
	widgetModalExtraH   int
	widgetModalSide     string
	widgetSuppressUntil time.Time
	onToggleWidget         func()
	onWidgetBounds         func(x, y, w, h int)
	onWidgetDetailWidth    func(width int)
	onWidgetCreateBounds   func(x, y, w, h int)
	onWidgetDispatchBounds func(x, y, w, h int)
	onWidgetClosed         func()

	evalMu           sync.Mutex
	evalNotify       chan struct{}
	evalQueue        []AppEventPayload
	evalVisDirty     bool
	evalStateChanged bool
	evalStateVersion uint64
	evalScreens         map[string]queuedScreen
	evalScreenOrder     []string
	evalFocusedTask     string
	evalChatStreams     map[string]AppEventPayload
	evalChatStreamOrder []string
	evalSteps           []AppEventPayload
	evalOnce         sync.Once
	trayMu           sync.Mutex
	trayNotify       chan struct{}
	trayOnce         sync.Once
	trayPendingTip   string
	trayPendingAttn  bool
	trayPendingDirty bool
	dropMu           sync.Mutex
	droppedPaths     map[string]time.Time
	mu               sync.Mutex
	lastTrayTip      string
	onBeforeExit     func() bool
	onSessionEnding  func()
	sessionEndOnce   sync.Once
	removeSessionEnd func()
	onVisRestored    func()
}

func NewController() *Controller {
	c := &Controller{
		evalNotify:      make(chan struct{}, 1),
		evalScreens:     map[string]queuedScreen{},
		evalChatStreams: map[string]AppEventPayload{},
		trayNotify:      make(chan struct{}, 1),
		droppedPaths:    map[string]time.Time{},
	}
	c.winVisible.Store(true)
	c.winFocused.Store(true)
	return c
}

func normalizeDropKey(p string) string {
	abs, err := filepath.Abs(strings.TrimSpace(p))
	if err != nil {
		abs = filepath.Clean(strings.TrimSpace(p))
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(abs)
	}
	return abs
}

// RegisterDroppedPaths records file paths delivered by a native OS OnFileDrop event for 60s
// so attachFilePaths can verify that caller-supplied paths outside workspaces came from a real user drop.
func (c *Controller) RegisterDroppedPaths(paths []string) {
	if c == nil || len(paths) == 0 {
		return
	}
	now := time.Now()
	exp := now.Add(60 * time.Second)
	c.dropMu.Lock()
	defer c.dropMu.Unlock()
	if c.droppedPaths == nil {
		c.droppedPaths = map[string]time.Time{}
	}
	for k, t := range c.droppedPaths {
		if now.After(t) {
			delete(c.droppedPaths, k)
		}
	}
	for _, p := range paths {
		if strings.TrimSpace(p) != "" {
			c.droppedPaths[normalizeDropKey(p)] = exp
		}
	}
}

// IsRecentDroppedPath checks whether path was delivered by a recent native OS OnFileDrop event.
func (c *Controller) IsRecentDroppedPath(path string) bool {
	if c == nil || strings.TrimSpace(path) == "" {
		return false
	}
	now := time.Now()
	key := normalizeDropKey(path)
	c.dropMu.Lock()
	defer c.dropMu.Unlock()
	exp, ok := c.droppedPaths[key]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(c.droppedPaths, key)
		return false
	}
	return true
}

func (c *Controller) SetTrayBehavior(minimize, close bool) {
	c.minimizeToTray.Store(minimize)
	c.closeToTray.Store(close)
}

func (c *Controller) SetOnVisibilityRestored(fn func()) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.onVisRestored = fn
	c.mu.Unlock()
}

func (c *Controller) notifyVisibilityRestored() {
	if c == nil {
		return
	}
	c.mu.Lock()
	fn := c.onVisRestored
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (c *Controller) ShowAndFocus() bool {
	if c == nil || c.quitting.Load() {
		return false
	}
	if c.window.Load() == nil {
		c.pendingShow.Store(true)
		return true
	}
	c.winVisible.Store(true)
	c.notifyVisibilityRestored()
	c.PushEvent("window:visibility", map[string]bool{"visible": true})
	mygo.RunOnMain(func() {
		if c.quitting.Load() {
			return
		}
		win := c.window.Load()
		c.revealMainWindowOnMain(win)
	})
	return true
}

func (c *Controller) HideToTray() {
	mygo.RunOnMain(func() {
		win := c.window.Load()
		if win != nil && !win.IsDestroyed() {
			c.flushMainWindowGeometryMain(false)
			win.Hide()
		}
	})
}

func (c *Controller) Minimize() {
	mygo.RunOnMain(func() {
		win := c.window.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		if c.minimizeToTray.Load() {
			c.flushMainWindowGeometryMain(false)
			win.Hide()
		} else {
			win.Minimize()
		}
	})
}

func (c *Controller) ToggleMaximize() {
	mygo.RunOnMain(func() {
		win := c.window.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		if win.IsMaximized() {
			win.Unmaximize()
		} else {
			win.Maximize()
		}
	})
}

func (c *Controller) RequestClose() {
	mygo.RunOnMain(func() {
		win := c.window.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		if c.closeToTray.Load() {
			c.flushMainWindowGeometryMain(false)
			win.Hide()
			return
		}
		c.RequestQuit()
	})
}

func (c *Controller) RequestQuit() {
	c.mu.Lock()
	check := c.onBeforeExit
	c.mu.Unlock()
	if check != nil && !check() {
		// Active tasks exist -> bring window forward and open 3-way quit dialog (§5.1 / H2)
		c.ShowAndFocus()
		c.PushEvent("app:quit-prompt", nil)
		return
	}
	c.ForceQuit()
}

func (c *Controller) ForceQuit() {
	c.quitting.Store(true)
	c.pageTrusted.Store(false)
	c.widgetTrusted.Store(false)
	c.widgetDetailTrusted.Store(false)
	c.widgetCreateTrusted.Store(false)
	c.widgetLightboxTrusted.Store(false)
	c.widgetDispatchTrusted.Store(false)
	c.widgetDispatchOpenFlag.Store(false)
	c.widgetDispatchDragGen.Store(0)
	c.widgetMu.Lock()
	c.widgetDispatchGen++
	c.widgetDispatchReady = false
	c.widgetDispatchNoAct = false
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
	if c.widgetDetailTmr != nil {
		c.widgetDetailTmr.Stop()
		c.widgetDetailTmr = nil
	}
	c.widgetMu.Unlock()
	select {
	case c.evalNotify <- struct{}{}:
	default:
	}
	select {
	case c.trayNotify <- struct{}{}:
	default:
	}
	mygo.RunOnMain(func() {
		// Flush main & widget geometry FIRST while window handles and widget flags are still intact
		// and before stopping geometry timers or destroying native windows, so moving/resizing right
		// before ForceQuit never loses saved bounds.
		c.flushMainWindowGeometryMain(true)
		c.flushWidgetGeometryMain(true)
		// Explicitly destroy all native windows BEFORE mygo.App.Quit() so ICoreWebView2Controller::Close()
		// runs synchronously and msedgewebview2.exe exits cleanly instead of lingering as an orphan!
		c.widgetTrusted.Store(false)
		c.widgetDetailTrusted.Store(false)
		c.widgetCreateTrusted.Store(false)
		c.widgetLightboxTrusted.Store(false)
		c.widgetDispatchTrusted.Store(false)
		c.widgetDispatchOpenFlag.Store(false)
		c.widgetMu.Lock()
		c.widgetDispatchGen++
		c.widgetDispatchOpen = false
		c.widgetDispatchPreflight = false
		c.widgetDispatchMax = false
		c.widgetDispatchPayload = nil
		c.widgetDispatchCards = nil
		c.widgetDispatchPhysValid = false
		c.widgetCreatePayload = nil
		c.widgetLightboxPayload = nil
		if c.widgetDispatchHideTmr != nil {
			c.widgetDispatchHideTmr.Stop()
			c.widgetDispatchHideTmr = nil
		}
		if c.widgetDispatchStopCh != nil {
			close(c.widgetDispatchStopCh)
			c.widgetDispatchStopCh = nil
		}
		c.widgetMu.Unlock()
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
		if w := c.window.Swap(nil); w != nil && !w.IsDestroyed() {
			w.Destroy()
		}
		mygo.App.Quit()
	})
}

// ApplyVibrancy updates persistent Acrylic/Mica vibrancy AND OS Dark/Light backdrop tint in real time!
func (c *Controller) ApplyVibrancy(glassEnabled bool, blurStrength, colorMode string) {
	mygo.RunOnMain(func() {
		applyThemeSource(colorMode)
		win := c.window.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		applyNativeVibrancy(win, glassEnabled, blurStrength, colorMode)
	})
}

func applyThemeSource(colorMode string) {
	switch colorMode {
	case "light":
		mygo.Theme.SetSource(mygo.ThemeLight)
	case "system":
		mygo.Theme.SetSource(mygo.ThemeSystem)
	default:
		mygo.Theme.SetSource(mygo.ThemeDark)
	}
}

func vibrancyFor(glassEnabled bool, blurStrength string) mygo.Vibrancy {
	if !glassEnabled || blurStrength == "off" {
		return mygo.VibrancyNone
	}
	if blurStrength == "soft" {
		return mygo.VibrancyMica
	}
	return mygo.VibrancyAcrylic
}

// Notify displays a native Windows desktop notification asynchronously and restores the window on click (§4.5 / D1).
func (c *Controller) Notify(title, body string, silent bool) {
	if c == nil || c.quitting.Load() {
		return
	}
	go func() {
		n := mygo.NewNotification(mygo.NotificationOptions{
			Title:  title,
			Body:   body,
			Silent: silent,
			Image:  AppIcon(true),
		})
		n.OnClick(func() { c.ShowAndFocus() })
		_ = n.Show()
	}()
}

// PlaySound plays one of the built-in notification sound presets via native Windows audio.
func (c *Controller) PlaySound(preset string, volume int) {
	PlaySoundPreset(preset, volume)
}

func (c *Controller) startTrayWorker() {
	c.trayOnce.Do(func() {
		go func() {
			for range c.trayNotify {
				for {
					if c.quitting.Load() {
						return
					}
					c.trayMu.Lock()
					if !c.trayPendingDirty {
						c.trayMu.Unlock()
						break
					}
					tip := c.trayPendingTip
					hasAttn := c.trayPendingAttn
					c.trayPendingDirty = false
					c.trayMu.Unlock()

					mygo.RunOnMain(func() {
						tr := c.tray.Load()
						if tr == nil || c.quitting.Load() {
							return
						}
						tr.SetToolTip(tip)
						if c.lastBadge.Swap(hasAttn) != hasAttn {
							_ = tr.SetIcon(AppIcon(hasAttn), false)
						}
					})
				}
			}
		}()
	})
}

// UpdateTray refreshes the system tray tooltip (separate running / needsMe / review counts) and badge icon (§5.1).
// Coalesced onto a background worker so callers never block waiting on the Win32 main UI thread during modal loops.
func (c *Controller) UpdateTray(running, needsMe, review int) {
	if c == nil || c.quitting.Load() {
		return
	}
	hasAttn := (needsMe + review) > 0
	tip := fmt.Sprintf("星舵 StarHelm · 执行中 %d · 待我处理 %d · 待验收 %d", running, needsMe, review)
	c.mu.Lock()
	unchanged := c.lastTrayTip == tip && c.lastBadge.Load() == hasAttn
	if !unchanged {
		c.lastTrayTip = tip
	}
	c.mu.Unlock()
	if unchanged {
		return
	}
	c.trayMu.Lock()
	c.trayPendingTip = tip
	c.trayPendingAttn = hasAttn
	c.trayPendingDirty = true
	c.trayMu.Unlock()
	if c.tray.Load() == nil {
		return
	}
	c.startTrayWorker()
	select {
	case c.trayNotify <- struct{}{}:
	default:
	}
}

func (c *Controller) popNextEvalEvent() (AppEventPayload, bool) {
	for {
		c.evalMu.Lock()
		if c.evalVisDirty {
			c.evalVisDirty = false
			vis := c.winVisible.Load()
			c.evalMu.Unlock()
			return AppEventPayload{Event: "window:visibility", Payload: map[string]bool{"visible": vis}}, true
		}
		if len(c.evalQueue) > 0 {
			ev := c.evalQueue[0]
			c.evalQueue[0] = AppEventPayload{}
			c.evalQueue = c.evalQueue[1:]
			if len(c.evalQueue) == 0 {
				c.evalQueue = nil
			}
			c.evalMu.Unlock()
			return ev, true
		}
		if c.evalStateChanged {
			c.evalStateChanged = false
			ver := c.evalStateVersion
			c.evalMu.Unlock()
			var p any
			if ver > 0 {
				p = map[string]uint64{"v": ver}
			}
			return AppEventPayload{Event: "state:changed", Payload: p}, true
		}
		if len(c.evalScreenOrder) > 0 {
			pickIdx := 0
			if c.evalFocusedTask != "" {
				for i, id := range c.evalScreenOrder {
					if id == c.evalFocusedTask {
						pickIdx = i
						break
					}
				}
			}
			tid := c.evalScreenOrder[pickIdx]
			copy(c.evalScreenOrder[pickIdx:], c.evalScreenOrder[pickIdx+1:])
			c.evalScreenOrder[len(c.evalScreenOrder)-1] = ""
			c.evalScreenOrder = c.evalScreenOrder[:len(c.evalScreenOrder)-1]
			if len(c.evalScreenOrder) == 0 {
				c.evalScreenOrder = nil
			}
			entry, ok := c.evalScreens[tid]
			delete(c.evalScreens, tid)
			c.evalMu.Unlock()
			if !ok || entry.payload == nil {
				continue
			}
			if entry.prepend {
				entry.payload["prepend"] = true
			}
			return AppEventPayload{Event: "task:screen", Payload: entry.payload}, true
		}
		if len(c.evalChatStreamOrder) > 0 {
			sid := c.evalChatStreamOrder[0]
			copy(c.evalChatStreamOrder, c.evalChatStreamOrder[1:])
			c.evalChatStreamOrder[len(c.evalChatStreamOrder)-1] = ""
			c.evalChatStreamOrder = c.evalChatStreamOrder[:len(c.evalChatStreamOrder)-1]
			if len(c.evalChatStreamOrder) == 0 {
				c.evalChatStreamOrder = nil
			}
			ev, ok := c.evalChatStreams[sid]
			delete(c.evalChatStreams, sid)
			c.evalMu.Unlock()
			if !ok {
				continue
			}
			return ev, true
		}
		if len(c.evalSteps) > 0 {
			ev := c.evalSteps[0]
			c.evalSteps[0] = AppEventPayload{}
			c.evalSteps = c.evalSteps[1:]
			if len(c.evalSteps) == 0 {
				c.evalSteps = nil
			}
			c.evalMu.Unlock()
			return ev, true
		}
		c.evalMu.Unlock()
		return AppEventPayload{}, false
	}
}

func (c *Controller) startEvalWorker() {
	c.evalOnce.Do(func() {
		go func() {
			for range c.evalNotify {
				for {
					if c.quitting.Load() {
						return
					}
					ev, ok := c.popNextEvalEvent()
					if !ok {
						break
					}
					win := c.window.Load()
					if win != nil && !win.IsDestroyed() && (c.winVisible.Load() || ev.Event != "state:changed") {
						_ = appEvent.Emit(win, ev)
					}
					if shouldForwardEventToWidget(ev.Event) {
						if ww := c.widgetWin.Load(); ww != nil && !ww.IsDestroyed() && c.widgetTrusted.Load() {
							_ = appEvent.Emit(ww, ev)
						}
						isDetailDataEv := ev.Event == "state:changed" || ev.Event == "tasks:incoming" || ev.Event == "task:due-reminder"
						if wd := c.widgetDetailWin.Load(); wd != nil && !wd.IsDestroyed() && c.widgetDetailTrusted.Load() && (c.widgetDetailOpenFlag.Load() || !isDetailDataEv) {
							_ = appEvent.Emit(wd, ev)
						}
						if wc := c.widgetCreateWin.Load(); wc != nil && !wc.IsDestroyed() && c.widgetCreateTrusted.Load() && (ev.Event == "widget:config" || ev.Event == "sync:status") {
							_ = appEvent.Emit(wc, ev)
						}
						if wdp := c.widgetDispatchWin.Load(); wdp != nil && !wdp.IsDestroyed() && c.widgetDispatchTrusted.Load() && c.widgetDispatchOpenFlag.Load() && (ev.Event == "widget:config" || ev.Event == "sync:status") {
							_ = appEvent.Emit(wdp, ev)
						}
					}
				}
			}
		}()
	})
}

// PushEvent delivers real-time JSON events from Go backend straight into the embedded WebView2 UI
// using a prioritized coalescing worker: critical control events are never dropped, `state:changed`
// and per-task `task:screen` frames coalesce to latest-wins (preserving `prepend: true`), and noisy stream pushes skip hidden windows.
// IsWindowVisible reports whether the main desktop window is currently shown (not hidden to tray or minimized).
func (c *Controller) IsWindowVisible() bool {
	return c != nil && c.winVisible.Load()
}

// IsWindowActiveForeground reports whether the window is both visible and actively focused
// (guaranteeing it is not occluded, locked, or on another virtual desktop before deferring incoming sound to WebView2).
func (c *Controller) IsWindowActiveForeground() bool {
	return c != nil && c.winVisible.Load() && c.winFocused.Load()
}

// MarkVisible self-heals window visibility state when active UI RPCs prove the window is visible.
func (c *Controller) MarkVisible() {
	if c == nil {
		return
	}
	if !c.winVisible.Swap(true) {
		c.notifyVisibilityRestored()
	}
}

func toUint64Any(v any) uint64 {
	switch n := v.(type) {
	case uint64:
		return n
	case int64:
		if n > 0 {
			return uint64(n)
		}
	case int:
		if n > 0 {
			return uint64(n)
		}
	case float64:
		if n > 0 {
			return uint64(n)
		}
	}
	return 0
}

func toIntAny(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case uint64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

func applyScreenLineDelta(screen string, keepLines int, tail string) string {
	if keepLines <= 0 {
		return tail
	}
	pos := 0
	nlSeen := 0
	for nlSeen < keepLines {
		idx := strings.IndexByte(screen[pos:], '\n')
		if idx < 0 {
			return screen + "\n" + tail
		}
		pos += idx + 1
		nlSeen++
	}
	return screen[:pos] + tail
}

func mergeScreenLineDeltas(prevKeep int, prevTail string, nextKeep int, nextTail string) (int, string) {
	if nextKeep <= prevKeep {
		return nextKeep, nextTail
	}
	needFromPrev := nextKeep - prevKeep
	return prevKeep, applyScreenLineDelta(prevTail, needFromPrev, nextTail)
}

func cloneScreenPayload(payload any) map[string]any {
	switch m := payload.(type) {
	case map[string]any:
		copied := make(map[string]any, len(m))
		for k, v := range m {
			copied[k] = v
		}
		return copied
	case map[string]string:
		copied := make(map[string]any, len(m))
		for k, v := range m {
			copied[k] = v
		}
		return copied
	default:
		return nil
	}
}

func (c *Controller) enqueueTaskScreen(payload any) bool {
	key := "_default"
	var (
		incomingPrepend  bool
		incomingDockOnly bool
		incomingDelta    bool
		inSeq            uint64
		inBase           uint64
		inKeepLines      int
		inTail           string
		inMainHash       string
		inSummary        string
		inSeqVal         any
	)
	switch m := payload.(type) {
	case map[string]any:
		if len(m) == 0 {
			return false
		}
		if id, _ := m["taskId"].(string); id != "" {
			key = id
		}
		incomingPrepend, _ = m["prepend"].(bool)
		incomingDockOnly, _ = m["dockOnly"].(bool)
		incomingDelta, _ = m["delta"].(bool)
		inSeqVal = m["seq"]
		inSeq = toUint64Any(inSeqVal)
		inBase = toUint64Any(m["baseSeq"])
		inKeepLines = toIntAny(m["keepLines"])
		inTail, _ = m["tail"].(string)
		inMainHash, _ = m["mainHash"].(string)
		inSummary, _ = m["summary"].(string)
	case map[string]string:
		if len(m) == 0 {
			return false
		}
		if id := m["taskId"]; id != "" {
			key = id
		}
		inSummary = m["summary"]
		inMainHash = m["mainHash"]
	default:
		return false
	}

	c.evalMu.Lock()
	prev, exists := c.evalScreens[key]
	prevDockOnly := false
	prevDelta := false
	var prevSeq uint64
	if exists && prev.payload != nil {
		prevDockOnly, _ = prev.payload["dockOnly"].(bool)
		prevDelta, _ = prev.payload["delta"].(bool)
		prevSeq = toUint64Any(prev.payload["seq"])
	}
	// Drop stale out-of-order frames BEFORE cloning the payload map.
	if exists && prev.payload != nil && !prevDockOnly && !incomingDockOnly && inSeq > 0 && prevSeq > 0 && inSeq < prevSeq {
		c.evalMu.Unlock()
		return true
	}
	if exists && prev.payload != nil && !prevDockOnly && incomingDockOnly {
		// NEVER let a lightweight dockOnly tick overwrite and discard a queued FULL or DELTA screen frame!
		if inSummary != "" {
			prev.payload["summary"] = inSummary
		}
		c.evalScreens[key] = queuedScreen{
			payload: prev.payload,
			prepend: prev.prepend || incomingPrepend,
		}
		c.evalMu.Unlock()
		return true
	}
	if !exists {
		c.evalScreenOrder = append(c.evalScreenOrder, key)
	}
	if exists && prev.payload != nil && !prevDockOnly && !prevDelta && incomingDelta {
		// Fold incoming line-delta directly onto queued FULL screen frame when seq matches!
		if prevSeq > 0 && inBase == prevSeq {
			if prevScr, ok := prev.payload["screen"].(string); ok {
				prev.payload["screen"] = applyScreenLineDelta(prevScr, inKeepLines, inTail)
				prev.payload["seq"] = inSeqVal
				if inMainHash != "" {
					prev.payload["mainHash"] = inMainHash
				} else {
					delete(prev.payload, "mainHash")
				}
				if inSummary != "" {
					prev.payload["summary"] = inSummary
				}
				c.evalScreens[key] = queuedScreen{
					payload: prev.payload,
					prepend: prev.prepend || incomingPrepend,
				}
			} else {
				c.evalScreens[key] = queuedScreen{payload: cloneScreenPayload(payload), prepend: false}
			}
		} else {
			// Do NOT discard a queued FULL frame for a mismatched delta; keep the FULL frame intact!
			c.evalScreens[key] = prev
		}
	} else if exists && prev.payload != nil && prevDelta && incomingDelta {
		// Merge two consecutive queued line-deltas into a single valid delta preserving prev.baseSeq!
		if prevSeq > 0 && inBase == prevSeq {
			prevTail, _ := prev.payload["tail"].(string)
			mk, mt := mergeScreenLineDeltas(toIntAny(prev.payload["keepLines"]), prevTail, inKeepLines, inTail)
			prev.payload["keepLines"] = mk
			prev.payload["tail"] = mt
			prev.payload["seq"] = inSeqVal
			if inMainHash != "" {
				prev.payload["mainHash"] = inMainHash
			} else {
				delete(prev.payload, "mainHash")
			}
			if inSummary != "" {
				prev.payload["summary"] = inSummary
			}
			c.evalScreens[key] = queuedScreen{
				payload: prev.payload,
				prepend: false,
			}
		} else {
			c.evalScreens[key] = queuedScreen{payload: cloneScreenPayload(payload), prepend: false}
		}
	} else {
		c.evalScreens[key] = queuedScreen{
			payload: cloneScreenPayload(payload),
			prepend: !incomingDelta && (prev.prepend || incomingPrepend),
		}
	}
	c.evalMu.Unlock()
	return true
}

func (c *Controller) enqueueChatStream(payload any) {
	key := "_default"
	switch m := payload.(type) {
	case map[string]any:
		if id, _ := m["sessionId"].(string); id != "" {
			key = id
		}
	case map[string]string:
		if id := m["sessionId"]; id != "" {
			key = id
		}
	}
	c.evalMu.Lock()
	if c.evalChatStreams == nil {
		c.evalChatStreams = map[string]AppEventPayload{}
	}
	if _, exists := c.evalChatStreams[key]; !exists {
		c.evalChatStreamOrder = append(c.evalChatStreamOrder, key)
	}
	c.evalChatStreams[key] = AppEventPayload{Event: "chat:stream", Payload: payload}
	c.evalMu.Unlock()
}

// SetFocusedTask prioritizes queued task:screen IPC pushes for the currently focused task.
func (c *Controller) SetFocusedTask(taskID string) {
	if c == nil {
		return
	}
	c.evalMu.Lock()
	c.evalFocusedTask = strings.TrimSpace(taskID)
	c.evalMu.Unlock()
}

func (c *Controller) PushEvent(event string, payload any) {
	if c.quitting.Load() {
		return
	}
	win := c.window.Load()
	if (win == nil || win.IsDestroyed()) && !c.IsWidgetOpen() {
		return
	}
	// Fast path: stream native PTY chunks over mygo.Event (fire-and-forget batched enqueue, zero CDP round-trip!).
	if event == "task:pty" {
		if win == nil || win.IsDestroyed() || !c.winVisible.Load() {
			return
		}
		if m, ok := payload.(map[string]any); ok {
			tid, _ := m["taskId"].(string)
			data, _ := m["data"].(string)
			seq, _ := m["seq"].(uint64)
			reset, _ := m["reset"].(bool)
			if tid != "" && (data != "" || reset) {
				_ = ptyChunkEvent.Emit(win, PtyChunkPayload{
					TaskID: tid,
					Seq:    seq,
					Data:   data,
					Reset:  reset,
				})
			}
		}
		return
	}
	// While hidden/minimized, skip noisy incremental stream pushes; keep state:changed flowing if desktop widget is open!
	if !c.winVisible.Load() && (event == "task:step" || event == "task:screen" || event == "chat:stream" || (event == "state:changed" && !c.IsWidgetOpen())) {
		return
	}
	c.startEvalWorker()
	if event == "window:visibility" {
		// Always coalesce visibility notifications to latest live c.winVisible so a stale {visible:false}
		// queued during minimize/hide can NEVER race and freeze a restored/visible window!
		c.evalMu.Lock()
		c.evalVisDirty = true
		c.evalMu.Unlock()
		select {
		case c.evalNotify <- struct{}{}:
		default:
		}
		return
	}
	if event == "state:changed" {
		var ver uint64
		switch m := payload.(type) {
		case map[string]uint64:
			ver = m["v"]
		case map[string]any:
			switch v := m["v"].(type) {
			case uint64:
				ver = v
			case int:
				if v > 0 {
					ver = uint64(v)
				}
			}
		}
		if payload == nil || ver > 0 {
			c.evalMu.Lock()
			c.evalStateChanged = true
			if ver > c.evalStateVersion {
				c.evalStateVersion = ver
			}
			c.evalMu.Unlock()
			select {
			case c.evalNotify <- struct{}{}:
			default:
			}
			return
		}
	}
	if event == "task:screen" {
		if c.enqueueTaskScreen(payload) {
			select {
			case c.evalNotify <- struct{}{}:
			default:
			}
		}
		return
	}
	if event == "chat:stream" {
		c.enqueueChatStream(payload)
		select {
		case c.evalNotify <- struct{}{}:
		default:
		}
		return
	}
	ev := AppEventPayload{Event: event, Payload: payload}
	c.evalMu.Lock()
	switch event {
	case "task:step":
		if len(c.evalSteps) >= 64 {
			c.evalSteps[0] = AppEventPayload{}
			c.evalSteps = c.evalSteps[1:]
		}
		c.evalSteps = append(c.evalSteps, ev)
	default:
		if len(c.evalQueue) >= 256 {
			c.evalQueue[0] = AppEventPayload{}
			c.evalQueue = c.evalQueue[1:]
		}
		c.evalQueue = append(c.evalQueue, ev)
	}
	c.evalMu.Unlock()
	select {
	case c.evalNotify <- struct{}{}:
	default:
	}
}

// PickFile opens a native Windows file dialog and returns the selected path (empty if cancelled).
func (c *Controller) PickFile(ctx context.Context, title string) (string, error) {
	win := c.window.Load()
	if win == nil || win.IsDestroyed() {
		return "", errors.New("主窗口未就绪")
	}
	if !c.dialogBusy.CompareAndSwap(false, true) {
		return "", errors.New("已有文件选择框打开")
	}
	defer c.dialogBusy.Store(false)
	if title == "" {
		title = "选择要附加的文件"
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Title: title})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// PickFolder opens a native Windows directory dialog for adding a code repo or non-code folder.
// Automatically parents to the calling widget window when invoked from a widget pane so the main window stays hidden!
func (c *Controller) PickFolder(ctx context.Context, title string) (string, error) {
	if c.quitting.Load() {
		return "", errors.New("应用正在退出")
	}
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	var parent *mygo.Window
	isWdpOwner := false
	if page := mygo.CallerPage(ctx); page != nil {
		wdp := c.widgetDispatchWin.Load()
		if wdp != nil && !wdp.IsDestroyed() && wdp.Page() == page {
			if !c.widgetDispatchOpenFlag.Load() {
				return "", nil
			}
			parent = wdp
			isWdpOwner = true
		}
		if parent == nil {
			for _, cand := range []*mygo.Window{
				c.widgetCreateWin.Load(),
				c.widgetDetailWin.Load(),
				c.widgetWin.Load(),
			} {
				if cand != nil && !cand.IsDestroyed() && cand.Page() == page {
					parent = cand
					break
				}
			}
		}
	}
	if parent == nil {
		parent = c.window.Load()
	}
	if parent == nil || parent.IsDestroyed() {
		return "", errors.New("窗口未就绪")
	}
	if !c.dialogBusy.CompareAndSwap(false, true) {
		return "", errors.New("已有目录选择框打开")
	}
	if isWdpOwner {
		c.widgetDispatchDialogOpen.Store(true)
	}
	defer func() {
		if isWdpOwner {
			c.widgetDispatchDialogOpen.Store(false)
			c.widgetMu.Lock()
			stillClosed := !c.widgetDispatchOpen
			closeGen := c.widgetDispatchGen
			c.widgetMu.Unlock()
			if stillClosed {
				c.hideWidgetDispatchOnMain(closeGen, false)
			}
		}
		c.dialogBusy.Store(false)
	}()
	if title == "" {
		title = "选择本地代码仓库或工作目录"
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: parent, Title: title, Directory: true})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

type bridge struct {
	ctrl *Controller
	call func(context.Context, string, json.RawMessage) (any, error)
}

func (b bridge) Call(ctx context.Context, action string, payload json.RawMessage) (any, error) {
	win := b.ctrl.window.Load()
	wWin := b.ctrl.widgetWin.Load()
	wdWin := b.ctrl.widgetDetailWin.Load()
	wcWin := b.ctrl.widgetCreateWin.Load()
	wlWin := b.ctrl.widgetLightboxWin.Load()
	wdpWin := b.ctrl.widgetDispatchWin.Load()
	page := mygo.CallerPage(ctx)
	isMain := page != nil && win != nil && page == win.Page() && b.ctrl.pageTrusted.Load()
	isWidget := page != nil && wWin != nil && page == wWin.Page() && b.ctrl.widgetTrusted.Load()
	isDetailWidget := page != nil && wdWin != nil && page == wdWin.Page() && b.ctrl.widgetDetailTrusted.Load()
	isCreateWidget := page != nil && wcWin != nil && page == wcWin.Page() && b.ctrl.widgetCreateTrusted.Load()
	isLightboxWidget := page != nil && wlWin != nil && page == wlWin.Page() && b.ctrl.widgetLightboxTrusted.Load()
	isDispatchWidget := page != nil && wdpWin != nil && page == wdpWin.Page() && b.ctrl.widgetDispatchTrusted.Load()
	if !isMain && !isWidget && !isDetailWidget && !isCreateWidget && !isLightboxWidget && !isDispatchWidget {
		return nil, errors.New("desktop: bridge restricted to embedded StarHelm UI")
	}
	return b.call(ctx, action, payload)
}

func isFrontendURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return false
	}
	return (u.Scheme == "mygo" && u.Host == "localhost") || (u.Scheme == "http" && u.Host == "mygo.localhost")
}

// Run owns the MyGo native event loop on the main OS thread.
func (c *Controller) Run(assets fs.FS, opts Options, call func(context.Context, string, json.RawMessage) (any, error)) error {
	if assets == nil || call == nil {
		return errors.New("desktop: assets and call callback required")
	}
	c.SetTrayBehavior(opts.MinimizeToTray, opts.CloseToTray)
	c.winVisible.Store(!opts.StartSilent)
	c.winFocused.Store(!opts.StartSilent)
	c.mu.Lock()
	c.onBeforeExit = opts.OnBeforeExit
	c.onSessionEnding = opts.OnSessionEnding
	c.mu.Unlock()
	c.mainBoundsMu.Lock()
	c.mainBounds = opts.MainBounds
	if opts.MainBounds.HasBounds {
		c.lastSavedMainBounds = opts.MainBounds
	} else {
		c.lastSavedMainBounds = MainWindowBounds{}
	}
	c.onMainBounds = opts.OnMainBounds
	c.mainBoundsMu.Unlock()
	c.mainPendingMax.Store(false)
	c.mainWinReady.Store(false)
	c.widgetMu.Lock()
	c.widgetCfg = opts.Widget
	c.widgetDetailW = clampDetailWidthDIP(opts.Widget.DrawerWidth)
	if opts.Widget.CreateWidth >= 480 {
		c.widgetCreateUserW = opts.Widget.CreateWidth
	}
	if opts.Widget.CreateHeight >= 420 {
		c.widgetCreateUserH = opts.Widget.CreateHeight
	}
	if opts.Widget.HasCreateBounds {
		c.widgetCreateUserX = opts.Widget.CreateX
		c.widgetCreateUserY = opts.Widget.CreateY
		c.widgetCreateHasPos = true
	}
	if opts.Widget.DispatchWidth >= 560 {
		c.widgetDispatchUserW = opts.Widget.DispatchWidth
	}
	if opts.Widget.DispatchHeight >= 460 {
		c.widgetDispatchUserH = opts.Widget.DispatchHeight
	}
	if opts.Widget.HasDispatchBounds {
		c.widgetDispatchUserX = opts.Widget.DispatchX
		c.widgetDispatchUserY = opts.Widget.DispatchY
		c.widgetDispatchHasPos = true
	}
	c.onToggleWidget = opts.OnToggleWidget
	c.onWidgetBounds = opts.OnWidgetBounds
	c.onWidgetDetailWidth = opts.OnWidgetDetailWidth
	c.onWidgetCreateBounds = opts.OnWidgetCreateBounds
	c.onWidgetDispatchBounds = opts.OnWidgetDispatchBounds
	c.onWidgetClosed = opts.OnWidgetClosed
	c.widgetMu.Unlock()

	prepareWebViewUserData("星舵 StarHelm")
	mygo.App.SetName("星舵 StarHelm")
	mygo.SetFrontend(assets)
	mygo.BindAs("StarHelm", bridge{ctrl: c, call: call})

	var startupErr error
	mygo.App.OnActivate(func(hasVisibleWindows bool) {
		if !hasVisibleWindows {
			c.ShowAndFocus()
		}
	})
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		// Intercept macOS Cmd+Q / Dock Quit when active agents are running so users get the quit confirmation modal.
		if !c.quitting.Load() && (e == nil || !e.SessionEnding) && opts.OnBeforeExit != nil && !opts.OnBeforeExit() {
			if e != nil {
				e.PreventDefault()
			}
			c.ShowAndFocus()
			c.PushEvent("app:quit-prompt", nil)
			return
		}
		c.quitting.Store(true)
		c.pageTrusted.Store(false)
		c.widgetTrusted.Store(false)
		c.widgetDetailTrusted.Store(false)
		c.widgetCreateTrusted.Store(false)
		c.widgetLightboxTrusted.Store(false)
		c.widgetDispatchTrusted.Store(false)
		c.widgetDispatchOpenFlag.Store(false)
		c.widgetDispatchDragGen.Store(0)
		select {
		case c.evalNotify <- struct{}{}:
		default:
		}
		select {
		case c.trayNotify <- struct{}{}:
		default:
		}
	})
	mygo.App.OnWillQuit(func(e *mygo.QuitEvent) {
		c.quitting.Store(true)
		c.hotkeyMu.Lock()
		if hk := c.hotkey.Swap(nil); hk != nil {
			hk.Stop()
		}
		c.hotkeyMu.Unlock()
		c.mu.Lock()
		rmHook := c.removeSessionEnd
		c.removeSessionEnd = nil
		c.mu.Unlock()
		if rmHook != nil {
			rmHook()
		}
		// Flush main & widget geometry BEFORE triggerSessionEnd cancels ctx and closes SQLite!
		c.flushMainWindowGeometryMain(true)
		c.flushWidgetGeometryMain(true)
		if e != nil && e.SessionEnding {
			c.triggerSessionEnd()
		}
		c.widgetTrusted.Store(false)
		c.widgetDetailTrusted.Store(false)
		c.widgetCreateTrusted.Store(false)
		c.widgetLightboxTrusted.Store(false)
		c.widgetDispatchTrusted.Store(false)
		c.widgetDispatchOpenFlag.Store(false)
		c.widgetMu.Lock()
		c.widgetDispatchGen++
		if c.widgetDispatchHideTmr != nil {
			c.widgetDispatchHideTmr.Stop()
			c.widgetDispatchHideTmr = nil
		}
		if c.widgetDispatchStopCh != nil {
			close(c.widgetDispatchStopCh)
			c.widgetDispatchStopCh = nil
		}
		c.widgetMu.Unlock()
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
		if w := c.window.Swap(nil); w != nil && !w.IsDestroyed() {
			w.Destroy()
		}
		if tr := c.tray.Swap(nil); tr != nil {
			tr.Destroy()
		}
	})

	mygo.App.WhenReady(func() {
		applyThemeSource(opts.ColorMode)
		vib := vibrancyFor(opts.GlassEnabled, opts.BlurStrength)
		preload := bridgeScript
		if opts.StartSilent {
			preload = preload + "\n;(function(){try{document.documentElement.dataset.winHidden='true';}catch(e){}})();"
		}
		initW, initH := defaultMainWidth, defaultMainHeight
		var restoreRect mygo.Rectangle
		hasRestoreRect := false
		if opts.MainBounds.HasBounds {
			if rx, ry, rw, rh, ok := clampMainWindowBoundsDIP(opts.MainBounds); ok {
				initW, initH = rw, rh
				restoreRect = mygo.Rectangle{X: rx, Y: ry, Width: rw, Height: rh}
				hasRestoreRect = true
				c.mainBoundsMu.Lock()
				c.mainBounds = MainWindowBounds{
					X:         rx,
					Y:         ry,
					Width:     rw,
					Height:    rh,
					HasBounds: true,
					Maximized: opts.MainBounds.Maximized,
				}
				c.mainBoundsMu.Unlock()
				if opts.MainBounds.Maximized {
					c.mainPendingMax.Store(true)
				}
			}
		}
		// Transparent: true + omitted BackgroundColor puts the window in WS_EX_NOREDIRECTIONBITMAP
		// with RGBA(0,0,0,0) WebView2 default background so Windows 11 DWM Acrylic/Mica blur shines through at 0%-100%!
		winOpts := mygo.WindowOptions{
			Title:             "星舵 StarHelm",
			Width:             initW,
			Height:            initH,
			MinWidth:          minMainWidth,
			MinHeight:         minMainHeight,
			TitleBarStyle:     mygo.TitleBarHidden,
			TitleBarHeight:    40,
			HideWindowButtons: runtime.GOOS != "darwin",
			Transparent:       true,
			Vibrancy:          vib,
			Hidden:            true,
			Page: mygo.PageOptions{
				PreloadScript: preload,
				DevTools:      mygo.DevToolsDisabled,
			},
		}
		if runtime.GOOS == "darwin" {
			// Vertically center macOS's 12px traffic lights inside StarHelm's 40px custom titlebar.
			winOpts.TrafficLightPosition = &mygo.Point{X: 14, Y: 14}
		}
		win, err := createWindowSafe(winOpts)
		if err != nil {
			startupErr = err
			mygo.App.Quit()
			return
		}
		if hasRestoreRect {
			// Always restore via SetBounds while hidden (avoiding WindowOptions X=0,Y=0 auto-centering).
			// Apply a second pass if a cross-DPI monitor jump adjusted dimensions on Windows Per-Monitor DPI v2.
			win.SetBounds(restoreRect)
			got := win.Bounds()
			if absInt(got.X-restoreRect.X) > 2 || absInt(got.Y-restoreRect.Y) > 2 ||
				absInt(got.Width-restoreRect.Width) > 2 || absInt(got.Height-restoreRect.Height) > 2 {
				win.SetBounds(restoreRect)
			}
		} else {
			if b := win.Bounds(); isValidMainBoundsRect(b) {
				c.mainBoundsMu.Lock()
				c.mainBounds = MainWindowBounds{
					X:         b.X,
					Y:         b.Y,
					Width:     b.Width,
					Height:    b.Height,
					HasBounds: true,
				}
				c.mainBoundsMu.Unlock()
			}
		}
		win.SetActiveAppearance(true)
		if runtime.GOOS == "windows" {
			setPersistentBackdropHook(win.NativeHandle(), vib != mygo.VibrancyNone)
		}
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
			if c.closeToTray.Load() {
				e.PreventDefault()
				c.flushMainWindowGeometryMain(false)
				win.Hide()
				return
			}
			if opts.OnBeforeExit != nil && !opts.OnBeforeExit() {
				e.PreventDefault()
				c.PushEvent("app:quit-prompt", nil)
				return
			}
			c.flushMainWindowGeometryMain(true)
		})
		win.OnMove(func() {
			c.recordMainNormalBoundsOnMain(win)
			c.scheduleMainBoundsSave(300 * time.Millisecond)
		})
		win.OnResize(func() {
			c.recordMainNormalBoundsOnMain(win)
			c.scheduleMainBoundsSave(300 * time.Millisecond)
		})
		win.OnMaximize(func() {
			c.scheduleMainBoundsSave(80 * time.Millisecond)
		})
		win.OnUnmaximize(func() {
			c.scheduleMainBoundsSave(120 * time.Millisecond)
		})
		win.OnMinimize(func() {
			c.winVisible.Store(false)
			c.winFocused.Store(false)
			c.PushEvent("window:visibility", map[string]bool{"visible": false})
			if c.minimizeToTray.Load() {
				win.Hide()
			}
		})
		win.OnRestore(func() {
			c.winVisible.Store(true)
			c.notifyVisibilityRestored()
			c.PushEvent("window:visibility", map[string]bool{"visible": true})
		})
		win.OnHide(func() {
			c.winVisible.Store(false)
			c.winFocused.Store(false)
			c.PushEvent("window:visibility", map[string]bool{"visible": false})
		})
		win.OnShow(func() {
			c.winVisible.Store(true)
			c.notifyVisibilityRestored()
			c.PushEvent("window:visibility", map[string]bool{"visible": true})
		})
		win.OnFocus(func() {
			c.winFocused.Store(true)
			if !c.winVisible.Swap(true) {
				c.notifyVisibilityRestored()
			}
			c.PushEvent("window:visibility", map[string]bool{"visible": true})
		})
		win.OnBlur(func() {
			c.winFocused.Store(false)
		})
		win.OnFileDrop(func(e *mygo.FileDropEvent) {
			if IsNativeFileDragActive() {
				return
			}
			if len(e.Paths) > 0 {
				c.RegisterDroppedPaths(e.Paths)
				c.PushEvent("window:filedrop", map[string]any{"paths": e.Paths})
			}
		})

		var showOnce sync.Once
		var shown atomic.Bool
		var fallbackTimer atomic.Pointer[time.Timer]
		showMain := func() {
			showOnce.Do(func() {
				shown.Store(true)
				if t := fallbackTimer.Swap(nil); t != nil {
					t.Stop()
				}
				if c.quitting.Load() {
					return
				}
				if opts.StartSilent && !c.pendingShow.Swap(false) {
					return
				}
				mygo.RunOnMain(func() {
					if c.quitting.Load() {
						return
					}
					w := c.window.Load()
					c.revealMainWindowOnMain(w)
				})
			})
		}
		// Keep window hidden until WebView2 finishes painting the first frame so Windows never flashes
		// an empty dark/black pre-paint frame on cold startup (with a 1.5s safety fallback).
		win.OnReadyToShow(showMain)

		c.window.Store(win)
		removeHook := installSessionEndHook(win.NativeHandle(), func() {
			c.quitting.Store(true)
			// Flush main & widget geometry FIRST while SQLite is still open, then run bounded shutdown & ForceQuit.
			c.flushMainWindowGeometryMain(true)
			c.flushWidgetGeometryMain(true)
			c.triggerSessionEnd()
			c.ForceQuit()
		})
		c.mu.Lock()
		c.removeSessionEnd = removeHook
		c.mu.Unlock()
		c.pageTrusted.Store(true)
		// Kick off WebView2 navigation FIRST so HTML/JS/CSS parsing runs in parallel with tray & hotkey setup!
		if err := win.Page().LoadURL(frontendURL); err != nil {
			c.pageTrusted.Store(false)
			startupErr = fmt.Errorf("desktop: load frontend: %w", err)
			mygo.App.Quit()
			return
		}
		if !opts.StartSilent || c.pendingShow.Load() {
			t := time.AfterFunc(1500*time.Millisecond, showMain)
			fallbackTimer.Store(t)
			if shown.Load() {
				if prev := fallbackTimer.Swap(nil); prev != nil {
					prev.Stop()
				}
			}
		}

		icon := AppIcon(false)
		// On Windows, let the HWND & Taskbar natively use the multi-resolution RT_GROUP_ICON #1
		// embedded in StarHelm.exe (16..256px) instead of overriding with a single-size stretched PNG.
		if runtime.GOOS != "windows" {
			_ = win.SetIcon(icon)
		}

		tr, err := mygo.NewTray(mygo.TrayOptions{
			ID:      "starhelm",
			ToolTip: "星舵 StarHelm",
			Icon:    icon,
			Menu: mygo.NewMenu([]*mygo.MenuItem{
				{Label: "打开星舵主面板", Click: func(*mygo.MenuItem, *mygo.Window) { c.ShowAndFocus() }},
				{Label: "极速捕获待办", Click: func(*mygo.MenuItem, *mygo.Window) {
					c.ShowAndFocus()
					c.PushEvent("quick_capture:open", nil)
				}},
				{Label: "切换桌面便签小组件", Click: func(*mygo.MenuItem, *mygo.Window) {
					if opts.OnToggleWidget != nil {
						go opts.OnToggleWidget()
					}
				}},
				{Label: "立即同步来源", Click: func(*mygo.MenuItem, *mygo.Window) {
					if opts.OnSyncTray != nil {
						go opts.OnSyncTray()
					}
				}},
				{Label: "切换免打扰模式", Click: func(*mygo.MenuItem, *mygo.Window) {
					if opts.OnToggleDND != nil {
						go opts.OnToggleDND()
					}
				}},
				{Label: "外观与系统设置", Click: func(*mygo.MenuItem, *mygo.Window) {
					c.ShowAndFocus()
					c.PushEvent("app:open-settings", nil)
				}},
				mygo.Separator(),
				{Label: "退出星舵程序", Click: func(*mygo.MenuItem, *mygo.Window) { c.RequestQuit() }},
			}),
		})
		if err != nil {
			log.Printf("StarHelm tray: %v", err)
		} else {
			tr.OnClick(func() { c.ShowAndFocus() })
			c.tray.Store(tr)
			c.trayMu.Lock()
			hasPendingTray := c.trayPendingDirty
			c.trayMu.Unlock()
			if hasPendingTray {
				c.startTrayWorker()
				select {
				case c.trayNotify <- struct{}{}:
				default:
				}
			}
		}
		if hkSpec := strings.TrimSpace(opts.QuickCaptureHotkey); hkSpec != "" {
			c.SetQuickCaptureHotkey(hkSpec)
		}

		if opts.Widget.Enabled {
			wOpts := opts.Widget
			time.AfterFunc(450*time.Millisecond, func() {
				if !c.quitting.Load() {
					c.OpenWidget(wOpts)
				}
			})
		}
	})

	err := mygo.App.Run()
	return errors.Join(startupErr, err)
}

// SetQuickCaptureHotkey (re)registers the OS-level quick-capture shortcut cleanly.
func (c *Controller) SetQuickCaptureHotkey(spec string) {
	if c == nil {
		return
	}
	c.hotkeyMu.Lock()
	defer c.hotkeyMu.Unlock()
	if prev := c.hotkey.Swap(nil); prev != nil {
		prev.Stop()
	}
	if c.quitting.Load() {
		return
	}
	spec = strings.TrimSpace(spec)
	if spec == "" || strings.EqualFold(spec, "off") || strings.EqualFold(spec, "none") {
		return
	}
	hk, err := StartGlobalHotkey(spec, func() {
		c.ShowAndFocus()
		c.PushEvent("quick_capture:open", nil)
	})
	if err != nil {
		log.Printf("StarHelm global hotkey (%s): %v", spec, err)
		return
	}
	c.hotkey.Store(hk)
}

func (c *Controller) triggerSessionEnd() {
	if c == nil {
		return
	}
	c.sessionEndOnce.Do(func() {
		c.mu.Lock()
		fn := c.onSessionEnding
		c.mu.Unlock()
		if fn != nil {
			fn()
		}
	})
}

func createWindowSafe(opts mygo.WindowOptions) (win *mygo.Window, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("desktop: create WebView2 window: %v", r)
		}
	}()
	return mygo.NewWindow(opts), nil
}

func isValidMainBoundsRect(b mygo.Rectangle) bool {
	return b.Width >= minMainWidth && b.Height >= minMainHeight &&
		b.Width <= 10000 && b.Height <= 10000 &&
		b.X > -16000 && b.Y > -16000 &&
		b.X < 32000 && b.Y < 32000
}

func clampMainWindowBoundsDIP(b MainWindowBounds) (int, int, int, int, bool) {
	primary := mygo.Screen.PrimaryDisplay()
	displays := mygo.Screen.Displays()
	return clampMainWindowBoundsAgainstDisplays(b, primary, displays)
}

func clampMainWindowBoundsAgainstDisplays(b MainWindowBounds, primary mygo.Display, displays []mygo.Display) (int, int, int, int, bool) {
	if !b.HasBounds {
		return 0, 0, defaultMainWidth, defaultMainHeight, false
	}
	w := b.Width
	if w <= 0 {
		w = defaultMainWidth
	} else if w < minMainWidth {
		w = minMainWidth
	} else if w > 10000 {
		w = 10000
	}
	h := b.Height
	if h <= 0 {
		h = defaultMainHeight
	} else if h < minMainHeight {
		h = minMainHeight
	} else if h > 10000 {
		h = 10000
	}

	wa := primary.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = primary.Bounds
	}
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	}

	x, y := b.X, b.Y
	if x > -16000 && y > -16000 && x < 32000 && y < 32000 {
		if len(displays) == 0 {
			displays = []mygo.Display{primary}
		}
		bestArea := mygo.Rectangle{}
		bestOverlap := int64(0)
		for _, d := range displays {
			a := d.WorkArea
			if a.Width <= 0 || a.Height <= 0 {
				a = d.Bounds
			}
			if a.Width <= 0 || a.Height <= 0 {
				continue
			}
			ix1 := maxInt(x, a.X)
			iy1 := maxInt(y, a.Y)
			ix2 := minInt(x+w, a.X+a.Width)
			iy2 := minInt(y+h, a.Y+a.Height)
			iw := ix2 - ix1
			ih := iy2 - iy1
			if iw >= 120 && ih >= 80 {
				area := int64(iw) * int64(ih)
				if area > bestOverlap {
					bestOverlap = area
					bestArea = a
				}
			}
		}
		if bestOverlap > 0 {
			cx, cy, cw, ch := clampRectToDisplayWorkArea(x, y, w, h, bestArea)
			return cx, cy, cw, ch, true
		}
	}

	// Saved display was unplugged or coordinates are off-screen: center safely on primary display.
	w = minInt(w, wa.Width)
	h = minInt(h, wa.Height)
	cx := wa.X + maxInt(0, (wa.Width-w)/2)
	cy := wa.Y + maxInt(0, (wa.Height-h)/2)
	return cx, cy, w, h, true
}

func updateMainBoundsFromState(prev MainWindowBounds, rect mygo.Rectangle, maximized, minimized bool) (MainWindowBounds, bool) {
	if minimized {
		return prev, prev.HasBounds
	}
	next := prev
	if maximized {
		next.Maximized = true
		if !next.HasBounds && isValidMainBoundsRect(rect) {
			next.X = rect.X
			next.Y = rect.Y
			next.Width = rect.Width
			next.Height = rect.Height
			next.HasBounds = true
		}
		return next, next.HasBounds
	}
	next.Maximized = false
	if isValidMainBoundsRect(rect) {
		next.X = rect.X
		next.Y = rect.Y
		next.Width = rect.Width
		next.Height = rect.Height
		next.HasBounds = true
	}
	return next, next.HasBounds
}

// revealMainWindowOnMain shows and focuses the main window, applies any pending restored maximize state,
// and arms geometry tracking once initial reveal/maximize events have completed. Must run on the main thread.
func (c *Controller) revealMainWindowOnMain(w *mygo.Window) {
	if c == nil || w == nil || w.IsDestroyed() {
		return
	}
	if w.IsMinimized() {
		w.Restore()
	}
	w.Show()
	if c.mainPendingMax.Swap(false) {
		w.Maximize()
	}
	w.Focus()
	if !c.mainWinReady.Swap(true) {
		if !w.IsMaximized() && !w.IsMinimized() {
			if b := w.Bounds(); isValidMainBoundsRect(b) {
				c.mainBoundsMu.Lock()
				if !c.mainBounds.HasBounds {
					c.mainBounds = MainWindowBounds{
						X:         b.X,
						Y:         b.Y,
						Width:     b.Width,
						Height:    b.Height,
						HasBounds: true,
					}
				}
				c.mainBoundsMu.Unlock()
			}
		}
	}
}

// recordMainNormalBoundsOnMain immediately snapshots normal (unmaximized, unminimized) window bounds in memory
// so maximizing right after a move/resize still preserves the latest normal position/size. Must run on the main thread.
func (c *Controller) recordMainNormalBoundsOnMain(w *mygo.Window) {
	if c == nil || w == nil || w.IsDestroyed() || !c.mainWinReady.Load() || c.quitting.Load() {
		return
	}
	if w.IsMinimized() || w.IsMaximized() {
		return
	}
	b := w.Bounds()
	if !isValidMainBoundsRect(b) {
		return
	}
	c.mainBoundsMu.Lock()
	c.mainBounds.X = b.X
	c.mainBounds.Y = b.Y
	c.mainBounds.Width = b.Width
	c.mainBounds.Height = b.Height
	c.mainBounds.HasBounds = true
	c.mainBounds.Maximized = false
	c.mainBoundsMu.Unlock()
}

func (c *Controller) captureMainBoundsOnMain() (MainWindowBounds, func(MainWindowBounds), bool) {
	if c == nil || !c.mainWinReady.Load() {
		return MainWindowBounds{}, nil, false
	}
	win := c.window.Load()
	live := win != nil && !win.IsDestroyed()
	var (
		minimized bool
		maximized bool
		rect      mygo.Rectangle
	)
	if live {
		minimized = win.IsMinimized()
		maximized = win.IsMaximized()
		if !minimized && !maximized {
			rect = win.Bounds()
		}
	}
	c.mainBoundsMu.Lock()
	next := c.mainBounds
	ok := next.HasBounds
	if live {
		next, ok = updateMainBoundsFromState(c.mainBounds, rect, maximized, minimized)
		if ok {
			c.mainBounds = next
		}
	}
	cb := c.onMainBounds
	shouldSave := ok && cb != nil && next != c.lastSavedMainBounds
	if shouldSave {
		c.lastSavedMainBounds = next
	}
	c.mainBoundsMu.Unlock()
	return next, cb, shouldSave
}

func (c *Controller) scheduleMainBoundsSave(delay time.Duration) {
	if c == nil || !c.mainWinReady.Load() || c.quitting.Load() {
		return
	}
	c.mainBoundsMu.Lock()
	if c.onMainBounds == nil {
		c.mainBoundsMu.Unlock()
		return
	}
	if c.mainBoundTmr != nil {
		c.mainBoundTmr.Stop()
	}
	c.mainBoundTmr = time.AfterFunc(delay, func() {
		mygo.RunOnMain(func() {
			if c.quitting.Load() {
				return
			}
			snap, cb, shouldSave := c.captureMainBoundsOnMain()
			if shouldSave {
				go cb(snap)
			}
		})
	})
	c.mainBoundsMu.Unlock()
}

// flushMainWindowGeometryMain captures live main window geometry and persists it synchronously
// (or asynchronously when syncSave is false) so exiting or hiding right after a move/resize never loses geometry.
// Must be called on the main thread.
func (c *Controller) flushMainWindowGeometryMain(syncSave bool) {
	if c == nil {
		return
	}
	c.mainBoundsMu.Lock()
	if c.mainBoundTmr != nil {
		c.mainBoundTmr.Stop()
		c.mainBoundTmr = nil
	}
	c.mainBoundsMu.Unlock()

	if !c.mainWinReady.Load() {
		return
	}
	snap, cb, shouldSave := c.captureMainBoundsOnMain()
	if !shouldSave {
		return
	}
	if syncSave {
		cb(snap)
	} else {
		go cb(snap)
	}
}
