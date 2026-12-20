package connectproto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// Direction bytes for strictly distinct directional AES-256-GCM counter nonces.
	DirClientToServer byte = 0x01
	DirServerToClient byte = 0x02

	// MaxClockSkewMs bounds acceptable timestamp drift before returning clock_skew.
	MaxClockSkewMs int64 = 60_000

	// MaxFramePayloadBytes caps each encrypted frame to keep mobile UI threads responsive.
	MaxFramePayloadBytes = 256 * 1024

	// MaxHTTPBodyBytes caps relay & bridge encrypted HTTP request bodies (handles <=2MB compressed image + overhead).
	MaxHTTPBodyBytes = 4 * 1024 * 1024

	// ProtocolVersion identifies wire format compatibility between desktop, relay, and mobile.
	ProtocolVersion = 1
)

var (
	ErrClockSkew        = errors.New("clock skew exceeds allowed window")
	ErrReplayDetected   = errors.New("replayed nonce detected")
	ErrInvalidSignature = errors.New("invalid ed25519 signature")
	ErrDecryptFailed    = errors.New("aes-gcm decryption failed")
	ErrInvalidNonce     = errors.New("invalid or out-of-order nonce")
)

var b32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// DeriveHostID derives a self-certifying 16-char lowercase base32 host ID from a 32-byte Ed25519 public key.
// Because hostId is cryptographically bound to hostPubKey, no other actor can hijack it on a stateless relay.
func DeriveHostID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return strings.ToLower(b32NoPad.EncodeToString(sum[:]))[:16]
}

// PubKeyFingerprint returns a stable lowercase hex SHA-256 fingerprint of an Ed25519 public key.
func PubKeyFingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}

// EncodeB64 encodes raw bytes using unpadded URL-safe base64.
func EncodeB64(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeB64 decodes unpadded URL-safe base64 (also tolerates standard/padded base64).
func DecodeB64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty base64")
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

// GenerateEd25519Keypair creates a fresh Ed25519 identity keypair.
func GenerateEd25519Keypair() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	return ed25519.GenerateKey(rand.Reader)
}

// GenerateX25519Keypair creates a fresh ephemeral X25519 keypair.
func GenerateX25519Keypair() (*ecdh.PrivateKey, error) {
	return ecdh.X25519().GenerateKey(rand.Reader)
}

// RandomToken returns n cryptographically secure random bytes encoded in base64url.
func RandomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return EncodeB64(buf), nil
}

// PairCodeHash returns lowercase hex SHA-256 of a one-time pairCode (safe to upload to relay).
func PairCodeHash(pairCode string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(pairCode)))
	return hex.EncodeToString(sum[:])
}

// ComputePairProof computes HMAC-SHA256(SHA-256(pairCode), "starhelm-pair|hostId|devicePub|ts|nonce")
// so the relay can gate one-time /pair requests without ever seeing the plaintext pairCode.
func ComputePairProof(pairCodeHashHex, hostID, devicePubB64 string, tsMs int64, nonce string) string {
	key, err := hex.DecodeString(strings.TrimSpace(pairCodeHashHex))
	if err != nil {
		key = []byte(pairCodeHashHex)
	}
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "starhelm-pair|%s|%s|%d|%s", hostID, devicePubB64, tsMs, nonce)
	return EncodeB64(mac.Sum(nil))
}

// VerifyPairProof verifies the relay edge pairing proof in constant time.
func VerifyPairProof(pairCodeHashHex, hostID, devicePubB64 string, tsMs int64, nonce, proof string) bool {
	expected := ComputePairProof(pairCodeHashHex, hostID, devicePubB64, tsMs, nonce)
	return hmac.Equal([]byte(expected), []byte(strings.TrimSpace(proof)))
}

// ConfirmCode6 derives a deterministic 6-digit visual confirmation code shown on both Desktop and Mobile.
func ConfirmCode6(hostPub, devicePub ed25519.PublicKey, pairCode string) string {
	h := sha256.New()
	h.Write([]byte("starhelm-confirm-v1|"))
	h.Write(hostPub)
	h.Write(devicePub)
	h.Write([]byte(strings.TrimSpace(pairCode)))
	sum := h.Sum(nil)
	v := binary.BigEndian.Uint32(sum[:4]) % 1_000_000
	return fmt.Sprintf("%06d", v)
}

// EdgeAuthMessage formats the canonical signing payload for relay edge auth.
func EdgeAuthMessage(hostID string, tsMs int64, nonce string) []byte {
	return []byte(fmt.Sprintf("starhelm-edge-v1|%s|%d|%s", hostID, tsMs, nonce))
}

// SignEdgeAuth signs a relay edge authentication header with the device Ed25519 private key.
func SignEdgeAuth(priv ed25519.PrivateKey, hostID string, tsMs int64, nonce string) string {
	sig := ed25519.Sign(priv, EdgeAuthMessage(hostID, tsMs, nonce))
	return EncodeB64(sig)
}

// VerifyEdgeAuth verifies an Ed25519 relay edge signature.
func VerifyEdgeAuth(pub ed25519.PublicKey, hostID string, tsMs int64, nonce, sigB64 string) error {
	sig, err := DecodeB64(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return ErrInvalidSignature
	}
	if !ed25519.Verify(pub, EdgeAuthMessage(hostID, tsMs, nonce), sig) {
		return ErrInvalidSignature
	}
	return nil
}

// HostChallengeMessage formats the canonical signing payload for desktop self-certifying relay login.
func HostChallengeMessage(challenge string, tsMs int64) []byte {
	return []byte(fmt.Sprintf("starhelm-host-auth-v1|%s|%d", challenge, tsMs))
}

// HandshakeTranscriptHash computes SHA-256 over the full handshake context so both directional keys
// and signatures are cryptographically bound to both identities, ephemeral keys, and nonce.
func HandshakeTranscriptHash(hostID string, hostPub, devicePub ed25519.PublicKey, clientXPub, hostXPub []byte, tsMs int64, nonce string) []byte {
	return HandshakeTranscriptHashWithFlags(hostID, hostPub, devicePub, clientXPub, hostXPub, tsMs, nonce, false)
}

// HandshakeTranscriptHashWithFlags computes SHA-256 over the full handshake context including
// negotiated protocol flags. When bindReqNonce is false, the bytes are identical to
// HandshakeTranscriptHash for full backward compatibility with older peers. When bindReqNonce is
// true, "|bindReqNonce=1" is appended so both hostSignature and HKDF-derived session keys
// cryptographically authenticate the negotiated flag.
func HandshakeTranscriptHashWithFlags(hostID string, hostPub, devicePub ed25519.PublicKey, clientXPub, hostXPub []byte, tsMs int64, nonce string, bindReqNonce bool) []byte {
	h := sha256.New()
	h.Write([]byte("starhelm-hs-v1|"))
	h.Write([]byte(hostID))
	h.Write([]byte("|"))
	h.Write(hostPub)
	h.Write(devicePub)
	h.Write(clientXPub)
	h.Write(hostXPub)
	fmt.Fprintf(h, "|%d|%s", tsMs, nonce)
	if bindReqNonce {
		h.Write([]byte("|bindReqNonce=1"))
	}
	return h.Sum(nil)
}

// DeriveSessionKeys derives strictly independent directional AES-256-GCM keys via HKDF-SHA256.
func DeriveSessionKeys(sharedSecret, transcriptHash []byte) (c2sKey, s2cKey []byte, err error) {
	c2sKey, err = hkdf.Key(sha256.New, sharedSecret, transcriptHash, "starhelm-e2ee-c2s-v1", 32)
	if err != nil {
		return nil, nil, err
	}
	s2cKey, err = hkdf.Key(sha256.New, sharedSecret, transcriptHash, "starhelm-e2ee-s2c-v1", 32)
	if err != nil {
		return nil, nil, err
	}
	return c2sKey, s2cKey, nil
}

// CounterNonce builds a deterministic 12-byte GCM nonce [dir, 0, 0, 0, uint64_be(seq)].
func CounterNonce(dir byte, seq uint64) []byte {
	n := make([]byte, 12)
	n[0] = dir
	binary.BigEndian.PutUint64(n[4:], seq)
	return n
}

// RandomNonce96 returns 12 cryptographically random bytes for per-request HTTP GCM encryption.
func RandomNonce96() ([]byte, error) {
	n := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, n); err != nil {
		return nil, err
	}
	return n, nil
}

// NewAESGCMAEAD builds a reusable AES-GCM cipher.AEAD so hot paths avoid re-expanding
// the AES key schedule and GCM H-table on every frame or chunk.
func NewAESGCMAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// EncryptWithAEAD encrypts plaintext with a pre-built cipher.AEAD and optional AAD.
func EncryptWithAEAD(aead cipher.AEAD, nonce, plaintext, aad []byte) ([]byte, error) {
	if aead == nil {
		return nil, errors.New("nil aead")
	}
	if len(nonce) != aead.NonceSize() {
		return nil, ErrInvalidNonce
	}
	return aead.Seal(nil, nonce, plaintext, aad), nil
}

// DecryptWithAEAD decrypts ciphertext with a pre-built cipher.AEAD and optional AAD.
func DecryptWithAEAD(aead cipher.AEAD, nonce, ciphertext, aad []byte) ([]byte, error) {
	if aead == nil {
		return nil, ErrDecryptFailed
	}
	if len(nonce) != aead.NonceSize() {
		return nil, ErrInvalidNonce
	}
	pt, err := aead.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	return pt, nil
}

// EncryptAESGCM encrypts plaintext with AES-256-GCM and optional AAD.
func EncryptAESGCM(key, nonce, plaintext, aad []byte) ([]byte, error) {
	gcm, err := NewAESGCMAEAD(key)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(nil, nonce, plaintext, aad), nil
}

// DecryptAESGCM decrypts AES-256-GCM ciphertext with optional AAD.
func DecryptAESGCM(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	gcm, err := NewAESGCMAEAD(key)
	if err != nil {
		return nil, err
	}
	pt, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	return pt, nil
}

// EncryptPairPayload encrypts the /pair body end-to-end using an ephemeral X25519 key against
// the desktop's pairing X25519 public key from the QR code (so even LAN Wi-Fi sniffers cannot see pairCode).
func EncryptPairPayload(hostPairXPubBytes []byte, hostID string, plaintext []byte) (clientXPubB64, nonceB64, ctB64 string, err error) {
	hostPairXPub, err := ecdh.X25519().NewPublicKey(hostPairXPubBytes)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid host pair x25519 pubkey: %w", err)
	}
	ephemPriv, err := GenerateX25519Keypair()
	if err != nil {
		return "", "", "", err
	}
	shared, err := ephemPriv.ECDH(hostPairXPub)
	if err != nil {
		return "", "", "", err
	}
	salt := sha256.Sum256(append(append([]byte("starhelm-pair-e2ee-v1|"+hostID+"|"), ephemPriv.PublicKey().Bytes()...), hostPairXPubBytes...))
	key, err := hkdf.Key(sha256.New, shared, salt[:], "starhelm-pair-key-v1", 32)
	if err != nil {
		return "", "", "", err
	}
	nonce, err := RandomNonce96()
	if err != nil {
		return "", "", "", err
	}
	ct, err := EncryptAESGCM(key, nonce, plaintext, []byte(hostID))
	if err != nil {
		return "", "", "", err
	}
	return EncodeB64(ephemPriv.PublicKey().Bytes()), EncodeB64(nonce), EncodeB64(ct), nil
}

// DecryptPairPayload decrypts a /pair E2EE payload using the desktop's pairing X25519 private key.
func DecryptPairPayload(hostPairXPriv *ecdh.PrivateKey, hostID, clientXPubB64, nonceB64, ctB64 string) ([]byte, error) {
	clientXPubBytes, err := DecodeB64(clientXPubB64)
	if err != nil {
		return nil, err
	}
	clientXPub, err := ecdh.X25519().NewPublicKey(clientXPubBytes)
	if err != nil {
		return nil, err
	}
	nonce, err := DecodeB64(nonceB64)
	if err != nil || len(nonce) != 12 {
		return nil, ErrInvalidNonce
	}
	ct, err := DecodeB64(ctB64)
	if err != nil {
		return nil, err
	}
	shared, err := hostPairXPriv.ECDH(clientXPub)
	if err != nil {
		return nil, err
	}
	salt := sha256.Sum256(append(append([]byte("starhelm-pair-e2ee-v1|"+hostID+"|"), clientXPubBytes...), hostPairXPriv.PublicKey().Bytes()...))
	key, err := hkdf.Key(sha256.New, shared, salt[:], "starhelm-pair-key-v1", 32)
	if err != nil {
		return nil, err
	}
	return DecryptAESGCM(key, nonce, ct, []byte(hostID))
}

const (
	maxReplayGuardEntries = 65536
	replayGuardMinGCGapMs = 5000
)

// ReplayGuard enforces a +/- windowMs timestamp window and bounded nonce deduplication.
type ReplayGuard struct {
	mu       sync.Mutex
	windowMs int64
	seen     map[string]int64
	lastGC   int64
}

func NewReplayGuard(windowMs int64) *ReplayGuard {
	if windowMs <= 0 {
		windowMs = MaxClockSkewMs
	}
	return &ReplayGuard{
		windowMs: windowMs,
		seen:     make(map[string]int64),
	}
}

// ValidateClock checks timestamp skew statelessly WITHOUT inserting into g.seen.
// Call this before authentication/signature checks so unauthenticated callers cannot
// fill the replay table.
func (g *ReplayGuard) ValidateClock(nowMs, tsMs int64) error {
	if math.Abs(float64(nowMs-tsMs)) > float64(g.windowMs) {
		return ErrClockSkew
	}
	return nil
}

// Check validates timestamp skew and ensures nonce has not been seen inside the replay window.
func (g *ReplayGuard) Check(tsMs int64, nonce string) error {
	return g.CheckAt(time.Now().UnixMilli(), tsMs, nonce)
}

func (g *ReplayGuard) CheckAt(nowMs, tsMs int64, nonce string) error {
	if err := g.ValidateClock(nowMs, tsMs); err != nil {
		return err
	}
	nonce = strings.TrimSpace(nonce)
	if len(nonce) < 8 || len(nonce) > 128 {
		return ErrInvalidNonce
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastGC == 0 {
		g.lastGC = nowMs
	}
	if nowMs-g.lastGC > g.windowMs ||
		(len(g.seen) > 4096 && nowMs-g.lastGC >= replayGuardMinGCGapMs) ||
		len(g.seen) >= maxReplayGuardEntries {
		cutoff := nowMs - g.windowMs*2
		for k, exp := range g.seen {
			if exp < cutoff {
				delete(g.seen, k)
			}
		}
		g.lastGC = nowMs
	}
	if _, exists := g.seen[nonce]; exists {
		return ErrReplayDetected
	}
	if len(g.seen) >= maxReplayGuardEntries {
		// Evict oldest ~10% entries by timestamp so legitimate traffic is never globally locked out.
		type seenItem struct {
			k  string
			ts int64
		}
		items := make([]seenItem, 0, len(g.seen))
		for k, ts := range g.seen {
			items = append(items, seenItem{k: k, ts: ts})
		}
		sort.Slice(items, func(i, j int) bool {
			return items[i].ts < items[j].ts
		})
		evictCount := len(items) / 10
		if evictCount < 1 {
			evictCount = 1
		}
		for i := 0; i < evictCount; i++ {
			delete(g.seen, items[i].k)
		}
	}
	g.seen[nonce] = tsMs
	return nil
}
