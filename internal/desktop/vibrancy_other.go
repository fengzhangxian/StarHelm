//go:build !windows

package desktop

import "github.com/egoist/mygo"

func setPersistentBackdropHook(uintptr, bool) {}

func applyNativeVibrancy(win *mygo.Window, glassEnabled bool, blurStrength, _ string) {
	if win == nil || win.IsDestroyed() {
		return
	}
	win.SetVibrancy(vibrancyFor(glassEnabled, blurStrength))
}
