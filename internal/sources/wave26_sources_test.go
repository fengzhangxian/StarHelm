package sources

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave26OpenAICompatHTTPClientConfig(t *testing.T) {
	if openAICompatHTTPClient == nil {
		t.Fatalf("openAICompatHTTPClient must not be nil")
	}
	if openAICompatHTTPClient.Timeout != 0 {
		t.Fatalf("expected openAICompatHTTPClient.Timeout == 0 (honor caller ctx), got %v", openAICompatHTTPClient.Timeout)
	}
	tr, ok := openAICompatHTTPClient.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("expected *http.Transport on openAICompatHTTPClient, got %T", openAICompatHTTPClient.Transport)
	}
	if base, ok := http.DefaultTransport.(*http.Transport); ok && tr == base {
		t.Fatalf("openAICompatHTTPClient.Transport must be a cloned *http.Transport, not http.DefaultTransport itself")
	}
	if tr.ResponseHeaderTimeout != 90*time.Second {
		t.Fatalf("expected ResponseHeaderTimeout == 90s, got %v", tr.ResponseHeaderTimeout)
	}
	if tr.IdleConnTimeout != 30*time.Second {
		t.Fatalf("expected IdleConnTimeout == 30s, got %v", tr.IdleConnTimeout)
	}
	if tr.TLSHandshakeTimeout != 10*time.Second {
		t.Fatalf("expected preserved TLSHandshakeTimeout == 10s, got %v", tr.TLSHandshakeTimeout)
	}
	if tr.Proxy == nil {
		t.Fatalf("expected preserved Proxy function on cloned transport")
	}
	if tr.DialContext == nil {
		t.Fatalf("expected preserved DialContext on cloned transport")
	}
}

func TestWave26FetchOAuthMetadataBodyLimit(t *testing.T) {
	t.Run("RejectsOversizedBody", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/.well-known/oauth-authorization-server" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			// Exceeds 256 KB LimitReader cap cleanly.
			padding := strings.Repeat("x", 300*1024)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"padding":                padding,
				"authorization_endpoint": srv.URL + "/authorize",
				"token_endpoint":         srv.URL + "/token",
				"registration_endpoint":  srv.URL + "/register",
			})
		}))
		defer srv.Close()

		_, err := fetchOAuthMetadata(context.Background(), srv.Client(), srv.URL)
		if err == nil {
			t.Fatalf("expected fetchOAuthMetadata to reject >256KB body, got nil error")
		}
	})

	t.Run("AcceptsNormalBody", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/.well-known/oauth-authorization-server" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"authorization_endpoint": srv.URL + "/authorize",
				"token_endpoint":         srv.URL + "/token",
				"registration_endpoint":  srv.URL + "/register",
			})
		}))
		defer srv.Close()

		meta, err := fetchOAuthMetadata(context.Background(), srv.Client(), srv.URL)
		if err != nil {
			t.Fatalf("expected valid metadata to succeed, got %v", err)
		}
		if meta.TokenEndpoint != srv.URL+"/token" {
			t.Fatalf("unexpected token endpoint: %q", meta.TokenEndpoint)
		}
	})
}

func TestWave26DidaOAuthCancelAbortsTokenExchange(t *testing.T) {
	tokenReqStarted := make(chan struct{})
	releaseTokenHandler := make(chan struct{})
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"authorization_endpoint": srv.URL + "/authorize",
				"token_endpoint":         srv.URL + "/token",
				"registration_endpoint":  srv.URL + "/register",
			})
		case "/register":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"client_id": "wave26-client",
			})
		case "/token":
			close(tokenReqStarted)
			select {
			case <-r.Context().Done():
			case <-releaseTokenHandler:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer close(releaseTokenHandler)

	openBrowser := func(authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		redirectURI := u.Query().Get("redirect_uri")
		state := u.Query().Get("state")
		go func() {
			cbURL := redirectURI + "?code=wave26-code&state=" + url.QueryEscape(state)
			resp, err := http.Get(cbURL)
			if err == nil && resp != nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := AuthorizeDidaOAuthWithHooks(context.Background(), srv.URL, openBrowser, nil)
		errCh <- err
	}()

	select {
	case <-tokenReqStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for token exchange request")
	}

	startCancel := time.Now()
	if !CancelDidaOAuth() {
		t.Fatalf("expected CancelDidaOAuth to return true during in-flight token exchange")
	}

	select {
	case err := <-errCh:
		if !errors.Is(err, ErrDidaOAuthCancelled) {
			t.Fatalf("expected ErrDidaOAuthCancelled, got %v", err)
		}
		if elapsed := time.Since(startCancel); elapsed > 2*time.Second {
			t.Fatalf("expected immediate cancellation of token exchange, took %v", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("CancelDidaOAuth did not abort in-flight token exchange")
	}
}

func TestWave26DidaCompletedTasksRateLimitEntersCooldownAndSkipsComments(t *testing.T) {
	var (
		completedCalls atomic.Int32
		commentCalls   atomic.Int32
	)
	tasksPayload := []map[string]any{
		{
			"id":           "dt_rl_1",
			"projectId":    "proj_1",
			"title":        "钉钉待办 限流测试1",
			"content":      "来源：钉钉\ndingtalk:cid:msg1",
			"status":       0,
			"tags":         []string{"钉钉待办"},
			"modifiedTime": "2026-12-20T10:00:00.000+0800",
		},
		{
			"id":           "dt_rl_2",
			"projectId":    "proj_1",
			"title":        "钉钉待办 限流测试2",
			"content":      "来源：钉钉\ndingtalk:cid:msg2",
			"status":       0,
			"tags":         []string{"钉钉待办"},
			"modifiedTime": "2026-12-20T10:01:00.000+0800",
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_wave26_dida_rl")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
			return
		}
		if method == "tools/call" {
			params, _ := rpc["params"].(map[string]any)
			toolName, _ := params["name"].(string)
			switch toolName {
			case "list_projects":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc["id"],
					"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": `[{"id":"proj_1","name":"问题排查"}]`}}},
				})
				return
			case "filter_tasks":
				b, _ := json.Marshal(tasksPayload)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc["id"],
					"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": string(b)}}},
				})
				return
			case "list_completed_tasks_by_date":
				completedCalls.Add(1)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`HTTP 429 Too Many Requests (Retry-After: 180)`))
				return
			case "get_comment":
				commentCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc["id"],
					"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": `[]`}}},
				})
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	adapter := &DidaAdapter{nowFn: func() time.Time { return now }}
	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaStatuses = []string{"undone", "completed"}
	cfg.DidaTimeRange = "all"

	ctx := WithDidaSyncHints(context.Background(), DidaSyncHints{
		HasLocalSnapshot:  true,
		KnownExternalIDs:  map[string]bool{"dt_rl_1": true, "dt_rl_2": true},
		ActiveExternalIDs: map[string]bool{"dt_rl_1": true, "dt_rl_2": true},
	})

	res, err := adapter.FetchOpen(ctx, cfg)
	if err != nil {
		t.Fatalf("first FetchOpen failed unexpectedly: %v", err)
	}
	if len(res.Tasks) != 2 {
		t.Fatalf("expected 2 undone tasks preserved, got %d", len(res.Tasks))
	}
	if completedCalls.Load() != 1 {
		t.Fatalf("expected list_completed_tasks_by_date called once, got %d", completedCalls.Load())
	}
	if commentCalls.Load() != 0 {
		t.Fatalf("expected get_comment fan-out skipped after 429 cooldown, got %d calls", commentCalls.Load())
	}

	// Next poll within cooldown window must short-circuit with *RateLimitError and zero extra API calls.
	now = now.Add(10 * time.Second)
	_, err2 := adapter.FetchOpen(ctx, cfg)
	var rlErr *RateLimitError
	if !errors.As(err2, &rlErr) {
		t.Fatalf("expected second FetchOpen during cooldown to return *RateLimitError, got %v", err2)
	}
	if commentCalls.Load() != 0 {
		t.Fatalf("expected 0 get_comment calls during cooldown, got %d", commentCalls.Load())
	}
}
