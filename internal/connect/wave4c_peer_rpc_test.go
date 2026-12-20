package connect

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestPeerPreviewSourceMediaAndGetTaskScreenRouting(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID: "local-task-77", SyncKey: "yunxiao:proj:77", Source: domain.SourceYunxiao,
		ExternalID: "77", Title: "Peer Preview Task", Status: domain.StatusReview,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// Verify allowlist boundaries: desktop_peer allowed, mobile rejected for peer.* actions.
	for _, act := range []string{
		"peer.previewSourceMedia",
		"peer.previewInlineImage",
		"peer.previewLocalImage",
		"peer.previewLocalFile",
		"peer.getTaskScreen",
	} {
		if !IsPeerActionAllowed(PeerRoleDesktopPeer, act) {
			t.Fatalf("expected desktop_peer to allow %s", act)
		}
		if IsPeerActionAllowed(PeerRoleMobile, act) {
			t.Fatalf("expected mobile role to reject %s", act)
		}
	}

	var calledActions []string
	var lastPayload map[string]any
	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			calledActions = append(calledActions, action)
			lastPayload = nil
			_ = json.Unmarshal(raw, &lastPayload)
			return map[string]any{"ok": true, "action": action}, nil
		},
	})

	// 1. Dispatch peer.previewSourceMedia with syncKey -> must rewrite taskId and call previewSourceMedia!
	resp := mgr.executePeerRPC(ctx, "peer-pub-1", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action:  "peer.previewSourceMedia",
		Payload: json.RawMessage(`{"taskId":"remote-id-on-other-host","syncKey":"yunxiao:proj:77","mediaId":"m1"}`),
	})
	if !resp.OK {
		t.Fatalf("peer.previewSourceMedia failed: code=%s err=%s", resp.Code, resp.Error)
	}
	if len(calledActions) != 1 || calledActions[0] != "previewSourceMedia" {
		t.Fatalf("expected desktop action previewSourceMedia, got %v", calledActions)
	}
	if lastPayload["taskId"] != "local-task-77" {
		t.Fatalf("expected syncKey rewritten to local-task-77, got %v", lastPayload["taskId"])
	}

	// 2. Dispatch peer.getTaskScreen -> must rewrite taskId and call getTaskScreen!
	resp2 := mgr.executePeerRPC(ctx, "peer-pub-1", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action:  "peer.getTaskScreen",
		Payload: json.RawMessage(`{"taskId":"remote-id","syncKey":"yunxiao:proj:77"}`),
	})
	if !resp2.OK {
		t.Fatalf("peer.getTaskScreen failed: code=%s err=%s", resp2.Code, resp2.Error)
	}
	if len(calledActions) != 2 || calledActions[1] != "getTaskScreen" {
		t.Fatalf("expected desktop action getTaskScreen, got %v", calledActions)
	}
	if lastPayload["taskId"] != "local-task-77" {
		t.Fatalf("expected syncKey rewritten to local-task-77 for getTaskScreen, got %v", lastPayload["taskId"])
	}
}

func TestOnlineDesktopPeerHostIDsOrdering(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{Store: st})
	disabled := false
	enabled := true
	mgr.SetSyncCoordinator(&stubSyncCoord{
		enabled:      true,
		selfHostID:   "host-self",
		selfHostName: "Self",
		spaceID:      "space-1",
		status: &domain.SyncStatus{
			Enabled: true,
			SpaceID: "space-1",
			HostID:  "host-self",
			Peers: []domain.SyncPeerProfile{
				{HostID: "host-offline-noroute", Online: false, ConnectEnabled: &enabled},
				{HostID: "host-online-b", Online: true, ConnectEnabled: &enabled},
				{HostID: "host-offline-route", Online: false, ConnectEnabled: &enabled, ConnectRoutes: []string{"http://192.168.1.5:9000"}},
				{HostID: "host-disabled", Online: true, ConnectEnabled: &disabled},
				{HostID: "host-online-a", Online: true, ConnectEnabled: &enabled},
				{HostID: "host-self", Online: true, ConnectEnabled: &enabled},
			},
			Members: []domain.SyncGroupMember{
				{HostID: "host-self", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "host-mobile", Role: "mobile"},
				{HostID: "host-member-only", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "host-disabled", Role: domain.SyncRoleDesktopAdmin},
			},
		},
	})

	got := mgr.OnlineDesktopPeerHostIDs(ctx)
	want := []string{
		"host-online-a",
		"host-online-b",
		"host-offline-route",
		"host-member-only",
		"host-offline-noroute",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("OnlineDesktopPeerHostIDs = %v, want %v", got, want)
	}
}
