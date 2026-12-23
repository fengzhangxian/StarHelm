package connectproto

import "encoding/json"

// RouteKind identifies how a mobile client reaches a StarHelm desktop host.
type RouteKind string

const (
	RouteLAN       RouteKind = "lan"
	RouteTailscale RouteKind = "tailscale"
	RouteRelay     RouteKind = "relay"
)

// RouteCandidate describes one reachable endpoint for a desktop host.
type RouteCandidate struct {
	Kind     RouteKind `json:"kind"`               // lan | tailscale | relay
	BaseURL  string    `json:"baseUrl"`            // e.g. http://192.168.1.25:19876 or https://relay.example.com/h/<hostId>
	Priority int       `json:"priority,omitempty"` // lower = higher priority (1=lan, 2=tailscale, 3=relay)
}

// HostChallengePayload is sent by Relay to Desktop immediately after WebSocket open.
type HostChallengePayload struct {
	Challenge    string `json:"challenge"`
	ServerTimeMs int64  `json:"serverTimeMs"`
}

// HostAuthPayload is sent by Desktop to Relay to self-certify ownership of hostId = DeriveHostID(hostPubKey).
type HostAuthPayload struct {
	HostPubKeyB64 string `json:"hostPubKey"`
	HostName      string `json:"hostName"`
	TsMs          int64  `json:"tsMs"`
	SignatureB64  string `json:"signature"`
}

// HostAuthResult is sent by Relay after verifying Desktop's self-certifying signature.
type HostAuthResult struct {
	OK           bool   `json:"ok"`
	HostID       string `json:"hostId,omitempty"`
	RelayBaseURL string `json:"relayBaseUrl,omitempty"`
	Error        string `json:"error,omitempty"`
	ServerTimeMs int64  `json:"serverTimeMs"`
}

// ControlMessage flows over yamux stream #1 from Desktop -> Relay (routes, authorized keys, pairing hash, push).
type ControlMessage struct {
	Type string          `json:"type"` // sync_state | push_dispatch | ping | pong
	Data json.RawMessage `json:"data,omitempty"`
}

// HostSyncState carries Desktop's current candidate routes, authorized device public keys (never secrets),
// and optional active pairing slot hash for 5G/isolated-Wi-Fi first-time pairing.
type HostSyncState struct {
	HostName             string           `json:"hostName"`
	Routes               []RouteCandidate `json:"routes"`
	AuthorizedDevicePubs []string         `json:"authorizedDevicePubs"` // base64url Ed25519 pubkeys
	PairCodeHash         string           `json:"pairCodeHash,omitempty"`
	PairExpiresAtMs      int64            `json:"pairExpiresAtMs,omitempty"`
}

// RelayRoutesResponse is returned by GET /v1/hosts/{hostId}/routes after edge Ed25519 verification.
type RelayRoutesResponse struct {
	HostID       string           `json:"hostId"`
	HostName     string           `json:"hostName,omitempty"`
	Online       bool             `json:"online"`
	Routes       []RouteCandidate `json:"routes"`
	ServerTimeMs int64            `json:"serverTimeMs"`
}

// QRPairingPayload is encoded inside the desktop pairing QR code (`starhelm://pair?v=1&d=<base64url(json)>`).
type QRPairingPayload struct {
	V             int              `json:"v"`
	HostID        string           `json:"hostId"`
	HostName      string           `json:"hostName"`
	HostPubKey    string           `json:"hostPubKey"`    // 32B Ed25519 pubkey base64url
	PairX25519Pub string           `json:"pairX25519Pub"` // 32B ephemeral X25519 pubkey base64url
	PairCode      string           `json:"pairCode"`      // single-use 3-min secret
	RelayURL      string           `json:"relayUrl,omitempty"`
	Routes        []RouteCandidate `json:"routes"`
	ExpiresAtMs   int64            `json:"expiresAtMs"`
	RequireCode6  bool             `json:"requireCode6,omitempty"`
}

// PairRequestEnvelope wraps an E2EE-encrypted /pair request body.
type PairRequestEnvelope struct {
	HostID        string `json:"hostId"`
	DevicePubKey  string `json:"devicePubKey"`
	ClientXPubB64 string `json:"clientXPub"`
	NonceB64      string `json:"nonce"`
	CiphertextB64 string `json:"ciphertext"`
}

// PairRequestBody is the decrypted plaintext inside PairRequestEnvelope.
type PairRequestBody struct {
	PairCode       string `json:"pairCode"`
	DeviceName     string `json:"deviceName"`
	Platform       string `json:"platform"` // ios | android | web
	DevicePubKey   string `json:"devicePubKey"`
	ClientXPubB64  string `json:"clientXPub"`
	TsMs           int64  `json:"tsMs"`
	Nonce          string `json:"nonce"`
	SignatureB64   string `json:"signature"` // Ed25519(hostId|pairCode|devicePubKey|clientXPub|tsMs|nonce)
	AccountID      string `json:"accountId,omitempty"`
}

// PairResponseBody is returned by Desktop after accepting or queuing a pairing request.
type PairResponseBody struct {
	Status          string `json:"status"` // paired | pending_confirm | rejected
	DeviceID        string `json:"deviceId,omitempty"`
	HostID          string `json:"hostId"`
	HostName        string `json:"hostName"`
	HostPubKey      string `json:"hostPubKey"`
	ConfirmCode6    string `json:"confirmCode6,omitempty"`
	HostSigB64      string `json:"hostSignature,omitempty"`
	ServerTimeMs    int64  `json:"serverTimeMs"`
	Error           string `json:"error,omitempty"`
}

// HandshakeRequest establishes a 1-hour E2EE session between an already-paired Mobile device and Desktop.
type HandshakeRequest struct {
	HostID        string `json:"hostId"`
	DevicePubKey  string `json:"devicePubKey"`
	ClientXPubB64 string `json:"clientXPub"`
	TsMs          int64  `json:"tsMs"`
	Nonce         string `json:"nonce"`
	SignatureB64  string `json:"signature"` // Ed25519(hostId|devicePubKey|clientXPub|tsMs|nonce)
	BindReqNonce  bool   `json:"bindReqNonce,omitempty"`
	Purpose       string `json:"purpose,omitempty"` // "" (shared/rpc) | "ws" (dedicated desktop peer live stream)
}

// HandshakeResponse completes X25519 key agreement and issues a DPoP-bound 1-hour session token.
type HandshakeResponse struct {
	SessionID     string `json:"sessionId"`
	Token         string `json:"token"`
	HostXPubB64   string `json:"hostXPub"`
	HostSigB64    string `json:"hostSignature"` // Ed25519(transcriptHash)
	ExpiresAtMs   int64  `json:"expiresAtMs"`
	ServerTimeMs  int64  `json:"serverTimeMs"`
	BindReqNonce  bool   `json:"bindReqNonce,omitempty"`
	DualSession   bool   `json:"dualSession,omitempty"` // true when host isolates desktop peer "ws" and RPC sessions
}

// EncryptedHTTPEnvelope wraps an AES-256-GCM encrypted HTTP RPC request or response.
type EncryptedHTTPEnvelope struct {
	SessionID     string `json:"sessionId"`
	TsMs          int64  `json:"tsMs"`
	NonceB64      string `json:"nonce"`
	CiphertextB64 string `json:"ciphertext"`
}

// EncryptedWSFrame wraps one AES-256-GCM encrypted WebSocket message with strict monotonic sequence counter.
type EncryptedWSFrame struct {
	Seq           uint64 `json:"seq"`
	CiphertextB64 string `json:"ciphertext"`
}

// MobileRPCRequest is the decrypted payload of a mobile -> desktop RPC call.
type MobileRPCRequest struct {
	Action          string          `json:"action"`
	Payload         json.RawMessage `json:"payload,omitempty"`
	ClientRequestID string          `json:"clientRequestId,omitempty"` // 5-min write idempotency key
}

// MobileRPCResponse is the decrypted payload returned by desktop -> mobile.
type MobileRPCResponse struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

// MobileWSEvent is a decrypted server-to-client push event carrying a monotonic event seq.
type MobileWSEvent struct {
	Seq     uint64 `json:"seq"`
	Type    string `json:"type"` // event | ping | pong | revoked | resync_required
	Event   string `json:"event,omitempty"`
	Payload any    `json:"payload,omitempty"`
	TsMs    int64  `json:"tsMs"`
}

// PushRegisterRequest registers or updates a paired phone's push token and notification preferences.
type PushRegisterRequest struct {
	PushToken        string `json:"pushToken"`
	Platform         string `json:"platform"`    // ios | android
	PushChannel      string `json:"pushChannel"` // apns | fcm | webhook | none
	NotifyCheckpoint bool   `json:"notifyCheckpoint"`
	NotifyDone       bool   `json:"notifyDone"`
	NotifyCodeReview bool   `json:"notifyCodeReview"`
	DNDStart         string `json:"dndStart,omitempty"`
	DNDEnd           string `json:"dndEnd,omitempty"`
}

// RelayPushDispatchRequest is sent by Desktop -> Relay over stream #1 when an important event occurs.
type RelayPushDispatchRequest struct {
	SpaceID       string `json:"spaceId,omitempty"`
	HostID        string `json:"hostId"`
	HostName      string `json:"hostName,omitempty"`
	DeviceID      string `json:"deviceId"`
	Platform      string `json:"platform"`    // ios | android
	PushChannel   string `json:"pushChannel"` // apns | fcm | webhook
	PushToken     string `json:"pushToken"`
	WebhookURL    string `json:"webhookUrl,omitempty"`
	EventType     string `json:"eventType"`   // checkpoint | task_done | task_failed | code_review | task_incoming | widget_sync
	TargetType    string `json:"targetType"`  // task | codereview
	TargetID      string `json:"targetId"`
	SyncKey       string `json:"syncKey,omitempty"`
	Title         string `json:"title"`
	Body          string `json:"body"`
	Silent        bool   `json:"silent,omitempty"`
}

// ClockSkewErrorBody is returned with HTTP 401 when client/server clocks drift > 60s.
type ClockSkewErrorBody struct {
	Error        string `json:"error"`
	Code         string `json:"code"` // clock_skew
	ServerTimeMs int64  `json:"serverTimeMs"`
}
