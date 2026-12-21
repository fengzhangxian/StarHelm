package sync

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/sync/mailbox"
)

func TestHLCOrderingAndClockDriftGuard(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	clk := NewClock("host-a", func() time.Time { return now })

	var warned string
	clk.SetDriftWarningHandler(func(msg string) { warned = msg })

	h1 := clk.Next()
	h2 := clk.Next()
	if CompareHLC(h1, h2) >= 0 {
		t.Fatalf("expected monotonic HLC: %s < %s", h1, h2)
	}

	// Valid remote 20s ahead should advance local HLC cleanly.
	validRemote := HLC{PhysicalMs: now.Add(20 * time.Second).UnixMilli(), Counter: 3, HostID: "host-b"}.String()
	drift, err := clk.Receive(validRemote)
	if err != nil || drift {
		t.Fatalf("unexpected drift=%v err=%v", drift, err)
	}
	h3 := clk.Next()
	if CompareHLC(validRemote, h3) >= 0 {
		t.Fatalf("expected h3 > validRemote: %s vs %s", h3, validRemote)
	}

	// Remote 10 minutes ahead (>5m limit) must be rejected from polluting physical clock.
	bogusFuture := HLC{PhysicalMs: now.Add(10 * time.Minute).UnixMilli(), Counter: 0, HostID: "host-bad"}.String()
	drift, err = clk.Receive(bogusFuture)
	if err != nil || !drift {
		t.Fatalf("expected driftExceeded=true, got drift=%v err=%v", drift, err)
	}
	if warned == "" {
		t.Fatal("expected drift warning callback to be invoked")
	}
	h4 := clk.Next()
	parsed4, _ := ParseHLC(h4)
	if parsed4.PhysicalMs >= now.Add(5*time.Minute).UnixMilli() {
		t.Fatalf("local clock was polluted by bogus future timestamp: %v", parsed4)
	}
}

func TestMnemonicAndRootKeyRotationRecovery(t *testing.T) {
	seed, err := GenerateRootSeed()
	if err != nil {
		t.Fatal(err)
	}
	phrase, err := EncodeMnemonic(seed)
	if err != nil {
		t.Fatal(err)
	}
	words := strings.Fields(phrase)
	if len(words) != 24 {
		t.Fatalf("expected 24 words, got %d", len(words))
	}
	decoded, err := DecodeMnemonic(phrase)
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if string(decoded) != string(seed) {
		t.Fatal("decoded seed mismatch")
	}

	// Mutating the last word (contains the 8-bit checksum) must deterministically fail checksum.
	words[23] = mnemonicWordList[(mnemonicWordIdx[words[23]]+1)%2048]
	if _, err := DecodeMnemonic(strings.Join(words, " ")); err == nil {
		t.Fatal("expected checksum failure on altered mnemonic")
	}

	// Derive root keys, create epoch 1, rotate to epoch 2 on revocation, then recover epoch 2 solely from 24 words!
	root, err := DeriveSpaceRootKeys(seed)
	if err != nil {
		t.Fatal(err)
	}
	if len(root.SpaceID) != 20 {
		t.Fatalf("expected 20-char spaceId, got %q", root.SpaceID)
	}

	pubA, privA, _ := connectproto.GenerateEd25519Keypair()
	xPrivA, _ := DeriveDeviceX25519Key(privA)
	hostA := connectproto.DeriveHostID(pubA)

	pubB, privB, _ := connectproto.GenerateEd25519Keypair()
	xPrivB, _ := DeriveDeviceX25519Key(privB)
	hostB := connectproto.DeriveHostID(pubB)

	pubM, privM, _ := connectproto.GenerateEd25519Keypair()
	hostM := connectproto.DeriveHostID(pubM)

	ek1, _ := GenerateEpochMasterKey()
	wA1, _ := WrapEpochKey(ek1, xPrivA.PublicKey().Bytes(), root.SpaceID, 1)
	wB1, _ := WrapEpochKey(ek1, xPrivB.PublicKey().Bytes(), root.SpaceID, 1)
	wRec1, _ := WrapEpochKey(ek1, root.RecoveryXPub.Bytes(), root.SpaceID, 1)

	g1 := domain.SyncSpaceGroup{
		ProtocolMajor: 1,
		ProtocolMinor: 0,
		SpaceID:       root.SpaceID,
		SpacePubKey:   connectproto.EncodeB64(root.SpaceSignPub),
		RecoveryXPub:  connectproto.EncodeB64(root.RecoveryXPub.Bytes()),
		Epoch:         1,
		Members: []domain.SyncGroupMember{
			{HostID: hostA, Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(pubA), X25519PubKey: connectproto.EncodeB64(xPrivA.PublicKey().Bytes())},
			{HostID: hostB, Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(pubB), X25519PubKey: connectproto.EncodeB64(xPrivB.PublicKey().Bytes())},
			{HostID: hostM, Role: domain.SyncRoleMobileClient, PubKey: connectproto.EncodeB64(pubM)},
		},
		WrappedEpochKeys: map[string]domain.WrappedEpochKey{
			hostA:      wA1,
			hostB:      wB1,
			"recovery": wRec1,
		},
	}
	if err := SignGroup(&g1, "root", root.SpaceSignPriv); err != nil {
		t.Fatal(err)
	}
	if err := VerifyGroupTransition(nil, g1); err != nil {
		t.Fatalf("g1 verify failed: %v", err)
	}

	// Mobile client MUST NOT be allowed to sign a group transition!
	gBad := g1
	gBad.Epoch = 2
	_ = SignGroup(&gBad, hostM, privM)
	if err := VerifyGroupTransition(&g1, gBad); err == nil {
		t.Fatal("mobile_client should not be allowed to sign group.json")
	}

	// Desktop admin A revokes B, rotates to fresh EpochMasterKey ek2, wraps for A and recovery pubkey.
	ek2, _ := GenerateEpochMasterKey()
	wA2, _ := WrapEpochKey(ek2, xPrivA.PublicKey().Bytes(), root.SpaceID, 2)
	wRec2, _ := WrapEpochKey(ek2, root.RecoveryXPub.Bytes(), root.SpaceID, 2)
	g2 := domain.SyncSpaceGroup{
		ProtocolMajor: 1,
		ProtocolMinor: 0,
		SpaceID:       root.SpaceID,
		SpacePubKey:   g1.SpacePubKey,
		RecoveryXPub:  g1.RecoveryXPub,
		Epoch:         2,
		Members:       []domain.SyncGroupMember{g1.Members[0]},
		WrappedEpochKeys: map[string]domain.WrappedEpochKey{
			hostA:      wA2,
			"recovery": wRec2,
		},
	}
	if err := SignGroup(&g2, hostA, privA); err != nil {
		t.Fatal(err)
	}
	if err := VerifyGroupTransition(&g1, g2); err != nil {
		t.Fatalf("valid desktop_admin rotation failed: %v", err)
	}

	// Epoch rollback must be rejected.
	if err := VerifyGroupTransition(&g2, g1); err == nil {
		t.Fatal("expected epoch rollback rejection")
	}

	// Disaster recovery: starting ONLY from the 24-word phrase, unwrap ek2 and decrypt epoch-2 objects!
	recSeed, _ := DecodeMnemonic(phrase)
	recRoot, _ := DeriveSpaceRootKeys(recSeed)
	recoveredEK2, err := UnwrapEpochKey(g2.WrappedEpochKeys["recovery"], recRoot.RecoveryXPriv, recRoot.SpaceID, g2.Epoch)
	if err != nil {
		t.Fatalf("24-word recovery unwrap failed: %v", err)
	}
	if string(recoveredEK2) != string(ek2) {
		t.Fatal("recovered epoch 2 master key mismatch")
	}

	// Verify AAD binding prevents cross-path / cross-space / cross-epoch ciphertext transplant.
	sub2, _ := DeriveEpochSubkeys(ek2, root.SpaceID, 2)
	ct, err := EncryptObject(sub2.OpsKey, root.SpaceID, 2, hostA, "hosts/"+hostA+"/ops/001.enc", []byte("secret-task"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := DecryptObject(sub2.OpsKey, root.SpaceID, 2, hostA, "hosts/"+hostA+"/ops/001.enc", ct)
	if err != nil || string(pt) != "secret-task" {
		t.Fatalf("decrypt failed: %v %q", err, string(pt))
	}
	if _, err := DecryptObject(sub2.OpsKey, root.SpaceID, 2, hostB, "hosts/"+hostB+"/ops/001.enc", ct); err == nil {
		t.Fatal("expected AAD mismatch failure on transplanted ciphertext")
	}
	if _, err := DecryptObject(sub2.OpsKey, "other-space", 2, hostA, "hosts/"+hostA+"/ops/001.enc", ct); err == nil {
		t.Fatal("expected AAD mismatch failure on cross-space ciphertext")
	}

	// Verify HMAC lease naming hides logical task ID.
	lk := LeaseObjectKey(sub2.MetaKey, "task:yunxiao:org1:PROJ-999")
	if strings.Contains(lk, "PROJ-999") || !strings.HasPrefix(lk, "leases/") || !strings.HasSuffix(lk, ".lease.enc") {
		t.Fatalf("lease key leaked metadata or bad format: %s", lk)
	}
}

func TestLeaseManagerCASRaceAndNonCASFallback(t *testing.T) {
	ctx := context.Background()
	ek, _ := GenerateEpochMasterKey()
	sub, _ := DeriveEpochSubkeys(ek, "space-lease-test", 1)

	// 1. CAS race: 8 goroutines contend for same lease -> strictly 1 succeeds.
	mbCAS := mailbox.NewMemoryMailbox(true)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		hostID := "host-" + string(rune('a'+i))
		go func(hid string) {
			defer wg.Done()
			lm := NewLeaseManager(mbCAS, "space-lease-test", 1, hid, hid, sub, NewClock(hid, nil))
			if h, err := lm.Acquire(ctx, "task:yunxiao:org:123", "run-"+hid, 60*time.Second); err == nil && h != nil {
				wins.Add(1)
			}
		}(hostID)
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("expected strictly 1 CAS winner, got %d", wins.Load())
	}

	// 2. Expiry takeover after TTL passes.
	now := time.Now().UTC()
	lmA := NewLeaseManager(mbCAS, "space-lease-test", 1, "host-x", "Host X", sub, NewClock("host-x", func() time.Time { return now }))
	lmA.SetNowFunc(func() time.Time { return now })
	hA, err := lmA.Acquire(ctx, "worker:dingtalk_intake", "", 30*time.Second)
	if err != nil {
		t.Fatalf("A acquire failed: %v", err)
	}
	lmB := NewLeaseManager(mbCAS, "space-lease-test", 1, "host-y", "Host Y", sub, NewClock("host-y", func() time.Time { return now }))
	lmB.SetNowFunc(func() time.Time { return now })
	if _, err := lmB.Acquire(ctx, "worker:dingtalk_intake", "", 30*time.Second); err == nil {
		t.Fatal("B should not acquire active lease held by A")
	}
	// Advance time past 30s TTL -> B takes over cleanly.
	later := now.Add(35 * time.Second)
	lmB.SetNowFunc(func() time.Time { return later })
	hB, err := lmB.Acquire(ctx, "worker:dingtalk_intake", "", 30*time.Second)
	if err != nil || hB == nil {
		t.Fatalf("B takeover after expiry failed: %v", err)
	}
	_ = lmA.Release(ctx, hA) // releasing stale handle must not break B's lease
	cur, _, ok, _ := lmB.Inspect(ctx, "worker:dingtalk_intake")
	if !ok || cur.OwnerHostID != "host-y" {
		t.Fatalf("stale release clobbered B's lease: %+v", cur)
	}

	// 3. Non-CAS WebDAV fallback mode.
	mbNoCAS := mailbox.NewMemoryMailbox(false)
	lm1 := NewLeaseManager(mbNoCAS, "space-lease-test", 1, "host-1", "Host 1", sub, NewClock("host-1", nil))
	lm1.SetNonCASQuietWindow(15 * time.Millisecond)
	h1, err := lm1.Acquire(ctx, "task:local:1", "run-1", 60*time.Second)
	if err != nil || h1 == nil {
		t.Fatalf("non-CAS acquire failed: %v", err)
	}
	lm2 := NewLeaseManager(mbNoCAS, "space-lease-test", 1, "host-2", "Host 2", sub, NewClock("host-2", nil))
	lm2.SetNonCASQuietWindow(15 * time.Millisecond)
	var heldErr *LeaseHeldError
	if _, err := lm2.Acquire(ctx, "task:local:1", "run-2", 60*time.Second); !errors.As(err, &heldErr) {
		t.Fatalf("expected LeaseHeldError for host-2, got %v", err)
	}

	// 4. Offline dual-run conflict circuit breaker: earliest HLC wins across distinct hosts.
	tNow := time.Now().UTC()
	res := ResolveDualRunConflict([]domain.TaskRunProjection{
		{RunID: "run-late", OwnerHostID: "host-b", Status: domain.StatusRunning, HLC: HLCFromTime(tNow.Add(5*time.Second), "host-b"), HeartbeatAt: tNow},
		{RunID: "run-early", OwnerHostID: "host-a", Status: domain.StatusRunning, HLC: HLCFromTime(tNow, "host-a"), HeartbeatAt: tNow},
	}, tNow, 90*time.Second)
	if !res.HasConflict || res.Winner.RunID != "run-early" || len(res.Losers) != 1 || res.Losers[0].RunID != "run-late" {
		t.Fatalf("unexpected dual run resolution: %+v", res)
	}

	// 5. Same-host restart zombie run (<90s old) MUST NOT trigger a self-conflict!
	sameHostRes := ResolveDualRunConflict([]domain.TaskRunProjection{
		{RunID: "run-old-proc", OwnerHostID: "host-a", Status: domain.StatusRunning, HLC: HLCFromTime(tNow.Add(-30*time.Second), "host-a"), HeartbeatAt: tNow.Add(-30 * time.Second)},
		{RunID: "run-new-proc", OwnerHostID: "host-a", Status: domain.StatusRunning, HLC: HLCFromTime(tNow, "host-a"), HeartbeatAt: tNow},
	}, tNow, 90*time.Second)
	if sameHostRes.HasConflict || sameHostRes.Winner.RunID != "run-new-proc" || len(sameHostRes.Losers) != 0 {
		t.Fatalf("expected same-host restart runs NOT to conflict, got: %+v", sameHostRes)
	}
}

func TestWorkspaceDeltaCapturesUnpushedCommitsAndUntrackedFiles(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	originDir := filepath.Join(tmp, "origin.git")
	repoA := filepath.Join(tmp, "repoA")
	repoB := filepath.Join(tmp, "repoB")
	wtB := filepath.Join(tmp, "wtB")

	// Set up bare origin, clone repoA & repoB.
	if _, err := runGit(ctx, tmp, "init", "--bare", originDir); err != nil {
		t.Skipf("git not available: %v", err)
	}
	if _, err := runGit(ctx, tmp, "clone", originDir, repoA); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"config", "user.email", "test@starhelm.dev"},
		{"config", "user.name", "StarHelm Test"},
		{"checkout", "-b", "main"},
	} {
		if _, err := runGit(ctx, repoA, args...); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(repoA, "hello.txt"), []byte("line1\nline2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoA, ".gitignore"), []byte("ignored.log\n"), 0o644)
	if _, err := runGit(ctx, repoA, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repoA, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repoA, "push", "-u", "origin", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, tmp, "clone", originDir, repoB); err != nil {
		t.Fatal(err)
	}

	// On repoA: make an UNPUSHED local commit + an unstaged edit + a brand-new untracked Go file + a .env secret + a gitignored file.
	_ = os.WriteFile(filepath.Join(repoA, "hello.txt"), []byte("line1\nline2-committed\n"), 0o644)
	_, _ = runGit(ctx, repoA, "commit", "-am", "local unpushed commit")
	_ = os.WriteFile(filepath.Join(repoA, "hello.txt"), []byte("line1\nline2-committed\nline3-unstaged\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(repoA, "pkg", "feat"), 0o755)
	_ = os.WriteFile(filepath.Join(repoA, "pkg", "feat", "new.go"), []byte("package feat\nfunc Hi() string { return \"ok\" }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoA, ".env"), []byte("SECRET_KEY=topsecret\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repoA, "ignored.log"), []byte("noise\n"), 0o644)

	bundle, err := BuildWorkspaceDelta(ctx, repoA)
	if err != nil {
		t.Fatalf("BuildWorkspaceDelta failed: %v", err)
	}
	if len(bundle.UntrackedFiles) != 1 || bundle.UntrackedFiles[0].RelPath != "pkg/feat/new.go" {
		t.Fatalf("expected only pkg/feat/new.go in untracked files, got %+v (skipped=%v)", bundle.UntrackedFiles, bundle.SkippedFiles)
	}
	raw, err := EncodeWorkspaceDelta(bundle)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeWorkspaceDelta(raw)
	if err != nil {
		t.Fatal(err)
	}

	// Dirty repoB's main working tree to prove handoff uses isolated worktree and never clobbers repoB!
	_ = os.WriteFile(filepath.Join(repoB, "hello.txt"), []byte("repoB-dirty-local-work\n"), 0o644)

	if err := ApplyWorkspaceDeltaInWorktree(ctx, repoB, wtB, decoded); err != nil {
		t.Fatalf("ApplyWorkspaceDeltaInWorktree failed: %v", err)
	}
	gotHello, _ := os.ReadFile(filepath.Join(wtB, "hello.txt"))
	if !strings.Contains(string(gotHello), "line2-committed") || !strings.Contains(string(gotHello), "line3-unstaged") {
		t.Fatalf("worktree hello.txt did not restore unpushed+unstaged edits: %q", string(gotHello))
	}
	gotNew, err := os.ReadFile(filepath.Join(wtB, "pkg", "feat", "new.go"))
	if err != nil || !strings.Contains(string(gotNew), `return "ok"`) {
		t.Fatalf("worktree missing restored untracked file: %v %q", err, string(gotNew))
	}
	if _, err := os.Stat(filepath.Join(wtB, ".env")); !os.IsNotExist(err) {
		t.Fatal(".env secret must NOT be included in workspace delta")
	}
	// Verify repoB primary tree remained untouched!
	gotBMain, _ := os.ReadFile(filepath.Join(repoB, "hello.txt"))
	if string(gotBMain) != "repoB-dirty-local-work\n" {
		t.Fatalf("repoB primary tree was modified: %q", string(gotBMain))
	}
}

func TestWebDAVMailboxAndBackoff(t *testing.T) {
	var mu sync.Mutex
	files := map[string][]byte{}
	var reqCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate one 429 rate-limit response on the first PUT.
		if r.Method == http.MethodPut && reqCount.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		key := strings.TrimLeft(r.URL.Path, "/")
		switch r.Method {
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			mu.Lock()
			defer mu.Unlock()
			_, exists := files[key]
			if r.Header.Get("If-None-Match") == "*" && exists {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			var body []byte
			if r.Body != nil {
				buf := make([]byte, 0, 1024)
				tmp := make([]byte, 512)
				for {
					n, err := r.Body.Read(tmp)
					if n > 0 {
						buf = append(buf, tmp[:n]...)
					}
					if err != nil {
						break
					}
				}
				body = buf
			}
			files[key] = body
			w.Header().Set("ETag", `"etag-1"`)
			w.WriteHeader(http.StatusCreated)
		case http.MethodGet:
			mu.Lock()
			b, ok := files[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", `"etag-1"`)
			_, _ = w.Write(b)
		case "PROPFIND":
			mu.Lock()
			var sb strings.Builder
			sb.WriteString(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:">`)
			for k, v := range files {
				sb.WriteString(`<d:response><d:href>/` + k + `</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>` +
					strings.TrimSpace(string(rune('0'+len(v)%10))) + `</d:getcontentlength><d:getetag>"etag-1"</d:getetag></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`)
			}
			sb.WriteString(`</d:multistatus>`)
			mu.Unlock()
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(sb.String()))
		case http.MethodDelete:
			mu.Lock()
			delete(files, key)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	wd := mailbox.NewWebDAVMailbox(srv.URL+"/dav", "sp123456789012345678", "u", "p")
	ctx := context.Background()

	// First PUT hits 429 and retries cleanly.
	etag, err := wd.Put(ctx, "hosts/h1/ops/001.enc", []byte("hello"))
	if err != nil || etag == "" {
		t.Fatalf("webdav Put failed after 429 retry: %v", err)
	}
	got, _, err := wd.Get(ctx, "hosts/h1/ops/001.enc")
	if err != nil || string(got) != "hello" {
		t.Fatalf("webdav Get mismatch: %v %q", err, string(got))
	}
	if !wd.ProbeCAS(ctx) {
		t.Fatal("expected WebDAV ProbeCAS to detect CAS support")
	}
	objs, err := wd.List(ctx, "hosts/h1")
	if err != nil || len(objs) == 0 {
		t.Fatalf("webdav List failed: %v %+v", err, objs)
	}
	// Ensure ed25519 signature helper compiles cleanly with RelayMailbox too.
	_, priv, _ := ed25519.GenerateKey(nil)
	_ = mailbox.NewRelayMailbox(srv.URL, "sp123456789012345678", priv)
}

func TestReviewRegressionGuards(t *testing.T) {
	ctx := context.Background()

	// #9a: HLC sign-overflow physical timestamp (> MaxInt64) must be rejected.
	if _, err := ParseHLC("ffffffffffffffff-0000-host-a"); err == nil {
		t.Fatal("expected ParseHLC to reject uint64 > math.MaxInt64 timestamp")
	}

	// #4: UnwrapEpochKey with short/bad nonce must return error without panicking.
	seed, _ := GenerateRootSeed()
	root, _ := DeriveSpaceRootKeys(seed)
	ek, _ := GenerateEpochMasterKey()
	w, err := WrapEpochKey(ek, root.RecoveryXPub.Bytes(), root.SpaceID, 1)
	if err != nil {
		t.Fatal(err)
	}
	wBadNonce := w
	wBadNonce.Nonce = connectproto.EncodeB64([]byte{1, 2, 3})
	if _, err := UnwrapEpochKey(wBadNonce, root.RecoveryXPriv, root.SpaceID, 1); err == nil {
		t.Fatal("expected UnwrapEpochKey to reject invalid nonce length")
	}

	// #6a: VerifyGroupTransition must reject changing RecoveryXPub.
	pubA, privA, _ := connectproto.GenerateEd25519Keypair()
	xPrivA, _ := DeriveDeviceX25519Key(privA)
	hostA := connectproto.DeriveHostID(pubA)
	g1 := domain.SyncSpaceGroup{
		ProtocolMajor: 1,
		SpaceID:       root.SpaceID,
		SpacePubKey:   connectproto.EncodeB64(root.SpaceSignPub),
		RecoveryXPub:  connectproto.EncodeB64(root.RecoveryXPub.Bytes()),
		Epoch:         1,
		Members:       []domain.SyncGroupMember{{HostID: hostA, Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(pubA), X25519PubKey: connectproto.EncodeB64(xPrivA.PublicKey().Bytes())}},
	}
	_ = SignGroup(&g1, "root", root.SpaceSignPriv)
	gTamperRec := g1
	gTamperRec.Epoch = 2
	gTamperRec.RecoveryXPub = connectproto.EncodeB64(xPrivA.PublicKey().Bytes())
	_ = SignGroup(&gTamperRec, hostA, privA)
	if err := VerifyGroupTransition(&g1, gTamperRec); err == nil {
		t.Fatal("expected VerifyGroupTransition to reject RecoveryXPub substitution")
	}

	// #5: verifyMigrationPointer rejects forged signatures and unauthorized signers.
	meta := &domain.SyncSpaceMeta{SpaceID: root.SpaceID, SpacePubKey: g1.SpacePubKey}
	ptr := MailboxMigrationPointer{
		SpaceID:      root.SpaceID,
		NewKind:      domain.SyncMailboxWebDAV,
		NewURL:       "https://dav.example.com/starhelm",
		SignerHostID: hostA,
		SignerPubKey: connectproto.EncodeB64(pubA),
		MigratedAt:   time.Now().UTC(),
	}
	signMsg := "mailbox_migrated|" + ptr.SpaceID + "|" + ptr.NewKind + "|" + ptr.NewURL + "|" + ptr.MigratedAt.Format(time.RFC3339Nano)
	ptr.Signature = connectproto.EncodeB64(ed25519.Sign(privA, []byte(signMsg)))
	if !verifyMigrationPointer(ptr, meta, &g1) {
		t.Fatal("expected valid desktop_admin migration pointer to verify")
	}
	ptrForged := ptr
	ptrForged.NewURL = "https://evil.example.com"
	if verifyMigrationPointer(ptrForged, meta, &g1) {
		t.Fatal("expected tampered migration pointer URL to fail verification")
	}

	// #10a: TaskSyncKey with empty orgId and BatchSyncKey canonicalization.
	tEmptyOrg := domain.Task{ID: "t1", Source: domain.SourceYunxiao, ExternalID: "PROJ-77"}
	if got := TaskSyncKey(tEmptyOrg); got != "yunxiao::PROJ-77" {
		t.Fatalf("unexpected TaskSyncKey with empty org: %q", got)
	}
	if b1, b2 := BatchSyncKey([]string{"a", "b"}), BatchSyncKey([]string{"b", "a", "a"}); b1 != b2 || !strings.HasPrefix(b1, "batch:") || len(b1) != 38 {
		t.Fatalf("unexpected BatchSyncKey: %q vs %q", b1, b2)
	}

	// #11d: looksLikeText handles >8KB multi-byte Chinese UTF-8 cleanly even when split at byte 8192.
	chinese := strings.Repeat("星舵多端同步测试文案", 1200) // > 30KB of 3-byte UTF-8 runes
	if !looksLikeText([]byte(chinese)) {
		t.Fatal("expected >8KB Chinese UTF-8 file to be recognized as text")
	}

	// #11b/#11c: ApplyWorkspaceDeltaInWorktree rejects non-hex baseCommitSHA and .git path traversal.
	if err := ApplyWorkspaceDeltaInWorktree(ctx, t.TempDir(), filepath.Join(t.TempDir(), "wt"), &domain.WorkspaceDeltaBundle{
		BaseCommitSHA: "--evil-flag",
	}); err == nil {
		t.Fatal("expected non-hex BaseCommitSHA to be rejected")
	}

	// #2: decryptChunk transparently accepts uncompressed JSON OpChunkEnvelope (mobile Hermes compat).
	sub, _ := DeriveEpochSubkeys(ek, root.SpaceID, 1)
	eng := NewEngine(EngineOptions{})
	objKey := "hosts/mob-1/ops/000001.enc"
	rawJSON := []byte(`{"protocolMajor":1,"protocolMinor":0,"kind":"ops","spaceId":"` + root.SpaceID + `","epoch":1,"hostId":"mob-1","ops":[{"opId":"op1","entityType":"task","entityKey":"local:t1","field":"title","hlc":"0000019b00000001-0000-mob-1","hostId":"mob-1"}]}`)
	ct, err := EncryptObject(sub.OpsKey, root.SpaceID, 1, "mob-1", objKey, rawJSON)
	if err != nil {
		t.Fatal(err)
	}
	env, err := eng.decryptChunk(sub.OpsKey, root.SpaceID, 1, "mob-1", objKey, ct)
	if err != nil || len(env.Ops) != 1 || env.Ops[0].OpID != "op1" {
		t.Fatalf("expected uncompressed JSON chunk to decrypt cleanly: env=%+v err=%v", env, err)
	}

	// #15: WebDAV Depth:1 fallback when Depth:infinity returns 403, and ProbeCAS false when no ETag header.
	srvDepth1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			// Deliberately omit ETag header to verify ProbeCAS does not fabricate one.
			w.WriteHeader(http.StatusCreated)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case "PROPFIND":
			if r.Header.Get("Depth") == "infinity" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusMultiStatus)
			if strings.HasSuffix(r.URL.Path, "/hosts/") {
				_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav/spaces/sp1/hosts/h1/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`))
			} else {
				_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav/spaces/sp1/hosts/h1/profile.enc</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>42</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`))
			}
		}
	}))
	defer srvDepth1.Close()
	wd1 := mailbox.NewWebDAVMailbox(srvDepth1.URL+"/dav", "sp1", "", "")
	if wd1.ProbeCAS(ctx) {
		t.Fatal("expected ProbeCAS=false when WebDAV server omits ETag")
	}
	listed, err := wd1.List(ctx, "hosts")
	if err != nil || len(listed) != 1 || listed[0].Key != "hosts/h1/profile.enc" {
		t.Fatalf("expected Depth:1 fallback to list hosts/h1/profile.enc, got %+v err=%v", listed, err)
	}
}
