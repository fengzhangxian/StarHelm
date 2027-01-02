package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

const (
	defaultSplitMaxConcurrency = 3
	maxSplitMaxConcurrency     = 12
	splitJobsPersistKey        = "split_jobs_v1"
	splitJobsPersistMaxCount   = 60
	splitJobsPersistMaxAge     = 14 * 24 * time.Hour
	splitJobsTombstoneMaxAge   = 30 * 24 * time.Hour
)

type splitJobEntry struct {
	job          domain.SplitJob
	runID        uint64
	cancel       context.CancelFunc
	prevProposal *domain.SubtaskSplitProposal
	prevItems    []domain.SubtaskSplitItem
	prevStatus   domain.SplitJobStatus
}

// splitJobManager coordinates concurrent background AI split jobs and asynchronous split applications
// so desktop and mobile clients can continuously launch splits, monitor parallel progress, and review
// completed proposals without blocking or losing results on modal/tab switch.
type splitJobManager struct {
	sched          *Scheduler
	mu             sync.Mutex
	jobs           map[string]*splitJobEntry
	seq            uint64
	activeCount    int
	maxConcurrency int
	slotWake       chan struct{}

	persistMu        sync.Mutex
	persistGen       uint64
	lastPersistedGen uint64

	// Optional test hooks (nil in production).
	proposalFn         func(ctx context.Context, taskID string, opts domain.SplitProposalOptions, onStage func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error)
	applyFn            func(ctx context.Context, parentTaskID string, items []domain.SubtaskSplitItem) (domain.ApplyTaskSplitResult, error)
	leaseRenewInterval time.Duration
}

func (m *splitJobManager) findJobByRunLocked(taskID string, runID uint64, entry *splitJobEntry) (string, *splitJobEntry) {
	if e, ok := m.jobs[taskID]; ok && e != nil && e.runID == runID && (entry == nil || e == entry) {
		return taskID, e
	}
	if entry != nil {
		if curID := strings.TrimSpace(entry.job.TaskID); curID != "" {
			if e, ok := m.jobs[curID]; ok && e == entry && e.runID == runID {
				return curID, e
			}
		}
		for k, e := range m.jobs {
			if e == entry && e.runID == runID {
				return k, e
			}
		}
	}
	for k, e := range m.jobs {
		if e != nil && e.runID == runID {
			return k, e
		}
	}
	return "", nil
}

func (m *splitJobManager) findJobLocked(taskID string, entry *splitJobEntry) (string, *splitJobEntry) {
	if e, ok := m.jobs[taskID]; ok && e != nil && (entry == nil || e == entry) {
		return taskID, e
	}
	if entry != nil {
		if curID := strings.TrimSpace(entry.job.TaskID); curID != "" {
			if e, ok := m.jobs[curID]; ok && e == entry {
				return curID, e
			}
		}
		for k, e := range m.jobs {
			if e == entry {
				return k, e
			}
		}
	}
	if e, ok := m.jobs[taskID]; ok && e != nil {
		return taskID, e
	}
	return "", nil
}

func normalizeSplitMaxConcurrency(n int) int {
	if n < 1 {
		return defaultSplitMaxConcurrency
	}
	if n > maxSplitMaxConcurrency {
		return maxSplitMaxConcurrency
	}
	return n
}

func newSplitJobManager(sched *Scheduler) *splitJobManager {
	maxConc := defaultSplitMaxConcurrency
	if sched != nil && sched.store != nil {
		if cfg, err := sched.store.LoadSettings(context.Background()); err == nil && cfg.SplitMaxConcurrency > 0 {
			maxConc = normalizeSplitMaxConcurrency(cfg.SplitMaxConcurrency)
		}
	}
	m := &splitJobManager{
		sched:          sched,
		jobs:           make(map[string]*splitJobEntry),
		maxConcurrency: maxConc,
		slotWake:       make(chan struct{}),
	}
	m.loadPersisted()
	return m
}

func (m *splitJobManager) notifySlotWaitersLocked() {
	if m.slotWake != nil {
		close(m.slotWake)
	}
	m.slotWake = make(chan struct{})
}

func (m *splitJobManager) SetMaxConcurrency(n int) {
	if m == nil {
		return
	}
	norm := normalizeSplitMaxConcurrency(n)
	m.mu.Lock()
	if m.maxConcurrency != norm {
		m.maxConcurrency = norm
		m.notifySlotWaitersLocked()
	}
	m.mu.Unlock()
}

func (m *splitJobManager) MaxConcurrency() int {
	if m == nil {
		return defaultSplitMaxConcurrency
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return normalizeSplitMaxConcurrency(m.maxConcurrency)
}

func (m *splitJobManager) acquireSlot(ctx context.Context) bool {
	for {
		m.mu.Lock()
		limit := normalizeSplitMaxConcurrency(m.maxConcurrency)
		if m.activeCount < limit {
			m.activeCount++
			m.mu.Unlock()
			return true
		}
		if m.slotWake == nil {
			m.slotWake = make(chan struct{})
		}
		wake := m.slotWake
		m.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return false
		}
	}
}

func (m *splitJobManager) releaseSlot() {
	m.mu.Lock()
	if m.activeCount > 0 {
		m.activeCount--
	}
	m.notifySlotWaitersLocked()
	m.mu.Unlock()
}

// SetSplitMaxConcurrency dynamically updates the live concurrency limit for background AI split jobs.
func (s *Scheduler) SetSplitMaxConcurrency(n int) {
	if s == nil || s.splitQueue == nil {
		return
	}
	s.splitQueue.SetMaxConcurrency(n)
}

// SaveSplitMaxConcurrency persists and immediately applies the AI split concurrency limit (1..12).
func (s *Scheduler) SaveSplitMaxConcurrency(ctx context.Context, n int) (int, error) {
	norm := normalizeSplitMaxConcurrency(n)
	if s == nil || s.store == nil {
		return norm, nil
	}
	cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cur.SplitMaxConcurrency = norm
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.SetSplitMaxConcurrency(cfg.SplitMaxConcurrency)
	s.emit("state:changed", nil)
	return cfg.SplitMaxConcurrency, nil
}

// SaveSplitAmbiguityPolicy persists whether blocking requirement ambiguities still produce
// a default-assumption draft ("draft_with_warning") or pause for clarification ("clarify_first").
func (s *Scheduler) SaveSplitAmbiguityPolicy(ctx context.Context, policy string) (string, error) {
	norm := NormalizeSplitAmbiguityPolicy(policy)
	if s == nil || s.store == nil {
		return norm, nil
	}
	cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cur.SplitAmbiguityPolicy = norm
		return nil
	})
	if err != nil {
		return "", err
	}
	s.emit("state:changed", nil)
	return NormalizeSplitAmbiguityPolicy(cfg.SplitAmbiguityPolicy), nil
}

// SyncSplitClarification posts a natural-language clarification question list or confirmed decision
// back to the original Yunxiao workitem comment (or DingTalk thread) and marks synced items on the SplitJob.
func (s *Scheduler) SyncSplitClarification(ctx context.Context, req domain.SyncSplitClarificationRequest) (map[string]any, error) {
	taskID := strings.TrimSpace(req.TaskID)
	target := strings.ToLower(strings.TrimSpace(req.Target))
	content := strings.TrimSpace(req.Content)
	if taskID == "" {
		return nil, errors.New("缺少任务 ID")
	}
	if content == "" {
		return nil, errors.New("同步内容不能为空")
	}
	if target == "" {
		target = "yunxiao"
	}

	var result map[string]any
	switch target {
	case "yunxiao":
		c, err := s.AddTaskCommentWithReply(ctx, taskID, content, "", "", "")
		if err != nil {
			return nil, err
		}
		result = map[string]any{"target": "yunxiao", "comment": c}
	case "dingtalk":
		dtRes, err := s.SendDingTalkReply(ctx, domain.DingTalkReplyRequest{
			TaskID:  taskID,
			Content: content,
		}, nil)
		if err != nil {
			return nil, err
		}
		result = map[string]any{"target": "dingtalk", "reply": dtRes}
	default:
		return nil, fmt.Errorf("不支持的同步渠道：%s", target)
	}

	// Mark synced status on active SplitJob's Clarification report so UI shows clear sync trace.
	if s.splitQueue != nil {
		nowISO := time.Now().UTC().Format(time.RFC3339)
		itemSet := make(map[string]bool, len(req.ItemIDs))
		for _, id := range req.ItemIDs {
			if t := strings.TrimSpace(id); t != "" {
				itemSet[t] = true
			}
		}
		m := s.splitQueue
		m.mu.Lock()
		if e, ok := m.jobs[taskID]; ok && e.job.DeletedAt == nil && e.job.Proposal != nil && e.job.Proposal.Clarification != nil {
			rep := e.job.Proposal.Clarification
			rep.LastSyncedAt = nowISO
			if !intelSliceHasFold(rep.LastSyncedTo, target) {
				rep.LastSyncedTo = append(rep.LastSyncedTo, target)
			}
			for i := range rep.Items {
				if len(itemSet) == 0 || itemSet[rep.Items[i].ID] {
					if !intelSliceHasFold(rep.Items[i].SyncedTo, target) {
						rep.Items[i].SyncedTo = append(rep.Items[i].SyncedTo, target)
					}
				}
			}
			e.job.UpdatedAt = time.Now().UTC()
			result["job"] = cloneSplitJob(e.job)
			result["clarification"] = cloneSplitClarification(rep)
			m.emitChangedLocked(taskID, "clarification_sync")
		}
		m.mu.Unlock()
	}
	return result, nil
}

func intelSliceHasFold(list []string, target string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

func compactSplitJobForPersist(j domain.SplitJob) domain.SplitJob {
	cp := cloneSplitJob(j)
	if cp.DeletedAt != nil {
		// Tombstones only need identity & timestamps for split_jobs_union CRDT convergence.
		cp.Proposal = nil
		cp.DraftItems = nil
		cp.History = nil
		cp.Files = nil
		cp.ApplyResult = nil
		cp.MergedTasks = nil
		return cp
	}
	// Strip bulky static Yunxiao member/sprint catalogs from historical round snapshots;
	// the top-level cp.Proposal keeps them for immediate review after restart.
	for i := range cp.History {
		if cp.History[i].Proposal != nil {
			cp.History[i].Proposal.Members = nil
			cp.History[i].Proposal.Sprints = nil
			cp.History[i].Proposal.Versions = nil
			cp.History[i].Proposal.WorkitemTypes = nil
			cp.History[i].Proposal.YunxiaoProjects = nil
		}
	}
	return cp
}

func splitJobEffectiveTime(j domain.SplitJob) time.Time {
	t := j.UpdatedAt
	if j.DeletedAt != nil && j.DeletedAt.After(t) {
		t = *j.DeletedAt
	}
	if t.IsZero() {
		t = j.CreatedAt
	}
	return t
}

func (m *splitJobManager) snapshotForPersistLocked() (uint64, []domain.SplitJob) {
	m.persistGen++
	gen := m.persistGen
	if len(m.jobs) == 0 {
		return gen, []domain.SplitJob{}
	}
	now := time.Now().UTC()
	out := make([]domain.SplitJob, 0, len(m.jobs))
	for k, e := range m.jobs {
		j := e.job
		if j.DeletedAt != nil {
			if now.Sub(*j.DeletedAt) > splitJobsTombstoneMaxAge {
				delete(m.jobs, k)
				continue
			}
			out = append(out, compactSplitJobForPersist(j))
			continue
		}
		isTerminal := j.Status == domain.SplitJobDone || j.Status == domain.SplitJobFailed || j.Status == domain.SplitJobCancelled
		if isTerminal && !j.UpdatedAt.IsZero() && now.Sub(j.UpdatedAt) > splitJobsPersistMaxAge {
			if e.cancel == nil {
				delete(m.jobs, k)
			}
			continue
		}
		out = append(out, compactSplitJobForPersist(j))
	}
	sort.Slice(out, func(i, j int) bool {
		// Always prioritize live ready/active jobs over terminal ones and tombstones when capping total persisted rows.
		iLive := out[i].DeletedAt == nil
		jLive := out[j].DeletedAt == nil
		iActive := iLive && (out[i].Status == domain.SplitJobReady || isSplitJobRunningStatus(out[i].Status))
		jActive := jLive && (out[j].Status == domain.SplitJobReady || isSplitJobRunningStatus(out[j].Status))
		if iActive != jActive {
			return iActive
		}
		ti, tj := splitJobEffectiveTime(out[i]), splitJobEffectiveTime(out[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return out[i].TaskID < out[j].TaskID
	})
	if len(out) > splitJobsPersistMaxCount {
		out = out[:splitJobsPersistMaxCount]
	}
	return gen, out
}

func (m *splitJobManager) savePersisted(gen uint64, list []domain.SplitJob) {
	if m == nil || m.sched == nil || m.sched.store == nil {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if gen < m.lastPersistedGen {
		return
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.sched.store.SetKV(ctx, splitJobsPersistKey, string(raw)); err == nil {
		m.lastPersistedGen = gen
	}
}

func (m *splitJobManager) resolvePersistedSplitJobTaskID(ctx context.Context, j domain.SplitJob) string {
	if sk := strings.TrimSpace(j.TaskSyncKey); sk != "" && m != nil && m.sched != nil && m.sched.store != nil {
		if resolved, err := m.sched.store.ResolveTaskIDBySyncKey(ctx, sk); err == nil && strings.TrimSpace(resolved) != "" {
			return strings.TrimSpace(resolved)
		}
	}
	if id := strings.TrimSpace(j.TaskID); id != "" {
		return id
	}
	return strings.TrimSpace(j.TaskSyncKey)
}

// ReloadSplitJobsFromStore reloads split jobs from kv_settings after multi-host sync applies remote split_jobs_v1 updates.
func (s *Scheduler) ReloadSplitJobsFromStore(ctx context.Context) {
	if s == nil || s.splitQueue == nil {
		return
	}
	s.splitQueue.ReloadFromStore(ctx)
}

// sanitizeSplitJobLocalPaths strips foreign-host absolute paths that do not exist on this machine's
// filesystem so synced split jobs never pollute local code inspection or retry runs.
func sanitizeSplitJobLocalPaths(j *domain.SplitJob) {
	if j == nil {
		return
	}
	dirExists := func(p string) bool {
		p = strings.TrimSpace(p)
		if p == "" {
			return false
		}
		st, err := os.Stat(p)
		return err == nil && st.IsDir()
	}
	fileExists := func(p string) bool {
		p = strings.TrimSpace(p)
		if p == "" {
			return false
		}
		st, err := os.Stat(p)
		return err == nil && !st.IsDir()
	}
	if strings.TrimSpace(j.Options.RepoPath) != "" && !dirExists(j.Options.RepoPath) {
		j.Options.RepoPath = ""
	}
	if len(j.Options.RepoPaths) > 0 {
		kept := make([]string, 0, len(j.Options.RepoPaths))
		for _, rp := range j.Options.RepoPaths {
			if dirExists(rp) {
				kept = append(kept, rp)
			}
		}
		j.Options.RepoPaths = kept
	}
	if len(j.Options.FilePaths) > 0 {
		kept := make([]string, 0, len(j.Options.FilePaths))
		for _, fp := range j.Options.FilePaths {
			if fileExists(fp) {
				kept = append(kept, fp)
			}
		}
		j.Options.FilePaths = kept
	}
	if len(j.RemovedFilePaths) > 0 {
		kept := make([]string, 0, len(j.RemovedFilePaths))
		for _, fp := range j.RemovedFilePaths {
			if fileExists(fp) {
				kept = append(kept, fp)
			}
		}
		j.RemovedFilePaths = kept
	}
	for i := range j.Files {
		if strings.TrimSpace(j.Files[i].StoredPath) != "" && !fileExists(j.Files[i].StoredPath) {
			j.Files[i].StoredPath = ""
		}
	}
}

// ReloadFromStore merges persisted/synced split jobs from SQLite KV into the live in-memory queue
// while preserving any locally running jobs and emitting `split:changed` so the UI refreshes immediately.
func (m *splitJobManager) ReloadFromStore(ctx context.Context) {
	if m == nil || m.sched == nil || m.sched.store == nil {
		return
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	raw, err := m.sched.store.GetKV(ctx, splitJobsPersistKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var saved []domain.SplitJob
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		return
	}
	now := time.Now().UTC()
	resolvedList := make([]domain.SplitJob, 0, len(saved))
	for _, j := range saved {
		id := m.resolvePersistedSplitJobTaskID(ctx, j)
		if id == "" {
			continue
		}
		j.TaskID = id
		if j.DeletedAt != nil {
			if now.Sub(*j.DeletedAt) > splitJobsTombstoneMaxAge {
				continue
			}
			resolvedList = append(resolvedList, j)
			continue
		}
		if tk, tErr := m.sched.store.GetTask(ctx, id); tErr == nil && tk != nil {
			if strings.TrimSpace(j.TaskSyncKey) == "" {
				j.TaskSyncKey = taskCanonicalSyncKey(*tk)
			}
			if tk.Status == domain.StatusDone || tk.Status == domain.StatusArchived || tk.Status == domain.StatusFailed {
				continue
			}
		}
		isTerminal := j.Status == domain.SplitJobDone || j.Status == domain.SplitJobFailed || j.Status == domain.SplitJobCancelled
		if isTerminal && !j.UpdatedAt.IsZero() && now.Sub(j.UpdatedAt) > splitJobsPersistMaxAge {
			continue
		}
		if j.Status == domain.SplitJobReady && !splitJobHasReviewableContent(j) && j.Proposal != nil {
			j.Proposal.Items = nil
		}
		sanitizeSplitJobLocalPaths(&j)
		resolvedList = append(resolvedList, j)
	}

	m.mu.Lock()
	changed := false
	for _, j := range resolvedList {
		id := j.TaskID
		cur := m.jobs[id]
		oldKey := ""
		if cur == nil && strings.TrimSpace(j.TaskSyncKey) != "" {
			for k, existing := range m.jobs {
				if existing != nil && strings.EqualFold(strings.TrimSpace(existing.job.TaskSyncKey), strings.TrimSpace(j.TaskSyncKey)) {
					cur = existing
					oldKey = k
					break
				}
			}
		}
		// Never clobber a split job that is actively running on this host!
		if cur != nil && cur.job.DeletedAt == nil && (cur.cancel != nil || (!m.sched.isOwnedByOtherHost(cur.job.OwnerHostID) && isSplitJobRunningStatus(cur.job.Status))) {
			if oldKey != "" && oldKey != id {
				cur.job.TaskID = id
				delete(m.jobs, oldKey)
				m.jobs[id] = cur
				changed = true
			}
			continue
		}
		if cur == nil {
			m.jobs[id] = &splitJobEntry{job: cloneSplitJob(j)}
			changed = true
			continue
		}
		remoteTs := splitJobEffectiveTime(j)
		localTs := splitJobEffectiveTime(cur.job)
		shouldReplace := remoteTs.After(localTs) ||
			(j.DeletedAt != nil && cur.job.DeletedAt == nil && !remoteTs.Before(localTs)) ||
			(oldKey != "" && oldKey != id)
		if shouldReplace {
			if oldKey != "" && oldKey != id {
				delete(m.jobs, oldKey)
			}
			m.jobs[id] = &splitJobEntry{job: cloneSplitJob(j)}
			changed = true
		}
	}
	summaries := m.summariesLocked()
	m.mu.Unlock()

	if changed {
		m.sched.emit("split:changed", map[string]any{
			"taskId": "",
			"jobs":   summaries,
			"reason": "sync_reload",
		})
	}
}

func (m *splitJobManager) loadPersisted() {
	if m == nil || m.sched == nil || m.sched.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := m.sched.store.GetKV(ctx, splitJobsPersistKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var saved []domain.SplitJob
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		return
	}
	now := time.Now().UTC()
	changed := false
	m.mu.Lock()
	for _, j := range saved {
		id := m.resolvePersistedSplitJobTaskID(ctx, j)
		if id == "" {
			continue
		}
		if id != j.TaskID {
			j.TaskID = id
			changed = true
		}
		if j.DeletedAt != nil {
			if now.Sub(*j.DeletedAt) > splitJobsTombstoneMaxAge {
				changed = true
				continue
			}
			m.jobs[id] = &splitJobEntry{job: j}
			continue
		}
		// Prune ghost split jobs whose parent task was done, failed, or archived before restart;
		// preserve jobs with TaskSyncKey even if the synced task has not arrived locally yet.
		if tk, tErr := m.sched.store.GetTask(ctx, id); tErr == nil {
			if tk != nil {
				if strings.TrimSpace(j.TaskSyncKey) == "" {
					j.TaskSyncKey = taskCanonicalSyncKey(*tk)
					changed = true
				}
				if tk.Status == domain.StatusDone || tk.Status == domain.StatusArchived || tk.Status == domain.StatusFailed {
					changed = true
					continue
				}
			} else if strings.TrimSpace(j.TaskSyncKey) == "" {
				changed = true
				continue
			}
		}
		isTerminal := j.Status == domain.SplitJobDone || j.Status == domain.SplitJobFailed || j.Status == domain.SplitJobCancelled
		if isTerminal && !j.UpdatedAt.IsZero() && now.Sub(j.UpdatedAt) > splitJobsPersistMaxAge {
			changed = true
			continue
		}
		// Recover any jobs that were mid-flight when the previous process exited.
		switch j.Status {
		case domain.SplitJobQueued, domain.SplitJobPreparing, domain.SplitJobAnalyzing:
			changed = true
			j.UpdatedAt = now
			j.FinishedAt = &now
			hasDraft := len(j.DraftItems) > 0 || (j.Proposal != nil && (len(j.Proposal.Items) > 0 || j.Proposal.Clarification != nil))
			if hasDraft {
				if len(j.DraftItems) == 0 && j.Proposal != nil {
					j.DraftItems = cloneSplitItems(j.Proposal.Items)
				}
				j.Status = domain.SplitJobReady
				if len(j.DraftItems) > 0 {
					j.Stage = fmt.Sprintf("重启后已恢复上一轮方案（%d 条子任务）", len(j.DraftItems))
					j.Notice = "上次拆单因应用重启中断，已保留上一轮可审阅方案"
				} else {
					j.Stage = "重启后已恢复上一轮需求预审"
					j.Notice = "上次预审复核因应用重启中断，已保留上一轮预审结论"
				}
			} else {
				j.Status = domain.SplitJobFailed
				j.Stage = "因应用重启中断，可点击重试"
				j.Error = "上次拆单进行中应用被重启，点击重试可继续"
			}
		case domain.SplitJobApplying:
			changed = true
			j.UpdatedAt = now
			j.FinishedAt = &now
			j.Status = domain.SplitJobReady
			j.Stage = "建单因重启中断，请核对后重试"
			j.Notice = "上次建单提交过程中应用被重启，建议核对已有子单后再提交"
		case domain.SplitJobReady:
			// Auto-heal zombie "ready" jobs whose draft items were discarded (e.g. legacy empty DraftItems with stale Proposal.Items).
			if !splitJobHasReviewableContent(j) {
				hasPreSplitConfig := len(j.Files) > 0 || len(j.Options.MergedTaskIDs) > 0 || len(j.MergedTasks) > 0
				if hasPreSplitConfig {
					if j.Proposal != nil && len(j.Proposal.Items) > 0 {
						j.Proposal.Items = nil
						changed = true
					}
				} else {
					changed = true
					delAt := now
					j.Status = domain.SplitJobCancelled
					j.DeletedAt = &delAt
					j.UpdatedAt = now
					j.FinishedAt = &now
					j.Stage = ""
					j.Notice = ""
					j.History = nil
					j.Round = 0
					if j.Proposal != nil {
						j.Proposal.Items = nil
						j.Proposal.Rationale = ""
						j.Proposal.Warnings = nil
						j.Proposal.Clarification = nil
					}
				}
			}
		}
		m.jobs[id] = &splitJobEntry{job: j}
	}
	var gen uint64
	var toSave []domain.SplitJob
	if changed {
		gen, toSave = m.snapshotForPersistLocked()
	}
	m.mu.Unlock()
	if changed {
		m.savePersisted(gen, toSave)
	}
}

func isSplitJobRunningStatus(st domain.SplitJobStatus) bool {
	return st == domain.SplitJobQueued || st == domain.SplitJobPreparing || st == domain.SplitJobAnalyzing || st == domain.SplitJobApplying
}

// splitJobHasReviewableContent reports whether a SplitJobReady entry still has user-reviewable
// draft items, a held requirement pre-check report, or a retryable apply error.
func splitJobHasReviewableContent(j domain.SplitJob) bool {
	if len(j.DraftItems) > 0 {
		return true
	}
	if j.Proposal != nil && j.Proposal.Clarification != nil && j.Proposal.Clarification.DraftHeld {
		return true
	}
	if strings.TrimSpace(j.Error) != "" {
		return true
	}
	return false
}

func splitJobSortRank(st domain.SplitJobStatus) int {
	switch st {
	case domain.SplitJobAnalyzing, domain.SplitJobPreparing:
		return 0
	case domain.SplitJobApplying:
		return 1
	case domain.SplitJobQueued:
		return 2
	case domain.SplitJobReady:
		return 3
	case domain.SplitJobFailed:
		return 4
	case domain.SplitJobCancelled:
		return 5
	case domain.SplitJobDone:
		return 6
	default:
		return 7
	}
}

func cloneSplitItems(src []domain.SubtaskSplitItem) []domain.SubtaskSplitItem {
	if len(src) == 0 {
		return nil
	}
	out := make([]domain.SubtaskSplitItem, len(src))
	for i, it := range src {
		cp := it
		if it.CreateLocalTask != nil {
			v := *it.CreateLocalTask
			cp.CreateLocalTask = &v
		}
		if len(it.VersionIDs) > 0 {
			cp.VersionIDs = append([]string(nil), it.VersionIDs...)
		}
		if len(it.ParticipantIDs) > 0 {
			cp.ParticipantIDs = append([]string(nil), it.ParticipantIDs...)
		}
		if len(it.TrackerIDs) > 0 {
			cp.TrackerIDs = append([]string(nil), it.TrackerIDs...)
		}
		if len(it.Attachments) > 0 {
			cp.Attachments = append([]domain.SplitRefFile(nil), it.Attachments...)
		}
		out[i] = cp
	}
	return out
}

func cloneSplitProposal(p *domain.SubtaskSplitProposal) *domain.SubtaskSplitProposal {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Items = cloneSplitItems(p.Items)
	if len(p.Warnings) > 0 {
		cp.Warnings = append([]string(nil), p.Warnings...)
	}
	if len(p.InspectedRepos) > 0 {
		cp.InspectedRepos = append([]string(nil), p.InspectedRepos...)
	}
	if len(p.AutoRefFiles) > 0 {
		cp.AutoRefFiles = append([]domain.SplitRefFile(nil), p.AutoRefFiles...)
	}
	if len(p.YunxiaoProjects) > 0 {
		cp.YunxiaoProjects = append([]domain.YunxiaoProjectOption(nil), p.YunxiaoProjects...)
	}
	if len(p.Members) > 0 {
		cp.Members = append([]domain.TaskMemberOption(nil), p.Members...)
	}
	if len(p.WorkitemTypes) > 0 {
		cp.WorkitemTypes = append([]domain.YunxiaoWorkitemTypeOption(nil), p.WorkitemTypes...)
	}
	if len(p.Sprints) > 0 {
		cp.Sprints = append([]domain.YunxiaoSprintOption(nil), p.Sprints...)
	}
	if len(p.Versions) > 0 {
		cp.Versions = append([]domain.YunxiaoVersionOption(nil), p.Versions...)
	}
	if len(p.SplitRoles) > 0 {
		cp.SplitRoles = append([]domain.SplitRoleConfig(nil), p.SplitRoles...)
	}
	if p.SplitMemberProfiles != nil {
		cp.SplitMemberProfiles = make([]domain.SplitMemberProfile, len(p.SplitMemberProfiles))
		for i, mp := range p.SplitMemberProfiles {
			cp.SplitMemberProfiles[i] = mp
			if len(mp.Roles) > 0 {
				cp.SplitMemberProfiles[i].Roles = append([]string(nil), mp.Roles...)
			}
		}
	}
	if len(p.SavedRoleAssignees) > 0 {
		cp.SavedRoleAssignees = make(map[string]domain.SplitRoleAssignee, len(p.SavedRoleAssignees))
		for k, v := range p.SavedRoleAssignees {
			cp.SavedRoleAssignees[k] = v
		}
	}
	cp.Clarification = cloneSplitClarification(p.Clarification)
	return &cp
}

func cloneSplitClarification(rep *domain.SplitClarificationReport) *domain.SplitClarificationReport {
	if rep == nil {
		return nil
	}
	cp := *rep
	if len(rep.LastSyncedTo) > 0 {
		cp.LastSyncedTo = append([]string(nil), rep.LastSyncedTo...)
	}
	if len(rep.Items) > 0 {
		cp.Items = make([]domain.SplitClarificationItem, len(rep.Items))
		for i, it := range rep.Items {
			cp.Items[i] = it
			if len(it.SyncedTo) > 0 {
				cp.Items[i].SyncedTo = append([]string(nil), it.SyncedTo...)
			}
		}
	}
	if len(rep.DismissedItems) > 0 {
		cp.DismissedItems = append([]domain.SplitClarificationDismissed(nil), rep.DismissedItems...)
	}
	if rep.Coverage != nil {
		cov := *rep.Coverage
		if len(rep.Coverage.InspectedRepos) > 0 {
			cov.InspectedRepos = append([]string(nil), rep.Coverage.InspectedRepos...)
		}
		if len(rep.Coverage.CheckedFiles) > 0 {
			cov.CheckedFiles = append([]string(nil), rep.Coverage.CheckedFiles...)
		}
		if len(rep.Coverage.ExternalLinks) > 0 {
			cov.ExternalLinks = append([]string(nil), rep.Coverage.ExternalLinks...)
		}
		if len(rep.Coverage.BlindSpots) > 0 {
			cov.BlindSpots = append([]string(nil), rep.Coverage.BlindSpots...)
		}
		cp.Coverage = &cov
	}
	return &cp
}

func cloneSplitJob(j domain.SplitJob) domain.SplitJob {
	cp := j
	if j.StartedAt != nil {
		t := *j.StartedAt
		cp.StartedAt = &t
	}
	if j.FinishedAt != nil {
		t := *j.FinishedAt
		cp.FinishedAt = &t
	}
	if j.DeletedAt != nil {
		t := *j.DeletedAt
		cp.DeletedAt = &t
	}
	cp.Proposal = cloneSplitProposal(j.Proposal)
	cp.DraftItems = cloneSplitItems(j.DraftItems)
	if len(j.Options.LockedRoles) > 0 {
		cp.Options.LockedRoles = append([]string(nil), j.Options.LockedRoles...)
	}
	if len(j.Options.RepoPaths) > 0 {
		cp.Options.RepoPaths = append([]string(nil), j.Options.RepoPaths...)
	}
	if len(j.Options.FilePaths) > 0 {
		cp.Options.FilePaths = append([]string(nil), j.Options.FilePaths...)
	}
	if len(j.Options.MergedTaskIDs) > 0 {
		cp.Options.MergedTaskIDs = append([]string(nil), j.Options.MergedTaskIDs...)
	}
	if len(j.MergedTasks) > 0 {
		cp.MergedTasks = append([]domain.SplitMergedTaskSummary(nil), j.MergedTasks...)
	}
	cp.Options.DraftItems = cloneSplitItems(j.Options.DraftItems)
	if len(j.Options.RevisionHistory) > 0 {
		cp.Options.RevisionHistory = append([]domain.SplitRevisionTurn(nil), j.Options.RevisionHistory...)
	}
	if len(j.Options.Clarifications) > 0 {
		cp.Options.Clarifications = make([]domain.SplitClarificationItem, len(j.Options.Clarifications))
		for i, c := range j.Options.Clarifications {
			cp.Options.Clarifications[i] = c
			if len(c.SyncedTo) > 0 {
				cp.Options.Clarifications[i].SyncedTo = append([]string(nil), c.SyncedTo...)
			}
		}
	}
	if len(j.History) > 0 {
		cp.History = make([]domain.SplitRoundSnapshot, len(j.History))
		for i, h := range j.History {
			hcp := h
			hcp.Proposal = cloneSplitProposal(h.Proposal)
			hcp.Items = cloneSplitItems(h.Items)
			cp.History[i] = hcp
		}
	}
	if len(j.Files) > 0 {
		cp.Files = append([]domain.SplitRefFile(nil), j.Files...)
	}
	if len(j.RemovedFilePaths) > 0 {
		cp.RemovedFilePaths = append([]string(nil), j.RemovedFilePaths...)
	}
	if j.ApplyResult != nil {
		ar := *j.ApplyResult
		if len(ar.CreatedLocal) > 0 {
			ar.CreatedLocal = append([]domain.Task(nil), ar.CreatedLocal...)
		}
		if len(ar.SplitChildren) > 0 {
			ar.SplitChildren = append([]domain.SplitChildRecord(nil), ar.SplitChildren...)
		}
		if len(ar.Warnings) > 0 {
			ar.Warnings = append([]string(nil), ar.Warnings...)
		}
		cp.ApplyResult = &ar
	}
	return cp
}

func summarizeSplitJob(j domain.SplitJob) domain.SplitJobSummary {
	itemCnt := len(j.DraftItems)
	if itemCnt == 0 && j.Status != domain.SplitJobReady && j.Proposal != nil {
		itemCnt = len(j.Proposal.Items)
	}
	selfOnly := false
	items := j.DraftItems
	if len(items) == 0 && j.Status != domain.SplitJobReady && j.Proposal != nil {
		items = j.Proposal.Items
	}
	mode := j.Mode
	if mode == "" && j.Proposal != nil {
		mode = j.Proposal.Mode
	}
	if mode == "requirement" && len(items) > 0 {
		selfOnly = true
		for _, it := range items {
			if strings.ToLower(strings.TrimSpace(it.OwnerScope)) != "self" {
				selfOnly = false
				break
			}
		}
	}
	clarTotal, clarBlocking := 0, 0
	draftHeld := false
	if j.Proposal != nil && j.Proposal.Clarification != nil {
		clarTotal, clarBlocking = intelCountUnresolvedClarifications(j.Proposal.Clarification)
		draftHeld = j.Proposal.Clarification.DraftHeld
	}
	sum := domain.SplitJobSummary{
		TaskID:                     j.TaskID,
		TaskSyncKey:                j.TaskSyncKey,
		OwnerHostID:                j.OwnerHostID,
		TaskTitle:                  j.TaskTitle,
		Source:                     j.Source,
		SourceLabel:                j.SourceLabel,
		SourceProject:              j.SourceProject,
		Status:                     j.Status,
		Stage:                      j.Stage,
		Round:                      j.Round,
		Mode:                       mode,
		ItemCount:                  itemCnt,
		ClarificationCount:         clarTotal,
		BlockingClarificationCount: clarBlocking,
		DraftHeld:                  draftHeld,
		SelfOnly:                   selfOnly,
		Engine:        j.Engine,
		Error:         j.Error,
		Notice:        j.Notice,
		CreatedAt:     j.CreatedAt,
		StartedAt:     j.StartedAt,
		UpdatedAt:     j.UpdatedAt,
		FinishedAt:    j.FinishedAt,
	}
	if j.ApplyResult != nil {
		sum.YunxiaoCreated = j.ApplyResult.YunxiaoCreated
		sum.YunxiaoFailed = j.ApplyResult.YunxiaoFailed
		sum.LocalCreated = len(j.ApplyResult.CreatedLocal)
	}
	if len(j.MergedTasks) > 0 {
		sum.MergedTasks = append([]domain.SplitMergedTaskSummary(nil), j.MergedTasks...)
	}
	return sum
}

func (s *Scheduler) splitParentCtx() context.Context {
	s.mu.Lock()
	ctx := s.bgCtx
	s.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (m *splitJobManager) emitChangedLocked(taskID string, reason ...string) {
	summaries := m.summariesLocked()
	persistGen, persistList := m.snapshotForPersistLocked()
	r := ""
	if len(reason) > 0 {
		r = reason[0]
	}
	m.mu.Unlock()
	m.persistAndEmit(persistGen, persistList, taskID, summaries, r)
	m.mu.Lock()
}

func (m *splitJobManager) persistAndEmit(gen uint64, list []domain.SplitJob, taskID string, summaries []domain.SplitJobSummary, reason string) {
	if m == nil {
		return
	}
	m.persistMu.Lock()
	if gen < m.lastPersistedGen {
		m.persistMu.Unlock()
		return
	}
	if m.sched != nil && m.sched.store != nil {
		if raw, err := json.Marshal(list); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := m.sched.store.SetKV(ctx, splitJobsPersistKey, string(raw)); err == nil {
				m.lastPersistedGen = gen
			}
			cancel()
		}
	} else {
		m.lastPersistedGen = gen
	}
	m.persistMu.Unlock()
	if m.sched != nil {
		payload := map[string]any{
			"taskId": taskID,
			"jobs":   summaries,
		}
		if reason != "" {
			payload["reason"] = reason
		}
		m.sched.emit("split:changed", payload)
	}
}

func (m *splitJobManager) summariesLocked() []domain.SplitJobSummary {
	if len(m.jobs) == 0 {
		return []domain.SplitJobSummary{}
	}
	out := make([]domain.SplitJobSummary, 0, len(m.jobs))
	for _, e := range m.jobs {
		if e.job.DeletedAt != nil {
			continue
		}
		if e.job.Status == domain.SplitJobReady && !splitJobHasReviewableContent(e.job) {
			continue
		}
		out = append(out, summarizeSplitJob(e.job))
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := splitJobSortRank(out[i].Status), splitJobSortRank(out[j].Status)
		if ri != rj {
			return ri < rj
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].TaskID < out[j].TaskID
	})
	return out
}

func (s *Scheduler) ListSplitJobSummaries() []domain.SplitJobSummary {
	if s == nil || s.splitQueue == nil {
		return nil
	}
	m := s.splitQueue
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.summariesLocked()
}

// MirrorRemoteSplitJob immediately reflects a policy-forwarded remote split job in the local
// in-memory queue (without overwriting any locally running job) and emits split:changed.
func (s *Scheduler) MirrorRemoteSplitJob(job domain.SplitJob) {
	if s == nil || s.splitQueue == nil || strings.TrimSpace(job.TaskID) == "" {
		return
	}
	m := s.splitQueue
	m.mu.Lock()
	cur := m.jobs[job.TaskID]
	if cur != nil && cur.job.DeletedAt == nil && (cur.cancel != nil || (!s.isOwnedByOtherHost(cur.job.OwnerHostID) && isSplitJobRunningStatus(cur.job.Status))) {
		m.mu.Unlock()
		return
	}
	clone := cloneSplitJob(job)
	sanitizeSplitJobLocalPaths(&clone)
	m.jobs[job.TaskID] = &splitJobEntry{job: clone}
	summaries := m.summariesLocked()
	m.mu.Unlock()
	s.emit("split:changed", map[string]any{
		"taskId": job.TaskID,
		"jobs":   summaries,
		"reason": "remote_mirror",
	})
}

func (s *Scheduler) ListSplitJobs() []domain.SplitJob {
	if s == nil || s.splitQueue == nil {
		return nil
	}
	m := s.splitQueue
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.jobs) == 0 {
		return []domain.SplitJob{}
	}
	out := make([]domain.SplitJob, 0, len(m.jobs))
	for _, e := range m.jobs {
		if e.job.DeletedAt != nil {
			continue
		}
		out = append(out, cloneSplitJob(e.job))
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := splitJobSortRank(out[i].Status), splitJobSortRank(out[j].Status)
		if ri != rj {
			return ri < rj
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].TaskID < out[j].TaskID
	})
	return out
}

func (s *Scheduler) GetSplitJob(taskID string) (domain.SplitJob, bool) {
	if s == nil || s.splitQueue == nil {
		return domain.SplitJob{}, false
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return domain.SplitJob{}, false
	}
	m := s.splitQueue
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.jobs[id]
	if !ok || e.job.DeletedAt != nil {
		return domain.SplitJob{}, false
	}
	return cloneSplitJob(e.job), true
}

// StartSplitJob queues and runs a non-blocking AI/rule split proposal job for taskID.
func (s *Scheduler) StartSplitJob(ctx context.Context, taskID string, opts domain.SplitProposalOptions) (domain.SplitJob, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return domain.SplitJob{}, errors.New("缺少任务 ID")
	}
	task, err := s.store.GetTask(ctx, id)
	if err != nil {
		return domain.SplitJob{}, err
	}
	if task == nil {
		return domain.SplitJob{}, errors.New("任务不存在")
	}

	// Pre-validate repo selection synchronously so invalid config fails immediately with clear message.
	cfg, _ := s.store.LoadSettings(ctx)
	if _, _, repoErr := intelResolveSplitCodeRepos(*task, cfg, opts); repoErr != nil {
		return domain.SplitJob{}, repoErr
	}

	// Pre-load merged task summaries BEFORE acquiring m.mu to avoid holding the queue lock across SQLite I/O.
	preloadedMerged := make(map[string]domain.SplitMergedTaskSummary, len(opts.MergedTaskIDs))
	for _, rawMID := range opts.MergedTaskIDs {
		mid := strings.TrimSpace(rawMID)
		if mid == "" || mid == id {
			continue
		}
		if _, exists := preloadedMerged[mid]; exists {
			continue
		}
		if mt, mErr := s.store.GetTask(ctx, mid); mErr == nil && mt != nil {
			preloadedMerged[mid] = domain.SplitMergedTaskSummary{
				ID:            mt.ID,
				Title:         mt.Title,
				Source:        mt.Source,
				SourceLabel:   mt.SourceLabel,
				SourceProject: mt.SourceProject,
			}
		}
	}

	m := s.splitQueue
	now := time.Now().UTC()
	taskSyncKey := taskCanonicalSyncKey(*task)

	m.mu.Lock()
	existing := m.jobs[id]
	if existing != nil && existing.job.DeletedAt != nil {
		// Revive a previously soft-deleted split job cleanly on explicit new StartSplitJob.
		existing = nil
	}
	if existing != nil && existing.job.Status == domain.SplitJobApplying {
		m.mu.Unlock()
		return domain.SplitJob{}, errors.New("该任务正在创建子单，请稍候")
	}
	if existing != nil && existing.cancel != nil {
		existing.cancel()
		existing.cancel = nil
	}

	m.seq++
	runID := m.seq
	runCtx, cancelFn := context.WithCancel(s.splitParentCtx())

	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode != "requirement" && mode != "steps" {
		if existing != nil && (existing.job.Mode == "requirement" || existing.job.Mode == "steps") {
			mode = existing.job.Mode
		} else if intelIsProductRequirement(*task) {
			mode = "requirement"
		} else {
			mode = "steps"
		}
	}
	opts.Mode = mode

	var entry *splitJobEntry
	if existing != nil {
		entry = existing
	} else {
		entry = &splitJobEntry{
			job: domain.SplitJob{
				TaskID:      id,
				TaskSyncKey: taskSyncKey,
				CreatedAt:   now,
			},
		}
		m.jobs[id] = entry
	}
	entry.job.TaskSyncKey = taskSyncKey
	entry.job.DeletedAt = nil

	// Save previous good proposal so follow-up cancellation/fallback preserves prior items.
	if opts.FreshReset {
		entry.prevProposal = nil
		entry.prevItems = nil
		entry.prevStatus = ""
		entry.job.Proposal = nil
		entry.job.History = nil
		entry.job.DraftItems = nil
		entry.job.Round = 0
	} else if len(entry.job.DraftItems) > 0 || (entry.job.Proposal != nil && entry.job.Proposal.Clarification != nil) {
		entry.prevProposal = cloneSplitProposal(entry.job.Proposal)
		entry.prevItems = cloneSplitItems(entry.job.DraftItems)
		entry.prevStatus = entry.job.Status
	}

	// Fill DraftItems/RevisionHistory/MergedTaskIDs/PrevCodeInspected/Clarifications from job state if caller omitted them on a follow-up.
	if !opts.FreshReset {
		if entry.prevProposal != nil && entry.prevProposal.CodeInspected {
			opts.PrevCodeInspected = true
		}
		if len(opts.Clarifications) == 0 && entry.job.Proposal != nil && entry.job.Proposal.Clarification != nil && len(entry.job.Proposal.Clarification.Items) > 0 {
			opts.Clarifications = append([]domain.SplitClarificationItem(nil), entry.job.Proposal.Clarification.Items...)
		}
		if !opts.MergedTaskIDsExplicit && len(opts.MergedTaskIDs) == 0 && len(entry.job.Options.MergedTaskIDs) > 0 {
			opts.MergedTaskIDs = append([]string(nil), entry.job.Options.MergedTaskIDs...)
		}
	}
	if !opts.FreshReset && len(opts.DraftItems) == 0 && len(entry.job.DraftItems) > 0 {
		opts.DraftItems = cloneSplitItems(entry.job.DraftItems)
		if opts.DraftRationale == "" && entry.job.Proposal != nil {
			opts.DraftRationale = entry.job.Proposal.Rationale
		}
	}
	if !opts.FreshReset && len(opts.RevisionHistory) == 0 && len(entry.job.History) > 0 {
		start := 0
		if len(entry.job.History) > 6 {
			start = len(entry.job.History) - 6
		}
		for _, h := range entry.job.History[start:] {
			var sums []string
			for _, it := range h.Items {
				if len(sums) >= 6 {
					break
				}
				lbl := intelFallbackStr(strings.TrimSpace(it.RoleLabel), intelSplitRoleLabel(it.Role))
				sums = append(sums, fmt.Sprintf("[%s] %s", lbl, strings.TrimSpace(it.Title)))
			}
			rat := ""
			if h.Proposal != nil {
				rat = h.Proposal.Rationale
				if len(sums) == 0 && h.Proposal.Clarification != nil {
					clar := h.Proposal.Clarification
					if rat == "" {
						rat = clar.Summary
					}
					for _, ci := range clar.Items {
						if len(sums) >= 6 {
							break
						}
						sums = append(sums, fmt.Sprintf("[待澄清/%s] %s", intelFallbackStr(ci.Severity, "advisory"), intelTruncateRunes(ci.Question, 60)))
					}
					for _, di := range clar.DismissedItems {
						if len(sums) >= 8 {
							break
						}
						sums = append(sums, fmt.Sprintf("[已消除] %s", intelTruncateRunes(di.Question, 52)))
					}
				}
			}
			opts.RevisionHistory = append(opts.RevisionHistory, domain.SplitRevisionTurn{
				Round:         h.Round,
				Prompt:        h.Prompt,
				Rationale:     rat,
				ItemSummaries: sums,
			})
		}
	}

	entry.runID = runID
	entry.cancel = cancelFn
	if selfHostID := s.syncSelfHostID(); selfHostID != "" {
		entry.job.OwnerHostID = selfHostID
	}
	entry.job.TaskTitle = task.Title
	entry.job.Source = task.Source
	entry.job.SourceLabel = task.SourceLabel
	entry.job.SourceProject = task.SourceProject
	entry.job.Mode = mode
	entry.job.Options = opts
	entry.job.Status = domain.SplitJobQueued
	entry.job.Stage = "正在排队，即将开始"
	entry.job.Error = ""
	entry.job.Notice = ""
	entry.job.StartedAt = &now
	entry.job.UpdatedAt = now
	entry.job.FinishedAt = nil
	if opts.ProjectRules != "" {
		entry.job.ProjectRulesDraft = opts.ProjectRules
	}
	if len(opts.MergedTaskIDs) > 0 {
		var mSums []domain.SplitMergedTaskSummary
		seenM := map[string]bool{id: true}
		existingByID := make(map[string]domain.SplitMergedTaskSummary, len(entry.job.MergedTasks))
		for _, em := range entry.job.MergedTasks {
			existingByID[em.ID] = em
		}
		for _, rawMID := range opts.MergedTaskIDs {
			mid := strings.TrimSpace(rawMID)
			if mid == "" || seenM[mid] {
				continue
			}
			seenM[mid] = true
			if mt, ok := preloadedMerged[mid]; ok {
				mSums = append(mSums, mt)
			} else if mt, ok := existingByID[mid]; ok {
				mSums = append(mSums, mt)
			}
		}
		entry.job.MergedTasks = mSums
	} else if opts.FreshReset || opts.MergedTaskIDsExplicit {
		entry.job.MergedTasks = nil
	}

	snapshot := cloneSplitJob(entry.job)
	m.emitChangedLocked(id)
	m.mu.Unlock()

	go m.runProposalWorker(runCtx, id, runID, entry, opts)
	return snapshot, nil
}

func (m *splitJobManager) runProposalWorker(runCtx context.Context, taskID string, runID uint64, entry *splitJobEntry, opts domain.SplitProposalOptions) {
	// Acquire dynamic concurrency slot while honoring cancellation and live limit changes.
	if !m.acquireSlot(runCtx) {
		m.finishCancelled(taskID, runID, entry)
		return
	}
	defer m.releaseSlot()

	// Cross-host split job lease: prevent duplicate AI split draft generation across hosts.
	var leaseMu sync.Mutex
	var splitJobLeaseTok *domain.SyncLeaseToken
	if m.sched != nil {
		if coord := m.sched.activeSyncCoord(); coord != nil {
			parentSyncKey := taskID
			if pt, gErr := m.sched.store.GetTaskMeta(runCtx, taskID); gErr == nil && pt != nil {
				parentSyncKey = store.ComputeTaskSyncKey(*pt)
			}
			tok, won, lErr := coord.AcquireLease(runCtx, "split_job:"+parentSyncKey, fmt.Sprintf("split_job_%d", runID), 3*time.Minute)
			if lErr != nil {
				if runCtx.Err() != nil {
					m.finishCancelled(taskID, runID, entry)
					return
				}
				// Transient RPC/network failure acquiring lease: log and proceed locally rather than misreporting peer contention.
				fmt.Fprintf(os.Stderr, "[split_queue] acquire lease transient error for %s: %v (proceeding locally)\n", parentSyncKey, lErr)
			} else if !won {
				nowSkip := time.Now().UTC()
				m.mu.Lock()
				if curKey, e := m.findJobByRunLocked(taskID, runID, entry); e != nil {
					e.cancel = nil
					e.job.UpdatedAt = nowSkip
					e.job.FinishedAt = &nowSkip
					if len(e.prevItems) > 0 || (e.prevProposal != nil && e.prevProposal.Clarification != nil) {
						e.job.Status = domain.SplitJobReady
						e.job.Stage = "其他主机正在生成拆单方案，已保留当前方案"
					} else {
						e.job.Status = domain.SplitJobFailed
						e.job.Stage = "其他主机正在生成拆单方案"
						e.job.Error = "其他主机正在生成该任务的拆单方案，已跳过重复执行"
					}
					m.emitChangedLocked(curKey)
				}
				m.mu.Unlock()
				return
			} else if tok != nil {
				leaseMu.Lock()
				tokInit := *tok
				splitJobLeaseTok = &tokInit
				leaseMu.Unlock()
				if selfHostID := m.sched.syncSelfHostID(); selfHostID != "" {
					m.mu.Lock()
					if _, e := m.findJobByRunLocked(taskID, runID, entry); e != nil && strings.TrimSpace(e.job.OwnerHostID) == "" {
						e.job.OwnerHostID = selfHostID
					}
					m.mu.Unlock()
				}
				renewCtx, stopRenew := context.WithCancel(runCtx)
				renewDone := make(chan struct{})
				renewEvery := m.leaseRenewInterval
				if renewEvery <= 0 {
					renewEvery = 60 * time.Second
				}
				go func(c domain.SyncCoordinator, interval time.Duration) {
					defer close(renewDone)
					tk := time.NewTicker(interval)
					defer tk.Stop()
					for {
						select {
						case <-renewCtx.Done():
							return
						case <-tk.C:
							leaseMu.Lock()
							if splitJobLeaseTok == nil {
								leaseMu.Unlock()
								return
							}
							tokCopy := *splitJobLeaseTok
							leaseMu.Unlock()
							rCtx, rCancel := context.WithTimeout(renewCtx, 10*time.Second)
							rErr := c.RenewLease(rCtx, &tokCopy, 3*time.Minute)
							rCancel()
							if rErr == nil {
								leaseMu.Lock()
								if splitJobLeaseTok != nil && splitJobLeaseTok.LogicalName == tokCopy.LogicalName {
									*splitJobLeaseTok = tokCopy
								}
								leaseMu.Unlock()
							}
						}
					}
				}(coord, renewEvery)
				defer func(c domain.SyncCoordinator) {
					stopRenew()
					<-renewDone
					leaseMu.Lock()
					var tokCopy domain.SyncLeaseToken
					hasTok := false
					if splitJobLeaseTok != nil {
						tokCopy = *splitJobLeaseTok
						splitJobLeaseTok = nil
						hasTok = true
					}
					leaseMu.Unlock()
					if !hasTok {
						return
					}
					relCtx, relCancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer relCancel()
					_ = c.ReleaseLease(relCtx, &tokCopy)
				}(coord)
			}
		}
	}

	// Mark active start time when slot is acquired.
	m.updateStage(taskID, runID, entry, domain.SplitJobPreparing, "准备拆单上下文", true)

	onStage := func(st domain.SplitJobStatus, stage string) {
		m.updateStage(taskID, runID, entry, st, stage, false)
	}

	var prop domain.SubtaskSplitProposal
	var err error
	if m.proposalFn != nil {
		prop, err = m.proposalFn(runCtx, taskID, opts, onStage)
	} else {
		prop, err = m.sched.splitTaskProposalWithStage(runCtx, taskID, opts, onStage)
	}

	if runCtx.Err() != nil {
		m.finishCancelled(taskID, runID, entry)
		return
	}

	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	curKey, e := m.findJobByRunLocked(taskID, runID, entry)
	if e == nil {
		return
	}
	e.cancel = nil
	e.job.UpdatedAt = now
	e.job.FinishedAt = &now

	if err != nil {
		if (len(e.prevItems) > 0 || (e.prevProposal != nil && e.prevProposal.Clarification != nil)) && !opts.FreshReset {
			// Preserve prior ready proposal or clarification report on follow-up error.
			if e.job.Proposal == nil && e.prevProposal != nil {
				e.job.Proposal = cloneSplitProposal(e.prevProposal)
			}
			e.job.Status = domain.SplitJobReady
			e.job.Stage = "追问未成功，已保留上一轮方案"
			e.job.Error = err.Error()
		} else {
			e.job.Status = domain.SplitJobFailed
			e.job.Stage = "拆单失败"
			e.job.Error = err.Error()
		}
		m.emitChangedLocked(curKey)
		return
	}

	isAiFallback := false
	if opts.UseAI {
		for _, w := range prop.Warnings {
			if strings.Contains(w, "已自动回退为内置规则") {
				isAiFallback = true
				break
			}
		}
	}

	if isAiFallback && !opts.FreshReset && (len(e.prevItems) > 0 || (e.prevProposal != nil && e.prevProposal.Clarification != nil)) {
		// Keep previous good draft items intact on follow-up AI fallback, and rewrite the misleading
		// "已自动回退为内置规则拆解" notice so the user knows the previous AI proposal was preserved intact.
		rewrittenWarnings := make([]string, 0, len(prop.Warnings))
		for _, w := range prop.Warnings {
			nw := strings.ReplaceAll(w, "AI 拆单调用未成功", "AI 追问调整未成功")
			nw = strings.ReplaceAll(nw, "已自动回退为内置规则拆解", "已保留上一轮方案，可直接重试")
			rewrittenWarnings = append(rewrittenWarnings, nw)
		}
		if e.job.Proposal == nil {
			e.job.Proposal = cloneSplitProposal(e.prevProposal)
		}
		if e.job.Proposal != nil {
			e.job.Proposal.Warnings = rewrittenWarnings
		}
		e.job.DraftItems = cloneSplitItems(e.prevItems)
		e.job.Status = domain.SplitJobReady
		e.job.Stage = "AI 调整未成功，已保留上一轮方案"
		if len(rewrittenWarnings) > 0 {
			e.job.Notice = rewrittenWarnings[0]
		}
		m.emitChangedLocked(curKey)
		return
	}

	if !opts.FreshReset && !prop.CodeInspected && e.prevProposal != nil && e.prevProposal.CodeInspected {
		prop.CodeInspected = true
		if len(prop.InspectedRepos) == 0 && len(e.prevProposal.InspectedRepos) > 0 {
			prop.InspectedRepos = append([]string(nil), e.prevProposal.InspectedRepos...)
		}
		if prop.Clarification != nil && prop.Clarification.Coverage != nil && !prop.Clarification.Coverage.CodeInspected {
			cov := prop.Clarification.Coverage
			cov.CodeInspected = true
			if len(cov.InspectedRepos) == 0 {
				cov.InspectedRepos = append([]string(nil), prop.InspectedRepos...)
			}
			if len(cov.CheckedFiles) == 0 && e.prevProposal.Clarification != nil && e.prevProposal.Clarification.Coverage != nil {
				cov.CheckedFiles = append([]string(nil), e.prevProposal.Clarification.Coverage.CheckedFiles...)
			}
			filteredBlind := make([]string, 0, len(cov.BlindSpots))
			for _, bs := range cov.BlindSpots {
				if !strings.Contains(bs, "未查证本地代码库") {
					filteredBlind = append(filteredBlind, bs)
				}
			}
			cov.BlindSpots = filteredBlind
		}
	}
	if prop.Clarification != nil {
		if opts.FreshReset {
			prop.Clarification.ReviewRound = 1
			prop.Clarification.DismissedItems = mergeSplitClarificationDismissed(nil, prop.Clarification.DismissedItems, 1)
		} else {
			prevRound := 0
			var prevDismissed []domain.SplitClarificationDismissed
			if e.prevProposal != nil && e.prevProposal.Clarification != nil {
				prevRound = e.prevProposal.Clarification.ReviewRound
				if prevRound <= 0 {
					prevRound = 1
				}
				prevDismissed = e.prevProposal.Clarification.DismissedItems
				if prop.Clarification.LastSyncedAt == "" {
					prop.Clarification.LastSyncedAt = e.prevProposal.Clarification.LastSyncedAt
					prop.Clarification.LastSyncedTo = append([]string(nil), e.prevProposal.Clarification.LastSyncedTo...)
				}
			}
			if opts.ClarifyFollowUp || opts.AnalyzeOnly {
				prop.Clarification.ReviewRound = prevRound + 1
			} else if prevRound > 0 {
				prop.Clarification.ReviewRound = prevRound
			} else {
				prop.Clarification.ReviewRound = 1
			}
			prop.Clarification.DismissedItems = mergeSplitClarificationDismissed(prevDismissed, prop.Clarification.DismissedItems, prop.Clarification.ReviewRound)
		}
	}
	if opts.AnalyzeOnly && opts.PreserveDraftItems && !opts.FreshReset && len(e.prevItems) > 0 {
		prop.Items = cloneSplitItems(e.prevItems)
		if prop.Rationale == "" && e.prevProposal != nil {
			prop.Rationale = e.prevProposal.Rationale
		}
		if prop.Clarification != nil {
			prop.Clarification.DraftHeld = false
			prop.Clarification.PolicyApplied = "draft_with_warning"
		}
	}
	propCopy := cloneSplitProposal(&prop)
	nextItems := cloneSplitItems(prop.Items)
	e.job.Proposal = propCopy
	e.job.DraftItems = nextItems
	e.job.Mode = intelFallbackStr(prop.Mode, e.job.Mode)
	e.job.Engine = prop.Engine
	if len(prop.MergedTasks) > 0 {
		e.job.MergedTasks = append([]domain.SplitMergedTaskSummary(nil), prop.MergedTasks...)
	}
	if prop.ProjectRuleKey != "" {
		e.job.ProjectRuleKey = prop.ProjectRuleKey
	}
	if prop.ProjectSplitRules != "" && e.job.ProjectRulesDraft == "" {
		e.job.ProjectRulesDraft = prop.ProjectSplitRules
	}
	if !isAiFallback {
		if opts.FreshReset {
			e.job.History = nil
		}
		round := len(e.job.History) + 1
		e.job.Round = round
		e.job.History = append(e.job.History, domain.SplitRoundSnapshot{
			Round:     round,
			Prompt:    strings.TrimSpace(opts.ExtraPrompt),
			Proposal:  cloneSplitProposal(&prop),
			Items:     cloneSplitItems(nextItems),
			CreatedAt: now,
		})
		if len(e.job.History) > 10 {
			e.job.History = e.job.History[len(e.job.History)-10:]
		}
		e.job.Options.ExtraPrompt = ""
		e.job.Options.FreshReset = false
		e.job.Options.ClarifyFollowUp = false
	}
	e.job.Status = domain.SplitJobReady
	if prop.Clarification != nil && prop.Clarification.DraftHeld {
		clarTotal, clarBlk := intelCountUnresolvedClarifications(prop.Clarification)
		if opts.AnalyzeOnly {
			if clarTotal > 0 {
				e.job.Stage = fmt.Sprintf("需求预审完成（%d 项待澄清）", clarTotal)
			} else {
				e.job.Stage = "需求预审完成（需求清晰，可直接拆单）"
			}
		} else if clarBlk > 0 {
			e.job.Stage = fmt.Sprintf("需求待澄清（%d 项需优先确认）", clarBlk)
		} else {
			e.job.Stage = "需求待澄清"
		}
	} else if opts.AnalyzeOnly && opts.PreserveDraftItems && prop.Clarification != nil {
		clarTotal, _ := intelCountUnresolvedClarifications(prop.Clarification)
		if clarTotal > 0 {
			e.job.Stage = fmt.Sprintf("预审复核完成（剩余 %d 项待澄清）", clarTotal)
		} else {
			e.job.Stage = fmt.Sprintf("待澄清已消除（%d 条子任务）", len(nextItems))
		}
	} else {
		e.job.Stage = fmt.Sprintf("方案已就绪（%d 条子任务）", len(nextItems))
	}
	e.job.Error = ""
	if isAiFallback && len(prop.Warnings) > 0 {
		e.job.Notice = prop.Warnings[0]
	} else {
		e.job.Notice = ""
	}
	e.prevProposal = nil
	e.prevItems = nil
	e.prevStatus = ""
	m.emitChangedLocked(curKey)
}

func (m *splitJobManager) updateStage(taskID string, runID uint64, entry *splitJobEntry, st domain.SplitJobStatus, stage string, resetStart bool) {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	curKey, e := m.findJobByRunLocked(taskID, runID, entry)
	if e == nil {
		return
	}
	statusChanged := e.job.Status != st
	if !statusChanged && e.job.Stage == stage && !resetStart {
		return
	}
	e.job.Status = st
	e.job.Stage = stage
	if resetStart {
		e.job.StartedAt = &now
	}
	// Keep e.job.UpdatedAt stable during streaming stage text updates (e.g. "已生成 N 字")
	// so concurrent split jobs do not constantly jump around in updatedAt-ordered lists.
	if statusChanged || resetStart {
		e.job.UpdatedAt = now
	}
	m.emitChangedLocked(curKey)
}

func mergeSplitClarificationDismissed(prev, next []domain.SplitClarificationDismissed, curRound int) []domain.SplitClarificationDismissed {
	if len(prev) == 0 && len(next) == 0 {
		return nil
	}
	out := make([]domain.SplitClarificationDismissed, 0, len(prev)+len(next))
	seen := make(map[string]int, len(prev)+len(next))
	add := func(item domain.SplitClarificationDismissed, fallbackRound int) {
		q := strings.TrimSpace(item.Question)
		if q == "" {
			return
		}
		if item.Round <= 0 {
			item.Round = fallbackRound
		}
		key := intelNormalizeClarificationKey(q)
		if idx, exists := seen[key]; exists {
			if strings.TrimSpace(item.Reason) != "" {
				out[idx].Reason = strings.TrimSpace(item.Reason)
			}
			if item.Round > out[idx].Round {
				out[idx].Round = item.Round
			}
			return
		}
		seen[key] = len(out)
		out = append(out, item)
	}
	for _, p := range prev {
		add(p, p.Round)
	}
	for _, n := range next {
		add(n, curRound)
	}
	if len(out) > 20 {
		out = out[len(out)-20:]
	}
	return out
}

func (m *splitJobManager) finishCancelled(taskID string, runID uint64, entry *splitJobEntry) {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	curKey, e := m.findJobByRunLocked(taskID, runID, entry)
	if e == nil {
		return
	}
	e.cancel = nil
	e.job.UpdatedAt = now
	e.job.FinishedAt = &now
	if len(e.prevItems) > 0 || (e.prevProposal != nil && e.prevProposal.Clarification != nil) {
		e.job.Proposal = cloneSplitProposal(e.prevProposal)
		e.job.DraftItems = cloneSplitItems(e.prevItems)
		e.job.Status = domain.SplitJobReady
		e.job.Stage = "已取消本轮调整，保留上一轮方案"
		e.job.Notice = "已取消本轮调整"
	} else {
		e.job.Status = domain.SplitJobCancelled
		e.job.Stage = "已取消"
	}
	e.prevProposal = nil
	e.prevItems = nil
	e.prevStatus = ""
	m.emitChangedLocked(curKey)
}

// BatchStartSplitJobs starts split jobs for multiple task IDs concurrently (bounded by worker pool).
func (s *Scheduler) BatchStartSplitJobs(ctx context.Context, taskIDs []string, baseOpts domain.SplitProposalOptions) (domain.BatchSplitStartResult, error) {
	var res domain.BatchSplitStartResult
	if len(taskIDs) == 0 {
		return res, errors.New("请至少选择一个待拆任务")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	seen := make(map[string]bool, len(taskIDs))
	for _, rawID := range taskIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true

		// Skip tasks already actively running or applying.
		s.splitQueue.mu.Lock()
		ex := s.splitQueue.jobs[id]
		alreadyBusy := ex != nil && ex.job.DeletedAt == nil && isSplitJobRunningStatus(ex.job.Status)
		s.splitQueue.mu.Unlock()
		if alreadyBusy {
			res.Skipped = append(res.Skipped, id)
			continue
		}

		taskOpts := baseOpts
		// For batch launch with code inspection enabled and no explicit repo chosen:
		// default to "auto" when repos exist, otherwise gracefully turn off inspectCode instead of failing the batch!
		if taskOpts.UseAI && taskOpts.InspectCode && strings.TrimSpace(taskOpts.CodeInspectMode) == "" && len(taskOpts.RepoPaths) == 0 && strings.TrimSpace(taskOpts.RepoPath) == "" {
			if len(cfg.Repos) > 0 {
				taskOpts.CodeInspectMode = "auto"
			} else {
				tk, _ := s.store.GetTask(ctx, id)
				if tk != nil && (strings.TrimSpace(tk.RepoPath) != "" || strings.TrimSpace(tk.WorkspacePath) != "") {
					taskOpts.CodeInspectMode = "auto"
				} else {
					taskOpts.InspectCode = false
				}
			}
		}
		job, err := s.StartSplitJob(ctx, id, taskOpts)
		if err != nil {
			if res.Errors == nil {
				res.Errors = map[string]string{}
			}
			res.Errors[id] = err.Error()
			continue
		}
		res.Started = append(res.Started, summarizeSplitJob(job))
	}
	return res, nil
}

// CancelSplitJob cancels a queued or running split job (atomically bumping runID so exiting worker goroutines
// cannot overwrite restored prior-round state or clobber already-finished jobs).
func (s *Scheduler) CancelSplitJob(taskID string) (domain.SplitJob, bool) {
	id := strings.TrimSpace(taskID)
	if id == "" || s.splitQueue == nil {
		return domain.SplitJob{}, false
	}
	m := s.splitQueue
	m.mu.Lock()
	e, ok := m.jobs[id]
	if !ok || e.job.DeletedAt != nil {
		m.mu.Unlock()
		return domain.SplitJob{}, false
	}
	if !isSplitJobRunningStatus(e.job.Status) {
		cp := cloneSplitJob(e.job)
		m.mu.Unlock()
		return cp, false
	}
	wasApplying := e.job.Status == domain.SplitJobApplying
	m.seq++
	newRunID := m.seq
	e.runID = newRunID
	cancel := e.cancel
	e.cancel = nil
	now := time.Now().UTC()
	e.job.UpdatedAt = now
	e.job.FinishedAt = &now
	if wasApplying && (len(e.job.DraftItems) > 0 || e.job.Proposal != nil) {
		e.job.Status = domain.SplitJobReady
		e.job.Stage = "已取消建单，可重试"
		e.job.Notice = "已取消建单"
		e.job.Error = ""
	} else if len(e.prevItems) > 0 || (e.prevProposal != nil && e.prevProposal.Clarification != nil) {
		e.job.Proposal = cloneSplitProposal(e.prevProposal)
		e.job.DraftItems = cloneSplitItems(e.prevItems)
		e.job.Status = domain.SplitJobReady
		e.job.Stage = "已取消本轮调整，保留上一轮方案"
		e.job.Notice = "已取消本轮调整"
	} else {
		e.job.Status = domain.SplitJobCancelled
		e.job.Stage = "已取消"
	}
	e.prevProposal = nil
	e.prevItems = nil
	e.prevStatus = ""
	cp := cloneSplitJob(e.job)
	m.emitChangedLocked(id)
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	return cp, true
}

// RetrySplitJob retries a failed or cancelled split job with its last saved options and latest edited draft.
func (s *Scheduler) RetrySplitJob(ctx context.Context, taskID string) (domain.SplitJob, error) {
	id := strings.TrimSpace(taskID)
	job, ok := s.GetSplitJob(id)
	if !ok {
		return domain.SplitJob{}, errors.New("未找到对应的拆单记录")
	}
	opts := job.Options
	if len(job.DraftItems) > 0 {
		opts.DraftItems = cloneSplitItems(job.DraftItems)
	}
	if len(opts.Clarifications) == 0 && job.Proposal != nil && job.Proposal.Clarification != nil && len(job.Proposal.Clarification.Items) > 0 {
		opts.Clarifications = append([]domain.SplitClarificationItem(nil), job.Proposal.Clarification.Items...)
	}
	return s.StartSplitJob(ctx, id, opts)
}

// UpdateSplitJobDraft persists client edits to a job's draft items/config across views & devices.
func (s *Scheduler) UpdateSplitJobDraft(ctx context.Context, taskID string, patch domain.SplitJobDraftPatch) (domain.SplitJob, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return domain.SplitJob{}, errors.New("缺少任务 ID")
	}
	// Pre-load any newly added merged task summaries before taking m.mu.
	preloadedDraftMerged := make(map[string]domain.SplitMergedTaskSummary, len(patch.MergedTaskIDs))
	if patch.MergedTaskIDs != nil {
		for _, rawMID := range patch.MergedTaskIDs {
			mid := strings.TrimSpace(rawMID)
			if mid == "" || mid == id {
				continue
			}
			if _, ok := preloadedDraftMerged[mid]; ok {
				continue
			}
			if mt, mErr := s.store.GetTask(ctx, mid); mErr == nil && mt != nil {
				preloadedDraftMerged[mid] = domain.SplitMergedTaskSummary{
					ID:            mt.ID,
					Title:         mt.Title,
					Source:        mt.Source,
					SourceLabel:   mt.SourceLabel,
					SourceProject: mt.SourceProject,
				}
			}
		}
	}
	m := s.splitQueue
	now := time.Now().UTC()

	m.mu.Lock()
	e, ok := m.jobs[id]
	if !ok || e.job.DeletedAt != nil {
		patchHasContent := (patch.HasDraftItems && len(patch.DraftItems) > 0) ||
			(patch.HasClarification && patch.Clarification != nil && patch.Clarification.DraftHeld) ||
			(patch.Proposal != nil && (len(patch.Proposal.Items) > 0 || (patch.Proposal.Clarification != nil && patch.Proposal.Clarification.DraftHeld))) ||
			(patch.HasFiles && len(patch.Files) > 0) ||
			(patch.HasMergedTaskIDs && len(patch.MergedTaskIDs) > 0) ||
			strings.TrimSpace(patch.ProjectRulesDraft) != ""
		if !patchHasContent {
			m.mu.Unlock()
			return domain.SplitJob{}, nil
		}
		m.mu.Unlock()
		task, err := s.store.GetTask(ctx, id)
		if err != nil {
			return domain.SplitJob{}, err
		}
		if task == nil {
			return domain.SplitJob{}, errors.New("任务不存在")
		}
		tsk := taskCanonicalSyncKey(*task)
		m.mu.Lock()
		e, ok = m.jobs[id]
		if !ok || e.job.DeletedAt != nil {
			e = &splitJobEntry{
				job: domain.SplitJob{
					TaskID:        id,
					TaskSyncKey:   tsk,
					TaskTitle:     task.Title,
					Source:        task.Source,
					SourceLabel:   task.SourceLabel,
					SourceProject: task.SourceProject,
					Status:        domain.SplitJobReady,
					Stage:         "草稿编辑中",
					CreatedAt:     now,
					UpdatedAt:     now,
				},
			}
			m.jobs[id] = e
		}
	}
	if strings.TrimSpace(e.job.TaskSyncKey) == "" && s.store != nil {
		if sk, sErr := s.store.ResolveSyncKeyByTaskID(ctx, id); sErr == nil && strings.TrimSpace(sk) != "" {
			e.job.TaskSyncKey = strings.TrimSpace(sk)
		}
	}
	if e.job.Status == domain.SplitJobDone || e.job.Status == domain.SplitJobCancelled || e.job.Status == domain.SplitJobFailed || isSplitJobRunningStatus(e.job.Status) {
		cp := cloneSplitJob(e.job)
		m.mu.Unlock()
		return cp, nil
	}
	if patch.Mode != "" {
		e.job.Mode = patch.Mode
	}
	if patch.Options != nil {
		e.job.Options = *patch.Options
	}
	if patch.Proposal != nil {
		e.job.Proposal = cloneSplitProposal(patch.Proposal)
	}
	if patch.HasDraftItems {
		e.job.DraftItems = cloneSplitItems(patch.DraftItems)
		if len(patch.DraftItems) == 0 && e.job.Proposal != nil {
			e.job.Proposal.Items = nil
		}
	}
	if patch.HasClarification {
		if patch.Clarification != nil {
			if e.job.Proposal == nil {
				e.job.Proposal = &domain.SubtaskSplitProposal{TaskID: id, Mode: e.job.Mode}
			}
			e.job.Proposal.Clarification = cloneSplitClarification(patch.Clarification)
		} else if e.job.Proposal != nil {
			e.job.Proposal.Clarification = nil
		}
	}
	if patch.HasHistory {
		e.job.History = make([]domain.SplitRoundSnapshot, len(patch.History))
		for i, h := range patch.History {
			hcp := h
			hcp.Proposal = cloneSplitProposal(h.Proposal)
			hcp.Items = cloneSplitItems(h.Items)
			e.job.History[i] = hcp
		}
		e.job.Round = len(e.job.History)
	}
	if patch.HasFiles {
		e.job.Files = append([]domain.SplitRefFile(nil), patch.Files...)
	}
	if patch.RemovedFilePaths != nil {
		e.job.RemovedFilePaths = append([]string(nil), patch.RemovedFilePaths...)
	}
	if patch.ProjectRuleKey != "" {
		e.job.ProjectRuleKey = patch.ProjectRuleKey
	}
	if patch.ProjectRulesDraft != "" {
		e.job.ProjectRulesDraft = patch.ProjectRulesDraft
	}
	if patch.HasMergedTaskIDs {
		cleanMerged := make([]string, 0, len(patch.MergedTaskIDs))
		seenM := map[string]bool{id: true}
		for _, rawMID := range patch.MergedTaskIDs {
			mid := strings.TrimSpace(rawMID)
			if mid == "" || seenM[mid] {
				continue
			}
			seenM[mid] = true
			cleanMerged = append(cleanMerged, mid)
		}
		e.job.Options.MergedTaskIDs = cleanMerged
		if len(cleanMerged) == 0 {
			e.job.MergedTasks = nil
		} else {
			existingByID := make(map[string]domain.SplitMergedTaskSummary, len(e.job.MergedTasks))
			for _, mt := range e.job.MergedTasks {
				existingByID[mt.ID] = mt
			}
			var hydrated []domain.SplitMergedTaskSummary
			for _, mid := range cleanMerged {
				if mt, ok := preloadedDraftMerged[mid]; ok {
					hydrated = append(hydrated, mt)
				} else if mt, ok := existingByID[mid]; ok {
					hydrated = append(hydrated, mt)
				}
			}
			e.job.MergedTasks = hydrated
		}
	}
	e.job.UpdatedAt = now
	if e.job.Status == domain.SplitJobReady && !splitJobHasReviewableContent(e.job) {
		// All draft items & held pre-check cleared: wipe stale review fields and auto-dismiss when no pre-split files/merges remain.
		e.job.Stage = ""
		e.job.Notice = ""
		e.job.Error = ""
		e.job.History = nil
		e.job.Round = 0
		if e.job.Proposal != nil {
			e.job.Proposal.Items = nil
			e.job.Proposal.Rationale = ""
			e.job.Proposal.Warnings = nil
			e.job.Proposal.Clarification = nil
			e.job.Proposal.CodeInspected = false
			e.job.Proposal.InspectedRepos = nil
		}
		hasPreSplitConfig := len(e.job.Files) > 0 || len(e.job.Options.MergedTaskIDs) > 0 || len(e.job.MergedTasks) > 0
		if !hasPreSplitConfig {
			delAt := now
			e.job.Status = domain.SplitJobCancelled
			e.job.DeletedAt = &delAt
			e.job.FinishedAt = &now
		}
		cp := cloneSplitJob(e.job)
		m.emitChangedLocked(id)
		m.mu.Unlock()
		return cp, nil
	}
	cp := cloneSplitJob(e.job)
	m.emitChangedLocked(id, "draft")
	m.mu.Unlock()
	return cp, nil
}

// ApplySplitJobAsync runs ApplyTaskSplitWithMerged in the background so users can immediately continue
// reviewing or splitting the next requirement while Yunxiao subtasks are being created.
func (s *Scheduler) ApplySplitJobAsync(ctx context.Context, taskID string, items []domain.SubtaskSplitItem, extraMergedIDs ...string) (domain.SplitJob, error) {
	return s.ApplySplitJobAsyncWithMerged(ctx, taskID, items, extraMergedIDs, false)
}

// ApplySplitJobAsyncWithMerged runs ApplyTaskSplitWithMerged in the background. When explicitMerged is true,
// mergedTaskIDs replaces e.job.Options.MergedTaskIDs (honoring user unmerge removals even when empty).
func (s *Scheduler) ApplySplitJobAsyncWithMerged(ctx context.Context, taskID string, items []domain.SubtaskSplitItem, mergedTaskIDs []string, explicitMerged bool) (domain.SplitJob, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return domain.SplitJob{}, errors.New("缺少任务 ID")
	}
	validCnt := 0
	for _, it := range items {
		if strings.TrimSpace(it.Title) != "" {
			validCnt++
		}
	}
	if validCnt == 0 {
		return domain.SplitJob{}, errors.New("请至少填写一个子任务标题")
	}
	task, err := s.store.GetTask(ctx, id)
	if err != nil {
		return domain.SplitJob{}, err
	}
	if task == nil {
		return domain.SplitJob{}, errors.New("父任务不存在")
	}

	m := s.splitQueue
	now := time.Now().UTC()
	cleanItems := cloneSplitItems(items)
	taskSyncKey := taskCanonicalSyncKey(*task)

	m.mu.Lock()
	e, ok := m.jobs[id]
	if ok && e.job.DeletedAt != nil {
		ok = false
		e = nil
	}
	if ok && e.job.Status == domain.SplitJobApplying {
		m.mu.Unlock()
		return domain.SplitJob{}, errors.New("该任务正在创建子单，请勿重复提交")
	}
	if ok && e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	if !ok {
		e = &splitJobEntry{
			job: domain.SplitJob{
				TaskID:      id,
				TaskSyncKey: taskSyncKey,
				CreatedAt:   now,
			},
		}
		m.jobs[id] = e
	}
	e.job.TaskSyncKey = taskSyncKey
	e.job.DeletedAt = nil
	m.seq++
	runID := m.seq
	e.runID = runID
	if selfHostID := s.syncSelfHostID(); selfHostID != "" {
		e.job.OwnerHostID = selfHostID
	}
	e.job.TaskTitle = task.Title
	e.job.Source = task.Source
	e.job.SourceLabel = task.SourceLabel
	e.job.SourceProject = task.SourceProject
	e.job.DraftItems = cleanItems
	e.job.Status = domain.SplitJobApplying
	e.job.Stage = fmt.Sprintf("正在创建 %d 条子任务…", validCnt)
	e.job.Error = ""
	e.job.Notice = ""
	e.job.StartedAt = &now
	e.job.UpdatedAt = now
	e.job.FinishedAt = nil
	var mergedIDs []string
	if explicitMerged {
		seenM := map[string]bool{id: true}
		for _, mid := range mergedTaskIDs {
			cm := strings.TrimSpace(mid)
			if cm == "" || seenM[cm] {
				continue
			}
			seenM[cm] = true
			mergedIDs = append(mergedIDs, cm)
		}
		e.job.Options.MergedTaskIDs = append([]string(nil), mergedIDs...)
		if len(mergedIDs) == 0 {
			e.job.MergedTasks = nil
		}
	} else {
		mergedIDs = append([]string(nil), e.job.Options.MergedTaskIDs...)
		for _, mid := range mergedTaskIDs {
			if strings.TrimSpace(mid) != "" {
				mergedIDs = append(mergedIDs, strings.TrimSpace(mid))
			}
		}
	}
	applyCtx, applyCancel := context.WithTimeout(s.splitParentCtx(), 5*time.Minute)
	e.cancel = applyCancel
	entryPtr := e
	cp := cloneSplitJob(e.job)
	m.emitChangedLocked(id)
	m.mu.Unlock()

	go func() {
		defer applyCancel()
		var res domain.ApplyTaskSplitResult
		var aErr error
		if m.applyFn != nil {
			res, aErr = m.applyFn(applyCtx, id, cleanItems)
		} else {
			res, aErr = s.applyTaskSplitCore(applyCtx, id, cleanItems, mergedIDs)
		}
		doneAt := time.Now().UTC()
		createdAny := res.YunxiaoCreated > 0 || len(res.CreatedLocal) > 0
		formatCreatedSummary := func(r domain.ApplyTaskSplitResult) (stagePrefix, noticeItems string) {
			stageParts := []string{}
			noticeParts := []string{}
			if r.YunxiaoCreated > 0 {
				stageParts = append(stageParts, fmt.Sprintf("已建 %d 条云效单", r.YunxiaoCreated))
				noticeParts = append(noticeParts, fmt.Sprintf("%d 条云效子单", r.YunxiaoCreated))
			}
			if len(r.CreatedLocal) > 0 {
				stageParts = append(stageParts, fmt.Sprintf("%d 条进待办", len(r.CreatedLocal)))
				noticeParts = append(noticeParts, fmt.Sprintf("%d 条本地子任务", len(r.CreatedLocal)))
			}
			return strings.Join(stageParts, " · "), strings.Join(noticeParts, "、")
		}
		m.mu.Lock()
		curKey, cur := m.findJobByRunLocked(id, runID, entryPtr)
		if cur == nil {
			if createdAny {
				// CancelSplitJob bumped runID while Yunxiao or local subtasks were already created;
				// lock the job as Done with DraftItems cleared so Retry can never duplicate them.
				curKey, cur = m.findJobLocked(id, entryPtr)
				if cur != nil && cur.job.DeletedAt == nil && !isSplitJobRunningStatus(cur.job.Status) {
					resCopy := res
					cur.job.ApplyResult = &resCopy
					cur.job.DraftItems = nil
					cur.job.Status = domain.SplitJobDone
					cur.job.UpdatedAt = doneAt
					cur.job.FinishedAt = &doneAt
					stagePrefix, noticeItems := formatCreatedSummary(res)
					cur.job.Stage = fmt.Sprintf("%s（取消时部分已生效）", stagePrefix)
					if aErr != nil {
						cur.job.Notice = fmt.Sprintf("取消前已创建 %s，已锁定完成防止重复建单：%v", noticeItems, aErr)
					} else {
						cur.job.Notice = fmt.Sprintf("取消前已创建 %s，已锁定完成防止重复建单", noticeItems)
					}
					cur.job.Error = ""
					m.emitChangedLocked(curKey)
					m.mu.Unlock()
					s.emit("state:changed", nil)
					return
				}
			}
			m.mu.Unlock()
			return
		}
		cur.cancel = nil
		cur.job.UpdatedAt = doneAt
		cur.job.FinishedAt = &doneAt
		if aErr != nil {
			if createdAny {
				// Yunxiao or local subtasks were already created before a subsequent write failed;
				// mark Done with warning and clear DraftItems so clicking Retry can never duplicate them.
				resCopy := res
				cur.job.ApplyResult = &resCopy
				cur.job.DraftItems = nil
				cur.job.Status = domain.SplitJobDone
				stagePrefix, noticeItems := formatCreatedSummary(res)
				cur.job.Stage = fmt.Sprintf("%s（部分保存异常）", stagePrefix)
				cur.job.Notice = fmt.Sprintf("已创建 %s，后续写入遇到异常，已锁定完成防止重复建单：%v", noticeItems, aErr)
				cur.job.Error = ""
			} else {
				cur.job.Status = domain.SplitJobReady
				cur.job.Stage = "建单失败，可重试"
				cur.job.Error = aErr.Error()
			}
		} else if !createdAny && res.YunxiaoFailed > 0 {
			// All Yunxiao creations failed with 0 local/remote items created: keep Ready & preserve DraftItems so user can fix & retry.
			resCopy := res
			cur.job.ApplyResult = &resCopy
			cur.job.Status = domain.SplitJobReady
			cur.job.Stage = fmt.Sprintf("建单失败（%d 条失败）", res.YunxiaoFailed)
			if len(res.Warnings) > 0 {
				cur.job.Error = strings.Join(res.Warnings, "；")
			} else {
				cur.job.Error = fmt.Sprintf("%d 条云效子单创建失败，请检查配置后重试", res.YunxiaoFailed)
			}
		} else {
			resCopy := res
			cur.job.ApplyResult = &resCopy
			cur.job.DraftItems = nil
			cur.job.Status = domain.SplitJobDone
			parts := []string{}
			if res.YunxiaoCreated > 0 {
				parts = append(parts, fmt.Sprintf("已建 %d 条云效单", res.YunxiaoCreated))
			}
			if len(res.CreatedLocal) > 0 {
				parts = append(parts, fmt.Sprintf("%d 条进待办", len(res.CreatedLocal)))
			}
			if res.YunxiaoFailed > 0 {
				parts = append(parts, fmt.Sprintf("%d 条失败", res.YunxiaoFailed))
			}
			if len(parts) > 0 {
				cur.job.Stage = strings.Join(parts, " · ")
			} else {
				cur.job.Stage = fmt.Sprintf("已拆分 %d 条", len(res.SplitChildren))
			}
			cur.job.Error = ""
		}
		m.emitChangedLocked(curKey)
		m.mu.Unlock()
		if aErr == nil || createdAny {
			s.emit("state:changed", nil)
		}
	}()

	return cp, nil
}

// DismissSplitJob soft-deletes a split job from the active progress queue (cancelling first if still active)
// and writes a tombstone (DeletedAt/UpdatedAt) back to KV so split_jobs_union CRDT merge never resurrects it.
func (s *Scheduler) DismissSplitJob(taskID string) bool {
	id := strings.TrimSpace(taskID)
	if id == "" || s.splitQueue == nil {
		return false
	}
	m := s.splitQueue
	now := time.Now().UTC()
	m.mu.Lock()
	e, ok := m.jobs[id]
	if !ok || e.job.DeletedAt != nil {
		m.mu.Unlock()
		return false
	}
	if e.job.Status == domain.SplitJobApplying {
		m.mu.Unlock()
		return false
	}
	m.seq++
	e.runID = m.seq
	cancel := e.cancel
	e.cancel = nil
	e.prevProposal = nil
	e.prevItems = nil
	e.prevStatus = ""
	delAt := now
	if e.job.Status != domain.SplitJobDone && e.job.Status != domain.SplitJobFailed && e.job.Status != domain.SplitJobCancelled {
		e.job.Status = domain.SplitJobCancelled
	}
	e.job.DeletedAt = &delAt
	e.job.UpdatedAt = now
	e.job.FinishedAt = &now
	m.emitChangedLocked(id)
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return true
}

// ClearFinishedSplitJobs soft-deletes done, failed, and cancelled jobs from the split progress queue.
func (s *Scheduler) ClearFinishedSplitJobs() int {
	if s == nil || s.splitQueue == nil {
		return 0
	}
	m := s.splitQueue
	now := time.Now().UTC()
	m.mu.Lock()
	removed := 0
	for _, e := range m.jobs {
		if e.job.DeletedAt != nil {
			continue
		}
		if e.job.Status == domain.SplitJobDone || e.job.Status == domain.SplitJobFailed || e.job.Status == domain.SplitJobCancelled {
			delAt := now
			e.job.DeletedAt = &delAt
			e.job.UpdatedAt = now
			e.prevProposal = nil
			e.prevItems = nil
			e.prevStatus = ""
			removed++
		}
	}
	if removed > 0 {
		m.emitChangedLocked("")
	}
	m.mu.Unlock()
	return removed
}

func (s *Scheduler) markSplitJobSkipped(taskID string) {
	if s == nil || s.splitQueue == nil {
		return
	}
	id := strings.TrimSpace(taskID)
	m := s.splitQueue
	now := time.Now().UTC()
	m.mu.Lock()
	e, ok := m.jobs[id]
	if !ok || e.job.DeletedAt != nil || e.job.Status == domain.SplitJobApplying {
		m.mu.Unlock()
		return
	}
	m.seq++
	e.runID = m.seq
	cancel := e.cancel
	e.cancel = nil
	e.prevProposal = nil
	e.prevItems = nil
	e.prevStatus = ""
	e.job.Status = domain.SplitJobDone
	e.job.Stage = "已标为不拆"
	e.job.DraftItems = nil
	e.job.Error = ""
	e.job.UpdatedAt = now
	e.job.FinishedAt = &now
	m.emitChangedLocked(id)
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Scheduler) markSplitJobAppliedFromSync(taskID string, res domain.ApplyTaskSplitResult) {
	if s == nil || s.splitQueue == nil {
		return
	}
	id := strings.TrimSpace(taskID)
	m := s.splitQueue
	now := time.Now().UTC()
	m.mu.Lock()
	e, ok := m.jobs[id]
	if !ok || e.job.DeletedAt != nil {
		m.mu.Unlock()
		return
	}
	m.seq++
	e.runID = m.seq
	cancel := e.cancel
	e.cancel = nil
	e.prevProposal = nil
	e.prevItems = nil
	e.prevStatus = ""
	resCopy := res
	e.job.ApplyResult = &resCopy
	e.job.DraftItems = nil
	e.job.Status = domain.SplitJobDone
	e.job.Stage = fmt.Sprintf("已拆分 %d 条", len(res.SplitChildren))
	e.job.Error = ""
	e.job.UpdatedAt = now
	e.job.FinishedAt = &now
	m.emitChangedLocked(id)
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
