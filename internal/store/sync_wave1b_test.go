package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestDomainModelsSyncFieldsOmitEmptyAndRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// Zero values for newly added sync fields MUST omit from JSON (100% backward compatible).
	rawSJ, _ := json.Marshal(domain.SplitJob{TaskID: "t1", TaskTitle: "x", Status: domain.SplitJobDone, CreatedAt: now, UpdatedAt: now})
	if strings.Contains(string(rawSJ), "taskSyncKey") || strings.Contains(string(rawSJ), "deletedAt") {
		t.Fatalf("expected SplitJob new fields omitted when empty, got: %s", string(rawSJ))
	}
	rawRun, _ := json.Marshal(domain.AutomationRun{ID: "r1", AutomationID: "a1", Status: "completed", StartedAt: now})
	if strings.Contains(string(rawRun), "hostId") {
		t.Fatalf("expected AutomationRun.hostId omitted when empty, got: %s", string(rawRun))
	}
	rawRule, _ := json.Marshal(domain.AutomationRule{ID: "a1", Name: "n", CreatedAt: now, UpdatedAt: now})
	if strings.Contains(string(rawRule), "repoCanonicalId") {
		t.Fatalf("expected AutomationRule.repoCanonicalId omitted when empty, got: %s", string(rawRule))
	}
	rawCR, _ := json.Marshal(domain.CodeReviewItem{ID: "cr1", RepoID: "repo1", RepoName: "r", LocalID: "1", Title: "t", DisplayTitle: "t", CreatedAt: now, UpdatedAt: now})
	if strings.Contains(string(rawCR), "reviewerHostId") {
		t.Fatalf("expected CodeReviewItem.reviewerHostId omitted when empty, got: %s", string(rawCR))
	}
	rawRelRepo, _ := json.Marshal(domain.ReleaseRepoEntry{Name: "svc"})
	if strings.Contains(string(rawRelRepo), "repoCanonicalId") {
		t.Fatalf("expected ReleaseRepoEntry.repoCanonicalId omitted when empty, got: %s", string(rawRelRepo))
	}
	rawDisp, _ := json.Marshal(domain.DispatchRequest{TaskIDs: []string{"t1"}})
	if strings.Contains(string(rawDisp), "repoCanonicalId") {
		t.Fatalf("expected DispatchRequest.repoCanonicalId omitted when empty, got: %s", string(rawDisp))
	}
	rawLesson, _ := json.Marshal(domain.QualityLesson{ID: "l1", Title: "t", Rule: "r", CreatedAt: now, UpdatedAt: now})
	if strings.Contains(string(rawLesson), "deletedAt") {
		t.Fatalf("expected QualityLesson.deletedAt omitted when empty, got: %s", string(rawLesson))
	}
	rawChat, _ := json.Marshal(domain.ChatSession{ID: "c1", Title: "t", CreatedAt: now, UpdatedAt: now})
	if strings.Contains(string(rawChat), "repoCanonicalId") || strings.Contains(string(rawChat), "activeHostId") {
		t.Fatalf("expected ChatSession new fields omitted when empty, got: %s", string(rawChat))
	}
	rawChatAtt, _ := json.Marshal(domain.ChatAttachment{ID: "ca1", Name: "f.png"})
	if strings.Contains(string(rawChatAtt), "blobSha256") {
		t.Fatalf("expected ChatAttachment.blobSha256 omitted when empty, got: %s", string(rawChatAtt))
	}
	rawAtt, _ := json.Marshal(domain.Attachment{ID: "att1", TaskID: "t1", Name: "f.txt", CreatedAt: now})
	if strings.Contains(string(rawAtt), "blobSha256") {
		t.Fatalf("expected Attachment.blobSha256 omitted when empty, got: %s", string(rawAtt))
	}

	// Non-empty values round-trip cleanly.
	sj := domain.SplitJob{TaskID: "t1", TaskSyncKey: "yunxiao:org:1", DeletedAt: &now, CreatedAt: now, UpdatedAt: now}
	b, _ := json.Marshal(sj)
	var sjOut domain.SplitJob
	if err := json.Unmarshal(b, &sjOut); err != nil || sjOut.TaskSyncKey != "yunxiao:org:1" || sjOut.DeletedAt == nil {
		t.Fatalf("SplitJob round-trip failed: err=%v out=%+v", err, sjOut)
	}
	cr := domain.CodeReviewItem{ID: "cr1", ReviewerHostID: "host-a"}
	b, _ = json.Marshal(cr)
	var crOut domain.CodeReviewItem
	if err := json.Unmarshal(b, &crOut); err != nil || crOut.ReviewerHostID != "host-a" {
		t.Fatalf("CodeReviewItem round-trip failed: err=%v out=%+v", err, crOut)
	}
}

func TestSyncTaskCheckpointsTwoHostsAndBaseline(t *testing.T) {
	ctx := context.Background()
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	defer stB.Close()

	baseMs := time.Now().UTC().UnixMilli()
	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", baseMs))
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", baseMs+10))

	now := time.Now().UTC()
	// Same Yunxiao task has DIFFERENT local task IDs on Host A and Host B.
	if err := stA.SaveTask(ctx, domain.Task{
		ID: "a-task-1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-CP-1",
		Title: "Need approval task", Status: domain.StatusNeedsMe, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}
	if err := stB.SaveTask(ctx, domain.Task{
		ID: "b-task-9", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-CP-1",
		Title: "Need approval task", Status: domain.StatusRunning, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask B: %v", err)
	}

	// Host A saves an active checkpoint.
	cp := domain.Checkpoint{
		ID:        "cp-100",
		TaskID:    "a-task-1",
		RunID:     "run-1",
		Kind:      "question",
		Title:     "选择发布策略",
		Prompt:    "是否先灰度再全量？",
		Options:   []string{"先灰度", "直接全量"},
		HighRisk:  true,
		CreatedAt: now,
	}
	if err := stA.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("SaveCheckpoint A: %v", err)
	}

	// Verify baseline export ALSO includes unresolved active_checkpoint (for offline blind mailbox snapshots).
	baselineOps, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps A: %v", err)
	}
	sawBaselineCP := false
	for _, op := range baselineOps {
		if op.EntityType == "task" && op.Field == "active_checkpoint" && op.EntityKey == "yunxiao:org1:YX-CP-1" {
			sawBaselineCP = true
		}
	}
	if !sawBaselineCP {
		t.Fatalf("expected ExportBaselineOps to export unresolved active_checkpoint")
	}

	// Sync A's live pending ops to B.
	opsA, err := stA.ListPendingSyncOps(ctx, 200)
	if err != nil {
		t.Fatalf("ListPendingSyncOps A: %v", err)
	}
	if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, opsA); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch B: %v", err)
	}
	var opIDs []string
	for _, op := range opsA {
		opIDs = append(opIDs, op.OpID)
	}
	_ = stA.MarkSyncOpsUploaded(ctx, opIDs)

	gotCP, err := stB.ActiveCheckpoint(ctx, "b-task-9")
	if err != nil {
		t.Fatalf("ActiveCheckpoint B: %v", err)
	}
	if gotCP == nil {
		t.Fatalf("expected Host B to have active checkpoint after sync")
	}
	if gotCP.ID != "cp-100" || gotCP.TaskID != "b-task-9" || gotCP.Prompt != "是否先灰度再全量？" || len(gotCP.Options) != 2 || !gotCP.HighRisk {
		t.Fatalf("unexpected synced checkpoint on B: %+v", gotCP)
	}

	// Also verify ListTasks hydrates ActiveCheckpoint on Host B.
	tasksB, err := stB.ListTasks(ctx)
	if err != nil || len(tasksB) != 1 || tasksB[0].ActiveCheckpoint == nil || tasksB[0].ActiveCheckpoint.ID != "cp-100" {
		t.Fatalf("expected ListTasks on B to include ActiveCheckpoint cp-100, got err=%v tasks=%+v", err, tasksB)
	}

	// Host A resolves all checkpoints -> propagates to Host B -> Host B ActiveCheckpoint becomes nil.
	if err := stA.ResolveAllCheckpoints(ctx, "a-task-1", "先灰度"); err != nil {
		t.Fatalf("ResolveAllCheckpoints A: %v", err)
	}
	opsA2, _ := stA.ListPendingSyncOps(ctx, 200)
	if len(opsA2) == 0 {
		t.Fatalf("expected ResolveAllCheckpoints to emit active_checkpoint resolve op")
	}
	if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, opsA2); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch B resolve: %v", err)
	}
	afterCP, err := stB.ActiveCheckpoint(ctx, "b-task-9")
	if err != nil {
		t.Fatalf("ActiveCheckpoint B after resolve: %v", err)
	}
	if afterCP != nil {
		t.Fatalf("expected Host B ActiveCheckpoint to be nil after remote resolve, got %+v", afterCP)
	}
}

func TestSyncAttachmentsBlobRefTwoHosts(t *testing.T) {
	ctx := context.Background()
	dirA := t.TempDir()
	dirB := t.TempDir()
	stA, err := Open(dirA)
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stB, err := Open(dirB)
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	defer stB.Close()

	baseMs := time.Now().UTC().UnixMilli()
	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", baseMs))
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", baseMs+10))

	now := time.Now().UTC()
	_ = stA.SaveTask(ctx, domain.Task{
		ID: "a-t1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-ATT-1",
		Title: "Attachment task", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	})
	_ = stB.SaveTask(ctx, domain.Task{
		ID: "b-t9", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-ATT-1",
		Title: "Attachment task", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	})

	filePathA := filepath.Join(dirA, "spec.txt")
	content := []byte("attachment-binary-payload-v1")
	if err := os.WriteFile(filePathA, content, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	sum := sha256.Sum256(content)
	wantSHA := hex.EncodeToString(sum[:])

	// SaveAttachment without BlobSHA256 -> auto-computes SHA-256 and emits blob_ref SyncOp.
	if err := stA.SaveAttachment(ctx, domain.Attachment{
		ID: "att-101", TaskID: "a-t1", Name: "spec.txt", StoredPath: filePathA,
		SizeBytes: int64(len(content)), MimeType: "text/plain", CreatedAt: now,
	}); err != nil {
		t.Fatalf("SaveAttachment A: %v", err)
	}

	attsA, err := stA.ListAttachments(ctx, "a-t1")
	if err != nil || len(attsA) != 1 || attsA[0].BlobSHA256 != wantSHA {
		t.Fatalf("expected Host A ListAttachments to have computed BlobSHA256=%s, got err=%v atts=%+v", wantSHA, err, attsA)
	}

	// Verify ExportBaselineOps exports blob_sha256.
	baseOps, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	sawBaseSHA := false
	for _, op := range baseOps {
		if op.EntityType == "blob_ref" && op.Field == "att:att-101" {
			var p attachmentBlobRefPayload
			if json.Unmarshal([]byte(op.ValueJSON), &p) == nil && p.BlobSHA256 == wantSHA {
				sawBaseSHA = true
			}
		}
	}
	if !sawBaseSHA {
		t.Fatalf("expected ExportBaselineOps blob_ref to include blobSha256=%s", wantSHA)
	}

	// Sync pending ops from A -> B.
	opsA, _ := stA.ListPendingSyncOps(ctx, 200)
	if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, opsA); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch B: %v", err)
	}
	var ids []string
	for _, op := range opsA {
		ids = append(ids, op.OpID)
	}
	_ = stA.MarkSyncOpsUploaded(ctx, ids)

	attsB, err := stB.ListAttachments(ctx, "b-t9")
	if err != nil || len(attsB) != 1 {
		t.Fatalf("expected Host B to materialize 1 attachment, got err=%v atts=%+v", err, attsB)
	}
	if attsB[0].ID != "att-101" || attsB[0].BlobSHA256 != wantSHA || attsB[0].StoredPath != "" {
		t.Fatalf("unexpected Host B attachment metadata: %+v", attsB[0])
	}

	// Simulate Host B downloading the file locally; a subsequent remote blob_ref update MUST preserve local StoredPath.
	localPathB := filepath.Join(dirB, "downloaded_spec.txt")
	if err := os.WriteFile(localPathB, content, 0o600); err != nil {
		t.Fatalf("WriteFile B: %v", err)
	}
	if err := stB.UpdateAttachmentStoredPath(ctx, "att-101", localPathB); err != nil {
		t.Fatalf("UpdateAttachmentStoredPath B: %v", err)
	}
	if _, err := stB.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "att-refresh-2", HLC: FormatHistoricalHLC(now.Add(10*time.Millisecond), 1, "host-a"), HostID: "host-a",
		EntityType: "blob_ref", EntityKey: "yunxiao:org1:YX-ATT-1", Field: "att:att-101", OpKind: "set",
		ValueJSON: marshalJSONString(attachmentBlobRefPayload{
			ID: "att-101", TaskSyncKey: "yunxiao:org1:YX-ATT-1", Name: "spec-renamed.txt",
			SizeBytes: int64(len(content)), MimeType: "text/plain", BlobSHA256: wantSHA,
		}),
	}); err != nil {
		t.Fatalf("ApplyRemoteSyncOp refresh: %v", err)
	}
	attsB, _ = stB.ListAttachments(ctx, "b-t9")
	if len(attsB) != 1 || attsB[0].StoredPath != localPathB || attsB[0].Name != "spec-renamed.txt" {
		t.Fatalf("expected Host B to preserve existing valid local StoredPath=%s, got %+v", localPathB, attsB)
	}

	// Advance Host A's clock past the refresh HLC, then DeleteAttachment on Host A emits opKind=remove -> deletes row on Host B.
	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", now.Add(time.Second).UnixMilli()))
	if _, ok, err := stA.DeleteAttachment(ctx, "a-t1", "att-101"); err != nil || !ok {
		t.Fatalf("DeleteAttachment A: ok=%v err=%v", ok, err)
	}
	delOps, _ := stA.ListPendingSyncOps(ctx, 100)
	if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, delOps); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch B delete: %v", err)
	}
	attsB, _ = stB.ListAttachments(ctx, "b-t9")
	if len(attsB) != 0 {
		t.Fatalf("expected Host B attachment deleted after remote remove op, got %+v", attsB)
	}
}

func TestSyncReleaseRecordForeignKeyAndRepoDirTranslation(t *testing.T) {
	ctx := context.Background()
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	defer stB.Close()

	baseMs := time.Now().UTC().UnixMilli()
	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", baseMs))
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", baseMs+10))

	now := time.Now().UTC()
	pairs := [][3]string{
		{"a-src-1", "b-src-1", "YX-REL-SRC-1"},
		{"a-src-2", "b-src-2", "YX-REL-SRC-2"},
		{"a-verify", "b-verify", "YX-REL-VER"},
		{"a-deploy", "b-deploy", "YX-REL-DEP"},
		{"a-rb", "b-rb", "YX-REL-RB"},
		{"a-rbof", "b-rbof", "YX-REL-RBOF"},
	}
	for _, p := range pairs {
		_ = stA.SaveTask(ctx, domain.Task{
			ID: p[0], Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: p[2],
			Title: p[2], Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
		})
		_ = stB.SaveTask(ctx, domain.Task{
			ID: p[1], Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: p[2],
			Title: p[2], Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
		})
	}
	// Pre-seed a machine-local repo dir on Host B's deploy task to verify Dir preservation.
	_, _ = stB.UpdateTask(ctx, "b-deploy", func(cur *domain.Task) (bool, error) {
		cur.Release = &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
			Repos: []domain.ReleaseRepoEntry{
				{Name: "svc-api", Dir: `D:\hostB\svc-api`, RepoCanonicalID: "git:org/svc-api"},
			},
		}
		return true, nil
	})
	// Clear A's initial create ops so we inspect only the release update op.
	initOps, _ := stA.ListPendingSyncOps(ctx, 500)
	var initIDs []string
	for _, op := range initOps {
		initIDs = append(initIDs, op.OpID)
	}
	_ = stA.MarkSyncOpsUploaded(ctx, initIDs)

	// Host A writes ReleaseRecord referencing all 5 FK fields + legacy untranslated ID + machine-local Dir.
	_, err = stA.UpdateTask(ctx, "a-deploy", func(cur *domain.Task) (bool, error) {
		cur.Release = &domain.ReleaseRecord{
			Stage:            domain.ReleaseStagePendingProd,
			Batch:            "v2.5.0",
			SourceTaskIDs:    []string{"a-src-1", "a-src-2", "legacy-untranslated-id"},
			VerifyTaskID:     "a-verify",
			DeployTaskID:     "a-deploy",
			RollbackTaskID:   "a-rb",
			RollbackOfTaskID: "a-rbof",
			Repos: []domain.ReleaseRepoEntry{
				{Name: "svc-api", Dir: `C:\hostA\svc-api`, RepoCanonicalID: "git:org/svc-api", Branch: "main"},
			},
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("UpdateTask A release: %v", err)
	}

	opsA, _ := stA.ListPendingSyncOps(ctx, 100)
	var relOp *domain.SyncOp
	for i := range opsA {
		if opsA[i].EntityType == "task" && opsA[i].Field == "release" {
			relOp = &opsA[i]
			break
		}
	}
	if relOp == nil {
		t.Fatalf("expected outbound release sync op")
	}

	// Verify outbound payload translated FKs to syncKeys and stripped Repos[].Dir while keeping RepoCanonicalID.
	var outbound domain.ReleaseRecord
	if err := json.Unmarshal([]byte(relOp.ValueJSON), &outbound); err != nil {
		t.Fatalf("unmarshal outbound release: %v", err)
	}
	if len(outbound.SourceTaskIDs) != 3 ||
		outbound.SourceTaskIDs[0] != "yunxiao:org1:YX-REL-SRC-1" ||
		outbound.SourceTaskIDs[1] != "yunxiao:org1:YX-REL-SRC-2" ||
		outbound.SourceTaskIDs[2] != "legacy-untranslated-id" {
		t.Fatalf("unexpected outbound SourceTaskIDs: %+v", outbound.SourceTaskIDs)
	}
	if outbound.VerifyTaskID != "yunxiao:org1:YX-REL-VER" ||
		outbound.DeployTaskID != "yunxiao:org1:YX-REL-DEP" ||
		outbound.RollbackTaskID != "yunxiao:org1:YX-REL-RB" ||
		outbound.RollbackOfTaskID != "yunxiao:org1:YX-REL-RBOF" {
		t.Fatalf("unexpected outbound FK translation: %+v", outbound)
	}
	if len(outbound.Repos) != 1 || outbound.Repos[0].Dir != "" || outbound.Repos[0].RepoCanonicalID != "git:org/svc-api" {
		t.Fatalf("expected outbound Repos[0].Dir stripped and RepoCanonicalID kept, got %+v", outbound.Repos)
	}

	// Apply on Host B -> must translate back to Host B's local IDs AND preserve Host B's local Dir.
	// Use a strictly newer HLC than Host B's pre-seed update.
	relOpCopy := *relOp
	relOpCopy.HLC = FormatHistoricalHLC(now.Add(time.Minute), 1, "host-a")
	if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, []domain.SyncOp{relOpCopy}); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch B: %v", err)
	}
	gotB, err := stB.GetTask(ctx, "b-deploy")
	if err != nil || gotB == nil || gotB.Release == nil {
		t.Fatalf("GetTask B deploy: err=%v task=%+v", err, gotB)
	}
	relB := gotB.Release
	if len(relB.SourceTaskIDs) != 3 ||
		relB.SourceTaskIDs[0] != "b-src-1" ||
		relB.SourceTaskIDs[1] != "b-src-2" ||
		relB.SourceTaskIDs[2] != "legacy-untranslated-id" {
		t.Fatalf("unexpected Host B SourceTaskIDs: %+v", relB.SourceTaskIDs)
	}
	if relB.VerifyTaskID != "b-verify" ||
		relB.DeployTaskID != "b-deploy" ||
		relB.RollbackTaskID != "b-rb" ||
		relB.RollbackOfTaskID != "b-rbof" {
		t.Fatalf("unexpected Host B FK IDs: %+v", relB)
	}
	if len(relB.Repos) != 1 || relB.Repos[0].Dir != `D:\hostB\svc-api` || relB.Repos[0].RepoCanonicalID != "git:org/svc-api" {
		t.Fatalf("expected Host B local Repo Dir preserved, got %+v", relB.Repos)
	}
}

func TestSyncSoftDeleteAntiResurrectionQualityLessonAndSplitJob(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	t1 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)

	// 1. QualityLesson soft-delete propagation & anti-resurrection.
	initialLessons, _ := json.Marshal([]domain.QualityLesson{
		{ID: "lesson-1", Title: "Always verify SQL", Rule: "Run migrations", Enabled: true, CreatedAt: t1, UpdatedAt: t1},
	})
	if err := st.SetKV(ctx, "quality_lessons_v1", string(initialLessons)); err != nil {
		t.Fatalf("SetKV quality_lessons_v1: %v", err)
	}
	deletedLessons, _ := json.Marshal([]domain.QualityLesson{
		{ID: "lesson-1", Title: "Always verify SQL", Rule: "Run migrations", Enabled: false, CreatedAt: t1, UpdatedAt: t2, DeletedAt: &t2},
	})
	if _, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "ql-del-1", HLC: FormatHistoricalHLC(t2, 1, "host-b"), HostID: "host-b",
		EntityType: "setting", EntityKey: "kv:quality_lessons_v1", Field: "value", OpKind: "set",
		ValueJSON: marshalJSONString(string(deletedLessons)),
	}); err != nil {
		t.Fatalf("ApplyRemoteSyncOp soft delete lesson: %v", err)
	}

	// Now replay a STALE non-deleted copy with an even higher outer KV HLC -> MUST NOT resurrect!
	if _, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "ql-stale-2", HLC: FormatHistoricalHLC(t2.Add(time.Hour), 2, "host-c"), HostID: "host-c",
		EntityType: "setting", EntityKey: "kv:quality_lessons_v1", Field: "value", OpKind: "set",
		ValueJSON: marshalJSONString(string(initialLessons)),
	}); err != nil {
		t.Fatalf("ApplyRemoteSyncOp stale lesson: %v", err)
	}

	rawQL, _ := st.GetKV(ctx, "quality_lessons_v1")
	var gotQL []domain.QualityLesson
	if err := json.Unmarshal([]byte(rawQL), &gotQL); err != nil || len(gotQL) != 1 || gotQL[0].DeletedAt == nil {
		t.Fatalf("expected QualityLesson soft-delete tombstone preserved without resurrection, got raw=%s", rawQL)
	}

	// 2. SplitJob union key prefers taskSyncKey (falling back to taskId) and prevents soft-delete resurrection.
	localJobs, _ := json.Marshal([]domain.SplitJob{
		{TaskID: "hostA-local-1", TaskSyncKey: "yunxiao:org1:SJ-1", TaskTitle: "Split A", Status: domain.SplitJobDone, CreatedAt: t1, UpdatedAt: t1},
		{TaskID: "legacy-only-id", TaskTitle: "Legacy", Status: domain.SplitJobDone, CreatedAt: t1, UpdatedAt: t1},
	})
	if err := st.SetKV(ctx, "split_jobs_persist", string(localJobs)); err != nil {
		t.Fatalf("SetKV split_jobs_persist: %v", err)
	}
	remoteJobs, _ := json.Marshal([]domain.SplitJob{
		{TaskID: "hostB-local-9", TaskSyncKey: "yunxiao:org1:SJ-1", TaskTitle: "Split A", Status: domain.SplitJobDone, CreatedAt: t1, UpdatedAt: t2, DeletedAt: &t2},
		{TaskID: "legacy-only-id", TaskTitle: "Legacy Updated", Status: domain.SplitJobDone, CreatedAt: t1, UpdatedAt: t2},
	})
	if _, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "sj-del-1", HLC: FormatHistoricalHLC(t2, 1, "host-b"), HostID: "host-b",
		EntityType: "setting", EntityKey: "kv:split_jobs_persist", Field: "value", OpKind: "set",
		ValueJSON: marshalJSONString(string(remoteJobs)),
	}); err != nil {
		t.Fatalf("ApplyRemoteSyncOp split_jobs: %v", err)
	}
	// Replay stale non-deleted copy -> MUST NOT resurrect!
	if _, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "sj-stale-2", HLC: FormatHistoricalHLC(t2.Add(time.Hour), 2, "host-c"), HostID: "host-c",
		EntityType: "setting", EntityKey: "kv:split_jobs_persist", Field: "value", OpKind: "set",
		ValueJSON: marshalJSONString(string(localJobs)),
	}); err != nil {
		t.Fatalf("ApplyRemoteSyncOp stale split_jobs: %v", err)
	}

	rawSJ, _ := st.GetKV(ctx, "split_jobs_persist")
	var gotSJ []domain.SplitJob
	if err := json.Unmarshal([]byte(rawSJ), &gotSJ); err != nil || len(gotSJ) != 2 {
		t.Fatalf("expected 2 merged SplitJobs (deduped by taskSyncKey + legacy fallback), got err=%v raw=%s", err, rawSJ)
	}
	var foundSyncJob, foundLegacy bool
	for _, j := range gotSJ {
		if j.TaskSyncKey == "yunxiao:org1:SJ-1" {
			foundSyncJob = true
			if j.DeletedAt == nil {
				t.Fatalf("expected SplitJob yunxiao:org1:SJ-1 to remain soft-deleted, got %+v", j)
			}
		}
		if j.TaskID == "legacy-only-id" && j.TaskTitle == "Legacy Updated" {
			foundLegacy = true
		}
	}
	if !foundSyncJob || !foundLegacy {
		t.Fatalf("missing expected merged SplitJobs: syncJob=%v legacy=%v raw=%s", foundSyncJob, foundLegacy, rawSJ)
	}
}

func TestSyncAutomationRunDeleteClearPrunePropagation(t *testing.T) {
	ctx := context.Background()
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	defer stB.Close()

	baseMs := time.Now().UTC().UnixMilli()
	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", baseMs))
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", baseMs+10))

	now := time.Now().UTC()
	rule := domain.AutomationRule{
		ID: "auto-1", Name: "Nightly check", Enabled: true, Prompt: "check",
		StationID: "claude", CreatedAt: now, UpdatedAt: now,
	}
	if err := stA.SaveAutomation(ctx, rule); err != nil {
		t.Fatalf("SaveAutomation A: %v", err)
	}
	runs := []domain.AutomationRun{
		{ID: "run-1", AutomationID: "auto-1", AutomationName: "Nightly check", Status: "completed", HostID: "host-a", StartedAt: now.Add(-4 * time.Hour)},
		{ID: "run-2", AutomationID: "auto-1", AutomationName: "Nightly check", Status: "completed", HostID: "host-a", StartedAt: now.Add(-3 * time.Hour)},
		{ID: "run-3", AutomationID: "auto-1", AutomationName: "Nightly check", Status: "completed", HostID: "host-a", StartedAt: now.Add(-2 * time.Hour)},
		{ID: "run-4", AutomationID: "auto-1", AutomationName: "Nightly check", Status: "completed", HostID: "host-a", StartedAt: now.Add(-1 * time.Hour)},
		{ID: "run-live", AutomationID: "auto-1", AutomationName: "Nightly check", Status: "running", HostID: "host-a", StartedAt: now},
	}
	for _, r := range runs {
		if err := stA.SaveAutomationRun(ctx, r); err != nil {
			t.Fatalf("SaveAutomationRun %s: %v", r.ID, err)
		}
	}

	flushAtoB := func() []domain.SyncOp {
		ops, err := stA.ListPendingSyncOps(ctx, 200)
		if err != nil {
			t.Fatalf("ListPendingSyncOps A: %v", err)
		}
		if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, ops); err != nil {
			t.Fatalf("ApplyRemoteSyncOpsBatch B: %v", err)
		}
		var ids []string
		for _, op := range ops {
			ids = append(ids, op.OpID)
		}
		_ = stA.MarkSyncOpsUploaded(ctx, ids)
		return ops
	}

	initialOps := flushAtoB()
	gotB, _ := stB.ListAutomationRuns(ctx, "auto-1", 50)
	if len(gotB) != 5 {
		t.Fatalf("expected 5 runs on B after initial sync, got %d", len(gotB))
	}

	// 1. DeleteAutomationRun("run-1") propagates removal to B and blocks old-HLC resurrection.
	if _, _, err := stA.DeleteAutomationRun(ctx, "run-1"); err != nil {
		t.Fatalf("DeleteAutomationRun: %v", err)
	}
	flushAtoB()
	// Re-apply initial ops to ensure run-1 never resurrects.
	_, _ = stB.ApplyRemoteSyncOpsBatch(ctx, initialOps)
	gotB, _ = stB.ListAutomationRuns(ctx, "auto-1", 50)
	if len(gotB) != 4 {
		t.Fatalf("expected 4 runs on B after DeleteAutomationRun, got %d", len(gotB))
	}

	// 2. PruneAutomationRuns(maxRuns=2) deletes oldest finished run ("run-2") and propagates removal to B.
	pruned, _, err := stA.PruneAutomationRuns(ctx, "auto-1", 2, 0, now)
	if err != nil || pruned != 1 {
		t.Fatalf("PruneAutomationRuns: pruned=%d err=%v", pruned, err)
	}
	flushAtoB()
	gotB, _ = stB.ListAutomationRuns(ctx, "auto-1", 50)
	if len(gotB) != 3 {
		t.Fatalf("expected 3 runs on B after PruneAutomationRuns, got %d", len(gotB))
	}

	// 3. ClearAutomationRuns clears remaining non-running runs ("run-3", "run-4") and propagates to B, keeping "run-live".
	cleared, _, err := stA.ClearAutomationRuns(ctx, "auto-1")
	if err != nil || cleared != 2 {
		t.Fatalf("ClearAutomationRuns: cleared=%d err=%v", cleared, err)
	}
	flushAtoB()
	gotB, _ = stB.ListAutomationRuns(ctx, "auto-1", 50)
	if len(gotB) != 1 || gotB[0].ID != "run-live" {
		t.Fatalf("expected only run-live remaining on B after ClearAutomationRuns, got %+v", gotB)
	}
}

func TestApplyRemoteSyncOpsBatchDetailedSummary(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	// Seed two existing tasks locally: one running (to be cancelled), one inbox (to be tombstoned).
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t-run", Source: domain.SourceLocal, ExternalID: "t-run",
		Title: "Running locally", Status: domain.StatusRunning, CreatedAt: now, UpdatedAt: now,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t-del", Source: domain.SourceLocal, ExternalID: "t-del",
		Title: "Will be deleted", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	})

	schedAt := now.Add(2 * time.Hour)
	shelveUntil := now.Add(4 * time.Hour)
	mkHLC := func(seq uint16) string { return FormatHistoricalHLC(now.Add(time.Minute), seq, "host-b") }

	ops := []domain.SyncOp{
		// 1. Existing running task cancelled -> TasksChanged + TerminatedTaskIDs("t-run")
		{
			OpID: "op-1", HLC: mkHLC(1), HostID: "host-b",
			EntityType: "task", EntityKey: "local:t-run", Field: "lifecycle_bundle", OpKind: "set",
			ValueJSON: marshalJSONString(domain.LifecycleBundle{Status: domain.StatusCancelled}),
		},
		// 2. Existing task tombstoned -> TasksChanged + TerminatedTaskIDs("t-del")
		{
			OpID: "op-2", HLC: mkHLC(2), HostID: "host-b",
			EntityType: "tombstone", EntityKey: "task:local:t-del", Field: "deleted", OpKind: "set",
			ValueJSON: marshalJSONString(domain.SyncTombstone{EntityType: "task", SyncKey: "local:t-del", DeletedHLC: mkHLC(2), DeletedAt: now}),
		},
		// 3. Brand-new historical done task -> TasksChanged, MUST NOT add to TerminatedTaskIDs
		{
			OpID: "op-3", HLC: mkHLC(3), HostID: "host-b",
			EntityType: "task", EntityKey: "local:t-hist-done", Field: "lifecycle_bundle", OpKind: "set",
			ValueJSON: marshalJSONString(domain.LifecycleBundle{Status: domain.StatusDone}),
		},
		// 4. Scheduled dispatch & shelve with deadline -> HasPendingScheduleOrShelve
		{
			OpID: "op-4", HLC: mkHLC(4), HostID: "host-b",
			EntityType: "task", EntityKey: "local:t-sched", Field: "scheduled_dispatch_at", OpKind: "set",
			ValueJSON: marshalJSONString(&schedAt),
		},
		{
			OpID: "op-5", HLC: mkHLC(5), HostID: "host-b",
			EntityType: "task", EntityKey: "local:t-shelve", Field: "lifecycle_bundle", OpKind: "set",
			ValueJSON: marshalJSONString(domain.LifecycleBundle{Status: domain.StatusShelved, ShelvedUntil: &shelveUntil}),
		},
		// 5. Automation op -> AutomationsChanged
		{
			OpID: "op-6", HLC: mkHLC(6), HostID: "host-b",
			EntityType: "automation", EntityKey: "auto:a1", Field: "rule", OpKind: "set",
			ValueJSON: marshalJSONString(domain.AutomationRule{ID: "a1", Name: "Rule 1", Enabled: true}),
		},
		// 6. Code review op -> CodeReviewsChanged
		{
			OpID: "op-7", HLC: mkHLC(7), HostID: "host-b",
			EntityType: "code_review", EntityKey: "cr:org1:repo1:99", Field: "item", OpKind: "set",
			ValueJSON: marshalJSONString(domain.CodeReviewItem{ID: "cr-99", RepoID: "repo1", LocalID: "99", Title: "MR 99", ReviewerHostID: "host-b"}),
		},
		// 7. Chat op -> ChatsChanged
		{
			OpID: "op-8", HLC: mkHLC(8), HostID: "host-b",
			EntityType: "chat", EntityKey: "chat:s1", Field: "session", OpKind: "set",
			ValueJSON: marshalJSONString(domain.ChatSession{ID: "s1", Title: "Chat 1", ActiveHostID: "host-b"}),
		},
		// 8. Split jobs KV op -> SplitJobsChanged
		{
			OpID: "op-9", HLC: mkHLC(9), HostID: "host-b",
			EntityType: "setting", EntityKey: "kv:split_jobs_persist", Field: "value", OpKind: "set",
			ValueJSON: marshalJSONString(fmt.Sprintf(`[{"taskId":"t1","taskSyncKey":"local:t1","status":"done","updatedAt":"%s"}]`, now.Format(time.RFC3339))),
		},
	}

	summary, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, ops)
	if err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}
	if summary.Applied != len(ops) {
		t.Fatalf("expected Applied=%d, got %d", len(ops), summary.Applied)
	}
	if !summary.TasksChanged || !summary.AutomationsChanged || !summary.CodeReviewsChanged ||
		!summary.ChatsChanged || !summary.SplitJobsChanged || !summary.HasPendingScheduleOrShelve {
		t.Fatalf("expected all domain flags true, got %+v", summary)
	}
	if len(summary.TerminatedTaskIDs) != 2 {
		t.Fatalf("expected exactly 2 TerminatedTaskIDs (t-run, t-del), got %+v", summary.TerminatedTaskIDs)
	}
	termSet := map[string]bool{}
	for _, id := range summary.TerminatedTaskIDs {
		termSet[id] = true
	}
	if !termSet["t-run"] || !termSet["t-del"] {
		t.Fatalf("unexpected TerminatedTaskIDs: %+v", summary.TerminatedTaskIDs)
	}
}
