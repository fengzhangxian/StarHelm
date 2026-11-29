//go:build !windows && !darwin

package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func linuxAutostartPath() (string, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cfgDir, "autostart", "starhelm.desktop"), nil
}

// SetAutostart configures or removes an XDG autostart desktop entry on Linux.
func SetAutostart(enable, silent bool, extraArgs []string) error {
	p, err := linuxAutostartPath()
	if err != nil {
		return err
	}
	if !enable {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	parts := []string{fmt.Sprintf("%q", filepath.Clean(exe))}
	if silent {
		parts = append(parts, "--autostart")
	}
	for _, a := range extraArgs {
		if strings.TrimSpace(a) != "" {
			parts = append(parts, fmt.Sprintf("%q", a))
		}
	}
	entry := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=StarHelm\nExec=%s\nX-GNOME-Autostart-enabled=true\n", strings.Join(parts, " "))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(entry), 0o644)
}

func IsAutostartEnabled() (bool, error) {
	p, err := linuxAutostartPath()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}
