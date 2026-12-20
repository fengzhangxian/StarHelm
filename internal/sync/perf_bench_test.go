package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

type listCallRecord struct {
	prefix      string
	after       string
	ifNoneMatch string
	notModified bool
}

type trackingIncrementalMailbox struct {
	*mailbox.MemoryMailbox
	mu            sync.Mutex
	version       int
	listCalls     []listCallRecord
	getDelay      time.Duration
	activeGets    atomic.Int32
	maxConcurrent atomic.Int32
	getCount      atomic.Int32
}

var _ mailbox.IncrementalLister = (*trackingIncrementalMailbox)(nil)

func newTrackingIncrementalMailbox() *trackingIncrementalMailbox {
	return &trackingIncrementalMailbox{
		MemoryMailbox: mailbox.NewMemoryMailbox(true),
	}
}

func (m *trackingIncrementalMailbox) bumpVersion() {
	m.mu.Lock()
	m.version++
	m.mu.Unlock()
}

func (m *trackingIncrementalMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	etag, err := m.MemoryMailbox.Put(ctx, key, data)
	if err == nil {
		m.bumpVersion()
	}
	return etag, err
}

func (m *trackingIncrementalMailbox) PutWithOptions(ctx context.Context, key string, data []byte, expectedETag string, checkCAS bool, opts mailbox.PutOptions) (string, error) {
	etag, err := m.MemoryMailbox.PutWithOptions(ctx, key, data, expectedETag, checkCAS, opts)
	if err == nil {
		m.bumpVersion()
	}
	return etag, err
}

func (m *trackingIncrementalMailbox) ListWithOptions(ctx context.Context, prefix, after, ifNoneMatch string) ([]mailbox.MailboxObject, string, bool, error) {
	all, err := m.MemoryMailbox.List(ctx, prefix)
	if err != nil {
		return nil, "", false, err
	}
	var filtered []mailbox.MailboxObject
	for _, o := range all {
		if after != "" && o.Key <= after {
			continue
		}
		filtered = append(filtered, o)
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].Key < filtered[j].Key })

	m.mu.Lock()
	ver := m.version
	etag := fmt.Sprintf(`W/"v%d:%s:%s"`, ver, prefix, after)
	notMod := ifNoneMatch != "" && ifNoneMatch == etag
	m.listCalls = append(m.listCalls, listCallRecord{
		prefix:      prefix,
		after:       after,
		ifNoneMatch: ifNoneMatch,
		notModified: notMod,
	})
	m.mu.Unlock()
	if notMod {
		return nil, etag, true, nil
	}
	return filtered, etag, false, nil
}

func (m *trackingIncrementalMailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	m.getCount.Add(1)
	cur := m.activeGets.Add(1)
	for {
		prev := m.maxConcurrent.Load()
		if cur <= prev || m.maxConcurrent.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer m.activeGets.Add(-1)
	if m.getDelay > 0 {
		time.Sleep(m.getDelay)
	}
	return m.MemoryMailbox.Get(ctx, key)
}

func (m *trackingIncrementalMailbox) resetRecords() {
	m.mu.Lock()
	m.listCalls = nil
	m.mu.Unlock()
	m.maxConcurrent.Store(0)
	m.getCount.Store(0)
}

func (m *trackingIncrementalMailbox) snapshotListCalls() []listCallRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]listCallRecord, len(m.listCalls))
	copy(out, m.listCalls)
	return out
}

func TestPullRemoteHostsPerHostAfterCursorAndParallelOrder(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mb := newTrackingIncrementalMailbox()
	now := time.Now().UTC().Truncate(time.Second)
	var clockMu sync.Mutex
	curNow := now
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	const (
		spaceID = "space_perf_test"
		selfID  = "host_self"
		peerID  = "host_peer_b"
		epoch   = 1
	)
	epochKey := make([]byte, 32)
	_, _ = rand.Read(epochKey)
	sub, err := DeriveEpochSubkeys(epochKey, spaceID, epoch)
	if err != nil {
		t.Fatalf("DeriveEpochSubkeys: %v", err)
	}

	eng := NewEngine(EngineOptions{
		Store:   st,
		NowFunc: nowFn,
	})
	eng.mu.Lock()
	eng.enabled = true
	eng.hostID = selfID
	eng.hostName = "Self-PC"
	eng.mb = mb
	eng.epochKey = epochKey
	eng.subkeys = sub
	eng.clock = NewClock(selfID, nowFn)
	eng.meta = &domain.SyncSpaceMeta{
		SpaceID:    spaceID,
		HostID:     selfID,
		GroupEpoch: epoch,
	}
	eng.group = &domain.SyncSpaceGroup{
		SpaceID: spaceID,
		Epoch:   epoch,
		Members: []domain.SyncGroupMember{
			{HostID: selfID, HostName: "Self-PC", Role: domain.SyncRoleDesktopAdmin},
			{HostID: peerID, HostName: "Peer-PC", Role: domain.SyncRoleDesktopAdmin},
		},
	}
	eng.mu.Unlock()

	peerClock := NewClock(peerID, nowFn)
	putPeerTitleChunk := func(seq int, title string) string {
		t.Helper()
		hlc := peerClock.Next()
		key := fmt.Sprintf("hosts/%s/ops/%016x_%04d.enc", peerID, uint64(nowFn().UnixMilli()), seq)
		val, _ := json.Marshal(title)
		env := OpChunkEnvelope{
			ProtocolMajor: domain.SyncProtocolMajor,
			ProtocolMinor: domain.SyncProtocolMinor,
			Kind:          "ops",
			SpaceID:       spaceID,
			Epoch:         epoch,
			HostID:        peerID,
			CreatedAt:     nowFn(),
			Ops: []domain.SyncOp{
				{
					OpID:       fmt.Sprintf("op_%d", seq),
					HLC:        hlc,
					HostID:     peerID,
					EntityType: "task",
					EntityKey:  "local:task_order_1",
					Field:      "title",
					OpKind:     "set",
					ValueJSON:  string(val),
				},
			},
		}
		ct, cErr := eng.encryptChunk(sub.OpsKey, spaceID, epoch, peerID, key, env)
		if cErr != nil {
			t.Fatalf("encryptChunk: %v", cErr)
		}
		if _, pErr := mb.Put(ctx, key, ct); pErr != nil {
			t.Fatalf("mb.Put %s: %v", key, pErr)
		}
		return key
	}

	// Seed initial chunk 1.
	chunk1 := putPeerTitleChunk(1, "v1")

	// 1. First pullRemoteHosts: full hosts/ discovery (lastFullHostDiscover is zero).
	mb.resetRecords()
	if _, err := eng.pullRemoteHosts(ctx); err != nil {
		t.Fatalf("pull #1 failed: %v", err)
	}
	calls1 := mb.snapshotListCalls()
	if len(calls1) != 1 || calls1[0].prefix != "hosts/" || calls1[0].after != "" {
		t.Fatalf("pull #1 expected single full hosts/ discovery, got %+v", calls1)
	}
	cur, _ := st.GetSyncCursor(ctx, peerID)
	if cur == nil || cur.LastChunk != chunk1 {
		t.Fatalf("pull #1 expected cursor=%s, got %+v", chunk1, cur)
	}

	// 2. Second pullRemoteHosts (within 10m, no changes): must use per-host ?after=cursor.LastChunk!
	mb.resetRecords()
	if _, err := eng.pullRemoteHosts(ctx); err != nil {
		t.Fatalf("pull #2 failed: %v", err)
	}
	calls2 := mb.snapshotListCalls()
	if len(calls2) != 2 {
		t.Fatalf("pull #2 expected 2 per-host list calls (ops + snapshots), got %+v", calls2)
	}
	if calls2[0].prefix != "hosts/"+peerID+"/ops/" || calls2[0].after != chunk1 {
		t.Fatalf("pull #2 expected ops list with after=%s, got %+v", chunk1, calls2[0])
	}
	if calls2[1].prefix != "hosts/"+peerID+"/snapshots/" || calls2[1].after != "" {
		t.Fatalf("pull #2 expected snapshots list, got %+v", calls2[1])
	}

	// 3. Third pullRemoteHosts (still no changes): BOTH per-host calls must hit 304 Not Modified (0 gets).
	mb.resetRecords()
	if _, err := eng.pullRemoteHosts(ctx); err != nil {
		t.Fatalf("pull #3 failed: %v", err)
	}
	calls3 := mb.snapshotListCalls()
	if len(calls3) != 2 || !calls3[0].notModified || !calls3[1].notModified {
		t.Fatalf("pull #3 expected both per-host lists to return 304 Not Modified, got %+v", calls3)
	}
	if got := mb.getCount.Load(); got != 0 {
		t.Fatalf("pull #3 expected 0 Get calls on 304, got %d", got)
	}

	// 4. Write 6 new op chunks (v2..v7) and pull with 15ms Get latency to verify parallel fetch + strict key order!
	var lastValidKey string
	for seq := 2; seq <= 7; seq++ {
		lastValidKey = putPeerTitleChunk(seq, fmt.Sprintf("v%d", seq))
	}
	mb.getDelay = 15 * time.Millisecond
	mb.resetRecords()
	if _, err := eng.pullRemoteHosts(ctx); err != nil {
		t.Fatalf("pull #4 failed: %v", err)
	}
	mb.getDelay = 0
	if peak := mb.maxConcurrent.Load(); peak < 2 || peak > pullChunkWorkers {
		t.Fatalf("pull #4 expected bounded parallel Get concurrency in [2..%d], got peak=%d", pullChunkWorkers, peak)
	}
	calls4 := mb.snapshotListCalls()
	if len(calls4) != 2 || calls4[0].after != chunk1 {
		t.Fatalf("pull #4 expected per-host ops list with after=%s, got %+v", chunk1, calls4)
	}
	cur, _ = st.GetSyncCursor(ctx, peerID)
	if cur == nil || cur.LastChunk != lastValidKey {
		t.Fatalf("pull #4 expected cursor=%s, got %+v", lastValidKey, cur)
	}
	tid, err := st.ResolveTaskIDBySyncKey(ctx, "local:task_order_1")
	if err != nil || tid == "" {
		t.Fatalf("ResolveTaskIDBySyncKey failed: id=%q err=%v", tid, err)
	}
	task, err := st.GetTask(ctx, tid)
	if err != nil || task == nil || task.Title != "v7" {
		t.Fatalf("pull #4 expected strict-order final title=v7, got task=%+v err=%v", task, err)
	}

	// 5. Write chunk 8 (valid v8), chunk 9 (corrupt ciphertext), chunk 10 (valid v10).
	// Verify chunk 8 applies, cursor stops at chunk 8, and chunk 10 is NOT applied out of order!
	chunk8 := putPeerTitleChunk(8, "v8")
	corruptKey := fmt.Sprintf("hosts/%s/ops/%016x_%04d.enc", peerID, uint64(nowFn().UnixMilli()), 9)
	if _, err := mb.Put(ctx, corruptKey, []byte("corrupt-ciphertext-bytes")); err != nil {
		t.Fatalf("put corrupt chunk: %v", err)
	}
	_ = putPeerTitleChunk(10, "v10")

	mb.resetRecords()
	if _, err := eng.pullRemoteHosts(ctx); err != nil {
		t.Fatalf("pull #5 unexpected fatal error: %v", err)
	}
	cur, _ = st.GetSyncCursor(ctx, peerID)
	if cur == nil || cur.LastChunk != chunk8 {
		t.Fatalf("pull #5 expected cursor to stop at %s before corrupt chunk 9, got %+v", chunk8, cur)
	}
	task, err = st.GetTask(ctx, tid)
	if err != nil || task == nil || task.Title != "v8" {
		t.Fatalf("pull #5 expected title=v8 (chunk 10 must not be applied past corrupt chunk 9), got task=%+v err=%v", task, err)
	}

	// 6. Advance clock by 11 minutes -> must fall back to full hosts/ discovery.
	clockMu.Lock()
	curNow = curNow.Add(11 * time.Minute)
	clockMu.Unlock()
	mb.resetRecords()
	if _, err := eng.pullRemoteHosts(ctx); err != nil {
		t.Fatalf("pull #6 failed: %v", err)
	}
	calls6 := mb.snapshotListCalls()
	if len(calls6) != 1 || calls6[0].prefix != "hosts/" {
		t.Fatalf("pull #6 expected fallback to full hosts/ discovery after 10m, got %+v", calls6)
	}
}

func TestCollectBlobRefsFromOpsPreFilterAccuracy(t *testing.T) {
	ops := []domain.SyncOp{
		{
			EntityType: "blob_ref",
			ValueJSON:  `{"blobSha256":"AABBCC01"}`,
		},
		{
			EntityType: "run",
			ValueJSON:  `{"runId":"r1","deltaBlobSha256":"  DDEEFF02  "}`,
		},
		{
			EntityType: "chat",
			ValueJSON:  `{"message":"hi","attachments":[{"name":"a.png","blobSha256":"11223303"},{"name":"b.png","blobSha256":"44556604"}]}`,
		},
		{
			EntityType: "task",
			ValueJSON:  `{"blobHash":"77889905"}`,
		},
		{
			EntityType: "custom_entity",
			ValueJSON:  `{"blobSha256":"99AA0006"}`,
		},
		// Non-blob ops that must be skipped cleanly by the pre-filter:
		{
			EntityType: "task",
			ValueJSON:  `{"title":"Fix login timeout","status":"running","summary":"investigating"}`,
		},
		{
			EntityType: "step",
			ValueJSON:  `{"kind":"tool","output":"not-json-but-skipped-safely"}`,
		},
		{
			EntityType: "comment",
			ValueJSON:  `{malformed json without blob fields`,
		},
		{
			EntityType: "settings",
			ValueJSON:  `{"defaultWorkspace":"D:/work"}`,
		},
	}

	refs := map[string]bool{}
	collectBlobRefsFromOps(ops, refs)

	want := []string{"aabbcc01", "ddeeff02", "11223303", "44556604", "77889905", "99aa0006"}
	if len(refs) != len(want) {
		t.Fatalf("expected %d blob refs, got %d: %+v", len(want), len(refs), refs)
	}
	for _, h := range want {
		if !refs[h] {
			t.Fatalf("missing expected blob hash %q in %+v", h, refs)
		}
	}
}

func TestRelayMailboxGzipListAndHighConcurrencyTransport(t *testing.T) {
	_, priv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}

	var gotAcceptEncoding string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAcceptEncoding = r.Header.Get("Accept-Encoding")
		if r.Header.Get("If-None-Match") == `W/"v1:hosts/h1/ops/:"` {
			w.Header().Set("ETag", `W/"v1:hosts/h1/ops/:"`)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"objects": []mailbox.MailboxObject{
				{Key: "hosts/h1/ops/0001.enc", ETag: "e1", Size: 128},
			},
			"usedBytes":  128,
			"quotaBytes": 1024,
		})
		var gzBuf bytes.Buffer
		gz := gzip.NewWriter(&gzBuf)
		_, _ = gz.Write(payload)
		_ = gz.Close()

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("ETag", `W/"v1:hosts/h1/ops/:"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(gzBuf.Bytes())
	}))
	defer srv.Close()

	rm := mailbox.NewRelayMailbox(srv.URL, "space_gz", priv)
	objs, etag, notMod, err := rm.ListWithOptions(context.Background(), "hosts/h1/ops/", "", "")
	if err != nil {
		t.Fatalf("ListWithOptions gzip failed: %v", err)
	}
	if !strings.Contains(strings.ToLower(gotAcceptEncoding), "gzip") {
		t.Fatalf("expected Accept-Encoding: gzip header, got %q", gotAcceptEncoding)
	}
	if notMod || len(objs) != 1 || objs[0].Key != "hosts/h1/ops/0001.enc" || etag == "" {
		t.Fatalf("unexpected gzip list result: objs=%+v etag=%q notMod=%v", objs, etag, notMod)
	}

	// Verify 304 Not Modified round-trip works cleanly with Accept-Encoding: gzip.
	objs2, _, notMod2, err := rm.ListWithOptions(context.Background(), "hosts/h1/ops/", "", etag)
	if err != nil || !notMod2 || len(objs2) != 0 {
		t.Fatalf("expected 304 Not Modified on matching ETag, got objs=%+v notMod=%v err=%v", objs2, notMod2, err)
	}
}

func BenchmarkEncryptChunkPooled(b *testing.B) {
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
			ValueJSON:  `"Implemented bounded parallel sync chunk fetch and pooled gzip compression with strict cursor ordering."`,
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
		ct, err := eng.encryptChunk(sub.OpsKey, "space_bench", 1, "host_a", "hosts/host_a/ops/0001.enc", env)
		if err != nil || len(ct) == 0 {
			b.Fatalf("encryptChunk failed: %v", err)
		}
	}
}

func BenchmarkCollectBlobRefsFromOps5000(b *testing.B) {
	ops := make([]domain.SyncOp, 5000)
	for i := range ops {
		switch {
		case i%100 == 0:
			ops[i] = domain.SyncOp{
				EntityType: "blob_ref",
				ValueJSON:  fmt.Sprintf(`{"blobSha256":"%064x"}`, i),
			}
		case i%100 == 1:
			ops[i] = domain.SyncOp{
				EntityType: "run",
				ValueJSON:  fmt.Sprintf(`{"runId":"r%d","deltaBlobSha256":"%064x"}`, i, i+10000),
			}
		case i%100 == 2:
			ops[i] = domain.SyncOp{
				EntityType: "chat",
				ValueJSON:  fmt.Sprintf(`{"text":"hello","attachments":[{"blobSha256":"%064x"}]}`, i+20000),
			}
		default:
			ops[i] = domain.SyncOp{
				EntityType: "task",
				ValueJSON:  `{"title":"Optimize sync hot path","status":"running","summary":"Working on incremental listing and worker pools"}`,
			}
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		refs := make(map[string]bool, 256)
		collectBlobRefsFromOps(ops, refs)
		if len(refs) != 150 {
			b.Fatalf("expected 150 refs, got %d", len(refs))
		}
	}
}
