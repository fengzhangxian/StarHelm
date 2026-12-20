//go:build windows

package sysutil

import "context"

// HydrateUserPATH is a no-op on Windows because GUI applications inherit the full User and System PATH.
func HydrateUserPATH() {}

// HydrateUserPATHFast is a no-op on Windows.
func HydrateUserPATHFast() {}

// WaitUserPATHHydrated is a no-op on Windows.
func WaitUserPATHHydrated(ctx context.Context) {}
