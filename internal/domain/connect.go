package domain

import (
	"strings"
	"time"
)

const (
	DefaultConnectPort     = 19876
	DefaultConnectRelayURL = "https://www.fengzx.net/starhelm-relay"
)

// ConnectConfig holds desktop-side StarHelm Connect (mobile remote access) configuration.
// Disabled by default (zero open ports, zero outbound tunnel until explicitly turned on).
type ConnectConfig struct {
	Enabled            bool   `json:"enabled"`
	HostName           string `json:"hostName,omitempty"`
	RelayURL           string `json:"relayUrl,omitempty"` // default official managed relay, or user self-hosted URL
	PreferredPort      int    `json:"preferredPort,omitempty"`
	AllowLAN           bool   `json:"allowLan"`
	AllowTailscale     bool   `json:"allowTailscale"`
	AllowRelay         bool   `json:"allowRelay"`
	RequireConfirmCode bool   `json:"requireConfirmCode"`
	PrivacyPushMode       bool   `json:"privacyPushMode"`
	WebhookPushURL        string `json:"webhookPushUrl,omitempty"`        // optional Bark / DingTalk / ntfy fallback for domestic Android
	FCMServiceAccountPath string `json:"fcmServiceAccountPath,omitempty"` // optional Firebase Admin SDK JSON path for direct desktop FCM v1 push
}

// DefaultConnectConfig returns safe defaults (OFF by default!).
func DefaultConnectConfig() ConnectConfig {
	return ConnectConfig{
		Enabled:            false,
		RelayURL:           DefaultConnectRelayURL,
		PreferredPort:      DefaultConnectPort,
		AllowLAN:           true,
		AllowTailscale:     true,
		AllowRelay:         true,
		RequireConfirmCode: false,
		PrivacyPushMode:    false,
	}
}

// NormalizeConnectConfig fills sensible defaults without forcibly enabling the feature.
func NormalizeConnectConfig(in *ConnectConfig) ConnectConfig {
	def := DefaultConnectConfig()
	if in == nil {
		return def
	}
	out := *in
	out.HostName = strings.TrimSpace(out.HostName)
	out.RelayURL = strings.TrimRight(strings.TrimSpace(out.RelayURL), "/")
	if out.RelayURL == "" {
		out.RelayURL = def.RelayURL
	}
	if out.PreferredPort < 1024 || out.PreferredPort > 65535 {
		out.PreferredPort = def.PreferredPort
	}
	out.WebhookPushURL = strings.TrimSpace(out.WebhookPushURL)
	out.FCMServiceAccountPath = strings.TrimSpace(out.FCMServiceAccountPath)
	return out
}

// EffectiveConnectConfig returns normalized ConnectConfig on AppSettings.
func (s AppSettings) EffectiveConnectConfig() ConnectConfig {
	return NormalizeConnectConfig(s.Connect)
}

// ConnectHostIdentity persists the desktop's self-certifying Ed25519 identity across restarts/upgrades.
type ConnectHostIdentity struct {
	HostID     string    `json:"hostId"`
	PubKeyB64  string    `json:"pubKey"`
	PrivKeyB64 string    `json:"privKey"`
	CreatedAt  time.Time `json:"createdAt"`
}

// PairedMobileDevice represents an authorized StarHelm Connect peer (mobile device or same-space desktop peer)
// bound via Ed25519 public key.
type PairedMobileDevice struct {
	ID               string     `json:"id"`
	DevicePubKey     string     `json:"devicePubKey"`
	Fingerprint      string     `json:"fingerprint"`
	Name             string     `json:"name"`
	Platform         string     `json:"platform"` // ios | android | web | desktop
	Role             string     `json:"role,omitempty"` // "" / "mobile" | "desktop_peer"
	SpaceID          string     `json:"spaceId,omitempty"`
	HostID           string     `json:"hostId,omitempty"` // set when role == desktop_peer
	AccountID        string     `json:"accountId,omitempty"`
	PushToken        string     `json:"pushToken,omitempty"`
	PushChannel      string     `json:"pushChannel,omitempty"` // apns | fcm | webhook | none
	NotifyCheckpoint bool       `json:"notifyCheckpoint"`
	NotifyDone       bool       `json:"notifyDone"`
	NotifyCodeReview bool       `json:"notifyCodeReview"`
	DNDStart         string     `json:"dndStart,omitempty"`
	DNDEnd           string     `json:"dndEnd,omitempty"`
	PairedAt         time.Time  `json:"pairedAt"`
	LastSeenAt       *time.Time `json:"lastSeenAt,omitempty"`
	Online           bool       `json:"online,omitempty"`
}

// PendingPairApproval represents an in-flight pairing request awaiting desktop 6-digit visual confirmation.
type PendingPairApproval struct {
	ID           string    `json:"id"`
	DeviceName   string    `json:"deviceName"`
	Platform     string    `json:"platform"`
	Fingerprint  string    `json:"fingerprint"`
	ConfirmCode6 string    `json:"confirmCode6"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

// ConnectStatus reports live desktop-side StarHelm Connect connectivity for Settings UI & Snapshot.
type ConnectStatus struct {
	Enabled            bool                  `json:"enabled"`
	HostID             string                `json:"hostId,omitempty"`
	HostName           string                `json:"hostName,omitempty"`
	LANURL             string                `json:"lanUrl,omitempty"`
	LANReachable       bool                  `json:"lanReachable"`
	TailscaleURL       string                `json:"tailscaleUrl,omitempty"`
	TailscaleReachable bool                  `json:"tailscaleReachable"`
	RelayURL           string                `json:"relayUrl,omitempty"`
	RelayEndpointURL   string                `json:"relayEndpointUrl,omitempty"`
	RelayConnected     bool                  `json:"relayConnected"`
	RelayError         string                `json:"relayError,omitempty"`
	OnlineDevices      int                   `json:"onlineDevices"`
	PairedDevices      []PairedMobileDevice  `json:"pairedDevices"`
	PendingApproval    *PendingPairApproval  `json:"pendingApproval,omitempty"`
}

// ConnectPairingSession contains a freshly generated 3-minute QR code payload for Desktop Settings UI.
type ConnectPairingSession struct {
	PairURI      string    `json:"pairUri"`
	QRDataURL    string    `json:"qrDataUrl"`
	HostID       string    `json:"hostId"`
	ExpiresAt    time.Time `json:"expiresAt"`
	RequireCode6 bool      `json:"requireCode6"`
}
