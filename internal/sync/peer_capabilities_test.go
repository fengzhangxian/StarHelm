package sync

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sync/mailbox"
)

func TestSyncPeerProfileCapabilitiesReposAndSigChangeRepublish(t *testing.T) {
	ctx := context.Background()
	stA, engA, _, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	// Configure local repo mappings on Host A.
	if err := stA.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: "github.com/acme/starhelm",
		RepoName:        "starhelm",
		LocalPath:       t.TempDir(),
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}

	var capMu sync.Mutex
	maxConc := 4
	stations := []domain.SyncPeerStation{
		{
			ID:           domain.StationClaude,
			Name:         "Claude Code",
			Ready:        true,
			DefaultModel: "claude-sonnet-4-6",
		},
		{
			ID:        domain.StationOrca,
			Name:      "Orca",
			Ready:     true,
			SubAgents: []string{"claude", "codex"},
		},
	}
	engA.SetHostCapabilitiesProvider(func() (int, []domain.SyncPeerStation) {
		capMu.Lock()
		defer capMu.Unlock()
		cp := append([]domain.SyncPeerStation(nil), stations...)
		return maxConc, cp
	})

	// Initial throttled publish must emit full capabilities and repo entries.
	if err := engA.publishProfileThrottled(ctx, false); err != nil {
		t.Fatalf("publishProfileThrottled #1: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce #1: %v", err)
	}

	findPeerA := func() *domain.SyncPeerProfile {
		st := engB.Status(ctx)
		for i := range st.Peers {
			if st.Peers[i].HostID == engA.SelfHostID() {
				cp := st.Peers[i]
				return &cp
			}
		}
		return nil
	}

	peerA := findPeerA()
	if peerA == nil {
		t.Fatal("expected Host B to see Host A peer profile")
	}
	if peerA.MaxConcurrency != 4 {
		t.Fatalf("expected MaxConcurrency=4, got %d", peerA.MaxConcurrency)
	}
	if len(peerA.ReadyStations) != 2 || peerA.ReadyStations[0].ID != domain.StationClaude || peerA.ReadyStations[0].DefaultModel != "claude-sonnet-4-6" {
		t.Fatalf("unexpected ReadyStations: %+v", peerA.ReadyStations)
	}
	if len(peerA.ReadyStations[1].SubAgents) != 2 || peerA.ReadyStations[1].SubAgents[1] != "codex" {
		t.Fatalf("unexpected Orca SubAgents: %+v", peerA.ReadyStations[1].SubAgents)
	}
	if len(peerA.MappedRepos) != 1 || peerA.MappedRepos[0] != "starhelm" {
		t.Fatalf("expected backward-compat MappedRepos=[starhelm], got %+v", peerA.MappedRepos)
	}
	if len(peerA.RepoEntries) != 1 || peerA.RepoEntries[0].CanonicalID != "github.com/acme/starhelm" || peerA.RepoEntries[0].Name != "starhelm" {
		t.Fatalf("unexpected RepoEntries: %+v", peerA.RepoEntries)
	}

	// Verify unchanged signature is throttled (no republish within profilePublishMinGap).
	engA.mu.RLock()
	prevPubAt := engA.lastProfileAt
	prevSig := engA.lastProfileSig
	engA.mu.RUnlock()
	if err := engA.publishProfileThrottled(ctx, false); err != nil {
		t.Fatalf("publishProfileThrottled unchanged: %v", err)
	}
	engA.mu.RLock()
	if !engA.lastProfileAt.Equal(prevPubAt) || engA.lastProfileSig != prevSig {
		engA.mu.RUnlock()
		t.Fatalf("expected unchanged profile to be throttled without republish")
	}
	engA.mu.RUnlock()

	// Change MaxConcurrency + station readiness + add second repo -> signature must change and republish immediately (force=false).
	capMu.Lock()
	maxConc = 8
	stations[0].Ready = false
	capMu.Unlock()
	if err := stA.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: "github.com/acme/payments",
		RepoName:        "payments",
		LocalPath:       t.TempDir(),
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping #2: %v", err)
	}

	if err := engA.publishProfileThrottled(ctx, false); err != nil {
		t.Fatalf("publishProfileThrottled #2: %v", err)
	}
	engA.mu.RLock()
	newSig := engA.lastProfileSig
	engA.mu.RUnlock()
	if newSig == prevSig {
		t.Fatalf("expected profile signature to change after capability/repo mutation")
	}

	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce #2: %v", err)
	}
	peerA = findPeerA()
	if peerA == nil {
		t.Fatal("expected Host B to see updated Host A peer profile")
	}
	if peerA.MaxConcurrency != 8 {
		t.Fatalf("expected updated MaxConcurrency=8, got %d", peerA.MaxConcurrency)
	}
	if len(peerA.ReadyStations) != 2 || peerA.ReadyStations[0].Ready {
		t.Fatalf("expected Claude Ready=false after capability change, got %+v", peerA.ReadyStations)
	}
	if len(peerA.RepoEntries) != 2 {
		t.Fatalf("expected 2 RepoEntries after adding mapping, got %+v", peerA.RepoEntries)
	}
}

func TestSyncPeerProfileBackwardCompatibleJSON(t *testing.T) {
	// Older peer JSON without new fields must unmarshal cleanly.
	legacyJSON := `{"hostId":"h1","hostName":"Legacy-PC","role":"desktop_admin","activeRuns":1,"lastHeartbeat":"2026-12-20T00:00:00Z","mappedRepos":["demo"]}`
	var prof domain.SyncPeerProfile
	if err := json.Unmarshal([]byte(legacyJSON), &prof); err != nil {
		t.Fatalf("unmarshal legacy profile: %v", err)
	}
	if prof.HostID != "h1" || prof.MaxConcurrency != 0 || len(prof.ReadyStations) != 0 || len(prof.RepoEntries) != 0 {
		t.Fatalf("unexpected legacy unmarshal result: %+v", prof)
	}

	// Marshaling profile with zero/empty new fields must omit them for backward compat.
	prof.LastHeartbeat = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	raw, err := json.Marshal(prof)
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	s := string(raw)
	if strings.Contains(s, "maxConcurrency") || strings.Contains(s, "readyStations") || strings.Contains(s, "repoEntries") || strings.Contains(s, "mobileConnectEnabled") {
		t.Fatalf("expected omitempty on zero/empty capability fields, got: %s", s)
	}
}

func TestMobileConnectEnabledProfilePublish(t *testing.T) {
	ctx := context.Background()
	_, engA, _, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	var flagMu sync.Mutex
	connectOn := true
	mobileConnectOn := false // peerRelayOnly mode: desktop-peer tunnel ON, Mobile Connect OFF

	engA.SetConnectEnabledProvider(func() bool {
		flagMu.Lock()
		defer flagMu.Unlock()
		return connectOn
	})
	engA.SetMobileConnectEnabledProvider(func() bool {
		flagMu.Lock()
		defer flagMu.Unlock()
		return mobileConnectOn
	})

	if err := engA.publishProfileThrottled(ctx, false); err != nil {
		t.Fatalf("publishProfileThrottled peerRelayOnly: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce #1: %v", err)
	}

	findPeerA := func() *domain.SyncPeerProfile {
		st := engB.Status(ctx)
		for i := range st.Peers {
			if st.Peers[i].HostID == engA.SelfHostID() {
				cp := st.Peers[i]
				return &cp
			}
		}
		return nil
	}

	peerA := findPeerA()
	if peerA == nil {
		t.Fatal("expected Host B to see Host A peer profile")
	}
	if peerA.ConnectEnabled == nil || !*peerA.ConnectEnabled {
		t.Fatalf("expected peerRelayOnly host to publish ConnectEnabled=true, got %v", peerA.ConnectEnabled)
	}
	if peerA.MobileConnectEnabled == nil || *peerA.MobileConnectEnabled {
		t.Fatalf("expected peerRelayOnly host to publish MobileConnectEnabled=false, got %v", peerA.MobileConnectEnabled)
	}

	// Enabling full Mobile Connect must change profile signature and republish MobileConnectEnabled=true
	// even while ConnectEnabled remains true.
	flagMu.Lock()
	mobileConnectOn = true
	flagMu.Unlock()

	if err := engA.publishProfileThrottled(ctx, false); err != nil {
		t.Fatalf("publishProfileThrottled fullConnect: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce #2: %v", err)
	}

	peerA = findPeerA()
	if peerA == nil {
		t.Fatal("expected Host B to see updated Host A peer profile")
	}
	if peerA.ConnectEnabled == nil || !*peerA.ConnectEnabled {
		t.Fatalf("expected full-Connect host to publish ConnectEnabled=true, got %v", peerA.ConnectEnabled)
	}
	if peerA.MobileConnectEnabled == nil || !*peerA.MobileConnectEnabled {
		t.Fatalf("expected full-Connect host to publish MobileConnectEnabled=true, got %v", peerA.MobileConnectEnabled)
	}
}

func TestHandleWakeEventProfileRefreshesPeerOnlineImmediately(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	_, engA, _, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)
	engB.nowFn = func() time.Time { return now }

	hostA := engA.SelfHostID()
	engB.mu.Lock()
	engB.peers[hostA] = domain.SyncPeerProfile{
		HostID:        hostA,
		HostName:      "公司主机",
		Online:        false,
		LastHeartbeat: now.Add(-10 * time.Minute),
	}
	engB.mu.Unlock()

	// Receiving a Relay WS profile.enc wake event from hostA must flip hostA online immediately
	// without queuing an unnecessary full ops/ sync wake!
	engB.handleWakeEvent(mailbox.WakeEvent{
		Type:   "wake",
		HostID: hostA,
		Key:    "hosts/" + hostA + "/profile.enc",
	})

	engB.mu.RLock()
	p := engB.peers[hostA]
	_, queuedOpsWake := engB.pendingWakeHosts[hostA]
	engB.mu.RUnlock()
	if !p.Online || !p.LastHeartbeat.Equal(now) {
		t.Fatalf("expected peer %s immediately online at %v, got online=%v hb=%v", hostA, now, p.Online, p.LastHeartbeat)
	}
	if queuedOpsWake {
		t.Fatalf("expected profile.enc wake NOT to trigger redundant ops/ sync wake")
	}

	// Verify cadence math: lockedPollInterval (120s) >= profilePublishMinGap (90s) so no heartbeat is skipped,
	// and worst-case sender + receiver poll (2*180s = 6m) stays strictly below peerOnlineWindow (7m).
	if lockedPollInterval < profilePublishMinGap {
		t.Fatalf("lockedPollInterval (%v) < profilePublishMinGap (%v) would skip every other heartbeat", lockedPollInterval, profilePublishMinGap)
	}
	if 2*wsConnectedPollInterval >= peerOnlineWindow {
		t.Fatalf("worst-case 2x wsConnectedPollInterval (%v) must stay below peerOnlineWindow (%v)", 2*wsConnectedPollInterval, peerOnlineWindow)
	}
}
