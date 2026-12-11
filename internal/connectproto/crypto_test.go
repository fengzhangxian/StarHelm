package connectproto

import (
	"bytes"
	"testing"
)

func TestCryptoPrimitivesAndE2EE(t *testing.T) {
	hostPub, _, err := GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair host: %v", err)
	}
	devPub, devPriv, err := GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair dev: %v", err)
	}

	hostID := DeriveHostID(hostPub)
	if len(hostID) != 16 {
		t.Fatalf("expected 16-char hostId, got %q", hostID)
	}
	if DeriveHostID(hostPub) != hostID {
		t.Fatalf("DeriveHostID must be deterministic")
	}

	// Edge auth signature verification
	sig := SignEdgeAuth(devPriv, hostID, 1700000000000, "nonce-12345678")
	if err := VerifyEdgeAuth(devPub, hostID, 1700000000000, "nonce-12345678", sig); err != nil {
		t.Fatalf("VerifyEdgeAuth valid failed: %v", err)
	}
	if err := VerifyEdgeAuth(devPub, hostID, 1700000000001, "nonce-12345678", sig); err == nil {
		t.Fatalf("VerifyEdgeAuth should fail on tampered timestamp")
	}

	// Pair code hash + HMAC proof + 6-digit visual confirm code
	pairCode := "pair-secret-abc123"
	pairHash := PairCodeHash(pairCode)
	proof := ComputePairProof(pairHash, hostID, EncodeB64(devPub), 1700000000000, "nonce-pair-1")
	if !VerifyPairProof(pairHash, hostID, EncodeB64(devPub), 1700000000000, "nonce-pair-1", proof) {
		t.Fatalf("VerifyPairProof failed")
	}
	if VerifyPairProof(pairHash, hostID, EncodeB64(devPub), 1700000000000, "nonce-pair-2", proof) {
		t.Fatalf("VerifyPairProof should reject mismatched nonce")
	}
	c6 := ConfirmCode6(hostPub, devPub, pairCode)
	if len(c6) != 6 {
		t.Fatalf("expected 6-digit confirm code, got %q", c6)
	}

	// Encrypted /pair payload round-trip
	hostPairXPriv, err := GenerateX25519Keypair()
	if err != nil {
		t.Fatalf("GenerateX25519Keypair: %v", err)
	}
	plainPair := []byte(`{"pairCode":"pair-secret-abc123","deviceName":"iPhone"}`)
	cxPub, nonce, ct, err := EncryptPairPayload(hostPairXPriv.PublicKey().Bytes(), hostID, plainPair)
	if err != nil {
		t.Fatalf("EncryptPairPayload: %v", err)
	}
	decPair, err := DecryptPairPayload(hostPairXPriv, hostID, cxPub, nonce, ct)
	if err != nil {
		t.Fatalf("DecryptPairPayload: %v", err)
	}
	if !bytes.Equal(decPair, plainPair) {
		t.Fatalf("decrypted pair mismatch: %q", string(decPair))
	}

	// X25519 directional HKDF session keys + monotonic GCM counter
	cXPriv, _ := GenerateX25519Keypair()
	hXPriv, _ := GenerateX25519Keypair()
	s1, err := cXPriv.ECDH(hXPriv.PublicKey())
	if err != nil {
		t.Fatalf("client ECDH: %v", err)
	}
	s2, err := hXPriv.ECDH(cXPriv.PublicKey())
	if err != nil {
		t.Fatalf("host ECDH: %v", err)
	}
	th := HandshakeTranscriptHash(hostID, hostPub, devPub, cXPriv.PublicKey().Bytes(), hXPriv.PublicKey().Bytes(), 1700000000000, "hs-nonce-1234")
	c2s1, s2c1, err := DeriveSessionKeys(s1, th)
	if err != nil {
		t.Fatalf("DeriveSessionKeys 1: %v", err)
	}
	c2s2, s2c2, err := DeriveSessionKeys(s2, th)
	if err != nil {
		t.Fatalf("DeriveSessionKeys 2: %v", err)
	}
	if !bytes.Equal(c2s1, c2s2) || !bytes.Equal(s2c1, s2c2) || bytes.Equal(c2s1, s2c1) {
		t.Fatalf("directional keys mismatch or not distinct")
	}

	msg := []byte("hello starhelm mobile e2ee")
	enc, err := EncryptAESGCM(c2s1, CounterNonce(DirClientToServer, 1), msg, []byte("aad"))
	if err != nil {
		t.Fatalf("EncryptAESGCM: %v", err)
	}
	dec, err := DecryptAESGCM(c2s2, CounterNonce(DirClientToServer, 1), enc, []byte("aad"))
	if err != nil || !bytes.Equal(dec, msg) {
		t.Fatalf("DecryptAESGCM failed: %v %q", err, string(dec))
	}
	if _, err := DecryptAESGCM(c2s2, CounterNonce(DirClientToServer, 2), enc, []byte("aad")); err == nil {
		t.Fatalf("expected decrypt failure with wrong counter nonce")
	}

	// ReplayGuard: valid -> replay -> clock skew
	rg := NewReplayGuard(60_000)
	if err := rg.CheckAt(1000_000, 1000_000, "nonce-unique-1"); err != nil {
		t.Fatalf("expected first nonce accepted: %v", err)
	}
	if err := rg.CheckAt(1000_500, 1000_000, "nonce-unique-1"); err != ErrReplayDetected {
		t.Fatalf("expected ErrReplayDetected, got %v", err)
	}
	if err := rg.CheckAt(1000_000, 1000_000-120_000, "nonce-unique-2"); err != ErrClockSkew {
		t.Fatalf("expected ErrClockSkew, got %v", err)
	}
}
