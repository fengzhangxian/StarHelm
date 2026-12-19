//go:build windows

package sync

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// MachineGUIDHash returns a stable one-way SHA-256 hash of this Windows machine's MachineGuid
// so cloned portable Data directories are detected cleanly without storing raw hardware IDs.
func MachineGUIDHash() string {
	raw := ""
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY); err == nil {
		if val, _, vErr := k.GetStringValue("MachineGuid"); vErr == nil {
			raw = strings.TrimSpace(val)
		}
		_ = k.Close()
	}
	if raw == "" {
		if hn, err := os.Hostname(); err == nil {
			raw = "host:" + strings.TrimSpace(hn)
		}
	}
	sum := sha256.Sum256([]byte("starhelm-machine-v1|" + strings.ToLower(raw)))
	return hex.EncodeToString(sum[:])[:32]
}
