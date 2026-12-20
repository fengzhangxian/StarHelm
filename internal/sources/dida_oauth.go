package sources

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	didaOAuthInFlight atomic.Bool
	didaOAuthMu       sync.Mutex
	didaOAuthCancel   context.CancelFunc
)

// ErrDidaOAuthCancelled indicates the user cancelled an in-progress Dida365 OAuth flow.
var ErrDidaOAuthCancelled = errors.New("已取消滴答清单授权")

// CancelDidaOAuth cancels an in-progress Dida365 browser OAuth wait so the user can retry immediately.
func CancelDidaOAuth() bool {
	didaOAuthMu.Lock()
	cancel := didaOAuthCancel
	didaOAuthMu.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

// OAuthResult holds the tokens obtained from a standard MCP OAuth 2.0 PKCE browser authorization flow.
type OAuthResult struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    string
}

type oauthMeta struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RegistrationEndpoint  string `json:"registration_endpoint"`
}

// AuthorizeDidaOAuth executes standard RFC 8414 + RFC 7591 + PKCE S256 OAuth 2.0 login against mcp.dida365.com
// (or any compliant Streamable-HTTP MCP server), opening the user's browser and capturing the loopback callback.
func AuthorizeDidaOAuth(ctx context.Context, mcpEndpoint string, openBrowser func(string) error) (OAuthResult, error) {
	return AuthorizeDidaOAuthWithHooks(ctx, mcpEndpoint, openBrowser, nil)
}

// AuthorizeDidaOAuthWithHooks runs the Dida365 OAuth 2.0 PKCE flow and invokes onAuthURL as soon as the
// authorization URL is ready (including any openBrowser error so the UI can offer manual copy/open fallback).
func AuthorizeDidaOAuthWithHooks(ctx context.Context, mcpEndpoint string, openBrowser func(string) error, onAuthURL func(authURL string, openErr error)) (OAuthResult, error) {
	if !didaOAuthInFlight.CompareAndSwap(false, true) {
		return OAuthResult{}, errors.New("滴答清单浏览器授权正在进行中，请在已打开的浏览器页面完成授权，或点击「取消」重试")
	}
	defer didaOAuthInFlight.Store(false)

	var userCancelled atomic.Bool
	flowCtx, flowCancel := context.WithCancel(ctx)
	didaOAuthMu.Lock()
	didaOAuthCancel = func() {
		userCancelled.Store(true)
		flowCancel()
	}
	didaOAuthMu.Unlock()
	defer func() {
		didaOAuthMu.Lock()
		didaOAuthCancel = nil
		didaOAuthMu.Unlock()
		flowCancel()
	}()

	ep := strings.TrimSpace(mcpEndpoint)
	if ep == "" {
		ep = "https://mcp.dida365.com"
	}
	u, err := url.Parse(ep)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return OAuthResult{}, errors.New("滴答 MCP 端点格式无效，仅支持 http/https 地址")
	}
	baseOrigin := u.Scheme + "://" + u.Host

	httpClient := &http.Client{Timeout: 15 * time.Second}
	meta, err := fetchOAuthMetadata(flowCtx, httpClient, baseOrigin)
	if err != nil {
		if userCancelled.Load() {
			return OAuthResult{}, ErrDidaOAuthCancelled
		}
		return OAuthResult{}, err
	}

	// Start local loopback callback listener
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return OAuthResult{}, fmt.Errorf("启动本地 OAuth 回调监听失败: %w", err)
	}
	defer ln.Close()
	redirectURI := fmt.Sprintf("http://%s/callback", ln.Addr().String())

	// Dynamic Client Registration (RFC 7591)
	clientID, clientSecret, err := registerOAuthClient(flowCtx, httpClient, meta.RegistrationEndpoint, redirectURI)
	if err != nil {
		if userCancelled.Load() {
			return OAuthResult{}, ErrDidaOAuthCancelled
		}
		return OAuthResult{}, err
	}

	// PKCE S256 verifier + challenge + CSRF state
	verifier, err := randomURLSafe(48)
	if err != nil {
		return OAuthResult{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	state, err := randomURLSafe(24)
	if err != nil {
		return OAuthResult{}, err
	}

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != state {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "state mismatch")
			return
		}
		if errMsg := q.Get("error"); errMsg != "" {
			desc := q.Get("error_description")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><body style="font-family:Segoe UI,sans-serif;background:#111214;color:#eceef2;display:grid;place-items:center;height:100vh;margin:0"><div style="text-align:center"><h2>滴答清单授权未完成</h2><p style="color:#9ba1ad">可关闭此页面并返回星舵重试。</p></div></body>`)
			select {
			case errCh <- fmt.Errorf("授权被拒绝或失败: %s %s", errMsg, desc):
			default:
			}
			return
		}
		code := q.Get("code")
		if code == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "missing code")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><body style="font-family:Segoe UI,sans-serif;background:#111214;color:#eceef2;display:grid;place-items:center;height:100vh;margin:0"><div style="text-align:center;padding:28px 36px;border:1px solid rgba(255,255,255,0.12);border-radius:12px;background:#181a1f"><h2 style="margin:0 0 8px;color:#3fb97a">滴答清单授权成功</h2><p style="margin:0;color:#9ba1ad;font-size:14px">星舵已接收令牌并开始同步任务，你可以直接关闭此标签页。</p></div></body>`)
		select {
		case codeCh <- code:
		default:
		}
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(shutCtx)
		cancel()
	}()

	authURL, err := url.Parse(meta.AuthorizationEndpoint)
	if err != nil {
		return OAuthResult{}, err
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", "tasks:read tasks:write")
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()

	fullAuthURL := authURL.String()
	var openErr error
	if openBrowser != nil {
		openErr = openBrowser(fullAuthURL)
	}
	if onAuthURL != nil {
		onAuthURL(fullAuthURL, openErr)
	} else if openErr != nil {
		return OAuthResult{}, fmt.Errorf("打开系统浏览器进行授权失败: %w", openErr)
	}

	waitCtx, cancel := context.WithTimeout(flowCtx, 3*time.Minute)
	defer cancel()

	var authCode string
	select {
	case authCode = <-codeCh:
	case e := <-errCh:
		return OAuthResult{}, e
	case <-waitCtx.Done():
		if userCancelled.Load() {
			return OAuthResult{}, ErrDidaOAuthCancelled
		}
		return OAuthResult{}, errors.New("等待滴答清单浏览器授权超时（3 分钟）")
	}

	// Exchange authorization code for access token
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", authCode)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", clientID)
	form.Set("code_verifier", verifier)
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	req, err := http.NewRequestWithContext(flowCtx, http.MethodPost, meta.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return OAuthResult{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		if userCancelled.Load() {
			return OAuthResult{}, ErrDidaOAuthCancelled
		}
		return OAuthResult{}, fmt.Errorf("换取滴答访问令牌失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode >= 400 {
		return OAuthResult{}, fmt.Errorf("换取滴答令牌返回 HTTP %d", resp.StatusCode)
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || strings.TrimSpace(tok.AccessToken) == "" {
		return OAuthResult{}, errors.New("滴答令牌响应格式异常")
	}
	var exp string
	if tok.ExpiresIn > 0 {
		exp = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).Format(time.RFC3339)
	}
	return OAuthResult{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		ExpiresAt:    exp,
	}, nil
}

func fetchOAuthMetadata(ctx context.Context, client *http.Client, origin string) (oauthMeta, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return oauthMeta{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return oauthMeta{}, fmt.Errorf("读取滴答 OAuth 配置失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return oauthMeta{}, fmt.Errorf("滴答 OAuth 配置端点返回 HTTP %d", resp.StatusCode)
	}
	var m oauthMeta
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&m); err != nil {
		return oauthMeta{}, err
	}
	if m.AuthorizationEndpoint == "" || m.TokenEndpoint == "" || m.RegistrationEndpoint == "" {
		return oauthMeta{}, errors.New("滴答 OAuth 元数据缺少必要端点")
	}
	for _, rawEP := range []string{m.AuthorizationEndpoint, m.TokenEndpoint, m.RegistrationEndpoint} {
		eu, err := url.Parse(strings.TrimSpace(rawEP))
		if err != nil || (eu.Scheme != "http" && eu.Scheme != "https") || eu.Host == "" {
			return oauthMeta{}, errors.New("滴答 OAuth 元数据端点协议无效，仅支持 http/https")
		}
	}
	return m, nil
}

func registerOAuthClient(ctx context.Context, client *http.Client, regEndpoint, redirectURI string) (clientID, clientSecret string, err error) {
	body, _ := json.Marshal(map[string]any{
		"client_name":                "StarHelm Desktop",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
		"scope":                      "tasks:read tasks:write",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, regEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("动态注册 OAuth 客户端失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode >= 400 {
		return "", "", fmt.Errorf("动态注册 OAuth 客户端返回 HTTP %d", resp.StatusCode)
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ClientID == "" {
		return "", "", errors.New("OAuth 动态注册未返回 client_id")
	}
	return out.ClientID, out.ClientSecret, nil
}

func randomURLSafe(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// ParseCustomHeaders parses optional custom MCP headers entered as JSON object or "Key: Value" lines.
func ParseCustomHeaders(raw string) map[string]string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	out := map[string]string{}
	if strings.HasPrefix(s, "{") {
		var obj map[string]string
		if json.Unmarshal([]byte(s), &obj) == nil {
			for k, v := range obj {
				if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
					out[strings.TrimSpace(k)] = strings.TrimSpace(v)
				}
			}
			return out
		}
	}
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		if k, v, ok := strings.Cut(ln, ":"); ok {
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if k != "" && v != "" {
				out[k] = v
			}
		}
	}
	return out
}
