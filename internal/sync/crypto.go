package sync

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
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

var spaceB32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// SpaceRootKeys holds the root identity derived deterministically from a 256-bit root seed (24-word phrase).
// Routine devices do NOT persist SpaceSignPriv or RecoveryXPriv on disk; they only keep SpaceSignPub and RecoveryXPub.
type SpaceRootKeys struct {
	SpaceID        string
	SpaceSignPub   ed25519.PublicKey
	SpaceSignPriv  ed25519.PrivateKey
	RecoveryXPub   *ecdh.PublicKey
	RecoveryXPriv  *ecdh.PrivateKey
}

// EpochSubkeys holds purpose-separated AES-256 / HMAC keys derived from EpochMasterKey + spaceId + epoch.
// LeasePathKey (and MetaKey) is derived WITHOUT epoch so same-key epoch increments preserve lease paths.
type EpochSubkeys struct {
	OpsKey       []byte
	BlobKey      []byte
	LeaseKey     []byte
	MetaKey      []byte
	LeasePathKey []byte
	CredKey      []byte

	OpsAEAD   cipher.AEAD
	BlobAEAD  cipher.AEAD
	LeaseAEAD cipher.AEAD
}

type subkeyCacheKey struct {
	spaceID   string
	epoch     int
	keyDigest [32]byte
}

const maxSubkeyCacheEntries = 128

var (
	subkeyCacheMu sync.RWMutex
	subkeyCache   = make(map[subkeyCacheKey]*EpochSubkeys, 32)
)

// DeriveLeasePathKey derives an epoch-independent HMAC key from (epochMasterKey, spaceID)
// so same-key epoch bumps (e.g. ApproveJoinMember) never change lease object paths.
func DeriveLeasePathKey(epochMasterKey []byte, spaceID string) ([]byte, error) {
	if len(epochMasterKey) != 32 {
		return nil, errors.New("sync: epoch master key must be 32 bytes")
	}
	return hkdf.Key(sha256.New, epochMasterKey, []byte("starhelm-sync-lease-path-v1|"+spaceID), "lease_path", 32)
}

// DeriveSpaceID derives the canonical 20-char lowercase base32 spaceId from SpacePubKey.
func DeriveSpaceID(spacePub ed25519.PublicKey) string {
	sum := sha256.Sum256(spacePub)
	return strings.ToLower(spaceB32.EncodeToString(sum[:]))[:20]
}

// DeriveSpaceRootKeys deterministically derives SpaceEd25519Keypair, SpaceRecoveryX25519Keypair, and spaceId from a 32-byte root seed.
func DeriveSpaceRootKeys(rootSeed []byte) (*SpaceRootKeys, error) {
	if len(rootSeed) != 32 {
		return nil, fmt.Errorf("sync: root seed must be 32 bytes, got %d", len(rootSeed))
	}
	edSeed, err := hkdf.Key(sha256.New, rootSeed, []byte("starhelm-space-root-v1"), "ed25519-sign", ed25519.SeedSize)
	if err != nil {
		return nil, err
	}
	signPriv := ed25519.NewKeyFromSeed(edSeed)
	signPub := signPriv.Public().(ed25519.PublicKey)

	xSeed, err := hkdf.Key(sha256.New, rootSeed, []byte("starhelm-space-root-v1"), "x25519-recovery", 32)
	if err != nil {
		return nil, err
	}
	recPriv, err := ecdh.X25519().NewPrivateKey(xSeed)
	if err != nil {
		return nil, err
	}
	return &SpaceRootKeys{
		SpaceID:       DeriveSpaceID(signPub),
		SpaceSignPub:  signPub,
		SpaceSignPriv: signPriv,
		RecoveryXPub:  recPriv.PublicKey(),
		RecoveryXPriv: recPriv,
	}, nil
}

// DeriveDeviceX25519Key deterministically derives a device's static X25519 key-wrapping keypair from its Ed25519 private key seed.
func DeriveDeviceX25519Key(edPriv ed25519.PrivateKey) (*ecdh.PrivateKey, error) {
	if len(edPriv) != ed25519.PrivateKeySize {
		return nil, errors.New("sync: invalid ed25519 private key")
	}
	xSeed, err := hkdf.Key(sha256.New, edPriv.Seed(), []byte("starhelm-device-x25519-v1"), "key-wrap", 32)
	if err != nil {
		return nil, err
	}
	return ecdh.X25519().NewPrivateKey(xSeed)
}

// GenerateEpochMasterKey creates a fresh random 256-bit EpochMasterKey.
func GenerateEpochMasterKey() ([]byte, error) {
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	return key, nil
}

// DeriveEpochSubkeys derives purpose-separated subkeys bound to spaceId and epoch
// (with epoch-independent LeasePathKey / MetaKey and bounded memoization).
func DeriveEpochSubkeys(epochMasterKey []byte, spaceID string, epoch int) (*EpochSubkeys, error) {
	if len(epochMasterKey) != 32 {
		return nil, errors.New("sync: epoch master key must be 32 bytes")
	}
	ck := subkeyCacheKey{
		spaceID:   spaceID,
		epoch:     epoch,
		keyDigest: sha256.Sum256(epochMasterKey),
	}
	subkeyCacheMu.RLock()
	if cached, ok := subkeyCache[ck]; ok {
		subkeyCacheMu.RUnlock()
		return cached, nil
	}
	subkeyCacheMu.RUnlock()

	salt := []byte(fmt.Sprintf("starhelm-sync-epoch-v1|%s|%d", spaceID, epoch))
	derive := func(purpose string) ([]byte, error) {
		return hkdf.Key(sha256.New, epochMasterKey, salt, purpose, 32)
	}
	opsKey, err := derive("ops_key")
	if err != nil {
		return nil, err
	}
	blobKey, err := derive("blob_key")
	if err != nil {
		return nil, err
	}
	leaseKey, err := derive("lease_key")
	if err != nil {
		return nil, err
	}
	leasePathKey, err := DeriveLeasePathKey(epochMasterKey, spaceID)
	if err != nil {
		return nil, err
	}
	credKey, err := derive("cred_key")
	if err != nil {
		return nil, err
	}
	opsAEAD, err := connectproto.NewAESGCMAEAD(opsKey)
	if err != nil {
		return nil, err
	}
	blobAEAD, err := connectproto.NewAESGCMAEAD(blobKey)
	if err != nil {
		return nil, err
	}
	leaseAEAD, err := connectproto.NewAESGCMAEAD(leaseKey)
	if err != nil {
		return nil, err
	}
	sub := &EpochSubkeys{
		OpsKey:       opsKey,
		BlobKey:      blobKey,
		LeaseKey:     leaseKey,
		MetaKey:      leasePathKey,
		LeasePathKey: leasePathKey,
		CredKey:      credKey,
		OpsAEAD:      opsAEAD,
		BlobAEAD:     blobAEAD,
		LeaseAEAD:    leaseAEAD,
	}

	subkeyCacheMu.Lock()
	if len(subkeyCache) >= maxSubkeyCacheEntries {
		clear(subkeyCache)
	}
	subkeyCache[ck] = sub
	subkeyCacheMu.Unlock()
	return sub, nil
}

// WrapEpochKey encrypts epochMasterKey to a recipient's X25519 public key (member or SpaceRecoveryX25519PubKey).
func WrapEpochKey(epochMasterKey []byte, recipientXPubBytes []byte, spaceID string, epoch int) (domain.WrappedEpochKey, error) {
	recipientPub, err := ecdh.X25519().NewPublicKey(recipientXPubBytes)
	if err != nil {
		return domain.WrappedEpochKey{}, fmt.Errorf("sync: invalid recipient x25519 pub: %w", err)
	}
	ephPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return domain.WrappedEpochKey{}, err
	}
	shared, err := ephPriv.ECDH(recipientPub)
	if err != nil {
		return domain.WrappedEpochKey{}, err
	}
	aad := []byte(fmt.Sprintf("starhelm-wrap-v1|%s|%d", spaceID, epoch))
	wrapKey, err := hkdf.Key(sha256.New, shared, aad, "wrap-aes256gcm", 32)
	if err != nil {
		return domain.WrappedEpochKey{}, err
	}
	block, err := aes.NewCipher(wrapKey)
	if err != nil {
		return domain.WrappedEpochKey{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return domain.WrappedEpochKey{}, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return domain.WrappedEpochKey{}, err
	}
	ct := gcm.Seal(nil, nonce, epochMasterKey, aad)
	return domain.WrappedEpochKey{
		EphemeralXPub: connectproto.EncodeB64(ephPriv.PublicKey().Bytes()),
		Nonce:         connectproto.EncodeB64(nonce),
		Ciphertext:    connectproto.EncodeB64(ct),
	}, nil
}

// UnwrapEpochKey decrypts a WrappedEpochKey using the recipient's X25519 private key.
func UnwrapEpochKey(w domain.WrappedEpochKey, recipientXPriv *ecdh.PrivateKey, spaceID string, epoch int) ([]byte, error) {
	ephPubBytes, err := connectproto.DecodeB64(w.EphemeralXPub)
	if err != nil {
		return nil, err
	}
	ephPub, err := ecdh.X25519().NewPublicKey(ephPubBytes)
	if err != nil {
		return nil, err
	}
	nonce, err := connectproto.DecodeB64(w.Nonce)
	if err != nil {
		return nil, err
	}
	ct, err := connectproto.DecodeB64(w.Ciphertext)
	if err != nil {
		return nil, err
	}
	shared, err := recipientXPriv.ECDH(ephPub)
	if err != nil {
		return nil, err
	}
	aad := []byte(fmt.Sprintf("starhelm-wrap-v1|%s|%d", spaceID, epoch))
	wrapKey, err := hkdf.Key(sha256.New, shared, aad, "wrap-aes256gcm", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(wrapKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, fmt.Errorf("sync: invalid wrapped epoch key nonce length %d", len(nonce))
	}
	pt, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return nil, fmt.Errorf("sync: unwrap epoch key failed: %w", err)
	}
	return pt, nil
}

func objectAAD(spaceID string, epoch int, hostID, objectKey string) []byte {
	return []byte(fmt.Sprintf("%s||%d||%s||%s", spaceID, epoch, hostID, strings.TrimLeft(objectKey, "/")))
}

// EncryptObjectWithAEAD encrypts plaintext using a pre-built AES-256-GCM AEAD bound to AAD = spaceId||epoch||hostId||objectKey.
// Wire format: [12-byte random nonce][ciphertext + 16-byte GCM tag].
func EncryptObjectWithAEAD(gcm cipher.AEAD, spaceID string, epoch int, hostID, objectKey string, plaintext []byte) ([]byte, error) {
	if gcm == nil {
		return nil, errors.New("sync: nil aead")
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	aad := objectAAD(spaceID, epoch, hostID, objectKey)
	out := make([]byte, len(nonce), len(nonce)+len(plaintext)+gcm.Overhead())
	copy(out, nonce)
	out = gcm.Seal(out, nonce, plaintext, aad)
	return out, nil
}

// DecryptObjectWithAEAD decrypts an object encrypted by EncryptObject/EncryptObjectWithAEAD using a pre-built AEAD.
func DecryptObjectWithAEAD(gcm cipher.AEAD, spaceID string, epoch int, hostID, objectKey string, ciphertext []byte) ([]byte, error) {
	if gcm == nil {
		return nil, errors.New("sync: nil aead")
	}
	if len(ciphertext) < gcm.NonceSize()+gcm.Overhead() {
		return nil, errors.New("sync: ciphertext too short")
	}
	nonce := ciphertext[:gcm.NonceSize()]
	body := ciphertext[gcm.NonceSize():]
	aad := objectAAD(spaceID, epoch, hostID, objectKey)
	pt, err := gcm.Open(nil, nonce, body, aad)
	if err != nil {
		return nil, fmt.Errorf("sync: decrypt object %s failed: %w", objectKey, err)
	}
	return pt, nil
}

// EncryptObject encrypts plaintext using AES-256-GCM bound to AAD = spaceId||epoch||hostId||objectKey.
// Wire format: [12-byte random nonce][ciphertext + 16-byte GCM tag].
func EncryptObject(key []byte, spaceID string, epoch int, hostID, objectKey string, plaintext []byte) ([]byte, error) {
	gcm, err := connectproto.NewAESGCMAEAD(key)
	if err != nil {
		return nil, err
	}
	return EncryptObjectWithAEAD(gcm, spaceID, epoch, hostID, objectKey, plaintext)
}

// DecryptObject decrypts an object encrypted by EncryptObject, enforcing exact AAD binding.
func DecryptObject(key []byte, spaceID string, epoch int, hostID, objectKey string, ciphertext []byte) ([]byte, error) {
	gcm, err := connectproto.NewAESGCMAEAD(key)
	if err != nil {
		return nil, err
	}
	return DecryptObjectWithAEAD(gcm, spaceID, epoch, hostID, objectKey, ciphertext)
}

// LeaseObjectKey hashes logicalLeaseName via HMAC-SHA256(leasePathKey, logicalLeaseName)[:24]
// into an opaque zero-knowledge path leases/<hmac24>.lease.enc.
func LeaseObjectKey(leasePathKey []byte, logicalLeaseName string) string {
	mac := hmac.New(sha256.New, leasePathKey)
	mac.Write([]byte(strings.TrimSpace(logicalLeaseName)))
	return "leases/" + hex.EncodeToString(mac.Sum(nil))[:24] + ".lease.enc"
}

type canonicalGroupPayload struct {
	ProtocolMajor    int                               `json:"protocolMajor"`
	ProtocolMinor    int                               `json:"protocolMinor"`
	SpaceID          string                            `json:"spaceId"`
	SpacePubKey      string                            `json:"spacePubKey"`
	RecoveryXPub     string                            `json:"recoveryXPub"`
	Epoch            int                               `json:"epoch"`
	AccountID        string                            `json:"accountId,omitempty"`
	Members          []domain.SyncGroupMember          `json:"members"`
	WrappedEpochKeys map[string]domain.WrappedEpochKey `json:"wrappedEpochKeys"`
	SignerHostID     string                            `json:"signerHostId"`
	SignerPubKey     string                            `json:"signerPubKey"`
	SignedAt         string                            `json:"signedAt"`
}

// CanonicalGroupSignPayload returns deterministic JSON bytes for signing/verifying SyncSpaceGroup.
func CanonicalGroupSignPayload(g domain.SyncSpaceGroup) ([]byte, error) {
	p := canonicalGroupPayload{
		ProtocolMajor:    g.ProtocolMajor,
		ProtocolMinor:    g.ProtocolMinor,
		SpaceID:          g.SpaceID,
		SpacePubKey:      g.SpacePubKey,
		RecoveryXPub:     g.RecoveryXPub,
		Epoch:            g.Epoch,
		AccountID:        g.AccountID,
		Members:          g.Members,
		WrappedEpochKeys: g.WrappedEpochKeys,
		SignerHostID:     g.SignerHostID,
		SignerPubKey:     g.SignerPubKey,
		SignedAt:         g.SignedAt.UTC().Format(time.RFC3339Nano),
	}
	return json.Marshal(p)
}

// SignGroup signs a SyncSpaceGroup with signerPriv (either root SpaceSignPriv or a desktop_admin's Ed25519 priv).
func SignGroup(g *domain.SyncSpaceGroup, signerHostID string, signerPriv ed25519.PrivateKey) error {
	if g.ProtocolMajor == 0 {
		g.ProtocolMajor = domain.SyncProtocolMajor
		g.ProtocolMinor = domain.SyncProtocolMinor
	}
	if g.SignedAt.IsZero() {
		g.SignedAt = time.Now().UTC()
	}
	g.SignerHostID = signerHostID
	g.SignerPubKey = connectproto.EncodeB64(signerPriv.Public().(ed25519.PublicKey))
	payload, err := CanonicalGroupSignPayload(*g)
	if err != nil {
		return err
	}
	sig := ed25519.Sign(signerPriv, payload)
	g.Signature = connectproto.EncodeB64(sig)
	return nil
}

// VerifyGroupSignature verifies the self-contained Ed25519 signature and SpaceID binding of a SyncSpaceGroup.
func VerifyGroupSignature(g domain.SyncSpaceGroup) error {
	spacePubBytes, err := connectproto.DecodeB64(g.SpacePubKey)
	if err != nil || len(spacePubBytes) != ed25519.PublicKeySize {
		return errors.New("sync: invalid spacePubKey")
	}
	if DeriveSpaceID(ed25519.PublicKey(spacePubBytes)) != g.SpaceID {
		return errors.New("sync: spaceId does not match spacePubKey")
	}
	signerPubBytes, err := connectproto.DecodeB64(g.SignerPubKey)
	if err != nil || len(signerPubBytes) != ed25519.PublicKeySize {
		return errors.New("sync: invalid signerPubKey")
	}
	sigBytes, err := connectproto.DecodeB64(g.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return errors.New("sync: invalid group signature encoding")
	}
	payload, err := CanonicalGroupSignPayload(g)
	if err != nil {
		return err
	}
	if !ed25519.Verify(ed25519.PublicKey(signerPubBytes), payload, sigBytes) {
		return errors.New("sync: group signature verification failed")
	}
	return nil
}

// VerifyGroupTransition enforces monotonic epoch and ensures next is signed by an authorized desktop_admin from prev (or root SpacePubKey).
func VerifyGroupTransition(prev *domain.SyncSpaceGroup, next domain.SyncSpaceGroup) error {
	if err := VerifyGroupSignature(next); err != nil {
		return err
	}
	if prev == nil {
		if next.Epoch < 1 {
			return errors.New("sync: initial group epoch must be >= 1")
		}
		if next.SignerPubKey != next.SpacePubKey {
			return errors.New("sync: initial group.json must be signed by root SpacePubKey")
		}
		return nil
	}
	if next.SpaceID != prev.SpaceID || next.SpacePubKey != prev.SpacePubKey {
		return errors.New("sync: space identity mismatch in group transition")
	}
	if next.RecoveryXPub != prev.RecoveryXPub {
		return errors.New("sync: recoveryXPub is immutable and cannot be changed")
	}
	if next.Epoch <= prev.Epoch {
		return fmt.Errorf("sync: group epoch rollback rejected (%d <= %d)", next.Epoch, prev.Epoch)
	}
	if next.SignerPubKey == prev.SpacePubKey {
		return nil
	}
	for _, m := range prev.Members {
		if m.Role == domain.SyncRoleDesktopAdmin && m.PubKey == next.SignerPubKey {
			return nil
		}
	}
	return errors.New("sync: group update signer is not an authorized desktop_admin or root key")
}
