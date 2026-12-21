package relay

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/connectproto"
)

func wave23MakeAPNsKeyFile(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate apns key: %v", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal apns pkcs8: %v", err)
	}
	p := filepath.Join(t.TempDir(), "apns-wave23.p8")
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), 0o600); err != nil {
		t.Fatalf("write apns key: %v", err)
	}
	return p
}

func wave23MakeFCMServiceAccountJSON(t *testing.T, tokenURI string) string {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal rsa pkcs8: %v", err)
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	raw, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"project_id":   "wave23-proj",
		"client_email": "bot@wave23-proj.iam.gserviceaccount.com",
		"private_key":  privPEM,
		"token_uri":    tokenURI,
	})
	if err != nil {
		t.Fatalf("marshal sa json: %v", err)
	}
	return string(raw)
}

func wave23FindChannelStatus(t *testing.T, resp PushStatusResponse, ch string) PushChannelStatus {
	t.Helper()
	for _, c := range resp.Channels {
		if c.Channel == ch {
			return c
		}
	}
	t.Fatalf("channel %q not found in PushStatusResponse", ch)
	return PushChannelStatus{}
}

func TestWave23SanitizeHTTPErrorStripsSecrets(t *testing.T) {
	apnsToken := "deadbeef0123456789abcdef0123456789abcdef0123456789abcdef01234567"
	dingSecret := "DINGTALK_SECRET_ACCESS_TOKEN_987654"
	barkKey := "BARK_PRIVATE_DEVICE_KEY_XYZ123"
	ntfyTopic := "starhelm-private-topic-secret-777"

	cases := []struct {
		name         string
		channel      string
		err          error
		wantContains []string
		wantAbsent   []string
		wantTarget   error
	}{
		{
			name:    "APNs device token path stripped",
			channel: "apns",
			err: &url.Error{
				Op:  "Post",
				URL: "https://api.push.apple.com/3/device/" + apnsToken,
				Err: context.DeadlineExceeded,
			},
			wantContains: []string{"apns", "Post", "https://api.push.apple.com", "context deadline exceeded"},
			wantAbsent:   []string{apnsToken, "/3/device/"},
			wantTarget:   context.DeadlineExceeded,
		},
		{
			name:    "DingTalk query access_token stripped",
			channel: "webhook",
			err: &url.Error{
				Op:  "Post",
				URL: "https://oapi.dingtalk.com/robot/send?access_token=" + dingSecret,
				Err: errors.New("connection refused"),
			},
			wantContains: []string{"webhook", "Post", "https://oapi.dingtalk.com", "connection refused"},
			wantAbsent:   []string{dingSecret, "access_token", "/robot/send"},
		},
		{
			name:    "Bark device key path stripped",
			channel: "webhook",
			err: &url.Error{
				Op:  "Post",
				URL: "https://api.day.app/" + barkKey + "/alert?sound=bell",
				Err: errors.New("i/o timeout"),
			},
			wantContains: []string{"webhook", "Post", "https://api.day.app", "i/o timeout"},
			wantAbsent:   []string{barkKey, "sound=bell"},
		},
		{
			name:    "Wrapped url.Error for ntfy private topic stripped",
			channel: "webhook",
			err: fmt.Errorf("transport failure: %w", &url.Error{
				Op:  "Post",
				URL: "https://ntfy.sh/" + ntfyTopic,
				Err: errors.New("EOF"),
			}),
			wantContains: []string{"webhook", "Post", "https://ntfy.sh", "EOF"},
			wantAbsent:   []string{ntfyTopic},
		},
		{
			name:    "Unparseable URL falls back to channel label without leaking secret",
			channel: "webhook",
			err: &url.Error{
				Op:  "parse",
				URL: "https://oapi.dingtalk.com/robot/send?access_token=" + dingSecret + "\n",
				Err: errors.New("invalid control character in URL"),
			},
			wantContains: []string{"webhook", "parse", "invalid control character"},
			wantAbsent:   []string{dingSecret, "access_token"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeHTTPError(tc.err, tc.channel)
			if got == nil {
				t.Fatalf("expected non-nil error")
			}
			msg := got.Error()
			for _, sub := range tc.wantContains {
				if !strings.Contains(msg, sub) {
					t.Errorf("expected sanitized error %q to contain %q", msg, sub)
				}
			}
			for _, secret := range tc.wantAbsent {
				if strings.Contains(msg, secret) {
					t.Errorf("sanitized error %q leaked secret %q", msg, secret)
				}
			}
			if tc.wantTarget != nil && !errors.Is(got, tc.wantTarget) {
				t.Errorf("expected errors.Is(got, %v) == true", tc.wantTarget)
			}
		})
	}
}

func TestWave23PushDispatcherNeverLeaksSecretsInErrorOrStatus(t *testing.T) {
	apnsSecretToken := "apns_secret_device_token_998877665544332211"
	dingSecretToken := "ding_secret_token_aabbccddeeff0011"
	barkSecretKey := "bark_secret_key_112233445566"
	fcmSecretQuery := "fcm_secret_query_param_778899"
	expoSecretQuery := "expo_secret_query_param_554433"

	failingClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp: connection refused")
		}),
	}

	disp, err := NewPushDispatcher(PushConfig{
		APNsKeyPath:          wave23MakeAPNsKeyFile(t),
		APNsKeyID:            "KEYW230001",
		APNsTeamID:           "TEAMW23001",
		APNsBundleID:         "dev.starhelm.mobile",
		FCMServerURL:         "https://fcm.googleapis.com/v1/projects/p1/messages:send?key=" + fcmSecretQuery,
		FCMBearer:            "static-bearer-token",
		ExpoPushURL:          "https://exp.host/--/api/v2/push/send?token=" + expoSecretQuery,
		AllowPrivateWebhooks: true,
		HTTPClient:           failingClient,
	})
	if err != nil {
		t.Fatalf("NewPushDispatcher: %v", err)
	}

	// 1) APNs failure must not leak raw device token
	apnsErr := disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		PushChannel: "apns",
		PushToken:   apnsSecretToken,
		Title:       "Alert",
		Body:        "Body",
	})
	if apnsErr == nil {
		t.Fatalf("expected APNs dispatch error")
	}
	if strings.Contains(apnsErr.Error(), apnsSecretToken) {
		t.Fatalf("APNs returned error leaked device token: %v", apnsErr)
	}
	apnsSt := wave23FindChannelStatus(t, disp.Status(), "apns")
	if strings.Contains(apnsSt.LastError, apnsSecretToken) || strings.Contains(apnsSt.LastError, "/3/device/") {
		t.Fatalf("APNs Status.LastError leaked device token: %q", apnsSt.LastError)
	}
	if !strings.Contains(apnsSt.LastError, "https://api.push.apple.com") {
		t.Fatalf("expected APNs Status.LastError to retain scheme+host, got %q", apnsSt.LastError)
	}

	// 2) DingTalk webhook failure must not leak ?access_token=...
	dingErr := disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		PushChannel: "webhook",
		WebhookURL:  "https://oapi.dingtalk.com/robot/send?access_token=" + dingSecretToken,
		Title:       "Alert",
		Body:        "Body",
	})
	if dingErr == nil {
		t.Fatalf("expected DingTalk webhook error")
	}
	if strings.Contains(dingErr.Error(), dingSecretToken) || strings.Contains(dingErr.Error(), "access_token") {
		t.Fatalf("DingTalk returned error leaked secret: %v", dingErr)
	}
	whSt := wave23FindChannelStatus(t, disp.Status(), "webhook")
	if strings.Contains(whSt.LastError, dingSecretToken) || strings.Contains(whSt.LastError, "access_token") {
		t.Fatalf("Webhook Status.LastError leaked DingTalk secret: %q", whSt.LastError)
	}

	// 3) Bark webhook failure must not leak device key path
	barkErr := disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		PushChannel: "webhook",
		WebhookURL:  "https://api.day.app/" + barkSecretKey,
		Title:       "Alert",
		Body:        "Body",
	})
	if barkErr == nil {
		t.Fatalf("expected Bark webhook error")
	}
	if strings.Contains(barkErr.Error(), barkSecretKey) {
		t.Fatalf("Bark returned error leaked device key: %v", barkErr)
	}
	whSt = wave23FindChannelStatus(t, disp.Status(), "webhook")
	if strings.Contains(whSt.LastError, barkSecretKey) {
		t.Fatalf("Webhook Status.LastError leaked Bark device key: %q", whSt.LastError)
	}

	// 4) FCM & Expo failures must strip URL path/query as well
	fcmErr := disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		PushChannel: "fcm",
		PushToken:   "fcm-token-123",
		Title:       "Alert",
		Body:        "Body",
	})
	if fcmErr == nil || strings.Contains(fcmErr.Error(), fcmSecretQuery) {
		t.Fatalf("unexpected FCM error (nil or leaked secret): %v", fcmErr)
	}
	expoErr := disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		PushChannel: "expo",
		PushToken:   "ExponentPushToken[secret-expo-123]",
		Title:       "Alert",
		Body:        "Body",
	})
	if expoErr == nil || strings.Contains(expoErr.Error(), expoSecretQuery) {
		t.Fatalf("unexpected Expo error (nil or leaked secret): %v", expoErr)
	}
}

func TestWave23ExpoPushHTTP200ErrorDetection(t *testing.T) {
	var respPayload atomic.Value
	expoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(respPayload.Load().(string)))
	}))
	defer expoSrv.Close()

	disp, err := NewPushDispatcher(PushConfig{
		ExpoPushURL: expoSrv.URL,
		HTTPClient:  expoSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewPushDispatcher: %v", err)
	}

	req := connectproto.RelayPushDispatchRequest{
		HostID:      "host-1",
		PushChannel: "expo",
		PushToken:   "ExponentPushToken[wave23-secret-tok]",
		Title:       "Test",
		Body:        "Body",
	}

	// 1) Object shape: status == "error"
	respPayload.Store(`{"data":{"status":"error","message":"DeviceNotRegistered","details":{"error":"DeviceNotRegistered"}}}`)
	err = disp.Dispatch(context.Background(), req)
	if err == nil {
		t.Fatalf("expected error for Expo HTTP 200 object ticket status=error")
	}
	if !strings.Contains(err.Error(), "DeviceNotRegistered") {
		t.Fatalf("expected error to mention DeviceNotRegistered, got: %v", err)
	}
	st := wave23FindChannelStatus(t, disp.Status(), "expo")
	if st.Sent != 0 || st.Failed != 1 {
		t.Fatalf("expected Sent=0 Failed=1 after object error, got Sent=%d Failed=%d", st.Sent, st.Failed)
	}

	// 2) Array shape: status == "error" with raw Expo token inside message (must redact token)
	respPayload.Store(`{"data":[{"status":"ok","id":"t1"},{"status":"error","message":"\"ExponentPushToken[wave23-secret-tok]\" is not registered","details":{"error":"DeviceNotRegistered"}}]}`)
	err = disp.Dispatch(context.Background(), req)
	if err == nil {
		t.Fatalf("expected error for Expo HTTP 200 array ticket status=error")
	}
	if !strings.Contains(err.Error(), "DeviceNotRegistered") {
		t.Fatalf("expected error to mention DeviceNotRegistered, got: %v", err)
	}
	if strings.Contains(err.Error(), "wave23-secret-tok") {
		t.Fatalf("Expo error leaked raw push token: %v", err)
	}
	st = wave23FindChannelStatus(t, disp.Status(), "expo")
	if st.Sent != 0 || st.Failed != 2 {
		t.Fatalf("expected Sent=0 Failed=2 after array error, got Sent=%d Failed=%d", st.Sent, st.Failed)
	}

	// 3) Object shape: status == "ok"
	respPayload.Store(`{"data":{"status":"ok","id":"ticket-ok-1"}}`)
	if err := disp.Dispatch(context.Background(), req); err != nil {
		t.Fatalf("expected success for Expo status=ok object, got: %v", err)
	}

	// 4) Array shape: status == "ok"
	respPayload.Store(`{"data":[{"status":"ok","id":"ticket-ok-2"}]}`)
	if err := disp.Dispatch(context.Background(), req); err != nil {
		t.Fatalf("expected success for Expo status=ok array, got: %v", err)
	}

	st = wave23FindChannelStatus(t, disp.Status(), "expo")
	if st.Sent != 2 || st.Failed != 2 {
		t.Fatalf("expected Sent=2 Failed=2, got Sent=%d Failed=%d", st.Sent, st.Failed)
	}
}

func TestWave23FCM401EvictsCachedToken(t *testing.T) {
	var oauthCalls atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := oauthCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("fcm-token-%d", n),
			"expires_in":   3600,
			"token_type":   "Bearer",
		})
	}))
	defer oauthSrv.Close()

	var fcmCalls atomic.Int32
	fcmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := fcmCalls.Add(1)
		auth := r.Header.Get("Authorization")
		if n == 1 {
			if auth != "Bearer fcm-token-1" {
				t.Errorf("call 1 expected Bearer fcm-token-1, got %q", auth)
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"UNAUTHENTICATED"}}`))
			return
		}
		if n == 2 {
			// Wave-38 inline single retry after evicting fcm-token-1 -> also return 401
			// so the first Dispatch fails and must leave the cache evicted.
			if auth != "Bearer fcm-token-2" {
				t.Errorf("call 2 expected refreshed Bearer fcm-token-2, got %q", auth)
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"UNAUTHENTICATED"}}`))
			return
		}
		if auth != "Bearer fcm-token-3" {
			t.Errorf("call 3 expected refreshed Bearer fcm-token-3, got %q", auth)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"name":"projects/wave23-proj/messages/3"}`))
	}))
	defer fcmSrv.Close()

	disp, err := NewPushDispatcher(PushConfig{
		FCMServiceAccountJSON: wave23MakeFCMServiceAccountJSON(t, oauthSrv.URL),
		FCMServerURL:          fcmSrv.URL,
		HTTPClient:            fcmSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewPushDispatcher: %v", err)
	}

	req := connectproto.RelayPushDispatchRequest{
		HostID:      "host-1",
		PushChannel: "fcm",
		PushToken:   "fcm-device-tok",
		Title:       "Test",
		Body:        "Body",
	}

	// First dispatch receives HTTP 401 on initial + inline retry -> must return error AND leave cache evicted.
	err = disp.Dispatch(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "fcm http 401") {
		t.Fatalf("expected fcm http 401 on first dispatch, got: %v", err)
	}
	disp.mu.Lock()
	cachedAfter401 := disp.fcmAccessToken
	expiryAfter401 := disp.fcmTokenExpiry
	disp.mu.Unlock()
	if cachedAfter401 != "" || !expiryAfter401.IsZero() {
		t.Fatalf("expected cached token evicted after 401, got token=%q expiry=%v", cachedAfter401, expiryAfter401)
	}

	// Second dispatch must trigger a fresh OAuth call and succeed with fcm-token-3.
	if err := disp.Dispatch(context.Background(), req); err != nil {
		t.Fatalf("expected second dispatch to succeed with refreshed token, got: %v", err)
	}
	if got := oauthCalls.Load(); got != 3 {
		t.Fatalf("expected 3 OAuth calls (initial + inline retry + post-401 refresh), got %d", got)
	}
}

func TestWave23FCMSingleFlightCallerCancelDoesNotPoisonWaiter(t *testing.T) {
	oauthStarted := make(chan struct{})
	releaseOAuth := make(chan struct{})
	var oauthCalls atomic.Int32

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if oauthCalls.Add(1) == 1 {
			close(oauthStarted)
		}
		<-releaseOAuth
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "detached-singleflight-token",
			"expires_in":   3600,
			"token_type":   "Bearer",
		})
	}))
	defer oauthSrv.Close()

	disp, err := NewPushDispatcher(PushConfig{
		FCMServiceAccountJSON: wave23MakeFCMServiceAccountJSON(t, oauthSrv.URL),
		HTTPClient:            oauthSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewPushDispatcher: %v", err)
	}

	type result struct {
		tok string
		err error
	}
	caller1Res := make(chan result, 1)
	waiter2Res := make(chan result, 1)

	ctx1, cancel1 := context.WithCancel(context.Background())
	go func() {
		tok, err := disp.getFCMBearer(ctx1)
		caller1Res <- result{tok: tok, err: err}
	}()

	// Wait until caller #1's single-flight OAuth request is actually in-flight.
	select {
	case <-oauthStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for OAuth refresh to start")
	}

	// Start waiter #2 while flight is in progress.
	go func() {
		tok, err := disp.getFCMBearer(context.Background())
		waiter2Res <- result{tok: tok, err: err}
	}()

	// Give waiter #2 a brief moment to attach to the in-flight refresh, then cancel caller #1.
	time.Sleep(30 * time.Millisecond)
	cancel1()

	select {
	case res1 := <-caller1Res:
		if !errors.Is(res1.err, context.Canceled) {
			t.Fatalf("expected caller #1 to fail with context.Canceled, got tok=%q err=%v", res1.tok, res1.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for caller #1 cancellation")
	}

	// Release the single-flight OAuth response: waiter #2 MUST succeed with the refreshed token!
	close(releaseOAuth)

	select {
	case res2 := <-waiter2Res:
		if res2.err != nil || res2.tok != "detached-singleflight-token" {
			t.Fatalf("expected waiter #2 to succeed with detached-singleflight-token, got tok=%q err=%v", res2.tok, res2.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for waiter #2 result")
	}

	if got := oauthCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 single-flight OAuth call, got %d", got)
	}

	// Subsequent call must hit the cache (no second OAuth call).
	tok3, err := disp.getFCMBearer(context.Background())
	if err != nil || tok3 != "detached-singleflight-token" {
		t.Fatalf("expected cached token on 3rd call, got tok=%q err=%v", tok3, err)
	}
	if got := oauthCalls.Load(); got != 1 {
		t.Fatalf("expected OAuth call count to remain 1 after cache hit, got %d", got)
	}
}
