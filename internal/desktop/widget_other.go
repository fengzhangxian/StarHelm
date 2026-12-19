//go:build !windows

package desktop

import "github.com/egoist/mygo"

func applyWidgetNativeStyle(win *mygo.Window, pinMode string) {
	if win == nil || win.IsDestroyed() {
		return
	}
	switch normalizeWidgetPinMode(pinMode) {
	case "topmost":
		win.SetAlwaysOnTop(true)
		win.SetVisibleOnAllWorkspaces(true)
	case "normal":
		win.SetAlwaysOnTop(false)
		win.SetVisibleOnAllWorkspaces(false)
	default:
		win.SetAlwaysOnTop(false)
		win.SetVisibleOnAllWorkspaces(true)
	}
}

type widgetRect struct {
	Left, Top, Right, Bottom int32
}

func showWidgetDispatchNative(win *mygo.Window, noActivate bool) {
	if win == nil || win.IsDestroyed() {
		return
	}
	applyWidgetNativeStyle(win, "topmost")
	win.SetIgnoreMouseEvents(noActivate)
	if noActivate {
		win.ShowInactive()
		return
	}
	win.Show()
	win.Focus()
}

func getWindowPhysicalRectMain(win *mygo.Window) (widgetRect, bool) {
	return widgetRect{}, false
}

func getCursorNormalizedInRect(rc widgetRect) (bool, float64, float64) {
	return false, 0, 0
}

func isLeftMouseButtonDown() bool {
	return false
}

func supportsNativeDispatchTracker() bool {
	return false
}
