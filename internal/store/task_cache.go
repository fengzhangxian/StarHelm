package store

import (
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"starhelm/internal/domain"
)

type extTaskKey struct {
	Source     domain.SourceKind
	ExternalID string
}

const (
	maxCachedStepTasks         = 64
	maxHistoricalCachedScreens = 32
)

type historicalScreenEntry struct {
	taskID string
	screen string
}

type historicalScreenLRU struct {
	cap   int
	items map[string]*list.Element
	order *list.List // front = MRU, back = LRU
}

func newHistoricalScreenLRU(capacity int) historicalScreenLRU {
	if capacity <= 0 {
		capacity = maxHistoricalCachedScreens
	}
	return historicalScreenLRU{
		cap:   capacity,
		items: make(map[string]*list.Element, capacity),
		order: list.New(),
	}
}

// peek reads without mutating LRU order (safe under RLock).
func (l *historicalScreenLRU) peek(taskID string) (string, bool) {
	if l == nil || l.items == nil {
		return "", false
	}
	el, ok := l.items[taskID]
	if !ok {
		return "", false
	}
	return el.Value.(historicalScreenEntry).screen, true
}

func (l *historicalScreenLRU) isFront(taskID string) bool {
	if l == nil || l.order == nil {
		return false
	}
	front := l.order.Front()
	return front != nil && front.Value.(historicalScreenEntry).taskID == taskID
}

func (l *historicalScreenLRU) touch(taskID string) {
	if l == nil || l.items == nil || l.order == nil {
		return
	}
	if el, ok := l.items[taskID]; ok {
		l.order.MoveToFront(el)
	}
}

func (l *historicalScreenLRU) get(taskID string) (string, bool) {
	if l == nil || l.items == nil || l.order == nil {
		return "", false
	}
	el, ok := l.items[taskID]
	if !ok {
		return "", false
	}
	l.order.MoveToFront(el)
	return el.Value.(historicalScreenEntry).screen, true
}

func (l *historicalScreenLRU) put(taskID, screen string) {
	if l == nil || taskID == "" {
		return
	}
	if l.items == nil || l.order == nil {
		*l = newHistoricalScreenLRU(maxHistoricalCachedScreens)
	}
	if el, ok := l.items[taskID]; ok {
		el.Value = historicalScreenEntry{taskID: taskID, screen: screen}
		l.order.MoveToFront(el)
		return
	}
	el := l.order.PushFront(historicalScreenEntry{taskID: taskID, screen: screen})
	l.items[taskID] = el
	for l.order.Len() > l.cap {
		back := l.order.Back()
		if back == nil {
			break
		}
		evicted := back.Value.(historicalScreenEntry)
		l.order.Remove(back)
		delete(l.items, evicted.taskID)
	}
}

func (l *historicalScreenLRU) delete(taskID string) {
	if l == nil || l.items == nil || l.order == nil {
		return
	}
	if el, ok := l.items[taskID]; ok {
		l.order.Remove(el)
		delete(l.items, taskID)
	}
}

func isActiveScreenCacheStatus(st domain.TaskStatus) bool {
	return st == domain.StatusRunning || st == domain.StatusNeedsMe ||
		st == domain.StatusReview || st == domain.StatusPaused ||
		st == domain.StatusQueued
}

func isTerminalScreenStatus(st domain.TaskStatus) bool {
	return st == domain.StatusDone || st == domain.StatusCancelled || st == domain.StatusArchived
}

type taskCacheState struct {
	loaded                bool
	byID                  map[string]domain.Task
	bySyncKey             map[string]string
	byExt                 map[extTaskKey]string
	orderedIDs            []string
	orderedTasks          []domain.Task
	orderedHasExtra       []bool // true when orderedTasks[i] has any non-nil slice/map/pointer besides non-empty Tags
	totalTags             int
	orderDirty            bool
	runningCount          int
	needsMeCount          int
	reviewCount           int
	queuedCount           int
	unresolvedCPs         map[string][]domain.Checkpoint
	attachmentsByTask     map[string][]domain.Attachment
	attTaskByID           map[string]string
	screensByTask         map[string]string
	unloadedActiveScreens map[string]struct{}
	histScreens           historicalScreenLRU
	aliases               map[string]string
	aliasHLC              map[string]string
	stepsByTask           map[string][]domain.StepEvent // lazy bounded snapshot steps (latest <=120) for hot active/focused tasks
}

// InvalidateTaskCache drops the in-memory decoded task cache so subsequent reads reload fresh state from SQLite.
func (s *Store) InvalidateTaskCache() {
	if s == nil {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	s.taskCache = taskCacheState{}
	s.taskCacheMu.Unlock()
}

func stripHydratedTaskFields(t *domain.Task) {
	t.Steps = nil
	t.Attachments = nil
	t.ActiveCheckpoint = nil
	t.LiveScreen = ""
}

func compareTasksOrder(a, b domain.Task) int {
	if a.QueueOrder != b.QueueOrder {
		if a.QueueOrder < b.QueueOrder {
			return -1
		}
		return 1
	}
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

func (s *Store) withTaskCache(ctx context.Context, needOrder bool, fn func(st *taskCacheState)) error {
	s.taskCacheMu.RLock()
	if s.taskCache.loaded && (!needOrder || !s.taskCache.orderDirty) {
		fn(&s.taskCache)
		s.taskCacheMu.RUnlock()
		return nil
	}
	needLoad := !s.taskCache.loaded
	s.taskCacheMu.RUnlock()

	if !needLoad {
		s.taskCacheMu.Lock()
		if s.taskCache.loaded {
			if s.taskCache.orderDirty {
				s.rebuildTaskOrderLocked()
			}
			fn(&s.taskCache)
			s.taskCacheMu.Unlock()
			return nil
		}
		s.taskCacheMu.Unlock()
	}

	st, gen, err := s.loadTaskCache(ctx)
	if err != nil {
		return err
	}
	s.taskCacheMu.Lock()
	if !s.taskCache.loaded && s.taskCacheGen.Load() == gen {
		s.taskCache = st
		fn(&s.taskCache)
		s.taskCacheMu.Unlock()
		return nil
	}
	if s.taskCache.loaded {
		if needOrder && s.taskCache.orderDirty {
			s.rebuildTaskOrderLocked()
		}
		fn(&s.taskCache)
		s.taskCacheMu.Unlock()
		return nil
	}
	s.taskCacheMu.Unlock()
	// st was never installed into s.taskCache (a concurrent write invalidated mid-load); st is private to this goroutine.
	fn(&st)
	return nil
}

func (s *Store) rebuildTaskOrderLocked() {
	n := len(s.taskCache.byID)
	if cap(s.taskCache.orderedTasks) >= n {
		s.taskCache.orderedTasks = s.taskCache.orderedTasks[:0]
	} else {
		s.taskCache.orderedTasks = make([]domain.Task, 0, n)
	}
	for _, t := range s.taskCache.byID {
		s.taskCache.orderedTasks = append(s.taskCache.orderedTasks, t)
	}
	slices.SortFunc(s.taskCache.orderedTasks, compareTasksOrder)
	if cap(s.taskCache.orderedIDs) >= n {
		s.taskCache.orderedIDs = s.taskCache.orderedIDs[:0]
	} else {
		s.taskCache.orderedIDs = make([]string, 0, n)
	}
	if cap(s.taskCache.orderedHasExtra) >= n {
		s.taskCache.orderedHasExtra = s.taskCache.orderedHasExtra[:0]
	} else {
		s.taskCache.orderedHasExtra = make([]bool, 0, n)
	}
	totalTags := 0
	for i := range s.taskCache.orderedTasks {
		t := &s.taskCache.orderedTasks[i]
		s.taskCache.orderedIDs = append(s.taskCache.orderedIDs, t.ID)
		s.taskCache.orderedHasExtra = append(s.taskCache.orderedHasExtra, taskHasExtraCloneableFields(t))
		totalTags += len(t.Tags)
	}
	s.taskCache.totalTags = totalTags
	s.taskCache.orderDirty = false
}

func (s *Store) loadTaskCache(ctx context.Context) (taskCacheState, uint64, error) {
	gen := s.taskCacheGen.Load()

	st := taskCacheState{
		loaded:                true,
		byID:                  make(map[string]domain.Task, 64),
		bySyncKey:             make(map[string]string, 64),
		byExt:                 make(map[extTaskKey]string, 64),
		orderedIDs:            make([]string, 0, 64),
		orderedTasks:          make([]domain.Task, 0, 64),
		orderedHasExtra:       make([]bool, 0, 64),
		unresolvedCPs:         make(map[string][]domain.Checkpoint, 4),
		attachmentsByTask:     make(map[string][]domain.Attachment, 16),
		attTaskByID:           make(map[string]string, 16),
		screensByTask:         make(map[string]string, 16),
		unloadedActiveScreens: make(map[string]struct{}),
		histScreens:           newHistoricalScreenLRU(maxHistoricalCachedScreens),
		aliases:               make(map[string]string, 8),
		aliasHLC:              make(map[string]string, 8),
		stepsByTask:           make(map[string][]domain.StepEvent, 8),
	}

	// 1. Load all tasks in canonical SQL order.
	rows, err := s.rdb().QueryContext(ctx, `
SELECT sync_key, payload_json, updated_at
FROM tasks
ORDER BY queue_order ASC, updated_at DESC, id ASC`)
	if err != nil {
		return taskCacheState{}, 0, fmt.Errorf("store: load task cache: %w", err)
	}
	for rows.Next() {
		var colSK, raw, colUpd string
		if sErr := rows.Scan(&colSK, &raw, &colUpd); sErr != nil {
			_ = rows.Close()
			return taskCacheState{}, 0, fmt.Errorf("store: scan task cache: %w", sErr)
		}
		var t domain.Task
		if json.Unmarshal([]byte(raw), &t) != nil {
			continue
		}
		stripHydratedTaskFields(&t)
		if t.SyncKey == "" && colSK != "" {
			t.SyncKey = colSK
		}
		if colUpd != "" {
			if parsed, pErr := time.Parse(time.RFC3339Nano, colUpd); pErr == nil && !parsed.Equal(t.UpdatedAt) {
				t.UpdatedAt = parsed
			}
		}
		st.byID[t.ID] = t
		if t.SyncKey != "" {
			st.bySyncKey[t.SyncKey] = t.ID
		}
		if t.ExternalID != "" {
			st.byExt[extTaskKey{Source: t.Source, ExternalID: t.ExternalID}] = t.ID
		}
		st.orderedIDs = append(st.orderedIDs, t.ID)
		st.orderedTasks = append(st.orderedTasks, t)
		st.orderedHasExtra = append(st.orderedHasExtra, taskHasExtraCloneableFields(&t))
		st.totalTags += len(t.Tags)
		adjustStatusCounts(&st, t.Status, 1)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return taskCacheState{}, 0, fmt.Errorf("store: rows task cache: %w", rErr)
	}
	_ = rows.Close()

	// 2. Load unresolved checkpoints ordered by created_at ASC.
	cpRows, err := s.rdb().QueryContext(ctx, `
SELECT task_id, payload_json
FROM task_checkpoints
WHERE resolved = 0
ORDER BY created_at ASC`)
	if err != nil {
		return taskCacheState{}, 0, fmt.Errorf("store: load checkpoint cache: %w", err)
	}
	for cpRows.Next() {
		var tid, raw string
		if sErr := cpRows.Scan(&tid, &raw); sErr == nil {
			var cp domain.Checkpoint
			if json.Unmarshal([]byte(raw), &cp) == nil {
				st.unresolvedCPs[tid] = append(st.unresolvedCPs[tid], cp)
			}
		}
	}
	if rErr := cpRows.Err(); rErr != nil {
		_ = cpRows.Close()
		return taskCacheState{}, 0, fmt.Errorf("store: rows checkpoint cache: %w", rErr)
	}
	_ = cpRows.Close()

	// 3. Load all attachments ordered by created_at ASC.
	attRows, err := s.rdb().QueryContext(ctx, `
SELECT id, task_id, name, stored_path, size_bytes, mime_type, delivered, blob_sha256, created_at
FROM task_attachments
ORDER BY created_at ASC`)
	if err != nil {
		return taskCacheState{}, 0, fmt.Errorf("store: load attachment cache: %w", err)
	}
	for attRows.Next() {
		var a domain.Attachment
		var deliv int
		var tsStr string
		if sErr := attRows.Scan(&a.ID, &a.TaskID, &a.Name, &a.StoredPath, &a.SizeBytes, &a.MimeType, &deliv, &a.BlobSHA256, &tsStr); sErr == nil {
			a.Delivered = deliv != 0
			a.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsStr)
			st.attachmentsByTask[a.TaskID] = append(st.attachmentsByTask[a.TaskID], a)
			st.attTaskByID[a.ID] = a.TaskID
		}
	}
	if rErr := attRows.Err(); rErr != nil {
		_ = attRows.Close()
		return taskCacheState{}, 0, fmt.Errorf("store: rows attachment cache: %w", rErr)
	}
	_ = attRows.Close()

	// 4. Load screens ONLY for active/non-terminal tasks (running/needs_me/review/paused/queued);
	// historical task screens are served on demand via a bounded LRU backed by SQLite PK lookup.
	scrRows, err := s.rdb().QueryContext(ctx, `
SELECT task_id, screen
FROM task_screens
WHERE task_id IN (
	SELECT id FROM tasks WHERE status IN ('running', 'needs_me', 'review', 'paused', 'queued')
)`)
	if err != nil {
		return taskCacheState{}, 0, fmt.Errorf("store: load screen cache: %w", err)
	}
	for scrRows.Next() {
		var tid, scr string
		if sErr := scrRows.Scan(&tid, &scr); sErr == nil && scr != "" {
			st.screensByTask[tid] = scr
		}
	}
	if rErr := scrRows.Err(); rErr != nil {
		_ = scrRows.Close()
		return taskCacheState{}, 0, fmt.Errorf("store: rows screen cache: %w", rErr)
	}
	_ = scrRows.Close()

	// 5. Load task_aliases for O(1) ResolveCanonicalSyncKey / ResolveTaskIDBySyncKey.
	alRows, err := s.rdb().QueryContext(ctx, `SELECT alias_key, canonical_key, hlc FROM task_aliases`)
	if err != nil {
		return taskCacheState{}, 0, fmt.Errorf("store: load alias cache: %w", err)
	}
	for alRows.Next() {
		var ak, ck, hlc string
		if sErr := alRows.Scan(&ak, &ck, &hlc); sErr == nil {
			ak = strings.TrimSpace(ak)
			ck = strings.TrimSpace(ck)
			if ak != "" && ck != "" {
				st.aliases[ak] = ck
				st.aliasHLC[ak] = strings.TrimSpace(hlc)
			}
		}
	}
	if rErr := alRows.Err(); rErr != nil {
		_ = alRows.Close()
		return taskCacheState{}, 0, fmt.Errorf("store: rows alias cache: %w", rErr)
	}
	_ = alRows.Close()

	return st, gen, nil
}

func adjustStatusCounts(st *taskCacheState, status domain.TaskStatus, delta int) {
	switch status {
	case domain.StatusRunning:
		st.runningCount += delta
	case domain.StatusNeedsMe:
		st.needsMeCount += delta
	case domain.StatusReview:
		st.reviewCount += delta
	case domain.StatusQueued:
		st.queuedCount += delta
	}
}

func (s *Store) cachePutTaskLocked(t domain.Task) {
	if !s.taskCache.loaded || t.ID == "" {
		return
	}
	clean := cloneTaskBase(t)
	var oldStatus domain.TaskStatus
	var hadOld bool
	if old, ok := s.taskCache.byID[clean.ID]; ok {
		oldStatus = old.Status
		hadOld = true
		adjustStatusCounts(&s.taskCache, old.Status, -1)
		if old.SyncKey != "" && s.taskCache.bySyncKey[old.SyncKey] == old.ID {
			delete(s.taskCache.bySyncKey, old.SyncKey)
		}
		oldExt := extTaskKey{Source: old.Source, ExternalID: old.ExternalID}
		if old.ExternalID != "" && s.taskCache.byExt[oldExt] == old.ID {
			delete(s.taskCache.byExt, oldExt)
		}
	}
	s.taskCache.byID[clean.ID] = clean
	adjustStatusCounts(&s.taskCache, clean.Status, 1)
	if clean.SyncKey != "" {
		s.taskCache.bySyncKey[clean.SyncKey] = clean.ID
	}
	if clean.ExternalID != "" {
		s.taskCache.byExt[extTaskKey{Source: clean.Source, ExternalID: clean.ExternalID}] = clean.ID
	}
	if isTerminalScreenStatus(clean.Status) || !isActiveScreenCacheStatus(clean.Status) {
		delete(s.taskCache.screensByTask, clean.ID)
		delete(s.taskCache.unloadedActiveScreens, clean.ID)
	} else if hadOld && !isActiveScreenCacheStatus(oldStatus) {
		if scr, ok := s.taskCache.histScreens.get(clean.ID); ok {
			s.taskCache.histScreens.delete(clean.ID)
			if scr != "" {
				s.taskCache.screensByTask[clean.ID] = scr
			}
		} else if _, inActive := s.taskCache.screensByTask[clean.ID]; !inActive {
			if s.taskCache.unloadedActiveScreens == nil {
				s.taskCache.unloadedActiveScreens = make(map[string]struct{})
			}
			s.taskCache.unloadedActiveScreens[clean.ID] = struct{}{}
		}
	}
	s.taskCache.orderDirty = true
}

func (s *Store) cachePutTask(t domain.Task) {
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	s.cachePutTaskLocked(t)
	s.taskCacheMu.Unlock()
}

func (s *Store) cacheDeleteTask(taskID string) {
	if taskID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	if s.taskCache.loaded {
		if old, ok := s.taskCache.byID[taskID]; ok {
			adjustStatusCounts(&s.taskCache, old.Status, -1)
			delete(s.taskCache.byID, taskID)
			if old.SyncKey != "" && s.taskCache.bySyncKey[old.SyncKey] == taskID {
				delete(s.taskCache.bySyncKey, old.SyncKey)
			}
			oldExt := extTaskKey{Source: old.Source, ExternalID: old.ExternalID}
			if old.ExternalID != "" && s.taskCache.byExt[oldExt] == taskID {
				delete(s.taskCache.byExt, oldExt)
			}
			s.taskCache.orderDirty = true
		}
		delete(s.taskCache.unresolvedCPs, taskID)
		if atts, ok := s.taskCache.attachmentsByTask[taskID]; ok {
			for _, a := range atts {
				delete(s.taskCache.attTaskByID, a.ID)
			}
			delete(s.taskCache.attachmentsByTask, taskID)
		}
		delete(s.taskCache.screensByTask, taskID)
		delete(s.taskCache.unloadedActiveScreens, taskID)
		s.taskCache.histScreens.delete(taskID)
		delete(s.taskCache.stepsByTask, taskID)
	}
	s.taskCacheMu.Unlock()
}

func (s *Store) cachePutScreenLocked(taskID, screen string) {
	if !s.taskCache.loaded || taskID == "" {
		return
	}
	delete(s.taskCache.unloadedActiveScreens, taskID)
	if screen == "" {
		delete(s.taskCache.screensByTask, taskID)
		s.taskCache.histScreens.delete(taskID)
		return
	}
	if t, ok := s.taskCache.byID[taskID]; ok && !isActiveScreenCacheStatus(t.Status) {
		delete(s.taskCache.screensByTask, taskID)
		s.taskCache.histScreens.put(taskID, screen)
		return
	}
	s.taskCache.histScreens.delete(taskID)
	s.taskCache.screensByTask[taskID] = screen
}

func (s *Store) cachePutScreen(taskID, screen string) {
	if taskID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	s.cachePutScreenLocked(taskID, screen)
	s.taskCacheMu.Unlock()
}

func (s *Store) cachePutAliasLocked(aliasKey, canonicalKey, hlc string) {
	if !s.taskCache.loaded {
		return
	}
	ak := strings.TrimSpace(aliasKey)
	ck := strings.TrimSpace(canonicalKey)
	if ak == "" || ck == "" || ak == ck {
		return
	}
	hlc = strings.TrimSpace(hlc)
	if prevHLC, ok := s.taskCache.aliasHLC[ak]; !ok || hlc == "" || hlc >= prevHLC {
		s.taskCache.aliases[ak] = ck
		if hlc != "" {
			s.taskCache.aliasHLC[ak] = hlc
		}
	}
}

func (s *Store) cachePutAlias(aliasKey, canonicalKey, hlc string) {
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	s.cachePutAliasLocked(aliasKey, canonicalKey, hlc)
	s.taskCacheMu.Unlock()
}

func (s *Store) cachePutCheckpoint(cp domain.Checkpoint) {
	if cp.TaskID == "" || cp.ID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	if s.taskCache.loaded {
		list := s.taskCache.unresolvedCPs[cp.TaskID]
		// Remove existing entry with same ID if present.
		out := list[:0]
		for _, existing := range list {
			if existing.ID != cp.ID {
				out = append(out, existing)
			}
		}
		if cp.ResolvedAt == nil {
			out = append(out, cloneCheckpointValue(cp))
			sort.SliceStable(out, func(i, j int) bool {
				return out[i].CreatedAt.Before(out[j].CreatedAt)
			})
		}
		if len(out) == 0 {
			delete(s.taskCache.unresolvedCPs, cp.TaskID)
		} else {
			s.taskCache.unresolvedCPs[cp.TaskID] = out
		}
	}
	s.taskCacheMu.Unlock()
}

func (s *Store) cacheResolveAllCheckpointsLocked(taskID string) {
	if !s.taskCache.loaded || taskID == "" {
		return
	}
	delete(s.taskCache.unresolvedCPs, taskID)
}

func (s *Store) cacheResolveAllCheckpoints(taskID string) {
	if taskID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	s.cacheResolveAllCheckpointsLocked(taskID)
	s.taskCacheMu.Unlock()
}

func (s *Store) cachePutAttachment(att domain.Attachment) {
	if att.TaskID == "" || att.ID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	if s.taskCache.loaded {
		list := s.taskCache.attachmentsByTask[att.TaskID]
		found := false
		for i := range list {
			if list[i].ID == att.ID {
				list[i].Delivered = att.Delivered
				if att.StoredPath != "" {
					list[i].StoredPath = att.StoredPath
				}
				if att.BlobSHA256 != "" {
					list[i].BlobSHA256 = att.BlobSHA256
				}
				found = true
				break
			}
		}
		if !found {
			list = append(list, att)
			if len(list) > 1 && list[len(list)-1].CreatedAt.Before(list[len(list)-2].CreatedAt) {
				sort.SliceStable(list, func(i, j int) bool {
					return list[i].CreatedAt.Before(list[j].CreatedAt)
				})
			}
			s.taskCache.attachmentsByTask[att.TaskID] = list
		}
		s.taskCache.attTaskByID[att.ID] = att.TaskID
	}
	s.taskCacheMu.Unlock()
}

func (s *Store) cacheDeleteAttachment(taskID, attID string) {
	if attID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	if s.taskCache.loaded {
		if taskID == "" {
			taskID = s.taskCache.attTaskByID[attID]
		}
		delete(s.taskCache.attTaskByID, attID)
		if taskID != "" {
			list := s.taskCache.attachmentsByTask[taskID]
			out := list[:0]
			for _, a := range list {
				if a.ID != attID {
					out = append(out, a)
				}
			}
			if len(out) == 0 {
				delete(s.taskCache.attachmentsByTask, taskID)
			} else {
				s.taskCache.attachmentsByTask[taskID] = out
			}
		}
	}
	s.taskCacheMu.Unlock()
}

func (s *Store) cacheUpdateAttachmentStoredPath(attID, storedPath string) {
	if attID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	if s.taskCache.loaded {
		if taskID, ok := s.taskCache.attTaskByID[attID]; ok {
			list := s.taskCache.attachmentsByTask[taskID]
			for i := range list {
				if list[i].ID == attID {
					list[i].StoredPath = storedPath
					break
				}
			}
		}
	}
	s.taskCacheMu.Unlock()
}

func capSnapshotStep(st domain.StepEvent) domain.StepEvent {
	st.Title = truncateRunes(st.Title, 8192)
	st.Diff = truncateRunes(st.Diff, 4096)
	st.Raw = truncateRunes(st.Raw, 2048)
	return st
}

func (s *Store) cacheAppendStep(step domain.StepEvent) {
	if step.TaskID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	if s.taskCache.loaded {
		if list, cached := s.taskCache.stepsByTask[step.TaskID]; cached {
			list = append(list, capSnapshotStep(step))
			if len(list) > 120 {
				// Copy tail so backing array doesn't grow forever.
				trimmed := make([]domain.StepEvent, 120)
				copy(trimmed, list[len(list)-120:])
				list = trimmed
			}
			s.taskCache.stepsByTask[step.TaskID] = list
		}
	}
	s.taskCacheMu.Unlock()
}

func (s *Store) cacheClearSteps(taskID string) {
	if taskID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	if s.taskCache.loaded {
		delete(s.taskCache.stepsByTask, taskID)
	}
	s.taskCacheMu.Unlock()
}

func (s *Store) cacheReplaceSteps(taskID string, steps []domain.StepEvent) {
	if taskID == "" {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	if s.taskCache.loaded {
		if s.taskCache.stepsByTask == nil {
			s.taskCache.stepsByTask = make(map[string][]domain.StepEvent)
		}
		start := 0
		if len(steps) > 120 {
			start = len(steps) - 120
		}
		capped := make([]domain.StepEvent, 0, len(steps)-start)
		for _, st := range steps[start:] {
			capped = append(capped, capSnapshotStep(st))
		}
		s.taskCache.stepsByTask[taskID] = capped
	}
	s.taskCacheMu.Unlock()
}

func (s *Store) cachePutSnapshotSteps(gen uint64, loaded map[string][]domain.StepEvent) {
	if len(loaded) == 0 {
		return
	}
	s.taskCacheMu.Lock()
	if s.taskCache.loaded && s.taskCacheGen.Load() == gen {
		if s.taskCache.stepsByTask == nil {
			s.taskCache.stepsByTask = make(map[string][]domain.StepEvent, len(loaded))
		}
		if len(s.taskCache.stepsByTask)+len(loaded) > maxCachedStepTasks {
			// Evict cached entries for non-active tasks first; if still over cap, clear.
			for tid := range s.taskCache.stepsByTask {
				t, ok := s.taskCache.byID[tid]
				if !ok || (t.Status != domain.StatusRunning && t.Status != domain.StatusNeedsMe &&
					t.Status != domain.StatusReview && t.Status != domain.StatusPaused &&
					t.Status != domain.StatusQueued) {
					delete(s.taskCache.stepsByTask, tid)
				}
			}
			if len(s.taskCache.stepsByTask)+len(loaded) > maxCachedStepTasks {
				clear(s.taskCache.stepsByTask)
			}
		}
		for tid, steps := range loaded {
			if len(s.taskCache.stepsByTask) >= maxCachedStepTasks {
				break
			}
			s.taskCache.stepsByTask[tid] = steps
		}
	}
	s.taskCacheMu.Unlock()
}

// seedRemoteAliasesFromTaskCache seeds remoteChunkCache.aliases/aliasHLC directly from the hot taskCache when loaded.
func (s *Store) seedRemoteAliasesFromTaskCache(c *remoteChunkCache) bool {
	if c == nil {
		return false
	}
	s.commitOrderMu.Lock()
	s.commitOrderMu.Unlock()

	s.taskCacheMu.RLock()
	defer s.taskCacheMu.RUnlock()
	if !s.taskCache.loaded {
		return false
	}
	c.aliases = make(map[string]string, len(s.taskCache.aliases))
	for k, v := range s.taskCache.aliases {
		c.aliases[k] = v
	}
	c.aliasHLC = make(map[string]string, len(s.taskCache.aliasHLC))
	for k, v := range s.taskCache.aliasHLC {
		c.aliasHLC[k] = v
	}
	c.aliasesLoaded = true
	return true
}

// seedRemoteChunkFromTaskCache populates remoteChunkCache from the hot in-memory taskCache when loaded,
// avoiding SQLite task queries and JSON unmarshaling during ApplyRemoteSyncOpsBatchDetailed.
// Must be called inside a write transaction (after fencing commitOrderMu so all prior commits are reflected).
func (s *Store) seedRemoteChunkFromTaskCache(taskKeys []string, c *remoteChunkCache) bool {
	if len(taskKeys) == 0 || c == nil {
		return false
	}
	// Fence commitOrderMu briefly (safe under lock order s.db -> commitOrderMu -> taskCacheMu)
	// so any just-committed transaction has finished applying its post-commit taskCache update.
	s.commitOrderMu.Lock()
	s.commitOrderMu.Unlock()

	s.taskCacheMu.RLock()
	defer s.taskCacheMu.RUnlock()
	if !s.taskCache.loaded {
		return false
	}
	c.preloadedTaskKeys = make(map[string]bool, len(taskKeys))
	c.checkedSeedIDs = make(map[string]bool, len(taskKeys))
	c.takenSeedIDs = make(map[string]bool)
	for _, sk := range taskKeys {
		c.preloadedTaskKeys[sk] = true
		if tid, ok := s.taskCache.bySyncKey[sk]; ok {
			if t, ok2 := s.taskCache.byID[tid]; ok2 {
				cur := cloneTaskBase(t)
				orig := cloneTaskBase(t)
				c.trackTask(&cachedTask{
					syncKey:     sk,
					task:        cur,
					existing:    &orig,
					hadExisting: true,
				})
				continue
			}
		}
		candID := seedTaskFromSyncKey(sk, time.Time{}).ID
		if candID != "" {
			c.checkedSeedIDs[candID] = true
			if _, exists := s.taskCache.byID[candID]; exists {
				c.takenSeedIDs[candID] = true
			}
		}
	}
	return true
}

// cacheApplyRemoteTasks updates hot taskCache entries after a clean task-only remote sync chunk commits.
func (s *Store) cacheApplyRemoteTasks(tasks []domain.Task) {
	if len(tasks) == 0 {
		return
	}
	s.taskCacheMu.Lock()
	s.taskCacheGen.Add(1)
	if s.taskCache.loaded {
		for _, t := range tasks {
			s.cachePutTaskLocked(t)
		}
	}
	s.taskCacheMu.Unlock()
}

// =========================================================================
// Fast Zero-JSON Deep Cloners
// =========================================================================

func cloneTimePtr(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneCheckpointValue(cp domain.Checkpoint) domain.Checkpoint {
	cp.Options = cloneStringSlice(cp.Options)
	cp.ResolvedAt = cloneTimePtr(cp.ResolvedAt)
	return cp
}

func cloneCheckpointPtr(cp domain.Checkpoint) *domain.Checkpoint {
	v := cloneCheckpointValue(cp)
	return &v
}

func cloneAttachments(in []domain.Attachment) []domain.Attachment {
	if in == nil {
		return nil
	}
	out := make([]domain.Attachment, len(in))
	copy(out, in)
	return out
}

func cloneSteps(in []domain.StepEvent) []domain.StepEvent {
	if in == nil {
		return nil
	}
	out := make([]domain.StepEvent, len(in))
	copy(out, in)
	return out
}

func cloneDispatchRequest(in *domain.DispatchRequest) *domain.DispatchRequest {
	if in == nil {
		return nil
	}
	cp := *in
	cp.TaskIDs = cloneStringSlice(in.TaskIDs)
	cp.AttachmentIDs = cloneStringSlice(in.AttachmentIDs)
	cp.ReferenceTaskIDs = cloneStringSlice(in.ReferenceTaskIDs)
	return &cp
}

func cloneWorkspaceBaseline(in *domain.WorkspaceBaseline) *domain.WorkspaceBaseline {
	if in == nil {
		return nil
	}
	cp := *in
	cp.PreExistingDirty = cloneStringMap(in.PreExistingDirty)
	return &cp
}

func cloneDevOpsStatus(in *domain.DevOpsStatus) *domain.DevOpsStatus {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneReleaseRecord(in *domain.ReleaseRecord) *domain.ReleaseRecord {
	if in == nil {
		return nil
	}
	cp := *in
	if in.Repos != nil {
		cp.Repos = make([]domain.ReleaseRepoEntry, len(in.Repos))
		for i := range in.Repos {
			r := in.Repos[i]
			r.Commits = cloneStringSlice(r.Commits)
			r.Files = cloneStringSlice(r.Files)
			cp.Repos[i] = r
		}
	}
	cp.Files = cloneStringSlice(in.Files)
	cp.Configs = cloneStringSlice(in.Configs)
	cp.Migrations = cloneStringSlice(in.Migrations)
	if in.CustomChanges != nil {
		cp.CustomChanges = make([]domain.ReleaseCustomChange, len(in.CustomChanges))
		copy(cp.CustomChanges, in.CustomChanges)
	}
	cp.Dependencies = cloneStringSlice(in.Dependencies)
	cp.VerifyPoints = cloneStringSlice(in.VerifyPoints)
	cp.ExtractWarnings = cloneStringSlice(in.ExtractWarnings)
	cp.SourceTaskIDs = cloneStringSlice(in.SourceTaskIDs)
	cp.VerifiedAt = cloneTimePtr(in.VerifiedAt)
	if in.PipelineSteps != nil {
		cp.PipelineSteps = make([]domain.ReleasePipelineStep, len(in.PipelineSteps))
		for i := range in.PipelineSteps {
			ps := in.PipelineSteps[i]
			ps.StartedAt = cloneTimePtr(ps.StartedAt)
			ps.FinishedAt = cloneTimePtr(ps.FinishedAt)
			cp.PipelineSteps[i] = ps
		}
	}
	if in.VerifyChecklist != nil {
		cp.VerifyChecklist = make([]domain.ReleaseVerifyCheckItem, len(in.VerifyChecklist))
		for i := range in.VerifyChecklist {
			vc := in.VerifyChecklist[i]
			vc.CheckedAt = cloneTimePtr(vc.CheckedAt)
			cp.VerifyChecklist[i] = vc
		}
	}
	if in.RollbackPlan != nil {
		cp.RollbackPlan = make([]domain.ReleaseRollbackEntry, len(in.RollbackPlan))
		copy(cp.RollbackPlan, in.RollbackPlan)
	}
	cp.StagedAt = cloneTimePtr(in.StagedAt)
	cp.ReleasedAt = cloneTimePtr(in.ReleasedAt)
	return &cp
}

func cloneSplitChildren(in []domain.SplitChildRecord) []domain.SplitChildRecord {
	if in == nil {
		return nil
	}
	out := make([]domain.SplitChildRecord, len(in))
	for i := range in {
		c := in[i]
		c.VersionIDs = cloneStringSlice(c.VersionIDs)
		c.ParticipantIDs = cloneStringSlice(c.ParticipantIDs)
		c.TrackerIDs = cloneStringSlice(c.TrackerIDs)
		if c.Attachments != nil {
			atts := make([]domain.SplitRefFile, len(c.Attachments))
			copy(atts, c.Attachments)
			c.Attachments = atts
		}
		c.DependsOnChildIDs = cloneStringSlice(c.DependsOnChildIDs)
		c.DependsOnLabels = cloneStringSlice(c.DependsOnLabels)
		c.StatusUpdatedAt = cloneTimePtr(c.StatusUpdatedAt)
		out[i] = c
	}
	return out
}

func taskHasExtraCloneableFields(t *domain.Task) bool {
	return (t.Tags != nil && len(t.Tags) == 0) ||
		t.SourceEvents != nil ||
		t.LinkedContexts != nil ||
		t.Fields != nil ||
		t.Comments != nil ||
		t.SourceMedia != nil ||
		t.ShelvedAt != nil ||
		t.ShelvedUntil != nil ||
		t.EndedAt != nil ||
		t.ScheduledDispatchAt != nil ||
		t.ScheduledDispatch != nil ||
		t.HandedOffAt != nil ||
		t.StartedAt != nil ||
		t.LastOutputAt != nil ||
		t.NeedsMeSince != nil ||
		t.Files != nil ||
		t.Subtasks != nil ||
		t.Baseline != nil ||
		t.ReviewFindings != nil ||
		t.ReworkHistory != nil ||
		t.QueuedMessages != nil ||
		t.DevOps != nil ||
		t.Release != nil ||
		t.SplitChildren != nil ||
		t.LastSyncedAt != nil ||
		t.CompletedAt != nil
}

func cloneTaskExtraInPlace(t *domain.Task) {
	if t.Tags != nil && len(t.Tags) == 0 {
		t.Tags = []string{}
	}
	if t.SourceEvents != nil {
		cp := make([]domain.SourceNoticeEvent, len(t.SourceEvents))
		copy(cp, t.SourceEvents)
		t.SourceEvents = cp
	}
	if t.LinkedContexts != nil {
		cp := make([]domain.LinkedContext, len(t.LinkedContexts))
		for i := range t.LinkedContexts {
			lc := t.LinkedContexts[i]
			if lc.Media != nil {
				m := make([]domain.SourceMedia, len(lc.Media))
				copy(m, lc.Media)
				lc.Media = m
			}
			lc.FedToAgentAt = cloneTimePtr(lc.FedToAgentAt)
			cp[i] = lc
		}
		t.LinkedContexts = cp
	}
	if t.Fields != nil {
		cp := make([]domain.TaskField, len(t.Fields))
		copy(cp, t.Fields)
		t.Fields = cp
	}
	if t.Comments != nil {
		cp := make([]domain.TaskComment, len(t.Comments))
		copy(cp, t.Comments)
		t.Comments = cp
	}
	if t.SourceMedia != nil {
		cp := make([]domain.SourceMedia, len(t.SourceMedia))
		copy(cp, t.SourceMedia)
		t.SourceMedia = cp
	}
	if t.ShelvedAt != nil {
		t.ShelvedAt = cloneTimePtr(t.ShelvedAt)
	}
	if t.ShelvedUntil != nil {
		t.ShelvedUntil = cloneTimePtr(t.ShelvedUntil)
	}
	if t.EndedAt != nil {
		t.EndedAt = cloneTimePtr(t.EndedAt)
	}
	if t.ScheduledDispatchAt != nil {
		t.ScheduledDispatchAt = cloneTimePtr(t.ScheduledDispatchAt)
	}
	if t.ScheduledDispatch != nil {
		t.ScheduledDispatch = cloneDispatchRequest(t.ScheduledDispatch)
	}
	if t.HandedOffAt != nil {
		t.HandedOffAt = cloneTimePtr(t.HandedOffAt)
	}
	if t.StartedAt != nil {
		t.StartedAt = cloneTimePtr(t.StartedAt)
	}
	if t.LastOutputAt != nil {
		t.LastOutputAt = cloneTimePtr(t.LastOutputAt)
	}
	if t.NeedsMeSince != nil {
		t.NeedsMeSince = cloneTimePtr(t.NeedsMeSince)
	}
	if t.Files != nil {
		cp := make([]domain.FileChange, len(t.Files))
		copy(cp, t.Files)
		t.Files = cp
	}
	if t.Subtasks != nil {
		cp := make([]domain.BatchSubtask, len(t.Subtasks))
		copy(cp, t.Subtasks)
		t.Subtasks = cp
	}
	if t.Baseline != nil {
		t.Baseline = cloneWorkspaceBaseline(t.Baseline)
	}
	if t.ReviewFindings != nil {
		cp := make([]domain.ReviewFinding, len(t.ReviewFindings))
		copy(cp, t.ReviewFindings)
		t.ReviewFindings = cp
	}
	if t.ReworkHistory != nil {
		cp := make([]domain.ReworkRecord, len(t.ReworkHistory))
		copy(cp, t.ReworkHistory)
		t.ReworkHistory = cp
	}
	if t.QueuedMessages != nil {
		cp := make([]domain.QueuedMessage, len(t.QueuedMessages))
		copy(cp, t.QueuedMessages)
		t.QueuedMessages = cp
	}
	if t.DevOps != nil {
		t.DevOps = cloneDevOpsStatus(t.DevOps)
	}
	if t.Release != nil {
		t.Release = cloneReleaseRecord(t.Release)
	}
	if t.SplitChildren != nil {
		t.SplitChildren = cloneSplitChildren(t.SplitChildren)
	}
	if t.LastSyncedAt != nil {
		t.LastSyncedAt = cloneTimePtr(t.LastSyncedAt)
	}
	if t.CompletedAt != nil {
		t.CompletedAt = cloneTimePtr(t.CompletedAt)
	}
}

// cloneOrderedTasksBatch bulk-copies all orderedTasks and clones all Tags from a single arena slice
// (with capped capacity so append never aliases neighbors), reducing 400+ allocations to 2!
func cloneOrderedTasksBatch(st *taskCacheState) []domain.Task {
	n := len(st.orderedTasks)
	if n == 0 {
		return nil
	}
	out := make([]domain.Task, n)
	copy(out, st.orderedTasks)
	var tagArena []string
	if st.totalTags > 0 {
		tagArena = make([]string, st.totalTags)
	}
	tagPos := 0
	hasExtra := st.orderedHasExtra
	for i := range out {
		if k := len(out[i].Tags); k > 0 {
			dst := tagArena[tagPos : tagPos+k : tagPos+k]
			copy(dst, out[i].Tags)
			out[i].Tags = dst
			tagPos += k
		}
		if hasExtra[i] {
			cloneTaskExtraInPlace(&out[i])
		}
	}
	return out
}

// cloneTaskBase deep-clones a base domain.Task (excluding hydrated slices/screen which are stripped)
// without JSON round-tripping so callers can never mutate cached in-memory state.
func cloneTaskBase(t domain.Task) domain.Task {
	if len(t.Tags) > 0 {
		t.Tags = cloneStringSlice(t.Tags)
	}
	cloneTaskExtraInPlace(&t)
	stripHydratedTaskFields(&t)
	return t
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

func truncateRunes(s string, maxRunes int) string {
	if len(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func tailRunes(s string, maxRunes int) string {
	if len(s) <= maxRunes {
		return s
	}
	total := utf8.RuneCountInString(s)
	if total <= maxRunes {
		return s
	}
	skip := total - maxRunes
	for i := range s {
		if skip == 0 {
			return s[i:]
		}
		skip--
	}
	return s
}
