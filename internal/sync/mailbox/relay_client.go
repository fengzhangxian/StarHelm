package mailbox

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

// RelayMailbox implements SyncMailbox against starhelm-relay's /v1/sync/spaces/{spaceId} blind mailbox API.
type RelayMailbox struct {
	baseURL       string
	spaceID       string
	signerPriv    ed25519.PrivateKey
	signerPubB64  string
	httpClient    *http.Client
	clockOffsetMs atomic.Int64
	usedBytes     atomic.Int64
	quotaBytes    atomic.Int64
}

var (
	_ SyncMailbox       = (*RelayMailbox)(nil)
	_ ExtendedMailbox   = (*RelayMailbox)(nil)
	_ IncrementalLister = (*RelayMailbox)(nil)
	_ ConditionalGetter = (*RelayMailbox)(nil)
)

// NewRelayMailbox constructs a RelayMailbox authenticated by signerPriv (member key or root SpaceSignPriv for recovery).
func NewRelayMailbox(baseURL, spaceID string, signerPriv ed25519.PrivateKey) *RelayMailbox {
	pub := signerPriv.Public().(ed25519.PublicKey)
	var transport http.RoundTripper
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		tr := dt.Clone()
		tr.MaxIdleConns = 64
		tr.MaxIdleConnsPerHost = 16
		transport = tr
	}
	return &RelayMailbox{
		baseURL:      strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		spaceID:      strings.TrimSpace(spaceID),
		signerPriv:   signerPriv,
		signerPubB64: connectproto.EncodeB64(pub),
		httpClient: &http.Client{
			Timeout:   30 * time.Second,
			Transport: transport,
		},
	}
}

func (r *RelayMailbox) SupportsCAS() bool { return true }

// Close releases idle HTTP keep-alive connections held by this RelayMailbox transport.
func (r *RelayMailbox) Close() error {
	if r == nil || r.httpClient == nil {
		return nil
	}
	r.httpClient.CloseIdleConnections()
	return nil
}

func (r *RelayMailbox) LastQuota() QuotaInfo {
	return QuotaInfo{
		UsedBytes:  r.usedBytes.Load(),
		QuotaBytes: r.quotaBytes.Load(),
	}
}

func (r *RelayMailbox) nowMs() int64 {
	return time.Now().UnixMilli() + r.clockOffsetMs.Load()
}

// InitSpace registers a brand new Sync Space on starhelm-relay with optional inviteToken.
func (r *RelayMailbox) InitSpace(ctx context.Context, group domain.SyncSpaceGroup, inviteToken string) (etag string, quotaBytes int64, err error) {
	bodyBytes, err := json.Marshal(map[string]any{
		"group":       group,
		"inviteToken": strings.TrimSpace(inviteToken),
	})
	if err != nil {
		return "", 0, err
	}
	u := fmt.Sprintf("%s/v1/sync/spaces/%s/init", r.baseURL, url.PathEscape(r.spaceID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", 0, ErrRateLimited
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("relay init space (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		OK         bool   `json:"ok"`
		ETag       string `json:"etag"`
		QuotaBytes int64  `json:"quotaBytes"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", 0, err
	}
	r.quotaBytes.Store(out.QuotaBytes)
	return normalizeRelayETag(out.ETag), out.QuotaBytes, nil
}

func canonicalSyncRequestURI(reqURI string) string {
	if idx := strings.Index(reqURI, "/v1/sync/spaces/"); idx >= 0 {
		return reqURI[idx:]
	}
	return reqURI
}

func signRelaySyncRequest(priv ed25519.PrivateKey, method, reqURI string, body []byte, tsMs int64, nonce string) string {
	sum := sha256.Sum256(body)
	msg := fmt.Sprintf("starhelm-sync-v1|%s|%s|%s|%d|%s", method, canonicalSyncRequestURI(reqURI), hex.EncodeToString(sum[:]), tsMs, nonce)
	return connectproto.EncodeB64(ed25519.Sign(priv, []byte(msg)))
}

const maxRelayResponseBytes = 32 * 1024 * 1024

func (r *RelayMailbox) doSigned(ctx context.Context, method, fullURL string, body []byte, extraHeaders map[string]string) (*http.Response, []byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		var bodyReader io.Reader
		if len(body) > 0 {
			bodyReader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
		if err != nil {
			return nil, nil, err
		}
		tsMs := r.nowMs()
		nonce, err := connectproto.RandomToken(12)
		if err != nil {
			return nil, nil, err
		}
		reqURI := canonicalSyncRequestURI(req.URL.RequestURI())
		sig := signRelaySyncRequest(r.signerPriv, method, reqURI, body, tsMs, nonce)
		req.Header.Set("X-StarHelm-Pub", r.signerPubB64)
		req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(tsMs, 10))
		req.Header.Set("X-StarHelm-Nonce", nonce)
		req.Header.Set("X-StarHelm-Sig", sig)
		for k, v := range extraHeaders {
			if v != "" {
				req.Header.Set(k, v)
			}
		}

		resp, err := r.httpClient.Do(req)
		if err != nil {
			return nil, nil, err
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRelayResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, nil, readErr
		}
		if len(raw) > maxRelayResponseBytes {
			return nil, nil, fmt.Errorf("relay response body exceeds %d byte limit", maxRelayResponseBytes)
		}
		if len(raw) > 0 && strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
			gzr, gErr := gzip.NewReader(bytes.NewReader(raw))
			if gErr != nil {
				return nil, nil, gErr
			}
			unpacked, uErr := io.ReadAll(io.LimitReader(gzr, maxRelayResponseBytes+1))
			_ = gzr.Close()
			if uErr != nil {
				return nil, nil, uErr
			}
			if len(unpacked) > maxRelayResponseBytes {
				return nil, nil, fmt.Errorf("relay response body exceeds %d byte limit", maxRelayResponseBytes)
			}
			raw = unpacked
		}

		// Handle automatic bounded clock-skew self-correction once.
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			var skew connectproto.ClockSkewErrorBody
			if json.Unmarshal(raw, &skew) == nil && skew.Code == "clock_skew" && skew.ServerTimeMs > 0 {
				r.clockOffsetMs.Store(skew.ServerTimeMs - time.Now().UnixMilli())
				continue
			}
		}
		return resp, raw, nil
	}
	return nil, nil, ErrClockSkew
}

func (r *RelayMailbox) mapError(status int, raw []byte) error {
	var body struct {
		Error      string `json:"error"`
		Code       string `json:"code"`
		UsedBytes  int64  `json:"usedBytes"`
		QuotaBytes int64  `json:"quotaBytes"`
	}
	_ = json.Unmarshal(raw, &body)
	if body.UsedBytes > 0 {
		r.usedBytes.Store(body.UsedBytes)
	}
	if body.QuotaBytes > 0 {
		r.quotaBytes.Store(body.QuotaBytes)
	}
	switch status {
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusPreconditionFailed:
		return ErrPreconditionFailed
	case http.StatusInsufficientStorage:
		return ErrQuotaExceeded
	case http.StatusTooManyRequests:
		return ErrRateLimited
	case http.StatusForbidden:
		if body.Code == "space_frozen" {
			return ErrSpaceFrozen
		}
		return fmt.Errorf("%w: %s", ErrForbidden, body.Error)
	case http.StatusUnauthorized:
		if body.Code == "clock_skew" {
			return ErrClockSkew
		}
		return fmt.Errorf("%w: unauthorized (%s)", ErrForbidden, body.Error)
	default:
		return fmt.Errorf("relay sync error (%d): %s", status, strings.TrimSpace(string(raw)))
	}
}

func (r *RelayMailbox) objectURL(key string) string {
	k := strings.TrimLeft(strings.TrimSpace(key), "/")
	parts := strings.Split(k, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return fmt.Sprintf("%s/v1/sync/spaces/%s/objects/%s", r.baseURL, url.PathEscape(r.spaceID), strings.Join(parts, "/"))
}

func (r *RelayMailbox) List(ctx context.Context, prefix string) ([]MailboxObject, error) {
	objs, _, _, err := r.ListWithOptions(ctx, prefix, "", "")
	return objs, err
}

// ListWithOptions lists objects under prefix with optional after cursor and If-None-Match ETag check.
func normalizeRelayETag(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "W/") || strings.HasPrefix(s, "w/") {
		inner := strings.Trim(strings.TrimSpace(s[2:]), `"`)
		if inner == "" {
			return ""
		}
		return `W/"` + inner + `"`
	}
	return strings.Trim(s, `"`)
}

func formatRelayIfNoneMatch(etag string) string {
	s := strings.TrimSpace(etag)
	if s == "" {
		return ""
	}
	if s == "*" || strings.HasPrefix(s, `W/"`) || strings.HasPrefix(s, `w/"`) {
		return s
	}
	return `"` + strings.Trim(s, `"`) + `"`
}

func formatRelayIfMatch(etag string) string {
	s := strings.TrimSpace(etag)
	if s == "" {
		return ""
	}
	if s == "*" {
		return "*"
	}
	if strings.HasPrefix(s, "W/") || strings.HasPrefix(s, "w/") {
		inner := strings.Trim(strings.TrimSpace(s[2:]), `"`)
		if inner == "" {
			return ""
		}
		return `W/"` + inner + `"`
	}
	inner := strings.Trim(s, `"`)
	if inner == "" {
		return ""
	}
	return `"` + inner + `"`
}

func (r *RelayMailbox) ListWithOptions(ctx context.Context, prefix, after, ifNoneMatch string) ([]MailboxObject, string, bool, error) {
	u := fmt.Sprintf("%s/v1/sync/spaces/%s/objects", r.baseURL, url.PathEscape(r.spaceID))
	q := url.Values{}
	if p := strings.TrimLeft(strings.TrimSpace(prefix), "/"); p != "" {
		q.Set("prefix", p)
	}
	if a := strings.TrimLeft(strings.TrimSpace(after), "/"); a != "" {
		q.Set("after", a)
	}
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	hdrs := map[string]string{
		"Accept-Encoding": "gzip",
	}
	if inm := formatRelayIfNoneMatch(ifNoneMatch); inm != "" {
		hdrs["If-None-Match"] = inm
	}
	resp, raw, err := r.doSigned(ctx, http.MethodGet, u, nil, hdrs)
	if err != nil {
		return nil, "", false, err
	}
	etag := normalizeRelayETag(resp.Header.Get("ETag"))
	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", false, r.mapError(resp.StatusCode, raw)
	}
	var out struct {
		Objects    []MailboxObject `json:"objects"`
		UsedBytes  int64           `json:"usedBytes"`
		QuotaBytes int64           `json:"quotaBytes"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, "", false, err
	}
	r.usedBytes.Store(out.UsedBytes)
	r.quotaBytes.Store(out.QuotaBytes)
	return out.Objects, etag, false, nil
}

func (r *RelayMailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	data, etag, _, err := r.GetIfModified(ctx, key, "")
	return data, etag, err
}

// GetIfModified fetches an object only when its ETag differs from ifNoneMatch; returns notModified=true on HTTP 304.
func (r *RelayMailbox) GetIfModified(ctx context.Context, key, ifNoneMatch string) ([]byte, string, bool, error) {
	var hdrs map[string]string
	if inm := formatRelayIfNoneMatch(ifNoneMatch); inm != "" {
		hdrs = map[string]string{"If-None-Match": inm}
	}
	resp, raw, err := r.doSigned(ctx, http.MethodGet, r.objectURL(key), nil, hdrs)
	if err != nil {
		return nil, "", false, err
	}
	etag := normalizeRelayETag(resp.Header.Get("ETag"))
	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", false, r.mapError(resp.StatusCode, raw)
	}
	return raw, etag, false, nil
}

func (r *RelayMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	return r.PutWithOptions(ctx, key, data, "", false, PutOptions{})
}

func (r *RelayMailbox) PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (string, error) {
	return r.PutWithOptions(ctx, key, data, expectedETag, true, PutOptions{})
}

func (r *RelayMailbox) PutWithOptions(ctx context.Context, key string, data []byte, expectedETag string, checkCAS bool, opts PutOptions) (string, error) {
	hdrs := map[string]string{
		"Content-Type": "application/octet-stream",
	}
	if checkCAS {
		if im := formatRelayIfMatch(expectedETag); im != "" {
			hdrs["If-Match"] = im
		} else {
			hdrs["If-None-Match"] = "*"
		}
	}
	if opts.LeaseTTLSec > 0 {
		hdrs["X-Lease-TTL-Sec"] = strconv.Itoa(opts.LeaseTTLSec)
	}
	if opts.IsCompaction {
		hdrs["X-Sync-Compaction"] = "1"
	}
	resp, raw, err := r.doSigned(ctx, http.MethodPut, r.objectURL(key), data, hdrs)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", r.mapError(resp.StatusCode, raw)
	}
	return normalizeRelayETag(resp.Header.Get("ETag")), nil
}

func (r *RelayMailbox) Delete(ctx context.Context, key string, expectedETag string) error {
	var hdrs map[string]string
	if im := formatRelayIfMatch(expectedETag); im != "" {
		hdrs = map[string]string{
			"If-Match": im,
		}
	}
	resp, raw, err := r.doSigned(ctx, http.MethodDelete, r.objectURL(key), nil, hdrs)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return r.mapError(resp.StatusCode, raw)
}

// WatchWake opens an authenticated WebSocket to /v1/sync/spaces/{spaceId}/ws and invokes onWake on incoming change notifications.
func (r *RelayMailbox) WatchWake(ctx context.Context, onWake func(WakeEvent)) error {
	return r.WatchWakeWithStatus(ctx, nil, onWake)
}

// WatchWakeWithStatus opens an authenticated WebSocket to /v1/sync/spaces/{spaceId}/ws,
// invoking onConnected(true/false) on link state transitions and onWake on incoming notifications.
// Automatically adjusts clockOffsetMs on HTTP 401 clock_skew responses and sends 25s client-side
// pings (10s timeout) to promptly detect half-open NAT/VPN sockets.
func (r *RelayMailbox) WatchWakeWithStatus(ctx context.Context, onConnected func(bool), onWake func(WakeEvent)) error {
	wsBase := r.baseURL
	if strings.HasPrefix(wsBase, "https://") {
		wsBase = "wss://" + strings.TrimPrefix(wsBase, "https://")
	} else if strings.HasPrefix(wsBase, "http://") {
		wsBase = "ws://" + strings.TrimPrefix(wsBase, "http://")
	}
	wsPath := fmt.Sprintf("/v1/sync/spaces/%s/ws", url.PathEscape(r.spaceID))

	var conn *websocket.Conn
	for attempt := 0; attempt < 2; attempt++ {
		tsMs := r.nowMs()
		nonce, err := connectproto.RandomToken(12)
		if err != nil {
			return err
		}
		sig := signRelaySyncRequest(r.signerPriv, http.MethodGet, wsPath, nil, tsMs, nonce)
		hdr := http.Header{}
		hdr.Set("X-StarHelm-Pub", r.signerPubB64)
		hdr.Set("X-StarHelm-Ts", strconv.FormatInt(tsMs, 10))
		hdr.Set("X-StarHelm-Nonce", nonce)
		hdr.Set("X-StarHelm-Sig", sig)

		var httpResp *http.Response
		dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
		conn, httpResp, err = websocket.Dial(dialCtx, wsBase+wsPath, &websocket.DialOptions{HTTPHeader: hdr})
		dialCancel()
		if err == nil {
			break
		}
		if httpResp != nil {
			var raw []byte
			if httpResp.Body != nil {
				raw, _ = io.ReadAll(io.LimitReader(httpResp.Body, 64*1024))
				_ = httpResp.Body.Close()
			}
			if httpResp.StatusCode == http.StatusUnauthorized && attempt == 0 {
				var skew connectproto.ClockSkewErrorBody
				if json.Unmarshal(raw, &skew) == nil && skew.Code == "clock_skew" && skew.ServerTimeMs > 0 {
					r.clockOffsetMs.Store(skew.ServerTimeMs - time.Now().UnixMilli())
					continue
				}
			}
		}
		return err
	}
	if conn == nil {
		return ErrClockSkew
	}

	if onConnected != nil {
		onConnected(true)
		defer onConnected(false)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	wsCtx, wsCancel := context.WithCancel(ctx)
	defer wsCancel()
	go func() {
		tk := time.NewTicker(25 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-wsCtx.Done():
				return
			case <-tk.C:
				pCtx, pCancel := context.WithTimeout(wsCtx, 10*time.Second)
				pErr := conn.Ping(pCtx)
				pCancel()
				if pErr != nil {
					_ = conn.CloseNow()
					wsCancel()
					return
				}
			}
		}
	}()

	for {
		_, msg, err := conn.Read(wsCtx)
		if err != nil {
			return err
		}
		var ev WakeEvent
		if json.Unmarshal(msg, &ev) == nil && ev.Type == "wake" && onWake != nil {
			onWake(ev)
		}
	}
}
