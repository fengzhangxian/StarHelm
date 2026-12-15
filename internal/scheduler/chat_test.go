package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

func TestChatStreamingRegenerateEditAndStopPartial(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var mu sync.Mutex
	turnCount := 0
	var holdStream chan struct{}
	mockSSE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		turnCount++
		curTurn := turnCount
		hold := holdStream
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{"你好，", fmt.Sprintf("这是第 %d 轮", curTurn), "流式回复。"}
		for i, ch := range chunks {
			payload, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{"delta": map[string]any{"content": ch}}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			if flusher != nil {
				flusher.Flush()
			}
			if i == 0 && hold != nil {
				select {
				case <-hold:
				case <-r.Context().Done():
					return
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer mockSSE.Close()

	ctx := context.Background()
	cfg, _ := st.LoadSettings(ctx)
	cfg.CloudAIProtocol = "openai"
	cfg.CloudAIBaseURL = mockSSE.URL + "/v1"
	cfg.CloudAIAPIKey = "sk-stream-test"
	cfg.CloudAIModel = "gpt-4o-mini"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	var evMu sync.Mutex
	var streamEvents []string
	var changedKinds []string
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(ev string, payload any) {
		evMu.Lock()
		defer evMu.Unlock()
		mp, _ := payload.(map[string]any)
		if ev == "chat:stream" {
			if txt, _ := mp["text"].(string); txt != "" {
				streamEvents = append(streamEvents, txt)
			}
		} else if ev == "chat:changed" {
			if k, _ := mp["kind"].(string); k != "" {
				changedKinds = append(changedKinds, k)
			}
		}
	})

	// 1. Send message -> verify live SSE streaming chunks + DurationMs populated
	res, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		Content:   "测试流式回复",
		StationID: domain.StationCloudAI,
	})
	if err != nil {
		t.Fatalf("SendChatMessage: %v", err)
	}
	sess := res["session"].(domain.ChatSession)
	deadline := time.Now().Add(5 * time.Second)
	var det *domain.ChatSessionDetail
	for time.Now().Before(deadline) {
		det, _ = sched.GetChatSession(ctx, sess.ID)
		if det != nil && !det.Running && len(det.Messages) == 2 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if det == nil || len(det.Messages) != 2 || !strings.Contains(det.Messages[1].Content, "第 1 轮流式回复") {
		t.Fatalf("expected streamed assistant reply, got: %+v", det)
	}
	evMu.Lock()
	gotStreams := len(streamEvents)
	evMu.Unlock()
	if gotStreams == 0 {
		t.Fatalf("expected live chat:stream events during SSE reply, got 0")
	}

	// 2. Regenerate -> replaces assistant reply cleanly
	astID := det.Messages[1].ID
	if _, err := sched.RegenerateChatMessage(ctx, sess.ID, astID); err != nil {
		t.Fatalf("RegenerateChatMessage: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		det, _ = sched.GetChatSession(ctx, sess.ID)
		if det != nil && !det.Running && len(det.Messages) == 2 && det.Messages[1].ID != astID {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if det == nil || len(det.Messages) != 2 || !strings.Contains(det.Messages[1].Content, "第 2 轮流式回复") {
		t.Fatalf("expected regenerated reply from turn 2, got: %+v", det)
	}

	// 3. Edit & Resend -> updates user message & generates fresh reply
	userID := det.Messages[0].ID
	if _, err := sched.EditAndResendChatMessage(ctx, sess.ID, userID, "修改后的问题"); err != nil {
		t.Fatalf("EditAndResendChatMessage: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		det, _ = sched.GetChatSession(ctx, sess.ID)
		if det != nil && !det.Running && len(det.Messages) == 2 && strings.Contains(det.Messages[1].Content, "第 3 轮") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if det == nil || det.Messages[0].Content != "修改后的问题" || !strings.Contains(det.Messages[1].Content, "第 3 轮") {
		t.Fatalf("expected edited user message + turn 3 reply, got: %+v", det)
	}

	// 4. Mid-stream Stop -> preserves already-streamed partial reply with Stopped=true!
	mu.Lock()
	holdStream = make(chan struct{})
	mu.Unlock()
	if _, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess.ID,
		Content:   "触发中途停止",
		StationID: domain.StationCloudAI,
	}); err != nil {
		t.Fatalf("SendChatMessage stop test: %v", err)
	}
	// Wait until first chunk streams in
	waitPartial := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitPartial) {
		d2, _ := sched.GetChatSession(ctx, sess.ID)
		if d2 != nil && strings.Contains(d2.StreamingText, "你好") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	sched.StopChatTurn(sess.ID)
	waitSaved := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitSaved) {
		det, _ = sched.GetChatSession(ctx, sess.ID)
		if det != nil && !det.Running && len(det.Messages) == 4 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if det == nil || len(det.Messages) != 4 || !det.Messages[3].Stopped || !strings.Contains(det.Messages[3].Content, "你好") {
		t.Fatalf("expected partial streamed reply preserved with Stopped=true, got: %+v", det)
	}
}

func TestChatFriendlyRefsSlashAndMessageQueue(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// 1. Verify @ ref labels omit 24-char Dida hex IDs, keep WTFP-1886, and localize statuses to Chinese.
	ctx := context.Background()
	now := time.Now().UTC()
	_ = st.SaveTask(ctx, domain.Task{
		ID:            "tsk_hex",
		ExternalID:    "6b214ee4e4b048de23c42144",
		Source:        domain.SourceDida,
		SourceProject: "任务",
		Title:         "RDS 慢查询排查",
		Status:        domain.StatusShelved,
		CreatedAt:     now,
		UpdatedAt:     now,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID:            "tsk_wtfp",
		ExternalID:    "WTFP-1886",
		Source:        domain.SourceYunxiao,
		SourceProject: "APP & Darwin",
		Title:         "修复素材库翻页条溢出",
		Status:        domain.StatusReview,
		CreatedAt:     now,
		UpdatedAt:     now,
	})

	// 2. Verify slash-skill detector + CLI args behavior
	if !hasChatSlashSkill("/weekly-report 汇总本周") || !hasChatSlashSkill("请用 /pdf 分析这份报告") {
		t.Fatalf("expected hasChatSlashSkill to detect slash commands")
	}
	if hasChatSlashSkill("https://example.com/foo/bar") {
		t.Fatalf("URL paths must not falsely trigger hasChatSlashSkill")
	}
	slashSpec := agents.HeadlessTurnSpec{
		PermissionMode:      domain.PermReadOnly,
		AllowReadOnlyTools:  true,
		EnableSlashCommands: true,
		UserPrompt:          "/weekly-report",
	}
	agyWithSlash, _ := agents.BuildAgyHeadlessArgs(slashSpec)
	for _, a := range agyWithSlash {
		if a == "--disable-slash-commands" {
			t.Fatalf("expected --disable-slash-commands omitted when EnableSlashCommands=true: %v", agyWithSlash)
		}
	}
	claudeWithSlash, _ := agents.BuildClaudeHeadlessArgs(slashSpec, false)
	for _, a := range claudeWithSlash {
		if a == "--disable-slash-commands" {
			t.Fatalf("expected --disable-slash-commands omitted on Claude when EnableSlashCommands=true: %v", claudeWithSlash)
		}
	}

	// 3. Mock SSE server that pauses on turn 1 so we can queue, edit, reorder, delete, and auto-drain!
	var mu sync.Mutex
	turnCount := 0
	holdTurn1 := make(chan struct{})
	turn1Entered := make(chan struct{})
	var receivedPrompts []string
	mockSSE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		lastUser := ""
		for _, m := range body.Messages {
			if m.Role == "user" {
				lastUser = m.Content
			}
		}
		mu.Lock()
		turnCount++
		cur := turnCount
		receivedPrompts = append(receivedPrompts, lastUser)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if cur == 1 {
			close(turn1Entered)
			select {
			case <-holdTurn1:
			case <-r.Context().Done():
				return
			}
		}
		payload, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{"delta": map[string]any{"content": fmt.Sprintf("完成第%d轮", cur)}}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer mockSSE.Close()

	cfg, _ := st.LoadSettings(ctx)
	cfg.CloudAIProtocol = "openai"
	cfg.CloudAIBaseURL = mockSSE.URL + "/v1"
	cfg.CloudAIAPIKey = "sk-queue-test"
	cfg.CloudAIModel = "gpt-4o-mini"
	_ = st.SaveSettings(ctx, cfg)

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	refs := sched.SearchChatRefs(ctx, "", 20)
	var sawHexTask, sawWtfpTask bool
	for _, rf := range refs {
		if rf.ID == "tsk_hex" {
			sawHexTask = true
			if strings.Contains(rf.Label, "6b214ee4") {
				t.Fatalf("raw 24-char Dida hex ID leaked into @ref label: %q", rf.Label)
			}
			if !strings.Contains(rf.Sub, "已搁置") || strings.Contains(rf.Sub, "shelved") {
				t.Fatalf("expected Chinese status in @ref sub, got %q", rf.Sub)
			}
		}
		if rf.ID == "tsk_wtfp" {
			sawWtfpTask = true
			if !strings.HasPrefix(rf.Label, "WTFP-1886 ") {
				t.Fatalf("expected WTFP-1886 preserved in @ref label, got %q", rf.Label)
			}
			if !strings.Contains(rf.Sub, "待验收") || strings.Contains(rf.Sub, "review") {
				t.Fatalf("expected Chinese status 待验收 in @ref sub, got %q", rf.Sub)
			}
		}
	}
	if !sawHexTask || !sawWtfpTask {
		t.Fatalf("expected both seeded tasks in SearchChatRefs, got %+v", refs)
	}

	// Start turn 1 (will block on holdTurn1)
	res1, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		Content:   "第一条问题",
		StationID: domain.StationCloudAI,
	})
	if err != nil {
		t.Fatalf("SendChatMessage turn 1: %v", err)
	}
	sess := res1["session"].(domain.ChatSession)
	select {
	case <-turn1Entered:
	case <-time.After(3 * time.Second):
		t.Fatalf("turn 1 never started")
	}

	// Enqueue 3 messages while turn 1 is running
	q1Res, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess.ID, Content: "排队A", QueueMode: "queue", StationID: domain.StationCloudAI,
	})
	if err != nil || q1Res["queued"] != true {
		t.Fatalf("expected q1 queued, got %+v err=%v", q1Res, err)
	}
	q1 := q1Res["queuedMessage"].(domain.ChatQueuedMessage)

	q2Res, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess.ID, Content: "排队B原稿", QueueMode: "queue", StationID: domain.StationCloudAI,
	})
	if err != nil || q2Res["queued"] != true {
		t.Fatalf("expected q2 queued, got %+v err=%v", q2Res, err)
	}
	q2 := q2Res["queuedMessage"].(domain.ChatQueuedMessage)

	q3Res, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess.ID, Content: "排队C待删", QueueMode: "queue", StationID: domain.StationCloudAI,
	})
	if err != nil || q3Res["queued"] != true {
		t.Fatalf("expected q3 queued, got %+v err=%v", q3Res, err)
	}
	q3 := q3Res["queuedMessage"].(domain.ChatQueuedMessage)

	// Edit q2, remove q3, reorder [q2, q1]
	if _, err := sched.UpdateChatQueuedMessage(ctx, sess.ID, q2.ID, "排队B已修改"); err != nil {
		t.Fatalf("UpdateChatQueuedMessage: %v", err)
	}
	if _, err := sched.RemoveChatQueuedMessage(ctx, sess.ID, q3.ID); err != nil {
		t.Fatalf("RemoveChatQueuedMessage: %v", err)
	}
	reorderedSess, err := sched.ReorderChatQueuedMessages(ctx, sess.ID, []string{q2.ID, q1.ID})
	if err != nil || len(reorderedSess.QueuedMessages) != 2 || reorderedSess.QueuedMessages[0].ID != q2.ID || reorderedSess.QueuedMessages[0].Content != "排队B已修改" {
		t.Fatalf("unexpected reordered queue: %+v err=%v", reorderedSess.QueuedMessages, err)
	}

	// Release turn 1 -> verify auto-drain processes q2 ("排队B已修改") then q1 ("排队A")!
	close(holdTurn1)
	deadline := time.Now().Add(6 * time.Second)
	var finalDet *domain.ChatSessionDetail
	for time.Now().Before(deadline) {
		finalDet, _ = sched.GetChatSession(ctx, sess.ID)
		if finalDet != nil && !finalDet.Running && len(finalDet.Session.QueuedMessages) == 0 && len(finalDet.Messages) == 6 {
			break
		}
		time.Sleep(35 * time.Millisecond)
	}
	if finalDet == nil || len(finalDet.Messages) != 6 || len(finalDet.Session.QueuedMessages) != 0 {
		t.Fatalf("expected 6 messages (3 turns) and empty queue after auto-drain, got msgs=%d queue=%d running=%v",
			len(finalDet.Messages), len(finalDet.Session.QueuedMessages), finalDet.Running)
	}
	if finalDet.Messages[2].Content != "排队B已修改" || finalDet.Messages[4].Content != "排队A" {
		t.Fatalf("unexpected auto-drain order: msg2=%q msg4=%q", finalDet.Messages[2].Content, finalDet.Messages[4].Content)
	}

	// Verify SendChatQueuedMessageNow dispatches a queued item immediately
	_, err = sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess.ID, Content: "插队立即发", QueueMode: "now", StationID: domain.StationCloudAI,
	})
	if err != nil {
		t.Fatalf("SendChatMessage now: %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		finalDet, _ = sched.GetChatSession(ctx, sess.ID)
		if finalDet != nil && !finalDet.Running && len(finalDet.Messages) == 8 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if finalDet == nil || len(finalDet.Messages) != 8 {
		t.Fatalf("expected 8 messages after immediate send, got %d", len(finalDet.Messages))
	}
}
