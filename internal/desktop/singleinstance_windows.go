//go:build windows

package desktop

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// SingleInstance ensures only one StarHelm process runs per dataRoot and wakes the existing window on relaunch (§5.1 / H1).
type SingleInstance struct {
	mutex    windows.Handle
	listener net.Listener
	portFile string
}

// AcquireSingleInstance acquires the named Windows mutex. If already running, signals the running instance to focus and returns alreadyRunning=true.
func AcquireSingleInstance(dataRoot string, onWake func()) (*SingleInstance, bool, error) {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dataRoot))))
	tag := hex.EncodeToString(sum[:8])
	mutexName, err := windows.UTF16PtrFromString(`Local\StarHelm-SingleInstance-` + tag)
	if err != nil {
		return nil, false, err
	}
	portFile := filepath.Join(dataRoot, "wake.addr")

	h, err := windows.CreateMutex(nil, false, mutexName)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		// Wake existing instance over loopback
		if b, readErr := os.ReadFile(portFile); readErr == nil {
			addr := strings.TrimSpace(string(b))
			if strings.HasPrefix(addr, "127.0.0.1:") {
				client := &http.Client{Timeout: 1500 * time.Millisecond}
				resp, reqErr := client.Post("http://"+addr+"/wake", "text/plain", nil)
				if reqErr == nil && resp != nil {
					_ = resp.Body.Close()
				}
			}
		}
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, false, fmt.Errorf("listen single-instance wake loopback: %w", err)
	}
	_ = os.MkdirAll(dataRoot, 0o755)
	_ = os.WriteFile(portFile, []byte(ln.Addr().String()), 0o600)

	mux := http.NewServeMux()
	mux.HandleFunc("/wake", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if onWake != nil {
			onWake()
		}
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 2 * time.Second}
	go func() { _ = srv.Serve(ln) }()

	return &SingleInstance{mutex: h, listener: ln, portFile: portFile}, false, nil
}

func (s *SingleInstance) Close() {
	if s == nil {
		return
	}
	if s.listener != nil {
		_ = s.listener.Close()
	}
	if s.portFile != "" {
		_ = os.Remove(s.portFile)
	}
	if s.mutex != 0 {
		_ = windows.CloseHandle(s.mutex)
		s.mutex = 0
	}
}
