//go:build !windows

package main

func showFatalDialog(title, msg string) {
	// Already printed to stderr by main().
}
