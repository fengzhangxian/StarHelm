package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

	// 4. Local file & image resolution + previewLocalImage (relative workspace path, file:/// URI + #L suffix, and security guard)
	repoDir := t.TempDir()
	imgPath := filepath.Join(repoDir, "docs", "shot.png")
	if err := os.MkdirAll(filepath.Dir(imgPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// Minimal 1x1 PNG header bytes
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if err := os.WriteFile(imgPath, pngBytes, 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	cfgNow, _ := st.LoadSettings(ctx)
	cfgNow.Repos = []domain.RepoEntry{{Name: "demo", Path: repoDir}}
	_ = st.SaveSettings(ctx, cfgNow)

	prevResAny, err := svc.Call(ctx, "previewLocalImage", mustMarshal(map[string]any{"path": "docs/shot.png"}))
	if err != nil {
		t.Fatalf("previewLocalImage relative path failed: %v", err)
	}
	prevMap := prevResAny.(map[string]any)
	if !strings.HasPrefix(prevMap["dataUrl"].(string), "data:image/png;base64,") || prevMap["name"] != "shot.png" {
		t.Fatalf("unexpected previewLocalImage response: %+v", prevMap)
	}
	if got, err := svc.resolveAllowedLocalFile(ctx, "file:///"+filepath.ToSlash(imgPath)+"#L12-L34", ""); err != nil || got != imgPath {
		t.Fatalf("resolveAllowedLocalFile file:///+line failed: got=%q err=%v", got, err)
	}
	// Absolute paths anywhere on the local machine (e.g. D:\笔记\日志\...) are now allowed directly
	outsideFile := filepath.Join(t.TempDir(), "report_preview.png")
	_ = os.WriteFile(outsideFile, pngBytes, 0o644)
	if _, err := svc.Call(ctx, "previewLocalImage", mustMarshal(map[string]any{"path": outsideFile})); err != nil {
		t.Fatalf("expected absolute local image outside registered workspaces to be previewable, got err=%v", err)
	}
	// Non-existent absolute path must still fail cleanly
	if _, err := svc.Call(ctx, "previewLocalImage", mustMarshal(map[string]any{"path": filepath.Join(t.TempDir(), "missing.png")})); err == nil {
		t.Fatalf("expected error for non-existent absolute image path")
	}
	// Security regression: UNC network paths must be rejected (prevents SMB Net-NTLMv2 leaks)
	if _, err := svc.Call(ctx, "openLocalFile", mustMarshal(map[string]any{"path": `\\attacker.invalid\share\secret.txt`})); err == nil {
		t.Fatalf("expected UNC path to be rejected in openLocalFile")
	}
	if _, err := svc.Call(ctx, "revealLocalFile", mustMarshal(map[string]any{"path": `\\attacker.invalid\share\secret.txt`})); err == nil {
		t.Fatalf("expected UNC path to be rejected in revealLocalFile")
	}
	if _, err := svc.Call(ctx, "revealLocalFile", mustMarshal(map[string]any{"path": filepath.Join(t.TempDir(), "missing.txt")})); err == nil {
		t.Fatalf("expected non-existent path to be rejected in revealLocalFile")
	}
	if _, err := svc.Call(ctx, "revealLocalFile", mustMarshal(map[string]any{"path": "   "})); err == nil {
		t.Fatalf("expected empty path to be rejected in revealLocalFile")
	}
	if _, err := svc.Call(ctx, "openFolder", mustMarshal(map[string]any{"path": `\\attacker.invalid\share`})); err == nil {
		t.Fatalf("expected UNC path to be rejected in openFolder")
	}
	// Security regression: opaque http: URI without host must be rejected
	if _, err := svc.Call(ctx, "openExternalURL", mustMarshal(map[string]any{"url": "http:calc.exe"})); err == nil {
		t.Fatalf("expected opaque http: URL without host to be rejected")
	}

	// 5. Bare filename & duplicated repo-prefix resolution inside workspace + listLocalSkills discovery
	nestedJava := filepath.Join(repoDir, "src", "main", "java", "DesignTagGenerator.java")
	_ = os.MkdirAll(filepath.Dir(nestedJava), 0o755)
	_ = os.WriteFile(nestedJava, []byte("class DesignTagGenerator {}"), 0o644)
	if got, err := svc.resolveAllowedLocalFile(ctx, "DesignTagGenerator.java:66", ""); err != nil || got != nestedJava {
		t.Fatalf("expected bare filename lookup to resolve nested java file, got=%q err=%v", got, err)
	}
	skillFile := filepath.Join(repoDir, ".claude", "skills", "weekly-report", "SKILL.md")
	_ = os.MkdirAll(filepath.Dir(skillFile), 0o755)
	_ = os.WriteFile(skillFile, []byte("---\nname: weekly-report\ndescription: 根据本周 git 提交生成周报\n---\n"), 0o644)
	skAny, err := svc.Call(ctx, "listLocalSkills", nil)
	if err != nil {
		t.Fatalf("listLocalSkills failed: %v", err)
	}
	skList := skAny.(map[string]any)["skills"].([]localSkillEntry)
	foundWR := false
	for _, sk := range skList {
		if sk.Cmd == "/weekly-report" {
			foundWR = true
			break
		}
	}
	if !foundWR {
		t.Fatalf("expected listLocalSkills to discover /weekly-report, got %+v", skList)
	}

	// 6. Cross-platform executable/installer extension blocklist covers Windows + macOS + Linux
	for _, ext := range []string{".exe", ".bat", ".ps1", ".command", ".tool", ".app", ".pkg", ".dmg", ".scpt", ".webloc", ".desktop", ".appimage"} {
		if !isBlockedExecutableExt(ext) {
			t.Fatalf("expected %s to be blocked by isBlockedExecutableExt", ext)
		}
	}
	for _, ext := range []string{".png", ".pdf", ".md", ".txt", ".json", ".log"} {
		if isBlockedExecutableExt(ext) {
			t.Fatalf("expected %s NOT to be blocked by isBlockedExecutableExt", ext)
		}
	}
}

func TestServiceDefaultWorkspaceAndRemoveRepo(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	svc := NewService(st, sched, nil, nil)
	svc.skipAutostartSync = true

	wsDir := filepath.Join(t.TempDir(), "my-default-workspace")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatalf("mkdir wsDir: %v", err)
	}
	normWS := filepath.ToSlash(filepath.Clean(wsDir))

	// 1) setDefaultWorkspace registers dir in Repos and sets DefaultWorkspace
	if _, err := svc.Call(ctx, "setDefaultWorkspace", mustMarshal(map[string]any{"path": wsDir})); err != nil {
		t.Fatalf("setDefaultWorkspace failed: %v", err)
	}
	cfg, _ := st.LoadSettings(ctx)
	if cfg.DefaultWorkspace != normWS {
		t.Fatalf("expected DefaultWorkspace=%q, got %q", normWS, cfg.DefaultWorkspace)
	}
	if len(cfg.Repos) != 1 || cfg.Repos[0].Path != normWS {
		t.Fatalf("expected wsDir auto-registered in Repos, got %+v", cfg.Repos)
	}

	// 2) Invalid directory path must be rejected cleanly
	if _, err := svc.Call(ctx, "setDefaultWorkspace", mustMarshal(map[string]any{"path": filepath.Join(t.TempDir(), "does-not-exist-xyz")})); err == nil {
		t.Fatalf("expected error for non-existent default workspace")
	}

	// 3) removeRepo removes the entry and clears DefaultWorkspace if it matched
	if _, err := svc.Call(ctx, "removeRepo", mustMarshal(map[string]any{"path": normWS})); err != nil {
		t.Fatalf("removeRepo failed: %v", err)
	}
	cfg2, _ := st.LoadSettings(ctx)
	if len(cfg2.Repos) != 0 || cfg2.DefaultWorkspace != "" {
		t.Fatalf("expected Repos empty & DefaultWorkspace cleared after removeRepo, got repos=%+v def=%q", cfg2.Repos, cfg2.DefaultWorkspace)
	}

	// 4) savePromptTemplates persists custom dispatch prompt snippets with slash/category/pinned
	if _, err := svc.Call(ctx, "savePromptTemplates", mustMarshal(map[string]any{
		"templates": []map[string]any{
			{"label": "查根因", "slash": "/root cause", "category": "排障", "pinned": true, "text": "先定位根因不要直接改代码"},
			{"label": "重复别名测试", "slash": "ROOTCAUSE", "category": "研发", "pinned": false, "text": "二次测试正文"},
			{"label": "", "text": "   "},
		},
	})); err != nil {
		t.Fatalf("savePromptTemplates failed: %v", err)
	}
	cfg3, _ := st.LoadSettings(ctx)
	if len(cfg3.PromptTemplates) != 2 || cfg3.PromptTemplates[0].Label != "查根因" || cfg3.PromptTemplates[0].Slash != "rootcause" || cfg3.PromptTemplates[0].Category != "排障" || !cfg3.PromptTemplates[0].Pinned || cfg3.PromptTemplates[1].Slash != "" {
		t.Fatalf("unexpected PromptTemplates: %+v", cfg3.PromptTemplates)
	}

	// 5) togglePinTask & batchTransitionTasks work end-to-end (and closing clears Pinned)
	t1, _ := sched.CreateTask(ctx, "local", "批量置顶任务1", "", "", "", 0, false)
	t2, _ := sched.CreateTask(ctx, "local", "批量置顶任务2", "", "", "", 0, false)
	pinResAny, err := svc.Call(ctx, "togglePinTask", mustMarshal(map[string]any{"taskId": t1.ID}))
	if err != nil || pinResAny.(map[string]any)["pinned"] != true {
		t.Fatalf("togglePinTask failed: res=%v err=%v", pinResAny, err)
	}
	bResAny, err := svc.Call(ctx, "batchTransitionTasks", mustMarshal(map[string]any{
		"taskIds": []string{t1.ID, t2.ID}, "syncRemote": false,
	}))
	if err != nil {
		t.Fatalf("batchTransitionTasks failed: %v", err)
	}
	if bResAny.(map[string]any)["succeeded"] != 2 {
		t.Fatalf("expected 2 succeeded in batchTransitionTasks, got %+v", bResAny)
	}
	got1, _ := st.GetTask(ctx, t1.ID)
	if got1.Status != domain.StatusDone || got1.Pinned {
		t.Fatalf("expected closed task to be StatusDone and unpinned, got st=%s pinned=%v", got1.Status, got1.Pinned)
	}

	// 5b) toggleStarTask works on any status (done/shelved/inbox), survives status changes, and protects from ArchiveAllHistory
	starResAny, err := svc.Call(ctx, "toggleStarTask", mustMarshal(map[string]any{"taskId": t1.ID, "lean": true}))
	if err != nil || starResAny.(map[string]any)["starred"] != true {
		t.Fatalf("toggleStarTask failed on done task: res=%v err=%v", starResAny, err)
	}
	if _, err := sched.ArchiveAllHistory(ctx); err != nil {
		t.Fatalf("ArchiveAllHistory failed: %v", err)
	}
	gotStarred, _ := st.GetTask(ctx, t1.ID)
	if gotStarred == nil || !gotStarred.Starred || gotStarred.Status != domain.StatusDone {
		t.Fatalf("expected starred done task to remain starred and unarchived, got %+v", gotStarred)
	}
	unstarResAny, err := svc.Call(ctx, "toggleStarTask", mustMarshal(map[string]any{"taskId": t1.ID, "lean": true}))
	if err != nil || unstarResAny.(map[string]any)["starred"] != false {
		t.Fatalf("toggleStarTask unstar failed: res=%v err=%v", unstarResAny, err)
	}

	// 6) attachBytes -> removeAttachment removes both SQLite record and read-only file on disk
	tAtt, _ := sched.CreateTask(ctx, "local", "派发附件删除测试", "", "", "", 0, false)
	attResAny, err := svc.Call(ctx, "attachBytes", mustMarshal(map[string]any{
		"taskId":     tAtt.ID,
		"name":       "spec.txt",
		"mimeType":   "text/plain",
		"dataBase64": "aGVsbG8=",
		"deliverNow": false,
	}))
	if err != nil {
		t.Fatalf("attachBytes failed: %v", err)
	}
	attObj := attResAny.(map[string]any)["attachment"].(domain.Attachment)
	if _, statErr := os.Stat(attObj.StoredPath); statErr != nil {
		t.Fatalf("expected attached file on disk: %v", statErr)
	}
	rmResAny, err := svc.Call(ctx, "removeAttachment", mustMarshal(map[string]any{
		"taskId":       tAtt.ID,
		"attachmentId": attObj.ID,
	}))
	if err != nil {
		t.Fatalf("removeAttachment failed: %v", err)
	}
	if rmResAny.(map[string]any)["removed"].(domain.Attachment).ID != attObj.ID {
		t.Fatalf("unexpected removed attachment: %+v", rmResAny)
	}
	if _, statErr := os.Stat(attObj.StoredPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected read-only attachment file deleted from disk, statErr=%v", statErr)
	}
	remAtts, _ := st.ListAttachments(ctx, tAtt.ID)
	if len(remAtts) != 0 {
		t.Fatalf("expected 0 attachments remaining in SQLite, got %d", len(remAtts))
	}
}

func TestServiceLeanDeltaRPCs(t *testing.T) {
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

	created, err := sched.CreateTask(ctx, "local", "Lean Delta 性能验证", "说明", "", "", 1, false)
	if err != nil {
		t.Fatal(err)
	}

	assertLean := func(name string, resAny any, wantTask bool) uint64 {
		t.Helper()
		m, ok := resAny.(map[string]any)
		if !ok {
			t.Fatalf("%s: expected map response, got %T", name, resAny)
		}
		if _, hasSnap := m["snapshot"]; hasSnap {
			t.Fatalf("%s: lean response must NOT include full snapshot", name)
		}
		sv, ok := m["stateVersion"].(uint64)
		if !ok || sv == 0 {
			t.Fatalf("%s: expected positive stateVersion, got %#v", name, m["stateVersion"])
		}
		if wantTask && m["task"] == nil {
			t.Fatalf("%s: expected task delta in lean response", name)
		}
		return sv
	}

	v1 := assertLean("editTask", mustCall(t, svc, ctx, "editTask", map[string]any{
		"taskId": created.ID, "title": created.Title, "description": created.Description,
		"due": "2026-12-12 20:00", "priority": 5, "lean": true, "asyncSync": true,
	}), true)

	v2 := assertLean("togglePinTask", mustCall(t, svc, ctx, "togglePinTask", map[string]any{
		"taskId": created.ID, "lean": true,
	}), false)
	if v2 <= v1 {
		t.Fatalf("expected monotonic stateVersion on pin: v1=%d v2=%d", v1, v2)
	}

	v3 := assertLean("scheduleDispatch", mustCall(t, svc, ctx, "scheduleDispatch", map[string]any{
		"taskId": created.ID, "runAt": "2099-12-12 09:00",
		"dispatch": map[string]any{"stationId": "claude"},
		"lean":     true,
	}), true)
	if v3 <= v2 {
		t.Fatalf("expected monotonic stateVersion on scheduleDispatch: v2=%d v3=%d", v2, v3)
	}

	v4 := assertLean("cancelScheduledDispatch", mustCall(t, svc, ctx, "cancelScheduledDispatch", map[string]any{
		"taskId": created.ID, "lean": true,
	}), true)
	if v4 <= v3 {
		t.Fatalf("expected monotonic stateVersion on cancelScheduledDispatch: v3=%d v4=%d", v3, v4)
	}

	v5 := assertLean("shelveTask", mustCall(t, svc, ctx, "shelveTask", map[string]any{
		"taskId": created.ID, "wakeAt": "2099-12-13 09:30", "lean": true,
	}), true)
	if v5 <= v4 {
		t.Fatalf("expected monotonic stateVersion on shelveTask: v4=%d v5=%d", v4, v5)
	}

	v6 := assertLean("unshelveTask", mustCall(t, svc, ctx, "unshelveTask", map[string]any{
		"taskId": created.ID, "lean": true,
	}), true)
	if v6 <= v5 {
		t.Fatalf("expected monotonic stateVersion on unshelveTask: v5=%d v6=%d", v5, v6)
	}
}

func TestGetTaskDetailHydratesArchivedTask(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	svc := NewService(st, sched, nil, nil, true)

	initSnap := mustCall(t, svc, ctx, "createLocalTask", map[string]any{
		"title": "归档详情懒加载测试", "description": "验证归档后按需加载步骤与终端画面", "isCodeTask": false,
	}).(domain.Snapshot)
	if len(initSnap.Tasks) != 1 {
		t.Fatalf("expected 1 created task, got %d", len(initSnap.Tasks))
	}
	created := initSnap.Tasks[0]

	if _, err := st.AppendStep(ctx, domain.StepEvent{
		TaskID: created.ID,
		Kind:   "OUT",
		Title:  "已完成验收并输出结论",
	}); err != nil {
		t.Fatalf("AppendStep: %v", err)
	}
	if _, err := svc.Call(ctx, "attachText", mustMarshal(map[string]any{
		"taskId": created.ID, "name": "summary.txt", "content": "archived detail payload",
	})); err != nil {
		t.Fatalf("attachText: %v", err)
	}
	if err := st.SaveTaskScreen(ctx, created.ID, "FINAL TERMINAL SNAPSHOT"); err != nil {
		t.Fatalf("SaveTaskScreen: %v", err)
	}

	// Mark task archived directly via store so Snapshot omits its heavy history.
	loaded, err := st.GetTaskMeta(ctx, created.ID)
	if err != nil || loaded == nil {
		t.Fatalf("GetTaskMeta: %v", err)
	}
	loaded.Status = domain.StatusArchived
	if err := st.SaveTask(ctx, *loaded); err != nil {
		t.Fatalf("SaveTask archived: %v", err)
	}

	snap := mustCall(t, svc, ctx, "snapshot", nil).(domain.Snapshot)
	var archivedInSnap *domain.Task
	for i := range snap.Tasks {
		if snap.Tasks[i].ID == created.ID {
			archivedInSnap = &snap.Tasks[i]
			break
		}
	}
	if archivedInSnap == nil {
		t.Fatalf("archived task missing from snapshot")
	}
	if len(archivedInSnap.Steps) != 0 || len(archivedInSnap.Attachments) != 0 || archivedInSnap.LiveScreen != "" {
		t.Fatalf("expected snapshot to omit heavy archived history, got steps=%d atts=%d screen=%q",
			len(archivedInSnap.Steps), len(archivedInSnap.Attachments), archivedInSnap.LiveScreen)
	}

	detailMap := mustCall(t, svc, ctx, "getTaskDetail", map[string]any{
		"taskId": created.ID,
	}).(map[string]any)
	detail, ok := detailMap["task"].(*domain.Task)
	if !ok || detail == nil {
		t.Fatalf("expected *domain.Task in getTaskDetail response, got %#v", detailMap["task"])
	}
	foundStep := false
	for _, stp := range detail.Steps {
		if stp.Title == "已完成验收并输出结论" {
			foundStep = true
			break
		}
	}
	if !foundStep {
		t.Fatalf("expected hydrated step, got %#v", detail.Steps)
	}
	if len(detail.Attachments) != 1 || detail.Attachments[0].Name != "summary.txt" {
		t.Fatalf("expected hydrated attachment, got %#v", detail.Attachments)
	}
	if detail.LiveScreen != "FINAL TERMINAL SNAPSHOT" {
		t.Fatalf("expected hydrated liveScreen, got %q", detail.LiveScreen)
	}

	if _, err := svc.Call(ctx, "getTaskDetail", mustMarshal(map[string]any{"taskId": "   "})); err == nil {
		t.Fatalf("expected error for blank taskId")
	}
}

func TestYunxiaoHandoffEditReclaimAndArchive(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	svc := NewService(st, sched, nil, nil, true)

	yxTask := domain.Task{
		ID:               "yx_handoff_1",
		Source:           domain.SourceYunxiao,
		SourceLabel:      "云效 · WTFP-9901",
		ExternalID:       "ext_9901",
		Title:            "云效转派与收回测试",
		Status:           domain.StatusInbox,
		SourceStatus:     "待确认",
		SourceAssignee:   "冯彰显",
		SourceAssigneeID: "u_me",
	}
	if err := st.SaveTask(ctx, yxTask); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. Reassigning an inbox Yunxiao task to a colleague moves it immediately to「已转交」(StatusArchived, ManuallyArchived=false).
	res1 := mustCall(t, svc, ctx, "editTask", map[string]any{
		"taskId": yxTask.ID, "title": yxTask.Title, "description": "",
		"assignee": "陈念鹏", "assigneeId": "u_chen", "lean": true, "asyncSync": true,
	}).(map[string]any)
	t1 := res1["task"].(*domain.Task)
	if t1.Status != domain.StatusArchived || t1.ManuallyArchived || t1.HandedOffTo != "陈念鹏" || t1.Phase != "已转交给 陈念鹏" {
		t.Fatalf("expected immediate handoff to archived+HandedOffTo, got st=%s manual=%v handoff=%q phase=%q",
			t1.Status, t1.ManuallyArchived, t1.HandedOffTo, t1.Phase)
	}

	// 2. Fixing a wrong colleague while in「已转交」updates HandedOffTo cleanly.
	res2 := mustCall(t, svc, ctx, "editTask", map[string]any{
		"taskId": yxTask.ID, "title": yxTask.Title, "description": "",
		"assignee": "李四", "assigneeId": "u_lisi", "lean": true, "asyncSync": true,
	}).(map[string]any)
	t2 := res2["task"].(*domain.Task)
	if t2.Status != domain.StatusArchived || t2.HandedOffTo != "李四" || t2.Phase != "已转交给 李四" {
		t.Fatalf("expected updated handoff target 李四, got st=%s handoff=%q phase=%q", t2.Status, t2.HandedOffTo, t2.Phase)
	}

	// 3. Reclaiming back to self restores StatusInbox in one step and clears handoff metadata.
	res3 := mustCall(t, svc, ctx, "editTask", map[string]any{
		"taskId": yxTask.ID, "title": yxTask.Title, "description": "",
		"assignee": "冯彰显", "assigneeId": "u_me", "reclaimToSelf": true, "lean": true, "asyncSync": true,
	}).(map[string]any)
	t3 := res3["task"].(*domain.Task)
	if t3.Status != domain.StatusInbox || t3.HandedOffTo != "" || t3.Phase != "" || strings.Contains(t3.SourceUpdateMsg, "已转派") {
		t.Fatalf("expected reclaim back to inbox cleanly, got st=%s handoff=%q phase=%q msg=%q",
			t3.Status, t3.HandedOffTo, t3.Phase, t3.SourceUpdateMsg)
	}

	// 4. Archiving a review task that was reassigned moves it into「已转交」with ManuallyArchived=false and no stale "待验收" phase.
	revTask := domain.Task{
		ID:              "yx_review_handoff",
		Source:          domain.SourceYunxiao,
		ExternalID:      "ext_9902",
		Title:           "待验收已转派任务",
		Status:          domain.StatusReview,
		Phase:           "待验收",
		SourceAssignee:  "陈念鹏",
		SourceUpdateMsg: "云效工作项已转派给「陈念鹏」（当前状态：待确认），建议确认是否中止或归档",
		SourceChanged:   true,
	}
	if err := st.SaveTask(ctx, revTask); err != nil {
		t.Fatalf("SaveTask review: %v", err)
	}
	mustCall(t, svc, ctx, "archiveTask", map[string]any{"taskId": revTask.ID})
	archGot, err := st.GetTask(ctx, revTask.ID)
	if err != nil || archGot == nil {
		t.Fatalf("GetTask archived review: %v", err)
	}
	if archGot.Status != domain.StatusArchived || archGot.ManuallyArchived || archGot.HandedOffTo != "陈念鹏" || archGot.Phase != "已转交给 陈念鹏" {
		t.Fatalf("expected archived review handoff to clear stale phase & keep ManuallyArchived=false, got st=%s manual=%v handoff=%q phase=%q",
			archGot.Status, archGot.ManuallyArchived, archGot.HandedOffTo, archGot.Phase)
	}
}

func TestDispatchClearsStaleScreenAndElapsedOnFreshRun(t *testing.T) {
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

	// Simulate an inbox task that previously ran (has stale LiveScreen & 41min ElapsedSec) but no resumable session handle.
	tk := domain.Task{
		ID:         "tsk_stale_scr",
		Source:     domain.SourceLocal,
		Title:      "历史单据重新派发防拼接测试",
		Status:     domain.StatusInbox,
		StationID:  domain.StationClaude,
		ElapsedSec: 2460,
	}
	if err := st.SaveTask(ctx, tk); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if err := st.SaveTaskScreen(ctx, tk.ID, "OLD DEAD SESSION OUTPUT THAT MUST NOT STITCH"); err != nil {
		t.Fatalf("SaveTaskScreen: %v", err)
	}

	dispatched, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{tk.ID},
		StationID: domain.StationClaude,
		Strategy:  "single",
	})
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if dispatched.ElapsedSec >= 2400 {
		t.Fatalf("expected ElapsedSec reset on fresh run without resumable session, got %d", dispatched.ElapsedSec)
	}
	scr, err := st.GetTaskScreen(ctx, tk.ID)
	if err != nil {
		t.Fatalf("GetTaskScreen: %v", err)
	}
	if strings.Contains(scr, "OLD DEAD SESSION OUTPUT") {
		t.Fatalf("expected stale terminal screen cleared on fresh dispatch, got %q", scr)
	}
}

func TestCreateLocalTaskWithScreenshotsAndFiles(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	svc := NewService(st, sched, nil, nil)
	svc.skipAutostartSync = true

	// Create a local file on disk to simulate native filedrop
	dropDir := t.TempDir()
	logPath := filepath.Join(dropDir, "crash.log")
	if err := os.WriteFile(logPath, []byte("ERROR: timeout on upstream"), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	// Minimal valid 1x1 PNG base64
	pngB64 := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

	// 1) Create local task with BOTH base64 screenshot AND dropped local filePath (and empty title -> auto-derived!)
	snapAny := mustCall(t, svc, ctx, "createLocalTask", map[string]any{
		"title":        "",
		"description":  "帮我分析这个报错截图和日志",
		"priority":     3,
		"isCodeTask":   false,
		"targetSource": "local",
		"attachments": []map[string]any{
			{"name": "error-shot.png", "mimeType": "image/png", "dataBase64": pngB64},
		},
		"filePaths": []string{logPath},
	})
	snap := snapAny.(domain.Snapshot)
	if len(snap.Tasks) != 1 {
		t.Fatalf("expected 1 created task, got %d", len(snap.Tasks))
	}
	tk := snap.Tasks[0]
	if tk.Title != "附件任务 · error-shot.png" {
		t.Fatalf("expected auto-derived title from first attachment, got %q", tk.Title)
	}
	if len(tk.Attachments) != 2 {
		t.Fatalf("expected 2 persisted attachments on local task, got %d (%+v)", len(tk.Attachments), tk.Attachments)
	}
	var shotAttID string
	for _, a := range tk.Attachments {
		if a.Name == "error-shot.png" {
			shotAttID = a.ID
		}
		if _, statErr := os.Stat(a.StoredPath); statErr != nil {
			t.Fatalf("expected isolated attachment file to exist on disk: %s (%v)", a.StoredPath, statErr)
		}
	}
	if shotAttID == "" {
		t.Fatalf("expected screenshot attachment error-shot.png in %+v", tk.Attachments)
	}

	// 2) Verify readAttachmentPreview works for the newly created task's screenshot
	prevAny := mustCall(t, svc, ctx, "readAttachmentPreview", map[string]any{
		"taskId":       tk.ID,
		"attachmentId": shotAttID,
	})
	prevMap := prevAny.(map[string]string)
	if !strings.HasPrefix(prevMap["dataUrl"], "data:image/png;base64,") {
		t.Fatalf("unexpected attachment preview dataUrl: %q", prevMap["dataUrl"])
	}

	// 3) Verify empty title + empty attachments still rejects cleanly
	if _, err := svc.Call(ctx, "createLocalTask", mustMarshal(map[string]any{
		"title":        "   ",
		"description":  "no attachments",
		"targetSource": "local",
	})); err == nil {
		t.Fatalf("expected error when both title and attachments are empty")
	}
}

func TestParseReleaseCollabTextFromMarkdownFileAndUnblockRPC(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	svc := NewService(st, sched, nil, nil, true)

	// 1) Parse .md file via filePath
	tmpDir := t.TempDir()
	mdPath := filepath.Join(tmpDir, "oona-v1.4.0-release.md")
	mdContent := "# 作品保存接口性能优化\n\n版本：v1.4.0\n- Apollo 配置：`oona.design.save.async=true`\n- SQL 迁移：`db/20261210_design_idx.sql`\n"
	if err := os.WriteFile(mdPath, []byte(mdContent), 0o644); err != nil {
		t.Fatalf("write md: %v", err)
	}
	resAny := mustCall(t, svc, ctx, "parseReleaseCollabText", map[string]any{
		"filePath": mdPath,
		"forceAi":  false,
	})
	res, ok := resAny.(*domain.ParseReleaseCollabTextResult)
	if !ok || res == nil {
		t.Fatalf("unexpected result type %T", resAny)
	}
	if res.Title != "作品保存接口性能优化" || res.Batch != "v1.4.0" || res.FileName != "oona-v1.4.0-release.md" || !strings.Contains(res.SourceText, "oona.design.save.async=true") {
		t.Fatalf("unexpected parsed md file result: %+v", res)
	}
	if len(res.Configs) == 0 || len(res.Migrations) == 0 {
		t.Fatalf("expected configs & migrations from .md file, got %+v", res)
	}

	// Reject unsupported binary extension
	exePath := filepath.Join(tmpDir, "bad.exe")
	_ = os.WriteFile(exePath, []byte("MZ"), 0o644)
	if _, err := svc.Call(ctx, "parseReleaseCollabText", mustMarshal(map[string]any{"filePath": exePath})); err == nil {
		t.Fatalf("expected error for unsupported binary extension")
	}

	// 2) unblockTaskRelease RPC clears blocked flag
	now := time.Now().UTC()
	_ = st.SaveTask(ctx, domain.Task{
		ID: "tsk_blk_rpc", ExternalID: "tsk_blk_rpc", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "手工解除阻塞测试",
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd, Blocked: true, BlockedReason: "手动测试阻塞",
			StagedAt: &now, UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})
	mustCall(t, svc, ctx, "unblockTaskRelease", map[string]any{"taskId": "tsk_blk_rpc"})
	got, _ := st.GetTask(ctx, "tsk_blk_rpc")
	if got == nil || got.Release == nil || got.Release.Blocked {
		t.Fatalf("expected unblockTaskRelease RPC to clear blocked, got %+v", got)
	}
}

func TestWave8_WidgetDispatchPreflightIncludesSyncStatusAndCancelSplitJob(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	svc := NewService(st, sched, nil, nil, true)

	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID: "widget_t1", ExternalID: "widget_t1", Source: domain.SourceLocal,
		Status: domain.StatusInbox, Title: "Widget Preflight Task",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	res := svc.openWidgetDispatchPreflight(ctx, []string{"widget_t1"}, string(domain.StationCodex))
	if _, hasKey := res["syncStatus"]; !hasKey {
		t.Fatalf("expected openWidgetDispatchPreflight response to include syncStatus key, got %+v", res)
	}

	// cancelSplitJob cleanly falls back locally when no remote peer is reachable
	cancelRes := mustCall(t, svc, ctx, "cancelSplitJob", map[string]any{"taskId": "widget_t1"})
	mp, ok := cancelRes.(map[string]any)
	if !ok {
		t.Fatalf("unexpected cancelSplitJob result type %T", cancelRes)
	}
	if _, hasCancelled := mp["cancelled"]; !hasCancelled {
		t.Fatalf("expected cancelSplitJob response to contain cancelled key, got %+v", mp)
	}
}

func mustCall(t *testing.T, svc *Service, ctx context.Context, action string, payload any) any {
	t.Helper()
	res, err := svc.Call(ctx, action, mustMarshal(payload))
	if err != nil {
		t.Fatalf("%s failed: %v", action, err)
	}
	return res
}
