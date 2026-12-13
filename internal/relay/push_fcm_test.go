package relay

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"starhelm/internal/connectproto"
)

func TestPushDispatcherFCMServiceAccountOAuthAndCache(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal pkcs8: %v", err)
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}))

	var oauthCalls int32
	var fcmCalls int32
	var lastAuth string
	var lastPayload map[string]any

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&oauthCalls, 1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse oauth form: %v", err)
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if got := r.FormValue("grant_type"); got != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			t.Errorf("unexpected grant_type: %q", got)
		}
		assertion := r.FormValue("assertion")
		parts := strings.Split(assertion, ".")
		if len(parts) != 3 {
			t.Errorf("invalid jwt parts: %d", len(parts))
			http.Error(w, "bad jwt", http.StatusBadRequest)
			return
		}
		sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Errorf("decode jwt sig: %v", err)
		}
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(&priv.PublicKey, crypto.SHA256, sum[:], sigBytes); err != nil {
			t.Errorf("invalid jwt rs256 signature: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "mock-fcm-access-token",
			"expires_in":   3600,
			"token_type":   "Bearer",
		})
	}))
	defer oauthSrv.Close()

	fcmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fcmCalls, 1)
		lastAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&lastPayload); err != nil {
			t.Errorf("decode fcm body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"projects/demo-proj/messages/1"}`))
	}))
	defer fcmSrv.Close()

	saJSON, _ := json.Marshal(map[string]string{
		"type":         "service_account",
		"project_id":   "demo-proj",
		"client_email": "firebase-adminsdk@demo-proj.iam.gserviceaccount.com",
		"private_key":  privPEM,
		"token_uri":    oauthSrv.URL,
	})
	saPath := filepath.Join(t.TempDir(), "fcm-sa.json")
	if err := os.WriteFile(saPath, saJSON, 0o600); err != nil {
		t.Fatalf("write sa json: %v", err)
	}

	// Verify auto-derived FCMServerURL when not overridden.
	autoDisp, err := NewPushDispatcher(PushConfig{FCMServiceAccountPath: saPath})
	if err != nil {
		t.Fatalf("new dispatcher (auto url): %v", err)
	}
	if !autoDisp.FCMConfigured() {
		t.Fatalf("expected FCMConfigured() == true")
	}
	wantURL := "https://fcm.googleapis.com/v1/projects/demo-proj/messages:send"
	if autoDisp.cfg.FCMServerURL != wantURL {
		t.Fatalf("expected auto FCMServerURL %q, got %q", wantURL, autoDisp.cfg.FCMServerURL)
	}

	// Dispatch two notifications and verify OAuth token is cached (only 1 OAuth call).
	disp, err := NewPushDispatcher(PushConfig{
		FCMServiceAccountPath: saPath,
		FCMServerURL:          fcmSrv.URL,
		HTTPClient:            fcmSrv.Client(),
	})
	if err != nil {
		t.Fatalf("new dispatcher: %v", err)
	}

	req := connectproto.RelayPushDispatchRequest{
		HostID:      "host-1",
		PushChannel: "fcm",
		PushToken:   "fcm-device-token-abc",
		EventType:   "checkpoint",
		TargetType:  "task",
		TargetID:    "task-42",
		Title:       "星舵 · 待审批提醒",
		Body:        "有 1 条任务需要你确认",
	}
	if err := disp.Dispatch(context.Background(), req); err != nil {
		t.Fatalf("first dispatch failed: %v", err)
	}
	if err := disp.Dispatch(context.Background(), req); err != nil {
		t.Fatalf("second dispatch failed: %v", err)
	}

	if got := atomic.LoadInt32(&oauthCalls); got != 1 {
		t.Fatalf("expected 1 cached OAuth2 call across 2 dispatches, got %d", got)
	}
	if got := atomic.LoadInt32(&fcmCalls); got != 2 {
		t.Fatalf("expected 2 FCM send calls, got %d", got)
	}
	if lastAuth != "Bearer mock-fcm-access-token" {
		t.Fatalf("unexpected Authorization header: %q", lastAuth)
	}
	msg, _ := lastPayload["message"].(map[string]any)
	android, _ := msg["android"].(map[string]any)
	if android["priority"] != "HIGH" {
		t.Fatalf("expected android.priority HIGH, got %#v", android["priority"])
	}
	androidNotif, _ := android["notification"].(map[string]any)
	if androidNotif["channel_id"] != "starhelm_alerts_v1" {
		t.Fatalf("expected channel_id starhelm_alerts_v1, got %#v", androidNotif["channel_id"])
	}
}

// TestPushDispatcherFCMServiceAccountLiveSmoke runs an opt-in live OAuth2 + FCM HTTP v1 check
// when STARHELM_FCM_LIVE_SMOKE_SA points to a real Firebase service account JSON file.
func TestPushDispatcherFCMServiceAccountLiveSmoke(t *testing.T) {
	saPath := strings.TrimSpace(os.Getenv("STARHELM_FCM_LIVE_SMOKE_SA"))
	if saPath == "" {
		t.Skip("set STARHELM_FCM_LIVE_SMOKE_SA to run live Google OAuth2 + FCM v1 check")
	}
	disp, err := NewPushDispatcher(PushConfig{FCMServiceAccountPath: saPath})
	if err != nil {
		t.Fatalf("load service account: %v", err)
	}
	if !disp.FCMConfigured() {
		t.Fatalf("dispatcher not configured")
	}
	bearer, err := disp.getFCMBearer(context.Background())
	if err != nil {
		t.Fatalf("live Google OAuth2 token exchange failed: %v", err)
	}
	if len(bearer) < 20 {
		t.Fatalf("unexpected short OAuth2 bearer length: %d", len(bearer))
	}
	t.Logf("live OAuth2 token exchange succeeded (token len=%d, endpoint=%s)", len(bearer), disp.cfg.FCMServerURL)

	err = disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		HostID:      "smoke-host",
		PushChannel: "fcm",
		PushToken:   "starhelm-fcm-smoke-invalid-token",
		EventType:   "test",
		TargetType:  "task",
		Title:       "Smoke",
		Body:        "Smoke",
	})
	if err == nil {
		t.Fatalf("expected invalid-token error from Google FCM v1")
	}
	// HTTP 400 INVALID_ARGUMENT confirms OAuth2 auth + FCM v1 API permission are both valid.
	if !strings.Contains(err.Error(), "fcm http 400") || !strings.Contains(err.Error(), "INVALID_ARGUMENT") {
		t.Fatalf("expected FCM HTTP 400 INVALID_ARGUMENT (proving auth+API ok), got: %v", err)
	}
	t.Logf("live FCM HTTP v1 endpoint verified (authenticated & accepted request structure)")
}
