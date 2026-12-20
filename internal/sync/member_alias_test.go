package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestEngineStatusAndSetMemberAlias(t *testing.T) {
	ctx := context.Background()
	_, engA, _, engB, mb := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	hostA := engA.SelfHostID()
	hostB := engB.SelfHostID()
	origNameA := engA.SelfHostName()

	// Publish both profiles so each engine has the other in e.peers.
	if err := engA.publishProfileThrottled(ctx, true); err != nil {
		t.Fatalf("engA publishProfile: %v", err)
	}
	if err := engB.publishProfileThrottled(ctx, true); err != nil {
		t.Fatalf("engB publishProfile: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA SyncOnce: %v", err)
	}
	var origMemberNameA, origMemberNameB string
	for _, m := range engA.Status(ctx).Members {
		if m.HostID == hostA {
			origMemberNameA = m.HostName
		}
		if m.HostID == hostB {
			origMemberNameB = m.HostName
		}
	}

	// Capture emitted sync:status events.
	var emitMu sync.Mutex
	var emitted []*domain.SyncStatus
	engA.emitFn = func(event string, payload any) {
		if event == "sync:status" {
			if st, ok := payload.(*domain.SyncStatus); ok {
				emitMu.Lock()
				emitted = append(emitted, st)
				emitMu.Unlock()
			}
		}
	}

	// Validation: empty hostID and unknown member must fail.
	if _, err := engA.SetMemberAlias(ctx, "  ", "Bad"); err == nil {
		t.Fatal("expected error for empty targetHostID")
	}
	if _, err := engA.SetMemberAlias(ctx, "host-does-not-exist", "Bad"); err == nil {
		t.Fatal("expected error for unknown member hostID")
	}

	// Rename peer hostB on engA.
	st, err := engA.SetMemberAlias(ctx, hostB, "公司 MacBook Pro")
	if err != nil {
		t.Fatalf("SetMemberAlias hostB: %v", err)
	}
	if st.MemberAliases[hostB] != "公司 MacBook Pro" {
		t.Fatalf("expected MemberAliases[%s]=公司 MacBook Pro, got %+v", hostB, st.MemberAliases)
	}
	if st.HostName != origNameA {
		t.Fatalf("expected self HostName unchanged (%q), got %q", origNameA, st.HostName)
	}
	var foundMemberB, foundPeerB bool
	for _, m := range st.Members {
		if m.HostID == hostB {
			foundMemberB = true
			if m.CustomName != "公司 MacBook Pro" {
				t.Fatalf("expected Members[hostB].CustomName=公司 MacBook Pro, got %q", m.CustomName)
			}
			if m.HostName != origMemberNameB {
				t.Fatalf("expected Members[hostB].HostName preserved as %q, got %q", origMemberNameB, m.HostName)
			}
		}
	}
	for _, p := range st.Peers {
		if p.HostID == hostB {
			foundPeerB = true
			if p.HostName != "公司 MacBook Pro" {
				t.Fatalf("expected Peers[hostB].HostName overridden to 公司 MacBook Pro, got %q", p.HostName)
			}
		}
	}
	if !foundMemberB || !foundPeerB {
		t.Fatalf("missing hostB in Members (%v) or Peers (%v)", foundMemberB, foundPeerB)
	}

	// Rename self (hostA) on engA -> st.HostName and Members[hostA].CustomName update,
	// while profile.enc ALWAYS keeps the real OS hostname (never polluted with custom alias).
	st, err = engA.SetMemberAlias(ctx, hostA, "家里主力台式机")
	if err != nil {
		t.Fatalf("SetMemberAlias self: %v", err)
	}
	if st.HostName != "家里主力台式机" {
		t.Fatalf("expected self st.HostName=家里主力台式机, got %q", st.HostName)
	}
	for _, m := range st.Members {
		if m.HostID == hostA {
			if m.CustomName != "家里主力台式机" {
				t.Fatalf("expected Members[hostA].CustomName=家里主力台式机, got %q", m.CustomName)
			}
			if m.HostName != origMemberNameA {
				t.Fatalf("expected Members[hostA].HostName preserved as %q, got %q", origMemberNameA, m.HostName)
			}
		}
	}

	// Verify profile.enc on mailbox keeps real OS hostname (never overwritten by custom alias).
	readProfileName := func(targetHostID string) string {
		engA.mu.RLock()
		meta := *engA.meta
		sub := engA.subkeys
		engA.mu.RUnlock()
		objKey := fmt.Sprintf("hosts/%s/profile.enc", targetHostID)
		ct, _, gErr := mb.Get(ctx, objKey)
		if gErr != nil {
			return ""
		}
		raw, dErr := DecryptObject(sub.OpsKey, meta.SpaceID, meta.GroupEpoch, targetHostID, objKey, ct)
		if dErr != nil {
			return ""
		}
		var prof domain.SyncPeerProfile
		if json.Unmarshal(raw, &prof) != nil {
			return ""
		}
		return prof.HostName
	}

	if err := engA.publishProfileThrottled(ctx, true); err != nil {
		t.Fatalf("engA publishProfileThrottled after self alias: %v", err)
	}
	if got := readProfileName(hostA); got != origNameA {
		t.Fatalf("expected profile.enc HostName to stay real OS hostname %q, got %q", origNameA, got)
	}

	// Verify sync:status events were emitted.
	emitMu.Lock()
	emitCount := len(emitted)
	emitMu.Unlock()
	if emitCount < 2 {
		t.Fatalf("expected >=2 sync:status emissions, got %d", emitCount)
	}

	// Sync engA -> mailbox -> engB and verify engB concurrently renames hostB and receives hostA alias!
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA SyncOnce push: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB SyncOnce pull: %v", err)
	}
	stB := engB.Status(ctx)
	if stB.HostName != "公司 MacBook Pro" {
		t.Fatalf("expected engB self HostName=公司 MacBook Pro after sync, got %q", stB.HostName)
	}
	if stB.MemberAliases[hostA] != "家里主力台式机" || stB.MemberAliases[hostB] != "公司 MacBook Pro" {
		t.Fatalf("expected engB to have both aliases after sync, got %+v", stB.MemberAliases)
	}
	for _, p := range stB.Peers {
		if p.HostID == hostA && p.HostName != "家里主力台式机" {
			t.Fatalf("expected engB Peers[hostA].HostName=家里主力台式机, got %q", p.HostName)
		}
	}

	// Simulate an older peer hostB that previously published a stale aliased profile.enc into mailbox.
	engA.mu.RLock()
	metaSnap := *engA.meta
	subSnap := engA.subkeys
	engA.mu.RUnlock()
	staleProf := domain.SyncPeerProfile{
		HostID:        hostB,
		HostName:      "旧版本污染的别名",
		Role:          domain.SyncRoleDesktopAdmin,
		Online:        true,
		LastHeartbeat: time.Now().UTC(),
	}
	staleRaw, _ := json.Marshal(staleProf)
	staleObjKey := fmt.Sprintf("hosts/%s/profile.enc", hostB)
	staleCT, err := EncryptObject(subSnap.OpsKey, metaSnap.SpaceID, metaSnap.GroupEpoch, hostB, staleObjKey, staleRaw)
	if err != nil {
		t.Fatalf("EncryptObject stale profile: %v", err)
	}
	if _, err := mb.Put(ctx, staleObjKey, staleCT); err != nil {
		t.Fatalf("mb.Put stale profile: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA SyncOnce stale profile: %v", err)
	}

	// Clearing hostB alias on engA must immediately revert Peers[hostB].HostName to origMemberNameB
	// even though hostB's profile.enc contained a stale alias!
	stClearPeer, err := engA.SetMemberAlias(ctx, hostB, "")
	if err != nil {
		t.Fatalf("SetMemberAlias clear hostB: %v", err)
	}
	if _, exists := stClearPeer.MemberAliases[hostB]; exists {
		t.Fatalf("expected hostB removed from MemberAliases, got %+v", stClearPeer.MemberAliases)
	}
	for _, m := range stClearPeer.Members {
		if m.HostID == hostB && m.CustomName != "" {
			t.Fatalf("expected cleared Members[hostB].CustomName empty, got %q", m.CustomName)
		}
	}
	var peerBChecked bool
	for _, p := range stClearPeer.Peers {
		if p.HostID == hostB {
			peerBChecked = true
			if p.HostName != origMemberNameB {
				t.Fatalf("expected cleared Peers[hostB].HostName reverted to %q (not stale profile.enc), got %q", origMemberNameB, p.HostName)
			}
		}
	}
	if !peerBChecked {
		t.Fatalf("missing hostB in Peers after clearing alias")
	}

	// Clearing self alias as well (so len(aliases) == 0) must keep both self and peer reverted to original OS hostnames!
	stCleared, err := engA.SetMemberAlias(ctx, hostA, "")
	if err != nil {
		t.Fatalf("SetMemberAlias clear self: %v", err)
	}
	if stCleared.HostName != origNameA {
		t.Fatalf("expected cleared self HostName to revert to %q, got %q", origNameA, stCleared.HostName)
	}
	for _, m := range stCleared.Members {
		if m.HostID == hostA && m.CustomName != "" {
			t.Fatalf("expected cleared Members[hostA].CustomName empty, got %q", m.CustomName)
		}
	}
	for _, p := range stCleared.Peers {
		if p.HostID == hostB && p.HostName != origMemberNameB {
			t.Fatalf("expected Peers[hostB].HostName still reverted to %q when all aliases cleared, got %q", origMemberNameB, p.HostName)
		}
	}
	if got := readProfileName(hostA); got != origNameA {
		t.Fatalf("expected profile.enc HostName still %q, got %q", origNameA, got)
	}
}
