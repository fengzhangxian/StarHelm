//go:build windows

package sysutil

// HydrateUserPATH is a no-op on Windows because GUI applications inherit the full User and System PATH.
func HydrateUserPATH() {}
