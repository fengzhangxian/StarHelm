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

func clampWidgetBounds(x, y, w, h int, hasBounds bool) (int, int, int, int) {
	if w < 300 {
		w = 380
	}
	if h < 320 {
		h = 620
	}
	if !hasBounds {
		return 980, 72, w, h
	}
	if y < 0 {
		y = 48
	}
	return x, y, w, h
}
