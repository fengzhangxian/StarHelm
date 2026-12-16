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
