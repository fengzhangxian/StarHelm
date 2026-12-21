package relay

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"starhelm/internal/connectproto"
)

func TestWave38NtfyRFC2047TitleEncodingAndSanitization(t *testing.T) {
	var mu sync.Mutex
	var gotTitles []string
	var gotBodies []string

	ntfySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotTitles = append(gotTitles, r.Header.Get("Title"))
		gotBodies = append(gotBodies, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer ntfySrv.Close()

	srvAddr := ntfySrv.Listener.Addr().String()
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, srvAddr)
			},
		},
	}

	disp, err := NewPushDispatcher(PushConfig{
		AllowPrivateWebhooks: true,
		HTTPClient:           client,
	})
	if err != nil {
		t.Fatalf("NewPushDispatcher: %v", err)
	}

	// 1) Chinese title with embedded CRLF and LF must succeed 200 and encode as pure-ASCII RFC 2047
	if err := disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		HostID:      "host-w38",
		PushChannel: "webhook",
		WebhookURL:  "http://ntfy.sh/starhelm-w38-test",
		Title:       "  星舵 · 待审批提醒\r\n任务需要确认\n请尽快处理  ",
		Body:        "正文内容",
	}); err != nil {
		t.Fatalf("ntfy dispatch with Chinese CRLF title failed: %v", err)
	}

	// 2) Plain ASCII title with embedded CRLF stays plain ASCII after sanitization
	if err := disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		HostID:      "host-w38",
		PushChannel: "webhook",
		WebhookURL:  "http://ntfy.sh/starhelm-w38-test",
		Title:       "StarHelm\r\nAlert\nReady",
		Body:        "ASCII body",
	}); err != nil {
		t.Fatalf("ntfy dispatch with ASCII CRLF title failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotTitles) != 2 {
		t.Fatalf("expected 2 ntfy requests, got %d", len(gotTitles))
	}

	rawCN := gotTitles[0]
	if rawCN == "" {
		t.Fatalf("expected non-empty RFC 2047 Title header")
	}
	for i := 0; i < len(rawCN); i++ {
		if rawCN[i] < 0x20 || rawCN[i] > 0x7E {
			t.Fatalf("expected pure printable ASCII Title header, found byte 0x%02x at index %d in %q", rawCN[i], i, rawCN)
		}
	}
	if !strings.HasPrefix(strings.ToLower(rawCN), "=?utf-8?b?") {
		t.Fatalf("expected RFC 2047 B-encoded UTF-8 header, got %q", rawCN)
	}
	dec := &mime.WordDecoder{}
	decoded, err := dec.DecodeHeader(rawCN)
	if err != nil {
		t.Fatalf("DecodeHeader(%q) failed: %v", rawCN, err)
	}
	wantCN := "星舵 · 待审批提醒 任务需要确认 请尽快处理"
	if decoded != wantCN {
		t.Fatalf("decoded Title = %q, want %q", decoded, wantCN)
	}

	if gotTitles[1] != "StarHelm Alert Ready" {
		t.Fatalf("expected sanitized plain ASCII Title %q, got %q", "StarHelm Alert Ready", gotTitles[1])
	}
	if gotBodies[0] != "正文内容" {
		t.Fatalf("unexpected body: %q", gotBodies[0])
	}
}

func TestWave38FCM401SingleRetryRefreshesOAuthToken(t *testing.T) {
	t.Run("retries once on 401 and succeeds with fresh OAuth token", func(t *testing.T) {
		var oauthCalls int32
		var fcmCalls int32
		var mu sync.Mutex
		var seenAuth []string

		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&oauthCalls, 1)
			tok := "stale-fcm-token-1"
			if n >= 2 {
				tok = "fresh-fcm-token-2"
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": tok,
				"expires_in":   3600,
				"token_type":   "Bearer",
			})
		}))
		defer oauthSrv.Close()

		fcmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&fcmCalls, 1)
			mu.Lock()
			seenAuth = append(seenAuth, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":401,"message":"UNAUTHENTICATED"}}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"projects/wave38/messages/2"}`))
		}))
		defer fcmSrv.Close()

		saJSON := wave23MakeFCMServiceAccountJSON(t, oauthSrv.URL)
		disp, err := NewPushDispatcher(PushConfig{
			FCMServiceAccountJSON: saJSON,
			FCMServerURL:          fcmSrv.URL,
			HTTPClient:            fcmSrv.Client(),
		})
		if err != nil {
			t.Fatalf("NewPushDispatcher: %v", err)
		}

		err = disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
			HostID:      "host-w38",
			PushChannel: "fcm",
			PushToken:   "device-token-w38",
			EventType:   "checkpoint",
			TargetType:  "task",
			TargetID:    "task-w38",
			Title:       "星舵提醒",
			Body:        "请审批",
		})
		if err != nil {
			t.Fatalf("expected FCM 401 retry to succeed, got error: %v", err)
		}
		if got := atomic.LoadInt32(&oauthCalls); got != 2 {
			t.Fatalf("expected 2 OAuth calls (initial + refresh after 401), got %d", got)
		}
		if got := atomic.LoadInt32(&fcmCalls); got != 2 {
			t.Fatalf("expected 2 FCM attempts, got %d", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(seenAuth) != 2 || seenAuth[0] != "Bearer stale-fcm-token-1" || seenAuth[1] != "Bearer fresh-fcm-token-2" {
			t.Fatalf("unexpected Authorization sequence: %#v", seenAuth)
		}
	})

	t.Run("stops after single retry when 401 persists", func(t *testing.T) {
		var oauthCalls int32
		var fcmCalls int32

		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&oauthCalls, 1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-" + string(rune('0'+n)),
				"expires_in":   3600,
				"token_type":   "Bearer",
			})
		}))
		defer oauthSrv.Close()

		fcmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&fcmCalls, 1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"UNAUTHENTICATED"}}`))
		}))
		defer fcmSrv.Close()

		saJSON := wave23MakeFCMServiceAccountJSON(t, oauthSrv.URL)
		disp, err := NewPushDispatcher(PushConfig{
			FCMServiceAccountJSON: saJSON,
			FCMServerURL:          fcmSrv.URL,
			HTTPClient:            fcmSrv.Client(),
		})
		if err != nil {
			t.Fatalf("NewPushDispatcher: %v", err)
		}

		err = disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
			HostID:      "host-w38",
			PushChannel: "fcm",
			PushToken:   "device-token-w38",
			Title:       "Alert",
			Body:        "Body",
		})
		if err == nil || !strings.Contains(err.Error(), "fcm http 401") {
			t.Fatalf("expected fcm http 401 error after retry exhausted, got: %v", err)
		}
		if got := atomic.LoadInt32(&fcmCalls); got != 2 {
			t.Fatalf("expected exactly 2 FCM attempts, got %d", got)
		}
		if got := atomic.LoadInt32(&oauthCalls); got != 2 {
			t.Fatalf("expected exactly 2 OAuth calls, got %d", got)
		}
	})
}
