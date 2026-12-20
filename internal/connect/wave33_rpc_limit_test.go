package connect

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestWave33BridgeRPCBodyTooLargeReturns413(t *testing.T) {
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
		cc.PreferredPort = 0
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

	// Build a JSON envelope strictly larger than connectproto.MaxHTTPBodyBytes (4 MiB).
	oversizedCipher := strings.Repeat("A", connectproto.MaxHTTPBodyBytes+64*1024)
	bodyBytes, err := json.Marshal(connectproto.EncryptedHTTPEnvelope{
		SessionID:     "sess_w33_oversized",
		TsMs:          time.Now().UnixMilli(),
		NonceB64:      "AAAAAAAAAAAAAAAA",
		CiphertextB64: oversizedCipher,
	})
	if err != nil {
		t.Fatalf("marshal oversized envelope: %v", err)
	}
	if len(bodyBytes) <= connectproto.MaxHTTPBodyBytes {
		t.Fatalf("expected test body > %d bytes, got %d", connectproto.MaxHTTPBodyBytes, len(bodyBytes))
	}

	resp, err := http.Post(baseURL+"/api/rpc", "application/json", bytes.NewReader(bodyBytes))
	if err != nil {
		t.Fatalf("POST /api/rpc oversized: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected HTTP 413 Request Entity Too Large for >4MiB /api/rpc payload, got %d body=%s", resp.StatusCode, string(raw))
	}
	var errBody map[string]any
	if err := json.Unmarshal(raw, &errBody); err != nil {
		t.Fatalf("decode 413 json body: %v (raw=%s)", err, string(raw))
	}
	if errBody["error"] != "body_too_large" {
		t.Fatalf("expected error=body_too_large, got %+v", errBody)
	}

	// Verify small malformed JSON still returns HTTP 400 invalid envelope.
	badResp, err := http.Post(baseURL+"/api/rpc", "application/json", strings.NewReader("{bad-json"))
	if err != nil {
		t.Fatalf("POST /api/rpc malformed: %v", err)
	}
	defer badResp.Body.Close()
	badRaw, _ := io.ReadAll(badResp.Body)
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for malformed small json, got %d body=%s", badResp.StatusCode, string(badRaw))
	}
}
