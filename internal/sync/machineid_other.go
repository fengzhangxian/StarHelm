//go:build !windows

package sync

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// MachineGUIDHash returns a stable one-way SHA-256 hash of this OS machine's unique identifier.
func MachineGUIDHash() string {
	raw := ""
	switch runtime.GOOS {
	case "darwin":
		if out, err := exec.Command("ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output(); err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				if strings.Contains(line, "IOPlatformUUID") {
					if idx := strings.LastIndex(line, `"`); idx > 0 {
						trimmed := line[:idx]
						if start := strings.LastIndex(trimmed, `"`); start >= 0 {
							raw = strings.TrimSpace(trimmed[start+1:])
							break
						}
					}
				}
			}
		}
	default:
		for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
			if b, err := os.ReadFile(p); err == nil {
				if s := strings.TrimSpace(string(b)); s != "" {
					raw = s
					break
				}
			}
		}
	}
	if raw == "" {
		if hn, err := os.Hostname(); err == nil {
			raw = "host:" + strings.TrimSpace(hn)
		}
	}
	sum := sha256.Sum256([]byte("starhelm-machine-v1|" + strings.ToLower(raw)))
	return hex.EncodeToString(sum[:])[:32]
}
