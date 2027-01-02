package sources

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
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

	mu                   sync.RWMutex
	statuses             map[string]domain.SourceStatus
	missingInspectCursor map[string]int
	consecutiveErrs      map[string]int
	adapterLocksMu       sync.Mutex
	adapterLocks         map[string]chan struct{}
}

func NewSyncer(st *store.Store, adapters ...SourceAdapter) *Syncer {
	if len(adapters) == 0 {
		adapters = []SourceAdapter{&DidaAdapter{}, &YunxiaoAdapter{}}
	}
	return &Syncer{
		store:                st,
		adapters:             adapters,
		statuses:             map[string]domain.SourceStatus{},
		missingInspectCursor: map[string]int{},
		consecutiveErrs:      map[string]int{},
		adapterLocks:         map[string]chan struct{}{},
	}
}

func (s *Syncer) adapterSlot(adapterID string) chan struct{} {
	s.adapterLocksMu.Lock()
	defer s.adapterLocksMu.Unlock()
	if s.adapterLocks == nil {
		s.adapterLocks = map[string]chan struct{}{}
	}
	slot, ok := s.adapterLocks[adapterID]
	if !ok {
		slot = make(chan struct{}, 1)
		s.adapterLocks[adapterID] = slot
	}
	return slot
}

func (s *Syncer) tryAcquireAdapter(adapterID string) (func(), bool) {
	slot := s.adapterSlot(adapterID)
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, true
	default:
		return nil, false
	}
}

func (s *Syncer) acquireAdapter(ctx context.Context, adapterID string) (func(), bool) {
	slot := s.adapterSlot(adapterID)
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, true
	default:
	}
	if ctx == nil {
		slot <- struct{}{}
		return func() { <-slot }, true
	}
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, true
	case <-ctx.Done():
		return nil, false
	}
}

// CachedYunxiaoUser returns the in-memory cached current Yunxiao user (ID, Name) with zero network latency.
func (s *Syncer) CachedYunxiaoUser() (string, string) {
	if s == nil {
		return "", ""
	}
	for _, a := range s.adapters {
		if ya, ok := a.(*YunxiaoAdapter); ok {
			return ya.cachedCurrentUser()
		}
	}
	return "", ""
}

// WarmYunxiaoUser refreshes the cached current Yunxiao user when empty.
func (s *Syncer) WarmYunxiaoUser(ctx context.Context, cfg domain.AppSettings) (string, string) {
	if s == nil {
		return "", ""
	}
	for _, a := range s.adapters {
		if ya, ok := a.(*YunxiaoAdapter); ok {
			return ya.currentUser(ctx, cfg)
		}
	}
	return "", ""
}

// ExtractHandedOffName extracts the colleague name from a legacy reassignment notice such as "已转派给「陈念鹏」".
func ExtractHandedOffName(msg string) string {
	idx := strings.Index(msg, "已转派给「")
	if idx == -1 {
		return ""
	}
	rest := msg[idx+len("已转派给「"):]
	end := strings.Index(rest, "」")
	if end <= 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}

// SyncAll fetches all configured sources concurrently; a failure in one source never blocks others (§4.2).
func (s *Syncer) SyncAll(ctx context.Context, cfg domain.AppSettings) []domain.SourceStatus {
	sts, _ := s.SyncAllWithNew(ctx, cfg)
	return sts
}

func isBuiltInSourceAdapter(ad SourceAdapter) bool {
	switch ad.(type) {
	case *DidaAdapter, *YunxiaoAdapter:
		return true
	default:
		return false
	}
}

// SyncAllWithNew fetches all configured sources concurrently and returns newly inserted tasks for incoming toast notifications.
func (s *Syncer) SyncAllWithNew(ctx context.Context, cfg domain.AppSettings) ([]domain.SourceStatus, []domain.Task) {
	var wg sync.WaitGroup
	out := make([]domain.SourceStatus, len(s.adapters))
	var newMu sync.Mutex
	var newlyAdded []domain.Task

	for i, ad := range s.adapters {
		if isBuiltInSourceAdapter(ad) && ad.ID() == "dida365" && !cfg.EffectiveFeatures().Dida365 {
			st := domain.SourceStatus{ID: "dida365", Name: ad.Name(), Unconfigured: true, Detail: "当前模式已关闭滴答清单同步（可选插件）"}
			out[i] = st
			s.mu.Lock()
			s.statuses[ad.ID()] = st
			s.mu.Unlock()
			continue
		}
		if ad.ID() == "yunxiao" && !cfg.EffectiveFeatures().YunxiaoSource {
			st := domain.SourceStatus{ID: "yunxiao", Name: ad.Name(), Unconfigured: true, Detail: "当前模式已关闭云效同步"}
			out[i] = st
			s.mu.Lock()
			s.statuses[ad.ID()] = st
			s.mu.Unlock()
			continue
		}
		if isBuiltInSourceAdapter(ad) && !IsSourceConfigured(cfg, ad.ID()) {
			st := domain.SourceStatus{ID: ad.ID(), Name: ad.Name(), Unconfigured: true, Detail: "未接入（可选，纯本地待办模式可直接正常使用）"}
			out[i] = st
			s.mu.Lock()
			s.statuses[ad.ID()] = st
			s.mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(idx int, a SourceAdapter) {
			defer wg.Done()
			st, added := s.syncOne(ctx, cfg, a)
			out[idx] = st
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
	st, added, _, ok := s.SyncByIDWithChanges(ctx, cfg, adapterID)
	return st, added, ok
}

// SyncByIDWithChanges synchronizes one specific source adapter and returns newly inserted tasks plus total mutated task count
// so callers emit UI state updates even when external edits/status transitions happen in-place without changing ItemCount.
func (s *Syncer) SyncByIDWithChanges(ctx context.Context, cfg domain.AppSettings, adapterID string) (domain.SourceStatus, []domain.Task, int, bool) {
	for _, a := range s.adapters {
		if a.ID() == adapterID {
			if isBuiltInSourceAdapter(a) && a.ID() == "dida365" && !cfg.EffectiveFeatures().Dida365 {
				st := domain.SourceStatus{ID: "dida365", Name: a.Name(), Unconfigured: true, Detail: "当前模式已关闭滴答清单同步（可选插件）"}
				s.mu.Lock()
				s.statuses[a.ID()] = st
				s.mu.Unlock()
				return st, nil, 0, true
			}
			if a.ID() == "yunxiao" && !cfg.EffectiveFeatures().YunxiaoSource {
				st := domain.SourceStatus{ID: "yunxiao", Name: a.Name(), Unconfigured: true, Detail: "当前模式已关闭云效同步"}
				s.mu.Lock()
				s.statuses[a.ID()] = st
				s.mu.Unlock()
				return st, nil, 0, true
			}
			if isBuiltInSourceAdapter(a) && !IsSourceConfigured(cfg, a.ID()) {
				st := domain.SourceStatus{ID: a.ID(), Name: a.Name(), Unconfigured: true, Detail: "未接入（可选，纯本地待办模式可直接正常使用）"}
				s.mu.Lock()
				s.statuses[a.ID()] = st
				s.mu.Unlock()
				return st, nil, 0, true
			}
			release, ok := s.tryAcquireAdapter(a.ID())
			if !ok {
				return domain.SourceStatus{}, nil, 0, false
			}
			defer release()
			st, added, mutated := s.syncOneWithChangesLocked(ctx, cfg, a)
			s.mu.Lock()
			s.statuses[a.ID()] = st
			s.mu.Unlock()
			return st, added, mutated, true
		}
	}
	return domain.SourceStatus{}, nil, 0, false
}

// CreateRemoteTask pushes a newly created StarHelm task to Dida365 or Yunxiao when two-way sync is requested.
func (s *Syncer) CreateRemoteTask(ctx context.Context, cfg domain.AppSettings, targetAdapterID string, task domain.Task) (domain.Task, error) {
	if targetAdapterID == "dida365" && !cfg.EffectiveFeatures().Dida365 {
		return task, fmt.Errorf("滴答清单同步插件未启用")
	}
	for _, a := range s.adapters {
		if a.ID() == targetAdapterID {
			return a.CreateRemoteTask(ctx, cfg, task)
		}
	}
	return task, fmt.Errorf("未找到来源 %s 的同步适配器", targetAdapterID)
}

func (s *Syncer) splitAdapter() RequirementSplitAdapter {
	for _, a := range s.adapters {
		if sa, ok := a.(RequirementSplitAdapter); ok {
			return sa
		}
	}
	return nil
}

// FetchSplitContext loads Yunxiao project members, current user, and legal child work item types for requirement splitting.
func (s *Syncer) FetchSplitContext(ctx context.Context, cfg domain.AppSettings, parent domain.Task) YunxiaoSplitContext {
	sa := s.splitAdapter()
	if sa == nil {
		return YunxiaoSplitContext{}
	}
	return sa.FetchSplitContext(ctx, cfg, parent)
}

// CreateLinkedSubWorkItem materializes a Yunxiao child work item linked to the original parent requirement.
func (s *Syncer) CreateLinkedSubWorkItem(ctx context.Context, cfg domain.AppSettings, parent domain.Task, req CreateLinkedWorkItemRequest) (CreateLinkedWorkItemResult, error) {
	sa := s.splitAdapter()
	if sa == nil {
		return CreateLinkedWorkItemResult{}, fmt.Errorf("未注册云效拆单适配器")
	}
	return sa.CreateLinkedSubWorkItem(ctx, cfg, parent, req)
}

// LinkWorkItemDependency links two Yunxiao work items with a DEPEND_ON relation.
func (s *Syncer) LinkWorkItemDependency(ctx context.Context, cfg domain.AppSettings, orgID, dependentID, prerequisiteID string) error {
	sa := s.splitAdapter()
	if sa == nil {
		return nil
	}
	return sa.LinkWorkItemDependency(ctx, cfg, orgID, dependentID, prerequisiteID)
}

// RefreshSplitChildrenStatuses queries live Yunxiao status & assignee for tracked split subtasks.
func (s *Syncer) RefreshSplitChildrenStatuses(ctx context.Context, cfg domain.AppSettings, orgID string, children []domain.SplitChildRecord) map[string]SplitChildStatusUpdate {
	sa := s.splitAdapter()
	if sa == nil {
		return nil
	}
	return sa.RefreshSplitChildrenStatuses(ctx, cfg, orgID, children)
}

// SupportsExistingSubWorkItems reports whether the registered split adapter supports fetching existing Yunxiao SUB/bound children.
func (s *Syncer) SupportsExistingSubWorkItems() bool {
	sa := s.splitAdapter()
	if sa == nil {
		return false
	}
	_, ok := sa.(ExistingSplitChildrenFetcher)
	return ok
}

// FetchExistingSubWorkItems fetches existing Yunxiao SUB child work items (or explicitly specified IDs/serials) read-only.
func (s *Syncer) FetchExistingSubWorkItems(ctx context.Context, cfg domain.AppSettings, parent domain.Task, explicitWorkItemIDs []string) (ExistingSplitChildrenResult, error) {
	sa := s.splitAdapter()
	if sa == nil {
		return ExistingSplitChildrenResult{}, fmt.Errorf("未注册云效拆单适配器")
	}
	fetcher, ok := sa.(ExistingSplitChildrenFetcher)
	if !ok {
		return ExistingSplitChildrenResult{}, fmt.Errorf("当前云效适配器不支持同步已有子工作项")
	}
	return fetcher.FetchExistingSubWorkItems(ctx, cfg, parent, explicitWorkItemIDs)
}

// IsPureNativeDingTalk reports whether a DingTalk task was ingested purely via native dws (no Dida365 backing project/task).
func IsPureNativeDingTalk(task domain.Task) bool {
	if task.Source != domain.SourceDingTalkDida {
		return false
	}
	return strings.TrimSpace(task.SourceProjectID) == "" || strings.HasPrefix(strings.TrimSpace(task.ExternalID), "dingtalk:")
}

// isDidaTask reports whether task is backed by Dida365 (including legacy DingTalk-mirrored Dida tasks).
func isDidaTask(task domain.Task) bool {
	return task.Source == domain.SourceDida || (task.Source == domain.SourceDingTalkDida && !IsPureNativeDingTalk(task))
}

// WillSyncRemoteTask reports whether remote close/writeback will actually execute for task under cfg.
// Returns false for local tasks, tasks without ExternalID, pure native DingTalk tasks, and Dida365-backed
// tasks when the Dida365 feature is disabled (preserving mock-adapter test compatibility when Features == nil).
func (s *Syncer) WillSyncRemoteTask(cfg domain.AppSettings, task domain.Task) bool {
	if task.Source == domain.SourceLocal || strings.TrimSpace(task.ExternalID) == "" || IsPureNativeDingTalk(task) {
		return false
	}
	if isDidaTask(task) && !cfg.EffectiveFeatures().Dida365 {
		hasRealDida := false
		if s != nil {
			for _, a := range s.adapters {
				if _, ok := a.(*DidaAdapter); ok {
					hasRealDida = true
					break
				}
			}
		}
		if hasRealDida || cfg.Features != nil {
			return false
		}
	}
	return true
}

// parseSyncHLCTime decodes the leading 16-hex-char physicalMs prefix of a standard
// "<16-hex-ms>-<4-hex-cnt>-<host>" HLC string into a UTC time.Time.
func parseSyncHLCTime(hlc string) (time.Time, bool) {
	hlc = strings.TrimSpace(hlc)
	if len(hlc) < 16 {
		return time.Time{}, false
	}
	if len(hlc) > 16 && hlc[16] != '-' {
		return time.Time{}, false
	}
	ms, err := strconv.ParseUint(hlc[:16], 16, 64)
	if err != nil || ms == 0 || ms > math.MaxInt64 {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(ms)).UTC(), true
}

// UpdateRemoteTask pushes local task edits back to Dida365 or Yunxiao when two-way sync is enabled.
func (s *Syncer) UpdateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) error {
	if !s.WillSyncRemoteTask(cfg, task) {
		return nil
	}
	if isDidaTask(task) && !cfg.DidaTwoWaySync {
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

// ResolveYunxiaoOrgID returns the configured or auto-discovered Yunxiao organization ID.
func (s *Syncer) ResolveYunxiaoOrgID(ctx context.Context, cfg domain.AppSettings) string {
	for _, a := range s.adapters {
		if y, ok := a.(*YunxiaoAdapter); ok {
			return y.ResolveOrgID(ctx, cfg)
		}
	}
	return strings.TrimSpace(cfg.YunxiaoOrgID)
}

// SearchRemoteYunxiaoWorkItems searches Yunxiao work items by serial number (e.g. WTFP-2041) or keyword
// via the configured Yunxiao MCP adapter so users can manually bind any work item (even assigned to colleagues).
func (s *Syncer) SearchRemoteYunxiaoWorkItems(ctx context.Context, cfg domain.AppSettings, query string) []domain.LinkedContext {
	for _, a := range s.adapters {
		if y, ok := a.(*YunxiaoAdapter); ok {
			return y.SearchWorkItemsForLink(ctx, cfg, query)
		}
	}
	return nil
}

// FetchRemoteYunxiaoWorkItem retrieves fresh metadata (title, status, description, URL, assignee) for one
// Yunxiao work item by serial or ID.
func (s *Syncer) FetchRemoteYunxiaoWorkItem(ctx context.Context, cfg domain.AppSettings, serialOrID string) (domain.LinkedContext, bool) {
	for _, a := range s.adapters {
		if y, ok := a.(*YunxiaoAdapter); ok {
			return y.FetchWorkItemForLink(ctx, cfg, serialOrID)
		}
	}
	return domain.LinkedContext{}, false
}

// correlateYunxiaoTasksToActive matches freshly fetched Yunxiao work items against open DingTalk/local tasks
// and refreshes already-confirmed Yunxiao linked contexts when their remote status or description changed.
func (s *Syncer) correlateYunxiaoTasksToActive(ctx context.Context, incoming []domain.Task) int {
	if len(incoming) == 0 || s.store == nil {
		return 0
	}
	allTasks, err := s.store.ListTasksLight(ctx)
	if err != nil || len(allTasks) == 0 {
		return 0
	}
	incByExt := make(map[string]domain.Task, len(incoming))
	incBySerial := make(map[string]domain.Task, len(incoming))
	for _, inc := range incoming {
		if ext := strings.TrimSpace(inc.ExternalID); ext != "" {
			incByExt[ext] = inc
		}
		for _, k := range ExtractIssueKeys(inc.SourceLabel + "\n" + inc.Title) {
			incBySerial[k] = inc
		}
	}

	mutated := 0
	now := time.Now().UTC()

	// 1. Refresh already-confirmed linked Yunxiao items on open tasks
	for _, t := range allTasks {
		if !isCorrelatableTaskStatus(t.Status) || len(t.LinkedContexts) == 0 {
			continue
		}
		var updates []domain.Task
		for _, lc := range t.LinkedContexts {
			if lc.Kind != "yunxiao" || lc.State != "confirmed" {
				continue
			}
			var hit domain.Task
			found := false
			if lc.ExternalID != "" {
				if v, ok := incByExt[strings.TrimSpace(lc.ExternalID)]; ok {
					hit = v
					found = true
				}
			}
			if !found && lc.SourceRef != "" {
				if v, ok := incBySerial[strings.ToUpper(strings.TrimSpace(lc.SourceRef))]; ok {
					hit = v
					found = true
				}
			}
			if found {
				nextSummary := truncate(strings.TrimSpace(hit.Description), 140)
				if lc.RemoteStatus != hit.SourceStatus || lc.Title != hit.Title || (nextSummary != "" && lc.Summary != nextSummary && lc.CommentCount == 0) {
					updates = append(updates, hit)
				}
			}
		}
		if len(updates) == 0 {
			continue
		}
		_, uErr := s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			changed := false
			for _, hit := range updates {
				serial := extractYunxiaoSerialFromLabel(hit.SourceLabel)
				if serial == "" {
					serial = hit.ExternalID
				}
				prevStatus := ""
				hasComments := false
				for _, ex := range cur.LinkedContexts {
					if ex.Kind == "yunxiao" && (strings.EqualFold(ex.SourceRef, serial) || (ex.ExternalID != "" && ex.ExternalID == hit.ExternalID)) {
						prevStatus = ex.RemoteStatus
						hasComments = ex.CommentCount > 0
						break
					}
				}
				lc := domain.LinkedContext{
					Kind:         "yunxiao",
					State:        "confirmed",
					MatchType:    "issue_key",
					Title:        hit.Title,
					Author:       fallbackStr(hit.SourceAssignee, hit.SourceRequester),
					Channel:      hit.SourceProject,
					SourceRef:    serial,
					ExternalID:   hit.ExternalID,
					RemoteURL:    hit.SourceURL,
					RemoteStatus: hit.SourceStatus,
					OccurredAt:   hit.SourceCreatedAt,
					UpdatedAt:    now,
				}
				if !hasComments {
					lc.Summary = truncate(strings.TrimSpace(hit.Description), 140)
					lc.Detail = truncate(strings.TrimSpace(hit.Description), 1500)
				}
				if added, upd := UpsertLinkedContext(cur, lc); added || upd {
					changed = true
					if prevStatus != "" && hit.SourceStatus != "" && prevStatus != hit.SourceStatus && isActivelyWorkingStatus(cur.Status) {
						cur.SourceChanged = true
						cur.SourceUpdateMsg = fmt.Sprintf("关联云效单 %s 状态变更：%s → %s", serial, prevStatus, hit.SourceStatus)
						AppendSourceNoticeEvent(cur, "linked_context", hit.SourceStatus, hit.SourceAssignee, cur.SourceUpdateMsg, false)
					}
				}
			}
			return changed, nil
		})
		if uErr == nil {
			mutated++
		}
	}

	// 2. Auto-correlate incoming Yunxiao work items against open DingTalk/local tasks
	// Pre-filter candidate tasks once (avoids scanning hundreds of archived/done/Yunxiao tasks per incoming item).
	candidateTasks := make([]domain.Task, 0, 24)
	for _, t := range allTasks {
		if t.Source != domain.SourceYunxiao && isCorrelatableTaskStatus(t.Status) {
			candidateTasks = append(candidateTasks, t)
		}
	}
	if len(candidateTasks) == 0 {
		return mutated
	}
	for _, inc := range incoming {
		matches := MatchYunxiaoToActiveTasks(candidateTasks, inc)
		if len(matches) == 0 {
			continue
		}
		serial := extractYunxiaoSerialFromLabel(inc.SourceLabel)
		if serial == "" {
			if keys := ExtractIssueKeys(inc.Title); len(keys) > 0 {
				serial = keys[0]
			} else {
				serial = inc.ExternalID
			}
		}
		for _, m := range matches {
			lc := domain.LinkedContext{
				Kind:         "yunxiao",
				State:        m.State,
				MatchType:    m.MatchType,
				Confidence:   m.Confidence,
				Reason:       m.Reason,
				Title:        inc.Title,
				Summary:      truncate(strings.TrimSpace(inc.Description), 140),
				Detail:       truncate(strings.TrimSpace(inc.Description), 1500),
				Author:       fallbackStr(inc.SourceAssignee, inc.SourceRequester),
				Channel:      inc.SourceProject,
				SourceRef:    serial,
				ExternalID:   inc.ExternalID,
				RemoteURL:    inc.SourceURL,
				RemoteStatus: inc.SourceStatus,
				OccurredAt:   inc.SourceCreatedAt,
				LinkedAt:     now,
				UpdatedAt:    now,
			}
			didWrite := false
			_, uErr := s.store.UpdateTask(ctx, m.TaskID, func(cur *domain.Task) (bool, error) {
				added, upd := UpsertLinkedContext(cur, lc)
				if !added && !upd {
					return false, nil
				}
				didWrite = true
				if added && m.State == "confirmed" && isActivelyWorkingStatus(cur.Status) {
					cur.SourceChanged = true
					cur.SourceUpdateMsg = fmt.Sprintf("已自动关联云效工作项 %s（%s）", serial, truncate(inc.Title, 40))
					AppendSourceNoticeEvent(cur, "linked_context", inc.SourceStatus, inc.SourceAssignee, cur.SourceUpdateMsg, false)
				}
				return true, nil
			})
			if uErr == nil && didWrite {
				mutated++
			}
		}
	}
	return mutated
}

// FetchTaskMeta retrieves tool-specific comments, workflow statuses, and assignable members for a task.
func (s *Syncer) FetchTaskMeta(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.TaskRemoteMeta, error) {
	if task.Source == domain.SourceLocal || task.ExternalID == "" || IsPureNativeDingTalk(task) || (isDidaTask(task) && !cfg.EffectiveFeatures().Dida365) {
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
	if IsPureNativeDingTalk(task) || (isDidaTask(task) && !cfg.EffectiveFeatures().Dida365) {
		return domain.TaskComment{}, fmt.Errorf("仅保存本地评论")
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
	if IsPureNativeDingTalk(task) || (isDidaTask(task) && !cfg.EffectiveFeatures().Dida365) {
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
	if IsPureNativeDingTalk(task) || (isDidaTask(task) && !cfg.EffectiveFeatures().Dida365) {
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
	if IsPureNativeDingTalk(task) || (isDidaTask(task) && !cfg.EffectiveFeatures().Dida365) {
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

func canonicalTaskSyncKey(task domain.Task) string {
	if sk := strings.TrimSpace(task.SyncKey); sk != "" {
		return sk
	}
	return store.ComputeTaskSyncKey(task)
}

func shortContentHash(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:8])
}

// CloseWritebackKey returns the deterministic cross-host idempotency key for CloseRemoteTask.
func CloseWritebackKey(task domain.Task, targetStatusID, note string) string {
	return fmt.Sprintf("close:%s:%s:%s", canonicalTaskSyncKey(task), strings.TrimSpace(targetStatusID), shortContentHash(note))
}

// CloseRemoteTask closes/completes/transitions a task directly on Dida365 or Yunxiao with an optional closing note and target status.
func (s *Syncer) CloseRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task, note, targetStatusID, targetStatusName string) (string, string, error) {
	if !s.WillSyncRemoteTask(cfg, task) {
		return targetStatusID, targetStatusName, nil
	}
	wbKey := CloseWritebackKey(task, targetStatusID, note)
	if s.store != nil {
		already, err := s.store.HasWritebackKey(ctx, wbKey)
		if err != nil {
			return "", "", err
		}
		if already {
			return targetStatusID, targetStatusName, nil
		}
	}
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			if tm, ok := a.(TaskManagerAdapter); ok {
				resID, resName, err := tm.CloseRemoteTask(ctx, cfg, task, note, targetStatusID, targetStatusName)
				if err != nil {
					return resID, resName, err
				}
				if s.store != nil {
					_ = s.store.RecordWritebackSuccess(ctx, wbKey, task.ID, task.Source, task.ExternalID, note)
					if trimmedRes := strings.TrimSpace(resID); trimmedRes != "" && trimmedRes != strings.TrimSpace(targetStatusID) {
						resolvedKey := CloseWritebackKey(task, trimmedRes, note)
						_ = s.store.RecordWritebackSuccess(ctx, resolvedKey, task.ID, task.Source, task.ExternalID, note)
					}
				}
				return resID, resName, nil
			}
		}
	}
	return "", "", fmt.Errorf("来源 %s 暂不支持远端关闭", task.Source)
}

// RemoteTaskDeleter is optionally implemented by adapters that support deleting a task on the remote platform.
type RemoteTaskDeleter interface {
	DeleteRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) error
}

// DeleteRemoteTask deletes a task on supported remote platforms (Dida365 / DingTalk->Dida365).
func (s *Syncer) DeleteRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) (bool, error) {
	if task.Source == domain.SourceLocal || strings.TrimSpace(task.ExternalID) == "" || IsPureNativeDingTalk(task) || !cfg.EffectiveFeatures().Dida365 {
		return false, nil
	}
	if task.Source != domain.SourceDida && task.Source != domain.SourceDingTalkDida {
		return false, nil
	}
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			if del, ok := a.(RemoteTaskDeleter); ok {
				if err := del.DeleteRemoteTask(ctx, cfg, task); err != nil {
					return false, err
				}
				return true, nil
			}
		}
	}
	return false, nil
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
	if !s.WillSyncRemoteTask(cfg, task) {
		return targetStatusID, targetStatusName, "", nil
	}
	if task.WritebackKey == "" {
		task.WritebackKey = canonicalTaskSyncKey(task)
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
	st, added, _ := s.syncOneWithChanges(ctx, cfg, a)
	return st, added
}

func (s *Syncer) syncOneWithChanges(ctx context.Context, cfg domain.AppSettings, a SourceAdapter) (domain.SourceStatus, []domain.Task, int) {
	release, ok := s.acquireAdapter(ctx, a.ID())
	if !ok {
		s.mu.RLock()
		prevSt, hasPrev := s.statuses[a.ID()]
		s.mu.RUnlock()
		if hasPrev {
			return prevSt, nil, 0
		}
		errMsg := ""
		if ctx != nil && ctx.Err() != nil {
			errMsg = ctx.Err().Error()
		}
		return domain.SourceStatus{ID: a.ID(), Name: a.Name(), LastError: errMsg, Reason: errMsg}, nil, 0
	}
	defer release()
	st, added, mutated := s.syncOneWithChangesLocked(ctx, cfg, a)
	s.mu.Lock()
	s.statuses[a.ID()] = st
	s.mu.Unlock()
	return st, added, mutated
}

func (s *Syncer) syncOneWithChangesLocked(ctx context.Context, cfg domain.AppSettings, a SourceAdapter) (domain.SourceStatus, []domain.Task, int) {
	st := domain.SourceStatus{ID: a.ID(), Name: a.Name()}
	fetchCtx := ctx
	var preFetchTasks []domain.Task
	hasPreFetchTasks := false
	if a.ID() == "dida365" {
		hints := getDidaSyncHints(ctx)
		if loaded, lErr := s.store.ListTasksLight(ctx); lErr == nil {
			preFetchTasks = loaded
			hasPreFetchTasks = true
			activeIDs := make(map[string]bool, len(loaded))
			knownIDs := make(map[string]bool, len(loaded))
			for _, ex := range loaded {
				if !matchesAdapter(ex.Source, "dida365") || strings.TrimSpace(ex.ExternalID) == "" {
					continue
				}
				knownIDs[ex.ExternalID] = true
				switch ex.Status {
				case domain.StatusInbox, domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusShelved:
					activeIDs[ex.ExternalID] = true
				}
			}
			hints.HasLocalSnapshot = true
			hints.ActiveExternalIDs = activeIDs
			hints.KnownExternalIDs = knownIDs
			fetchCtx = WithDidaSyncHints(ctx, hints)
		}
	}
	res, err := a.FetchOpen(fetchCtx, cfg)
	if err != nil {
		st.Ready = false
		s.mu.Lock()
		prevSt := s.statuses[a.ID()]
		if s.consecutiveErrs == nil {
			s.consecutiveErrs = map[string]int{}
		}
		s.consecutiveErrs[a.ID()]++
		fails := s.consecutiveErrs[a.ID()]
		s.mu.Unlock()
		if prevSt.LastSuccessAt != nil {
			ts := *prevSt.LastSuccessAt
			st.LastSuccessAt = &ts
		}
		if prevSt.ItemCount > 0 {
			st.ItemCount = prevSt.ItemCount
		}
		var rl *RateLimitError
		if errors.As(err, &rl) {
			secs := int(rl.RetryAfter.Round(time.Second).Seconds())
			if secs < 1 {
				secs = 1
			}
			until := rl.Until
			st.RateLimited = true
			st.RetryAfterAt = &until
			st.LastError = rl.Raw
			st.Reason = fmt.Sprintf("滴答清单触发接口限流，将在约 %d 秒后自动恢复同步（令牌正常，无需重新授权）", secs)
			st.Detail = st.Reason
			return st, nil, 0
		}
		// Tolerate a single transient network/gateway blip when the source was recently healthy
		// so one-off jitter does not flash a false "连接异常" alert in the topbar.
		if fails == 1 && prevSt.Ready && prevSt.LastSuccessAt != nil && time.Since(*prevSt.LastSuccessAt) < 3*time.Minute && isTransientSourceSyncErr(err) {
			st.Ready = true
			st.LastError = err.Error()
			st.Detail = fmt.Sprintf("最近同步成功 · %d 项未完成（偶发网络波动，将自动重试）", prevSt.ItemCount)
			return st, nil, 0
		}
		st.LastError = err.Error()
		st.Reason = err.Error()
		return st, nil, 0
	}
	mutatedCount := 0

	// Pre-load existing tasks (Yunxiao only) to:
	// 1) Protect collaboration-only split subtasks (assigned to colleagues) from polluting the user's inbox.
	// 2) Keep parent.SplitChildren status/serial/assignee fresh during normal sync ONLY when fields actually changed.
	type splitChildSnap struct {
		status       string
		serial       string
		assigneeName string
		assigneeID   string
		localTaskID  string
	}
	allParentByYXID := map[string]string{}
	collabOnlyYXIDs := map[string]bool{}
	trackedSplitLocalIDs := map[string]bool{}
	childSnapsByYXID := map[string][]splitChildSnap{}
	var existingBefore []domain.Task
	var hasExistingBefore bool
	if a.ID() == "yunxiao" {
		if loaded, lErr := s.store.ListTasksLight(ctx); lErr == nil {
			existingBefore = loaded
			hasExistingBefore = true
		}
		for _, ex := range existingBefore {
			for _, ch := range ex.SplitChildren {
				yxKey := strings.TrimSpace(ch.YunxiaoID)
				if yxKey != "" {
					allParentByYXID[yxKey] = ex.ID
					childSnapsByYXID[yxKey] = append(childSnapsByYXID[yxKey], splitChildSnap{
						status:       ch.YunxiaoStatus,
						serial:       ch.YunxiaoSerial,
						assigneeName: ch.AssigneeName,
						assigneeID:   ch.AssigneeID,
						localTaskID:  ch.LocalTaskID,
					})
				}
				if ch.LocalTaskID != "" {
					trackedSplitLocalIDs[ch.LocalTaskID] = true
				} else if yxKey != "" {
					collabOnlyYXIDs[yxKey] = true
				}
			}
		}
	}
	splitChildNeedsSync := func(yxKey, status, serial, assigneeName, assigneeID, bindLocalID string) bool {
		snaps := childSnapsByYXID[yxKey]
		if len(snaps) == 0 {
			return true
		}
		for _, sn := range snaps {
			if (bindLocalID != "" && sn.localTaskID != bindLocalID) ||
				(status != "" && sn.status != status) ||
				(serial != "" && sn.serial != serial) ||
				(assigneeName != "" && sn.assigneeName != assigneeName) ||
				(assigneeID != "" && sn.assigneeID != assigneeID) {
				return true
			}
		}
		return false
	}
	var currentYXUserID string
	if a.ID() == "yunxiao" && len(collabOnlyYXIDs) > 0 {
		if ya, ok := a.(*YunxiaoAdapter); ok {
			currentYXUserID, _ = ya.currentUser(ctx, cfg)
		}
	}

	seen := map[string]bool{}
	var newlyAdded []domain.Task
	nowSync := time.Now().UTC()
	if a.ID() == "dida365" {
		var dedupMutated int
		res.Tasks, dedupMutated = s.reconcileCrossDeviceDingTalkDuplicates(ctx, fetchCtx, cfg, a, res.Tasks)
		mutatedCount += dedupMutated
		if dedupMutated > 0 {
			hasPreFetchTasks = false
			preFetchTasks = nil
		}
	}
	if !hasExistingBefore && hasPreFetchTasks {
		existingBefore = preFetchTasks
		hasExistingBefore = true
	}
	if !hasExistingBefore {
		if loaded, lErr := s.store.ListTasksLight(ctx); lErr == nil {
			existingBefore = loaded
			hasExistingBefore = true
		}
	}
	var syncCache *syncAdapterCache
	if hasExistingBefore {
		syncCache = buildSyncAdapterCache(a.ID(), existingBefore)
	}
	for _, incoming := range res.Tasks {
		extID := strings.TrimSpace(incoming.ExternalID)
		seen[incoming.ExternalID] = true
		incSerial := extractYunxiaoSerialFromLabel(incoming.SourceLabel)
		if collabOnlyYXIDs[extID] {
			parentID := allParentByYXID[extID]
			// Check whether this colleague-assigned subtask was later reassigned to ME on Yunxiao!
			reassignedToMe := currentYXUserID != "" && strings.TrimSpace(incoming.SourceAssigneeID) != "" && strings.TrimSpace(incoming.SourceAssigneeID) == currentYXUserID
			if !reassignedToMe {
				// Still assigned to a colleague: do NOT import into user's inbox; update parent traceability only when changed.
				if splitChildNeedsSync(extID, incoming.SourceStatus, incSerial, incoming.SourceAssignee, incoming.SourceAssigneeID, "") {
					s.syncSplitChildBackToParent(ctx, parentID, extID, incoming.SourceStatus, incSerial, incoming.SourceAssignee, incoming.SourceAssigneeID, "", nowSync)
					mutatedCount++
				}
				continue
			}
			// Reassigned to ME on Yunxiao -> let upsertIncoming import it into inbox and link parent.SplitChildren[].LocalTaskID!
			created, mutated, saved, err := s.upsertIncomingDetailedWithCache(ctx, incoming, syncCache)
			if err != nil {
				st.LastError = err.Error()
			} else {
				if mutated {
					mutatedCount++
				}
				if created && saved.Status == domain.StatusInbox {
					addedCopy := saved
					if !incoming.UpdatedAt.IsZero() {
						addedCopy.UpdatedAt = incoming.UpdatedAt
					}
					newlyAdded = append(newlyAdded, addedCopy)
				}
				if splitChildNeedsSync(extID, incoming.SourceStatus, incSerial, incoming.SourceAssignee, incoming.SourceAssigneeID, saved.ID) {
					s.syncSplitChildBackToParent(ctx, parentID, extID, incoming.SourceStatus, incSerial, incoming.SourceAssignee, incoming.SourceAssigneeID, saved.ID, nowSync)
					mutatedCount++
				}
			}
			continue
		}
		created, mutated, saved, err := s.upsertIncomingDetailedWithCache(ctx, incoming, syncCache)
		if err != nil {
			st.LastError = err.Error()
		} else {
			if mutated {
				mutatedCount++
			}
			if created && saved.Status == domain.StatusInbox {
				addedCopy := saved
				if !incoming.UpdatedAt.IsZero() {
					addedCopy.UpdatedAt = incoming.UpdatedAt
				}
				newlyAdded = append(newlyAdded, addedCopy)
			}
			// Also sync fresh Yunxiao status/serial/assignee back to parent.SplitChildren when changed!
			if parentID, ok := allParentByYXID[extID]; ok && splitChildNeedsSync(extID, incoming.SourceStatus, incSerial, incoming.SourceAssignee, incoming.SourceAssigneeID, saved.ID) {
				s.syncSplitChildBackToParent(ctx, parentID, extID, incoming.SourceStatus, incSerial, incoming.SourceAssignee, incoming.SourceAssigneeID, saved.ID, nowSync)
				mutatedCount++
			}
		}
	}

	if a.ID() == "yunxiao" && len(res.Tasks) > 0 {
		if corrMut := s.correlateYunxiaoTasksToActive(ctx, res.Tasks); corrMut > 0 {
			mutatedCount += corrMut
		}
	}

	// Enforce §4.2 Table & strict source filter alignment:
	// - When res.Complete == true (no fetch errors), ANY unseen inbox task for this adapter is either closed/deleted at source
	//   OR no longer matches the user's current Settings filter (time range / inbox toggle / included or excluded lists / projects),
	//   so it MUST be reconciled out of inbox immediately (including Dida inbox<userId> tasks!).
	// - When res.Complete == false (partial network error), only reconcile projects confirmed in res.FetchedProjects
	//   (mapping inbox<userId> -> "inbox") so failed projects never lose tasks.
	var existing []domain.Task
	var listErr error
	if mutatedCount == 0 && len(newlyAdded) == 0 && syncCache != nil {
		existing = syncCache.allTasks
	} else {
		existing, listErr = s.store.ListTasksLight(ctx)
	}
	if listErr == nil {
		activeBatchIDs := map[string]bool{}
		for _, ex := range existing {
			if len(ex.Subtasks) > 0 {
				switch ex.Status {
				case domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusShelved:
					activeBatchIDs[ex.ID] = true
				}
			}
		}
		var missingActive []domain.Task
		var missingOther []domain.Task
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
			// Grace period (2 min) for freshly created or recently rebound Yunxiao split subtasks in StatusInbox
			if a.ID() == "yunxiao" && trackedSplitLocalIDs[ex.ID] && ex.Status == domain.StatusInbox && ex.LastSyncedAt == nil &&
				((!ex.CreatedAt.IsZero() && time.Since(ex.CreatedAt) < 2*time.Minute) || (!ex.UpdatedAt.IsZero() && time.Since(ex.UpdatedAt) < 2*time.Minute)) {
				continue
			}
			// Native StarHelm-created DingTalk tasks (having DingTalkAnchor) should NOT be auto-archived merely because
			// their category list/due date fell outside the user's Dida365 time-range or inbox filter when still open in Dida365.
			// When the adapter implements MissingTaskInspector (DidaAdapter), still inspect the remote task via get_task_by_id
			// so tasks completed on Dida365 / mobile / another PC are ALWAYS detected and closed (open filtered tasks return RemoteStateOpen).
			if _, hasInspector := a.(MissingTaskInspector); !hasInspector && a.ID() == "dida365" && ex.Source == domain.SourceDingTalkDida && ex.DingTalkAnchor != "" {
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
			switch ex.Status {
			case domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusShelved:
				// Keep verifying missing active tasks unless already confirmed terminally closed/deleted
				// (or already noted as reassigned while actively running/queued; idle review/paused/shelved tasks
				// with legacy reassignment notices must still be re-verified so they auto-move into 已转交!).
				isActiveExecuting := ex.Status == domain.StatusRunning || ex.Status == domain.StatusNeedsMe || ex.Status == domain.StatusQueued
				alreadyTerminalNotice := ex.SourceChanged && ((isActiveExecuting && strings.Contains(ex.SourceUpdateMsg, "已转派给")) ||
					strings.Contains(ex.SourceUpdateMsg, "已删除") ||
					strings.Contains(ex.SourceUpdateMsg, "来源侧已完成") ||
					strings.Contains(ex.SourceUpdateMsg, "已标记为「"))
				needsVerify := ex.SourceStatus == "closed_at_source" ||
					strings.Contains(ex.SourceUpdateMsg, "已完成或已删除") ||
					!alreadyTerminalNotice
				if needsVerify {
					missingActive = append(missingActive, ex)
				}
			case domain.StatusArchived:
				// Keep subtasks belonging to an active batch synced with their real remote status (e.g. 已修复/已关闭)
				if ex.ParentBatchID != "" && activeBatchIDs[ex.ParentBatchID] {
					missingActive = append(missingActive, ex)
				}
			case domain.StatusInbox:
				missingOther = append(missingOther, ex)
			case domain.StatusDone, domain.StatusFailed, domain.StatusCancelled:
				if ex.SourceStatus == "" {
					missingOther = append(missingOther, ex)
				}
			}
		}

		if insp, ok := a.(MissingTaskInspector); ok {
			// Actively verify exact remote state (up to 12 items per cycle, active tasks prioritized first,
			// with round-robin rotation across overflow so >12 missing tasks never starve permanently).
			ordered := append(missingActive, missingOther...)
			if len(ordered) > 12 {
				s.mu.Lock()
				cur := s.missingInspectCursor[a.ID()]
				if cur < 0 || cur >= len(ordered) {
					cur = 0
				}
				picked := make([]domain.Task, 0, 12)
				for k := 0; k < 12; k++ {
					picked = append(picked, ordered[(cur+k)%len(ordered)])
				}
				s.missingInspectCursor[a.ID()] = (cur + 12) % len(ordered)
				s.mu.Unlock()
				ordered = picked
			}
			sem := make(chan struct{}, 4)
			var wg sync.WaitGroup
			var inspMu sync.Mutex
			for _, ex := range ordered {
				wg.Add(1)
				sem <- struct{}{}
				go func(task domain.Task) {
					defer wg.Done()
					defer func() { <-sem }()
					info := insp.InspectMissingTask(fetchCtx, cfg, task)
					parentID := allParentByYXID[strings.TrimSpace(task.ExternalID)]
					changed := s.applyRemoteInspection(ctx, task.ID, a.Name(), info, parentID)
					if changed {
						inspMu.Lock()
						mutatedCount++
						inspMu.Unlock()
					}
				}(ex)
			}
			wg.Wait()
		} else {
			for _, ex := range append(missingActive, missingOther...) {
				if s.handleSourceClosed(ctx, ex.ID, a.Name()) {
					mutatedCount++
				}
			}
		}
	}

	s.mu.Lock()
	if s.consecutiveErrs != nil {
		s.consecutiveErrs[a.ID()] = 0
	}
	s.mu.Unlock()

	now := time.Now().UTC()
	st.Ready = true
	st.LastSuccessAt = &now
	st.ItemCount = len(res.Tasks)
	if res.Complete {
		st.Detail = fmt.Sprintf("最近同步成功 · %d 项未完成", len(res.Tasks))
	} else {
		st.Detail = fmt.Sprintf("部分项目同步异常 · 已获取 %d 项（未触发误归档）", len(res.Tasks))
	}
	return st, newlyAdded, mutatedCount
}

func isTransientSourceSyncErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, authOrCfg := range []string{
		"401", "403", "unauthorized", "forbidden",
		"invalid token", "token expired", "令牌", "未授权",
		"尚未配置", "未配置", "未返回 organizationid",
	} {
		if strings.Contains(low, authOrCfg) {
			return false
		}
	}
	if isTransientMCPTransportErr(err) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	for _, needle := range []string{
		"context deadline exceeded",
		"timeout",
		"timed out",
		"temporarily unavailable",
		"no such host",
		"connection refused",
		"network is unreachable",
		"http 500",
		"http 502",
		"http 503",
		"http 504",
		"bad gateway",
		"service unavailable",
		"gateway timeout",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func isExplicitReopenSourceStatus(name, id string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	sid := strings.ToLower(strings.TrimSpace(id))
	return sid == "30" ||
		strings.Contains(n, "再次打开") ||
		strings.Contains(n, "重新打开") ||
		strings.Contains(n, "重开") ||
		strings.Contains(n, "reopen")
}

// canSafelyDropDuplicateTask reports whether a losing duplicate task has no local agent execution,
// checkpoints, split children, or workspace work that would be lost by merging it into the canonical winner.
func canSafelyDropDuplicateTask(t *domain.Task) bool {
	if t == nil {
		return true
	}
	// Only auto-drop untouched inbox duplicates; never drop tasks the user has already started, reviewed, or closed.
	if t.Status != domain.StatusInbox {
		return false
	}
	if len(t.SplitChildren) > 0 || len(t.Subtasks) > 0 || t.ActiveCheckpoint != nil || len(t.Steps) > 0 || strings.TrimSpace(t.SessionID) != "" {
		return false
	}
	return true
}

func mergeRichLocalTaskFields(dst *domain.Task, src domain.Task) bool {
	changed := false
	if dst.DingTalkConvType == "" && src.DingTalkConvType != "" {
		dst.DingTalkConvType = src.DingTalkConvType
		changed = true
	}
	if dst.DingTalkSenderID == "" && src.DingTalkSenderID != "" {
		dst.DingTalkSenderID = src.DingTalkSenderID
		changed = true
	}
	if dst.DingTalkAnchor == "" && src.DingTalkAnchor != "" {
		dst.DingTalkAnchor = src.DingTalkAnchor
		changed = true
	}
	if !dst.Pinned && src.Pinned {
		dst.Pinned = true
		changed = true
	}
	if !dst.Starred && src.Starred {
		dst.Starred = true
		changed = true
	}
	if len(src.LinkedContexts) > 0 {
		for _, lc := range src.LinkedContexts {
			if added, updated := UpsertLinkedContext(dst, lc); added || updated {
				changed = true
			}
		}
	}
	if len(src.SourceMedia) > 0 {
		mergedMedia := MergeSourceMedia(dst.SourceMedia, src.SourceMedia)
		if len(mergedMedia) != len(dst.SourceMedia) {
			dst.SourceMedia = mergedMedia
			changed = true
		}
	}
	if len(src.Comments) > 0 {
		existingSet := map[string]bool{}
		for _, c := range dst.Comments {
			if c.SourceMsgID != "" {
				existingSet["msg:"+c.SourceMsgID] = true
			}
			existingSet["txt:"+strings.TrimSpace(c.Content)] = true
		}
		for _, c := range src.Comments {
			if c.SourceMsgID != "" && existingSet["msg:"+c.SourceMsgID] {
				continue
			}
			if existingSet["txt:"+strings.TrimSpace(c.Content)] {
				continue
			}
			dst.Comments = append(dst.Comments, c)
			changed = true
		}
	}
	return changed
}

// reconcileCrossDeviceDingTalkDuplicates deduplicates open DingTalk-origin tasks returned from Dida365
// when two StarHelm devices simultaneously created Dida tasks for the same message or tight 90s burst.
// Every device independently elects the lexicographically smallest ExternalID (earliest Dida ObjectId)
// as the canonical winner so all devices converge cleanly without ever deleting the winner.
func (s *Syncer) reconcileCrossDeviceDingTalkDuplicates(
	ctx context.Context,
	fetchCtx context.Context,
	cfg domain.AppSettings,
	a SourceAdapter,
	tasks []domain.Task,
) ([]domain.Task, int) {
	if len(tasks) < 2 {
		return tasks, 0
	}
	dtIndices := make([]int, 0, len(tasks))
	for i := range tasks {
		if tasks[i].Source == domain.SourceDingTalkDida && tasks[i].Status == domain.StatusInbox && strings.TrimSpace(tasks[i].ExternalID) != "" {
			dtIndices = append(dtIndices, i)
		}
	}
	if len(dtIndices) < 2 {
		return tasks, 0
	}
	// Union-Find over duplicate pairs within this Dida365 open batch.
	parent := make([]int, len(dtIndices))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(x, y int) {
		rx, ry := find(x), find(y)
		if rx != ry {
			if CrossDeviceCanonicalExternalIDLess(tasks[dtIndices[ry]].ExternalID, tasks[dtIndices[rx]].ExternalID) {
				parent[rx] = ry
			} else {
				parent[ry] = rx
			}
		}
	}
	// Pre-extract (cid, msgID, refTime) once in O(M), deduplicate exact msgID in O(M),
	// and bucket remaining tasks by cid sorted by refTime with a 90s sliding window (O(M log M)).
	type dtMeta struct {
		cidLow     string
		msgLow     string
		refTime    time.Time
		hasRefTime bool
	}
	meta := make([]dtMeta, len(dtIndices))
	byMsgID := make(map[string][]int, len(dtIndices))
	byCID := make(map[string][]int)
	for k, idx := range dtIndices {
		cid, msgID := ExtractDingTalkAnchor(tasks[idx])
		cidLow := strings.ToLower(cid)
		msgLow := strings.ToLower(msgID)
		refTime, hasRef := crossDeviceTaskRefTime(tasks[idx])
		meta[k] = dtMeta{
			cidLow:     cidLow,
			msgLow:     msgLow,
			refTime:    refTime,
			hasRefTime: hasRef,
		}
		if msgLow != "" {
			for _, prevK := range byMsgID[msgLow] {
				if cidLow == "" || meta[prevK].cidLow == "" || cidLow == meta[prevK].cidLow {
					union(prevK, k)
				}
			}
			byMsgID[msgLow] = append(byMsgID[msgLow], k)
		}
		if cidLow != "" && hasRef {
			byCID[cidLow] = append(byCID[cidLow], k)
		}
	}
	for _, bucket := range byCID {
		if len(bucket) < 2 {
			continue
		}
		sort.Slice(bucket, func(i, j int) bool {
			return meta[bucket[i]].refTime.Before(meta[bucket[j]].refTime)
		})
		for aIdx := 0; aIdx < len(bucket); aIdx++ {
			ka := bucket[aIdx]
			ta := meta[ka].refTime
			for bIdx := aIdx + 1; bIdx < len(bucket); bIdx++ {
				kb := bucket[bIdx]
				if meta[kb].refTime.Sub(ta) > 90*time.Second {
					break
				}
				if find(ka) == find(kb) {
					continue
				}
				if isDup, _ := IsCrossDeviceDingTalkDuplicate(tasks[dtIndices[ka]], tasks[dtIndices[kb]]); isDup {
					union(ka, kb)
				}
			}
		}
	}

	clusters := map[int][]int{}
	for i := range dtIndices {
		root := find(i)
		clusters[root] = append(clusters[root], dtIndices[i])
	}

	loserToWinner := map[int]int{}
	for _, idxs := range clusters {
		if len(idxs) < 2 {
			continue
		}
		// Pick the globally deterministic canonical winner: smallest Dida ExternalID (earliest Mongo ObjectId).
		winnerIdx := idxs[0]
		for _, idx := range idxs[1:] {
			if CrossDeviceCanonicalExternalIDLess(tasks[idx].ExternalID, tasks[winnerIdx].ExternalID) {
				winnerIdx = idx
			}
		}
		for _, idx := range idxs {
			if idx != winnerIdx {
				loserToWinner[idx] = winnerIdx
			}
		}
	}
	if len(loserToWinner) == 0 {
		return tasks, 0
	}

	// Pre-pass: carry any remote media from losing Dida duplicates onto the winner before building kept slice.
	for loserIdx, winnerIdx := range loserToWinner {
		if len(tasks[loserIdx].SourceMedia) > 0 {
			tasks[winnerIdx].SourceMedia = MergeSourceMedia(tasks[winnerIdx].SourceMedia, tasks[loserIdx].SourceMedia)
		}
	}

	mutated := 0
	kept := make([]domain.Task, 0, len(tasks)-len(loserToWinner))
	type remoteDeleteJob struct {
		loser  domain.Task
		winner domain.Task
	}
	var remoteDeletes []remoteDeleteJob

	for i, t := range tasks {
		winnerIdx, isLoser := loserToWinner[i]
		if !isLoser {
			kept = append(kept, t)
			continue
		}
		winner := tasks[winnerIdx]

		// Reconcile local SQLite state for this loser/winner pair safely.
		loserLocal, _ := s.store.FindByExternalID(ctx, domain.SourceDingTalkDida, t.ExternalID)
		winnerLocal, _ := s.store.FindByExternalID(ctx, domain.SourceDingTalkDida, winner.ExternalID)

		if loserLocal != nil && !canSafelyDropDuplicateTask(loserLocal) {
			// User is already actively running an agent or split workflow on the loser locally -> keep it untouched!
			kept = append(kept, t)
			continue
		}

		if loserLocal != nil && winnerLocal == nil {
			// Seamlessly rebind our local dt_* row from loser ExternalID -> canonical winner ExternalID!
			rebound, rErr := s.store.UpdateTask(ctx, loserLocal.ID, func(cur *domain.Task) (bool, error) {
				cur.ExternalID = winner.ExternalID
				if winner.SourceProjectID != "" {
					cur.SourceProjectID = winner.SourceProjectID
				}
				if winner.SourceURL != "" {
					cur.SourceURL = winner.SourceURL
				}
				return true, nil
			})
			if rErr == nil && rebound != nil {
				mutated++
				remoteDeletes = append(remoteDeletes, remoteDeleteJob{loser: t, winner: winner})
				continue
			}
			// If unique race occurred (winnerLocal inserted concurrently), reload winnerLocal and fall through.
			winnerLocal, _ = s.store.FindByExternalID(ctx, domain.SourceDingTalkDida, winner.ExternalID)
		}

		if loserLocal != nil && winnerLocal != nil && loserLocal.ID != winnerLocal.ID {
			loserSnap := *loserLocal
			// Never emit a global sync tombstone when dropping a duplicate loser that shares the
			// winner's DingTalk sync_key — otherwise remote peers would delete the surviving winner!
			_, _, delErr := s.store.DeleteTask(ctx, loserLocal.ID, false, func(latest *domain.Task) error {
				if !canSafelyDropDuplicateTask(latest) {
					return errors.New("task became active")
				}
				return nil
			})
			if delErr != nil {
				kept = append(kept, t)
				continue
			}
			if loserSnap.ExternalID != "" && loserSnap.ExternalID != winnerLocal.ExternalID {
				_ = s.store.RecordLocalExternalDeleteTombstone(ctx, loserSnap.Source, loserSnap.ExternalID)
			}
			_, _ = s.store.UpdateTask(ctx, winnerLocal.ID, func(cur *domain.Task) (bool, error) {
				return mergeRichLocalTaskFields(cur, loserSnap), nil
			})
			mutated++
		}
		remoteDeletes = append(remoteDeletes, remoteDeleteJob{loser: t, winner: winner})
	}

	// Best-effort cleanup of duplicate losing tasks on Dida365 when two-way sync is enabled.
	if cfg.DidaTwoWaySync && len(remoteDeletes) > 0 {
		if del, ok := a.(RemoteTaskDeleter); ok {
			for _, job := range remoteDeletes {
				dCtx, cancel := context.WithTimeout(fetchCtx, 6*time.Second)
				_ = del.DeleteRemoteTask(dCtx, cfg, job.loser)
				cancel()
			}
		}
	}

	return kept, mutated
}

func (s *Syncer) isTaskSyncTombstoned(ctx context.Context, inc domain.Task) bool {
	seen := map[string]bool{}
	checkKey := func(k string) bool {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			return false
		}
		seen[k] = true
		if tb, err := s.store.IsSyncTombstoned(ctx, "task", k); err == nil && tb {
			return true
		}
		if canon, err := s.store.ResolveCanonicalSyncKey(ctx, k); err == nil && canon != "" && !seen[canon] {
			seen[canon] = true
			if tb, tErr := s.store.IsSyncTombstoned(ctx, "task", canon); tErr == nil && tb {
				return true
			}
		}
		return false
	}

	if checkKey(store.ComputeTaskSyncKey(inc)) {
		return true
	}
	ext := strings.TrimSpace(inc.ExternalID)
	if (inc.Source == domain.SourceDingTalkDida || inc.Source == domain.SourceDida) && ext != "" && !strings.HasPrefix(ext, "dingtalk:") {
		if checkKey("dida365:" + ext) {
			return true
		}
	}
	if anchor := strings.TrimSpace(inc.DingTalkAnchor); anchor != "" {
		if !strings.HasPrefix(anchor, "dingtalk:") {
			anchor = "dingtalk:" + anchor
		}
		if checkKey(anchor) {
			return true
		}
	}
	return false
}

type syncAdapterCache struct {
	existingByExtID map[string]*domain.Task
	openLocalDT     []domain.Task
	hasOpenLocalDT  bool
	parentActive    map[string]bool
	allTasks        []domain.Task
	allTaskIdx      map[string]int
}

func syncExtCacheKey(src domain.SourceKind, extID string) string {
	return string(src) + "\x00" + extID
}

func buildSyncAdapterCache(adapterID string, tasks []domain.Task) *syncAdapterCache {
	c := &syncAdapterCache{
		existingByExtID: make(map[string]*domain.Task, len(tasks)),
		hasOpenLocalDT:  true,
		parentActive:    make(map[string]bool),
		allTasks:        append([]domain.Task(nil), tasks...),
		allTaskIdx:      make(map[string]int, len(tasks)),
	}
	for i := range c.allTasks {
		ex := c.allTasks[i]
		c.allTaskIdx[ex.ID] = i
		if ex.ExternalID != "" && matchesAdapter(ex.Source, adapterID) {
			cp := ex
			c.existingByExtID[syncExtCacheKey(ex.Source, ex.ExternalID)] = &cp
		}
		if ex.Source == domain.SourceDingTalkDida && ex.Status != domain.StatusArchived && ex.Status != domain.StatusCancelled {
			c.openLocalDT = append(c.openLocalDT, ex)
		}
		switch ex.Status {
		case domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusShelved:
			c.parentActive[ex.ID] = true
		}
	}
	return c
}

func (c *syncAdapterCache) findExisting(src domain.SourceKind, extID string) *domain.Task {
	if c == nil || extID == "" {
		return nil
	}
	if t, ok := c.existingByExtID[syncExtCacheKey(src, extID)]; ok && t != nil {
		cp := *t
		return &cp
	}
	if src == domain.SourceDida || src == domain.SourceDingTalkDida {
		alt := domain.SourceDingTalkDida
		if src == domain.SourceDingTalkDida {
			alt = domain.SourceDida
		}
		if t, ok := c.existingByExtID[syncExtCacheKey(alt, extID)]; ok && t != nil {
			cp := *t
			return &cp
		}
	}
	return nil
}

func (c *syncAdapterCache) put(t domain.Task) {
	if c == nil {
		return
	}
	if t.ExternalID != "" {
		cp := t
		c.existingByExtID[syncExtCacheKey(t.Source, t.ExternalID)] = &cp
	}
	switch t.Status {
	case domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusShelved:
		c.parentActive[t.ID] = true
	default:
		delete(c.parentActive, t.ID)
	}
	if idx, ok := c.allTaskIdx[t.ID]; ok && idx >= 0 && idx < len(c.allTasks) {
		c.allTasks[idx] = t
	} else {
		c.allTaskIdx[t.ID] = len(c.allTasks)
		c.allTasks = append(c.allTasks, t)
	}
	if t.Source == domain.SourceDingTalkDida {
		updated := false
		for i := range c.openLocalDT {
			if c.openLocalDT[i].ID == t.ID {
				if t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
					c.openLocalDT = append(c.openLocalDT[:i], c.openLocalDT[i+1:]...)
				} else {
					c.openLocalDT[i] = t
				}
				updated = true
				break
			}
		}
		if !updated && t.Status != domain.StatusArchived && t.Status != domain.StatusCancelled {
			c.openLocalDT = append(c.openLocalDT, t)
		}
	}
}

type taskFieldClockCache struct {
	syncKey     string
	batchLoaded bool
	clocks      map[string]string
}

func (fc *taskFieldClockCache) get(ctx context.Context, st *store.Store, syncKey, field string) string {
	if st == nil || syncKey == "" || field == "" {
		return ""
	}
	if fc.clocks == nil || fc.syncKey != syncKey {
		fc.syncKey = syncKey
		fc.batchLoaded = false
		fc.clocks = nil
		if bl, ok := any(st).(interface {
			GetTaskFieldClocks(context.Context, string) (map[string]string, error)
		}); ok {
			if m, err := bl.GetTaskFieldClocks(ctx, syncKey); err == nil {
				if m == nil {
					m = map[string]string{}
				}
				fc.clocks = m
				fc.batchLoaded = true
			}
		}
		if !fc.batchLoaded {
			fc.clocks = map[string]string{}
		}
	}
	if fc.batchLoaded {
		return fc.clocks[field]
	}
	if v, seen := fc.clocks[field]; seen {
		return v
	}
	hlc, err := st.GetFieldClock(ctx, "task", syncKey, field)
	if err != nil {
		hlc = ""
	}
	fc.clocks[field] = hlc
	return hlc
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func taskFieldsEqual(a, b []domain.TaskField) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sourceMediaSlicesEqual(a, b []domain.SourceMedia) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func hostSubtaskTitleDiffers(cur *domain.Task, newTitle string) bool {
	for i := range cur.Subtasks {
		if cur.Subtasks[i].IsHost || strings.TrimSpace(cur.Subtasks[i].TaskID) == cur.ID {
			if cur.Subtasks[i].Title != newTitle {
				return true
			}
		}
	}
	return false
}

// incomingNeedsWriteTx performs a fast read-only check before opening a SQLite write transaction in upsertIncomingDetailed.
// When all effective incoming fields are identical to existing and no status transition/reopen/banner cleanup applies,
// it returns false so unchanged tasks skip UpdateTask, JSON snapshot marshaling, and N+1 field-clock queries.
func (s *Syncer) incomingNeedsWriteTx(
	ctx context.Context,
	cur *domain.Task,
	inc domain.Task,
	now time.Time,
	parentBatchActive bool,
	clocks *taskFieldClockCache,
) bool {
	if cur == nil || cur.LastSyncedAt == nil {
		return true
	}
	if cur.Status == domain.StatusDone && cur.CompletedAt == nil {
		return true
	}
	if cur.Source != inc.Source ||
		cur.SourceLabel != inc.SourceLabel ||
		cur.SourceProject != inc.SourceProject ||
		cur.SourceProjectID != inc.SourceProjectID ||
		cur.SourceOrgID != inc.SourceOrgID ||
		cur.SourceURL != inc.SourceURL {
		return true
	}
	if (inc.SourceWorkItemTypeID != "" && cur.SourceWorkItemTypeID != inc.SourceWorkItemTypeID) ||
		(inc.SourceRequester != "" && cur.SourceRequester != inc.SourceRequester) ||
		(inc.SourceChannel != "" && cur.SourceChannel != inc.SourceChannel) ||
		(inc.SourceCreatedAt != "" && cur.SourceCreatedAt != inc.SourceCreatedAt) ||
		(inc.SourceCategory != "" && cur.SourceCategory != inc.SourceCategory) ||
		(inc.DingTalkAnchor != "" && cur.DingTalkAnchor != inc.DingTalkAnchor) ||
		(inc.DingTalkCat != "" && cur.DingTalkCat != inc.DingTalkCat) {
		return true
	}
	if len(inc.SourceMedia) > 0 && !sourceMediaSlicesEqual(cur.SourceMedia, MergeSourceMedia(cur.SourceMedia, inc.SourceMedia)) {
		return true
	}
	if cur.SourceChanged && isStaleCrossMidnightDueNotice(cur.SourceUpdateMsg, *cur, now) {
		return true
	}

	incStatus := inc.Status
	if incStatus == "" {
		incStatus = domain.StatusInbox
	}
	if cur.Status == domain.StatusArchived {
		lastEvtWasReassigned := len(cur.SourceEvents) > 0 && cur.SourceEvents[len(cur.SourceEvents)-1].Kind == string(RemoteStateReassigned)
		incAssignee := strings.TrimSpace(inc.SourceAssignee)
		incAssigneeID := strings.TrimSpace(inc.SourceAssigneeID)
		assigneeSwitchedBack := (strings.TrimSpace(cur.SourceAssignee) != "" && incAssignee != "" && !strings.EqualFold(strings.TrimSpace(cur.SourceAssignee), incAssignee)) ||
			(strings.TrimSpace(cur.SourceAssigneeID) != "" && incAssigneeID != "" && !strings.EqualFold(strings.TrimSpace(cur.SourceAssigneeID), incAssigneeID))
		wasHandedOff := strings.TrimSpace(cur.HandedOffTo) != "" ||
			strings.Contains(cur.SourceUpdateMsg, "已转派") ||
			lastEvtWasReassigned ||
			assigneeSwitchedBack
		if cur.ParentBatchID == "" && incStatus == domain.StatusInbox && (!cur.ManuallyArchived || wasHandedOff) {
			return true
		}
	}
	if incStatus == domain.StatusInbox && (strings.TrimSpace(cur.HandedOffTo) != "" || strings.Contains(cur.SourceUpdateMsg, "已转派")) {
		return true
	}
	if cur.Status == domain.StatusInbox && !cur.ManuallyReopened && (incStatus == domain.StatusDone || incStatus == domain.StatusCancelled) {
		return true
	}
	if cur.Status == domain.StatusFailed && incStatus == domain.StatusInbox {
		alreadyReopenFlagged := cur.SourceChanged && strings.Contains(cur.SourceUpdateMsg, "远端已重新打开")
		if !alreadyReopenFlagged && !cur.SourceChanged {
			prevSrcStatus := strings.TrimSpace(cur.SourceStatus)
			prevSrcStatusID := strings.TrimSpace(cur.SourceStatusID)
			prevWasClosed := prevSrcStatus == "closed_at_source" ||
				strings.Contains(prevSrcStatus, "完成") || strings.Contains(prevSrcStatus, "修复") ||
				strings.Contains(prevSrcStatus, "关闭") || strings.Contains(prevSrcStatus, "取消") ||
				strings.Contains(prevSrcStatus, "放弃") || strings.Contains(prevSrcStatus, "删除") ||
				prevSrcStatusID == "completed" || prevSrcStatusID == "done" || prevSrcStatusID == "29" || prevSrcStatusID == "deleted"
			if prevWasClosed && (strings.TrimSpace(inc.SourceStatus) != prevSrcStatus || (inc.SourceStatusID != "" && inc.SourceStatusID != prevSrcStatusID)) {
				return true
			}
		}
	}

	statusDiff := cur.SourceStatus != inc.SourceStatus || (inc.SourceStatusID != "" && cur.SourceStatusID != inc.SourceStatusID)
	assigneeDiff := (inc.SourceAssignee != "" && cur.SourceAssignee != inc.SourceAssignee) ||
		(inc.SourceAssigneeID != "" && cur.SourceAssigneeID != inc.SourceAssigneeID)
	titleDiff := cur.Title != inc.Title || hostSubtaskTitleDiffers(cur, inc.Title)
	descDiff := cur.Description != inc.Description || !taskFieldsEqual(cur.Fields, inc.Fields)
	startDiff := (inc.StartAt != "" || inc.Source == domain.SourceDida || inc.Source == domain.SourceDingTalkDida) &&
		cur.StartAt != inc.StartAt &&
		!(inc.Source == domain.SourceYunxiao && strings.TrimSpace(inc.StartAt) == "" && strings.TrimSpace(cur.StartAt) != "")
	dueDiff := cur.DueAt != inc.DueAt &&
		!(inc.Source == domain.SourceYunxiao && strings.TrimSpace(inc.DueAt) == "" && strings.TrimSpace(cur.DueAt) != "")
	priorityDiff := cur.Priority != inc.Priority &&
		!(inc.Source == domain.SourceYunxiao && inc.Priority == 0 && cur.Priority != 0)
	tagsDiff := len(inc.Tags) > 0 && !stringSlicesEqual(cur.Tags, inc.Tags)
	progressDiff := inc.Progress > 0 && cur.Progress != inc.Progress
	latestProgDiff := inc.LatestProgress != "" && cur.LatestProgress != inc.LatestProgress &&
		(!isStaleIncomingProgress(*cur, inc.LatestProgress) || cur.LatestProgress == "")
	isClosedForReopen := cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled || (cur.Status == domain.StatusArchived && cur.ParentBatchID != "" && !parentBatchActive)
	closedCouldReopen := isClosedForReopen && incStatus == domain.StatusInbox

	if !statusDiff && !assigneeDiff && !titleDiff && !descDiff && !startDiff && !dueDiff &&
		!priorityDiff && !tagsDiff && !progressDiff && !latestProgDiff && !closedCouldReopen {
		return false
	}

	isDidaIncoming := inc.Source == domain.SourceDida || inc.Source == domain.SourceDingTalkDida
	isRemoteGuardSource := isDidaIncoming || inc.Source == domain.SourceYunxiao
	remoteModAt := inc.UpdatedAt
	taskSyncKey := fallbackStr(strings.TrimSpace(cur.SyncKey), store.ComputeTaskSyncKey(*cur))

	checkClockNewer := func(field string) (newer bool, hasClock bool) {
		if !isRemoteGuardSource || remoteModAt.IsZero() {
			return false, false
		}
		if hlc := clocks.get(ctx, s.store, taskSyncKey, field); hlc != "" {
			if clockTS, ok := parseSyncHLCTime(hlc); ok {
				return clockTS.After(remoteModAt.Add(5 * time.Second)), true
			}
		}
		return false, false
	}
	isClockNewer := func(field string) bool {
		newer, _ := checkClockNewer(field)
		return newer
	}
	isFieldNewer := func(field string) bool {
		if newer, hasClock := checkClockNewer(field); hasClock {
			return newer
		}
		if !isRemoteGuardSource || remoteModAt.IsZero() {
			return false
		}
		if !cur.UpdatedAt.IsZero() && now.Sub(cur.UpdatedAt) >= 0 && now.Sub(cur.UpdatedAt) < 45*time.Second &&
			cur.UpdatedAt.After(remoteModAt.Add(5*time.Second)) {
			return true
		}
		return false
	}
	isTagsNewer := func() bool {
		if isFieldNewer("tags") {
			return true
		}
		if !isRemoteGuardSource || remoteModAt.IsZero() {
			return false
		}
		seenTag := make(map[string]bool, len(cur.Tags)+len(inc.Tags))
		for _, tg := range append(append([]string(nil), cur.Tags...), inc.Tags...) {
			tg = strings.TrimSpace(tg)
			if tg == "" || seenTag[tg] {
				continue
			}
			seenTag[tg] = true
			if hlc := clocks.get(ctx, s.store, taskSyncKey, "tags:item:"+tg); hlc != "" {
				if clockTS, ok := parseSyncHLCTime(hlc); ok && clockTS.After(remoteModAt.Add(5*time.Second)) {
					return true
				}
			}
		}
		return false
	}

	staleClosedRemote := false
	if closedCouldReopen && isRemoteGuardSource {
		var closedAt time.Time
		if cur.CompletedAt != nil && cur.CompletedAt.After(closedAt) {
			closedAt = *cur.CompletedAt
		}
		if cur.EndedAt != nil && cur.EndedAt.After(closedAt) {
			closedAt = *cur.EndedAt
		}
		if hlc := clocks.get(ctx, s.store, taskSyncKey, "lifecycle_bundle"); hlc != "" {
			if clockTS, ok := parseSyncHLCTime(hlc); ok && clockTS.After(closedAt) {
				closedAt = clockTS
			}
		}
		if !remoteModAt.IsZero() && !closedAt.IsZero() && !remoteModAt.After(closedAt.Add(5*time.Second)) {
			staleClosedRemote = true
		} else if isDidaIncoming && cur.WritebackStatus != domain.WritebackSucceeded && cur.ParentBatchID == "" {
			staleClosedRemote = true
		} else if inc.Source == domain.SourceYunxiao && cur.WritebackStatus != domain.WritebackSucceeded && cur.ParentBatchID == "" &&
			!remoteModAt.IsZero() && !isExplicitReopenSourceStatus(inc.SourceStatus, inc.SourceStatusID) {
			staleClosedRemote = true
		}
	}

	justClosedGrace := isClosedForReopen &&
		cur.CompletedAt != nil && now.Sub(*cur.CompletedAt) >= 0 && now.Sub(*cur.CompletedAt) < 30*time.Second &&
		!isExplicitReopenSourceStatus(inc.SourceStatus, inc.SourceStatusID)
	justHandedOffGrace := cur.Status == domain.StatusArchived &&
		strings.TrimSpace(cur.HandedOffTo) != "" &&
		cur.HandedOffAt != nil && now.Sub(*cur.HandedOffAt) >= 0 && now.Sub(*cur.HandedOffAt) < 45*time.Second

	if closedCouldReopen && !staleClosedRemote {
		prevSrcStatus := strings.TrimSpace(cur.SourceStatus)
		prevSrcStatusID := strings.TrimSpace(cur.SourceStatusID)
		prevWasClosed := prevSrcStatus == "closed_at_source" ||
			strings.Contains(prevSrcStatus, "完成") || strings.Contains(prevSrcStatus, "修复") ||
			strings.Contains(prevSrcStatus, "关闭") || strings.Contains(prevSrcStatus, "取消") ||
			strings.Contains(prevSrcStatus, "放弃") || strings.Contains(prevSrcStatus, "删除") ||
			prevSrcStatusID == "completed" || prevSrcStatusID == "done" || prevSrcStatusID == "29" || prevSrcStatusID == "deleted"
		remoteWasClosedByUs := cur.WritebackStatus == domain.WritebackSucceeded || cur.ParentBatchID != ""
		statusReopened := prevWasClosed && remoteWasClosedByUs && !justClosedGrace &&
			(strings.TrimSpace(inc.SourceStatus) != prevSrcStatus || (inc.SourceStatusID != "" && inc.SourceStatusID != prevSrcStatusID))
		alreadyFlaggedReopen := cur.SourceChanged && strings.Contains(cur.SourceUpdateMsg, "远端已重新打开")
		explicitReopen := isExplicitReopenSourceStatus(inc.SourceStatus, inc.SourceStatusID) &&
			(!isExplicitReopenSourceStatus(prevSrcStatus, prevSrcStatusID) || cur.ParentBatchID != "" || alreadyFlaggedReopen)
		if statusReopened || alreadyFlaggedReopen || explicitReopen {
			return true
		}
	}
	if statusDiff && !justClosedGrace && !staleClosedRemote && !isClockNewer("source_status") {
		return true
	}
	if assigneeDiff && !justHandedOffGrace && !staleClosedRemote && !isClockNewer("source_assignee") {
		return true
	}
	if titleDiff && !staleClosedRemote && !isFieldNewer("title") {
		return true
	}
	if descDiff && !staleClosedRemote && !isFieldNewer("description") {
		return true
	}
	if startDiff && !staleClosedRemote && !isFieldNewer("start_at") && !isFieldNewer("due_at") {
		return true
	}
	if dueDiff && !staleClosedRemote && !isFieldNewer("due_at") {
		return true
	}
	if priorityDiff && !staleClosedRemote && !isFieldNewer("priority") {
		return true
	}
	if tagsDiff && !staleClosedRemote && !isTagsNewer() {
		return true
	}
	if progressDiff && !staleClosedRemote && !isFieldNewer("progress") {
		return true
	}
	if latestProgDiff && !staleClosedRemote {
		return true
	}
	_ = parentBatchActive
	return false
}

func (s *Syncer) upsertIncoming(ctx context.Context, inc domain.Task) (bool, domain.Task, error) {
	created, _, saved, err := s.upsertIncomingDetailed(ctx, inc)
	return created, saved, err
}

func (s *Syncer) upsertIncomingDetailed(ctx context.Context, inc domain.Task) (bool, bool, domain.Task, error) {
	return s.upsertIncomingDetailedWithCache(ctx, inc, nil)
}

func (s *Syncer) upsertIncomingDetailedWithCache(ctx context.Context, inc domain.Task, cache *syncAdapterCache) (bool, bool, domain.Task, error) {
	var existing *domain.Task
	var err error
	if cache != nil {
		existing = cache.findExisting(inc.Source, inc.ExternalID)
	} else {
		existing, err = s.store.FindByExternalID(ctx, inc.Source, inc.ExternalID)
		if err != nil {
			return false, false, domain.Task{}, err
		}
	}
	now := time.Now().UTC()
	if existing == nil {
		if inc.Source != domain.SourceLocal {
			if strings.TrimSpace(inc.ExternalID) != "" {
				if deleted, dErr := s.store.IsExternalTaskDeleted(ctx, inc.Source, inc.ExternalID); dErr == nil && deleted {
					return false, false, domain.Task{}, nil
				}
			}
			if s.isTaskSyncTombstoned(ctx, inc) {
				return false, false, domain.Task{}, nil
			}
		}
		// Cross-device / async-mirror rebind guard: before inserting a new `tsk_*` DingTalk task from Dida365,
		// check whether a local open DingTalk task already represents this exact message anchor or 90s burst
		// (for example, created locally seconds ago while Dida365 mirroring was in flight).
		if inc.Source == domain.SourceDingTalkDida && strings.TrimSpace(inc.DingTalkAnchor) != "" && !strings.HasPrefix(strings.TrimSpace(inc.ExternalID), "dingtalk:") {
			var openLocalDT []domain.Task
			loadedOpenDT := false
			if cache != nil && cache.hasOpenLocalDT {
				openLocalDT = cache.openLocalDT
				loadedOpenDT = true
			} else if localAll, lErr := s.store.ListTasksLight(ctx); lErr == nil {
				for _, lt := range localAll {
					if lt.Source != domain.SourceDingTalkDida {
						continue
					}
					if lt.Status == domain.StatusArchived || lt.Status == domain.StatusCancelled {
						continue
					}
					openLocalDT = append(openLocalDT, lt)
				}
				loadedOpenDT = true
			}
			if loadedOpenDT {
				if matched, _ := FindCrossDeviceDingTalkMatch(inc, openLocalDT); matched != nil {
					if strings.HasPrefix(strings.TrimSpace(matched.ExternalID), "dingtalk:") {
						// Local dt_* task hasn't received its Dida365 externalId yet -> bind it directly!
						if rebound, rErr := s.store.UpdateTask(ctx, matched.ID, func(cur *domain.Task) (bool, error) {
							cur.ExternalID = inc.ExternalID
							if inc.SourceProjectID != "" {
								cur.SourceProjectID = inc.SourceProjectID
							}
							if inc.SourceURL != "" {
								cur.SourceURL = inc.SourceURL
							}
							return true, nil
						}); rErr == nil && rebound != nil {
							existing = rebound
							cache.put(*rebound)
						}
					} else if CrossDeviceCanonicalExternalIDLess(matched.ExternalID, inc.ExternalID) {
						// Local task already holds an earlier canonical Dida ExternalID for this same message/burst;
						// suppress creating a duplicate local row (remote cleanup handled in reconcile pass).
						return false, false, *matched, nil
					}
				}
			}
		}
	}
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
			return false, false, domain.Task{}, err
		}
		cache.put(inc)
		return true, true, inc, nil
	}

	parentBatchActive := false
	if existing.Status == domain.StatusArchived && strings.TrimSpace(existing.ParentBatchID) != "" {
		if cache != nil {
			parentBatchActive = cache.parentActive[existing.ParentBatchID]
		} else if parent, pErr := s.store.GetTask(ctx, existing.ParentBatchID); pErr == nil && parent != nil {
			switch parent.Status {
			case domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusShelved:
				parentBatchActive = true
			}
		}
	}

	var clockCache taskFieldClockCache
	if !s.incomingNeedsWriteTx(ctx, existing, inc, now, parentBatchActive, &clockCache) {
		return false, false, *existing, nil
	}

	reopenedToInbox := false
	reopenedParentBatchID := ""
	reopenedParentReason := ""
	didMutate := false
	// Use atomic SQLite transaction so sync never clobbers Status/SessionID/Summary/Files written by a running agent!
	updated, err := s.store.UpdateTask(ctx, existing.ID, func(cur *domain.Task) (bool, error) {
		hadSyncedBefore := cur.LastSyncedAt != nil
		beforeSnap := *cur
		beforeSnap.LastSyncedAt = nil
		beforeSnap.UpdatedAt = time.Time{}
		beforeBytes, _ := json.Marshal(beforeSnap)

		prevSrcStatus := strings.TrimSpace(cur.SourceStatus)
		prevSrcStatusID := strings.TrimSpace(cur.SourceStatusID)
		prevAssignee := strings.TrimSpace(cur.SourceAssignee)
		prevAssigneeID := strings.TrimSpace(cur.SourceAssigneeID)
		prevTitle := cur.Title
		prevDue := cur.DueAt
		prevDesc := cur.Description
		prevDueRef := taskDueRefTime(*cur, now)

		incStatus := inc.Status
		if incStatus == "" {
			incStatus = domain.StatusInbox
		}
		isDidaIncoming := inc.Source == domain.SourceDida || inc.Source == domain.SourceDingTalkDida
		isRemoteGuardSource := isDidaIncoming || inc.Source == domain.SourceYunxiao
		remoteModAt := inc.UpdatedAt
		taskSyncKey := fallbackStr(strings.TrimSpace(cur.SyncKey), store.ComputeTaskSyncKey(*cur))
		checkFieldClockNewerThanRemote := func(field string) (newer bool, hasClock bool) {
			if !isRemoteGuardSource || remoteModAt.IsZero() {
				return false, false
			}
			if hlc := clockCache.get(ctx, s.store, taskSyncKey, field); hlc != "" {
				if clockTS, ok := parseSyncHLCTime(hlc); ok {
					return clockTS.After(remoteModAt.Add(5 * time.Second)), true
				}
			}
			return false, false
		}
		isFieldClockNewerThanRemote := func(field string) bool {
			newer, _ := checkFieldClockNewerThanRemote(field)
			return newer
		}
		isFieldNewerThanRemote := func(field string) bool {
			if newer, hasClock := checkFieldClockNewerThanRemote(field); hasClock {
				return newer
			}
			if !isRemoteGuardSource || remoteModAt.IsZero() {
				return false
			}
			// Fallback when no field clock exists (single-PC mode without distributed sync):
			// protect recent in-flight async remote updates from stale poll overwrites.
			if !cur.UpdatedAt.IsZero() && now.Sub(cur.UpdatedAt) >= 0 && now.Sub(cur.UpdatedAt) < 45*time.Second &&
				cur.UpdatedAt.After(remoteModAt.Add(5*time.Second)) {
				return true
			}
			return false
		}
		isTagsNewerThanRemote := func() bool {
			if isFieldNewerThanRemote("tags") {
				return true
			}
			if !isRemoteGuardSource || remoteModAt.IsZero() {
				return false
			}
			seenTag := make(map[string]bool, len(cur.Tags)+len(inc.Tags))
			for _, tg := range append(append([]string(nil), cur.Tags...), inc.Tags...) {
				tg = strings.TrimSpace(tg)
				if tg == "" || seenTag[tg] {
					continue
				}
				seenTag[tg] = true
				if hlc := clockCache.get(ctx, s.store, taskSyncKey, "tags:item:"+tg); hlc != "" {
					if clockTS, ok := parseSyncHLCTime(hlc); ok && clockTS.After(remoteModAt.Add(5*time.Second)) {
						return true
					}
				}
			}
			return false
		}
		isClosedForReopen := cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled || (cur.Status == domain.StatusArchived && cur.ParentBatchID != "" && !parentBatchActive)
		var closedAt time.Time
		if cur.CompletedAt != nil && cur.CompletedAt.After(closedAt) {
			closedAt = *cur.CompletedAt
		}
		if cur.EndedAt != nil && cur.EndedAt.After(closedAt) {
			closedAt = *cur.EndedAt
		}
		if isRemoteGuardSource && isClosedForReopen {
			if hlc := clockCache.get(ctx, s.store, taskSyncKey, "lifecycle_bundle"); hlc != "" {
				if clockTS, ok := parseSyncHLCTime(hlc); ok && clockTS.After(closedAt) {
					closedAt = clockTS
				}
			}
		}
		staleClosedRemote := false
		if isRemoteGuardSource && isClosedForReopen && incStatus == domain.StatusInbox {
			if !remoteModAt.IsZero() && !closedAt.IsZero() && !remoteModAt.After(closedAt.Add(5*time.Second)) {
				staleClosedRemote = true
			} else if isDidaIncoming && cur.WritebackStatus != domain.WritebackSucceeded && cur.ParentBatchID == "" {
				staleClosedRemote = true
			} else if inc.Source == domain.SourceYunxiao && cur.WritebackStatus != domain.WritebackSucceeded && cur.ParentBatchID == "" &&
				!remoteModAt.IsZero() && !isExplicitReopenSourceStatus(inc.SourceStatus, inc.SourceStatusID) {
				staleClosedRemote = true
			}
		}

		acceptTitle := !staleClosedRemote && !isFieldNewerThanRemote("title")
		acceptDesc := !staleClosedRemote && !isFieldNewerThanRemote("description")
		acceptDue := !staleClosedRemote && !isFieldNewerThanRemote("due_at")
		if inc.Source == domain.SourceYunxiao && strings.TrimSpace(inc.DueAt) == "" && strings.TrimSpace(cur.DueAt) != "" {
			acceptDue = false
		}
		acceptStart := !staleClosedRemote && !isFieldNewerThanRemote("start_at") && !isFieldNewerThanRemote("due_at")
		if inc.Source == domain.SourceYunxiao && strings.TrimSpace(inc.StartAt) == "" && strings.TrimSpace(cur.StartAt) != "" {
			acceptStart = false
		}

		effTitle := prevTitle
		if acceptTitle {
			effTitle = inc.Title
		}
		effDue := prevDue
		if acceptDue {
			effDue = inc.DueAt
		}
		effDesc := prevDesc
		if acceptDesc {
			effDesc = inc.Description
		}
		progressChanged := !staleClosedRemote && inc.LatestProgress != "" && cur.LatestProgress != inc.LatestProgress && !isStaleIncomingProgress(*cur, inc.LatestProgress)
		metaDiffMsg := describeSourceMetaDiffAt(prevTitle, effTitle, prevDue, effDue, prevDesc, effDesc, prevDueRef, now)
		metaChanged := metaDiffMsg != ""
		changed := metaChanged || progressChanged

		// Guard against an in-flight sync race immediately after a task was closed/synced remotely
		// OR immediately after handing a task off to a colleague (async UpdateRemoteTask + search index lag):
		// never let a stale pre-mutation snapshot within the grace window overwrite SourceStatus/SourceAssignee or bounce the task back!
		justClosedGrace := isClosedForReopen &&
			cur.CompletedAt != nil && now.Sub(*cur.CompletedAt) >= 0 && now.Sub(*cur.CompletedAt) < 30*time.Second &&
			!isExplicitReopenSourceStatus(inc.SourceStatus, inc.SourceStatusID)
		justHandedOffGrace := cur.Status == domain.StatusArchived &&
			strings.TrimSpace(cur.HandedOffTo) != "" &&
			cur.HandedOffAt != nil && now.Sub(*cur.HandedOffAt) >= 0 && now.Sub(*cur.HandedOffAt) < 45*time.Second
		cur.Source = inc.Source
		cur.SourceLabel = inc.SourceLabel
		cur.SourceProject = inc.SourceProject
		cur.SourceProjectID = inc.SourceProjectID
		cur.SourceOrgID = inc.SourceOrgID
		cur.SourceURL = inc.SourceURL
		if !justClosedGrace && !staleClosedRemote && !isFieldClockNewerThanRemote("source_status") {
			cur.SourceStatus = inc.SourceStatus
			if inc.SourceStatusID != "" {
				cur.SourceStatusID = inc.SourceStatusID
			}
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
		if !justHandedOffGrace && !staleClosedRemote && !isFieldClockNewerThanRemote("source_assignee") {
			if inc.SourceAssignee != "" {
				cur.SourceAssignee = inc.SourceAssignee
			}
			if inc.SourceAssigneeID != "" {
				cur.SourceAssigneeID = inc.SourceAssigneeID
			}
		}
		if inc.SourceCreatedAt != "" {
			cur.SourceCreatedAt = inc.SourceCreatedAt
		}
		if inc.SourceCategory != "" {
			cur.SourceCategory = inc.SourceCategory
		}
		if acceptTitle {
			cur.Title = inc.Title
			for i := range cur.Subtasks {
				if cur.Subtasks[i].IsHost || strings.TrimSpace(cur.Subtasks[i].TaskID) == cur.ID {
					cur.Subtasks[i].Title = inc.Title
				}
			}
		}
		if acceptDesc {
			cur.Description = inc.Description
		}
		if acceptStart && (inc.StartAt != "" || inc.Source == domain.SourceDida || inc.Source == domain.SourceDingTalkDida) {
			cur.StartAt = inc.StartAt
		}
		if acceptDue {
			cur.DueAt = inc.DueAt
		}
		if !staleClosedRemote {
			acceptPriority := !isFieldNewerThanRemote("priority")
			if inc.Source == domain.SourceYunxiao && inc.Priority == 0 && cur.Priority != 0 {
				acceptPriority = false
			}
			if acceptPriority {
				cur.Priority = inc.Priority
			}
			if len(inc.Tags) > 0 && !isTagsNewerThanRemote() {
				cur.Tags = inc.Tags
			}
			if inc.Progress > 0 && !isFieldNewerThanRemote("progress") {
				cur.Progress = inc.Progress
			}
		}
		if acceptDesc {
			cur.Fields = inc.Fields
		}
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

		if !staleClosedRemote && (progressChanged || (cur.LatestProgress == "" && inc.LatestProgress != "")) {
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

		// Restore auto-archived OR previously handed-off tasks when they return to the user's open sync list
		// (even if the user had manually archived them while they were assigned to a colleague!).
		lastEvtWasReassigned := len(cur.SourceEvents) > 0 && cur.SourceEvents[len(cur.SourceEvents)-1].Kind == string(RemoteStateReassigned)
		lastEvtWasFiltered := len(cur.SourceEvents) > 0 && cur.SourceEvents[len(cur.SourceEvents)-1].Kind == string(RemoteStateFiltered)
		incAssignee := strings.TrimSpace(inc.SourceAssignee)
		incAssigneeID := strings.TrimSpace(inc.SourceAssigneeID)
		assigneeSwitchedBack := (prevAssignee != "" && incAssignee != "" && !strings.EqualFold(prevAssignee, incAssignee)) ||
			(prevAssigneeID != "" && incAssigneeID != "" && !strings.EqualFold(prevAssigneeID, incAssigneeID))
		wasHandedOff := strings.TrimSpace(cur.HandedOffTo) != "" ||
			strings.Contains(cur.SourceUpdateMsg, "已转派") ||
			lastEvtWasReassigned ||
			(cur.Status == domain.StatusArchived && assigneeSwitchedBack)

		// Prevent cross-PC ping-pong when another peer archived this task via RemoteStateFiltered
		// (different local filter snapshot) and its remote status has not actually changed.
		remoteFilteredKeepArchived := false
		if cur.Status == domain.StatusArchived && lastEvtWasFiltered && !wasHandedOff &&
			strings.EqualFold(strings.TrimSpace(prevSrcStatus), strings.TrimSpace(inc.SourceStatus)) {
			if s.store.IsFieldOwnedByRemotePeer(ctx, "task", taskSyncKey, "lifecycle_bundle") {
				remoteFilteredKeepArchived = true
			}
		}

		if !justHandedOffGrace && !remoteFilteredKeepArchived && cur.Status == domain.StatusArchived && cur.ParentBatchID == "" && (!cur.ManuallyArchived || wasHandedOff) && incStatus == domain.StatusInbox {
			fromColleague := fallbackStr(strings.TrimSpace(cur.HandedOffTo), ExtractHandedOffName(cur.SourceUpdateMsg))
			if fromColleague == "" && prevAssignee != "" && !strings.EqualFold(prevAssignee, incAssignee) {
				fromColleague = prevAssignee
			}
			cur.Status = domain.StatusInbox
			cur.ManuallyArchived = false
			cur.CompletedAt = nil
			cur.HandedOffTo = ""
			cur.HandedOffToID = ""
			cur.HandedOffAt = nil
			cur.Phase = ""
			cur.Stalled = false
			cur.LastError = ""
			cur.ActiveRunID = ""
			// Preserve prior resumable session handles (StationID / SessionID / OrcaResumeCmd / OrcaSessionID / OrcaPaneKey)
			// so re-dispatching the task to the same station seamlessly continues the historical conversation instead of losing context!
			cur.WritebackStatus = domain.WritebackNone
			cur.WritebackError = ""
			cur.WritebackKey = ""
			if wasHandedOff {
				stLbl := fallbackStr(strings.TrimSpace(inc.SourceStatus), "待处理")
				if fromColleague != "" {
					cur.SourceUpdateMsg = fmt.Sprintf("已由「%s」重新转派给你（当前状态：%s），已自动重新收入待派发", fromColleague, stLbl)
				} else {
					cur.SourceUpdateMsg = fmt.Sprintf("任务已重新转派给你（当前状态：%s），已自动重新收入待派发", stLbl)
				}
				cur.SourceChanged = true
				AppendSourceNoticeEvent(cur, "reassigned_back", inc.SourceStatus, cur.SourceAssignee, cur.SourceUpdateMsg, false)
			} else {
				cur.SourceChanged = false
				cur.SourceUpdateMsg = ""
			}
			if cur.Release != nil && cur.Release.Stage == domain.ReleaseStagePendingProd {
				cur.Release.Blocked = true
				cur.Release.BlockedReason = "任务已重新进入待派发"
				cur.Release.BlockOverridden = false
				cur.Release.UpdatedAt = now
			}
		} else if cur.Status != domain.StatusArchived && incStatus == domain.StatusInbox && (strings.TrimSpace(cur.HandedOffTo) != "" || strings.Contains(cur.SourceUpdateMsg, "已转派")) {
			// Task was previously flagged as reassigned while active, and is now back in the user's open list.
			fromColleague := fallbackStr(strings.TrimSpace(cur.HandedOffTo), ExtractHandedOffName(cur.SourceUpdateMsg))
			cur.HandedOffTo = ""
			cur.HandedOffToID = ""
			cur.HandedOffAt = nil
			if cur.Status == domain.StatusInbox {
				cur.SourceChanged = false
				cur.SourceUpdateMsg = ""
			} else {
				stLbl := fallbackStr(strings.TrimSpace(inc.SourceStatus), "待处理")
				if fromColleague != "" {
					cur.SourceUpdateMsg = fmt.Sprintf("已由「%s」重新转派给你（当前状态：%s）", fromColleague, stLbl)
				} else {
					cur.SourceUpdateMsg = fmt.Sprintf("任务已重新转派给你（当前状态：%s）", stLbl)
				}
				cur.SourceChanged = true
				AppendSourceNoticeEvent(cur, "reassigned_back", inc.SourceStatus, cur.SourceAssignee, cur.SourceUpdateMsg, false)
			}
		} else if cur.Status == domain.StatusInbox && !cur.ManuallyReopened && (incStatus == domain.StatusDone || incStatus == domain.StatusCancelled) {
			cur.EndedFrom = cur.Status
			cur.Status = incStatus
			var endAt time.Time
			if incStatus == domain.StatusDone && inc.CompletedAt != nil && !inc.CompletedAt.IsZero() {
				endAt = *inc.CompletedAt
			} else {
				endAt = now
			}
			cur.EndedAt = &endAt
			if incStatus == domain.StatusDone && cur.CompletedAt == nil {
				c := endAt
				cur.CompletedAt = &c
			}
		} else if isClosedForReopen && incStatus == domain.StatusInbox {
			// Remote source reopened a previously completed/closed task (including batch subtasks & status-only reopens):
			// automatically return it to StatusInbox and detach ParentBatchID so it re-enters the user's todo list!
			// Never bounce back a locally-only completed task (WritebackStatus != WritebackSucceeded and no ParentBatchID)
			// or a task still inside the 20s post-close in-flight sync grace window unless remote shows an explicit reopen status.
			prevWasClosed := prevSrcStatus == "closed_at_source" ||
				strings.Contains(prevSrcStatus, "完成") || strings.Contains(prevSrcStatus, "修复") ||
				strings.Contains(prevSrcStatus, "关闭") || strings.Contains(prevSrcStatus, "取消") ||
				strings.Contains(prevSrcStatus, "放弃") || strings.Contains(prevSrcStatus, "删除") ||
				prevSrcStatusID == "completed" || prevSrcStatusID == "done" || prevSrcStatusID == "29" || prevSrcStatusID == "deleted"
			remoteWasClosedByUs := cur.WritebackStatus == domain.WritebackSucceeded || cur.ParentBatchID != ""
			statusReopened := !staleClosedRemote && prevWasClosed && remoteWasClosedByUs && !justClosedGrace &&
				(strings.TrimSpace(inc.SourceStatus) != prevSrcStatus || (inc.SourceStatusID != "" && inc.SourceStatusID != prevSrcStatusID))
			alreadyFlaggedReopen := cur.SourceChanged && strings.Contains(cur.SourceUpdateMsg, "远端已重新打开")
			explicitReopen := isExplicitReopenSourceStatus(inc.SourceStatus, inc.SourceStatusID) &&
				(!isExplicitReopenSourceStatus(prevSrcStatus, prevSrcStatusID) || cur.ParentBatchID != "" || alreadyFlaggedReopen)
			if !staleClosedRemote && (statusReopened || alreadyFlaggedReopen || explicitReopen) {
				reopenLbl := strings.TrimSpace(inc.SourceStatus)
				if reopenLbl == "" {
					reopenLbl = "再次打开"
				}
				prevParentID := strings.TrimSpace(cur.ParentBatchID)
				cur.Status = domain.StatusInbox
				cur.CompletedAt = nil
				cur.ParentBatchID = ""
				cur.Phase = ""
				cur.LastError = ""
				cur.Stalled = false
				cur.WritebackStatus = ""
				cur.WritebackError = ""
				cur.WritebackKey = ""
				cur.SourceChanged = true
				cur.SourceUpdateMsg = fmt.Sprintf("远端已重新打开（%s），已自动重新收入待派发", reopenLbl)
				AppendSourceNoticeEvent(cur, "reopened", reopenLbl, cur.SourceAssignee, cur.SourceUpdateMsg, false)
				// Record verified rework sample for Quality Radar & Self-Evolution (#4/#19)
				cur.ReworkCount++
				cur.ReworkHistory = append(cur.ReworkHistory, domain.ReworkRecord{
					ID:           fmt.Sprintf("rw_%d", now.UnixNano()),
					Reason:       fmt.Sprintf("远端重新打开（%s）", reopenLbl),
					SourceStatus: reopenLbl,
					PrevSummary:  strings.TrimSpace(cur.Summary),
					HappenedAt:   now,
				})
				if len(cur.ReworkHistory) > 20 {
					cur.ReworkHistory = cur.ReworkHistory[len(cur.ReworkHistory)-20:]
				}
				if cur.Release != nil && cur.Release.Stage == domain.ReleaseStagePendingProd {
					cur.Release.Blocked = true
					cur.Release.BlockedReason = fmt.Sprintf("远端已重新打开（%s）", reopenLbl)
					cur.Release.BlockOverridden = false
					cur.Release.UpdatedAt = now
				}
				if prevParentID != "" {
					reopenedParentBatchID = prevParentID
					reopenedParentReason = fmt.Sprintf("批处理子项「%s」远端已重新打开（%s）", cur.Title, reopenLbl)
				}
				reopenedToInbox = true
			}
		} else if cur.Status == domain.StatusFailed && incStatus == domain.StatusInbox {
			prevWasClosed := prevSrcStatus == "closed_at_source" ||
				strings.Contains(prevSrcStatus, "完成") || strings.Contains(prevSrcStatus, "修复") ||
				strings.Contains(prevSrcStatus, "关闭") || strings.Contains(prevSrcStatus, "取消") ||
				strings.Contains(prevSrcStatus, "放弃") || strings.Contains(prevSrcStatus, "删除") ||
				prevSrcStatusID == "completed" || prevSrcStatusID == "done" || prevSrcStatusID == "29" || prevSrcStatusID == "deleted"
			statusReopened := prevWasClosed && (strings.TrimSpace(inc.SourceStatus) != prevSrcStatus || (inc.SourceStatusID != "" && inc.SourceStatusID != prevSrcStatusID))
			if (changed || statusReopened) && !cur.SourceChanged {
				reopenLbl := strings.TrimSpace(inc.SourceStatus)
				if reopenLbl == "" {
					reopenLbl = "待处理"
				}
				cur.SourceChanged = true
				cur.SourceUpdateMsg = fmt.Sprintf("远端已重新打开（%s），可退回待派发重新处理", reopenLbl)
				AppendSourceNoticeEvent(cur, "reopened", reopenLbl, cur.SourceAssignee, cur.SourceUpdateMsg, false)
			}
		}

		// Running/NeedsMe/Paused/Review/Shelved cards: flag "来源有新进展/更新" without resetting agent context (§4.2)
		if changed && (cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusPaused || cur.Status == domain.StatusReview || cur.Status == domain.StatusShelved) {
			sig := SourceUpdateSignature(*cur)
			if cur.DismissedSourceSig == "" || cur.DismissedSourceSig != sig {
				cur.SourceChanged = true
				if progressChanged {
					cur.SourceUpdateMsg = "来源有新进展：" + inc.LatestProgress
					AppendSourceNoticeEvent(cur, "progress", cur.SourceStatus, cur.SourceAssignee, cur.SourceUpdateMsg, false)
				} else if metaDiffMsg != "" {
					cur.SourceUpdateMsg = metaDiffMsg + "，可一键同步给当前智能体"
					AppendSourceNoticeEvent(cur, "updated", cur.SourceStatus, cur.SourceAssignee, cur.SourceUpdateMsg, false)
				}
			}
		} else if !changed && cur.SourceChanged && isStaleCrossMidnightDueNotice(cur.SourceUpdateMsg, *cur, now) {
			// Auto-clear previously persisted cross-midnight relative-date false alarms (e.g. "截止时间：今日 23:59 → 12-04 23:59").
			cur.SourceChanged = false
			cur.SourceUpdateMsg = ""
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
		didMutate = true
		return true, nil
	})
	if err != nil || updated == nil {
		return false, false, domain.Task{}, err
	}
	cache.put(*updated)
	if reopenedToInbox {
		// Clear stale idempotency keys so completing this reopened task again actually writes back to Dida365/Yunxiao!
		_ = s.store.DeleteWritebackKeysForTask(ctx, updated.ID)
	}
	if reopenedToInbox && reopenedParentBatchID != "" {
		_, _ = s.store.UpdateTask(ctx, reopenedParentBatchID, func(par *domain.Task) (bool, error) {
			if par.Release == nil || par.Release.Stage != domain.ReleaseStagePendingProd {
				return false, nil
			}
			par.Release.Blocked = true
			par.Release.BlockedReason = reopenedParentReason
			par.Release.BlockOverridden = false
			par.Release.UpdatedAt = now
			return true, nil
		})
	}
	return reopenedToInbox, didMutate, *updated, nil
}

// SourceUpdateSignature returns a deterministic fingerprint of a task's remote source fields so dismissing
// or syncing a source-update banner suppresses duplicate notifications until remote content genuinely changes.
func SourceUpdateSignature(t domain.Task) string {
	normDue := strings.TrimSpace(t.DueAt)
	if dt, allDay, ok := parseDidaLocalTime(normDue, taskDueRefTime(t, time.Now().Local())); ok {
		if allDay || isBareRelativeDue(normDue) {
			normDue = dt.Local().Format("2006-01-02")
		} else {
			normDue = dt.Local().Format("2006-01-02T15:04:05-0700")
		}
	}
	return strings.TrimSpace(t.Title) + "\x00" +
		normDue + "\x00" +
		strings.TrimSpace(t.LatestProgress) + "\x00" +
		strings.TrimSpace(t.SourceStatus) + "\x00" +
		normalizeSourceTextForDiff(t.Description)
}

func normalizeSourceTextForDiff(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.Join(lines, "\n")
}

func taskDueRefTime(t domain.Task, fallback time.Time) time.Time {
	if t.LastSyncedAt != nil && !t.LastSyncedAt.IsZero() {
		return t.LastSyncedAt.Local()
	}
	if isRelativeDueLabel(t.DueAt) && !t.CreatedAt.IsZero() {
		return t.CreatedAt.Local()
	}
	if !t.UpdatedAt.IsZero() {
		return t.UpdatedAt.Local()
	}
	if !t.CreatedAt.IsZero() {
		return t.CreatedAt.Local()
	}
	return fallback.Local()
}

func isRelativeDueLabel(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	for _, prefix := range []string{"今日", "今天", "today", "明日", "明天", "tomorrow", "后天", "昨日", "昨天", "yesterday"} {
		if low == prefix || strings.HasPrefix(low, prefix+" ") || strings.HasPrefix(low, prefix+"\t") {
			return true
		}
	}
	return false
}

func isBareRelativeDue(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "今日", "今天", "today", "明日", "明天", "tomorrow", "后天", "昨日", "昨天", "yesterday":
		return true
	}
	return false
}

func sameCalendarDay(a, b time.Time) bool {
	al := a.Local()
	bl := b.Local()
	return al.Year() == bl.Year() && al.Month() == bl.Month() && al.Day() == bl.Day()
}

func sameSourceDueMoment(a, b string) bool {
	now := time.Now().Local()
	return sameSourceDueMomentAt(a, b, now, now)
}

func sameSourceDueMomentAt(oldDue, newDue string, oldRef, now time.Time) bool {
	a := strings.TrimSpace(oldDue)
	b := strings.TrimSpace(newDue)
	if a == "" && b == "" {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	if a == b && (!isRelativeDueLabel(a) || sameCalendarDay(oldRef, now)) {
		return true
	}
	ta, allA, okA := parseDidaLocalTime(a, oldRef)
	tb, allB, okB := parseDidaLocalTime(b, now)
	if okA && okB {
		bareA := allA || isBareRelativeDue(a)
		bareB := allB || isBareRelativeDue(b)
		if bareA && bareB {
			return sameCalendarDay(ta, tb)
		}
		return ta.Unix() == tb.Unix()
	}
	return a == b
}

func formatDueForDiffLabel(raw string, ref, now time.Time) string {
	s := strings.TrimSpace(raw)
	if s == "" || !isRelativeDueLabel(s) || sameCalendarDay(ref, now) {
		return s
	}
	t, allDay, ok := parseDidaLocalTime(s, ref)
	if !ok {
		return s
	}
	if allDay || isBareRelativeDue(s) {
		return t.Local().Format("01-02")
	}
	return t.Local().Format("01-02 15:04")
}

// isStaleCrossMidnightDueNotice detects a previously persisted false banner caused by a relative due label
// crossing midnight (e.g. "截止时间：今日 23:59 → 12-04 23:59，可一键同步给当前智能体") so it self-heals on sync.
func isStaleCrossMidnightDueNotice(msg string, cur domain.Task, now time.Time) bool {
	s := strings.TrimSpace(msg)
	if !strings.HasPrefix(s, "截止时间：") || strings.Contains(s, "；") {
		return false
	}
	body := strings.TrimPrefix(s, "截止时间：")
	body = strings.TrimSuffix(body, "，可一键同步给当前智能体")
	parts := strings.Split(body, " → ")
	if len(parts) != 2 {
		return false
	}
	od := strings.TrimSpace(parts[0])
	nd := strings.TrimSpace(parts[1])
	if !isRelativeDueLabel(od) && !isRelativeDueLabel(nd) {
		return false
	}
	candidates := []time.Time{now.Local().AddDate(0, 0, -1), now.Local().AddDate(0, 0, -2)}
	if !cur.CreatedAt.IsZero() {
		candidates = append(candidates, cur.CreatedAt.Local())
	}
	if cur.LastSyncedAt != nil && !cur.LastSyncedAt.IsZero() {
		candidates = append(candidates, cur.LastSyncedAt.Local())
	}
	for _, ref := range candidates {
		if sameSourceDueMomentAt(od, nd, ref, now) {
			return true
		}
	}
	return false
}

// describeSourceMetaDiff computes an explicit, human-readable summary of exactly which fields changed
// (title, due date, description excerpt), returning "" when differences are purely cosmetic (e.g.
// "2026-12-04 23:59" normalizing to "今日 23:59" or CRLF/trailing-space noise).
func describeSourceMetaDiff(oldTitle, newTitle, oldDue, newDue, oldDesc, newDesc string) string {
	now := time.Now().Local()
	return describeSourceMetaDiffAt(oldTitle, newTitle, oldDue, newDue, oldDesc, newDesc, now, now)
}

func describeSourceMetaDiffAt(oldTitle, newTitle, oldDue, newDue, oldDesc, newDesc string, oldRef, now time.Time) string {
	var parts []string
	ot := strings.TrimSpace(oldTitle)
	nt := strings.TrimSpace(newTitle)
	if ot != nt && nt != "" {
		if ot != "" {
			parts = append(parts, fmt.Sprintf("标题变更为「%s」（原「%s」）", truncate(nt, 40), truncate(ot, 30)))
		} else {
			parts = append(parts, fmt.Sprintf("标题变更为「%s」", truncate(nt, 40)))
		}
	}
	od := strings.TrimSpace(oldDue)
	nd := strings.TrimSpace(newDue)
	if !sameSourceDueMomentAt(od, nd, oldRef, now) {
		switch {
		case od == "" && nd != "":
			parts = append(parts, fmt.Sprintf("新增截止时间：%s", nd))
		case od != "" && nd == "":
			parts = append(parts, fmt.Sprintf("截止时间已清除（原 %s）", formatDueForDiffLabel(od, oldRef, now)))
		default:
			parts = append(parts, fmt.Sprintf("截止时间：%s → %s", formatDueForDiffLabel(od, oldRef, now), nd))
		}
	}
	nOldDesc := normalizeSourceTextForDiff(oldDesc)
	nNewDesc := normalizeSourceTextForDiff(newDesc)
	if nOldDesc != nNewDesc && !isPureFormattingChange(nOldDesc, nNewDesc) {
		parts = append(parts, summarizeDescriptionChange(nOldDesc, nNewDesc))
	}
	return strings.Join(parts, "；")
}

func summarizeDescriptionChange(oldDesc, newDesc string) string {
	if newDesc == "" {
		return "描述已清空"
	}
	if oldDesc == "" {
		return fmt.Sprintf("新增描述：「%s」", truncate(firstNonEmptyLine(newDesc), 60))
	}
	oldSet := map[string]bool{}
	for _, ln := range strings.Split(oldDesc, "\n") {
		if tr := strings.TrimSpace(ln); tr != "" {
			oldSet[tr] = true
		}
	}
	var added []string
	for _, ln := range strings.Split(newDesc, "\n") {
		tr := strings.TrimSpace(ln)
		if tr == "" || oldSet[tr] {
			continue
		}
		// Skip internal anchor footers when summarizing human-visible diff
		if strings.HasPrefix(strings.ToLower(tr), "dingtalk:") {
			continue
		}
		added = append(added, tr)
		if len(added) >= 2 {
			break
		}
	}
	if len(added) > 0 {
		snippet := truncate(strings.Join(added, " / "), 72)
		if len(newDesc) > len(oldDesc) {
			return fmt.Sprintf("描述新增：「%s」", snippet)
		}
		return fmt.Sprintf("描述已修改：「%s」", snippet)
	}
	// Only deletions occurred
	newSet := map[string]bool{}
	for _, ln := range strings.Split(newDesc, "\n") {
		if tr := strings.TrimSpace(ln); tr != "" {
			newSet[tr] = true
		}
	}
	for _, ln := range strings.Split(oldDesc, "\n") {
		tr := strings.TrimSpace(ln)
		if tr != "" && !newSet[tr] && !strings.HasPrefix(strings.ToLower(tr), "dingtalk:") {
			return fmt.Sprintf("描述删减：「%s」", truncate(tr, 60))
		}
	}
	return "描述内容已微调"
}

func firstNonEmptyLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		if tr := strings.TrimSpace(ln); tr != "" {
			return tr
		}
	}
	return strings.TrimSpace(s)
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

// AppendSourceNoticeEvent records a verified source notice on the task (deduping consecutive identical
// messages and capping history at 30 entries) so ignored notices can always be inspected or restored.
func AppendSourceNoticeEvent(t *domain.Task, kind, statusName, assignee, msg string, dismissed bool) {
	if t == nil {
		return
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		kind = "updated"
	}
	if n := len(t.SourceEvents); n > 0 {
		last := &t.SourceEvents[n-1]
		if strings.TrimSpace(last.Message) == msg && last.Kind == kind {
			if !dismissed && last.Dismissed {
				last.Dismissed = false
				last.CreatedAt = time.Now().UTC()
			}
			return
		}
	}
	now := time.Now().UTC()
	ev := domain.SourceNoticeEvent{
		ID:         fmt.Sprintf("sev_%d_%d", now.UnixNano(), len(t.SourceEvents)+1),
		Kind:       kind,
		StatusName: strings.TrimSpace(statusName),
		Assignee:   strings.TrimSpace(assignee),
		Message:    msg,
		Dismissed:  dismissed,
		CreatedAt:  now,
	}
	t.SourceEvents = append(t.SourceEvents, ev)
	if len(t.SourceEvents) > 30 {
		t.SourceEvents = t.SourceEvents[len(t.SourceEvents)-30:]
	}
}

// InspectSingleTask queries the source adapter for one task's authoritative remote state
// (used immediately after an agent turn mentions reassigning/transferring a Yunxiao work item)
// and applies the verified transition without waiting for the next poll cycle.
func (s *Syncer) InspectSingleTask(ctx context.Context, cfg domain.AppSettings, taskID string) (bool, RemoteTaskInspection) {
	if s == nil || s.store == nil || strings.TrimSpace(taskID) == "" {
		return false, RemoteTaskInspection{}
	}
	task, err := s.store.GetTask(ctx, taskID)
	if err != nil || task == nil || strings.TrimSpace(task.ExternalID) == "" {
		return false, RemoteTaskInspection{}
	}
	var target SourceAdapter
	for _, a := range s.adapters {
		if matchesAdapter(task.Source, a.ID()) {
			target = a
			break
		}
	}
	if target == nil {
		return false, RemoteTaskInspection{}
	}
	inspector, ok := target.(MissingTaskInspector)
	if !ok {
		return false, RemoteTaskInspection{}
	}
	info := inspector.InspectMissingTask(ctx, cfg, *task)
	changed := s.applyRemoteInspection(ctx, task.ID, target.Name(), info, "")
	return changed, info
}

// applyRemoteInspection applies a verified single-item remote inspection result cleanly without vague guesses.
func (s *Syncer) applyRemoteInspection(ctx context.Context, taskID, sourceName string, info RemoteTaskInspection, splitParentID string) bool {
	if info.Kind == RemoteStateUnknown || info.Kind == RemoteStateOpen {
		// Transient network failure or pagination miss: do NOT falsely archive or spam a vague banner!
		if info.Kind == RemoteStateOpen {
			// Self-heal if a previous legacy sync had mistakenly marked this open task as closed_at_source
			var healed bool
			_, _ = s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
				if t.SourceStatus == "closed_at_source" || strings.Contains(t.SourceUpdateMsg, "已完成或已删除") {
					if info.StatusName != "" {
						t.SourceStatus = info.StatusName
					} else {
						t.SourceStatus = ""
					}
					if info.StatusID != "" {
						t.SourceStatusID = info.StatusID
					}
					t.SourceChanged = false
					t.SourceUpdateMsg = ""
					healed = true
					return true, nil
				}
				return false, nil
			})
			return healed
		}
		return false
	}
	src := strings.TrimSpace(sourceName)
	if src == "" {
		src = "远端来源"
	}
	var mutated bool
	updatedTask, _ := s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
		prevStatus := t.SourceStatus
		prevMsg := t.SourceUpdateMsg
		prevChanged := t.SourceChanged

		if info.StatusName != "" {
			t.SourceStatus = info.StatusName
		}
		if info.StatusID != "" {
			t.SourceStatusID = info.StatusID
		}
		if info.Assignee != "" {
			t.SourceAssignee = info.Assignee
		}
		if info.AssigneeID != "" {
			t.SourceAssigneeID = info.AssigneeID
		}

		switch t.Status {
		case domain.StatusInbox:
			if t.ManuallyReopened {
				// User explicitly reopened this task locally; never auto-archive it back out of inbox on next sync.
				return t.SourceStatus != prevStatus, nil
			}
			if info.Kind == RemoteStateFiltered {
				taskSyncKey := fallbackStr(strings.TrimSpace(t.SyncKey), store.ComputeTaskSyncKey(*t))
				if s.store.IsFieldOwnedByRemotePeer(ctx, "task", taskSyncKey, "lifecycle_bundle") {
					// Cross-PC guard: task is still open remotely and actively owned in inbox by a peer
					// with a wider local filter. Never archive it from this PC's narrower local filter.
					if t.SourceStatus != prevStatus {
						mutated = true
						return true, nil
					}
					return false, nil
				}
			}
			t.Status = domain.StatusArchived
			if t.Release != nil && t.Release.Stage == domain.ReleaseStagePendingProd && t.Release.Blocked {
				t.Release.Blocked = false
				t.Release.BlockedReason = ""
				t.Release.UpdatedAt = time.Now().UTC()
			}
			switch info.Kind {
			case RemoteStateCompleted:
				t.SourceUpdateMsg = fmt.Sprintf("%s状态已变更为「%s」，已自动归档", src, fallbackStr(info.StatusName, "已完成"))
			case RemoteStateDeleted:
				t.SourceUpdateMsg = fmt.Sprintf("%s已删除该任务（或已移入回收站），已自动归档", src)
			case RemoteStateReassigned:
				handoffAt := time.Now().UTC()
				t.ManuallyArchived = false
				t.Pinned = false
				t.HandedOffTo = fallbackStr(strings.TrimSpace(info.Assignee), strings.TrimSpace(info.AssigneeID))
				t.HandedOffToID = strings.TrimSpace(info.AssigneeID)
				t.HandedOffAt = &handoffAt
				if t.HandedOffTo != "" {
					t.Phase = "已转交给 " + t.HandedOffTo
				}
				t.SourceChanged = false
				t.SourceUpdateMsg = fmt.Sprintf("%s已转派给「%s」（当前状态：%s），已自动移入已转交", src, info.Assignee, fallbackStr(info.StatusName, "处理中"))
			case RemoteStateFiltered:
				reason := fallbackStr(info.Reason, fmt.Sprintf("当前状态「%s」不在同步筛选范围内", fallbackStr(info.StatusName, "未匹配")))
				t.SourceUpdateMsg = fmt.Sprintf("%s：%s，已自动移出待办", src, reason)
			}
			AppendSourceNoticeEvent(t, string(info.Kind), info.StatusName, info.Assignee, t.SourceUpdateMsg, false)
			mutated = true
			return true, nil

		case domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusShelved:
			// When a non-executing task (review/paused/shelved) has been reassigned to a colleague
			// (e.g. transferred by the agent in chat or on Yunxiao Web), smoothly move it directly into
			// 「已转交」(StatusArchived + HandedOffTo) with zero nagging confirmation banner!
			if info.Kind == RemoteStateReassigned && (t.Status == domain.StatusReview || t.Status == domain.StatusPaused || t.Status == domain.StatusShelved) {
				handoffAt := time.Now().UTC()
				t.Status = domain.StatusArchived
				t.ManuallyArchived = false
				t.Pinned = false
				t.ActiveCheckpoint = nil
				t.NeedsMeSince = nil
				t.Stalled = false
				t.ShelvedUntil = nil
				t.ShelvedFrom = ""
				t.HandedOffTo = fallbackStr(strings.TrimSpace(info.Assignee), strings.TrimSpace(info.AssigneeID))
				t.HandedOffToID = strings.TrimSpace(info.AssigneeID)
				t.HandedOffAt = &handoffAt
				if t.HandedOffTo != "" {
					t.Phase = "已转交给 " + t.HandedOffTo
				}
				t.SourceChanged = false
				t.SourceUpdateMsg = fmt.Sprintf("%s已转派给「%s」（当前状态：%s），已自动移入已转交", src, info.Assignee, fallbackStr(info.StatusName, "处理中"))
				AppendSourceNoticeEvent(t, string(info.Kind), info.StatusName, info.Assignee, t.SourceUpdateMsg, false)
				mutated = true
				return true, nil
			}
			var nextMsg string
			switch info.Kind {
			case RemoteStateCompleted:
				stLbl := fallbackStr(info.StatusName, "已完成")
				if t.Status == domain.StatusReview || t.Status == domain.StatusShelved {
					nextMsg = fmt.Sprintf("%s状态已变更为「%s」，无需重复回写，可直接本地完结", src, stLbl)
				} else if t.Status == domain.StatusQueued {
					nextMsg = fmt.Sprintf("%s状态已变更为「%s」，建议撤回排队并归档", src, stLbl)
				} else {
					nextMsg = fmt.Sprintf("%s状态已变更为「%s」，建议确认是否中止当前执行", src, stLbl)
				}
			case RemoteStateDeleted:
				if t.Status == domain.StatusReview || t.Status == domain.StatusShelved {
					nextMsg = fmt.Sprintf("%s已删除该任务（或已移入回收站），可直接归档", src)
				} else {
					nextMsg = fmt.Sprintf("%s已删除该任务（或已移入回收站），建议中止并归档", src)
				}
			case RemoteStateReassigned:
				handoffAt := time.Now().UTC()
				t.HandedOffTo = fallbackStr(strings.TrimSpace(info.Assignee), strings.TrimSpace(info.AssigneeID))
				t.HandedOffToID = strings.TrimSpace(info.AssigneeID)
				t.HandedOffAt = &handoffAt
				nextMsg = fmt.Sprintf("%s已转派给「%s」（当前状态：%s），本轮结束后将自动移入已转交", src, info.Assignee, fallbackStr(info.StatusName, "处理中"))
			case RemoteStateFiltered:
				// Still open & assigned to me, only excluded by Settings filter: update status silently unless status changed meaningfully
				if prevStatus == "closed_at_source" || strings.Contains(prevMsg, "已完成或已删除") {
					t.SourceChanged = false
					t.SourceUpdateMsg = ""
					mutated = true
					return true, nil
				}
				if info.StatusName != "" && info.StatusName != prevStatus {
					nextMsg = fmt.Sprintf("%s状态已变更为「%s」（%s）", src, info.StatusName, fallbackStr(info.Reason, "超出当前同步筛选范围"))
				} else {
					if t.SourceStatus != prevStatus {
						mutated = true
						return true, nil
					}
					return false, nil
				}
			}
			sig := SourceUpdateSignature(*t)
			if t.DismissedSourceSig != "" && t.DismissedSourceSig == sig && !strings.Contains(prevMsg, "已完成或已删除") {
				if t.SourceStatus != prevStatus {
					mutated = true
					return true, nil
				}
				return false, nil
			}
			t.SourceChanged = true
			t.SourceUpdateMsg = nextMsg
			AppendSourceNoticeEvent(t, string(info.Kind), info.StatusName, info.Assignee, nextMsg, false)
			if t.SourceStatus != prevStatus || t.SourceUpdateMsg != prevMsg || !prevChanged {
				mutated = true
				return true, nil
			}
			return false, nil

		case domain.StatusDone, domain.StatusFailed, domain.StatusCancelled:
			if t.SourceStatus != prevStatus {
				mutated = true
				return true, nil
			}
			return false, nil
		case domain.StatusArchived:
			if t.ParentBatchID != "" && t.SourceStatus != prevStatus {
				mutated = true
				return true, nil
			}
		}
		return false, nil
	})
	if mutated && updatedTask != nil && updatedTask.Status == domain.StatusArchived {
		s.tryUnblockParentBatchReleases(ctx, updatedTask.ID)
	}
	// Propagate inspected remote status/assignee (e.g. 已完成 / 已关闭 / 已转派) back to parent's SplitChildren
	// ONLY when this task is actually a tracked split child (zero extra DB scans for ordinary tasks!).
	if strings.TrimSpace(splitParentID) != "" && updatedTask != nil && updatedTask.Source == domain.SourceYunxiao && strings.TrimSpace(updatedTask.ExternalID) != "" {
		extID := strings.TrimSpace(updatedTask.ExternalID)
		stName := strings.TrimSpace(info.StatusName)
		if stName == "" && info.Kind == RemoteStateCompleted {
			stName = "已完成"
		} else if stName == "" && info.Kind == RemoteStateDeleted {
			stName = "已删除"
		}
		ser := extractYunxiaoSerialFromLabel(updatedTask.SourceLabel)
		reassignedToOther := info.Kind == RemoteStateReassigned
		detachLocal := reassignedToOther && updatedTask.Status == domain.StatusArchived
		s.syncSplitChildBackToParentEx(ctx, splitParentID, extID, stName, ser, info.Assignee, info.AssigneeID, "", reassignedToOther, detachLocal, time.Now().UTC())
	}
	return mutated
}

func extractYunxiaoSerialFromLabel(srcLabel string) string {
	s := strings.TrimSpace(srcLabel)
	if s == "" {
		return ""
	}
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '·' || r == '•' || r == '\t'
	}) {
		idx := strings.LastIndexByte(tok, '-')
		if idx < 2 || idx > 16 || idx >= len(tok)-1 {
			continue
		}
		prefix := tok[:idx]
		suffix := tok[idx+1:]
		first := prefix[0]
		if !((first >= 'A' && first <= 'Z') || (first >= 'a' && first <= 'z')) {
			continue
		}
		validPrefix := true
		for i := 1; i < len(prefix); i++ {
			c := prefix[i]
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
				validPrefix = false
				break
			}
		}
		if !validPrefix {
			continue
		}
		allDigits := true
		for i := 0; i < len(suffix); i++ {
			if suffix[i] < '0' || suffix[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return strings.ToUpper(tok)
		}
	}
	return ""
}

func (s *Syncer) syncSplitChildBackToParent(ctx context.Context, parentID, yxID, status, serial, assigneeName, assigneeID, bindLocalTaskID string, nowSync time.Time) {
	s.syncSplitChildBackToParentEx(ctx, parentID, yxID, status, serial, assigneeName, assigneeID, bindLocalTaskID, false, false, nowSync)
}

func (s *Syncer) syncSplitChildBackToParentEx(ctx context.Context, parentID, yxID, status, serial, assigneeName, assigneeID, bindLocalTaskID string, reassignedToOther, detachLocal bool, nowSync time.Time) {
	if strings.TrimSpace(parentID) == "" || strings.TrimSpace(yxID) == "" {
		return
	}
	_, _ = s.store.UpdateTask(ctx, parentID, func(par *domain.Task) (bool, error) {
		changed := false
		for i := range par.SplitChildren {
			ch := &par.SplitChildren[i]
			if strings.TrimSpace(ch.YunxiaoID) != yxID {
				continue
			}
			rowChanged := false
			if bindLocalTaskID != "" && ch.LocalTaskID != bindLocalTaskID {
				ch.LocalTaskID = bindLocalTaskID
				ch.OwnerScope = "self"
				rowChanged = true
			}
			if reassignedToOther && ch.OwnerScope != "other" {
				ch.OwnerScope = "other"
				rowChanged = true
			}
			if detachLocal && ch.LocalTaskID != "" {
				ch.LocalTaskID = ""
				rowChanged = true
			}
			if status != "" && ch.YunxiaoStatus != status {
				ch.YunxiaoStatus = status
				rowChanged = true
			}
			if serial != "" && ch.YunxiaoSerial != serial {
				ch.YunxiaoSerial = serial
				rowChanged = true
			}
			if assigneeName != "" && ch.AssigneeName != assigneeName {
				ch.AssigneeName = assigneeName
				rowChanged = true
			}
			if assigneeID != "" && ch.AssigneeID != assigneeID {
				ch.AssigneeID = assigneeID
				rowChanged = true
			}
			if rowChanged {
				tCopy := nowSync
				ch.StatusUpdatedAt = &tCopy
				changed = true
			}
		}
		return changed, nil
	})
}

func (s *Syncer) handleSourceClosed(ctx context.Context, taskID, sourceName string) bool {
	src := fallbackStr(strings.TrimSpace(sourceName), "远端来源")
	archived := false
	mutated := false
	_, _ = s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
		switch t.Status {
		case domain.StatusInbox:
			if t.ManuallyReopened {
				return false, nil
			}
			// 待派发 -> 自动归档，移出收件箱 (§4.2)
			t.Status = domain.StatusArchived
			t.SourceStatus = "closed_at_source"
			t.SourceUpdateMsg = fmt.Sprintf("%s未完成清单已不包含此任务，已自动归档", src)
			if t.Release != nil && t.Release.Stage == domain.ReleaseStagePendingProd && t.Release.Blocked {
				t.Release.Blocked = false
				t.Release.BlockedReason = ""
				t.Release.UpdatedAt = time.Now().UTC()
			}
			AppendSourceNoticeEvent(t, "closed_at_source", t.SourceStatus, t.SourceAssignee, t.SourceUpdateMsg, false)
			archived = true
			mutated = true
			return true, nil
		case domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusShelved:
			if !t.SourceChanged || t.SourceStatus != "closed_at_source" {
				t.SourceChanged = true
				t.SourceStatus = "closed_at_source"
				t.SourceUpdateMsg = fmt.Sprintf("%s未完成清单已不包含此任务，建议核对远端状态后决定是否归档", src)
				AppendSourceNoticeEvent(t, "closed_at_source", t.SourceStatus, t.SourceAssignee, t.SourceUpdateMsg, false)
				mutated = true
				return true, nil
			}
		case domain.StatusDone, domain.StatusFailed, domain.StatusCancelled:
			if t.SourceStatus != "closed_at_source" {
				t.SourceStatus = "closed_at_source"
				mutated = true
				return true, nil
			}
		}
		return false, nil
	})
	if archived {
		s.tryUnblockParentBatchReleases(ctx, taskID)
	}
	return mutated
}

func isReleaseSettledStatus(st domain.TaskStatus) bool {
	return st == domain.StatusDone || st == domain.StatusArchived || st == domain.StatusReview || st == domain.StatusCancelled
}

// tryUnblockParentBatchReleases clears stale release.blocked on any pending_prod parent batch
// containing childTaskID once both the parent and all of its subtasks have settled back to done/archived/review.
func (s *Syncer) tryUnblockParentBatchReleases(ctx context.Context, childTaskID string) {
	if s == nil || s.store == nil || strings.TrimSpace(childTaskID) == "" {
		return
	}
	all, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	byID := make(map[string]domain.Task, len(all))
	for _, t := range all {
		byID[t.ID] = t
	}
	now := time.Now().UTC()
	for _, par := range all {
		if par.Release == nil || par.Release.Stage != domain.ReleaseStagePendingProd || !par.Release.Blocked {
			continue
		}
		if !isReleaseSettledStatus(par.Status) {
			continue
		}
		containsChild := false
		allSubsSettled := true
		for _, sub := range par.Subtasks {
			if sub.TaskID == childTaskID {
				containsChild = true
			}
			if subTask, ok := byID[sub.TaskID]; ok && !isReleaseSettledStatus(subTask.Status) {
				allSubsSettled = false
			}
		}
		if containsChild && allSubsSettled {
			_, _ = s.store.UpdateTask(ctx, par.ID, func(cur *domain.Task) (bool, error) {
				if cur.Release == nil || cur.Release.Stage != domain.ReleaseStagePendingProd || !cur.Release.Blocked {
					return false, nil
				}
				cur.Release.Blocked = false
				cur.Release.BlockedReason = ""
				cur.Release.UpdatedAt = now
				return true, nil
			})
		}
	}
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
