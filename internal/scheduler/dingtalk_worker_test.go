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
	if _, ok := resolveValidTargetTask("", []domain.Task{{ID: "only1"}}); ok {
		t.Fatalf("expected empty targetTaskID to be rejected even with 1 open task (prevents blind hijack)")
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

func TestDingTalkPriorityPersistedDedupAndImageProgressDedup(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	w := sched.dtWorker

	// 1. Persisted group skip (prio 0) must NOT permanently block a subsequent at-me (prio 3) for the same msgID!
	w.persistProcessedMsgIDs(ctx, "group", "msg-prio-1")
	if !w.alreadyProcessedForKind(ctx, "cid1", "msg-prio-1", "group") {
		t.Fatalf("expected group msg-prio-1 to be marked processed for group")
	}
	if w.alreadyProcessedForKind(ctx, "cid1", "msg-prio-1", "at-me") {
		t.Fatalf("expected lower-priority group skip NOT to block higher-priority at-me")
	}
	w.persistProcessedMsgIDs(ctx, "at-me", "msg-prio-1")
	if !w.alreadyProcessedForKind(ctx, "cid1", "msg-prio-1", "at-me") {
		t.Fatalf("expected at-me msg-prio-1 to be marked processed after at-me commit")
	}

	// 2. preserveDingTalkMediaAndLinksExcluding must NOT re-append an image already present under its alternate $iw/@lQ mediaId!
	iwID := "$iwEcAqNwbmcDAQTRArMF0QKXBrBnUdBmWOi8HQrq9hclA6MAB9IJ4zahCAAJomltCgAL0gAAhC8"
	lqID := "@lQLPJxr6jRfUeFHNApfNArOwZ1HQZljovB0K6vYXJQOjAA"
	existingKeys := map[string]bool{
		sources.CanonicalDingTalkMediaKey(lqID): true,
	}
	gotNote := preserveDingTalkMediaAndLinksExcluding(
		"【进展】已补充截图",
		fmt.Sprintf("看下截图 [图片消息](mediaId=%s) [图片消息](mediaId=%s)", iwID, lqID),
		existingKeys,
	)
	if strings.Contains(gotNote, "mediaId=") {
		t.Fatalf("expected already-attached image (via alternate $iw/@lQ key) NOT to be re-appended, got: %s", gotNote)
	}

	// 3. When image is NEW, dual $iw + @lQ tokens in rawText must collapse to ONE single image token in progress note!
	gotNew := preserveDingTalkMediaAndLinksExcluding(
		"【进展】新截图",
		fmt.Sprintf("[图片消息](mediaId=%s) [图片消息](mediaId=%s)", iwID, lqID),
		nil,
	)
	if cnt := strings.Count(gotNew, "mediaId="); cnt != 1 {
		t.Fatalf("expected dual $iw/@lQ tokens for same photo to collapse to 1, got %d: %s", cnt, gotNew)
	}

	// 4. isDuplicateProgressUpdate blocks duplicate SourceMsgID and Dida truncated mirror copies!
	longNote := "【进展】" + strings.Repeat("排查数据库内存问题并验证扩容配置恢复情况，", 5)
	truncMirror := string([]rune(longNote)[:70]) + "..."
	cmts := []domain.TaskComment{{ID: "dt_p_1", Content: longNote, SourceMsgID: "msg-dup-9"}}
	if !isDuplicateProgressUpdate(cmts, "【进展】不同措辞但同一消息", "msg-dup-9", nil, nil) {
		t.Fatalf("expected duplicate SourceMsgID to be rejected")
	}
	if !hasDuplicateCommentContent(cmts, truncMirror) {
		t.Fatalf("expected truncated Dida mirror comment to match full local comment")
	}
	merged := mergeTaskCommentsPreservingLocal(
		[]domain.TaskComment{{ID: "dida_99", Author: "我", Content: truncMirror}},
		[]domain.TaskComment{{ID: "dt_p_1", Author: "杨伦凯", Content: longNote, SourceMsgID: "msg-dup-9"}},
	)
	if len(merged) != 1 || merged[0].Author != "杨伦凯" || merged[0].Content != longNote {
		t.Fatalf("expected truncated remote comment to merge into 1 preserving real speaker & full text, got: %+v", merged)
	}

	// 5. coalesceDingTalkBurstEvents preserves chronological order and refuses to merge >60s apart or distinct quotes!
	burst := []dingTalkQueuedEvent{
		{kind: "at-me", prio: 3, meta: sources.DingTalkEventMeta{CID: "c1", Sender: "Owen", MsgID: "m2", CreatedAt: "2026-12-13 22:00:20", Text: "第二句"}},
		{kind: "group", prio: 0, meta: sources.DingTalkEventMeta{CID: "c1", Sender: "Owen", MsgID: "m1", CreatedAt: "2026-12-13 22:00:05", Text: "第一句"}},
		{kind: "direct", prio: 2, meta: sources.DingTalkEventMeta{CID: "c1", Sender: "Owen", MsgID: "m3", CreatedAt: "2026-12-13 22:02:30", Text: "两分钟后的新话题"}},
	}
	res := coalesceDingTalkBurstEvents(burst)
	if len(res) != 2 {
		t.Fatalf("expected 2 groups (first two merged within 60s, third >60s separate), got %d: %+v", len(res), res)
	}
	if !strings.HasPrefix(res[0].meta.Text, "第一句\n第二句") {
		t.Fatalf("expected chronological text order '第一句\\n第二句', got %q", res[0].meta.Text)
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

func TestDingTalkPass2GuardsCatchupAndDedup(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	w := newDingTalkWorker(&Scheduler{store: st})

	// 1. computeFallbackSinceForKey respects DingTalkCatchupEnabled + DingTalkCatchupMaxHours (custom hours/days)
	now := time.Now().UTC().Truncate(time.Second)
	w.bootAt = now.Add(-5 * time.Minute)
	fiveDaysAgo := now.Add(-120 * time.Hour)
	_ = st.SetKV(ctx, dtFallbackCursorAtMeKVKey, fiveDaysAgo.Format(time.RFC3339))

	cfg, _ := st.LoadSettings(ctx)
	if !cfg.DingTalkCatchupEnabled || cfg.DingTalkCatchupMaxHours != 24 || cfg.DingTalkCatchupUnit != "hour" {
		t.Fatalf("expected default catchup (enabled=true, 24 hour), got (%v, %d, %q)", cfg.DingTalkCatchupEnabled, cfg.DingTalkCatchupMaxHours, cfg.DingTalkCatchupUnit)
	}
	since24 := w.computeFallbackSinceForKey(ctx, dtFallbackCursorAtMeKVKey, now, false)
	if diff := now.Sub(since24); diff < 23*time.Hour || diff > 25*time.Hour {
		t.Fatalf("expected 5-day offline cursor to cap at ~24h, got %v", diff)
	}

	// Custom 3 days (72h)
	cfg.DingTalkCatchupMaxHours = 72
	cfg.DingTalkCatchupUnit = "day"
	_ = st.SaveSettings(ctx, cfg)
	since72 := w.computeFallbackSinceForKey(ctx, dtFallbackCursorAtMeKVKey, now, false)
	if diff := now.Sub(since72); diff < 71*time.Hour || diff > 73*time.Hour {
		t.Fatalf("expected 3-day custom catchup to cap at ~72h, got %v", diff)
	}

	// Disabled offline catch-up: never pull messages from before app launch (w.bootAt)
	cfg.DingTalkCatchupEnabled = false
	_ = st.SaveSettings(ctx, cfg)
	sinceOff := w.computeFallbackSinceForKey(ctx, dtFallbackCursorAtMeKVKey, now, false)
	if diff := now.Sub(sinceOff); diff > 10*time.Minute {
		t.Fatalf("expected disabled offline catch-up to stop at app boot time (~6m), got %v", diff)
	}

	// 2. enqueuePending eviction must NEVER drop hoisted @me at list[0] and must clean evicted inFlightMsg!
	w.enqueuePending(ctx, "cidEvict", "at-me", sources.DingTalkEventMeta{CID: "cidEvict", MsgID: "msg-atme-0", Text: "@我 紧急"}, 30*time.Second)
	for i := 1; i <= 25; i++ {
		w.enqueuePending(ctx, "cidEvict", "group", sources.DingTalkEventMeta{CID: "cidEvict", MsgID: fmt.Sprintf("msg-grp-%d", i), Text: "普通消息"}, 30*time.Second)
	}
	w.batchMu.Lock()
	qList := append([]dingTalkQueuedEvent(nil), w.pending["cidEvict"]...)
	w.batchMu.Unlock()
	w.clearBatchTimer()
	if len(qList) != 20 || qList[0].meta.MsgID != "msg-atme-0" {
		t.Fatalf("expected hoisted @me msg-atme-0 to survive cap-20 eviction at index 0, got len=%d first=%+v", len(qList), qList[0])
	}
	if w.isInFlight("msg-grp-1") {
		t.Fatalf("expected evicted msg-grp-1 to be removed from inFlightMsg")
	}

	// 3. sliceContextUpToEvent excludes strictly future messages from fallback batch context!
	batchMsgs := []sources.DingTalkEventMeta{
		{MsgID: "m1", CreatedAt: "2026-12-13 10:00:00", Text: "第一条"},
		{MsgID: "m2", CreatedAt: "2026-12-13 10:01:00", Text: "第二条"},
		{MsgID: "m3", CreatedAt: "2026-12-13 10:05:00", Text: "未来消息"},
	}
	sliced := sliceContextUpToEvent(batchMsgs, batchMsgs[1])
	if len(sliced) != 2 {
		t.Fatalf("expected sliceContextUpToEvent to drop future m3, got %d: %+v", len(sliced), sliced)
	}

	// 4. preserveDingTalkMediaAndLinksExcluding strips LLM-copied duplicate image from `note` itself!
	iwID := "$iwEcAqNwbmcDAQTRArMF0QKXBrBnUdBmWOi8HQrq9hclA6MAB9IJ4zahCAAJomltCgAL0gAAhC8"
	lqID := "@lQLPJxr6jRfUeFHNApfNArOwZ1HQZljovB0K6vYXJQOjAA"
	existingKeys := map[string]bool{sources.CanonicalDingTalkMediaKey(lqID): true}
	noteWithCopiedImg := "【进展】已排查 [图片消息](mediaId=" + iwID + ")"
	stripped := preserveDingTalkMediaAndLinksExcluding(noteWithCopiedImg, "看下图 [图片消息](mediaId="+iwID+")", existingKeys)
	if strings.Contains(stripped, "mediaId=") {
		t.Fatalf("expected LLM-copied already-existing image token in note to be stripped, got %q", stripped)
	}

	// 5. isDuplicateProgressUpdateAt blocks recent (<=15m) near-duplicate LLM rephrases without new media/URL,
	//    while allowing genuinely new progress updates or updates >15m later!
	t0 := time.Date(2026, 12, 13, 14, 0, 0, 0, time.Local)
	existingCmts := []domain.TaskComment{{
		ID:          "dt_p_1",
		Content:     "【进展】测试环境 OONA 数据迁移脚本排查中，已确认部分表字段不一致",
		CreatedAtMs: t0.UnixMilli(),
	}}
	if !isDuplicateProgressUpdateAt(existingCmts, "【进展】OONA 测试环境数据迁移排查中，字段不一致问题正在定位", "msg-rephrase", nil, nil, t0.Add(3*time.Minute)) {
		t.Fatalf("expected near-duplicate rephrase within 3 minutes to be suppressed")
	}
	if isDuplicateProgressUpdateAt(existingCmts, "【进展】刚修复完成并推送测试环境验证通过", "msg-newstep", nil, nil, t0.Add(3*time.Minute)) {
		t.Fatalf("expected distinct progress update within 3 minutes NOT to be suppressed")
	}
	if isDuplicateProgressUpdateAt(existingCmts, "【进展】OONA 测试环境数据迁移排查中，字段不一致问题正在定位", "msg-later", nil, nil, t0.Add(30*time.Minute)) {
		t.Fatalf("expected update 30 minutes later NOT to be suppressed by 15m semantic window")
	}
}

func TestDingTalkDMSlidingDebounceMediaWindowAndImageCandidates(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	w := sched.dtWorker
	defer w.Stop()

	// 1. Debounce delay gives DM screenshot/file messages a 20s quiet window, keeps 8s for plain text & 3s for @me.
	cfg := domain.AppSettings{DingTalkMsgDebounceSec: 8, DingTalkAtMeDebounceSec: 3}
	if d := computeDingTalkDebounceDelay("direct", sources.DingTalkEventMeta{IsFileOrMedia: true}, cfg); d != 20*time.Second {
		t.Fatalf("expected 20s DM media debounce, got %v", d)
	}
	if d := computeDingTalkDebounceDelay("direct", sources.DingTalkEventMeta{Text: "活动界面走随机本地下发"}, cfg); d != 8*time.Second {
		t.Fatalf("expected 8s plain DM debounce, got %v", d)
	}
	if d := computeDingTalkDebounceDelay("at-me", sources.DingTalkEventMeta{IsFileOrMedia: true}, cfg); d != 3*time.Second {
		t.Fatalf("expected 3s @me debounce, got %v", d)
	}
	if d := computeDingTalkDebounceDelay("direct", sources.DingTalkEventMeta{IsFileOrMedia: true}, domain.AppSettings{DingTalkMsgDebounceSec: 0}); d != 0 {
		t.Fatalf("expected explicit 0s debounce to stay 0, got %v", d)
	}

	// 2. Sliding debounce extends timer on a 2nd DM bubble and clamps at dmSlidingBurstMaxWait (45s).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.enqueuePending(ctx, "cid-dm", "direct", sources.DingTalkEventMeta{CID: "cid-dm", MsgID: "dm1", Sender: "Owen", Text: "[图片消息](mediaId=@lQLP1)"}, 15*time.Second)
	w.batchMu.Lock()
	fire1 := w.cidFireAt["cid-dm"]
	w.batchMu.Unlock()

	time.Sleep(15 * time.Millisecond)
	w.enqueuePending(ctx, "cid-dm", "direct", sources.DingTalkEventMeta{CID: "cid-dm", MsgID: "dm2", Sender: "Owen", Text: "活动界面走随机本地下发"}, 20*time.Second)
	w.batchMu.Lock()
	fire2 := w.cidFireAt["cid-dm"]
	firstAt := w.cidFirstAt["cid-dm"]
	w.batchMu.Unlock()
	if !fire2.After(fire1) {
		t.Fatalf("expected sliding DM debounce to push fire time forward: fire1=%v fire2=%v", fire1, fire2)
	}

	w.enqueuePending(ctx, "cid-dm", "direct", sources.DingTalkEventMeta{CID: "cid-dm", MsgID: "dm3", Sender: "Owen", Text: "补充说明"}, 90*time.Second)
	w.batchMu.Lock()
	fire3 := w.cidFireAt["cid-dm"]
	w.batchMu.Unlock()
	if fire3.After(firstAt.Add(dmSlidingBurstMaxWait + 50*time.Millisecond)) {
		t.Fatalf("expected sliding DM debounce capped at %v from first arrival, got delta=%v", dmSlidingBurstMaxWait, fire3.Sub(firstAt))
	}
	w.clearBatchTimer()

	// 3. Burst coalescing merges 67s-apart DM bubbles from same sender, while keeping >60s group messages separate.
	dmMerged := coalesceDingTalkBurstEvents([]dingTalkQueuedEvent{
		{kind: "direct", prio: 2, meta: sources.DingTalkEventMeta{CID: "cid-dm", MsgID: "m1", Sender: "Owen", CreatedAt: "2026-12-16 17:05:19", Text: "活动界面走随机本地下发"}},
		{kind: "direct", prio: 2, meta: sources.DingTalkEventMeta{CID: "cid-dm", MsgID: "m2", Sender: "Owen", CreatedAt: "2026-12-16 17:06:26", Text: "直接本地下发就好了"}},
	})
	if len(dmMerged) != 1 || !strings.Contains(dmMerged[0].meta.Text, "活动界面走随机本地下发") || !strings.Contains(dmMerged[0].meta.Text, "直接本地下发就好了") {
		t.Fatalf("expected 67s-apart DM bubbles to coalesce into 1 event, got %+v", dmMerged)
	}
	grpSplit := coalesceDingTalkBurstEvents([]dingTalkQueuedEvent{
		{kind: "group", prio: 1, meta: sources.DingTalkEventMeta{CID: "cid-g", MsgID: "g1", Sender: "Owen", CreatedAt: "2026-12-16 17:05:19", Text: "第一段"}},
		{kind: "group", prio: 1, meta: sources.DingTalkEventMeta{CID: "cid-g", MsgID: "g2", Sender: "Owen", CreatedAt: "2026-12-16 17:06:26", Text: "第二段"}},
	})
	if len(grpSplit) != 2 {
		t.Fatalf("expected 67s-apart group bubbles to stay separate (>60s), got %d", len(grpSplit))
	}

	// 4. collectTriageImageCandidates picks up to 2 recent (<=3m) same-sender screenshots, skipping video/stale/other-sender.
	trig := sources.DingTalkEventMeta{
		CID:       "cid-owen",
		MsgID:     "m3",
		Sender:    "Owen",
		SenderID:  "uid-owen",
		CreatedAt: "2026-12-16 17:05:19",
		Text:      "活动界面走随机本地下发",
	}
	ctxMsgs := []sources.DingTalkEventMeta{
		{CID: "cid-owen", MsgID: "m-old", Sender: "Owen", SenderID: "uid-owen", CreatedAt: "2026-12-16 16:50:00", Text: "[图片消息](mediaId=@lQLPOldImage1234567890)"},
		{CID: "cid-owen", MsgID: "m-other", Sender: "Other", SenderID: "uid-other", CreatedAt: "2026-12-16 17:04:10", Text: "[图片消息](mediaId=@lQLPOtherImg1234567890)"},
		{CID: "cid-owen", MsgID: "m-vid", Sender: "Owen", SenderID: "uid-owen", CreatedAt: "2026-12-16 17:04:20", Text: "[视频消息](mediaId=@lQbPVideo1234567890)"},
		{CID: "cid-owen", MsgID: "m1", Sender: "Owen", SenderID: "uid-owen", CreatedAt: "2026-12-16 17:04:25", Text: "[图片消息](mediaId=@lQLPJv_pHF80jm3NAofNBlqwiWqRu04QoyQK8SRhTKJBAA)冯工，这个需求跟碧琳确认了一下"},
		{CID: "cid-owen", MsgID: "m2", Sender: "Owen", SenderID: "uid-owen", CreatedAt: "2026-12-16 17:04:37", Text: "[图片消息](mediaId=@lQLPKd_kCI9kZu3NA7_NC6SwGhuvDh_s7KQK8SRs_jw-AA)"},
	}
	cands := collectTriageImageCandidates(trig, ctxMsgs, 2)
	if len(cands) != 2 {
		t.Fatalf("expected 2 recent same-sender image candidates, got %d: %+v", len(cands), cands)
	}
	if cands[0].MsgID != "m2" || cands[1].MsgID != "m1" {
		t.Fatalf("expected newest-first image candidates [m2, m1], got [%s, %s]", cands[0].MsgID, cands[1].MsgID)
	}
}
