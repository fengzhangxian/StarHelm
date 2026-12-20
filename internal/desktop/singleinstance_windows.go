//go:build windows

package desktop

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// RPCHandlerFunc handles authenticated local loopback RPC requests from `StarHelm.exe --mcp`.
type RPCHandlerFunc func(ctx context.Context, action string, raw json.RawMessage) (any, error)

// SingleInstance ensures only one StarHelm process runs per dataRoot and wakes the existing window on relaunch (§5.1 / H1).
type SingleInstance struct {
	mutex      windows.Handle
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

func waitForMutexRelease(mutexName *uint16, maxWait time.Duration) (windows.Handle, error) {
	deadline := time.Now().Add(maxWait)
	for {
		h, err := windows.CreateMutex(nil, false, mutexName)
		if err == nil && h != 0 {
			return h, nil
		}
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return 0, err
		}
		if time.Now().After(deadline) {
			return 0, nil
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// terminateHungStarHelmByPIDFile terminates a confirmed unresponsive StarHelm.exe zombie process
// recorded in pidFile so a wedged/headless previous instance can never permanently block relaunch.
func terminateHungStarHelmByPIDFile(pidFile string) bool {
	b, err := os.ReadFile(pidFile)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 || pid == os.Getpid() {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil || h == 0 {
		return false
	}
	defer windows.CloseHandle(h)

	// Verify the PID still belongs to a StarHelm executable before terminating (guards against PID reuse).
	buf := make([]uint16, 1024)
	sz := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &sz); err != nil || sz == 0 {
		return false
	}
	img := strings.ToLower(windows.UTF16ToString(buf[:sz]))
	if !strings.Contains(filepath.Base(img), "starhelm") {
		return false
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return false
	}
	_, _ = windows.WaitForSingleObject(h, 2500)
	return true
}

// AcquireSingleInstance acquires the named Windows mutex. If already running, signals the running instance to focus and returns alreadyRunning=true.
// If the existing instance's main UI loop is completely unresponsive to /wake, automatically terminates the hung zombie and takes over cleanly.
func AcquireSingleInstance(dataRoot string, onWake func()) (*SingleInstance, bool, error) {
	return AcquireSingleInstanceWithOptions(dataRoot, onWake, false)
}

// AcquireSingleInstanceWithOptions acquires the named Windows mutex. When waitOnly is true (used by --wait-relaunch),
// an existing mutex holder is never poked with /wake or terminated, allowing the exiting instance to finish graceful shutdown.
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

// AcquireSingleInstanceWithWake acquires the named Windows mutex. onWake returns false if the instance is already shutting down,
// causing /wake to respond 503 Service Unavailable so a newly launched instance waits for lock release instead of exiting into a black hole.
func AcquireSingleInstanceWithWake(dataRoot string, onWake func() bool, waitOnly bool) (*SingleInstance, bool, error) {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dataRoot))))
	tag := hex.EncodeToString(sum[:8])
	mutexName, err := windows.UTF16PtrFromString(`Local\StarHelm-SingleInstance-` + tag)
	if err != nil {
		return nil, false, err
	}
	portFile := filepath.Join(dataRoot, "wake.addr")
	pidFile := filepath.Join(dataRoot, "wake.pid")

	h, err := windows.CreateMutex(nil, false, mutexName)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
			h = 0
		}
		if waitOnly {
			return nil, true, nil
		}
		// Wake existing instance over direct loopback (no HTTP proxy!)
		wakeRes := wakeLoopbackInstance(portFile, 2500*time.Millisecond)
		if wakeRes == wakeOK {
			return nil, true, nil
		}
		if wakeRes == wakeFailed {
			// Retry once after brief settle in case existing instance was mid-startup or busy frame
			time.Sleep(600 * time.Millisecond)
			wakeRes = wakeLoopbackInstance(portFile, 2000*time.Millisecond)
			if wakeRes == wakeOK {
				return nil, true, nil
			}
		}
		if wakeRes == wakeShuttingDown {
			// Existing instance is shutting down (503): wait for graceful mutex release instead of exiting or force-terminating.
			h2, err2 := waitForMutexRelease(mutexName, 12*time.Second)
			if err2 != nil {
				return nil, false, err2
			}
			if h2 != 0 {
				h = h2
				err = nil
			}
		} else {
			// Check if the previous instance finished releasing the mutex while /wake failed; otherwise terminate hung zombie.
			if h2, err2 := windows.CreateMutex(nil, false, mutexName); err2 == nil && h2 != 0 {
				h = h2
				err = nil
			} else {
				if h2 != 0 {
					_ = windows.CloseHandle(h2)
				}
				if terminateHungStarHelmByPIDFile(pidFile) {
					for retry := 0; retry < 12; retry++ {
						h2, err2 := windows.CreateMutex(nil, false, mutexName)
						if err2 == nil && h2 != 0 {
							h = h2
							err = nil
							break
						}
						if h2 != 0 {
							_ = windows.CloseHandle(h2)
						}
						time.Sleep(200 * time.Millisecond)
					}
				}
			}
		}
		if h == 0 {
			return nil, true, nil
		}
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
	tokBuf := make([]byte, 32)
	_, _ = rand.Read(tokBuf)
	rpcToken := hex.EncodeToString(tokBuf)
	tokenFile := filepath.Join(dataRoot, "wake.token")
	// Write token and PID BEFORE wake.addr so MCP clients reading wake.addr never observe a missing/stale token.
	_ = os.WriteFile(tokenFile, []byte(rpcToken), 0o600)
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	_ = os.WriteFile(portFile, []byte(ln.Addr().String()), 0o600)

	inst := &SingleInstance{
		mutex:     h,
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
	if s.mutex != 0 {
		_ = windows.CloseHandle(s.mutex)
		s.mutex = 0
	}
}
