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
	"os"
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

func parseTestQR(t *testing.T, uri string) connectproto.QRPairingPayload {
	t.Helper()
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse qr uri: %v", err)
	}
	raw, err := connectproto.DecodeB64(u.Query().Get("d"))
	if err != nil {
		t.Fatalf("decode qr payload: %v", err)
	}
	var p connectproto.QRPairingPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("unmarshal qr payload: %v", err)
	}
	return p
}

func testEdgeSign(priv ed25519.PrivateKey, pubB64, hostID string, tsMs int64, nonce string, req *http.Request) {
	req.Header.Set("X-StarHelm-Device-Pub", pubB64)
	req.Header.Set("X-StarHelm-Ts", fmt.Sprintf("%d", tsMs))
	req.Header.Set("X-StarHelm-Nonce", nonce)
	req.Header.Set("X-StarHelm-Sig", connectproto.SignEdgeAuth(priv, hostID, tsMs, nonce))
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting: %s", msg)
}

func TestConnectDefaultOffAndFullRelayE2EEFlow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// 1. Default OFF: zero open ports, zero tunnel!
	cfg0, _ := st.LoadSettings(ctx)
	if cfg0.EffectiveConnectConfig().Enabled {
		t.Fatalf("expected Connect disabled by default")
	}

	// Start real stateless Go Relay server
	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	var pushMu sync.Mutex
	var capturedPushes []connectproto.RelayPushDispatchRequest
	relaySrv.SetPushObserver(func(req connectproto.RelayPushDispatchRequest) {
		pushMu.Lock()
		capturedPushes = append(capturedPushes, req)
		pushMu.Unlock()
	})

	var createCalls atomic.Int32
	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			if action == "createLocalTask" {
				n := createCalls.Add(1)
				return map[string]any{"id": fmt.Sprintf("task_%d", n), "title": "from mobile"}, nil
			}
			return map[string]any{"ok": true, "action": action}, nil
		},
		SnapFn: func(ctx context.Context) (domain.Snapshot, error) {
			return domain.Snapshot{
				Settings: domain.DefaultSettings(),
				Stations: []domain.StationProbe{
					{ID: domain.StationClaude, Name: "Claude Code", Ready: true, AvailableModels: []string{"claude-sonnet-4"}},
				},
				Tasks: []domain.Task{
					{ID: "t_1", Title: "修复列表接口", Status: domain.StatusReview, Summary: "已完成实现与单测"},
				},
			}, nil
		},
	})
	defer mgr.Close()

	go mgr.RunLoop(ctx)
	time.Sleep(80 * time.Millisecond)
	if st0 := mgr.Status(ctx); st0.Enabled || st0.LANReachable || st0.RelayConnected {
		t.Fatalf("expected completely idle when disabled, got %+v", st0)
	}

	// 2. Enable Connect pointed at our local Relay server
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = "Dev-PC"
		cc.RelayURL = relayHTTP.URL
		cc.PreferredPort = 19987
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("enable connect: %v", err)
	}
	mgr.OnSettingsChanged(ctx)

	waitUntil(t, 5*time.Second, func() bool {
		return mgr.Status(ctx).RelayConnected && relaySrv.HostsOnline() == 1
	}, "desktop tunnel connected to relay")

	// 3. Unauthorized phone MUST be rejected 403 at Relay edge (zero LAN IP leak!)
	roguePub, roguePriv, _ := connectproto.GenerateEd25519Keypair()
	roguePubB64 := connectproto.EncodeB64(roguePub)
	hostID := mgr.Status(ctx).HostID
	rogueReq, _ := http.NewRequest(http.MethodGet, relayHTTP.URL+"/v1/hosts/"+hostID+"/routes", nil)
	testEdgeSign(roguePriv, roguePubB64, hostID, time.Now().UnixMilli(), "rogue-nonce-1", rogueReq)
	rogueResp, err := http.DefaultClient.Do(rogueReq)
	if err != nil {
		t.Fatalf("rogue routes req: %v", err)
	}
	rogueResp.Body.Close()
	if rogueResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized device at relay edge, got %d", rogueResp.StatusCode)
	}

	// 4. Clock skew >60s returns 401 clock_skew with serverTimeMs
	skewReq, _ := http.NewRequest(http.MethodGet, relayHTTP.URL+"/v1/hosts/"+hostID+"/routes", nil)
	oldTs := time.Now().Add(-5 * time.Minute).UnixMilli()
	testEdgeSign(roguePriv, roguePubB64, hostID, oldTs, "skew-nonce-1", skewReq)
	skewResp, err := http.DefaultClient.Do(skewReq)
	if err != nil {
		t.Fatalf("skew req: %v", err)
	}
	var skewBody connectproto.ClockSkewErrorBody
	_ = json.NewDecoder(skewResp.Body).Decode(&skewBody)
	skewResp.Body.Close()
	if skewResp.StatusCode != http.StatusUnauthorized || skewBody.Code != "clock_skew" || skewBody.ServerTimeMs == 0 {
		t.Fatalf("expected 401 clock_skew with serverTimeMs, got %d %+v", skewResp.StatusCode, skewBody)
	}

	// 5. Generate 3-min QR pairing session & pair OVER RELAY (simulating 5G / isolated Wi-Fi!)
	pairSess, err := mgr.StartPairingSession(ctx)
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	if !strings.HasPrefix(pairSess.QRDataURL, "data:image/png;base64,") {
		t.Fatalf("expected PNG data URL for QR code")
	}
	qr := parseTestQR(t, pairSess.PairURI)
	hostPubBytes, _ := connectproto.DecodeB64(qr.HostPubKey)
	hostPairXPub, _ := connectproto.DecodeB64(qr.PairX25519Pub)
	if connectproto.DeriveHostID(ed25519.PublicKey(hostPubBytes)) != qr.HostID {
		t.Fatalf("self-certifying hostId mismatch")
	}

	// Allow sync_state message to reach Relay
	time.Sleep(120 * time.Millisecond)

	devPub, devPriv, _ := connectproto.GenerateEd25519Keypair()
	devPubB64 := connectproto.EncodeB64(devPub)
	clientPairX, _ := connectproto.GenerateX25519Keypair()
	clientPairXPubB64 := connectproto.EncodeB64(clientPairX.PublicKey().Bytes())
	pairTs := time.Now().UnixMilli()
	pairNonce := "pair-nonce-123456"
	pairSig := ed25519.Sign(devPriv, []byte(fmt.Sprintf("starhelm-pair-v1|%s|%s|%s|%s|%d|%s", qr.HostID, qr.PairCode, devPubB64, clientPairXPubB64, pairTs, pairNonce)))
	plainPair, _ := json.Marshal(connectproto.PairRequestBody{
		PairCode:      qr.PairCode,
		DeviceName:    "Test iPhone 16",
		Platform:      "ios",
		DevicePubKey:  devPubB64,
		ClientXPubB64: clientPairXPubB64,
		TsMs:          pairTs,
		Nonce:         pairNonce,
		SignatureB64:  connectproto.EncodeB64(pairSig),
	})
	encX, encN, encCT, err := connectproto.EncryptPairPayload(hostPairXPub, qr.HostID, plainPair)
	if err != nil {
		t.Fatalf("EncryptPairPayload: %v", err)
	}
	envBytes, _ := json.Marshal(connectproto.PairRequestEnvelope{
		HostID:        qr.HostID,
		DevicePubKey:  devPubB64,
		ClientXPubB64: encX,
		NonceB64:      encN,
		CiphertextB64: encCT,
	})

	pairHTTPReq, _ := http.NewRequest(http.MethodPost, relayHTTP.URL+"/h/"+qr.HostID+"/pair", bytes.NewReader(envBytes))
	pairHTTPReq.Header.Set("Content-Type", "application/json")
	edgeNonce := "pair-edge-nonce-1"
	pairHTTPReq.Header.Set("X-StarHelm-Device-Pub", devPubB64)
	pairHTTPReq.Header.Set("X-StarHelm-Ts", fmt.Sprintf("%d", pairTs))
	pairHTTPReq.Header.Set("X-StarHelm-Nonce", edgeNonce)
	pairHTTPReq.Header.Set("X-StarHelm-Pair-Proof", connectproto.ComputePairProof(connectproto.PairCodeHash(qr.PairCode), qr.HostID, devPubB64, pairTs, edgeNonce))
	pairResp, err := http.DefaultClient.Do(pairHTTPReq)
	if err != nil {
		t.Fatalf("pair over relay: %v", err)
	}
	var pairResBody connectproto.PairResponseBody
	_ = json.NewDecoder(pairResp.Body).Decode(&pairResBody)
	pairResp.Body.Close()
	if pairResp.StatusCode != http.StatusOK || pairResBody.Status != "paired" {
		t.Fatalf("expected paired over relay, got %d %+v", pairResp.StatusCode, pairResBody)
	}

	// Verify single-use pairCode cannot be replayed
	time.Sleep(80 * time.Millisecond)
	replayPairReq, _ := http.NewRequest(http.MethodPost, relayHTTP.URL+"/h/"+qr.HostID+"/pair", bytes.NewReader(envBytes))
	replayPairReq.Header.Set("Content-Type", "application/json")
	replayEdgeNonce := "pair-edge-nonce-2"
	replayPairReq.Header.Set("X-StarHelm-Device-Pub", devPubB64)
	replayPairReq.Header.Set("X-StarHelm-Ts", fmt.Sprintf("%d", time.Now().UnixMilli()))
	replayPairReq.Header.Set("X-StarHelm-Nonce", replayEdgeNonce)
	replayPairReq.Header.Set("X-StarHelm-Pair-Proof", connectproto.ComputePairProof(connectproto.PairCodeHash(qr.PairCode), qr.HostID, devPubB64, time.Now().UnixMilli(), replayEdgeNonce))
	replayPairResp, _ := http.DefaultClient.Do(replayPairReq)
	replayPairResp.Body.Close()
	if replayPairResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on reused single-use pairCode, got %d", replayPairResp.StatusCode)
	}

	// 6. Authorized phone queries Relay routes -> 200 OK with routes!
	rtReq, _ := http.NewRequest(http.MethodGet, relayHTTP.URL+"/v1/hosts/"+qr.HostID+"/routes", nil)
	testEdgeSign(devPriv, devPubB64, qr.HostID, time.Now().UnixMilli(), "routes-ok-1", rtReq)
	rtResp, err := http.DefaultClient.Do(rtReq)
	if err != nil {
		t.Fatalf("routes ok req: %v", err)
	}
	var rtBody connectproto.RelayRoutesResponse
	_ = json.NewDecoder(rtResp.Body).Decode(&rtBody)
	rtResp.Body.Close()
	if rtResp.StatusCode != http.StatusOK || !rtBody.Online || len(rtBody.Routes) == 0 {
		t.Fatalf("expected online routes, got %d %+v", rtResp.StatusCode, rtBody)
	}

	// 7. E2EE Handshake OVER RELAY
	cXPriv, _ := connectproto.GenerateX25519Keypair()
	cXPubB64 := connectproto.EncodeB64(cXPriv.PublicKey().Bytes())
	hsTs := time.Now().UnixMilli()
	hsNonce := "hs-nonce-0001"
	hsSig := ed25519.Sign(devPriv, []byte(fmt.Sprintf("starhelm-hs-req-v1|%s|%s|%s|%d|%s", qr.HostID, devPubB64, cXPubB64, hsTs, hsNonce)))
	hsReqBytes, _ := json.Marshal(connectproto.HandshakeRequest{
		HostID:        qr.HostID,
		DevicePubKey:  devPubB64,
		ClientXPubB64: cXPubB64,
		TsMs:          hsTs,
		Nonce:         hsNonce,
		SignatureB64:  connectproto.EncodeB64(hsSig),
	})
	hsHTTPReq, _ := http.NewRequest(http.MethodPost, relayHTTP.URL+"/h/"+qr.HostID+"/api/handshake", bytes.NewReader(hsReqBytes))
	hsHTTPReq.Header.Set("Content-Type", "application/json")
	testEdgeSign(devPriv, devPubB64, qr.HostID, time.Now().UnixMilli(), "hs-edge-1", hsHTTPReq)
	hsResp, err := http.DefaultClient.Do(hsHTTPReq)
	if err != nil {
		t.Fatalf("handshake over relay: %v", err)
	}
	var hsBody connectproto.HandshakeResponse
	_ = json.NewDecoder(hsResp.Body).Decode(&hsBody)
	hsResp.Body.Close()
	if hsResp.StatusCode != http.StatusOK || hsBody.SessionID == "" || hsBody.Token == "" {
		t.Fatalf("handshake failed: %d %+v", hsResp.StatusCode, hsBody)
	}

	hXBytes, _ := connectproto.DecodeB64(hsBody.HostXPubB64)
	th := connectproto.HandshakeTranscriptHash(qr.HostID, ed25519.PublicKey(hostPubBytes), devPub, cXPriv.PublicKey().Bytes(), hXBytes, hsTs, hsNonce)
	hSigBytes, _ := connectproto.DecodeB64(hsBody.HostSigB64)
	if !ed25519.Verify(ed25519.PublicKey(hostPubBytes), th, hSigBytes) {
		t.Fatalf("desktop handshake signature invalid")
	}
	hXPub, _ := cXPriv.Curve().NewPublicKey(hXBytes)
	shared, _ := cXPriv.ECDH(hXPub)
	c2sKey, s2cKey, err := connectproto.DeriveSessionKeys(shared, th)
	if err != nil {
		t.Fatalf("DeriveSessionKeys: %v", err)
	}

	callEncryptedRPC := func(action string, payload any, reqID string) (int, connectproto.MobileRPCResponse) {
		pRaw, _ := json.Marshal(payload)
		plain, _ := json.Marshal(connectproto.MobileRPCRequest{Action: action, Payload: pRaw, ClientRequestID: reqID})
		n, _ := connectproto.RandomNonce96()
		ts := time.Now().UnixMilli()
		aad := []byte(fmt.Sprintf("%s|%d", hsBody.SessionID, ts))
		ct, _ := connectproto.EncryptAESGCM(c2sKey, n, plain, aad)
		eb, _ := json.Marshal(connectproto.EncryptedHTTPEnvelope{
			SessionID:     hsBody.SessionID,
			TsMs:          ts,
			NonceB64:      connectproto.EncodeB64(n),
			CiphertextB64: connectproto.EncodeB64(ct),
		})
		req, _ := http.NewRequest(http.MethodPost, relayHTTP.URL+"/h/"+qr.HostID+"/api/rpc", bytes.NewReader(eb))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+hsBody.Token)
		edgeN, _ := connectproto.RandomToken(10)
		testEdgeSign(devPriv, devPubB64, qr.HostID, time.Now().UnixMilli(), edgeN, req)
		resp, rErr := http.DefaultClient.Do(req)
		if rErr != nil {
			t.Fatalf("rpc %s: %v", action, rErr)
		}
		defer resp.Body.Close()
		var outEnv connectproto.EncryptedHTTPEnvelope
		_ = json.NewDecoder(resp.Body).Decode(&outEnv)
		rn, _ := connectproto.DecodeB64(outEnv.NonceB64)
		rct, _ := connectproto.DecodeB64(outEnv.CiphertextB64)
		pt, decErr := connectproto.DecryptAESGCM(s2cKey, rn, rct, []byte(fmt.Sprintf("%s|%d", hsBody.SessionID, outEnv.TsMs)))
		if decErr != nil {
			t.Fatalf("decrypt rpc resp %s: %v", action, decErr)
		}
		var rpcRes connectproto.MobileRPCResponse
		_ = json.Unmarshal(pt, &rpcRes)
		return resp.StatusCode, rpcRes
	}

	// 8. Allowlisted RPCs work + write idempotency (clientRequestId) prevents duplicate creates!
	code, bsResp := callEncryptedRPC("mobile.bootstrap", map[string]any{}, "")
	if code != 200 || !bsResp.OK {
		t.Fatalf("mobile.bootstrap failed: %d %+v", code, bsResp)
	}
	code1, cResp1 := callEncryptedRPC("mobile.createTask", map[string]any{"title": "新任务"}, "idemp-key-1")
	code2, cResp2 := callEncryptedRPC("mobile.createTask", map[string]any{"title": "新任务"}, "idemp-key-1")
	if code1 != 200 || code2 != 200 || !cResp1.OK || !cResp2.OK || createCalls.Load() != 1 {
		t.Fatalf("idempotency failed: calls=%d resp1=%+v resp2=%+v", createCalls.Load(), cResp1, cResp2)
	}
	for _, autoAct := range []string{
		"mobile.listAutomations",
		"mobile.listAutomationTemplates",
		"mobile.saveAutomation",
		"mobile.toggleAutomation",
		"mobile.runAutomationNow",
		"mobile.listAutomationRuns",
		"mobile.testAutomationCallback",
		"mobile.deleteAutomation",
	} {
		aCode, aResp := callEncryptedRPC(autoAct, map[string]any{"id": "auto_1"}, "")
		if aCode != 200 || !aResp.OK {
			t.Fatalf("automation RPC %s failed: %d %+v", autoAct, aCode, aResp)
		}
	}

	// 9. Strict Positive Allowlist: high-risk desktop RPCs MUST be rejected with 403 forbidden_rpc!
	for _, forbidden := range []string{"saveSettings", "confirmQuit", "relaunchElevated", "deleteTasks", "installOrUpdateStation"} {
		fCode, fResp := callEncryptedRPC(forbidden, map[string]any{}, "")
		if fCode != http.StatusForbidden || fResp.OK || fResp.Code != "forbidden_rpc" {
			t.Fatalf("expected 403 forbidden_rpc for %s, got %d %+v", forbidden, fCode, fResp)
		}
	}

	// 10. Push token registration + default rich push + opt-in privacy-masked push dispatch
	codeP, pResp := callEncryptedRPC("mobile.registerPush", connectproto.PushRegisterRequest{
		PushToken:        "ExponentPushToken[test123]",
		Platform:         "ios",
		PushChannel:      "apns",
		NotifyCheckpoint: true,
		NotifyDone:       true,
		NotifyCodeReview: true,
	}, "")
	if codeP != 200 || !pResp.OK {
		t.Fatalf("registerPush failed: %d %+v", codeP, pResp)
	}
	// Default (PrivacyPushMode=false): rich scenario title & body are preserved!
	richTitle, richBody := FormatScenarioPush("task_done", "修复订单导出超时", "已定位慢查询并补充索引，单测通过", "Claude Code", false)
	mgr.DispatchPushEvent(ctx, "task_done", "task", "t_rich", richTitle, richBody)
	waitUntil(t, 3*time.Second, func() bool {
		pushMu.Lock()
		defer pushMu.Unlock()
		return len(capturedPushes) == 1
	}, "relay received rich push")
	pushMu.Lock()
	gotRich := capturedPushes[0]
	pushMu.Unlock()
	if !strings.Contains(gotRich.Title, "修复订单导出超时") || !strings.Contains(gotRich.Body, "Claude Code") || gotRich.TargetID != "t_rich" {
		t.Fatalf("expected rich push to carry task title and station summary, got: %+v", gotRich)
	}
	// Rapid duplicate push for exact same event+target is suppressed within 15s
	mgr.DispatchPushEvent(ctx, "task_done", "task", "t_rich", richTitle, richBody)
	time.Sleep(150 * time.Millisecond)
	pushMu.Lock()
	dupLen := len(capturedPushes)
	pushMu.Unlock()
	if dupLen != 1 {
		t.Fatalf("expected rapid duplicate push to be deduplicated, got count=%d", dupLen)
	}

	// Opt-in PrivacyPushMode=true masks sensitive project/task details while preserving deep-link IDs
	cfgPriv, _ := st.LoadSettings(ctx)
	ccPriv := cfgPriv.EffectiveConnectConfig()
	ccPriv.PrivacyPushMode = true
	cfgPriv.Connect = &ccPriv
	if err := st.SaveSettings(ctx, cfgPriv); err != nil {
		t.Fatalf("SaveSettings privacy mode: %v", err)
	}
	mgr.DispatchPushEvent(ctx, "checkpoint", "task", "t_1", "绝密项目名-财务修复", "内部敏感代码细节")
	waitUntil(t, 3*time.Second, func() bool {
		pushMu.Lock()
		defer pushMu.Unlock()
		return len(capturedPushes) == 2
	}, "relay received privacy-masked push")
	pushMu.Lock()
	gotPush := capturedPushes[1]
	pushMu.Unlock()
	if strings.Contains(gotPush.Title+gotPush.Body, "绝密") || gotPush.TargetID != "t_1" || gotPush.HostID != qr.HostID {
		t.Fatalf("push privacy masking or deep-link fields broken: %+v", gotPush)
	}
	// Restore PrivacyPushMode=false
	ccPriv.PrivacyPushMode = false
	cfgPriv.Connect = &ccPriv
	_ = st.SaveSettings(ctx, cfgPriv)

	// 11. Encrypted WebSocket OVER RELAY + 100ms terminal coalescing + instant revocation!
	wsTs := time.Now().UnixMilli()
	wsNonce := "ws-edge-1"
	wsSig := connectproto.SignEdgeAuth(devPriv, qr.HostID, wsTs, wsNonce)
	wsURL := strings.Replace(relayHTTP.URL, "http://", "ws://", 1) +
		fmt.Sprintf("/h/%s/ws?sid=%s&token=%s&dp=%s&ts=%d&nonce=%s&sig=%s",
			qr.HostID, url.QueryEscape(hsBody.SessionID), url.QueryEscape(hsBody.Token),
			url.QueryEscape(devPubB64), wsTs, wsNonce, url.QueryEscape(wsSig))
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial E2EE ws over relay: %v", err)
	}
	defer wsConn.CloseNow()

	// Burst 10 terminal screen updates -> coalesced into 1 frame!
	for i := 0; i < 10; i++ {
		mgr.BroadcastDesktopEvent("task:screen", map[string]any{"taskId": "t_1", "screen": fmt.Sprintf("frame-%d", i)})
	}
	rCtx, rCancel := context.WithTimeout(ctx, 2*time.Second)
	_, rawWS, err := wsConn.Read(rCtx)
	rCancel()
	if err != nil {
		t.Fatalf("read coalesced ws frame: %v", err)
	}
	var wsFrame connectproto.EncryptedWSFrame
	_ = json.Unmarshal(rawWS, &wsFrame)
	wsPT, err := connectproto.DecryptAESGCM(s2cKey, connectproto.CounterNonce(connectproto.DirServerToClient, wsFrame.Seq), mustB64(t, wsFrame.CiphertextB64), []byte(hsBody.SessionID))
	if err != nil {
		t.Fatalf("decrypt ws frame: %v", err)
	}
	var wsEv connectproto.MobileWSEvent
	_ = json.Unmarshal(wsPT, &wsEv)
	if wsEv.Event != "task:screen" {
		t.Fatalf("expected coalesced task:screen event, got %+v", wsEv)
	}

	// Revoke device -> WS drops immediately AND Relay edge rejects future requests with 403!
	if err := mgr.RevokeDevice(ctx, pairResBody.DeviceID); err != nil {
		t.Fatalf("RevokeDevice: %v", err)
	}
	time.Sleep(150 * time.Millisecond)

	revReq, _ := http.NewRequest(http.MethodGet, relayHTTP.URL+"/v1/hosts/"+qr.HostID+"/routes", nil)
	testEdgeSign(devPriv, devPubB64, qr.HostID, time.Now().UnixMilli(), "after-revoke-1", revReq)
	revResp, _ := http.DefaultClient.Do(revReq)
	_, _ = io.ReadAll(revResp.Body)
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 at relay edge immediately after revocation, got %d", revResp.StatusCode)
	}
}

func TestConnectRequireConfirmCode6Gate(t *testing.T) {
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
		cc.PreferredPort = 19988
		cc.RequireConfirmCode = true
		s.Connect = &cc
		return nil
	})
	mgr := NewManager(Options{Store: st})
	defer mgr.Close()
	go mgr.RunLoop(ctx)

	waitUntil(t, 3*time.Second, func() bool {
		return mgr.Status(ctx).LANReachable
	}, "LAN listener started")

	pairSess, err := mgr.StartPairingSession(ctx)
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	qr := parseTestQR(t, pairSess.PairURI)
	hostPubBytes, _ := connectproto.DecodeB64(qr.HostPubKey)
	hostPairXPub, _ := connectproto.DecodeB64(qr.PairX25519Pub)
	devPub, devPriv, _ := connectproto.GenerateEd25519Keypair()
	devPubB64 := connectproto.EncodeB64(devPub)
	clientPairX, _ := connectproto.GenerateX25519Keypair()
	clientPairXPubB64 := connectproto.EncodeB64(clientPairX.PublicKey().Bytes())
	ts := time.Now().UnixMilli()
	nonce := "confirm6-nonce-1"
	sig := ed25519.Sign(devPriv, []byte(fmt.Sprintf("starhelm-pair-v1|%s|%s|%s|%s|%d|%s", qr.HostID, qr.PairCode, devPubB64, clientPairXPubB64, ts, nonce)))
	plain, _ := json.Marshal(connectproto.PairRequestBody{
		PairCode: qr.PairCode, DeviceName: "Pixel 9", Platform: "android",
		DevicePubKey: devPubB64, ClientXPubB64: clientPairXPubB64, TsMs: ts, Nonce: nonce, SignatureB64: connectproto.EncodeB64(sig),
	})
	ex, en, ect, _ := connectproto.EncryptPairPayload(hostPairXPub, qr.HostID, plain)
	eb, _ := json.Marshal(connectproto.PairRequestEnvelope{HostID: qr.HostID, DevicePubKey: devPubB64, ClientXPubB64: ex, NonceB64: en, CiphertextB64: ect})

	doneCh := make(chan connectproto.PairResponseBody, 1)
	go func() {
		resp, err := http.Post(mgr.Status(ctx).LANURL+"/pair", "application/json", bytes.NewReader(eb))
		if err != nil {
			return
		}
		defer resp.Body.Close()
		var body connectproto.PairResponseBody
		_ = json.NewDecoder(resp.Body).Decode(&body)
		doneCh <- body
	}()

	waitUntil(t, 3*time.Second, func() bool {
		return mgr.Status(ctx).PendingApproval != nil
	}, "pending 6-digit approval appeared on desktop")

	ap := mgr.Status(ctx).PendingApproval
	expectedCode := connectproto.ConfirmCode6(ed25519.PublicKey(hostPubBytes), devPub, qr.PairCode)
	if ap.ConfirmCode6 != expectedCode {
		t.Fatalf("confirm code mismatch: desktop=%s expected=%s", ap.ConfirmCode6, expectedCode)
	}
	if err := mgr.ApprovePendingPair(ctx, ap.ID, true); err != nil {
		t.Fatalf("ApprovePendingPair: %v", err)
	}
	select {
	case res := <-doneCh:
		if res.Status != "paired" || res.ConfirmCode6 != expectedCode {
			t.Fatalf("unexpected confirm6 pair result: %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for pair response after approval")
	}
}

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := connectproto.DecodeB64(s)
	if err != nil {
		t.Fatalf("decode b64: %v", err)
	}
	return b
}

func TestPublicRelayLiveProbe(t *testing.T) {
	relayURL := strings.TrimRight(strings.TrimSpace(os.Getenv("STARHELM_PUBLIC_RELAY_PROBE_URL")), "/")
	if relayURL == "" {
		t.Skip("set STARHELM_PUBLIC_RELAY_PROBE_URL to run live public relay probe")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	st, err := store.Open(t.TempDir() + "/probe.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.AllowLAN = false
		cc.AllowTailscale = false
		cc.AllowRelay = true
		cc.HostName = "PublicRelayProbe"
		cc.RelayURL = relayURL
		cc.PreferredPort = 19997
		s.Connect = &cc
		return nil
	})

	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "echo": action}, nil
		},
		SnapFn: func(ctx context.Context) (domain.Snapshot, error) {
			return domain.Snapshot{}, nil
		},
	})
	defer mgr.Close()
	go mgr.RunLoop(ctx)

	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status(ctx).RelayConnected {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	stInfo := mgr.Status(ctx)
	if !stInfo.RelayConnected {
		t.Fatalf("desktop WSS tunnel did not connect: %s", stInfo.RelayError)
	}
	t.Logf("1. DESKTOP_WSS_CONNECTED endpoint=%s", stInfo.RelayEndpointURL)

	resp, err := http.Get(relayURL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	hb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	t.Logf("2. PUBLIC_HEALTHZ %s", strings.TrimSpace(string(hb)))

	ps, err := mgr.StartPairingSession(ctx)
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	time.Sleep(250 * time.Millisecond)

	qr := parseTestQR(t, ps.PairURI)
	devPub, devPriv, _ := connectproto.GenerateEd25519Keypair()
	devPubB64 := connectproto.EncodeB64(devPub)
	ephemX, _ := connectproto.GenerateX25519Keypair()
	ephemXPubB64 := connectproto.EncodeB64(ephemX.PublicKey().Bytes())
	hostPairX := mustB64(t, qr.PairX25519Pub)

	tsMs := time.Now().UnixMilli()
	nonce, _ := connectproto.RandomToken(12)
	pairSig := ed25519.Sign(devPriv, []byte(fmt.Sprintf("starhelm-pair-v1|%s|%s|%s|%s|%d|%s", qr.HostID, qr.PairCode, devPubB64, ephemXPubB64, tsMs, nonce)))
	ptBytes, _ := json.Marshal(connectproto.PairRequestBody{
		PairCode:      qr.PairCode,
		DeviceName:    "ProbePhone",
		Platform:      "ios",
		DevicePubKey:  devPubB64,
		ClientXPubB64: ephemXPubB64,
		TsMs:          tsMs,
		Nonce:         nonce,
		SignatureB64:  connectproto.EncodeB64(pairSig),
	})
	encX, encN, encCT, err := connectproto.EncryptPairPayload(hostPairX, qr.HostID, ptBytes)
	if err != nil {
		t.Fatalf("EncryptPairPayload: %v", err)
	}
	envBytes, _ := json.Marshal(connectproto.PairRequestEnvelope{
		HostID:        qr.HostID,
		DevicePubKey:  devPubB64,
		ClientXPubB64: encX,
		NonceB64:      encN,
		CiphertextB64: encCT,
	})
	baseHostURL := relayURL + "/h/" + qr.HostID
	pairReq, _ := http.NewRequestWithContext(ctx, "POST", baseHostURL+"/pair", bytes.NewReader(envBytes))
	pairReq.Header.Set("Content-Type", "application/json")
	edgeNonce, _ := connectproto.RandomToken(12)
	pairReq.Header.Set("X-StarHelm-Device-Pub", devPubB64)
	pairReq.Header.Set("X-StarHelm-Ts", fmt.Sprintf("%d", tsMs))
	pairReq.Header.Set("X-StarHelm-Nonce", edgeNonce)
	pairReq.Header.Set("X-StarHelm-Pair-Proof", connectproto.ComputePairProof(connectproto.PairCodeHash(qr.PairCode), qr.HostID, devPubB64, tsMs, edgeNonce))
	pairResp, err := http.DefaultClient.Do(pairReq)
	if err != nil {
		t.Fatalf("pair POST: %v", err)
	}
	pb, _ := io.ReadAll(pairResp.Body)
	pairResp.Body.Close()
	if pairResp.StatusCode != 200 {
		t.Fatalf("pair status=%d body=%s", pairResp.StatusCode, string(pb))
	}
	t.Logf("3. PUBLIC_E2EE_PAIR_OK %s", strings.TrimSpace(string(pb)))

	hsX, _ := connectproto.GenerateX25519Keypair()
	hsXPubB64 := connectproto.EncodeB64(hsX.PublicKey().Bytes())
	hsTs := time.Now().UnixMilli()
	hsNonce, _ := connectproto.RandomToken(12)
	hsSig := ed25519.Sign(devPriv, []byte(fmt.Sprintf("starhelm-hs-req-v1|%s|%s|%s|%d|%s", qr.HostID, devPubB64, hsXPubB64, hsTs, hsNonce)))
	hsBody, _ := json.Marshal(connectproto.HandshakeRequest{
		HostID:        qr.HostID,
		DevicePubKey:  devPubB64,
		ClientXPubB64: hsXPubB64,
		TsMs:          hsTs,
		Nonce:         hsNonce,
		SignatureB64:  connectproto.EncodeB64(hsSig),
	})
	hsReq, _ := http.NewRequestWithContext(ctx, "POST", baseHostURL+"/api/handshake", bytes.NewReader(hsBody))
	hsReq.Header.Set("Content-Type", "application/json")
	eNonce2, _ := connectproto.RandomToken(12)
	testEdgeSign(devPriv, devPubB64, qr.HostID, hsTs, eNonce2, hsReq)
	hsResp, err := http.DefaultClient.Do(hsReq)
	if err != nil {
		t.Fatalf("handshake POST: %v", err)
	}
	hb2, _ := io.ReadAll(hsResp.Body)
	hsResp.Body.Close()
	if hsResp.StatusCode != 200 {
		t.Fatalf("handshake status=%d body=%s", hsResp.StatusCode, string(hb2))
	}
	var hsOut connectproto.HandshakeResponse
	_ = json.Unmarshal(hb2, &hsOut)
	t.Logf("4. PUBLIC_HANDSHAKE_OK sessionId=%s", hsOut.SessionID)

	wsTs := time.Now().UnixMilli()
	wsNonce, _ := connectproto.RandomToken(12)
	wsSig := connectproto.EncodeB64(ed25519.Sign(devPriv, connectproto.EdgeAuthMessage(qr.HostID, wsTs, wsNonce)))
	wsBase := strings.Replace(baseHostURL, "https://", "wss://", 1)
	wsURL := fmt.Sprintf("%s/ws?sid=%s&token=%s&lastSeq=0&dp=%s&ts=%d&nonce=%s&sig=%s",
		wsBase, hsOut.SessionID, hsOut.Token, url.QueryEscape(devPubB64), wsTs, url.QueryEscape(wsNonce), url.QueryEscape(wsSig))
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("public client WSS dial failed: %v", err)
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "ok")
	t.Log("5. PUBLIC_CLIENT_WSS_OK")
}

func TestBroadcastLiveScreenDeltaMaterializesFullScreenAndSplitAllowlist(t *testing.T) {
	for _, act := range []string{
		"mobile.prepareTaskSplit",
		"mobile.splitTaskProposal",
		"mobile.applyTaskSplit",
		"mobile.refreshSplitChildren",
		"mobile.syncSplitChildrenFromYunxiao",
		"mobile.retrySplitChildYunxiao",
		"mobile.removeSplitChild",
		"mobile.saveSplitProjectRules",
		"mobile.setTaskSplitReviewed",
		"mobile.handoffTaskWithoutSplit",
		"mobile.clearSplitRoleAssignee",
		"mobile.saveSplitRoles",
		"mobile.saveSplitMemberProfiles",
		"mobile.adviseCheckpoint",
	} {
		if !IsMobileActionAllowed(act) {
			t.Fatalf("expected mobile action %q to be allowlisted", act)
		}
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{
		Store: st,
		ScreenFn: func(_ context.Context, taskID string) (string, uint64) {
			if taskID == "t_live" {
				return "line1\nline2\nlive-tail-output", 42
			}
			return "", 0
		},
	})
	mgr.running = true

	// Attach an active mock mobile WS session to receive streamed task:screen frames.
	sendCh := make(chan connectproto.MobileWSEvent, 8)
	mgr.mu.Lock()
	mgr.sessions["s_screen_test"] = &mobileSession{
		sessionID: "s_screen_test",
		role:      PeerRoleMobile,
		connected: true,
		wsSendCh:  sendCh,
	}
	mgr.mu.Unlock()

	// Simulate desktop emitting a line-delta frame (no "screen" key) -> mobile MUST receive full materialized screen!
	mgr.BroadcastDesktopEvent("task:screen", map[string]any{
		"taskId":    "t_live",
		"delta":     true,
		"keepLines": 1,
		"tail":      "live-tail-output",
		"seq":       42,
	})
	mgr.flushCoalescedTerminalEvents()

	var ev connectproto.MobileWSEvent
	select {
	case ev = <-sendCh:
	default:
		t.Fatal("expected materialized task:screen event streamed to active mobile session")
	}

	// Verify task:screen does NOT pollute evRing.
	mgr.evMu.Lock()
	ringLen := len(mgr.evRing)
	mgr.evMu.Unlock()
	if ringLen != 0 {
		t.Fatalf("expected evRing to stay empty for ephemeral task:screen frames, got %d", ringLen)
	}

	mp, ok := ev.Payload.(map[string]any)
	if !ok {
		t.Fatalf("expected map payload, got %T", ev.Payload)
	}
	if mp["screen"] != "line1\nline2\nlive-tail-output" {
		t.Fatalf("expected materialized full screen from ScreenFn, got %#v", mp)
	}

	// Simulate map[string]string burst payload (scheduler.go:4725/4782)
	mgr.BroadcastDesktopEvent("task:screen", map[string]string{
		"taskId": "t_burst",
		"screen": "burst-screen-content",
	})
	mgr.flushCoalescedTerminalEvents()

	var ev2 connectproto.MobileWSEvent
	select {
	case ev2 = <-sendCh:
	default:
		t.Fatal("expected normalized burst task:screen event streamed to active mobile session")
	}
	mp2, ok := ev2.Payload.(map[string]any)
	if !ok || mp2["screen"] != "burst-screen-content" || mp2["taskId"] != "t_burst" {
		t.Fatalf("expected normalized map[string]string screen event, got %#v", ev2.Payload)
	}
}

func TestMobileTaskEditCommentAndDingTalkRPCs(t *testing.T) {
	for _, act := range []string{
		"mobile.fetchTaskMeta",
		"mobile.editTask",
		"mobile.togglePinTask",
		"mobile.shelveTask",
		"mobile.unshelveTask",
		"mobile.archiveTask",
		"mobile.reopenTask",
		"mobile.addTaskComment",
		"mobile.editTaskComment",
		"mobile.deleteTaskComment",
		"mobile.getDingTalkReplyContext",
		"mobile.listDingTalkDirectory",
		"mobile.listDingTalkGroupMembers",
		"mobile.searchDingTalkGroups",
		"mobile.polishDingTalkReply",
		"mobile.sendDingTalkReply",
		"mobile.testNotification",
	} {
		if !IsMobileActionAllowed(act) {
			t.Fatalf("expected mobile action %q to be allowlisted", act)
		}
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var seenAction string
	var seenPayload []byte
	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(_ context.Context, action string, raw json.RawMessage) (any, error) {
			seenAction = action
			seenPayload = append([]byte(nil), raw...)
			switch action {
			case "sendDingTalkReply":
				var req domain.DingTalkReplyRequest
				if err := json.Unmarshal(raw, &req); err != nil {
					return nil, err
				}
				if !req.NoDesktopFallback {
					return nil, fmt.Errorf("expected noDesktopFallback=true from mobile")
				}
				return domain.DingTalkReplyResult{
					Sent:          false,
					Method:        "fallback_clipboard",
					Target:        req.Target,
					ClipboardText: req.Content,
					Message:       "fallback ok",
				}, nil
			case "editTask":
				return map[string]any{
					"task":     map[string]any{"id": "t1", "title": "Updated"},
					"snapshot": domain.Snapshot{Settings: domain.AppSettings{YunxiaoToken: "SECRET"}},
				}, nil
			case "addTaskComment":
				return map[string]any{
					"comment":  domain.TaskComment{ID: "c1", Content: "hello"},
					"snapshot": domain.Snapshot{Settings: domain.AppSettings{DidaToken: "SECRET"}},
				}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})

	// 1. mobile.sendDingTalkReply must set noDesktopFallback=true
	resp := mgr.executeMobileRPC(context.Background(), "dev-pub", connectproto.MobileRPCRequest{
		Action:  "mobile.sendDingTalkReply",
		Payload: json.RawMessage(`{"taskId":"t1","targetMode":"group","target":"研发群","content":"已修复"}`),
	})
	if !resp.OK || seenAction != "sendDingTalkReply" {
		t.Fatalf("mobile.sendDingTalkReply failed: ok=%v err=%s action=%s payload=%s", resp.OK, resp.Error, seenAction, string(seenPayload))
	}

	// 2. mobile.editTask must strip snapshot while keeping task
	respEdit := mgr.executeMobileRPC(context.Background(), "dev-pub", connectproto.MobileRPCRequest{
		Action:  "mobile.editTask",
		Payload: json.RawMessage(`{"taskId":"t1","title":"Updated","tags":["紧急"]}`),
	})
	if !respEdit.OK {
		t.Fatalf("mobile.editTask failed: %s", respEdit.Error)
	}
	mpEdit, ok := respEdit.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map data, got %T", respEdit.Data)
	}
	if _, leaked := mpEdit["snapshot"]; leaked {
		t.Fatalf("snapshot leaked to mobile on mobile.editTask!")
	}
	if _, hasTask := mpEdit["task"]; !hasTask {
		t.Fatalf("expected task preserved in mobile.editTask response, got %#v", mpEdit)
	}

	// 3. mobile.addTaskComment must strip snapshot while keeping comment
	respCmt := mgr.executeMobileRPC(context.Background(), "dev-pub", connectproto.MobileRPCRequest{
		Action:  "mobile.addTaskComment",
		Payload: json.RawMessage(`{"taskId":"t1","content":"hello"}`),
	})
	if !respCmt.OK {
		t.Fatalf("mobile.addTaskComment failed: %s", respCmt.Error)
	}
	mpCmt, ok := respCmt.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map data, got %T", respCmt.Data)
	}
	if _, leaked := mpCmt["snapshot"]; leaked {
		t.Fatalf("snapshot leaked to mobile on mobile.addTaskComment!")
	}
	if _, hasCmt := mpCmt["comment"]; !hasCmt {
		t.Fatalf("expected comment preserved in mobile.addTaskComment response, got %#v", mpCmt)
	}
}

func TestSendTestNotificationBroadcastsAndReportsStatus(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := domain.DefaultSettings()
	cfg.Connect = &domain.ConnectConfig{Enabled: true}
	if err := st.SaveSettings(context.Background(), cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if err := st.UpsertPairedMobileDevice(context.Background(), domain.PairedMobileDevice{
		ID:           "mob_1",
		DevicePubKey: "pub_1",
		Name:         "Test Phone",
		Platform:     "android",
	}); err != nil {
		t.Fatalf("UpsertPairedMobileDevice: %v", err)
	}

	mgr := NewManager(Options{Store: st})
	mgr.running = true

	// 1. Offline device without push token/webhook -> honest diagnostic message, ok=false
	resOff, err := mgr.SendTestNotification(context.Background(), "", "")
	if err != nil {
		t.Fatalf("SendTestNotification offline err: %v", err)
	}
	if resOff.OK || resOff.OnlineDevices != 0 || resOff.PairedDevices != 1 {
		t.Fatalf("unexpected offline result: %+v", resOff)
	}

	// 2. Simulate 1 online session -> broadcasts connect:test_notify and returns ok=true
	mgr.mu.Lock()
	mgr.sessions["s1"] = &mobileSession{devicePubKey: "pub_1", connected: true}
	mgr.mu.Unlock()

	resOn, err := mgr.SendTestNotification(context.Background(), "测试标题", "测试正文")
	if err != nil {
		t.Fatalf("SendTestNotification online err: %v", err)
	}
	if !resOn.OK || !resOn.WSBroadcasted || resOn.OnlineDevices != 1 {
		t.Fatalf("unexpected online result: %+v", resOn)
	}
	mgr.evMu.Lock()
	defer mgr.evMu.Unlock()
	if len(mgr.evRing) == 0 || mgr.evRing[len(mgr.evRing)-1].event.Event != "connect:test_notify" {
		t.Fatalf("expected connect:test_notify in evRing, got %+v", mgr.evRing)
	}
}

func TestMobileTaskStartAtSummaryAndCreate(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	existing := domain.Task{
		ID:        "t_span_1",
		Title:     "跨多天任务",
		Status:    domain.StatusInbox,
		Source:    domain.SourceLocal,
		StartAt:   "2026-12-19",
		DueAt:     "2026-12-22 18:00",
		Priority:  4,
		CreatedAt: now,
		UpdatedAt: now,
	}

	var createdPayload map[string]any
	mgr := NewManager(Options{
		Store: st,
		SnapFn: func(context.Context) (domain.Snapshot, error) {
			return domain.Snapshot{Tasks: []domain.Task{existing}}, nil
		},
		RPCFn: func(_ context.Context, action string, raw json.RawMessage) (any, error) {
			if action != "createLocalTask" {
				return map[string]any{"ok": true}, nil
			}
			if err := json.Unmarshal(raw, &createdPayload); err != nil {
				return nil, err
			}
			newTask := domain.Task{
				ID:        "t_span_new",
				Title:     fmt.Sprint(createdPayload["title"]),
				Status:    domain.StatusInbox,
				Source:    domain.SourceLocal,
				StartAt:   fmt.Sprint(createdPayload["startAt"]),
				DueAt:     fmt.Sprint(createdPayload["due"]),
				CreatedAt: now.Add(time.Second),
				UpdatedAt: now.Add(time.Second),
			}
			return domain.Snapshot{Tasks: []domain.Task{existing, newTask}}, nil
		},
	})

	// 1. mobile.listTasks exposes startAt on MobileTaskSummary
	listResp := mgr.executeMobileRPC(context.Background(), "dev-pub", connectproto.MobileRPCRequest{
		Action: "mobile.listTasks",
	})
	if !listResp.OK {
		t.Fatalf("mobile.listTasks failed: %s", listResp.Error)
	}
	listData := listResp.Data.(map[string]any)
	summaries, ok := listData["tasks"].([]MobileTaskSummary)
	if !ok || len(summaries) != 1 {
		t.Fatalf("expected 1 MobileTaskSummary, got %#v", listData["tasks"])
	}
	if summaries[0].StartAt != "2026-12-19" || summaries[0].DueAt != "2026-12-22 18:00" {
		t.Fatalf("expected startAt=2026-12-19 dueAt=2026-12-22 18:00, got startAt=%q dueAt=%q", summaries[0].StartAt, summaries[0].DueAt)
	}

	// 2. mobile.createTask forwards startAt and returns it in created task summary
	createResp := mgr.executeMobileRPC(context.Background(), "dev-pub", connectproto.MobileRPCRequest{
		Action:  "mobile.createTask",
		Payload: json.RawMessage(`{"title":"多日排期","startAt":"2026-12-20","due":"2026-12-24","priority":3}`),
	})
	if !createResp.OK {
		t.Fatalf("mobile.createTask failed: %s", createResp.Error)
	}
	if createdPayload["startAt"] != "2026-12-20" || createdPayload["due"] != "2026-12-24" {
		t.Fatalf("expected forwarded startAt/due, got %#v", createdPayload)
	}
	cData := createResp.Data.(map[string]any)
	createdTask, ok := cData["task"].(*MobileTaskSummary)
	if !ok || createdTask == nil || createdTask.StartAt != "2026-12-20" || createdTask.DueAt != "2026-12-24" {
		t.Fatalf("expected createdTask with startAt/dueAt, got %#v", cData["task"])
	}
}
