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
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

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
	HTTPClient            *http.Client
}

type fcmServiceAccount struct {
	ProjectID   string
	ClientEmail string
	TokenURI    string
	PrivateKey  *rsa.PrivateKey
}

// PushDispatcher delivers privacy-masked offline notifications without storing user business data.
type PushDispatcher struct {
	cfg        PushConfig
	httpClient *http.Client

	mu             sync.Mutex
	apnsKey        *ecdsa.PrivateKey
	apnsJWT        string
	apnsJWTAt      time.Time
	fcmSA          *fcmServiceAccount
	fcmAccessToken string
	fcmTokenExpiry time.Time
}

func NewPushDispatcher(cfg PushConfig) (*PushDispatcher, error) {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	if strings.TrimSpace(cfg.ExpoPushURL) == "" {
		cfg.ExpoPushURL = "https://exp.host/--/api/v2/push/send"
	}
	d := &PushDispatcher{cfg: cfg, httpClient: hc}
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

// Dispatch routes a push notification by channel: Expo Push token, native APNs, FCM, or Webhook (Bark/DingTalk/ntfy).
func (d *PushDispatcher) Dispatch(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	if req.PushChannel == "webhook" && strings.TrimSpace(req.WebhookURL) != "" {
		return d.sendWebhook(ctx, req)
	}
	tok := strings.TrimSpace(req.PushToken)
	if tok == "" {
		if strings.TrimSpace(req.WebhookURL) != "" {
			return d.sendWebhook(ctx, req)
		}
		return nil
	}
	if strings.HasPrefix(tok, "ExponentPushToken[") || strings.HasPrefix(tok, "ExpoPushToken[") {
		return d.sendExpoPush(ctx, req)
	}
	switch strings.ToLower(strings.TrimSpace(req.PushChannel)) {
	case "apns":
		return d.sendAPNs(ctx, req)
	case "fcm":
		return d.sendFCM(ctx, req)
	default:
		if strings.TrimSpace(req.WebhookURL) != "" {
			return d.sendWebhook(ctx, req)
		}
		return nil
	}
}

func (d *PushDispatcher) sendExpoPush(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	body := map[string]any{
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
	raw, _ := json.Marshal(body)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.ExpoPushURL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	resp, err := d.httpClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("expo push http %d", resp.StatusCode)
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
	payload := map[string]any{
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
	raw, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Authorization", "bearer "+jwtStr)
	httpReq.Header.Set("apns-topic", d.cfg.APNsBundleID)
	httpReq.Header.Set("apns-push-type", "alert")
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := d.httpClient.Do(httpReq)
	if err != nil {
		return err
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
	sa := d.fcmSA
	d.mu.Unlock()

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
		return "", fmt.Errorf("sign fcm jwt: %w", err)
	}
	assertion := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)

	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sa.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("fcm oauth request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("fcm oauth http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil || strings.TrimSpace(tokResp.AccessToken) == "" {
		return "", fmt.Errorf("fcm oauth invalid response")
	}
	ttl := time.Duration(tokResp.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 55 * time.Minute
	}
	d.mu.Lock()
	d.fcmAccessToken = tokResp.AccessToken
	d.fcmTokenExpiry = now.Add(ttl)
	d.mu.Unlock()
	return tokResp.AccessToken, nil
}

func (d *PushDispatcher) sendFCM(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	if !d.FCMConfigured() {
		return errors.New("fcm not configured on relay")
	}
	bearer, err := d.getFCMBearer(ctx)
	if err != nil {
		return err
	}
	androidNotif := map[string]string{
		"channel_id": "starhelm_alerts_v1",
		"sound":      "default",
	}
	// Tag by eventType+targetID so duplicate updates for the SAME task replace in-place while distinct tasks remain separate.
	if req.EventType != "" && req.EventType != "test" && strings.TrimSpace(req.TargetID) != "" {
		androidNotif["tag"] = req.EventType + ":" + strings.TrimSpace(req.TargetID)
	}
	payload := map[string]any{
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
	raw, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.FCMServerURL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Authorization", "Bearer "+bearer)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := d.httpClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		snip := strings.TrimSpace(string(respBody))
		if len(snip) > 260 {
			snip = snip[:260] + "..."
		}
		if snip != "" {
			return fmt.Errorf("fcm http %d: %s", resp.StatusCode, snip)
		}
		return fmt.Errorf("fcm http %d", resp.StatusCode)
	}
	return nil
}

func (d *PushDispatcher) sendWebhook(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	target := strings.TrimSpace(req.WebhookURL)
	if target == "" {
		return nil
	}
	low := strings.ToLower(target)
	var bodyBytes []byte
	contentType := "application/json"
	switch {
	case strings.Contains(low, "oapi.dingtalk.com"):
		bodyBytes, _ = json.Marshal(map[string]any{
			"msgtype": "text",
			"text": map[string]string{
				"content": fmt.Sprintf("[StarHelm] %s\n%s", req.Title, req.Body),
			},
		})
	case strings.Contains(low, "ntfy."):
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
		return err
	}
	httpReq.Header.Set("Content-Type", contentType)
	if strings.Contains(low, "ntfy.") {
		httpReq.Header.Set("Title", req.Title)
	}
	resp, err := d.httpClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook push http %d", resp.StatusCode)
	}
	return nil
}
