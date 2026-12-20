package scheduler

import (
	"context"
	"encoding/base64"
	"strings"
	"sync"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type fakeSourceAdapter struct {
	mu    sync.Mutex
	tasks []domain.Task
}

func (f *fakeSourceAdapter) ID() string   { return "dida365" }
func (f *fakeSourceAdapter) Name() string { return "滴答清单" }
func (f *fakeSourceAdapter) FetchOpen(ctx context.Context, cfg domain.AppSettings) (sources.FetchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := append([]domain.Task(nil), f.tasks...)
	return sources.FetchResult{Tasks: cp, Complete: true}, nil
}
func (f *fakeSourceAdapter) Writeback(ctx context.Context, cfg domain.AppSettings, task domain.Task, note string) (string, error) {
	return "", nil
}
func (f *fakeSourceAdapter) CreateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.Task, error) {
	return task, nil
}
func (f *fakeSourceAdapter) UpdateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) error {
	return nil
}

func TestIncomingToastOnlyAfterInitialSyncAndRichAttachments(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ad := &fakeSourceAdapter{
		tasks: []domain.Task{{
			Source:          domain.SourceDingTalkDida,
			ExternalID:      "ext_1",
			SourceLabel:     "钉钉→滴答 · 问题排查",
			SourceRequester: "林工",
			SourceChannel:   "研发沟通群",
			Title:           "初始任务",
			Status:          domain.StatusInbox,
		}},
	}
	sy := sources.NewSyncer(st, ad)

	var evMu sync.Mutex
	var incomingEvents []domain.IncomingTasksPayload
	sc := New(st, probe.New(), sy, agents.NewRegistry(), nil, func(ev string, payload any) {
		if ev == "tasks:incoming" {
			if p, ok := payload.(domain.IncomingTasksPayload); ok {
				evMu.Lock()
				incomingEvents = append(incomingEvents, p)
				evMu.Unlock()
			}
		}
	})

	// First sync on startup must NOT spam incoming toast
	sc.SyncSources(ctx)
	evMu.Lock()
	if len(incomingEvents) != 0 {
		t.Fatalf("expected 0 incoming toast events on initial sync, got %d", len(incomingEvents))
	}
	evMu.Unlock()

	// Customize incoming toast timeout to 8s
	cfg, _ := st.LoadSettings(ctx)
	cfg.IncomingToastSec = 8
	_ = st.SaveSettings(ctx, cfg)

	// New task arrives on subsequent sync -> must emit tasks:incoming with TimeoutSec=8
	ad.mu.Lock()
	ad.tasks = append(ad.tasks, domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "ext_2",
		SourceLabel:     "钉钉→滴答 · 任务",
		SourceRequester: "张产品",
		SourceChannel:   "需求评审群",
		Title:           "新到达的紧急待办",
		Status:          domain.StatusInbox,
	})
	ad.mu.Unlock()
	sc.SyncSources(ctx)

	evMu.Lock()
	if len(incomingEvents) != 1 || len(incomingEvents[0].Tasks) != 1 || incomingEvents[0].Tasks[0].Title != "新到达的紧急待办" || incomingEvents[0].TimeoutSec != 8 {
		t.Fatalf("unexpected incoming events: %+v", incomingEvents)
	}
	newTaskID := incomingEvents[0].Tasks[0].ID
	evMu.Unlock()

	// Test screenshot base64 attachment + preview roundtrip + SendSteerWithAttachments
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d}
	b64 := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	savedAtts, err := sc.SendSteerWithAttachments(ctx, newTaskID, "补充报错截图请查收", []domain.AttachmentInput{{
		Name:       "error.png",
		MimeType:   "image/png",
		DataBase64: b64,
	}})
	if err != nil || len(savedAtts) != 1 {
		t.Fatalf("SendSteerWithAttachments failed: %v, atts=%+v", err, savedAtts)
	}
	preview, err := sc.Workspace().ReadAttachmentPreview(ctx, newTaskID, savedAtts[0].ID)
	if err != nil || !strings.HasPrefix(preview, "data:image/png;base64,") {
		t.Fatalf("ReadAttachmentPreview failed: err=%v preview=%q", err, preview)
	}

	// Test local task native edit, comment, and direct close
	loc, err := sc.CreateTask(ctx, "local", "本地排查任务", "原始描述", "2026-12-01", "", 3, false)
	if err != nil {
		t.Fatal(err)
	}
	edited, err := sc.EditTask(ctx, domain.TaskEditRequest{
		TaskID:      loc.ID,
		Title:       "本地排查任务（已更新）",
		Description: "更新后的详细描述",
		Assignee:    "王工",
		Tags:        []string{"P1", "排查"},
		Priority:    5,
	})
	if err != nil || edited.Title != "本地排查任务（已更新）" || edited.SourceAssignee != "王工" || len(edited.Tags) != 2 {
		t.Fatalf("EditTask unexpected: err=%v task=%+v", err, edited)
	}
	cmt, err := sc.AddTaskComment(ctx, loc.ID, "已补充测试环境复现步骤")
	if err != nil || cmt.Content != "已补充测试环境复现步骤" || !cmt.IsMine {
		t.Fatalf("AddTaskComment failed: err=%v cmt=%+v", err, cmt)
	}
	// Edit own comment
	editedCmt, synced, _, err := sc.EditTaskComment(ctx, loc.ID, cmt.ID, "已补充测试环境复现步骤（修订版）")
	if err != nil || !synced || !editedCmt.Edited || editedCmt.Content != "已补充测试环境复现步骤（修订版）" {
		t.Fatalf("EditTaskComment failed: err=%v synced=%v cmt=%+v", err, synced, editedCmt)
	}
	// Reply to another user's comment
	replyCmt, err := sc.AddTaskCommentWithReply(ctx, loc.ID, "已按建议补充回归用例", cmt.ID, "李婷婷", "请补充边界测试场景")
	if err != nil || !strings.Contains(replyCmt.Content, "> 回复 @李婷婷：请补充边界测试场景") || replyCmt.ReplyToAuthor != "李婷婷" {
		t.Fatalf("AddTaskCommentWithReply failed: err=%v cmt=%+v", err, replyCmt)
	}
	// Delete the edited comment -> only replyCmt remains before CloseTask
	if delSynced, _, err := sc.DeleteTaskComment(ctx, loc.ID, cmt.ID); err != nil || !delSynced {
		t.Fatalf("DeleteTaskComment failed: err=%v synced=%v", err, delSynced)
	}
	if err := sc.CloseTask(ctx, loc.ID, "排查完成，直接关闭", false); err != nil {
		t.Fatalf("CloseTask failed: %v", err)
	}
	reloaded, _ := st.GetTask(ctx, loc.ID)
	if reloaded.Status != domain.StatusDone || len(reloaded.Comments) != 2 {
		t.Fatalf("expected closed task with 2 comments (reply + close note), got st=%s cmts=%d", reloaded.Status, len(reloaded.Comments))
	}

	// Test ReplyCheckpointRich with multi-select options + text + attachment
	cpTask, _ := sc.CreateTask(ctx, "local", "卡点决策测试", "", "", "", 0, false)
	_, _ = st.UpdateTask(ctx, cpTask.ID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusNeedsMe
		cur.Detachable = true
		cur.SessionID = "sid-rich"
		return true, nil
	})
	sc.mu.Lock()
	sc.sessions[cpTask.ID] = &destructiveHandle{sid: "sid-rich", detach: true}
	sc.mu.Unlock()
	_ = st.SaveCheckpoint(ctx, domain.Checkpoint{
		ID:      "cp_rich_1",
		TaskID:  cpTask.ID,
		Kind:    "question",
		Title:   "确认接口兼容方案",
		Prompt:  "是否保留旧字段兼容？",
		Options: []string{"保留旧字段", "增加单测覆盖"},
	})
	if err := sc.ReplyCheckpointRich(ctx, cpTask.ID, []string{"保留旧字段", "增加单测覆盖"}, "请优先保证向后兼容", []domain.AttachmentInput{{
		Name:       "spec.png",
		MimeType:   "image/png",
		DataBase64: b64,
	}}); err != nil {
		t.Fatalf("ReplyCheckpointRich failed: %v", err)
	}
	afterCP, _ := st.GetTask(ctx, cpTask.ID)
	if afterCP.Status != domain.StatusRunning || len(afterCP.Attachments) != 1 {
		t.Fatalf("expected running + 1 attachment after rich checkpoint reply, got st=%s atts=%d", afterCP.Status, len(afterCP.Attachments))
	}

	// Verify Snapshot().StateVersion monotonically increments on state:changed emissions for UI dedup.
	snap1, err := sc.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot 1 failed: %v", err)
	}
	sc.emit("state:changed", nil)
	snap2, err := sc.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot 2 failed: %v", err)
	}
	if snap2.StateVersion <= snap1.StateVersion {
		t.Fatalf("expected Snapshot().StateVersion to advance after state:changed, got v1=%d v2=%d", snap1.StateVersion, snap2.StateVersion)
	}
}

func TestSnapshotKeepsExtraNotesAndFilesOnUnfocusedTerminalTasks(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	for _, tk := range []domain.Task{
		{
			ID:                 "done_unfocused",
			Source:             domain.SourceLocal,
			Title:              "Done Task",
			Status:             domain.StatusDone,
			Description:        "heavy description body",
			Summary:            "heavy summary body",
			LiveScreen:         "huge terminal output",
			ExtraNotes:         "re-dispatch note",
			Files:              []domain.FileChange{{Path: "a.go", Add: "+10", Del: "-2"}, {Path: "b.go", Add: "+5", Del: "-0"}},
			DismissedSourceSig: "sig_1",
		},
		{
			ID:          "cancelled_unfocused",
			Source:      domain.SourceLocal,
			Title:       "Cancelled Task",
			Status:      domain.StatusCancelled,
			Description: "cancelled description",
			Summary:     "cancelled summary",
			ExtraNotes:  "keep me for redispatch",
			Files:       []domain.FileChange{{Path: "c.go", Add: "+3", Del: "-1"}},
		},
	} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	snap, err := sc.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	byID := map[string]domain.Task{}
	for _, tk := range snap.Tasks {
		byID[tk.ID] = tk
	}
	doneTk := byID["done_unfocused"]
	if doneTk.ExtraNotes != "" || doneTk.FileCount != 2 || len(doneTk.Files) != 2 {
		t.Fatalf("expected ExtraNotes stripped and FileCount+top30 Files preserved on unfocused done task, got notes=%q fileCount=%d files=%v", doneTk.ExtraNotes, doneTk.FileCount, doneTk.Files)
	}
	if doneTk.Description != "" || doneTk.Summary != "" || doneTk.LiveScreen != "" || doneTk.DismissedSourceSig != "" {
		t.Fatalf("expected heavy fields still stripped on unfocused done task, got %+v", doneTk)
	}
	cancelTk := byID["cancelled_unfocused"]
	if cancelTk.ExtraNotes != "keep me for redispatch" || cancelTk.FileCount != 1 || len(cancelTk.Files) != 0 {
		t.Fatalf("expected ExtraNotes and FileCount preserved (Files stripped) on unfocused cancelled task, got notes=%q fileCount=%d files=%v", cancelTk.ExtraNotes, cancelTk.FileCount, cancelTk.Files)
	}
	if cancelTk.Description != "" || cancelTk.Summary != "" {
		t.Fatalf("expected heavy fields still stripped on unfocused cancelled task, got %+v", cancelTk)
	}
}
