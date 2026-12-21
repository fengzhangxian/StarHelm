package relay

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"starhelm/internal/connectproto"
)

// PushConfig configures optional APNs, FCM, and generic Webhook delivery on the relay or desktop.
type PushConfig struct {
	APNsKeyPath           string // path to Apple .p8 key file
	APNsKeyID             string
	APNsTeamID            string
	APNsBundleID          string
	APNsSandbox           bool
	FCMServerURL          string // e.g. https://fcm.googleapis.com/v1/projects/<id>/messages:send
	FCMBearer             string // optional static/injected bearer token
	FCMServiceAccountPath string // path to Firebase Admin SDK service account JSON
	FCMServiceAccountJSON string // optional raw service account JSON content
	ExpoPushURL           string // optional Expo Push API (https://exp.host/--/api/v2/push/send)
	AllowPrivateWebhooks  bool   // allow loopback/private/link-local webhook targets (for localhost tests only)
	HTTPClient            *http.Client
}

type fcmServiceAccount struct {
	ProjectID   string
	ClientEmail string
	TokenURI    string
	PrivateKey  *rsa.PrivateKey
}

type pushChannelStats struct {
	sent        int64
	failed      int64
	lastSentAt  *time.Time
	lastError   string
	lastErrorAt *time.Time
}

// PushChannelStatus is the sanitized operational status for one push channel (no secrets/keys).
type PushChannelStatus struct {
	Channel     string            `json:"channel"`
	Label       string            `json:"label"`
	Configured  bool              `json:"configured"`
	Details     map[string]string `json:"details,omitempty"`
	Sent        int64             `json:"sent"`
	Failed      int64             `json:"failed"`
	LastSentAt  *time.Time        `json:"lastSentAt,omitempty"`
	LastError   string            `json:"lastError,omitempty"`
	LastErrorAt *time.Time        `json:"lastErrorAt,omitempty"`
}

// PushStatusResponse summarizes all push channels for the Admin Console.
type PushStatusResponse struct {
	Channels          []PushChannelStatus `json:"channels"`
	ConfiguredCount   int                 `json:"configuredCount"`
	TotalSent         int64               `json:"totalSent"`
	TotalFailed       int64               `json:"totalFailed"`
}

type fcmTokenFlight struct {
	done  chan struct{}
	token string
	err   error
}

// PushDispatcher delivers privacy-masked offline notifications without storing user business data.
type PushDispatcher struct {
	cfg           PushConfig
	httpClient    *http.Client
	webhookClient *http.Client

	mu             sync.Mutex
	apnsKey        *ecdsa.PrivateKey
	apnsJWT        string
	apnsJWTAt      time.Time
	fcmSA          *fcmServiceAccount
	fcmAccessToken string
	fcmTokenExpiry time.Time
	fcmInFlight    *fcmTokenFlight

	statsMu sync.RWMutex
	stats   map[string]*pushChannelStats
}

func NewPushDispatcher(cfg PushConfig) (*PushDispatcher, error) {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	if strings.TrimSpace(cfg.ExpoPushURL) == "" {
		cfg.ExpoPushURL = "https://exp.host/--/api/v2/push/send"
	}
	d := &PushDispatcher{
		cfg:           cfg,
		httpClient:    hc,
		webhookClient: buildWebhookHTTPClient(cfg, hc),
		stats: map[string]*pushChannelStats{
			"apns":    {},
			"fcm":     {},
			"expo":    {},
			"webhook": {},
		},
	}
	if strings.TrimSpace(cfg.APNsKeyPath) != "" {
		raw, err := os.ReadFile(cfg.APNsKeyPath)
		if err != nil {
			return nil, fmt.Errorf("read apns key: %w", err)
		}
		block, _ := pem.Decode(raw)
		if block == nil {
			return nil, errors.New("invalid apns .p8 pem")
		}
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse apns pkcs8: %w", err)
		}
		ecKey, ok := parsed.(*ecdsa.PrivateKey)
		if !ok {
			return nil, errors.New("apns key is not ECDSA P-256")
		}
		d.apnsKey = ecKey
	}
	if rawJSON := strings.TrimSpace(cfg.FCMServiceAccountJSON); rawJSON != "" {
		sa, err := parseFCMServiceAccount([]byte(rawJSON))
		if err != nil {
			return nil, fmt.Errorf("parse fcm service account json: %w", err)
		}
		d.fcmSA = sa
		if strings.TrimSpace(d.cfg.FCMServerURL) == "" {
			d.cfg.FCMServerURL = fmt.Sprintf("https://fcm.googleapis.com/v1/projects/%s/messages:send", sa.ProjectID)
		}
	} else if saPath := strings.TrimSpace(cfg.FCMServiceAccountPath); saPath != "" {
		raw, err := os.ReadFile(saPath)
		if err != nil {
			return nil, fmt.Errorf("read fcm service account: %w", err)
		}
		sa, err := parseFCMServiceAccount(raw)
		if err != nil {
			return nil, fmt.Errorf("parse fcm service account: %w", err)
		}
		d.fcmSA = sa
		if strings.TrimSpace(d.cfg.FCMServerURL) == "" {
			d.cfg.FCMServerURL = fmt.Sprintf("https://fcm.googleapis.com/v1/projects/%s/messages:send", sa.ProjectID)
		}
	}
	return d, nil
}

// FCMConfigured reports whether this dispatcher has valid FCM HTTP v1 credentials.
func (d *PushDispatcher) FCMConfigured() bool {
	if d == nil {
		return false
	}
	if d.fcmSA != nil && strings.TrimSpace(d.cfg.FCMServerURL) != "" {
		return true
	}
	return strings.TrimSpace(d.cfg.FCMServerURL) != "" && strings.TrimSpace(d.cfg.FCMBearer) != ""
}

func parseFCMServiceAccount(raw []byte) (*fcmServiceAccount, error) {
	var parsed struct {
		ProjectID   string `json:"project_id"`
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		TokenURI    string `json:"token_uri"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	parsed.ProjectID = strings.TrimSpace(parsed.ProjectID)
	parsed.ClientEmail = strings.TrimSpace(parsed.ClientEmail)
	parsed.TokenURI = strings.TrimSpace(parsed.TokenURI)
	if parsed.ProjectID == "" || parsed.ClientEmail == "" || strings.TrimSpace(parsed.PrivateKey) == "" {
		return nil, errors.New("missing project_id, client_email, or private_key")
	}
	if parsed.TokenURI == "" {
		parsed.TokenURI = "https://oauth2.googleapis.com/token"
	}
	block, _ := pem.Decode([]byte(parsed.PrivateKey))
	if block == nil {
		return nil, errors.New("invalid service account private_key pem")
	}
	var rsaKey *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("service account private_key is not RSA")
		}
		rsaKey = rk
	} else if rk, err2 := x509.ParsePKCS1PrivateKey(block.Bytes); err2 == nil {
		rsaKey = rk
	} else {
		return nil, fmt.Errorf("parse rsa private key: %w", err)
	}
	return &fcmServiceAccount{
		ProjectID:   parsed.ProjectID,
		ClientEmail: parsed.ClientEmail,
		TokenURI:    parsed.TokenURI,
		PrivateKey:  rsaKey,
	}, nil
}

// APNsConfigured reports whether APNs key and identifiers are configured.
func (d *PushDispatcher) APNsConfigured() bool {
	if d == nil {
		return false
	}
	return d.apnsKey != nil && strings.TrimSpace(d.cfg.APNsKeyID) != "" &&
		strings.TrimSpace(d.cfg.APNsTeamID) != "" && strings.TrimSpace(d.cfg.APNsBundleID) != ""
}

func (d *PushDispatcher) recordOutcome(channel string, err error) {
	if d == nil {
		return
	}
	now := time.Now().UTC()
	d.statsMu.Lock()
	st, ok := d.stats[channel]
	if !ok {
		st = &pushChannelStats{}
		d.stats[channel] = st
	}
	if err != nil {
		st.failed++
		st.lastError = err.Error()
		t := now
		st.lastErrorAt = &t
	} else {
		st.sent++
		t := now
		st.lastSentAt = &t
	}
	d.statsMu.Unlock()
}

// Status returns sanitized status and dispatch counters for all push channels (never exposes keys/tokens).
func (d *PushDispatcher) Status() PushStatusResponse {
	if d == nil {
		return PushStatusResponse{Channels: []PushChannelStatus{}}
	}
	d.statsMu.RLock()
	copyStats := func(ch string) pushChannelStats {
		if st, ok := d.stats[ch]; ok && st != nil {
			cp := *st
			if st.lastSentAt != nil {
				t := *st.lastSentAt
				cp.lastSentAt = &t
			}
			if st.lastErrorAt != nil {
				t := *st.lastErrorAt
				cp.lastErrorAt = &t
			}
			return cp
		}
		return pushChannelStats{}
	}
	apnsSt := copyStats("apns")
	fcmSt := copyStats("fcm")
	expoSt := copyStats("expo")
	whSt := copyStats("webhook")
	d.statsMu.RUnlock()

	apnsDetails := map[string]string{}
	if d.APNsConfigured() {
		apnsDetails["bundleId"] = d.cfg.APNsBundleID
		apnsDetails["teamId"] = d.cfg.APNsTeamID
		apnsDetails["keyId"] = d.cfg.APNsKeyID
		if d.cfg.APNsSandbox {
			apnsDetails["env"] = "sandbox"
		} else {
			apnsDetails["env"] = "production"
		}
	}

	fcmDetails := map[string]string{}
	if d.FCMConfigured() {
		if d.fcmSA != nil {
			fcmDetails["authMode"] = "service_account"
			fcmDetails["projectId"] = d.fcmSA.ProjectID
		} else {
			fcmDetails["authMode"] = "static_bearer"
		}
		if u, err := url.Parse(strings.TrimSpace(d.cfg.FCMServerURL)); err == nil && u.Host != "" {
			fcmDetails["endpoint"] = u.Scheme + "://" + u.Host
		}
	}

	expoConfigured := strings.TrimSpace(d.cfg.ExpoPushURL) != ""
	expoDetails := map[string]string{}
	if expoConfigured {
		expoDetails["endpoint"] = strings.TrimSpace(d.cfg.ExpoPushURL)
	}

	channels := []PushChannelStatus{
		{
			Channel:     "apns",
			Label:       "Apple APNs (iOS)",
			Configured:  d.APNsConfigured(),
			Details:     apnsDetails,
			Sent:        apnsSt.sent,
			Failed:      apnsSt.failed,
			LastSentAt:  apnsSt.lastSentAt,
			LastError:   apnsSt.lastError,
			LastErrorAt: apnsSt.lastErrorAt,
		},
		{
			Channel:     "fcm",
			Label:       "Firebase FCM HTTP v1 (Android)",
			Configured:  d.FCMConfigured(),
			Details:     fcmDetails,
			Sent:        fcmSt.sent,
			Failed:      fcmSt.failed,
			LastSentAt:  fcmSt.lastSentAt,
			LastError:   fcmSt.lastError,
			LastErrorAt: fcmSt.lastErrorAt,
		},
		{
			Channel:     "expo",
			Label:       "Expo Push Service",
			Configured:  expoConfigured,
			Details:     expoDetails,
			Sent:        expoSt.sent,
			Failed:      expoSt.failed,
			LastSentAt:  expoSt.lastSentAt,
			LastError:   expoSt.lastError,
			LastErrorAt: expoSt.lastErrorAt,
		},
		{
			Channel:     "webhook",
			Label:       "Webhook (Bark / 钉钉 / ntfy)",
			Configured:  true,
			Details:     map[string]string{"mode": "按设备动态目标 URL 投递"},
			Sent:        whSt.sent,
			Failed:      whSt.failed,
			LastSentAt:  whSt.lastSentAt,
			LastError:   whSt.lastError,
			LastErrorAt: whSt.lastErrorAt,
		},
	}

	resp := PushStatusResponse{Channels: channels}
	for _, ch := range channels {
		if ch.Configured {
			resp.ConfiguredCount++
		}
		resp.TotalSent += ch.Sent
		resp.TotalFailed += ch.Failed
	}
	return resp
}

func isSilentPushRequest(req connectproto.RelayPushDispatchRequest) bool {
	return req.Silent || strings.EqualFold(strings.TrimSpace(req.EventType), "widget_sync")
}

func silentEventType(req connectproto.RelayPushDispatchRequest) string {
	if ev := strings.TrimSpace(req.EventType); ev != "" {
		return ev
	}
	return "widget_sync"
}

// Dispatch routes a push notification by channel: Expo Push token, native APNs, FCM, or Webhook (Bark/DingTalk/ntfy).
func (d *PushDispatcher) Dispatch(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	silent := isSilentPushRequest(req)
	if req.PushChannel == "webhook" && strings.TrimSpace(req.WebhookURL) != "" {
		if silent {
			return nil
		}
		err := d.sendWebhook(ctx, req)
		d.recordOutcome("webhook", err)
		return err
	}
	tok := strings.TrimSpace(req.PushToken)
	if tok == "" {
		if !silent && strings.TrimSpace(req.WebhookURL) != "" {
			err := d.sendWebhook(ctx, req)
			d.recordOutcome("webhook", err)
			return err
		}
		return nil
	}
	if strings.HasPrefix(tok, "ExponentPushToken[") || strings.HasPrefix(tok, "ExpoPushToken[") {
		err := d.sendExpoPush(ctx, req)
		d.recordOutcome("expo", err)
		return err
	}
	switch strings.ToLower(strings.TrimSpace(req.PushChannel)) {
	case "apns":
		err := d.sendAPNs(ctx, req)
		d.recordOutcome("apns", err)
		return err
	case "fcm":
		err := d.sendFCM(ctx, req)
		d.recordOutcome("fcm", err)
		return err
	default:
		if !silent && strings.TrimSpace(req.WebhookURL) != "" {
			err := d.sendWebhook(ctx, req)
			d.recordOutcome("webhook", err)
			return err
		}
		return nil
	}
}

func sanitizeURLTarget(rawURL, channel string) string {
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.Host != "" {
		if u.Scheme != "" {
			return u.Scheme + "://" + u.Host
		}
		return u.Host
	}
	if ch := strings.TrimSpace(channel); ch != "" {
		return ch
	}
	return "push"
}

// sanitizeHTTPError unwraps *url.Error (including wrapped error chains) and strips
// URL path, query, fragment, and userinfo so raw APNs device tokens and webhook
// secret URLs never leak into Admin Console status or runtime events.
func sanitizeHTTPError(err error, channel string) error {
	if err == nil {
		return nil
	}
	var uErr *url.Error
	if !errors.As(err, &uErr) {
		return err
	}
	target := sanitizeURLTarget(uErr.URL, channel)
	op := strings.TrimSpace(uErr.Op)
	ch := strings.TrimSpace(channel)
	inner := uErr.Err
	if inner != nil {
		inner = sanitizeHTTPError(inner, channel)
	}

	var header strings.Builder
	if ch != "" {
		header.WriteString(ch)
	}
	if op != "" {
		if header.Len() > 0 {
			header.WriteByte(' ')
		}
		header.WriteString(op)
	}
	if target != "" && target != ch {
		if header.Len() > 0 {
			header.WriteByte(' ')
		}
		header.WriteString(target)
	}
	if header.Len() == 0 {
		header.WriteString("http")
	}
	if inner != nil {
		return fmt.Errorf("%s: %w", header.String(), inner)
	}
	return fmt.Errorf("%s: request failed", header.String())
}

type expoPushTicket struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Details struct {
		Error string `json:"error"`
	} `json:"details"`
}

func redactExpoTokens(s string) string {
	for _, prefix := range []string{"ExponentPushToken[", "ExpoPushToken["} {
		for {
			idx := strings.Index(s, prefix)
			if idx < 0 {
				break
			}
			end := strings.IndexByte(s[idx+len(prefix):], ']')
			if end < 0 {
				s = s[:idx] + "[redacted-expo-token]"
				break
			}
			s = s[:idx] + "[redacted-expo-token]" + s[idx+len(prefix)+end+1:]
		}
	}
	return s
}

func sanitizeExpoErrorText(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = redactExpoTokens(s)
	if utf8.RuneCountInString(s) > 200 {
		runes := []rune(s)
		s = string(runes[:200]) + "..."
	}
	return s
}

func checkExpoPushResponse(respBody []byte) error {
	trimmed := bytes.TrimSpace(respBody)
	if len(trimmed) == 0 {
		return nil
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return nil
	}
	data := bytes.TrimSpace(envelope.Data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil
	}
	var tickets []expoPushTicket
	switch data[0] {
	case '{':
		var single expoPushTicket
		if err := json.Unmarshal(data, &single); err != nil {
			return nil
		}
		tickets = []expoPushTicket{single}
	case '[':
		if err := json.Unmarshal(data, &tickets); err != nil {
			return nil
		}
	default:
		return nil
	}
	for _, ticket := range tickets {
		if !strings.EqualFold(strings.TrimSpace(ticket.Status), "error") {
			continue
		}
		code := sanitizeExpoErrorText(ticket.Details.Error)
		msg := sanitizeExpoErrorText(ticket.Message)
		switch {
		case code != "" && msg != "" && !strings.EqualFold(code, msg):
			return fmt.Errorf("expo push ticket error (%s): %s", code, msg)
		case code != "":
			return fmt.Errorf("expo push ticket error: %s", code)
		case msg != "":
			return fmt.Errorf("expo push ticket error: %s", msg)
		default:
			return errors.New("expo push ticket error")
		}
	}
	return nil
}

func (d *PushDispatcher) sendExpoPush(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	var body map[string]any
	if isSilentPushRequest(req) {
		body = map[string]any{
			"to":                req.PushToken,
			"priority":          "high",
			"_contentAvailable": true,
			"data": map[string]any{
				"eventType":  silentEventType(req),
				"silent":     true,
				"spaceId":    req.SpaceID,
				"hostId":     req.HostID,
				"targetType": req.TargetType,
				"targetId":   req.TargetID,
				"syncKey":    req.SyncKey,
			},
		}
	} else {
		body = map[string]any{
			"to":    req.PushToken,
			"title": req.Title,
			"body":  req.Body,
			"sound": "default",
			"data": map[string]any{
				"hostId":     req.HostID,
				"targetType": req.TargetType,
				"targetId":   req.TargetID,
				"eventType":  req.EventType,
			},
		}
	}
	raw, _ := json.Marshal(body)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.ExpoPushURL, bytes.NewReader(raw))
	if err != nil {
		return sanitizeHTTPError(err, "expo")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	resp, err := d.httpClient.Do(httpReq)
	if err != nil {
		return sanitizeHTTPError(err, "expo")
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("expo push http %d", resp.StatusCode)
	}
	if err := checkExpoPushResponse(respBody); err != nil {
		return err
	}
	return nil
}

func (d *PushDispatcher) sendAPNs(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	if d.apnsKey == nil || d.cfg.APNsKeyID == "" || d.cfg.APNsTeamID == "" || d.cfg.APNsBundleID == "" {
		return errors.New("apns not configured on relay")
	}
	jwtStr, err := d.getAPNsJWT()
	if err != nil {
		return err
	}
	host := "https://api.push.apple.com"
	if d.cfg.APNsSandbox {
		host = "https://api.sandbox.push.apple.com"
	}
	endpoint := fmt.Sprintf("%s/3/device/%s", host, url.PathEscape(req.PushToken))
	var payload map[string]any
	pushType := "alert"
	if isSilentPushRequest(req) {
		pushType = "background"
		payload = map[string]any{
			"aps": map[string]any{
				"content-available": 1,
			},
			"eventType":  silentEventType(req),
			"silent":     true,
			"spaceId":    req.SpaceID,
			"hostId":     req.HostID,
			"targetType": req.TargetType,
			"targetId":   req.TargetID,
			"syncKey":    req.SyncKey,
		}
	} else {
		payload = map[string]any{
			"aps": map[string]any{
				"alert": map[string]string{
					"title": req.Title,
					"body":  req.Body,
				},
				"sound": "default",
			},
			"hostId":     req.HostID,
			"targetType": req.TargetType,
			"targetId":   req.TargetID,
			"eventType":  req.EventType,
		}
	}
	raw, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return sanitizeHTTPError(err, "apns")
	}
	httpReq.Header.Set("Authorization", "bearer "+jwtStr)
	httpReq.Header.Set("apns-topic", d.cfg.APNsBundleID)
	httpReq.Header.Set("apns-push-type", pushType)
	if pushType == "background" {
		httpReq.Header.Set("apns-priority", "5")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := d.httpClient.Do(httpReq)
	if err != nil {
		return sanitizeHTTPError(err, "apns")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("apns http %d", resp.StatusCode)
	}
	return nil
}

func (d *PushDispatcher) getAPNsJWT() (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.apnsJWT != "" && time.Since(d.apnsJWTAt) < 45*time.Minute {
		return d.apnsJWT, nil
	}
	now := time.Now().UTC()
	hdr, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": d.cfg.APNsKeyID})
	claims, _ := json.Marshal(map[string]any{"iss": d.cfg.APNsTeamID, "iat": now.Unix()})
	signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, d.apnsKey, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	rBytes := r.Bytes()
	sBytes := s.Bytes()
	copy(sig[32-len(rBytes):32], rBytes)
	copy(sig[64-len(sBytes):64], sBytes)
	d.apnsJWT = signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	d.apnsJWTAt = now
	return d.apnsJWT, nil
}

func (d *PushDispatcher) getFCMBearer(ctx context.Context) (string, error) {
	if d.fcmSA == nil {
		tok := strings.TrimSpace(d.cfg.FCMBearer)
		if tok == "" {
			return "", errors.New("fcm not configured")
		}
		return tok, nil
	}
	d.mu.Lock()
	if d.fcmAccessToken != "" && time.Until(d.fcmTokenExpiry) > 2*time.Minute {
		tok := d.fcmAccessToken
		d.mu.Unlock()
		return tok, nil
	}
	if flight := d.fcmInFlight; flight != nil {
		d.mu.Unlock()
		select {
		case <-flight.done:
			return flight.token, flight.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		d.mu.Unlock()
		return "", err
	}
	flight := &fcmTokenFlight{done: make(chan struct{})}
	d.fcmInFlight = flight
	sa := d.fcmSA
	d.mu.Unlock()

	go func() {
		refreshCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		tok, err := d.refreshFCMBearer(refreshCtx, sa)

		d.mu.Lock()
		if err == nil {
			d.fcmAccessToken = tok.accessToken
			d.fcmTokenExpiry = tok.expiry
		}
		flight.token = tok.accessToken
		flight.err = err
		if d.fcmInFlight == flight {
			d.fcmInFlight = nil
		}
		close(flight.done)
		d.mu.Unlock()
	}()

	select {
	case <-flight.done:
		return flight.token, flight.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

type fcmRefreshResult struct {
	accessToken string
	expiry      time.Time
}

func (d *PushDispatcher) refreshFCMBearer(ctx context.Context, sa *fcmServiceAccount) (fcmRefreshResult, error) {
	now := time.Now().UTC()
	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss":   sa.ClientEmail,
		"scope": "https://www.googleapis.com/auth/firebase.messaging",
		"aud":   sa.TokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(55 * time.Minute).Unix(),
	})
	signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, sa.PrivateKey, crypto.SHA256, sum[:])
	if err != nil {
		return fcmRefreshResult{}, fmt.Errorf("sign fcm jwt: %w", err)
	}
	assertion := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)

	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sa.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return fcmRefreshResult{}, sanitizeHTTPError(err, "fcm")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return fcmRefreshResult{}, fmt.Errorf("fcm oauth request: %w", sanitizeHTTPError(err, "fcm"))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode >= 300 {
		return fcmRefreshResult{}, fmt.Errorf("fcm oauth http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil || strings.TrimSpace(tokResp.AccessToken) == "" {
		return fcmRefreshResult{}, fmt.Errorf("fcm oauth invalid response")
	}
	ttl := time.Duration(tokResp.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 55 * time.Minute
	}
	return fcmRefreshResult{
		accessToken: tokResp.AccessToken,
		expiry:      now.Add(ttl),
	}, nil
}

func (d *PushDispatcher) sendFCM(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	if !d.FCMConfigured() {
		return errors.New("fcm not configured on relay")
	}
	var payload map[string]any
	if isSilentPushRequest(req) {
		payload = map[string]any{
			"message": map[string]any{
				"token": req.PushToken,
				"data": map[string]string{
					"eventType":  silentEventType(req),
					"silent":     "true",
					"spaceId":    req.SpaceID,
					"hostId":     req.HostID,
					"targetType": req.TargetType,
					"targetId":   req.TargetID,
					"syncKey":    req.SyncKey,
				},
				"android": map[string]any{
					"priority":     "HIGH",
					"collapse_key": "starhelm_widget_sync",
				},
			},
		}
	} else {
		androidNotif := map[string]string{
			"channel_id": "starhelm_alerts_v1",
			"sound":      "default",
		}
		// Tag by eventType+targetID so duplicate updates for the SAME task replace in-place while distinct tasks remain separate.
		if req.EventType != "" && req.EventType != "test" && strings.TrimSpace(req.TargetID) != "" {
			androidNotif["tag"] = req.EventType + ":" + strings.TrimSpace(req.TargetID)
		}
		payload = map[string]any{
			"message": map[string]any{
				"token": req.PushToken,
				"notification": map[string]string{
					"title": req.Title,
					"body":  req.Body,
				},
				"data": map[string]string{
					"hostId":     req.HostID,
					"targetType": req.TargetType,
					"targetId":   req.TargetID,
					"eventType":  req.EventType,
				},
				"android": map[string]any{
					"priority":     "HIGH",
					"notification": androidNotif,
				},
			},
		}
	}
	raw, _ := json.Marshal(payload)
	for attempt := 0; attempt < 2; attempt++ {
		bearer, err := d.getFCMBearer(ctx)
		if err != nil {
			return err
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.FCMServerURL, bytes.NewReader(raw))
		if err != nil {
			return sanitizeHTTPError(err, "fcm")
		}
		httpReq.Header.Set("Authorization", "Bearer "+bearer)
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := d.httpClient.Do(httpReq)
		if err != nil {
			return sanitizeHTTPError(err, "fcm")
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			d.mu.Lock()
			if d.fcmAccessToken == bearer {
				d.fcmAccessToken = ""
				d.fcmTokenExpiry = time.Time{}
			}
			d.mu.Unlock()
			if d.fcmSA != nil && attempt == 0 {
				continue
			}
		}
		if resp.StatusCode >= 300 {
			snip := strings.TrimSpace(string(respBody))
			if utf8.RuneCountInString(snip) > 260 {
				runes := []rune(snip)
				snip = string(runes[:260]) + "..."
			}
			if snip != "" {
				return fmt.Errorf("fcm http %d: %s", resp.StatusCode, snip)
			}
			return fmt.Errorf("fcm http %d", resp.StatusCode)
		}
		return nil
	}
	return errors.New("fcm http 401")
}

var blockedWebhookPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // RFC 1122 "this network" (0.0.0.1 routes to loopback on Linux)
	netip.MustParsePrefix("100.64.0.0/10"),   // RFC 6598 CGNAT / shared address space
	netip.MustParsePrefix("192.0.0.0/24"),    // RFC 6890 IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),   // RFC 2544 benchmarking / TUN fake-IP
	netip.MustParsePrefix("240.0.0.0/4"),     // RFC 1112 reserved / broadcast
	netip.MustParsePrefix("64:ff9b::/96"),    // RFC 6052 well-known NAT64 prefix
	netip.MustParsePrefix("64:ff9b:1::/48"),  // RFC 8215 local-use NAT64 prefix
	netip.MustParsePrefix("2002::/16"),       // RFC 3056 6to4 (embeds arbitrary IPv4)
	netip.MustParsePrefix("2001::/32"),       // RFC 4380 Teredo (embeds arbitrary IPv4)
	netip.MustParsePrefix("::ffff:0:0:0/96"), // RFC 2765 SIIT IPv4-translated
	netip.MustParsePrefix("100::/64"),        // RFC 6666 Discard-Only Address Block
	netip.MustParsePrefix("2001:db8::/32"),   // RFC 3849 Documentation prefix
}

func isBlockedWebhookIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return true
	}
	for _, p := range blockedWebhookPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func validateWebhookURL(ctx context.Context, u *url.URL, allowPrivate bool) error {
	if u == nil {
		return errors.New("webhook url is empty")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("webhook url scheme %q not allowed", u.Scheme)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return errors.New("webhook url missing host")
	}
	if allowPrivate {
		return nil
	}
	lowHost := strings.ToLower(strings.TrimSuffix(host, "."))
	if lowHost == "localhost" ||
		strings.HasSuffix(lowHost, ".localhost") ||
		strings.HasSuffix(lowHost, ".local") ||
		strings.HasSuffix(lowHost, ".internal") {
		return fmt.Errorf("webhook target host %q is blocked", host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if isBlockedWebhookIP(addr) {
			return fmt.Errorf("webhook target IP %s is blocked", addr)
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("resolve webhook host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("webhook host %q resolved to no addresses", host)
	}
	for _, addr := range ips {
		if isBlockedWebhookIP(addr) {
			return fmt.Errorf("webhook host %q resolved to blocked IP %s", host, addr)
		}
	}
	return nil
}

func makeSSRFSafeDialContext(baseDial func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if baseDial == nil {
		dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
		baseDial = dialer.DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if isBlockedWebhookIP(ip) {
				return nil, fmt.Errorf("webhook target IP %s is blocked", ip)
			}
			return baseDial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		var firstErr error
		for _, ip := range ips {
			if isBlockedWebhookIP(ip) {
				return nil, fmt.Errorf("webhook host %q resolved to blocked IP %s", host, ip)
			}
		}
		for _, ip := range ips {
			conn, dialErr := baseDial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if dialErr == nil {
				return conn, nil
			}
			if firstErr == nil {
				firstErr = dialErr
			}
		}
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, fmt.Errorf("webhook host %q resolved to no addresses", host)
	}
}

func buildWebhookHTTPClient(cfg PushConfig, baseClient *http.Client) *http.Client {
	if cfg.AllowPrivateWebhooks {
		return baseClient
	}
	if cfg.HTTPClient != nil {
		cp := *baseClient
		switch origTr := cp.Transport.(type) {
		case nil:
			tr := http.DefaultTransport.(*http.Transport).Clone()
			tr.DialContext = makeSSRFSafeDialContext(tr.DialContext)
			cp.Transport = tr
		case *http.Transport:
			tr := origTr.Clone()
			tr.DialContext = makeSSRFSafeDialContext(tr.DialContext)
			cp.Transport = tr
		}
		origCheckRedirect := cp.CheckRedirect
		cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if err := validateWebhookURL(req.Context(), req.URL, false); err != nil {
				return err
			}
			if origCheckRedirect != nil {
				return origCheckRedirect(req, via)
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		}
		return &cp
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = makeSSRFSafeDialContext(nil)
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if err := validateWebhookURL(req.Context(), req.URL, false); err != nil {
				return err
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		},
	}
}

func detectWebhookProvider(u *url.URL) string {
	if u == nil {
		return "generic"
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	switch {
	case host == "oapi.dingtalk.com" || strings.HasSuffix(host, ".oapi.dingtalk.com"):
		return "dingtalk"
	case host == "ntfy.sh" || strings.HasSuffix(host, ".ntfy.sh") || strings.HasPrefix(host, "ntfy."):
		return "ntfy"
	default:
		return "generic"
	}
}

func (d *PushDispatcher) sendWebhook(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	target := strings.TrimSpace(req.WebhookURL)
	if target == "" {
		return nil
	}
	parsedURL, err := url.Parse(target)
	if err != nil {
		return fmt.Errorf("invalid webhook url: %w", sanitizeHTTPError(err, "webhook"))
	}
	if err := validateWebhookURL(ctx, parsedURL, d.cfg.AllowPrivateWebhooks); err != nil {
		return err
	}
	provider := detectWebhookProvider(parsedURL)
	var bodyBytes []byte
	contentType := "application/json"
	switch provider {
	case "dingtalk":
		bodyBytes, _ = json.Marshal(map[string]any{
			"msgtype": "text",
			"text": map[string]string{
				"content": fmt.Sprintf("[StarHelm] %s\n%s", req.Title, req.Body),
			},
		})
	case "ntfy":
		bodyBytes = []byte(req.Body)
		contentType = "text/plain; charset=utf-8"
	default:
		// Bark & generic JSON webhook compatible payload
		bodyBytes, _ = json.Marshal(map[string]any{
			"title":      req.Title,
			"body":       req.Body,
			"hostId":     req.HostID,
			"targetType": req.TargetType,
			"targetId":   req.TargetID,
			"eventType":  req.EventType,
		})
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(bodyBytes))
	if err != nil {
		return sanitizeHTTPError(err, "webhook")
	}
	httpReq.Header.Set("Content-Type", contentType)
	if provider == "ntfy" {
		cleanTitle := strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(req.Title))
		if cleanTitle != "" {
			httpReq.Header.Set("Title", mime.BEncoding.Encode("utf-8", cleanTitle))
		}
	}
	client := d.webhookClient
	if client == nil {
		client = d.httpClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return sanitizeHTTPError(err, "webhook")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook push http %d", resp.StatusCode)
	}
	return nil
}
