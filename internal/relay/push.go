package relay

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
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

// PushConfig configures optional APNs, FCM, and generic Webhook delivery on the relay.
type PushConfig struct {
	APNsKeyPath   string // path to Apple .p8 key file
	APNsKeyID     string
	APNsTeamID    string
	APNsBundleID  string
	APNsSandbox   bool
	FCMServerURL  string // e.g. https://fcm.googleapis.com/v1/projects/<id>/messages:send
	FCMBearer     string // optional static/injected bearer token
	ExpoPushURL   string // optional Expo Push API (https://exp.host/--/api/v2/push/send)
	HTTPClient    *http.Client
}

// PushDispatcher delivers privacy-masked offline notifications without storing user business data.
type PushDispatcher struct {
	cfg        PushConfig
	httpClient *http.Client

	mu        sync.Mutex
	apnsKey   *ecdsa.PrivateKey
	apnsJWT   string
	apnsJWTAt time.Time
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
	return d, nil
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

func (d *PushDispatcher) sendFCM(ctx context.Context, req connectproto.RelayPushDispatchRequest) error {
	if strings.TrimSpace(d.cfg.FCMServerURL) == "" || strings.TrimSpace(d.cfg.FCMBearer) == "" {
		return errors.New("fcm not configured on relay")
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
		},
	}
	raw, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.FCMServerURL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Authorization", "Bearer "+d.cfg.FCMBearer)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := d.httpClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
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
