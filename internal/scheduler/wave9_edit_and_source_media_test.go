package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestWave9_EditTaskPreserveOmittedBody(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	now := time.Now().UTC()
	task := domain.Task{
		ID:          "tsk_inline_preserve_1",
		Source:      domain.SourceLocal,
		Title:       "Original Title",
		Description: "Detailed specification body that must not be wiped",
		ExtraNotes:  "Important operator notes that must stay intact",
		Priority:    3,
		Status:      domain.StatusDone,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. Inline metadata patch with PreserveOmittedBody=true and empty Description/ExtraNotes MUST preserve existing body.
	got1, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID:              task.ID,
		Title:               "Renamed Title",
		Description:         "",
		ExtraNotes:          "   ",
		Priority:            5,
		PreserveOmittedBody: true,
	})
	if err != nil {
		t.Fatalf("EditTask preserve=true failed: %v", err)
	}
	if got1.Title != "Renamed Title" || got1.Priority != 5 {
		t.Fatalf("expected title/priority updated, got title=%q priority=%d", got1.Title, got1.Priority)
	}
	if got1.Description != task.Description {
		t.Fatalf("expected Description preserved when PreserveOmittedBody=true, got %q", got1.Description)
	}
	if got1.ExtraNotes != task.ExtraNotes {
		t.Fatalf("expected ExtraNotes preserved when PreserveOmittedBody=true, got %q", got1.ExtraNotes)
	}

	// 2. Providing non-empty Description while keeping ExtraNotes blank updates Description and preserves ExtraNotes.
	got2, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID:              task.ID,
		Title:               "Renamed Title",
		Description:         "Explicitly updated description",
		ExtraNotes:          "",
		Priority:            5,
		PreserveOmittedBody: true,
	})
	if err != nil {
		t.Fatalf("EditTask preserve=true partial update failed: %v", err)
	}
	if got2.Description != "Explicitly updated description" {
		t.Fatalf("expected explicit Description update, got %q", got2.Description)
	}
	if got2.ExtraNotes != task.ExtraNotes {
		t.Fatalf("expected ExtraNotes still preserved, got %q", got2.ExtraNotes)
	}

	// 3. Full modal edit with PreserveOmittedBody=false still clears blank Description/ExtraNotes as before.
	got3, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID:              task.ID,
		Title:               "Cleared Body",
		Description:         "",
		ExtraNotes:          "",
		Priority:            1,
		PreserveOmittedBody: false,
	})
	if err != nil {
		t.Fatalf("EditTask preserve=false failed: %v", err)
	}
	if got3.Description != "" || got3.ExtraNotes != "" {
		t.Fatalf("expected blank Description/ExtraNotes cleared when PreserveOmittedBody=false, got desc=%q notes=%q", got3.Description, got3.ExtraNotes)
	}
}

func TestWave9_EnsureSourceMediaLocalCrossDeviceHintsAndBlobFallback(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	payload1 := []byte("fake-png-bytes-cdn-issue-1")
	sum1 := sha256.Sum256(payload1)
	sha1 := hex.EncodeToString(sum1[:])

	payload2 := []byte("fake-png-bytes-orphan-blob-2")
	sum2 := sha256.Sum256(payload2)
	sha2 := hex.EncodeToString(sum2[:])

	blobs := map[string][]byte{
		sha1: payload1,
		sha2: payload2,
	}
	sched.SetBlobTransfer(nil, func(_ context.Context, h string) ([]byte, error) {
		if b, ok := blobs[h]; ok {
			return b, nil
		}
		return nil, os.ErrNotExist
	})

	now := time.Now().UTC()
	task := domain.Task{
		ID:     "tsk_media_hint_1",
		Source: domain.SourceDingTalkDida,
		Title:  "跟进私有桶资源CDN加速问题解决",
		Status: domain.StatusInbox,
		SourceMedia: []domain.SourceMedia{
			{
				ID:         "dt_f_deviceA_111",
				Name:       "cdn_screenshot.png",
				Kind:       "image",
				MimeType:   "image/png",
				Source:     "dingtalk",
				RemoteID:   "media_remote_999",
				RemoteURL:  "dingtalk-media://mediaId:media_remote_999",
				BlobSHA256: sha1,
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. Mismatched cross-device ID (dt_in_deviceB_222 vs dt_f_deviceA_111) resolves via RemoteID hint.
	got1, err := sched.EnsureSourceMediaLocalWithHint(ctx, task.ID, "dt_in_deviceB_222", SourceMediaLookupHint{
		RemoteID: "media_remote_999",
	})
	if err != nil {
		t.Fatalf("EnsureSourceMediaLocalWithHint by RemoteID failed: %v", err)
	}
	if b, rErr := os.ReadFile(got1.LocalPath); rErr != nil || string(b) != string(payload1) {
		t.Fatalf("expected hydrated payload1 at %q, err=%v", got1.LocalPath, rErr)
	}

	// 2. Direct EnsureSourceMediaLocal also matches by BlobSHA256 and case-insensitive Name.
	gotBySHA, err := sched.EnsureSourceMediaLocal(ctx, task.ID, sha1)
	if err != nil || gotBySHA.ID != "dt_f_deviceA_111" {
		t.Fatalf("EnsureSourceMediaLocal by BlobSHA256 failed: got=%+v err=%v", gotBySHA, err)
	}
	gotByName, err := sched.EnsureSourceMediaLocal(ctx, task.ID, "CDN_SCREENSHOT.PNG")
	if err != nil || gotByName.ID != "dt_f_deviceA_111" {
		t.Fatalf("EnsureSourceMediaLocal by Name failed: got=%+v err=%v", gotByName, err)
	}

	// 3. When idx == -1 (item missing from task.SourceMedia) but BlobSHA256 hint is supplied,
	// synthesize transient SourceMedia and hydrate from blob store instead of failing with 未找到指定的来源附件.
	gotTransient, err := sched.EnsureSourceMediaLocalWithHint(ctx, task.ID, "dt_in_unsynced_333", SourceMediaLookupHint{
		Name:       "extra_shot.png",
		BlobSHA256: sha2,
	})
	if err != nil {
		t.Fatalf("EnsureSourceMediaLocalWithHint transient blob fallback failed: %v", err)
	}
	if b, rErr := os.ReadFile(gotTransient.LocalPath); rErr != nil || string(b) != string(payload2) {
		t.Fatalf("expected transient hydrated payload2 at %q, err=%v", gotTransient.LocalPath, rErr)
	}
}

func TestWave12_EditTaskAndReconcileTerminalSourceInbox(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, nil, nil, nil, nil, nil)
	now := time.Now().UTC()

	stuckEdit := domain.Task{
		ID:             "dt_stuck_edit_1",
		Source:         domain.SourceDingTalkDida,
		Title:          "处理：架构图权限申请",
		Status:         domain.StatusInbox,
		SourceStatusID: "done",
		SourceStatus:   "已完成",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	stuckReconcile := domain.Task{
		ID:             "tsk_stuck_rec_1",
		Source:         domain.SourceDida,
		Title:          "评审生产拨测告警配置",
		Status:         domain.StatusInbox,
		SourceStatusID: "done",
		SourceStatus:   "已完成",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	openInbox := domain.Task{
		ID:             "dt_open_inbox_1",
		Source:         domain.SourceDingTalkDida,
		Title:          "未完成的正常待办",
		Status:         domain.StatusInbox,
		SourceStatusID: "undone",
		SourceStatus:   "未完成",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	for _, tk := range []domain.Task{stuckEdit, stuckReconcile, openInbox} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask(%s): %v", tk.ID, err)
		}
	}

	// 1. Clicking 已完成 in 来源状态 when SourceStatusID is already "done" must still transition inbox -> done.
	updated, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID:              stuckEdit.ID,
		Title:               stuckEdit.Title,
		StatusID:            "done",
		StatusName:          "已完成",
		PreserveOmittedBody: true,
	})
	if err != nil {
		t.Fatalf("EditTask: %v", err)
	}
	if updated.Status != domain.StatusDone || updated.CompletedAt == nil {
		t.Fatalf("expected stuckEdit transitioned to StatusDone with CompletedAt, got status=%s completedAt=%v", updated.Status, updated.CompletedAt)
	}

	// 2. ReconcileTerminalSourceInboxTasks must heal remaining diverged inbox+done task while leaving open inbox untouched.
	healed := sched.ReconcileTerminalSourceInboxTasks(ctx)
	if healed != 1 {
		t.Fatalf("expected healed=1, got %d", healed)
	}
	gotRec, _ := st.GetTask(ctx, stuckReconcile.ID)
	if gotRec == nil || gotRec.Status != domain.StatusDone || gotRec.CompletedAt == nil {
		t.Fatalf("expected stuckReconcile healed to StatusDone, got %+v", gotRec)
	}
	gotOpen, _ := st.GetTask(ctx, openInbox.ID)
	if gotOpen == nil || gotOpen.Status != domain.StatusInbox {
		t.Fatalf("expected openInbox to remain StatusInbox, got %+v", gotOpen)
	}
}
