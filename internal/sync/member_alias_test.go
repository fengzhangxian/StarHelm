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

	// Rename self (hostA) on engA -> st.HostName, Members[hostA].CustomName, and profile.enc all update!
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

	// Verify profile.enc on mailbox gets updated with self custom alias (async goroutine + deterministic wait).
	readProfileName := func() string {
		engA.mu.RLock()
		meta := *engA.meta
		sub := engA.subkeys
		engA.mu.RUnlock()
		objKey := fmt.Sprintf("hosts/%s/profile.enc", hostA)
		ct, _, gErr := mb.Get(ctx, objKey)
		if gErr != nil {
			return ""
		}
		raw, dErr := DecryptObject(sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hostA, objKey, ct)
		if dErr != nil {
			return ""
		}
		var prof domain.SyncPeerProfile
		if json.Unmarshal(raw, &prof) != nil {
			return ""
		}
		return prof.HostName
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if readProfileName() == "家里主力台式机" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := readProfileName(); got != "家里主力台式机" {
		t.Fatalf("expected profile.enc HostName=家里主力台式机, got %q", got)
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

	// Clearing self alias on engA restores original HostName in Status and profile.enc.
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
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if readProfileName() == origNameA {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := readProfileName(); got != origNameA {
		t.Fatalf("expected profile.enc HostName reverted to %q, got %q", origNameA, got)
	}
}
