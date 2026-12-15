package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestChatSessionCRUDRefsAndConvertToTask(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	// Seed a task and a code review for @ref autocomplete and workspace overview.
	_, err = sched.CreateTask(ctx, "local", "优化 oona-recsys 首屏慢请求", "检查缓存与数据库写入耗时", "", "", 5, false)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID:           "cr_257",
		RepoID:       "org/bffoona",
		RepoName:     "bffoona",
		LocalID:      "257",
		Title:        "feat(work): 图库 64B Range 校验",
		AuthorName:   "曹胜东",
		SourceBranch: "feat/range",
		TargetBranch: "main",
		Status:       domain.CRStatusAwaitingConfirm,
	})

	// 1. Create, update, pin, and list chat sessions
	sess, err := sched.CreateChatSession(ctx, "", "", "", nil)
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}
	if !sess.IncludeWorkspaceCtx {
		t.Fatalf("expected IncludeWorkspaceCtx default true")
	}

	pinned := true
	newTitle := "性能排查随手聊"
	updated, err := sched.UpdateChatSession(ctx, ChatSessionPatch{
		ID:     sess.ID,
		Title:  &newTitle,
		Pinned: &pinned,
	})
	if err != nil || !updated.Pinned || updated.Title != newTitle {
		t.Fatalf("UpdateChatSession unexpected result: %+v err=%v", updated, err)
	}

	list, err := sched.ListChatSessions(ctx)
	if err != nil || len(list) != 1 || list[0].ID != sess.ID {
		t.Fatalf("ListChatSessions: %+v err=%v", list, err)
	}

	// 2. Search @refs across tasks + code reviews
	refs := sched.SearchChatRefs(ctx, "oona", 10)
	if len(refs) == 0 {
		t.Fatalf("expected SearchChatRefs to find matching tasks/CRs")
	}
	crRefs := sched.SearchChatRefs(ctx, "257", 10)
	if len(crRefs) == 0 || crRefs[0].Kind != "codereview" {
		t.Fatalf("expected SearchChatRefs to find codereview #257, got %+v", crRefs)
	}

	// 3. Workspace overview includes seeded task & open CR
	summary := sched.buildChatWorkspaceSummary(ctx)
	if !strings.Contains(summary, "oona-recsys") || !strings.Contains(summary, "bffoona #257") {
		t.Fatalf("expected workspace summary to include task & CR, got:\n%s", summary)
	}

	// 4. Persist messages & verify ConvertChatToTask creates a clean local task
	_ = st.SaveChatMessage(ctx, domain.ChatMessage{
		ID:        "cmsg_u1",
		SessionID: sess.ID,
		Role:      "user",
		Content:   "首屏慢查询怎么排查？",
		CreatedAt: time.Now().UTC().Add(-2 * time.Second),
	})
	_ = st.SaveChatMessage(ctx, domain.ChatMessage{
		ID:        "cmsg_a1",
		SessionID: sess.ID,
		Role:      "assistant",
		Content:   "## 首屏慢查询排查方案\n1. 检查连接池空闲回收\n2. 补齐首屏链路耗时日志",
		CreatedAt: time.Now().UTC(),
	})

	conv, err := sched.ConvertChatToTask(ctx, sess.ID, "cmsg_a1", true)
	if err != nil {
		t.Fatalf("ConvertChatToTask: %v", err)
	}
	draft, ok := conv["draft"].(domain.ChatToTaskDraft)
	if !ok || draft.Title != "首屏慢查询排查方案" {
		t.Fatalf("expected heading extracted as title, got %+v", conv["draft"])
	}
	if conv["task"] == nil {
		t.Fatalf("expected local task created when createTask=true")
	}

	// 5. Delete session cascades messages
	if err := sched.DeleteChatSession(ctx, sess.ID); err != nil {
		t.Fatalf("DeleteChatSession: %v", err)
	}
	msgsAfter, _ := st.ListChatMessages(ctx, sess.ID, 50)
	if len(msgsAfter) != 0 {
		t.Fatalf("expected messages deleted on session delete, got %d", len(msgsAfter))
	}
}
