//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

const (
	autostartRegPath   = `Software\Microsoft\Windows\CurrentVersion\Run`
	autostartValueName = "StarHelm"
)

// buildAutostartCommandLine formats the Windows Run registry command line using
// CommandLineToArgvW-compatible escaping so spaces, trailing backslashes, and
// embedded quotes in paths or arguments are preserved verbatim.
func buildAutostartCommandLine(exe string, silent bool, extraArgs []string) string {
	parts := []string{syscall.EscapeArg(exe)}
	if silent {
		parts = append(parts, syscall.EscapeArg("--autostart"))
	}
	for _, a := range extraArgs {
		if strings.TrimSpace(a) != "" {
			parts = append(parts, syscall.EscapeArg(a))
		}
	}
	return strings.Join(parts, " ")
}

// SetAutostart configures or cleanly removes the HKCU Run entry for StarHelm (§5.1 / H3).
// When silent is true, appends --autostart so sign-in launches silently into the system tray.
func SetAutostart(enable, silent bool, extraArgs []string) error {
	if !enable {
		key, err := registry.OpenKey(registry.CURRENT_USER, autostartRegPath, registry.SET_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("open autostart registry key: %w", err)
		}
		defer key.Close()
		if err := key.DeleteValue(autostartValueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return fmt.Errorf("delete autostart value: %w", err)
		}
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve StarHelm executable: %w", err)
	}
	cmdLine := buildAutostartCommandLine(filepath.Clean(exe), silent, extraArgs)

	key, _, err := registry.CreateKey(registry.CURRENT_USER, autostartRegPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("create autostart registry key: %w", err)
	}
	defer key.Close()
	if err := key.SetStringValue(autostartValueName, cmdLine); err != nil {
		return fmt.Errorf("write autostart value: %w", err)
	}
	return nil
}

// IsAutostartEnabled reports whether the StarHelm Run registry value currently points to this executable.
func IsAutostartEnabled() (bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, autostartRegPath, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer key.Close()
	val, _, err := key.GetStringValue(autostartValueName)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	return strings.Contains(strings.ToLower(val), strings.ToLower(filepath.Clean(exe))), nil
}
