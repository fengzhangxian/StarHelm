//go:build !windows

package desktop

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// RPCHandlerFunc handles authenticated local loopback RPC requests from `StarHelm --mcp`.
type RPCHandlerFunc func(ctx context.Context, action string, raw json.RawMessage) (any, error)

// SingleInstance ensures only one StarHelm process runs per dataRoot on macOS/Linux using flock + loopback /wake & /rpc.
type SingleInstance struct {
	lockFile   *os.File
	listener   net.Listener
	portFile   string
	pidFile    string
	tokenFile  string
	rpcToken   string
	rpcMu      sync.RWMutex
	rpcHandler RPCHandlerFunc
}

// SetRPCHandler attaches the live StarHelm service dispatcher so `--mcp` clients execute directly against the running GUI.
func (s *SingleInstance) SetRPCHandler(fn RPCHandlerFunc) {
	if s == nil {
		return
	}
	s.rpcMu.Lock()
	s.rpcHandler = fn
	s.rpcMu.Unlock()
}

type wakeResult int

const (
	wakeFailed wakeResult = iota
	wakeOK
	wakeShuttingDown
)

func wakeLoopbackInstance(portFile string, timeout time.Duration) wakeResult {
	b, readErr := os.ReadFile(portFile)
	if readErr != nil {
		return wakeFailed
	}
	addr := strings.TrimSpace(string(b))
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		return wakeFailed
	}
	tr := &http.Transport{Proxy: nil}
	defer tr.CloseIdleConnections()
	client := &http.Client{Timeout: timeout, Transport: tr}
	resp, reqErr := client.Post("http://"+addr+"/wake", "text/plain", nil)
	if reqErr != nil || resp == nil {
		return wakeFailed
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return wakeOK
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return wakeShuttingDown
	}
	return wakeFailed
}

func waitForFlockRelease(lockPath string, maxWait time.Duration) (*os.File, error) {
	deadline := time.Now().Add(maxWait)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return f, nil
		}
		_ = f.Close()
		if time.Now().After(deadline) {
			return nil, nil
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func AcquireSingleInstance(dataRoot string, onWake func()) (*SingleInstance, bool, error) {
	return AcquireSingleInstanceWithOptions(dataRoot, onWake, false)
}

func AcquireSingleInstanceWithOptions(dataRoot string, onWake func(), waitOnly bool) (*SingleInstance, bool, error) {
	var wakeFn func() bool
	if onWake != nil {
		wakeFn = func() bool {
			onWake()
			return true
		}
	}
	return AcquireSingleInstanceWithWake(dataRoot, wakeFn, waitOnly)
}

func AcquireSingleInstanceWithWake(dataRoot string, onWake func() bool, waitOnly bool) (*SingleInstance, bool, error) {
	if err := os.MkdirAll(dataRoot, 0o755); err != nil {
		return nil, false, err
	}
	lockPath := filepath.Join(dataRoot, "instance.lock")
	portFile := filepath.Join(dataRoot, "wake.addr")
	pidFile := filepath.Join(dataRoot, "wake.pid")
	tokenFile := filepath.Join(dataRoot, "wake.token")

	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		f = nil
		if waitOnly {
			return nil, true, nil
		}
		wakeRes := wakeLoopbackInstance(portFile, 1500*time.Millisecond)
		if wakeRes == wakeOK {
			return nil, true, nil
		}
		if wakeRes == wakeFailed {
			time.Sleep(400 * time.Millisecond)
			wakeRes = wakeLoopbackInstance(portFile, 1500*time.Millisecond)
			if wakeRes == wakeOK {
				return nil, true, nil
			}
		}
		if wakeRes == wakeShuttingDown {
			// Existing instance is shutting down (503): wait for flock release instead of exiting early.
			f2, err2 := waitForFlockRelease(lockPath, 12*time.Second)
			if err2 != nil {
				return nil, false, err2
			}
			f = f2
		} else {
			// Re-check once in case the previous instance finished exiting while /wake failed.
			if f2, err2 := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600); err2 == nil {
				if err3 := syscall.Flock(int(f2.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err3 == nil {
					f = f2
				} else {
					_ = f2.Close()
				}
			}
		}
		if f == nil {
			return nil, true, nil
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		return nil, false, fmt.Errorf("listen single-instance wake loopback: %w", err)
	}
	tokBuf := make([]byte, 32)
	_, _ = rand.Read(tokBuf)
	rpcToken := hex.EncodeToString(tokBuf)
	// Write token and PID BEFORE wake.addr so MCP clients reading wake.addr never observe a missing/stale token.
	_ = os.WriteFile(tokenFile, []byte(rpcToken), 0o600)
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	_ = os.WriteFile(portFile, []byte(ln.Addr().String()), 0o600)

	inst := &SingleInstance{
		lockFile:  f,
		listener:  ln,
		portFile:  portFile,
		pidFile:   pidFile,
		tokenFile: tokenFile,
		rpcToken:  rpcToken,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/wake", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if onWake != nil && !onWake() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		auth := strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
		if len(auth) != len(inst.rpcToken) || subtle.ConstantTimeCompare([]byte(auth), []byte(inst.rpcToken)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		inst.rpcMu.RLock()
		handler := inst.rpcHandler
		inst.rpcMu.RUnlock()
		if handler == nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "StarHelm RPC 尚未就绪"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 20<<20)
		defer r.Body.Close()
		var req struct {
			Action  string          `json:"action"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Action) == "" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid rpc payload"})
			return
		}
		trimmedPayload := strings.TrimSpace(string(req.Payload))
		if trimmedPayload == "" || trimmedPayload == "null" {
			req.Payload = json.RawMessage(`{}`)
		}
		res, err := handler(r.Context(), strings.TrimSpace(req.Action), req.Payload)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": res})
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()

	return inst, false, nil
}

func (s *SingleInstance) Close() {
	if s == nil {
		return
	}
	if s.listener != nil {
		_ = s.listener.Close()
		s.listener = nil
	}
	if s.portFile != "" {
		_ = os.Remove(s.portFile)
		s.portFile = ""
	}
	if s.pidFile != "" {
		_ = os.Remove(s.pidFile)
		s.pidFile = ""
	}
	if s.tokenFile != "" {
		_ = os.Remove(s.tokenFile)
		s.tokenFile = ""
	}
	if s.lockFile != nil {
		_ = syscall.Flock(int(s.lockFile.Fd()), syscall.LOCK_UN)
		_ = s.lockFile.Close()
		s.lockFile = nil
	}
}
