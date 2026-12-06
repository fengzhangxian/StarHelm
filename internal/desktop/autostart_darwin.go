//go:build darwin

package desktop

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const launchAgentLabel = "io.starhelm.app"

func launchAgentPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist"), nil
}

// SetAutostart configures or removes a per-user macOS LaunchAgent plist for StarHelm.
func SetAutostart(enable, silent bool, extraArgs []string) error {
	plistPath, err := launchAgentPath()
	if err != nil {
		return err
	}
	if !enable {
		if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove launch agent: %w", err)
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve StarHelm executable: %w", err)
	}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != "" {
		exe = resolved
	}
	exe = filepath.Clean(exe)
	if strings.HasPrefix(exe, "/Volumes/") || strings.Contains(exe, "/AppTranslocation/") {
		return fmt.Errorf("当前正从临时镜像或隔离路径运行，请先将 StarHelm.app 拖入「应用程序」文件夹后再开启开机自启")
	}
	args := []string{exe}
	if silent {
		args = append(args, "--autostart")
	}
	for _, a := range extraArgs {
		if strings.TrimSpace(a) != "" {
			args = append(args, a)
		}
	}
	var argXML strings.Builder
	for _, a := range args {
		var escBuf strings.Builder
		_ = xml.EscapeText(&escBuf, []byte(a))
		argXML.WriteString("\t\t<string>")
		argXML.WriteString(escBuf.String())
		argXML.WriteString("</string>\n")
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
%s	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<false/>
</dict>
</plist>
`, launchAgentLabel, argXML.String())

	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(plistPath, []byte(plist), 0o644)
}

// IsAutostartEnabled reports whether StarHelm's macOS LaunchAgent plist currently exists.
func IsAutostartEnabled() (bool, error) {
	plistPath, err := launchAgentPath()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(plistPath)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}
