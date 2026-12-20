package connect

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/relay"
	"starhelm/internal/store"
)

func TestConnectWSRejectsSecondConnectionOnSameSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.AllowRelay = false
		cc.PreferredPort = 19986
		s.Connect = &cc
		return nil
	})

	mgr := NewManager(Options{Store: st})
	defer mgr.Close()
	go mgr.RunLoop(ctx)

	waitUntil(t, 3*time.Second, func() bool {
		return mgr.Status(ctx).LANReachable
	}, "LAN listener started")

	baseURL := mgr.LocalBridgeURL()
	hostID, _, _ := mgr.HostIdentity()

	devPub, devPriv, _ := connectproto.GenerateEd25519Keypair()
	devPubB64 := connectproto.EncodeB64(devPub)
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "mob_rekey_1",
		DevicePubKey: devPubB64,
		Name:         "Rekey Phone",
		Platform:     "ios",
		Role:         PeerRoleMobile,
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedMobileDevice: %v", err)
	}

	doHandshake := func() connectproto.HandshakeResponse {
		cXPriv, _ := connectproto.GenerateX25519Keypair()
		cXPubB64 := connectproto.EncodeB64(cXPriv.PublicKey().Bytes())
		tsMs := time.Now().UnixMilli()
		nonce, _ := connectproto.RandomToken(12)
		sigMsg := []byte(fmt.Sprintf("starhelm-hs-req-v1|%s|%s|%s|%d|%s", hostID, devPubB64, cXPubB64, tsMs, nonce))
		sig := ed25519.Sign(devPriv, sigMsg)
		body, _ := json.Marshal(connectproto.HandshakeRequest{
			HostID:        hostID,
			DevicePubKey:  devPubB64,
			ClientXPubB64: cXPubB64,
			TsMs:          tsMs,
			Nonce:         nonce,
			SignatureB64:  connectproto.EncodeB64(sig),
		})
		resp, err := http.Post(baseURL+"/api/handshake", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("handshake POST: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("handshake status=%d body=%s", resp.StatusCode, string(raw))
		}
		var out connectproto.HandshakeResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode handshake: %v", err)
		}
		return out
	}

	hs1 := doHandshake()
	wsBase := strings.Replace(baseURL, "http://", "ws://", 1)
	wsURL1 := fmt.Sprintf("%s/ws?sid=%s&token=%s", wsBase, url.QueryEscape(hs1.SessionID), url.QueryEscape(hs1.Token))

	// First WS upgrade on hs1 MUST succeed.
	ws1, _, err := websocket.Dial(ctx, wsURL1, nil)
	if err != nil {
		t.Fatalf("first WS dial failed: %v", err)
	}
	_ = ws1.Close(websocket.StatusNormalClosure, "bye")
	time.Sleep(80 * time.Millisecond)

	// Second WS upgrade on the SAME sid MUST be rejected with HTTP 401 session_rekey_required!
	ws2, httpResp, err := websocket.Dial(ctx, wsURL1, nil)
	if err == nil {
		_ = ws2.CloseNow()
		t.Fatal("P0-1: expected second /ws upgrade on same sid to be rejected with 401, but it succeeded!")
	}
	if httpResp == nil || httpResp.StatusCode != http.StatusUnauthorized {
		status := 0
		if httpResp != nil {
			status = httpResp.StatusCode
		}
		t.Fatalf("P0-1: expected HTTP 401 on second /ws with same sid, got status=%d err=%v", status, err)
	}
	if httpResp.Body != nil {
		body, _ := io.ReadAll(httpResp.Body)
		_ = httpResp.Body.Close()
		if !strings.Contains(string(body), "session_rekey_required") {
			t.Fatalf("P0-1: expected session_rekey_required code, got body=%s", string(body))
		}
	}

	// Fresh handshake issues a brand-new sid/keys -> WS upgrade succeeds cleanly.
	hs2 := doHandshake()
	wsURL2 := fmt.Sprintf("%s/ws?sid=%s&token=%s", wsBase, url.QueryEscape(hs2.SessionID), url.QueryEscape(hs2.Token))
	ws3, _, err := websocket.Dial(ctx, wsURL2, nil)
	if err != nil {
		t.Fatalf("fresh handshake WS dial failed: %v", err)
	}
	_ = ws3.Close(websocket.StatusNormalClosure, "ok")
}

func TestPeerClientPersistsClockOffsetAndFast503Recovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1) Test clock skew > 60s persistence across handshake + subsequent RPCs.
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	serverClock := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	getServerNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return serverClock
	}

	mgr := NewManager(Options{
		Store: st,
		NowFunc: func() time.Time {
			return getServerNow()
		},
		RPCFn: func(_ context.Context, action string, _ json.RawMessage) (any, error) {
			return map[string]any{"echo": action}, nil
		},
	})
	cc := domain.DefaultConnectConfig()
	cc.Enabled = true
	if err := mgr.ensureIdentity(ctx, cc); err != nil {
		t.Fatal(err)
	}
	srvHostID, srvHostPub, _ := mgr.HostIdentity()

	clientPub, clientPriv, _ := connectproto.GenerateEd25519Keypair()
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_skew_1",
		DevicePubKey: connectproto.EncodeB64(clientPub),
		Name:         "Skew Peer",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		PairedAt:     serverClock,
	}); err != nil {
		t.Fatal(err)
	}

	var skew401Count atomic.Int32
	baseHandler := mgr.bridgeHandler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		baseHandler.ServeHTTP(rec, r)
		if rec.Code == http.StatusUnauthorized && strings.Contains(rec.Body.String(), "clock_skew") {
			skew401Count.Add(1)
		}
		for k, vals := range rec.Header() {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	defer ts.Close()

	// Client clock is 180 seconds BEHIND server (>60s skew!).
	clientNow := serverClock.Add(-180 * time.Second)
	pc := NewPeerClient(clientPub, clientPriv, ts.Client())
	pc.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clientNow
	}

	target := PeerTarget{
		HostID:     srvHostID,
		HostPubKey: connectproto.EncodeB64(srvHostPub),
		Routes:     []string{ts.URL},
	}

	// First CallRPC hits 401 clock_skew on handshake, persists clockOffsetMs, and succeeds!
	resp1, status1, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", map[string]any{}, "")
	if err != nil || status1 != http.StatusOK || !resp1.OK {
		t.Fatalf("P1-12: first CallRPC under +180s skew failed: status=%d resp=%+v err=%v", status1, resp1, err)
	}
	skewsAfterFirst := skew401Count.Load()
	if skewsAfterFirst != 1 {
		t.Fatalf("expected exactly 1 clock_skew 401 on initial handshake, got %d", skewsAfterFirst)
	}

	// Second CallRPC reuses persisted clockOffsetMs -> ZERO additional 401 clock_skew!
	resp2, status2, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", map[string]any{}, "")
	if err != nil || status2 != http.StatusOK || !resp2.OK {
		t.Fatalf("P1-12: second CallRPC failed: status=%d resp=%+v err=%v", status2, resp2, err)
	}
	if skew401Count.Load() != skewsAfterFirst {
		t.Fatalf("P1-12: expected persisted clockOffsetMs to avoid clock_skew on second RPC, got %d", skew401Count.Load())
	}

	// 2) Test Relay 503 fast backoff (5s, NOT 3 minutes!).
	var fail503 atomic.Bool
	fail503.Store(true)
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail503.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"host offline"}`))
			return
		}
		// Strip /h/<hostId> prefix to simulate relay forwarding to desktop bridge.
		r2 := r.Clone(r.Context())
		if idx := strings.Index(r2.URL.Path, "/api/"); idx >= 0 {
			r2.URL.Path = r2.URL.Path[idx:]
		}
		baseHandler.ServeHTTP(w, r2)
	}))
	defer relaySrv.Close()

	pcRelay := NewPeerClient(clientPub, clientPriv, relaySrv.Client())
	relayNow := serverClock
	pcRelay.nowFn = func() time.Time { return relayNow }
	relayTarget := PeerTarget{
		HostID:     srvHostID,
		HostPubKey: connectproto.EncodeB64(srvHostPub),
		Routes:     []string{relaySrv.URL + "/h/" + srvHostID},
	}

	if _, _, err := pcRelay.CallRPC(ctx, relayTarget, "peer.getSelfUpdateStatus", map[string]any{}, ""); err == nil {
		t.Fatal("expected initial 503 failure")
	}
	// Immediately after 503 (at t+1s), route is in 5s backoff.
	fail503.Store(false)
	relayNow = relayNow.Add(1 * time.Second)
	if _, _, err := pcRelay.CallRPC(ctx, relayTarget, "peer.getSelfUpdateStatus", map[string]any{}, ""); err == nil || !strings.Contains(err.Error(), "in backoff") {
		t.Fatalf("expected 5s backoff at t+1s, got err=%v", err)
	}
	// At t+6s (well below the old 3-minute lockout!), Relay MUST recover immediately!
	relayNow = relayNow.Add(5 * time.Second)
	respRec, statusRec, err := pcRelay.CallRPC(ctx, relayTarget, "peer.getSelfUpdateStatus", map[string]any{}, "")
	if err != nil || statusRec != http.StatusOK || !respRec.OK {
		t.Fatalf("P1-12: expected fast 5s Relay recovery after 503, got status=%d resp=%+v err=%v", statusRec, respRec, err)
	}
}

func TestNotifyWidgetRefreshCoalescesAndBypassesDND(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var pushMu sync.Mutex
	var captured []connectproto.RelayPushDispatchRequest
	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relaySrv.SetPushObserver(func(req connectproto.RelayPushDispatchRequest) {
		pushMu.Lock()
		captured = append(captured, req)
		pushMu.Unlock()
	})
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fixedNow := time.Date(2026, 12, 20, 23, 30, 0, 0, time.Local) // inside 22:00 -> 08:00 DND window
	_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.AllowRelay = true
		cc.RelayURL = relayHTTP.URL
		cc.PreferredPort = 19985
		s.Connect = &cc
		return nil
	})
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:               "mob_widget_1",
		DevicePubKey:     "pub_widget_1",
		Name:             "Widget iPhone",
		Platform:         "ios",
		Role:             PeerRoleMobile,
		PushChannel:      "apns",
		PushToken:        "apns-widget-tok-1",
		NotifyCheckpoint: true,
		NotifyDone:       true,
		DNDStart:         "22:00",
		DNDEnd:           "08:00",
		PairedAt:         fixedNow,
	}); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(Options{
		Store:   st,
		NowFunc: func() time.Time { return fixedNow },
	})
	mgr.widgetDebounce = 60 * time.Millisecond
	mgr.widgetMinGap = 200 * time.Millisecond
	defer mgr.Close()
	go mgr.RunLoop(ctx)

	waitUntil(t, 5*time.Second, func() bool {
		return mgr.Status(ctx).RelayConnected
	}, "desktop relay tunnel connected")

	// 1) Visible checkpoint push MUST be suppressed during DND quiet hours (23:30 in 22:00..08:00).
	mgr.DispatchPushEvent(ctx, "checkpoint", "task", "t_dnd_1", "审批标题", "审批内容")
	time.Sleep(150 * time.Millisecond)
	pushMu.Lock()
	dndVisibleCount := len(captured)
	pushMu.Unlock()
	if dndVisibleCount != 0 {
		t.Fatalf("P2-21: expected visible push to be suppressed during DND 22:00..08:00, got %d pushes", dndVisibleCount)
	}

	// 2) Rapid burst of 5 NotifyWidgetRefresh calls MUST coalesce into 1 silent widget_sync push bypassing DND!
	for i := 0; i < 5; i++ {
		mgr.NotifyWidgetRefresh(ctx, fmt.Sprintf("batch_edit_%d", i))
		time.Sleep(8 * time.Millisecond)
	}
	waitUntil(t, 2*time.Second, func() bool {
		pushMu.Lock()
		defer pushMu.Unlock()
		return len(captured) >= 1
	}, "relay received coalesced silent widget_sync push")

	// Wait a bit longer to verify no duplicate silent pushes were sent for the same burst.
	time.Sleep(180 * time.Millisecond)
	pushMu.Lock()
	got := append([]connectproto.RelayPushDispatchRequest(nil), captured...)
	pushMu.Unlock()
	if len(got) != 1 {
		t.Fatalf("expected 5 rapid NotifyWidgetRefresh calls to coalesce into 1 push, got %d (%+v)", len(got), got)
	}
	if !got[0].Silent || got[0].EventType != "widget_sync" || got[0].TargetType != "task" || got[0].PushToken != "apns-widget-tok-1" {
		t.Fatalf("unexpected silent widget push payload: %+v", got[0])
	}
}

type stubLeaseSyncCoord struct {
	domain.SyncCoordinator
	selfHostID string
	held       map[string]bool
}

func (s *stubLeaseSyncCoord) IsEnabled() bool               { return true }
func (s *stubLeaseSyncCoord) SelfHostID() string            { return s.selfHostID }
func (s *stubLeaseSyncCoord) SelfHostName() string          { return s.selfHostID }
func (s *stubLeaseSyncCoord) SpaceID() string               { return "sp_lease" }
func (s *stubLeaseSyncCoord) IsLeaseHeldBySelf(k string) bool { return s.held[k] }

func TestSingleSourceIncomingLeaseMatchesTaskSourceAndChatAttachSyncKeyRewrite(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 1) P1-18: incoming alert ownership matches source-specific worker lease.
	coord := &stubLeaseSyncCoord{
		selfHostID: "host-a",
		held: map[string]bool{
			"worker:dida365_poll": true,
		},
	}
	mgr := NewManager(Options{Store: st, SyncCoord: coord})
	if !mgr.checkSingleSourceAlertOwnership(ctx, "task_incoming", "t1", "", &domain.Task{Source: domain.SourceDida}) {
		t.Fatal("P1-18: expected SourceDida to pass when worker:dida365_poll is held")
	}
	if mgr.checkSingleSourceAlertOwnership(ctx, "task_incoming", "t2", "", &domain.Task{Source: domain.SourceYunxiao}) {
		t.Fatal("P1-18: expected SourceYunxiao to be denied when worker:yunxiao_poll is NOT held")
	}
	if mgr.checkSingleSourceAlertOwnership(ctx, "task_incoming", "t3", "", &domain.Task{Source: domain.SourceDingTalkDida}) {
		t.Fatal("P1-18: expected SourceDingTalkDida to be denied when worker:dingtalk_intake is NOT held")
	}

	// 2) P1-13: rewritePayloadTaskIDBySyncKey in handleMobileAttachImage & rewritePayloadChatSessionIDBySyncKey in mobile chat RPCs.
	now := time.Now().UTC()
	_ = st.SaveTask(ctx, domain.Task{
		ID: "local_task_99", SyncKey: "yunxiao:org1:TASK-99", Source: domain.SourceYunxiao,
		Title: "Synced Task", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	})
	_ = st.SaveChatSession(ctx, domain.ChatSession{
		ID: "local_chat_88", SyncKey: "chat:shared-88", Title: "Synced Chat", CreatedAt: now, UpdatedAt: now,
	})

	var seenMu sync.Mutex
	seenPayloads := map[string]map[string]any{}
	mgrRPC := NewManager(Options{
		Store: st,
		RPCFn: func(_ context.Context, action string, raw json.RawMessage) (any, error) {
			var mp map[string]any
			_ = json.Unmarshal(raw, &mp)
			seenMu.Lock()
			seenPayloads[action] = mp
			seenMu.Unlock()
			return map[string]any{"ok": true}, nil
		},
	})

	attRaw, _ := json.Marshal(map[string]any{
		"taskId":     "foreign_task_1",
		"syncKey":    "yunxiao:org1:TASK-99",
		"name":       "shot.png",
		"mimeType":   "image/png",
		"dataBase64": "AAAA",
	})
	if r := mgrRPC.dispatchMobileAction(ctx, "pub1", "mobile.attachImage", attRaw); !r.OK {
		t.Fatalf("mobile.attachImage failed: %+v", r)
	}
	chatRaw, _ := json.Marshal(map[string]any{
		"sessionId":      "foreign_chat_1",
		"sessionSyncKey": "chat:shared-88",
		"text":           "hello",
	})
	for _, act := range []string{"mobile.sendChatMessage", "mobile.stopChatTurn", "mobile.getChatSession"} {
		if r := mgrRPC.dispatchMobileAction(ctx, "pub1", act, chatRaw); !r.OK {
			t.Fatalf("%s failed: %+v", act, r)
		}
	}

	seenMu.Lock()
	defer seenMu.Unlock()
	if got := seenPayloads["attachBytes"]["taskId"]; got != "local_task_99" {
		t.Fatalf("P1-13: mobile.attachImage did not rewrite taskId via syncKey, got %v", got)
	}
	for _, act := range []string{"sendChatMessage", "stopChatTurn", "getChatSession"} {
		if got := seenPayloads[act]["sessionId"]; got != "local_chat_88" {
			t.Fatalf("P1-13: %s did not rewrite sessionId via sessionSyncKey, got %v", act, got)
		}
	}
}
