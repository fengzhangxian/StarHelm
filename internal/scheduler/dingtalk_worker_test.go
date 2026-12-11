package scheduler

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestDingTalkWorkerPriorityDebounceAndStop(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	w := sched.dtWorker

	// 1. Higher-priority event ("at-me") stays first AND distinct lower-priority ("group") event is NOT dropped!
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.enqueuePending(ctx, "cid-1", "at-me", sources.DingTalkEventMeta{CID: "cid-1", MsgID: "m1", Text: "@我 请处理"}, 5*time.Second)
	w.enqueuePending(ctx, "cid-1", "group", sources.DingTalkEventMeta{CID: "cid-1", MsgID: "m2", Text: "补充截图"}, 10*time.Second)

	w.batchMu.Lock()
	evs := w.pending["cid-1"]
	w.batchMu.Unlock()
	if len(evs) != 2 || evs[0].kind != "at-me" || evs[0].meta.MsgID != "m1" || evs[1].meta.MsgID != "m2" {
		t.Fatalf("expected at-me first AND distinct m2 preserved without loss, got %+v", evs)
	}

	// 2. Higher-priority event arriving later moves to front and pulls batchFireAt forward (without dropping d1)
	w.clearBatchTimer()
	w.enqueuePending(ctx, "cid-2", "direct", sources.DingTalkEventMeta{CID: "cid-2", MsgID: "d1", Text: "看下日志"}, 30*time.Second)
	w.batchMu.Lock()
	firstFire := w.batchFireAt
	w.batchMu.Unlock()

	w.enqueuePending(ctx, "cid-2", "at-me", sources.DingTalkEventMeta{CID: "cid-2", MsgID: "a1", Text: "@我 紧急"}, 5*time.Second)
	w.batchMu.Lock()
	ev2 := w.pending["cid-2"]
	secondFire := w.batchFireAt
	w.batchMu.Unlock()
	if len(ev2) != 2 || ev2[0].kind != "at-me" || ev2[0].meta.MsgID != "a1" || ev2[1].meta.MsgID != "d1" {
		t.Fatalf("expected at-me promoted to front while preserving d1, got %+v", ev2)
	}
	if !secondFire.Before(firstFire) {
		t.Fatalf("expected timer fire time to be pulled forward: first=%v second=%v", firstFire, secondFire)
	}

	// 2b. Same MsgID arriving on multiple streams upgrades priority in-place without duplication
	w.enqueuePending(ctx, "cid-2", "group", sources.DingTalkEventMeta{CID: "cid-2", MsgID: "d1", Text: "看下日志"}, 30*time.Second)
	w.enqueuePending(ctx, "cid-2", "at-me", sources.DingTalkEventMeta{CID: "cid-2", MsgID: "d1", Text: "看下日志"}, 5*time.Second)
	w.batchMu.Lock()
	ev2After := w.pending["cid-2"]
	w.batchMu.Unlock()
	if len(ev2After) != 2 {
		t.Fatalf("expected same MsgID to deduplicate in-place, got len=%d (%+v)", len(ev2After), ev2After)
	}

	// 3. Stop() cancels timer and drains pending cleanly
	w.Stop()
	w.batchMu.Lock()
	remPending := len(w.pending)
	remTimer := w.batchTimer
	w.batchMu.Unlock()
	if remPending != 0 || remTimer != nil {
		t.Fatalf("expected Stop() to clear pending and timer, got pending=%d timer=%v", remPending, remTimer)
	}

	// 4. dedupMark priority escalation + bounded FIFO eviction (retains recent IDs)
	if w.dedupMark("msg-p", "group") {
		t.Fatalf("first group msg should not be deduped")
	}
	if !w.dedupMark("msg-p", "group") {
		t.Fatalf("duplicate group msg should be deduped")
	}
	if w.dedupMark("msg-p", "at-me") {
		t.Fatalf("higher-priority at-me on same msgID should pass through")
	}
	if !w.dedupMark("msg-p", "direct") {
		t.Fatalf("lower-priority direct after at-me should be deduped")
	}
	for i := 0; i < 1050; i++ {
		w.dedupMark(fmt.Sprintf("fifo-%d", i), "group")
	}
	if !w.dedupMark("fifo-1049", "group") {
		t.Fatalf("most recent msgID must be retained after FIFO eviction")
	}
	if w.dedupMark("fifo-0", "group") {
		t.Fatalf("oldest msgID should have been evicted")
	}
}

func TestCloseTaskAndEditTaskAbortZombieAgents(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	claudeMock := &mockRunner{id: domain.StationClaude}
	reg.Register(claudeMock)
	notif := &mockNotifier{}
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, notif, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true, SupportsDetach: true}}
	sched.mu.Unlock()

	_ = st.SaveTask(ctx, domain.Task{
		ID: "t-close", Source: domain.SourceLocal, ExternalID: "e-close",
		Title: "运行中手动关闭测试", Status: domain.StatusInbox,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t-edit", Source: domain.SourceLocal, ExternalID: "e-edit",
		Title: "运行中编辑关闭测试", Status: domain.StatusInbox,
	})

	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{"t-close"}, StationID: domain.StationClaude, IsCodeTask: false,
	}); err != nil {
		t.Fatalf("Dispatch t-close: %v", err)
	}
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{"t-edit"}, StationID: domain.StationClaude, IsCodeTask: false,
	}); err != nil {
		t.Fatalf("Dispatch t-edit: %v", err)
	}

	msClose := claudeMock.sessions["t-close"]
	msEdit := claudeMock.sessions["t-edit"]
	if msClose == nil || msEdit == nil {
		t.Fatalf("expected active mock sessions")
	}

	// 1. CloseTask must abort the active session and keep StatusDone even if late EventCompleted/EventFailed arrives
	if err := sched.CloseTask(ctx, "t-close", "人工已确认完成", false); err != nil {
		t.Fatalf("CloseTask: %v", err)
	}
	msClose.mu.Lock()
	abortedClose := msClose.aborted
	msClose.mu.Unlock()
	if !abortedClose {
		t.Fatalf("expected CloseTask to abort active agent session")
	}

	msClose.emit(agents.AgentEvent{Kind: agents.EventCompleted, Summary: "迟到的完成事件"})
	msClose.emit(agents.AgentEvent{Kind: agents.EventFailed, Error: "迟到的失败事件"})

	afterClose, _ := st.GetTask(ctx, "t-close")
	if afterClose == nil || afterClose.Status != domain.StatusDone {
		t.Fatalf("late agent events must NOT revert StatusDone, got %+v", afterClose)
	}

	// 2. EditTask setting local task to done must also abort active session
	if _, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID: "t-edit", Title: "运行中编辑关闭测试", StatusID: "done", StatusName: "已完成",
	}); err != nil {
		t.Fatalf("EditTask: %v", err)
	}
	msEdit.mu.Lock()
	abortedEdit := msEdit.aborted
	msEdit.mu.Unlock()
	if !abortedEdit {
		t.Fatalf("expected EditTask(done) to abort active agent session")
	}
}

func TestPreserveDingTalkMediaAndLinksAndLocalCommentsMerge(t *testing.T) {
	// 1. Progress note must retain embedded mediaId, plain fileId, and actionable URLs (skipping decorative 96x96 icons)
	raw := "[图片消息](mediaId=@lQLPJxLGhyjq)这四个需要完成\n[文件] design.html fileId: fidABC123\nhttps://www.figma.com/design/abc/test\n![icon](https://img.alicdn.com/imgextra/i1/icon-96-96.png)"
	out := preserveDingTalkMediaAndLinks("【进展】Protea 确认图片中的四项优化需要完成", raw)
	if !strings.Contains(out, "[图片消息](mediaId=@lQLPJxLGhyjq)") {
		t.Fatalf("expected mediaId preserved in progress note, got %q", out)
	}
	if !strings.Contains(out, "[design.html](fileId=fidABC123)") {
		t.Fatalf("expected fileId preserved in progress note, got %q", out)
	}
	if !strings.Contains(out, "https://www.figma.com/design/abc/test") {
		t.Fatalf("expected figma URL preserved in progress note, got %q", out)
	}
	if strings.Contains(out, "-96-96.png") {
		t.Fatalf("expected decorative 96x96 alicdn icon to be skipped, got %q", out)
	}

	// 2. Merging empty remote Dida comments with existing local dt_p_* comments must preserve local comments
	existing := []domain.TaskComment{
		{ID: "dt_p_1", Author: "Protea", Content: "【进展】第一条进展"},
		{ID: "dt_c_2", Author: "我", Content: "【完成】已闭环"},
		{ID: "remote_deleted", Author: "我", Content: "已在滴答删除的远端评论"},
	}
	merged := mergeTaskCommentsPreservingLocal(nil, existing)
	if len(merged) != 2 || merged[0].ID != "dt_p_1" || merged[1].ID != "dt_c_2" {
		t.Fatalf("expected only local dt_p_*/dt_c_* preserved, got %+v", merged)
	}
	// Deduplicate if remote already contains identical content (and preserve real DingTalk speaker over generic "我")
	mergedDedup := mergeTaskCommentsPreservingLocal([]domain.TaskComment{
		{ID: "dida_9", Author: "我", IsMine: true, Content: "【进展】第一条进展"},
		{ID: "dida_10", Author: "我", IsMine: true, Content: "【进展】第一条进展\r\n"},
	}, existing)
	if len(mergedDedup) != 2 {
		t.Fatalf("expected content dedup for both remote-vs-remote and remote-vs-local, got %+v", mergedDedup)
	}
	if mergedDedup[0].ID != "dida_9" || mergedDedup[0].Author != "Protea" || mergedDedup[0].IsMine {
		t.Fatalf("expected real DingTalk speaker Protea preserved on mirrored Dida comment, got %+v", mergedDedup[0])
	}
	if !hasDuplicateCommentContent(existing, "  【进展】第一条进展 \r\n") {
		t.Fatalf("expected hasDuplicateCommentContent to match normalized progress text")
	}
	if hasDuplicateCommentContent(existing, "【进展】全新的一条进展") {
		t.Fatalf("expected hasDuplicateCommentContent to return false for distinct text")
	}

	// 3. resolveValidTargetTask must NOT guess existing[0] when multiple open tasks exist in the same group
	multi := []domain.Task{{ID: "t1"}, {ID: "t2"}}
	if _, ok := resolveValidTargetTask("", multi); ok {
		t.Fatalf("expected empty targetTaskID with 2 open tasks to be rejected")
	}
	if _, ok := resolveValidTargetTask("hallucinated_id", multi); ok {
		t.Fatalf("expected unknown targetTaskID to be rejected")
	}
	if id, ok := resolveValidTargetTask("t2", multi); !ok || id != "t2" {
		t.Fatalf("expected valid targetTaskID t2, got %q ok=%v", id, ok)
	}
	if id, ok := resolveValidTargetTask("", []domain.Task{{ID: "only1"}}); !ok || id != "only1" {
		t.Fatalf("expected single-task fallback only1, got %q ok=%v", id, ok)
	}

	// 4. hasExactAnchorMsgID must not false-positive on substring inside another ID
	if hasExactAnchorMsgID("dingtalk:cid1:msg123456", "msg123") {
		t.Fatalf("expected prefix msg123 NOT to match msg123456")
	}
	if !hasExactAnchorMsgID("dingtalk:cid1:msg123\n", "msg123") {
		t.Fatalf("expected exact anchor msg123 to match")
	}
}

func TestDingTalkHealthBlockersAndSourceSync(t *testing.T) {
	cfg := domain.DefaultSettings()
	baseSrcs := []domain.SourceStatus{{ID: "dingtalk_t3", Name: "钉钉消息直收", Ready: true}}
	readyStations := []domain.StationProbe{{ID: domain.StationClaude, Ready: true}}

	// 1. Clean PC without dws installed: unconfigured (no fake green, no noisy error)
	issues := evaluateDingTalkHealthIssues(cfg, domain.DWSStatus{}, &domain.DingTalkRuntimeStatus{Mode: "native_dws"}, readyStations)
	synced := syncDingTalkSourceStatus(baseSrcs, cfg, domain.DWSStatus{}, &domain.DingTalkRuntimeStatus{Mode: "native_dws"}, issues)
	if synced[0].Ready || !synced[0].Unconfigured {
		t.Fatalf("expected clean PC to be unconfigured & not ready, got %+v", synced[0])
	}

	// 2. dws installed but NOT logged in: MUST report dws_auth error and clear fake green dot
	unauth := domain.DWSStatus{Path: "/usr/local/bin/dws", NeedsAuth: true}
	issues = evaluateDingTalkHealthIssues(cfg, unauth, &domain.DingTalkRuntimeStatus{Mode: "native_dws"}, readyStations)
	synced = syncDingTalkSourceStatus(baseSrcs, cfg, unauth, &domain.DingTalkRuntimeStatus{Mode: "native_dws"}, issues)
	if synced[0].Ready || synced[0].Unconfigured {
		t.Fatalf("expected unauth dws to mark source NOT ready (error), got %+v", synced[0])
	}
	if len(issues) == 0 || issues[0].Code != "dws_auth" || issues[0].ActionFocus != "btnLoginDWS" {
		t.Fatalf("expected dws_auth blocker pointing to btnLoginDWS, got %+v", issues)
	}

	// 3. dws ready, but NO AI engine at all: MUST report no_ai_engine error
	readyNoName := domain.DWSStatus{Path: "/usr/local/bin/dws", Ready: true, Authenticated: true}
	issues = evaluateDingTalkHealthIssues(cfg, readyNoName, &domain.DingTalkRuntimeStatus{Mode: "native_dws"}, nil)
	foundNoAI := false
	foundNoAlias := false
	for _, iss := range issues {
		if iss.Code == "no_ai_engine" && iss.Severity == "error" {
			foundNoAI = true
		}
		if iss.Code == "missing_self_alias" && iss.Severity == "warn" && iss.ActionFocus == "setDtSelfAliases" {
			foundNoAlias = true
		}
	}
	if !foundNoAI || !foundNoAlias {
		t.Fatalf("expected both no_ai_engine and missing_self_alias, got %+v", issues)
	}

	// 4. dws ready WITH auto-detected UserName + valid AI engine: ZERO issues, healthy out of the box!
	readyWithUser := domain.DWSStatus{Path: "/usr/local/bin/dws", Ready: true, Authenticated: true, UserName: "冯彰显"}
	issues = evaluateDingTalkHealthIssues(cfg, readyWithUser, &domain.DingTalkRuntimeStatus{Mode: "native_dws", Running: true}, readyStations)
	synced = syncDingTalkSourceStatus(baseSrcs, cfg, readyWithUser, &domain.DingTalkRuntimeStatus{Mode: "native_dws", Running: true}, issues)
	if len(issues) != 0 || !synced[0].Ready {
		t.Fatalf("expected healthy DingTalk with auto UserName, got issues=%+v src=%+v", issues, synced[0])
	}
}

func TestDingTalkWorkerDebouncesTransientPollErrors(t *testing.T) {
	w := &dingTalkWorker{}
	// 1-2 transient high-CPU timeouts during background poll must NOT alarm the UI!
	w.recordRuntimeError("dws chat +recent-conversations 失败: exit status 1", false)
	if w.lastError != "" {
		t.Fatalf("1st transient failure must be debounced, got lastError=%q", w.lastError)
	}
	w.recordRuntimeError("dws chat +recent-conversations 超时（本机高负载或网络波动，稍后将自动重试）", false)
	if w.lastError != "" {
		t.Fatalf("2nd transient failure must still be debounced, got lastError=%q", w.lastError)
	}
	// A healthy poll clears the streak cleanly
	w.clearRuntimeError()
	w.recordRuntimeError("dws chat +recent-conversations 失败: exit status 1", false)
	if w.lastError != "" {
		t.Fatalf("streak should reset after clearRuntimeError, got lastError=%q", w.lastError)
	}
	// 3 consecutive transient failures DO surface the error
	w.recordRuntimeError("dws chat +recent-conversations 失败: exit status 1", false)
	w.recordRuntimeError("dws chat +recent-conversations 失败: exit status 1", false)
	if w.lastError == "" {
		t.Fatalf("expected 3 consecutive transient failures to surface lastError")
	}
	// Real auth error or manual sync error surfaces immediately on 1st failure
	w.clearRuntimeError()
	w.recordRuntimeError("dws chat +recent-conversations 失败: 401 unauthorized token expired", false)
	if w.lastError == "" {
		t.Fatalf("expected auth error to surface immediately without debounce")
	}
	w.clearRuntimeError()
	w.recordRuntimeError("dws chat +recent-conversations 失败: exit status 1", true)
	if w.lastError == "" {
		t.Fatalf("expected manual sync error to surface immediately")
	}
}

func TestDingTalkWorkerBusRaceAndAutoClearError(t *testing.T) {
	raceErr := `dws group 监听中断: Error: consume: discover bus: busctl: discover deadline exceeded; last dial error: transport: DialPipe \\.\pipe\dws-event-open-personal-stream-3f5fa926137ded2b: open ... (spawn error: busctl: bus child reported startup failure: exit status 5)`
	if !isTransientDWSBusRace(raceErr) {
		t.Fatalf("expected Windows busctl/DialPipe exit status 5 to be recognized as transient bus race")
	}
	if isTransientDWSBusRace("401 unauthorized token expired") {
		t.Fatalf("expected auth error NOT to be classified as transient bus race")
	}

	w := &dingTalkWorker{lastError: raceErr}
	w.clearStreamErrorIfHealthy("at-me")
	if w.lastError != "" {
		t.Fatalf("expected healthy listener to clear transient bus race error, got %q", w.lastError)
	}

	w.lastError = "dws group 监听异常退出: exit status 2"
	w.clearStreamErrorIfHealthy("direct")
	if w.lastError == "" {
		t.Fatalf("expected unrelated direct stream NOT to clear non-bus-race group error")
	}
	w.clearStreamErrorIfHealthy("group")
	if w.lastError != "" {
		t.Fatalf("expected matching group stream staying healthy to clear its own stale error, got %q", w.lastError)
	}
}
