package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

type failNextPutMailbox struct {
	*mailbox.MemoryMailbox
	failPut atomic.Bool
}

func (m *failNextPutMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	if m.failPut.Load() {
		return "", errors.New("simulated network put failure")
	}
	return m.MemoryMailbox.Put(ctx, key, data)
}

func (m *failNextPutMailbox) PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (string, error) {
	if m.failPut.Load() {
		return "", errors.New("simulated network put failure")
	}
	return m.MemoryMailbox.PutIfMatch(ctx, key, data, expectedETag)
}

func (m *failNextPutMailbox) PutWithOptions(ctx context.Context, key string, data []byte, expectedETag string, checkCAS bool, opts mailbox.PutOptions) (string, error) {
	if m.failPut.Load() {
		return "", errors.New("simulated network put failure")
	}
	return m.MemoryMailbox.PutWithOptions(ctx, key, data, expectedETag, checkCAS, opts)
}

func TestWave3LeaseRenewDoesNotMutateOnPutFailure(t *testing.T) {
	ctx := context.Background()
	mb := &failNextPutMailbox{MemoryMailbox: mailbox.NewMemoryMailbox(true)}
	epochKey := make([]byte, 32)
	_, _ = rand.Read(epochKey)
	sub, err := DeriveEpochSubkeys(epochKey, "space_lease_test", 1)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	clk := NewClock("host_a", func() time.Time { return now })
	lm := NewLeaseManager(mb, "space_lease_test", 1, "host_a", "Host-A", sub, clk)
	lm.SetNowFunc(func() time.Time { return now })

	h, err := lm.Acquire(ctx, "worker:test", "run-1", 60*time.Second)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	origPayload := h.Payload
	origETag := h.ETag

	// Advance clock and fail the network PUT during Renew.
	now = now.Add(30 * time.Second)
	mb.failPut.Store(true)
	if err := lm.Renew(ctx, h, 60*time.Second); err == nil {
		t.Fatal("expected Renew to fail on network error")
	}
	if h.Payload != origPayload || h.ETag != origETag {
		t.Fatalf("Renew mutated LeaseHandle on failed PUT! got payload=%+v etag=%q, want payload=%+v etag=%q",
			h.Payload, h.ETag, origPayload, origETag)
	}

	// Succeeding Renew updates h.Payload and h.ETag.
	mb.failPut.Store(false)
	if err := lm.Renew(ctx, h, 60*time.Second); err != nil {
		t.Fatalf("Renew retry failed: %v", err)
	}
	if h.Payload.ExpiresAtMs <= origPayload.ExpiresAtMs || h.ETag == origETag {
		t.Fatalf("expected successful Renew to advance ExpiresAtMs and ETag")
	}
}

func TestWave3DecodeWorkspaceDeltaRejectsOversized(t *testing.T) {
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	chunk := bytes.Repeat([]byte("A"), 1024*1024)
	// Write 33 MiB of zeros/As (compresses tiny in RAM, decompresses > 32 MiB).
	for i := 0; i < 33; i++ {
		if _, err := gz.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	_, err := DecodeWorkspaceDelta(buf.Bytes())
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum decompressed size") {
		t.Fatalf("expected explicit size-limit error for >32MB delta, got err=%v", err)
	}
}

type parallelListTrackingMailbox struct {
	*trackingIncrementalMailbox
	listDelay         time.Duration
	activeLists       atomic.Int32
	maxConcurrentList atomic.Int32
}

func (m *parallelListTrackingMailbox) ListWithOptions(ctx context.Context, prefix, after, ifNoneMatch string) ([]mailbox.MailboxObject, string, bool, error) {
	cur := m.activeLists.Add(1)
	for {
		prev := m.maxConcurrentList.Load()
		if cur <= prev || m.maxConcurrentList.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer m.activeLists.Add(-1)
	if m.listDelay > 0 {
		time.Sleep(m.listDelay)
	}
	return m.trackingIncrementalMailbox.ListWithOptions(ctx, prefix, after, ifNoneMatch)
}

func TestWave3PullRemoteHostsParallelPeersAndGCLeaseRenew(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mb := &parallelListTrackingMailbox{
		trackingIncrementalMailbox: newTrackingIncrementalMailbox(),
		listDelay:                  25 * time.Millisecond,
	}
	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	const (
		spaceID = "space_par_peers"
		selfID  = "host_self"
		epoch   = 1
	)
	epochKey := make([]byte, 32)
	_, _ = rand.Read(epochKey)
	sub, err := DeriveEpochSubkeys(epochKey, spaceID, epoch)
	if err != nil {
		t.Fatal(err)
	}

	peers := []string{"peer_1", "peer_2", "peer_3", "peer_4"}
	members := []domain.SyncGroupMember{
		{HostID: selfID, HostName: "Self", Role: domain.SyncRoleDesktopAdmin},
	}
	for _, p := range peers {
		members = append(members, domain.SyncGroupMember{HostID: p, HostName: p, Role: domain.SyncRoleDesktopAdmin})
	}

	eng := NewEngine(EngineOptions{Store: st, NowFunc: nowFn})
	defer eng.Close()
	eng.mu.Lock()
	eng.enabled = true
	eng.hostID = selfID
	eng.hostName = "Self"
	eng.mb = mb
	eng.epochKey = epochKey
	eng.subkeys = sub
	eng.clock = NewClock(selfID, nowFn)
	eng.leases = eng.newLeaseManager(mb, spaceID, epoch, selfID, "Self", sub, eng.clock)
	eng.meta = &domain.SyncSpaceMeta{SpaceID: spaceID, HostID: selfID, GroupEpoch: epoch}
	eng.group = &domain.SyncSpaceGroup{SpaceID: spaceID, Epoch: epoch, Members: members}
	eng.lastFullHostDiscover = curNow // jump straight into per-peer fast path
	eng.mu.Unlock()

	if _, err := eng.pullRemoteHosts(ctx); err != nil {
		t.Fatalf("pullRemoteHosts parallel peers failed: %v", err)
	}
	if peak := mb.maxConcurrentList.Load(); peak < 2 {
		t.Fatalf("expected parallel per-peer ListWithOptions concurrency >= 2, got %d", peak)
	}

	// Also verify RunOrphanBlobGC fetches chunks in parallel!
	for i, pid := range peers {
		key := fmt.Sprintf("hosts/%s/ops/%016x_0001.enc", pid, uint64(curNow.UnixMilli()+int64(i)))
		env := OpChunkEnvelope{
			ProtocolMajor: domain.SyncProtocolMajor,
			ProtocolMinor: domain.SyncProtocolMinor,
			Kind:          "ops",
			SpaceID:       spaceID,
			Epoch:         epoch,
			HostID:        pid,
			CreatedAt:     curNow,
		}
		ct, cErr := eng.encryptChunkWithAEAD(sub.OpsAEAD, sub.OpsKey, spaceID, epoch, pid, key, env)
		if cErr != nil {
			t.Fatal(cErr)
		}
		if _, pErr := mb.Put(ctx, key, ct); pErr != nil {
			t.Fatal(pErr)
		}
	}
	mb.getDelay = 25 * time.Millisecond
	mb.resetRecords()
	if err := eng.RunOrphanBlobGC(ctx); err != nil {
		t.Fatalf("RunOrphanBlobGC: %v", err)
	}
	if peak := mb.maxConcurrent.Load(); peak < 2 {
		t.Fatalf("expected parallel RunOrphanBlobGC chunk fetch concurrency >= 2, got %d", peak)
	}
}

func BenchmarkWave3EncryptChunkPrebuiltAEAD(b *testing.B) {
	epochKey := make([]byte, 32)
	_, _ = rand.Read(epochKey)
	sub, err := DeriveEpochSubkeys(epochKey, "space_bench", 1)
	if err != nil {
		b.Fatal(err)
	}
	eng := &Engine{}
	ops := make([]domain.SyncOp, 20)
	for i := range ops {
		ops[i] = domain.SyncOp{
			OpID:       fmt.Sprintf("op_%d", i),
			HLC:        fmt.Sprintf("1700000000000-%d-host_a", i),
			HostID:     "host_a",
			EntityType: "task",
			EntityKey:  fmt.Sprintf("local:task_%d", i),
			Field:      "summary",
			OpKind:     "set",
			ValueJSON:  `"Implemented pre-built cipher.AEAD reuse across sync chunk encryption."`,
		}
	}
	env := OpChunkEnvelope{
		ProtocolMajor: domain.SyncProtocolMajor,
		ProtocolMinor: domain.SyncProtocolMinor,
		Kind:          "ops",
		SpaceID:       "space_bench",
		Epoch:         1,
		HostID:        "host_a",
		CreatedAt:     time.Unix(1700000000, 0).UTC(),
		Ops:           ops,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ct, err := eng.encryptChunkWithAEAD(sub.OpsAEAD, sub.OpsKey, "space_bench", 1, "host_a", "hosts/host_a/ops/0001.enc", env)
		if err != nil || len(ct) == 0 {
			b.Fatalf("encryptChunkWithAEAD failed: %v", err)
		}
	}
}
