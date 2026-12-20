package sync

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func TestComputeSafeTombstoneRetentionAge(t *testing.T) {
	if tombstoneRetentionAge != 90*24*time.Hour {
		t.Fatalf("expected tombstoneRetentionAge=90d, got %v", tombstoneRetentionAge)
	}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	mkSnap := func(hostID string, age time.Duration) mailbox.MailboxObject {
		ts := now.Add(-age)
		hlc := HLC{PhysicalMs: ts.UnixMilli(), Counter: 1, HostID: hostID}.String()
		return mailbox.MailboxObject{
			Key:     fmt.Sprintf("hosts/%s/snapshots/snap_%s.enc", hostID, hlc),
			ModTime: now, // deliberately recent ModTime to prove HLC timestamp is respected
		}
	}

	// 1. No peer snapshots -> 90d floor.
	if got := computeSafeTombstoneRetentionAge(now, "host_self", []mailbox.MailboxObject{
		mkSnap("host_self", 200*24*time.Hour),
	}); got != 90*24*time.Hour {
		t.Fatalf("no peers: expected 90d, got %v", got)
	}

	// 2. Peer with recent snapshot (15d old) -> 90d floor still applies.
	if got := computeSafeTombstoneRetentionAge(now, "host_self", []mailbox.MailboxObject{
		mkSnap("host_self", time.Hour),
		mkSnap("peer_recent", 15*24*time.Hour),
	}); got != 90*24*time.Hour {
		t.Fatalf("recent peer: expected 90d, got %v", got)
	}

	// 3. Peer with old superseded snapshot (180d) AND newer snapshot (10d) -> uses latest (10d) -> 90d floor.
	if got := computeSafeTombstoneRetentionAge(now, "host_self", []mailbox.MailboxObject{
		mkSnap("peer_updated", 180*24*time.Hour),
		mkSnap("peer_updated", 10*24*time.Hour),
	}); got != 90*24*time.Hour {
		t.Fatalf("updated peer: expected 90d, got %v", got)
	}

	// 4. Offline peer whose latest snapshot is 120d old -> safeAge = 120d + 24h = 121d.
	got := computeSafeTombstoneRetentionAge(now, "host_self", []mailbox.MailboxObject{
		mkSnap("host_self", time.Minute),
		mkSnap("peer_active", 5*24*time.Hour),
		mkSnap("peer_offline", 120*24*time.Hour),
	})
	want := 121 * 24 * time.Hour
	if got != want {
		t.Fatalf("offline peer (120d): expected %v, got %v", want, got)
	}
}

func TestCompactWithPolicyProtectsTombstonesForOfflinePeer(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(tmpDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mb := mailbox.NewMemoryMailbox(true)
	eng := NewEngine(EngineOptions{
		Store: st,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return mb, nil
		},
	})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	now := time.Now().UTC()
	// Plant an offline peer holding a 120-day-old snapshot in hosts/.
	peerSnapTime := now.Add(-120 * 24 * time.Hour)
	peerSnapKey := fmt.Sprintf("hosts/peer_offline/snapshots/snap_%s.enc", HLC{
		PhysicalMs: peerSnapTime.UnixMilli(),
		Counter:    1,
		HostID:     "peer_offline",
	}.String())
	if _, err := mb.Put(ctx, peerSnapKey, []byte("peer-snapshot-payload")); err != nil {
		t.Fatalf("Put peer snapshot: %v", err)
	}

	// Seed two tombstones directly in SQLite:
	// - tb_protected (105d old): >90d floor, but NEWER than peer_offline's 120d snapshot -> MUST BE PRESERVED.
	// - tb_ancient (160d old): older than 120d + 24h -> MUST BE PRUNED.
	db, err := sql.Open("sqlite", filepath.Join(tmpDir, "starhelm.sqlite"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	protectedAt := now.Add(-105 * 24 * time.Hour)
	ancientAt := now.Add(-160 * 24 * time.Hour)
	if _, err := db.ExecContext(ctx,
		`INSERT INTO sync_tombstones (entity_type, sync_key, deleted_hlc, deleted_at) VALUES (?, ?, ?, ?), (?, ?, ?, ?)`,
		"task", "local:tb_protected", HLC{PhysicalMs: protectedAt.UnixMilli(), Counter: 1, HostID: eng.SelfHostID()}.String(), protectedAt.Format(time.RFC3339Nano),
		"task", "local:tb_ancient", HLC{PhysicalMs: ancientAt.UnixMilli(), Counter: 1, HostID: eng.SelfHostID()}.String(), ancientAt.Format(time.RFC3339Nano),
	); err != nil {
		t.Fatalf("insert tombstones: %v", err)
	}

	if err := eng.compactWithPolicy(ctx, true, false); err != nil {
		t.Fatalf("compactWithPolicy: %v", err)
	}

	countKey := func(syncKey string) int {
		t.Helper()
		var cnt int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_tombstones WHERE entity_type = 'task' AND sync_key = ?`, syncKey).Scan(&cnt); err != nil {
			t.Fatalf("query tombstone %s: %v", syncKey, err)
		}
		return cnt
	}
	if countKey("local:tb_protected") != 1 {
		t.Fatalf("expected 105d tombstone newer than offline peer's 120d snapshot to be preserved")
	}
	if countKey("local:tb_ancient") != 0 {
		t.Fatalf("expected 160d tombstone older than offline peer's 120d+24h watermark to be pruned")
	}
}

type trackingCloserMailbox struct {
	*mailbox.MemoryMailbox
	closed atomic.Int32
}

func (m *trackingCloserMailbox) Close() error {
	m.closed.Add(1)
	return nil
}

func TestEngineClosesReplacedAndTemporaryMailboxes(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var created []*trackingCloserMailbox
	eng := NewEngine(EngineOptions{
		Store: st,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			tm := &trackingCloserMailbox{MemoryMailbox: mailbox.NewMemoryMailbox(true)}
			created = append(created, tm)
			return tm, nil
		},
	})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay-1.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	if len(created) != 1 || created[0].closed.Load() != 0 {
		t.Fatalf("expected 1 open mailbox after CreateSpace, got count=%d closed=%d", len(created), created[0].closed.Load())
	}

	// Re-running Init swaps e.mb and must close the replaced prior mailbox outside the lock.
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("re-Init: %v", err)
	}
	if len(created) != 2 {
		t.Fatalf("expected 2 mailboxes created after re-Init, got %d", len(created))
	}
	if created[0].closed.Load() != 1 {
		t.Fatalf("expected prior mailbox to be closed once on swap, got %d", created[0].closed.Load())
	}
	if created[1].closed.Load() != 0 {
		t.Fatalf("expected current mailbox to remain open, got closed=%d", created[1].closed.Load())
	}

	eng.Close()
	if created[1].closed.Load() != 1 {
		t.Fatalf("expected current mailbox to be closed on Engine.Close, got %d", created[1].closed.Load())
	}
}
