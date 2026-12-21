package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"starhelm/internal/connect"
	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func makeTestDiffBlob(t *testing.T, diffs map[string]domain.FileDiffResult) (string, []byte) {
	t.Helper()
	raw, err := json.Marshal(diffs)
	if err != nil {
		t.Fatalf("marshal diffs: %v", err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	gz := buf.Bytes()
	sum := sha256.Sum256(gz)
	return hex.EncodeToString(sum[:]), gz
}

func TestGetTaskFileDiffFallsBackToSyncedDiffBlob(t *testing.T) {
	ctx := context.Background()
	svc, _, selfHostID := setupWave41SyncService(t)

	diffSHA, diffGZ := makeTestDiffBlob(t, map[string]domain.FileDiffResult{
		"bffoona/src/Policy.java": {
			FilePath:  "bffoona/src/Policy.java",
			Diff:      "@@ -1 +1 @@\n-old\n+new\n",
			Additions: 1,
			Deletions: 1,
		},
	})
	svc.sched.SetBlobTransfer(
		func(_ context.Context, _ string, _ []byte) error { return nil },
		func(_ context.Context, sha string) ([]byte, error) {
			if sha == diffSHA {
				return diffGZ, nil
			}
			return nil, errors.New("missing blob")
		},
	)

	now := time.Now().UTC()
	// Case 1: Local owner task with NO local workspace/repo path (e.g. after cross-device takeover).
	localTask := domain.Task{
		ID:              "tsk_local_no_ws",
		Source:          domain.SourceYunxiao,
		Title:           "Local takeover without workspace",
		Status:          domain.StatusReview,
		OwnerHostID:     selfHostID,
		DiffsBlobSHA256: diffSHA,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := svc.store.SaveTask(ctx, localTask); err != nil {
		t.Fatalf("SaveTask localTask: %v", err)
	}

	got1, err := svc.Call(ctx, "getTaskFileDiff", json.RawMessage(`{"taskId":"tsk_local_no_ws","filePath":"bffoona/src/Policy.java"}`))
	if err != nil {
		t.Fatalf("getTaskFileDiff local fallback failed: %v", err)
	}
	res1, ok := got1.(domain.FileDiffResult)
	if !ok || !strings.Contains(res1.Diff, "+new") {
		t.Fatalf("unexpected local fallback diff result: %+v", got1)
	}

	// Case 2: Remote owner host is offline/unreachable -> falls back to synced E2EE DiffsBlobSHA256.
	remoteTask := domain.Task{
		ID:              "tsk_remote_offline",
		Source:          domain.SourceYunxiao,
		Title:           "Remote host offline",
		Status:          domain.StatusReview,
		OwnerHostID:     "peer_offline_host",
		DiffsBlobSHA256: diffSHA,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := svc.store.SaveTask(ctx, remoteTask); err != nil {
		t.Fatalf("SaveTask remoteTask: %v", err)
	}
	svc.callRemoteOwnerActionFn = func(_ context.Context, _, _ string, _ map[string]any, _ time.Duration) (connectproto.MobileRPCResponse, error) {
		return connectproto.MobileRPCResponse{}, &connect.PeerUnreachableError{HostID: "peer_offline_host", Reason: "offline"}
	}

	got2, err := svc.Call(ctx, "getTaskFileDiff", json.RawMessage(`{"taskId":"tsk_remote_offline","filePath":"bffoona/src/Policy.java"}`))
	if err != nil {
		t.Fatalf("getTaskFileDiff remote fallback failed: %v", err)
	}
	res2, ok := got2.(domain.FileDiffResult)
	if !ok || !strings.Contains(res2.Diff, "+new") {
		t.Fatalf("unexpected remote fallback diff result: %+v", got2)
	}
}
