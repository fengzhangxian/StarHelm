package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

// Syncer runs independent per-source synchronizers and enforces all §4.2 dedup, update, and completion rules.
type Syncer struct {
	store    *store.Store
	adapters []SourceAdapter

	mu       sync.RWMutex
	statuses map[string]domain.SourceStatus
}

func NewSyncer(st *store.Store, adapters ...SourceAdapter) *Syncer {
	if len(adapters) == 0 {
		adapters = []SourceAdapter{&DidaAdapter{}, &YunxiaoAdapter{}}
	}
	return &Syncer{
		store:    st,
		adapters: adapters,
		statuses: map[string]domain.SourceStatus{},
	}
}

// SyncAll fetches all configured sources concurrently; a failure in one source never blocks others (§4.2).
func (s *Syncer) SyncAll(ctx context.Context, cfg domain.AppSettings) []domain.SourceStatus {
	sts, _ := s.SyncAllWithNew(ctx, cfg)
	return sts
}

// SyncAllWithNew fetches all configured sources concurrently and returns newly inserted tasks for incoming toast notifications.
func (s *Syncer) SyncAllWithNew(ctx context.Context, cfg domain.AppSettings) ([]domain.SourceStatus, []domain.Task) {
	var wg sync.WaitGroup
	out := make([]domain.SourceStatus, len(s.adapters))
	var newMu sync.Mutex
	var newlyAdded []domain.Task

	for i, ad := range s.adapters {
		wg.Add(1)
		go func(idx int, a SourceAdapter) {
			defer wg.Done()
			st, added := s.syncOne(ctx, cfg, a)
			out[idx] = st
			s.mu.Lock()
			s.statuses[a.ID()] = st
			s.mu.Unlock()
			if len(added) > 0 {
				newMu.Lock()
				newlyAdded = append(newlyAdded, added...)
				newMu.Unlock()
			}
		}(i, ad)
	}
	wg.Wait()
	return out, newlyAdded
}

// SyncByID synchronizes one specific source adapter independently (enables separate Dida/Yunxiao real-time intervals).
func (s *Syncer) SyncByID(ctx context.Context, cfg domain.AppSettings, adapterID string) (domain.SourceStatus, bool) {
	st, _, ok := s.SyncByIDWithNew(ctx, cfg, adapterID)
	return st, ok
}

// SyncByIDWithNew synchronizes one specific source adapter and returns newly inserted tasks.
func (s *Syncer) SyncByIDWithNew(ctx context.Context, cfg domain.AppSettings, adapterID string) (domain.SourceStatus, []domain.Task, bool) {
	for _, a := range s.adapters {
		if a.ID() == adapterID {
			st, added := s.syncOne(ctx, cfg, a)
			s.mu.Lock()
			s.statuses[a.ID()] = st
			s.mu.Unlock()
			return st, added, true
		}
	}
	return domain.SourceStatus{}, nil, false
}

// CreateRemoteTask pushes a newly created StarHelm task to Dida365 or Yunxiao when two-way sync is requested.
func (s *Syncer) CreateRemoteTask(ctx context.Context, cfg domain.AppSettings, targetAdapterID string, task domain.Task) (domain.Task, error) {
	for _, a := range s.adapters {
		if a.ID() == targetAdapterID {
			return a.CreateRemoteTask(ctx, cfg, task)
		}
	}
	return task, fmt.Errorf("未找到来源 %s 的同步适配器", targetAdapterID)
}

// IsPureNativeDingTalk reports whether a DingTalk task was ingested purely via native dws (no Dida365 backing project/task).
func IsPureNativeDingTalk(task domain.Task) bool {
	if task.Source != domain.SourceDingTalkDida {
		return false
	}
	return strings.TrimSpace(task.SourceProjectID) == "" || strings.HasPrefix(strings.TrimSpace(task.ExternalID), "dingtalk:")
}

// UpdateRemoteTask pushes local task edits back to Dida365 or Yunxiao when two-way sync is enabled.
func (s *Syncer) UpdateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) error {
	if task.Source == domain.SourceLocal || task.ExternalID == "" || IsPureNativeDingTalk(task) {
		return nil
	}
	if (task.Source == domain.SourceDida || task.Source == domain.SourceDingTalkDida) && !cfg.DidaTwoWaySync {
		return nil
	}
	if task.Source == domain.SourceYunxiao && !cfg.YunxiaoTwoWaySync {
		return nil
	}
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			return a.UpdateRemoteTask(ctx, cfg, task)
		}
	}
	return nil
}

// FetchTaskMeta retrieves tool-specific comments, workflow statuses, and assignable members for a task.
func (s *Syncer) FetchTaskMeta(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.TaskRemoteMeta, error) {
	if task.Source == domain.SourceLocal || task.ExternalID == "" || IsPureNativeDingTalk(task) {
		return domain.TaskRemoteMeta{
			TaskID:           task.ID,
			Source:           task.Source,
			Comments:         task.Comments,
			SupportsStartDue: true,
			SupportsPriority: true,
			SupportsTags:     true,
			SupportsAssignee: true,
			SupportsStatus:   true,
			Statuses: []domain.TaskStatusOption{
				{ID: "inbox", Name: "待派发"},
				{ID: "done", Name: "已完成", Final: true},
				{ID: "cancelled", Name: "已关闭", Final: true},
			},
		}, nil
	}
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			if tm, ok := a.(TaskManagerAdapter); ok {
				return tm.FetchTaskMeta(ctx, cfg, task)
			}
		}
	}
	return domain.TaskRemoteMeta{TaskID: task.ID, Source: task.Source, Comments: task.Comments}, nil
}

// AddRemoteComment posts a comment directly to Dida365 or Yunxiao.
func (s *Syncer) AddRemoteComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, content string) (domain.TaskComment, error) {
	if IsPureNativeDingTalk(task) {
		return domain.TaskComment{}, fmt.Errorf("钉钉直收任务仅保存本地评论")
	}
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			if tm, ok := a.(TaskManagerAdapter); ok {
				return tm.AddComment(ctx, cfg, task, content)
			}
		}
	}
	return domain.TaskComment{}, fmt.Errorf("来源 %s 暂不支持远端评论", task.Source)
}

// UpdateRemoteComment updates a comment on the remote source when supported.
func (s *Syncer) UpdateRemoteComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, commentID, newContent string) (domain.TaskComment, bool, string, error) {
	if IsPureNativeDingTalk(task) {
		return domain.TaskComment{ID: commentID, Content: newContent, Edited: true, IsMine: true}, false, "", nil
	}
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			if cm, ok := a.(CommentMutatorAdapter); ok {
				return cm.UpdateComment(ctx, cfg, task, commentID, newContent)
			}
		}
	}
	return domain.TaskComment{ID: commentID, Content: newContent, Edited: true, IsMine: true}, false, "", nil
}

// CommentFetcherAdapter is implemented by adapters that can fetch remote comment history independently.
type CommentFetcherAdapter interface {
	FetchComments(ctx context.Context, cfg domain.AppSettings, task domain.Task) ([]domain.TaskComment, error)
}

// FetchRemoteComments retrieves the latest remote comments for a task (e.g. Yunxiao work item comments).
func (s *Syncer) FetchRemoteComments(ctx context.Context, cfg domain.AppSettings, task domain.Task) ([]domain.TaskComment, error) {
	if IsPureNativeDingTalk(task) {
		return nil, nil
	}
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			if cf, ok := a.(CommentFetcherAdapter); ok {
				return cf.FetchComments(ctx, cfg, task)
			}
		}
	}
	return nil, nil
}

func commentStableKey(c domain.TaskComment) string {
	if id := strings.TrimSpace(c.ID); id != "" {
		return "id:" + id
	}
	return "anon:" + strings.TrimSpace(c.Author) + "|" + strings.TrimSpace(c.CreatedAt) + "|" + strings.TrimSpace(c.Content)
}

// DiffRemoteComments compares previously saved comments against newly fetched remote comments.
// It reports whether the comment list changed at all, plus the latest non-self added or edited comment for user notification.
func DiffRemoteComments(prev, next []domain.TaskComment) (changed bool, notifyAuthor, notifyKind, notifySnippet string) {
	prevMap := make(map[string]domain.TaskComment, len(prev))
	for _, c := range prev {
		prevMap[commentStableKey(c)] = c
	}
	if len(prev) != len(next) {
		changed = true
	}
	for i, c := range next {
		key := commentStableKey(c)
		old, exists := prevMap[key]
		if !exists {
			changed = true
			if !c.IsMine && notifyAuthor == "" {
				notifyAuthor = fallbackStr(c.Author, "同事")
				notifyKind = "new"
				notifySnippet = truncate(strings.ReplaceAll(strings.TrimSpace(c.Content), "\n", " "), 90)
			}
			continue
		}
		if strings.TrimSpace(old.Content) != strings.TrimSpace(c.Content) {
			changed = true
			if !c.IsMine && notifyAuthor == "" {
				notifyAuthor = fallbackStr(c.Author, "同事")
				notifyKind = "edited"
				notifySnippet = truncate(strings.ReplaceAll(strings.TrimSpace(c.Content), "\n", " "), 90)
			}
		}
		if i < len(prev) && commentStableKey(prev[i]) != key {
			changed = true
		}
	}
	return changed, notifyAuthor, notifyKind, notifySnippet
}

// DeleteRemoteComment deletes a comment on the remote source when supported.
func (s *Syncer) DeleteRemoteComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, commentID string) (bool, string, error) {
	if IsPureNativeDingTalk(task) {
		return false, "", nil
	}
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			if cm, ok := a.(CommentMutatorAdapter); ok {
				return cm.DeleteComment(ctx, cfg, task, commentID)
			}
		}
	}
	return false, "", nil
}

// FetchYunxiaoStatuses fetches all workflow statuses across Yunxiao Req/Task/Bug for Settings multi-select.
func (s *Syncer) FetchYunxiaoStatuses(ctx context.Context, cfg domain.AppSettings, force bool) []domain.TaskStatusOption {
	for _, a := range s.adapters {
		if yx, ok := a.(*YunxiaoAdapter); ok {
			return yx.FetchWorkflowStatuses(ctx, cfg, force)
		}
	}
	return defaultYunxiaoStatuses()
}

// CloseRemoteTask closes/completes/transitions a task directly on Dida365 or Yunxiao with an optional closing note and target status.
func (s *Syncer) CloseRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task, note, targetStatusID, targetStatusName string) (string, string, error) {
	if task.Source == domain.SourceLocal || task.ExternalID == "" || IsPureNativeDingTalk(task) {
		return targetStatusID, targetStatusName, nil
	}
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			if tm, ok := a.(TaskManagerAdapter); ok {
				return tm.CloseRemoteTask(ctx, cfg, task, note, targetStatusID, targetStatusName)
			}
		}
	}
	return "", "", fmt.Errorf("来源 %s 暂不支持远端关闭", task.Source)
}

func (s *Syncer) Statuses() []domain.SourceStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.SourceStatus, 0, len(s.statuses))
	for _, a := range s.adapters {
		if st, ok := s.statuses[a.ID()]; ok {
			out = append(out, st)
		}
	}
	return out
}

// Writeback invokes the matching source adapter with idempotency protection (§4.7 / F4).
func (s *Syncer) Writeback(ctx context.Context, cfg domain.AppSettings, task domain.Task, note string) (manualHint string, err error) {
	_, _, hint, err := s.WritebackWithStatus(ctx, cfg, task, note, "", "")
	return hint, err
}

// WritebackWithStatus invokes the matching source adapter with idempotency protection and an optional target workflow status.
func (s *Syncer) WritebackWithStatus(ctx context.Context, cfg domain.AppSettings, task domain.Task, note, targetStatusID, targetStatusName string) (resolvedID, resolvedName, manualHint string, err error) {
	if task.Source == domain.SourceLocal || task.ExternalID == "" || IsPureNativeDingTalk(task) {
		return targetStatusID, targetStatusName, "", nil
	}
	if task.WritebackKey == "" {
		task.WritebackKey = fmt.Sprintf("%s:%s:%s", task.Source, task.ExternalID, task.ID)
	}
	already, err := s.store.HasWritebackKey(ctx, task.WritebackKey)
	if err != nil {
		return "", "", "", err
	}
	if already {
		return "", "", "该任务已完成幂等回写，已跳过重复写入。", nil
	}

	var target SourceAdapter
	for _, a := range s.adapters {
		if (task.Source == domain.SourceDida || task.Source == domain.SourceDingTalkDida) && a.ID() == "dida365" {
			target = a
			break
		}
		if task.Source == domain.SourceYunxiao && a.ID() == "yunxiao" {
			target = a
			break
		}
	}
	if target == nil {
		return "", "", "", fmt.Errorf("未找到来源 %s 的回写适配器", task.Source)
	}

	if sw, ok := target.(StatusAwareWritebackAdapter); ok {
		resolvedID, resolvedName, manualHint, err = sw.WritebackWithStatus(ctx, cfg, task, note, targetStatusID, targetStatusName)
	} else {
		manualHint, err = target.Writeback(ctx, cfg, task, note)
		if err == nil && target.ID() == "dida365" {
			resolvedID = "completed"
			resolvedName = "已完成"
		}
	}
	if err != nil {
		return "", "", "", err
	}
	if err := s.store.RecordWritebackSuccess(ctx, task.WritebackKey, task.ID, task.Source, task.ExternalID, note); err != nil {
		return resolvedID, resolvedName, manualHint, err
	}
	return resolvedID, resolvedName, manualHint, nil
}

func (s *Syncer) syncOne(ctx context.Context, cfg domain.AppSettings, a SourceAdapter) (domain.SourceStatus, []domain.Task) {
	st := domain.SourceStatus{ID: a.ID(), Name: a.Name()}
	res, err := a.FetchOpen(ctx, cfg)
	if err != nil {
		st.Ready = false
		st.LastError = err.Error()
		st.Reason = err.Error()
		return st, nil
	}

	seen := map[string]bool{}
	var newlyAdded []domain.Task
	for _, incoming := range res.Tasks {
		seen[incoming.ExternalID] = true
		created, saved, err := s.upsertIncoming(ctx, incoming)
		if err != nil {
			st.LastError = err.Error()
		} else if created && saved.Status == domain.StatusInbox {
			newlyAdded = append(newlyAdded, saved)
		}
	}

	// Enforce §4.2 Table & strict source filter alignment:
	// - When res.Complete == true (no fetch errors), ANY unseen inbox task for this adapter is either closed/deleted at source
	//   OR no longer matches the user's current Settings filter (time range / inbox toggle / included or excluded lists / projects),
	//   so it MUST be reconciled out of inbox immediately (including Dida inbox<userId> tasks!).
	// - When res.Complete == false (partial network error), only reconcile projects confirmed in res.FetchedProjects
	//   (mapping inbox<userId> -> "inbox") so failed projects never lose tasks.
	existing, err := s.store.ListTasksLight(ctx)
	if err == nil {
		for _, ex := range existing {
			if !matchesAdapter(ex.Source, a.ID()) || ex.ExternalID == "" || seen[ex.ExternalID] {
				continue
			}
			// Native StarHelm DingTalk tasks (externalId="dingtalk:<cid>:<msgId>") are NOT owned by Dida365;
			// never let Dida sync archive them when they aren't mirrored to Dida.
			if a.ID() == "dida365" && strings.HasPrefix(ex.ExternalID, "dingtalk:") {
				continue
			}
			// Grace period (2 min) for freshly created StarHelm DingTalk tasks before their first Dida sync round-trip
			// so cloud indexing lag never flash-archives a brand-new DingTalk task (without blocking filter pruning on synced tasks).
			if a.ID() == "dida365" && ex.DingTalkAnchor != "" && ex.LastSyncedAt == nil && !ex.CreatedAt.IsZero() && time.Since(ex.CreatedAt) < 2*time.Minute {
				continue
			}
			// Native StarHelm-created DingTalk tasks (having DingTalkAnchor) should NOT be auto-archived merely because
			// their category list/due date fell outside the user's Dida365 time-range or inbox filter when still open in Dida365.
			if a.ID() == "dida365" && ex.Source == domain.SourceDingTalkDida && ex.DingTalkAnchor != "" {
				timeFilterActive := cfg.DidaTimeRange != "" && !strings.EqualFold(cfg.DidaTimeRange, "all")
				inboxFiltered := !cfg.DidaIncludeInbox && strings.HasPrefix(strings.ToLower(ex.SourceProjectID), "inbox")
				if timeFilterActive || inboxFiltered || len(cfg.DidaIncludeLists) > 0 {
					continue
				}
			}
			if !res.Complete {
				if len(res.FetchedProjects) == 0 {
					continue
				}
				pid := ex.SourceProjectID
				isFetched := res.FetchedProjects[pid] || (strings.HasPrefix(strings.ToLower(pid), "inbox") && res.FetchedProjects["inbox"])
				if pid != "" && !isFetched {
					continue
				}
			}
			s.handleSourceClosed(ctx, ex.ID)
		}
	}

	now := time.Now().UTC()
	st.Ready = true
	st.LastSuccessAt = &now
	st.ItemCount = len(res.Tasks)
	if res.Complete {
		st.Detail = fmt.Sprintf("最近同步成功 · %d 项未完成", len(res.Tasks))
	} else {
		st.Detail = fmt.Sprintf("部分项目同步异常 · 已获取 %d 项（未触发误归档）", len(res.Tasks))
	}
	return st, newlyAdded
}

func (s *Syncer) upsertIncoming(ctx context.Context, inc domain.Task) (bool, domain.Task, error) {
	existing, err := s.store.FindByExternalID(ctx, inc.Source, inc.ExternalID)
	if err != nil {
		return false, domain.Task{}, err
	}
	now := time.Now().UTC()
	if existing == nil {
		if inc.ID == "" {
			inc.ID = "tsk_" + uuid.NewString()[:8]
		}
		if inc.Status == "" {
			inc.Status = domain.StatusInbox
		}
		inc.CreatedAt = now
		inc.UpdatedAt = now
		inc.LastSyncedAt = &now
		if err := s.store.SaveTask(ctx, inc); err != nil {
			return false, domain.Task{}, err
		}
		return true, inc, nil
	}

	// Use atomic SQLite transaction so sync never clobbers Status/SessionID/Summary/Files written by a running agent!
	updated, err := s.store.UpdateTask(ctx, existing.ID, func(cur *domain.Task) (bool, error) {
		hadSyncedBefore := cur.LastSyncedAt != nil
		beforeSnap := *cur
		beforeSnap.LastSyncedAt = nil
		beforeSnap.UpdatedAt = time.Time{}
		beforeBytes, _ := json.Marshal(beforeSnap)

		prevSrcStatus := strings.TrimSpace(cur.SourceStatus)
		prevSrcStatusID := strings.TrimSpace(cur.SourceStatusID)
		progressChanged := inc.LatestProgress != "" && cur.LatestProgress != inc.LatestProgress && !isStaleIncomingProgress(*cur, inc.LatestProgress)
		metaChanged := cur.Title != inc.Title || cur.DueAt != inc.DueAt || cur.Description != inc.Description
		changed := metaChanged || progressChanged

		cur.Source = inc.Source
		cur.SourceLabel = inc.SourceLabel
		cur.SourceProject = inc.SourceProject
		cur.SourceProjectID = inc.SourceProjectID
		cur.SourceOrgID = inc.SourceOrgID
		cur.SourceURL = inc.SourceURL
		cur.SourceStatus = inc.SourceStatus
		if inc.SourceStatusID != "" {
			cur.SourceStatusID = inc.SourceStatusID
		}
		if inc.SourceWorkItemTypeID != "" {
			cur.SourceWorkItemTypeID = inc.SourceWorkItemTypeID
		}
		if inc.SourceRequester != "" {
			cur.SourceRequester = inc.SourceRequester
		}
		if inc.SourceChannel != "" {
			cur.SourceChannel = inc.SourceChannel
		}
		if inc.SourceAssignee != "" {
			cur.SourceAssignee = inc.SourceAssignee
		}
		if inc.SourceAssigneeID != "" {
			cur.SourceAssigneeID = inc.SourceAssigneeID
		}
		if inc.SourceCreatedAt != "" {
			cur.SourceCreatedAt = inc.SourceCreatedAt
		}
		if inc.SourceCategory != "" {
			cur.SourceCategory = inc.SourceCategory
		}
		cur.Title = inc.Title
		for i := range cur.Subtasks {
			if cur.Subtasks[i].IsHost || strings.TrimSpace(cur.Subtasks[i].TaskID) == cur.ID {
				cur.Subtasks[i].Title = inc.Title
			}
		}
		cur.Description = inc.Description
		if inc.StartAt != "" {
			cur.StartAt = inc.StartAt
		}
		cur.DueAt = inc.DueAt
		cur.Priority = inc.Priority
		if len(inc.Tags) > 0 {
			cur.Tags = inc.Tags
		}
		if inc.Progress > 0 {
			cur.Progress = inc.Progress
		}
		cur.Fields = inc.Fields
		if len(inc.SourceMedia) > 0 {
			cur.SourceMedia = MergeSourceMedia(cur.SourceMedia, inc.SourceMedia)
		}
		if inc.DingTalkAnchor != "" {
			cur.DingTalkAnchor = inc.DingTalkAnchor
		}
		if inc.DingTalkCat != "" {
			cur.DingTalkCat = inc.DingTalkCat
		}
		cur.LastSyncedAt = &now

		if progressChanged || (cur.LatestProgress == "" && inc.LatestProgress != "") {
			cur.LatestProgress = inc.LatestProgress
		}

		// Preserve original completion timestamp for pre-upgrade done rows before UpdateTask refreshes UpdatedAt.
		if cur.Status == domain.StatusDone && cur.CompletedAt == nil {
			prev := cur.UpdatedAt
			if prev.IsZero() {
				prev = now
			}
			cur.CompletedAt = &prev
		}

		// Restore auto-archived tasks (never user-manually-archived tasks!) if they match the user's widened source filter again
		incStatus := inc.Status
		if incStatus == "" {
			incStatus = domain.StatusInbox
		}
		if cur.Status == domain.StatusArchived && cur.ParentBatchID == "" && !cur.ManuallyArchived && incStatus == domain.StatusInbox {
			cur.Status = domain.StatusInbox
			cur.CompletedAt = nil
			cur.SourceChanged = false
			cur.SourceUpdateMsg = ""
		} else if cur.Status == domain.StatusInbox && (incStatus == domain.StatusDone || incStatus == domain.StatusCancelled) {
			cur.Status = incStatus
			if incStatus == domain.StatusDone && cur.CompletedAt == nil {
				if inc.CompletedAt != nil {
					c := *inc.CompletedAt
					cur.CompletedAt = &c
				} else {
					c := now
					cur.CompletedAt = &c
				}
			}
		} else if (cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled || cur.Status == domain.StatusFailed) && incStatus == domain.StatusInbox {
			// Remote source reopened a previously completed/closed task (including status-only reopens without title/desc edits).
			prevWasClosed := prevSrcStatus == "closed_at_source" ||
				strings.Contains(prevSrcStatus, "完成") || strings.Contains(prevSrcStatus, "修复") ||
				strings.Contains(prevSrcStatus, "关闭") || strings.Contains(prevSrcStatus, "取消") ||
				strings.Contains(prevSrcStatus, "放弃") || prevSrcStatusID == "completed" || prevSrcStatusID == "done" || prevSrcStatusID == "29"
			statusReopened := prevWasClosed && (strings.TrimSpace(inc.SourceStatus) != prevSrcStatus || (inc.SourceStatusID != "" && inc.SourceStatusID != prevSrcStatusID))
			if (changed || statusReopened) && !cur.SourceChanged {
				reopenLbl := strings.TrimSpace(inc.SourceStatus)
				if reopenLbl == "" {
					reopenLbl = "待处理"
				}
				cur.SourceChanged = true
				cur.SourceUpdateMsg = fmt.Sprintf("远端已重新打开（%s），可退回待派发重新处理", reopenLbl)
			}
		}

		// Running/NeedsMe/Paused/Review cards: flag "来源有新进展/更新" without resetting agent context (§4.2)
		if changed && (cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusPaused || cur.Status == domain.StatusReview) {
			sig := SourceUpdateSignature(*cur)
			if cur.DismissedSourceSig == "" || cur.DismissedSourceSig != sig {
				cur.SourceChanged = true
				if progressChanged {
					cur.SourceUpdateMsg = "来源有新进展：" + inc.LatestProgress
				} else {
					cur.SourceUpdateMsg = "来源标题/描述或截止时间已更新，可一键同步给当前智能体"
				}
			}
		}
		// Skip no-op SQLite UPDATE when nothing changed after initial sync so unchanged tasks never churn
		// updated_at timestamps or trigger spurious sidebar order shifts/re-renders.
		afterSnap := *cur
		afterSnap.LastSyncedAt = nil
		afterSnap.UpdatedAt = time.Time{}
		afterBytes, _ := json.Marshal(afterSnap)
		if hadSyncedBefore && bytes.Equal(beforeBytes, afterBytes) {
			return false, nil
		}
		return true, nil
	})
	if err != nil || updated == nil {
		return false, domain.Task{}, err
	}
	return false, *updated, nil
}

// SourceUpdateSignature returns a deterministic fingerprint of a task's remote source fields so dismissing
// or syncing a source-update banner suppresses duplicate notifications until remote content genuinely changes.
func SourceUpdateSignature(t domain.Task) string {
	return strings.TrimSpace(t.Title) + "\x00" +
		strings.TrimSpace(t.DueAt) + "\x00" +
		strings.TrimSpace(t.LatestProgress) + "\x00" +
		strings.TrimSpace(t.SourceStatus) + "\x00" +
		strings.TrimSpace(t.Description)
}

// isStaleIncomingProgress prevents an older 【进展】 line embedded in a remote task's description (e.g. Dida365
// list_tasks without comments) from clobbering a newer local/DingTalk LatestProgress or re-triggering an old banner.
func isStaleIncomingProgress(cur domain.Task, incProg string) bool {
	incProg = strings.TrimSpace(incProg)
	if incProg == "" {
		return true
	}
	for _, c := range cur.Comments {
		body := strings.TrimSpace(c.Content)
		if body == incProg || (len(incProg) >= 12 && strings.Contains(body, incProg)) {
			return true
		}
	}
	if strings.TrimSpace(cur.LatestProgress) != "" && strings.Contains(cur.Description, incProg) {
		return true
	}
	return false
}

func (s *Syncer) handleSourceClosed(ctx context.Context, taskID string) {
	_, _ = s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
		switch t.Status {
		case domain.StatusInbox:
			// 待派发 -> 自动归档，移出收件箱 (§4.2)
			t.Status = domain.StatusArchived
			t.SourceStatus = "closed_at_source"
			t.SourceUpdateMsg = "来源侧已完成或已删除，已自动归档"
			return true, nil
		case domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview:
			// 不强行中断会话或验收，标记来源已变更由本人决定 (§4.2)
			if !t.SourceChanged || t.SourceStatus != "closed_at_source" {
				t.SourceChanged = true
				t.SourceStatus = "closed_at_source"
				t.SourceUpdateMsg = "来源侧已完成或已删除，可自行决定中止、撤回还是继续"
				return true, nil
			}
		case domain.StatusDone, domain.StatusFailed, domain.StatusCancelled:
			if t.SourceStatus != "closed_at_source" {
				t.SourceStatus = "closed_at_source"
				return true, nil
			}
		}
		return false, nil
	})
}

func matchesAdapter(src domain.SourceKind, adapterID string) bool {
	if adapterID == "dida365" {
		return src == domain.SourceDida || src == domain.SourceDingTalkDida
	}
	if adapterID == "yunxiao" {
		return src == domain.SourceYunxiao
	}
	return false
}
