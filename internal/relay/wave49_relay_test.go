package relay

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave49WebhookSSRFIPv6TunnelingAndSpecialPrefixes(t *testing.T) {
	ctx := context.Background()

	blockedIPs := []struct {
		name string
		ip   string
	}{
		{"6to4_loopback", "2002:7f00:1::1"},
		{"6to4_metadata", "2002:a9fe:a9fe::1"},
		{"6to4_rfc1918", "2002:c0a8:101::1"},
		{"teredo_rfc4380", "2001:0000:4136:e378:8000:63bf:3fff:fdd2"},
		{"teredo_base", "2001::1"},
		{"siit_loopback", "::ffff:0:127.0.0.1"},
		{"siit_metadata", "::ffff:0:169.254.169.254"},
		{"siit_zero", "::ffff:0:0:0"},
		{"discard_only", "100::1"},
		{"discard_high", "100::ffff"},
		{"documentation_1", "2001:db8::1"},
		{"documentation_2", "2001:db8:dead:beef::1"},
	}

	allowedIPs := []struct {
		name string
		ip   string
	}{
		{"public_ipv4_google", "8.8.8.8"},
		{"public_ipv4_cloudflare", "1.1.1.1"},
		{"public_ipv4_example", "93.184.216.34"},
		{"public_ipv6_google", "2001:4860:4860::8888"},
		{"public_ipv6_cloudflare", "2606:4700:4700::1111"},
		{"public_ipv6_global", "2607:f8b0:4005:80b::200e"},
	}

	var dialCalled atomic.Int32
	safeDial := makeSSRFSafeDialContext(func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCalled.Add(1)
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	})

	for _, tc := range blockedIPs {
		t.Run("blocked_"+tc.name, func(t *testing.T) {
			addr, err := netip.ParseAddr(tc.ip)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.ip, err)
			}
			if !isBlockedWebhookIP(addr) {
				t.Fatalf("expected isBlockedWebhookIP(%s) == true", tc.ip)
			}
			rawURL := "https://[" + tc.ip + "]/hook"
			u, err := url.Parse(rawURL)
			if err != nil {
				t.Fatalf("parse url %q: %v", rawURL, err)
			}
			if err := validateWebhookURL(ctx, u, false); err == nil {
				t.Fatalf("expected validateWebhookURL(%s) to reject blocked IP", rawURL)
			}
			before := dialCalled.Load()
			conn, err := safeDial(ctx, "tcp", net.JoinHostPort(tc.ip, "443"))
			if conn != nil {
				_ = conn.Close()
			}
			if err == nil {
				t.Fatalf("expected makeSSRFSafeDialContext(%s) to reject blocked IP", tc.ip)
			}
			if dialCalled.Load() != before {
				t.Fatalf("expected baseDial NOT to be invoked for blocked IP %s", tc.ip)
			}
		})
	}

	for _, tc := range allowedIPs {
		t.Run("allowed_"+tc.name, func(t *testing.T) {
			addr, err := netip.ParseAddr(tc.ip)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.ip, err)
			}
			if isBlockedWebhookIP(addr) {
				t.Fatalf("expected isBlockedWebhookIP(%s) == false", tc.ip)
			}
			hostPart := tc.ip
			if strings.Contains(hostPart, ":") {
				hostPart = "[" + hostPart + "]"
			}
			rawURL := "https://" + hostPart + "/hook"
			u, err := url.Parse(rawURL)
			if err != nil {
				t.Fatalf("parse url %q: %v", rawURL, err)
			}
			if err := validateWebhookURL(ctx, u, false); err != nil {
				t.Fatalf("expected validateWebhookURL(%s) to allow public IP, got %v", rawURL, err)
			}
			before := dialCalled.Load()
			conn, err := safeDial(ctx, "tcp", net.JoinHostPort(tc.ip, "443"))
			if err != nil {
				t.Fatalf("expected makeSSRFSafeDialContext(%s) to allow public IP, got %v", tc.ip, err)
			}
			if conn != nil {
				_ = conn.Close()
			}
			if dialCalled.Load() != before+1 {
				t.Fatalf("expected baseDial to be invoked for allowed public IP %s", tc.ip)
			}
		})
	}
}

func TestWave49DeleteSpaceAdminRollbackWhenGroupIntact(t *testing.T) {
	env := newSyncTestEnv(t, "adm-wave49-rollback", time.Minute)
	if err := env.srv.syncStore.SetRegistrationMode(RegistrationModeOpen); err != nil {
		t.Fatalf("SetRegistrationMode: %v", err)
	}
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	if _, err := env.srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g}); err != nil {
		t.Fatalf("InitSpace: %v", err)
	}

	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	wsConn, _, err := dialSyncSpaceWSTest(wsCtx, env.ts.URL, spaceID, desk, env.nowFunc().UnixMilli(), "w49-ws-intact")
	if err != nil {
		t.Fatalf("dial WS: %v", err)
	}
	defer wsConn.CloseNow()

	entry := env.srv.syncStore.getSpace(spaceID)
	if entry == nil {
		t.Fatalf("expected space entry")
	}
	deadline := time.Now().Add(time.Second)
	for {
		entry.subMu.RLock()
		cnt := len(entry.subs)
		entry.subMu.RUnlock()
		if cnt >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for WS subscriber registration")
		}
		time.Sleep(5 * time.Millisecond)
	}

	origRemove := removeSpaceDirFn
	t.Cleanup(func() { removeSpaceDirFn = origRemove })
	injectedErr := errors.New("simulated locked directory")
	removeSpaceDirFn = func(path string) error {
		// Directory and group.json remain untouched.
		return injectedErr
	}

	if err := env.srv.syncStore.DeleteSpaceAdmin(spaceID); !errors.Is(err, injectedErr) {
		t.Fatalf("DeleteSpaceAdmin expected injectedErr, got %v", err)
	}

	// Verify rollback: entry is neither deleted nor deleting, and subscribers are still attached.
	entry.mu.Lock()
	deleted := entry.deleted
	entry.mu.Unlock()
	if deleted {
		t.Fatalf("expected entry.deleted to be rolled back to false when group.json is intact")
	}
	if entry.deleting.Load() {
		t.Fatalf("expected entry.deleting to be rolled back to false when group.json is intact")
	}
	entry.subMu.RLock()
	subCount := len(entry.subs)
	entry.subMu.RUnlock()
	if subCount != 1 {
		t.Fatalf("expected active WS subscriber NOT to be closed on rollback, got subCount=%d", subCount)
	}

	// Space remains listed and usable (GET + PUT succeed).
	listed := env.srv.syncStore.ListSpacesAdmin()
	found := false
	for _, s := range listed {
		if s.SpaceID == spaceID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected rolled-back space %s to remain visible in ListSpacesAdmin", spaceID)
	}

	putPath := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/ops/op1.enc"
	resp, raw := env.signedReq(desk, http.MethodPut, putPath, []byte("cipher-after-rollback"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT after rolled-back delete expected 200, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(desk, http.MethodGet, putPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK || string(raw) != "cipher-after-rollback" {
		t.Fatalf("GET after rolled-back delete expected 200 + payload, got %d %s", resp.StatusCode, raw)
	}
	// Verify the active WS subscriber is still alive and receives the live PUT broadcast!
	evCtx, evCancel := context.WithTimeout(wsCtx, 2*time.Second)
	_, evPayload, evErr := wsConn.Read(evCtx)
	evCancel()
	if evErr != nil || !strings.Contains(string(evPayload), "op1.enc") {
		t.Fatalf("expected active WS subscriber to receive op1.enc event after rollback, got payload=%q err=%v", string(evPayload), evErr)
	}

	// Retry once the transient lock clears: deletion must succeed and close subscribers.
	removeSpaceDirFn = os.RemoveAll
	if err := env.srv.syncStore.DeleteSpaceAdmin(spaceID); err != nil {
		t.Fatalf("retry DeleteSpaceAdmin expected nil, got %v", err)
	}
	if got := env.srv.syncStore.getSpace(spaceID); got != nil {
		t.Fatalf("expected space to be removed from map after retry delete")
	}
	rCtx, rCancel := context.WithTimeout(wsCtx, 2*time.Second)
	_, _, readErr := wsConn.Read(rCtx)
	rCancel()
	if readErr == nil {
		t.Fatalf("expected WS subscriber to be closed once retry DeleteSpaceAdmin succeeded")
	}
}

func TestWave49DeleteSpaceAdminPartialRemovalAllowsRetry(t *testing.T) {
	env := newSyncTestEnv(t, "adm-wave49-partial", time.Minute)
	if err := env.srv.syncStore.SetRegistrationMode(RegistrationModeOpen); err != nil {
		t.Fatalf("SetRegistrationMode: %v", err)
	}
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	if _, err := env.srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g}); err != nil {
		t.Fatalf("InitSpace: %v", err)
	}

	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	wsConn, _, err := dialSyncSpaceWSTest(wsCtx, env.ts.URL, spaceID, desk, env.nowFunc().UnixMilli(), "w49-ws-partial")
	if err != nil {
		t.Fatalf("dial WS: %v", err)
	}
	defer wsConn.CloseNow()

	entry := env.srv.syncStore.getSpace(spaceID)
	deadline := time.Now().Add(time.Second)
	for {
		entry.subMu.RLock()
		cnt := len(entry.subs)
		entry.subMu.RUnlock()
		if cnt >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for WS subscriber registration")
		}
		time.Sleep(5 * time.Millisecond)
	}

	origRemove := removeSpaceDirFn
	t.Cleanup(func() { removeSpaceDirFn = origRemove })
	partialErr := errors.New("simulated partial removal failure")
	removeSpaceDirFn = func(path string) error {
		// Remove group.json, leaving the space directory itself with a leftover file.
		_ = os.Remove(filepath.Join(path, "group.json"))
		_ = os.WriteFile(filepath.Join(path, "leftover.tmp"), []byte("remnant"), 0600)
		return partialErr
	}

	if err := env.srv.syncStore.DeleteSpaceAdmin(spaceID); !errors.Is(err, partialErr) {
		t.Fatalf("DeleteSpaceAdmin partial removal expected partialErr, got %v", err)
	}

	// Verify partial-removal state: deleted=true, deleting=true, subscribers closed, hidden from admin list, InitSpace blocked with errSyncSpaceDeleting.
	entry.mu.Lock()
	deleted := entry.deleted
	entry.mu.Unlock()
	if !deleted || !entry.deleting.Load() {
		t.Fatalf("expected deleted=true and deleting=true after partial removal, got deleted=%v deleting=%v", deleted, entry.deleting.Load())
	}
	rCtx, rCancel := context.WithTimeout(wsCtx, 2*time.Second)
	_, _, readErr := wsConn.Read(rCtx)
	rCancel()
	if readErr == nil {
		t.Fatalf("expected active WS subscriber to be closed after partial removal")
	}
	if _, err := env.srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g}); !errors.Is(err, errSyncSpaceDeleting) {
		t.Fatalf("expected errSyncSpaceDeleting during partial removal, got %v", err)
	}
	for _, s := range env.srv.syncStore.ListSpacesAdmin() {
		if s.SpaceID == spaceID {
			t.Fatalf("expected partially removed space %s to be hidden from ListSpacesAdmin", spaceID)
		}
	}

	// Subsequent DeleteSpaceAdmin retry MUST finish removing the directory instead of returning errSyncSpaceNotFound!
	removeSpaceDirFn = os.RemoveAll
	if err := env.srv.syncStore.DeleteSpaceAdmin(spaceID); err != nil {
		t.Fatalf("retry DeleteSpaceAdmin after partial removal expected nil, got %v", err)
	}
	if _, statErr := os.Stat(env.srv.syncStore.spaceDir(spaceID)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected space directory to be completely removed, stat err=%v", statErr)
	}
	if got := env.srv.syncStore.getSpace(spaceID); got != nil {
		t.Fatalf("expected space entry to be removed from map after retry succeeded")
	}
	if err := env.srv.syncStore.DeleteSpaceAdmin(spaceID); !errors.Is(err, errSyncSpaceNotFound) {
		t.Fatalf("third DeleteSpaceAdmin expected errSyncSpaceNotFound, got %v", err)
	}
	if _, err := env.srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g}); err != nil {
		t.Fatalf("InitSpace after completed retry delete expected nil, got %v", err)
	}
}
