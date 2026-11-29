package app

import (
	"context"
	"encoding/json"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type stubRunner struct {
	id domain.StationID
}

type stubHandle struct{ sid string }

func (h *stubHandle) SendInput(context.Context, string) error { return nil }
func (h *stubHandle) Abort() error                            { return nil }
func (h *stubHandle) Detach() error                           { return nil }
func (h *stubHandle) SessionID() string                       { return h.sid }
func (h *stubHandle) Detachable() bool                        { return true }

func (r *stubRunner) StationID() domain.StationID { return r.id }
func (r *stubRunner) Start(_ context.Context, spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
	emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: "stub-" + spec.TaskID})
	return &stubHandle{sid: "stub-" + spec.TaskID}, nil
}

func mustMarshal(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func TestServiceRPCRoundtrip(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	reg.Register(&stubRunner{id: domain.StationClaude})
	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	sched.RefreshProbes(ctx)

	svc := NewService(st, sched, nil, nil, true)

	// 1. Create two local tasks via RPC
	if _, err := svc.Call(ctx, "createLocalTask", mustMarshal(map[string]any{
		"title": "本地任务 A", "description": "排查日志", "isCodeTask": false,
	})); err != nil {
		t.Fatalf("createLocalTask A: %v", err)
	}
	if _, err := svc.Call(ctx, "createLocalTask", mustMarshal(map[string]any{
		"title": "本地任务 B", "description": "汇总文档", "isCodeTask": false,
	})); err != nil {
		t.Fatalf("createLocalTask B: %v", err)
	}

	snapAny, err := svc.Call(ctx, "snapshot", nil)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	snap := snapAny.(domain.Snapshot)
	if len(snap.Tasks) != 2 {
		t.Fatalf("expected 2 local tasks, got %d", len(snap.Tasks))
	}

	// 2. Attach text snippet to first task
	tA := snap.Tasks[0].ID
	if _, err := svc.Call(ctx, "attachText", mustMarshal(map[string]any{
		"taskId": tA, "name": "error.log", "content": "HTTP 504 Gateway Timeout",
	})); err != nil {
		t.Fatalf("attachText: %v", err)
	}

	// 3. Save settings via RPC (with skipAutostartSync=true)
	cfg := snap.Settings
	cfg.ThemeID = "porcelain"
	cfg.GlassOpacity = 86
	cfg.ExcludedDidaLists = []string{"私人"}
	if _, err := svc.Call(ctx, "saveSettings", mustMarshal(cfg)); err != nil {
		t.Fatalf("saveSettings: %v", err)
	}
	loaded, _ := st.LoadSettings(ctx)
	if loaded.ThemeID != "porcelain" || loaded.GlassOpacity != 86 || len(loaded.ExcludedDidaLists) != 1 {
		t.Fatalf("settings not persisted: %+v", loaded)
	}

	// 4. Quit plan with no active tasks returns ActiveCount=0
	qpAny, err := svc.Call(ctx, "quitPlan", nil)
	if err != nil {
		t.Fatalf("quitPlan: %v", err)
	}
	qp := qpAny.(domain.QuitPlan)
	if qp.ActiveCount != 0 {
		t.Fatalf("expected 0 active tasks in quitPlan, got %d", qp.ActiveCount)
	}

	// 5. Unknown action returns error (and legacy import action is removed)
	if _, err := svc.Call(ctx, "nonExistentAction", nil); err == nil {
		t.Fatalf("expected error on unknown RPC action")
	}
	if _, err := svc.Call(ctx, "importLegacyDingTalkBridge", nil); err == nil {
		t.Fatalf("expected removed importLegacyDingTalkBridge action to return error")
	}
}

func TestServiceSecretMaskingCommentsAndLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	reg.Register(&stubRunner{id: domain.StationClaude})
	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	svc := NewService(st, sched, nil, nil, true)

	// 1. Save secrets including DidaMCPHeaders -> Snapshot masks plaintext and sets Has* flags
	cfg := domain.DefaultSettings()
	cfg.DidaToken = "secret-dida-token"
	cfg.DidaMCPHeaders = `{"X-Api-Key":"secret-hdr-val"}`
	cfg.YunxiaoToken = "secret-yx-token"
	cfg.PolishAPIKey = "secret-polish-key"
	snapRaw, err := svc.Call(ctx, "saveSettings", mustMarshal(cfg))
	if err != nil {
		t.Fatalf("saveSettings initial: %v", err)
	}
	snap := snapRaw.(domain.Snapshot)
	if snap.Settings.DidaToken != "" || !snap.Settings.HasDidaToken {
		t.Fatalf("expected DidaToken masked in snapshot: %+v", snap.Settings)
	}
	if snap.Settings.DidaMCPHeaders != "" || !snap.Settings.HasDidaMCPHeaders {
		t.Fatalf("expected DidaMCPHeaders masked in snapshot: %+v", snap.Settings)
	}
	if snap.Settings.YunxiaoToken != "" || !snap.Settings.HasYunxiaoToken {
		t.Fatalf("expected YunxiaoToken masked in snapshot: %+v", snap.Settings)
	}
	if snap.Settings.PolishAPIKey != "" || !snap.Settings.HasPolishAPIKey {
		t.Fatalf("expected PolishAPIKey masked in snapshot: %+v", snap.Settings)
	}

	// Re-saving masked snapshot settings must preserve all secrets on disk!
	snap.Settings.MaxConcurrency = 6
	if _, err := svc.Call(ctx, "saveSettings", mustMarshal(snap.Settings)); err != nil {
		t.Fatalf("saveSettings masked roundtrip: %v", err)
	}
	persisted, _ := st.LoadSettings(ctx)
	if persisted.DidaToken != "secret-dida-token" ||
		persisted.DidaMCPHeaders != `{"X-Api-Key":"secret-hdr-val"}` ||
		persisted.YunxiaoToken != "secret-yx-token" ||
		persisted.PolishAPIKey != "secret-polish-key" ||
		persisted.MaxConcurrency != 6 {
		t.Fatalf("secrets were not preserved across masked save: %+v", persisted)
	}

	// 2. Task create -> edit -> comment CRUD -> close -> archive
	if _, err := svc.Call(ctx, "createLocalTask", mustMarshal(map[string]any{
		"title": "端到端 RPC 测试任务", "description": "初始描述",
	})); err != nil {
		t.Fatalf("createLocalTask: %v", err)
	}
	s2Any, _ := svc.Call(ctx, "snapshot", nil)
	tid := s2Any.(domain.Snapshot).Tasks[0].ID

	if _, err := svc.Call(ctx, "editTask", mustMarshal(domain.TaskEditRequest{
		TaskID: tid, Title: "更新后的标题", Description: "新描述", Priority: 5, Progress: 0, HasProgress: true,
	})); err != nil {
		t.Fatalf("editTask: %v", err)
	}

	addResAny, err := svc.Call(ctx, "addTaskComment", mustMarshal(map[string]any{
		"taskId": tid, "content": "第一条本地评论",
	}))
	if err != nil {
		t.Fatalf("addTaskComment: %v", err)
	}
	addMap := addResAny.(map[string]any)
	cmt := addMap["comment"].(domain.TaskComment)
	if cmt.ID == "" || cmt.Content != "第一条本地评论" {
		t.Fatalf("unexpected comment: %+v", cmt)
	}

	if _, err := svc.Call(ctx, "editTaskComment", mustMarshal(map[string]any{
		"taskId": tid, "commentId": cmt.ID, "content": "修改后的评论",
	})); err != nil {
		t.Fatalf("editTaskComment: %v", err)
	}
	if _, err := svc.Call(ctx, "deleteTaskComment", mustMarshal(map[string]any{
		"taskId": tid, "commentId": cmt.ID,
	})); err != nil {
		t.Fatalf("deleteTaskComment: %v", err)
	}

	if _, err := svc.Call(ctx, "closeTask", mustMarshal(map[string]any{
		"taskId": tid, "note": "已验收关闭", "syncRemote": false,
	})); err != nil {
		t.Fatalf("closeTask: %v", err)
	}
	if _, err := svc.Call(ctx, "archiveTask", mustMarshal(map[string]any{
		"taskId": tid,
	})); err != nil {
		t.Fatalf("archiveTask: %v", err)
	}
	archived, _ := st.GetTask(ctx, tid)
	if archived == nil || archived.Status != domain.StatusArchived {
		t.Fatalf("expected archived status, got %+v", archived)
	}

	// 3. previewSound(none) + input validations on openExternalURL / openFolder
	if _, err := svc.Call(ctx, "previewSound", mustMarshal(map[string]any{"preset": "none", "volume": 0})); err != nil {
		t.Fatalf("previewSound(none): %v", err)
	}
	if _, err := svc.Call(ctx, "openExternalURL", mustMarshal(map[string]any{"url": ""})); err == nil {
		t.Fatalf("expected error on empty URL")
	}
	if _, err := svc.Call(ctx, "openFolder", mustMarshal(map[string]any{"path": ""})); err == nil {
		t.Fatalf("expected error on empty folder path")
	}
}
