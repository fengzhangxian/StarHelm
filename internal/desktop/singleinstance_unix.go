//go:build !windows

package desktop

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// SingleInstance ensures only one StarHelm process runs per dataRoot on macOS/Linux using flock + loopback /wake.
type SingleInstance struct {
	lockFile *os.File
	listener net.Listener
	portFile string
}

func AcquireSingleInstance(dataRoot string, onWake func()) (*SingleInstance, bool, error) {
	if err := os.MkdirAll(dataRoot, 0o755); err != nil {
		return nil, false, err
	}
	lockPath := filepath.Join(dataRoot, "instance.lock")
	portFile := filepath.Join(dataRoot, "wake.addr")

	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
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

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		return nil, false, fmt.Errorf("listen single-instance wake loopback: %w", err)
	}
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

	return &SingleInstance{lockFile: f, listener: ln, portFile: portFile}, false, nil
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
	if s.lockFile != nil {
		_ = syscall.Flock(int(s.lockFile.Fd()), syscall.LOCK_UN)
		_ = s.lockFile.Close()
		s.lockFile = nil
	}
}
