package connect

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestWatchNetworkAndRunTunnelSurvivesTransientLoadSettingsErrorAndNoWatcherLeak(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{Store: st})
	mgr.tunnelBackoffInitial = 5 * time.Millisecond
	mgr.networkWatchInterval = 10 * time.Millisecond

	var loadCalls atomic.Int32
	var sawTransientErr atomic.Bool
	dialedURLCh := make(chan string, 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mgr.loadSettingsFn = func(lCtx context.Context) (domain.AppSettings, error) {
		n := loadCalls.Add(1)
		if n <= 2 {
			return domain.AppSettings{}, errors.New("database is locked (SQLITE_BUSY)")
		}
		return domain.AppSettings{
			Connect: &domain.ConnectConfig{
				Enabled:    true,
				AllowRelay: true,
				RelayURL:   "https://relay.example.test",
			},
		}, nil
	}

	mgr.runTunnelSessionFn = func(tCtx context.Context, relayBaseURL string) error {
		select {
		case dialedURLCh <- relayBaseURL:
		default:
		}
		cancel()
		return context.Canceled
	}

	mgr.emitFn = func(event string, _ any) {
		if event != "connect:changed" {
			return
		}
		mgr.mu.RLock()
		if mgr.relayError != "" {
			sawTransientErr.Store(true)
		}
		mgr.mu.RUnlock()
	}

	runtime.GC()
	beforeGoroutines := runtime.NumGoroutine()

	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.watchNetworkAndRunTunnel(ctx)
	}()

	select {
	case url := <-dialedURLCh:
		if url != "https://relay.example.test" {
			t.Fatalf("expected dialed relay URL https://relay.example.test, got %q", url)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for watchNetworkAndRunTunnel to recover after transient LoadSettings errors (loadCalls=%d)", loadCalls.Load())
	}

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for watchNetworkAndRunTunnel to exit cleanly after cancel")
	}

	if loadCalls.Load() < 3 {
		t.Fatalf("expected >=3 LoadSettings attempts (2 failures + 1 recovery), got %d", loadCalls.Load())
	}
	if !sawTransientErr.Load() {
		t.Fatalf("expected transient LoadSettings error to be surfaced via setRelayStatus")
	}

	// Watcher goroutine must have exited before watchNetworkAndRunTunnel returned (no goroutine leak).
	time.Sleep(30 * time.Millisecond)
	runtime.GC()
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > beforeGoroutines+2 {
		t.Fatalf("possible goroutine leak after watchNetworkAndRunTunnel exit: before=%d after=%d", beforeGoroutines, afterGoroutines)
	}
}

func TestJitterBackoffWithinBounds(t *testing.T) {
	base := 4 * time.Second
	minExpected := 3 * time.Second
	maxExpected := 5 * time.Second

	seen := make(map[time.Duration]struct{})
	for i := 0; i < 200; i++ {
		got := jitterBackoff(base)
		if got < minExpected || got > maxExpected {
			t.Fatalf("jitterBackoff(%v) = %v, out of [%v, %v]", base, got, minExpected, maxExpected)
		}
		seen[got] = struct{}{}
	}
	if len(seen) < 10 {
		t.Fatalf("expected randomized jitter distribution, got only %d distinct values", len(seen))
	}
}

func TestCustomAgentHTTPTransportPreservesProxyAndTimeouts(t *testing.T) {
	defaultTr, ok := http.DefaultTransport.(*http.Transport)
	if !ok || defaultTr == nil {
		t.Fatalf("expected http.DefaultTransport to be *http.Transport")
	}
	origRespHeaderTimeout := defaultTr.ResponseHeaderTimeout
	origIdleTimeout := defaultTr.IdleConnTimeout

	tr := agents.NewCustomAgentHTTPTransport()
	if tr == nil {
		t.Fatalf("expected non-nil *http.Transport")
	}
	if tr == defaultTr {
		t.Fatalf("expected cloned transport distinct from http.DefaultTransport")
	}
	if defaultTr.ResponseHeaderTimeout != origRespHeaderTimeout || defaultTr.IdleConnTimeout != origIdleTimeout {
		t.Fatalf("NewCustomAgentHTTPTransport must not mutate http.DefaultTransport")
	}
	if tr.Proxy == nil {
		t.Fatalf("expected Proxy to be preserved (http.ProxyFromEnvironment)")
	}
	if reflect.ValueOf(tr.Proxy).Pointer() != reflect.ValueOf(http.ProxyFromEnvironment).Pointer() {
		t.Fatalf("expected tr.Proxy to be http.ProxyFromEnvironment")
	}
	if tr.DialContext == nil {
		t.Fatalf("expected DialContext to be preserved")
	}
	if tr.TLSHandshakeTimeout != 10*time.Second {
		t.Fatalf("expected TLSHandshakeTimeout=10s, got %v", tr.TLSHandshakeTimeout)
	}
	if tr.ResponseHeaderTimeout != 90*time.Second {
		t.Fatalf("expected ResponseHeaderTimeout=90s, got %v", tr.ResponseHeaderTimeout)
	}
	if tr.IdleConnTimeout != 60*time.Second {
		t.Fatalf("expected IdleConnTimeout=60s, got %v", tr.IdleConnTimeout)
	}
}
