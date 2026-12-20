package app

import (
	"context"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestLeanSingleTaskMutations(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Verify hasAnyTaskFast on empty DB
	hasAny, err := hasAnyTaskFast(ctx, st)
	if err != nil {
		t.Fatalf("hasAnyTaskFast(empty): %v", err)
	}
	if hasAny {
		t.Fatalf("expected hasAnyTaskFast=false on empty DB")
	}

	reg := agents.NewRegistry()
	reg.Register(&stubRunner{id: domain.StationClaude})
	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	sched.RefreshProbes(ctx)
	svc := NewService(st, sched, nil, nil, true)

	// Create two local tasks
	if _, err := svc.Call(ctx, "createLocalTask", mustMarshal(map[string]any{
		"title": "Lean Task A", "description": "desc A", "isCodeTask": false,
	})); err != nil {
		t.Fatalf("createLocalTask A: %v", err)
	}
	if _, err := svc.Call(ctx, "createLocalTask", mustMarshal(map[string]any{
		"title": "Lean Task B", "description": "desc B", "isCodeTask": false,
	})); err != nil {
		t.Fatalf("createLocalTask B: %v", err)
	}

	hasAny, err = hasAnyTaskFast(ctx, st)
	if err != nil || !hasAny {
		t.Fatalf("expected hasAnyTaskFast=true after creating tasks, got (%v, %v)", hasAny, err)
	}

	snapAny, err := svc.Call(ctx, "snapshot", nil)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	snap := snapAny.(domain.Snapshot)
	if len(snap.Tasks) != 2 {
		t.Fatalf("expected 2 tasks, got %d", len(snap.Tasks))
	}
	tA := snap.Tasks[0].ID
	tB := snap.Tasks[1].ID

	assertLeanMap := func(name string, res any) map[string]any {
		t.Helper()
		m, ok := res.(map[string]any)
		if !ok {
			t.Fatalf("%s: expected map[string]any, got %T", name, res)
		}
		if _, hasSnap := m["snapshot"]; hasSnap {
			t.Fatalf("%s: lean response must not include full snapshot", name)
		}
		sv, ok := m["stateVersion"]
		if !ok || sv == nil {
			t.Fatalf("%s: missing stateVersion", name)
		}
		return m
	}

	// 1. addTaskComment / editTaskComment / deleteTaskComment (lean)
	addRes, err := svc.Call(ctx, "addTaskComment", mustMarshal(map[string]any{
		"taskId": tA, "content": "hello lean comment", "lean": true,
	}))
	if err != nil {
		t.Fatalf("addTaskComment lean: %v", err)
	}
	addMap := assertLeanMap("addTaskComment", addRes)
	if addMap["task"] == nil {
		t.Fatalf("addTaskComment lean: missing task")
	}
	comment, ok := addMap["comment"].(domain.TaskComment)
	if !ok || comment.ID == "" {
		t.Fatalf("addTaskComment lean: expected domain.TaskComment, got %#v", addMap["comment"])
	}

	editRes, err := svc.Call(ctx, "editTaskComment", mustMarshal(map[string]any{
		"taskId": tA, "commentId": comment.ID, "content": "updated lean comment", "lean": true,
	}))
	if err != nil {
		t.Fatalf("editTaskComment lean: %v", err)
	}
	if assertLeanMap("editTaskComment", editRes)["task"] == nil {
		t.Fatalf("editTaskComment lean: missing task")
	}

	delCmtRes, err := svc.Call(ctx, "deleteTaskComment", mustMarshal(map[string]any{
		"taskId": tA, "commentId": comment.ID, "lean": true,
	}))
	if err != nil {
		t.Fatalf("deleteTaskComment lean: %v", err)
	}
	if assertLeanMap("deleteTaskComment", delCmtRes)["task"] == nil {
		t.Fatalf("deleteTaskComment lean: missing task")
	}

	// 2. attachText & removeAttachment (lean)
	attRes, err := svc.Call(ctx, "attachText", mustMarshal(map[string]any{
		"taskId": tA, "name": "note.txt", "content": "lean attachment", "lean": true,
	}))
	if err != nil {
		t.Fatalf("attachText lean: %v", err)
	}
	attMap := assertLeanMap("attachText", attRes)
	if attMap["task"] == nil {
		t.Fatalf("attachText lean: missing task")
	}
	att, ok := attMap["attachment"].(domain.Attachment)
	if !ok || att.ID == "" {
		t.Fatalf("attachText lean: expected domain.Attachment, got %#v", attMap["attachment"])
	}
	rmAttRes, err := svc.Call(ctx, "removeAttachment", mustMarshal(map[string]any{
		"taskId": tA, "attachmentId": att.ID, "lean": true,
	}))
	if err != nil {
		t.Fatalf("removeAttachment lean: %v", err)
	}
	if assertLeanMap("removeAttachment", rmAttRes)["task"] == nil {
		t.Fatalf("removeAttachment lean: missing task")
	}

	// 3. setTaskDependency (lean)
	depRes, err := svc.Call(ctx, "setTaskDependency", mustMarshal(map[string]any{
		"taskId": tA, "dependsOnId": tB, "autoDispatch": true, "lean": true,
	}))
	if err != nil {
		t.Fatalf("setTaskDependency lean: %v", err)
	}
	if assertLeanMap("setTaskDependency", depRes)["task"] == nil {
		t.Fatalf("setTaskDependency lean: missing task")
	}

	// 4. closeTask / resetTaskToInbox / archiveTask / unarchiveTask (lean)
	closeRes, err := svc.Call(ctx, "closeTask", mustMarshal(map[string]any{
		"taskId": tA, "note": "done lean", "lean": true,
	}))
	if err != nil {
		t.Fatalf("closeTask lean: %v", err)
	}
	if tk, ok := assertLeanMap("closeTask", closeRes)["task"].(*domain.Task); !ok || tk.Status != domain.StatusDone {
		t.Fatalf("closeTask lean: expected done task, got %#v", closeRes)
	}

	resetRes, err := svc.Call(ctx, "resetTaskToInbox", mustMarshal(map[string]any{
		"taskId": tA, "lean": true,
	}))
	if err != nil {
		t.Fatalf("resetTaskToInbox lean: %v", err)
	}
	if tk, ok := assertLeanMap("resetTaskToInbox", resetRes)["task"].(*domain.Task); !ok || tk.Status != domain.StatusInbox {
		t.Fatalf("resetTaskToInbox lean: expected inbox task, got %#v", resetRes)
	}

	archRes, err := svc.Call(ctx, "archiveTask", mustMarshal(map[string]any{
		"taskId": tA, "lean": true,
	}))
	if err != nil {
		t.Fatalf("archiveTask lean: %v", err)
	}
	if tk, ok := assertLeanMap("archiveTask", archRes)["task"].(*domain.Task); !ok || tk.Status != domain.StatusArchived {
		t.Fatalf("archiveTask lean: expected archived task, got %#v", archRes)
	}

	unarchRes, err := svc.Call(ctx, "unarchiveTask", mustMarshal(map[string]any{
		"taskId": tA, "targetStatus": "inbox", "lean": true,
	}))
	if err != nil {
		t.Fatalf("unarchiveTask lean: %v", err)
	}
	if tk, ok := assertLeanMap("unarchiveTask", unarchRes)["task"].(*domain.Task); !ok || tk.Status != domain.StatusInbox {
		t.Fatalf("unarchiveTask lean: expected inbox task, got %#v", unarchRes)
	}

	// 5. stageTaskRelease & saveReleaseManifest (lean)
	stageRes, err := svc.Call(ctx, "stageTaskRelease", mustMarshal(map[string]any{
		"taskId": tA, "stage": domain.ReleaseStagePendingProd, "batch": "v1.0", "lean": true,
	}))
	if err != nil {
		t.Fatalf("stageTaskRelease lean: %v", err)
	}
	if assertLeanMap("stageTaskRelease", stageRes)["task"] == nil {
		t.Fatalf("stageTaskRelease lean: missing task")
	}

	manifestRes, err := svc.Call(ctx, "saveReleaseManifest", mustMarshal(map[string]any{
		"taskId": tA, "stage": domain.ReleaseStagePendingProd, "batch": "v1.1", "lean": true,
	}))
	if err != nil {
		t.Fatalf("saveReleaseManifest lean: %v", err)
	}
	if assertLeanMap("saveReleaseManifest", manifestRes)["task"] == nil {
		t.Fatalf("saveReleaseManifest lean: missing task")
	}

	// 6. Backward compatibility: archiveTask without lean returns domain.Snapshot
	fullRes, err := svc.Call(ctx, "archiveTask", mustMarshal(map[string]any{
		"taskId": tB,
	}))
	if err != nil {
		t.Fatalf("archiveTask full: %v", err)
	}
	if _, ok := fullRes.(domain.Snapshot); !ok {
		t.Fatalf("archiveTask without lean must return domain.Snapshot, got %T", fullRes)
	}

	// 7. deleteTask (lean) returns deletedTaskId + stateVersion
	delRes, err := svc.Call(ctx, "deleteTask", mustMarshal(map[string]any{
		"taskId": tA, "lean": true,
	}))
	if err != nil {
		t.Fatalf("deleteTask lean: %v", err)
	}
	delMap := assertLeanMap("deleteTask", delRes)
	if delMap["deletedTaskId"] != tA {
		t.Fatalf("deleteTask lean: expected deletedTaskId=%s, got %#v", tA, delMap["deletedTaskId"])
	}
}
