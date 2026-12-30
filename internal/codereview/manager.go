package codereview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	syncengine "starhelm/internal/sync"
	"starhelm/internal/sync/mailbox"
)

// RunAIFunc abstracts AI review execution so unit tests can inject deterministic outputs cleanly.
type RunAIFunc func(ctx context.Context, cfg domain.AppSettings, stations []domain.StationProbe, opts sources.HelperAIOptions) (string, string, error)

type cachedDiffEntry struct {
	fetchedAt time.Time
	files     []CodeupDiffFile
}

// FileDiffResult carries the complete line-numbered diff for one changed file in a CodeReviewItem.
type FileDiffResult struct {
	FilePath     string `json:"filePath"`
	OldPath      string `json:"oldPath,omitempty"`
	NewFile      bool   `json:"newFile,omitempty"`
	Deleted      bool   `json:"deleted,omitempty"`
	Renamed      bool   `json:"renamed,omitempty"`
	Added        int    `json:"added"`
	DeletedLines int    `json:"deletedLines"`
	Diff         string `json:"diff"`
	ValidLines   []int  `json:"validLines,omitempty"`
}

// Manager is the self-contained, plugin-ready Code Review engine with its own concurrency pool,
// background polling loop, PatchSet deduplication, guardrail checks, and Yunxiao writeback.
type Manager struct {
	store      *store.Store
	codeup     CodeupClient
	stationsFn func() []domain.StationProbe
	emitFn     func(event string, payload any)
	notifyFn   func(title, body string)
	runAIFn    RunAIFunc

	mu             sync.Mutex
	baseCtx        context.Context
	baseCancel     context.CancelFunc
	queue          []string
	inQueue        map[string]bool
	manualQueued   map[string]bool
	active         map[string]context.CancelFunc
	activeGen      map[string]uint64
	pendingRequeue map[string]bool
	submitting     map[string]bool
	runGen         uint64
	extraHints     map[string]string
	diffCache      map[string]cachedDiffEntry
	syncing        bool
	lastPollAt     *time.Time
	lastPollError  string
	rateLimited    bool
	retryAfterAt   *time.Time
	consecutiveErr int
	wakeCh         chan struct{}
	closed             bool
	reconcileCursor    int
	syncCoord          domain.SyncCoordinator
	leaseRenewInterval time.Duration
}

// Options wires external host dependencies into Manager cleanly (future plugin host boundary).
type Options struct {
	Store      *store.Store
	Codeup     CodeupClient
	StationsFn func() []domain.StationProbe
	EmitFn     func(event string, payload any)
	NotifyFn   func(title, body string)
	RunAIFn    RunAIFunc
}

// NewManager creates an isolated Code Review manager.
func NewManager(opts Options) *Manager {
	cu := opts.Codeup
	if cu == nil {
		cu = NewYunxiaoCodeupClient()
	}
	aiFn := opts.RunAIFn
	if aiFn == nil {
		aiFn = sources.RunUnifiedHelperAI
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Manager{
		store:      opts.Store,
		codeup:     cu,
		stationsFn: opts.StationsFn,
		emitFn:     opts.EmitFn,
		notifyFn:   opts.NotifyFn,
		runAIFn:    aiFn,
		baseCtx:        baseCtx,
		baseCancel:     baseCancel,
		inQueue:        make(map[string]bool),
		manualQueued:   make(map[string]bool),
		active:         make(map[string]context.CancelFunc),
		activeGen:      make(map[string]uint64),
		pendingRequeue: make(map[string]bool),
		submitting:     make(map[string]bool),
		extraHints:     make(map[string]string),
		diffCache:      make(map[string]cachedDiffEntry),
		wakeCh:         make(chan struct{}, 1),
	}
}

// Close cancels all active review workers cleanly on shutdown.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	for _, cancel := range m.active {
		if cancel != nil {
			cancel()
		}
	}
	m.queue = nil
	m.inQueue = make(map[string]bool)
	m.manualQueued = make(map[string]bool)
	m.mu.Unlock()
	m.baseCancel()
}

// OnSettingsChanged wakes the poll loop and re-evaluates concurrency slots after settings updates.
func (m *Manager) OnSettingsChanged() {
	m.triggerWake()
	m.pumpQueue()
}

// OnSyncChanged scans locally synced CRStatusQueued items and enqueues any assigned to this host
// under the active multi-host execution policy (e.g. round_robin / random / least_busy).
func (m *Manager) OnSyncChanged(ctx context.Context) {
	if m == nil || m.store == nil {
		return
	}
	if ctx == nil {
		ctx = m.baseCtx
	}
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil || !cfg.EffectiveFeatures().CodeReview {
		return
	}
	if picked := m.pickupQueuedReviews(ctx); picked > 0 {
		m.pumpQueue()
		m.emitChanged(nil)
	}
}

// SetSyncCoordinator wires the distributed multi-host sync coordinator into the Code Review manager.
// When coord is nil or disabled, all multi-host guards are transparent no-ops.
func (m *Manager) SetSyncCoordinator(coord domain.SyncCoordinator) {
	m.mu.Lock()
	m.syncCoord = coord
	m.mu.Unlock()
}

type autoExecPolicyDeferrer interface {
	ShouldDeferAutoExecution(ctx context.Context, workKey string) (string, bool)
}

type preferredHostDeferrer interface {
	ShouldDeferToPreferredHost(ctx context.Context) (string, bool)
}

func shouldDeferAutoExecution(ctx context.Context, coord domain.SyncCoordinator, workKey string) (string, bool) {
	if coord == nil || !coord.IsEnabled() {
		return "", false
	}
	if d, ok := coord.(autoExecPolicyDeferrer); ok {
		return d.ShouldDeferAutoExecution(ctx, workKey)
	}
	if d, ok := coord.(preferredHostDeferrer); ok {
		return d.ShouldDeferToPreferredHost(ctx)
	}
	return "", false
}

func shouldDeferToPreferredHost(ctx context.Context, coord domain.SyncCoordinator) (string, bool) {
	return shouldDeferAutoExecution(ctx, coord, "")
}

func (m *Manager) activeSyncCoord() domain.SyncCoordinator {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	coord := m.syncCoord
	m.mu.Unlock()
	if coord == nil || !coord.IsEnabled() {
		return nil
	}
	return coord
}

func crLeaseScopeKey(item *domain.CodeReviewItem) (repoKey, localID, patchSetID string) {
	repoKey = strings.TrimSpace(fallbackStr(item.RepoID, fallbackStr(item.RepoName, item.RepoPath)))
	localID = strings.TrimSpace(item.LocalID)
	patchSetID = strings.TrimSpace(fallbackStr(item.PatchSetBizID, fallbackStr(item.ToPatchSetBizID, fallbackStr(item.HeadCommitSHA, "latest"))))
	return repoKey, localID, patchSetID
}

func crOpinionHash(opinion, commentFormat string, asDraft bool, item *domain.CodeReviewItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s|%v|%s", strings.ToUpper(strings.TrimSpace(opinion)), strings.TrimSpace(commentFormat), asDraft, strings.TrimSpace(item.Summary))
	for _, f := range item.Findings {
		if !f.Included {
			continue
		}
		fmt.Fprintf(&b, "\n%s:%d|%s|%s|%s|%s",
			strings.ToLower(NormalizeDiffPath(f.FilePath)), f.Line,
			strings.TrimSpace(f.Severity), strings.TrimSpace(f.Title),
			strings.TrimSpace(f.Detail), strings.TrimSpace(f.Suggestion))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

func (m *Manager) triggerWake() {
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

func (m *Manager) emitChanged(payload any) {
	if m.emitFn != nil {
		itemID := ""
		if s, ok := payload.(string); ok {
			itemID = strings.TrimSpace(s)
		}
		evPayload := map[string]any{
			"itemId": itemID,
			"stats":  m.SummaryStats(context.Background()),
		}
		m.emitFn("codereview:changed", evPayload)
	}
}

// RunLoop executes the optional background MR poller. When Features.CodeReview is disabled,
// it stays completely idle (zero network calls, zero CPU overhead).
func (m *Manager) RunLoop(ctx context.Context) {
	// Recover any items left in "reviewing" or "queued" across an unexpected app restart.
	m.recoverOnStartup(ctx)

	// Run an initial poll shortly after startup (5s) instead of waiting a full pollIntervalSec (120s)
	// so newly assigned MRs are picked up immediately after launch or restart.
	startupTimer := time.NewTimer(5 * time.Second)
	select {
	case <-ctx.Done():
		startupTimer.Stop()
		return
	case <-m.baseCtx.Done():
		startupTimer.Stop()
		return
	case <-startupTimer.C:
		cfg0, _ := m.store.LoadSettings(ctx)
		cr0 := cfg0.EffectiveCodeReviewConfig()
		if cfg0.EffectiveFeatures().CodeReview && cr0.AutoPollEnabled && cr0.PollIntervalSec > 0 {
			_, _ = m.SyncNow(ctx, false)
		}
	}

	for {
		cfg, _ := m.store.LoadSettings(ctx)
		enabled := cfg.EffectiveFeatures().CodeReview
		crCfg := cfg.EffectiveCodeReviewConfig()

		var wait time.Duration
		if !enabled || !crCfg.AutoPollEnabled || crCfg.PollIntervalSec <= 0 {
			wait = 30 * time.Second
		} else {
			interval := time.Duration(crCfg.PollIntervalSec) * time.Second
			wait = interval
			m.mu.Lock()
			if m.lastPollAt != nil {
				elapsed := time.Since(*m.lastPollAt)
				if elapsed >= interval {
					wait = 1 * time.Second
				} else if rem := interval - elapsed; rem < wait {
					wait = rem
				}
			}
			if m.retryAfterAt != nil && time.Now().Before(*m.retryAfterAt) {
				rem := time.Until(*m.retryAfterAt)
				if rem > wait {
					wait = rem
				}
			}
			m.mu.Unlock()
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-m.baseCtx.Done():
			timer.Stop()
			return
		case <-m.wakeCh:
			timer.Stop()
			// Re-check immediately after feature enabled or settings changed; never starve polling by resetting timer.
			cfg2, _ := m.store.LoadSettings(ctx)
			crCfg2 := cfg2.EffectiveCodeReviewConfig()
			if cfg2.EffectiveFeatures().CodeReview && crCfg2.AutoPollEnabled && crCfg2.PollIntervalSec > 0 {
				interval2 := time.Duration(crCfg2.PollIntervalSec) * time.Second
				m.mu.Lock()
				dueNow := m.lastPollAt == nil || time.Since(*m.lastPollAt) >= interval2
				m.mu.Unlock()
				if dueNow {
					_, _ = m.SyncNow(ctx, false)
				} else if picked := m.pickupQueuedReviews(ctx); picked > 0 {
					m.pumpQueue()
					m.emitChanged(nil)
				}
			} else if cfg2.EffectiveFeatures().CodeReview {
				if picked := m.pickupQueuedReviews(ctx); picked > 0 {
					m.pumpQueue()
					m.emitChanged(nil)
				}
			}
		case <-timer.C:
			cfgNow, _ := m.store.LoadSettings(ctx)
			crNow := cfgNow.EffectiveCodeReviewConfig()
			if cfgNow.EffectiveFeatures().CodeReview && crNow.AutoPollEnabled && crNow.PollIntervalSec > 0 {
				_, _ = m.SyncNow(ctx, false)
			} else if cfgNow.EffectiveFeatures().CodeReview {
				if picked := m.pickupQueuedReviews(ctx); picked > 0 {
					m.pumpQueue()
					m.emitChanged(nil)
				}
			}
		}
	}
}

func (m *Manager) recoverOnStartup(ctx context.Context) {
	items, err := m.store.ListActiveCodeReviews(ctx)
	if err != nil {
		return
	}
	cfg, _ := m.store.LoadSettings(ctx)
	enabled := cfg.EffectiveFeatures().CodeReview
	syncCoord := m.activeSyncCoord()
	selfHostID := ""
	if syncCoord != nil {
		selfHostID = strings.TrimSpace(syncCoord.SelfHostID())
	}
	for _, it := range items {
		if it.Status != domain.CRStatusReviewing && it.Status != domain.CRStatusQueued {
			continue
		}
		if syncCoord != nil {
			reviewerHost := strings.TrimSpace(it.ReviewerHostID)
			if it.Status == domain.CRStatusReviewing {
				if reviewerHost != "" {
					if selfHostID == "" || !strings.EqualFold(reviewerHost, selfHostID) {
						// Another host in the Sync Space is actively reviewing this MR — never clobber it!
						continue
					}
				} else {
					// Legacy reviewing row without ReviewerHostID: conservatively probe the distributed
					// review lease before assuming it was interrupted locally.
					rk, lid, psid := crLeaseScopeKey(&it)
					leaseName := fmt.Sprintf("cr:%s:%s:%s", rk, lid, psid)
					pCtx, pCancel := context.WithTimeout(ctx, 5*time.Second)
					tok, won, lErr := syncCoord.AcquireLease(pCtx, leaseName, "cr_recover_probe", 15*time.Second)
					pCancel()
					if !won || lErr != nil {
						continue
					}
					if tok != nil {
						rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
						_ = syncCoord.ReleaseLease(rCtx, tok)
						rCancel()
					}
				}
			} else if it.Status == domain.CRStatusQueued {
				if reviewerHost != "" && (selfHostID == "" || !strings.EqualFold(reviewerHost, selfHostID)) {
					continue
				}
				if enabled {
					workKey := "cr:" + it.RepoName + "#" + it.LocalID
					if _, deferExec := shouldDeferAutoExecution(ctx, syncCoord, workKey); !deferExec {
						m.enqueue(it.ID)
					}
					continue
				}
				// When CodeReview is disabled on this host in multi-host mode, only fail queued items
				// explicitly owned by this host so another peer's queued MR is never clobbered.
				if reviewerHost == "" || selfHostID == "" || !strings.EqualFold(reviewerHost, selfHostID) {
					continue
				}
			}
		}
		if enabled {
			it.Status = domain.CRStatusQueued
			it.ReviewerHostID = ""
			it.UpdatedAt = time.Now().UTC()
			_ = m.store.UpsertCodeReview(ctx, it)
			m.enqueue(it.ID)
		} else {
			it.Status = domain.CRStatusFailed
			it.ReviewerHostID = ""
			it.ErrorMsg = "上次评审因应用关闭中断，可点击重评"
			it.UpdatedAt = time.Now().UTC()
			_ = m.store.UpsertCodeReview(ctx, it)
		}
	}
	if enabled {
		m.pumpQueue()
	}
}

// SummaryStats builds lightweight live counts for the nav rail badge and panel header.
func (m *Manager) SummaryStats(ctx context.Context) *domain.CodeReviewSummaryStats {
	cfg, _ := m.store.LoadSettings(ctx)
	crCfg := cfg.EffectiveCodeReviewConfig()
	enabled := cfg.EffectiveFeatures().CodeReview
	stats := &domain.CodeReviewSummaryStats{
		Enabled:         enabled,
		AutoPollEnabled: crCfg.AutoPollEnabled,
		MaxConcurrency:  crCfg.MaxConcurrency,
	}
	if !enabled {
		return stats
	}
	total, pending, passed, issues, running, queued, err := m.store.CountCodeReviewStats(ctx)
	if err == nil {
		stats.TotalCount = total
		stats.PendingCount = pending
		stats.PassedCount = passed
		stats.IssuesCount = issues
		stats.RunningCount = running
		stats.QueuedCount = queued
	}
	m.mu.Lock()
	if len(m.active) > stats.RunningCount {
		stats.RunningCount = len(m.active)
	}
	if len(m.queue) > stats.QueuedCount {
		stats.QueuedCount = len(m.queue)
	}
	if m.lastPollAt != nil {
		t := *m.lastPollAt
		stats.LastPollAt = &t
	}
	stats.LastPollError = m.lastPollError
	stats.RateLimited = m.rateLimited
	if m.retryAfterAt != nil {
		t := *m.retryAfterAt
		stats.RetryAfterAt = &t
	}
	m.mu.Unlock()
	return stats
}

// ListReviews returns persisted reviews (with bulky DiffPreview stripped for fast list IPC) plus live stats.
// Full DiffPreview is loaded lazily via GetReview when the user opens the Diff tab.
func (m *Manager) ListReviews(ctx context.Context) ([]domain.CodeReviewItem, *domain.CodeReviewSummaryStats, error) {
	items, err := m.store.ListCodeReviews(ctx, 200)
	if err != nil {
		return nil, nil, err
	}
	for i := range items {
		items[i].DiffPreview = ""
	}
	return items, m.SummaryStats(ctx), nil
}

// GetReview returns one review by ID.
func (m *Manager) GetReview(ctx context.Context, id string) (*domain.CodeReviewItem, error) {
	return m.store.GetCodeReview(ctx, id)
}

// GetItem returns one review by ID (alias for GetReview).
func (m *Manager) GetItem(ctx context.Context, id string) (*domain.CodeReviewItem, error) {
	return m.GetReview(ctx, id)
}

func reviewDiffCacheKey(item *domain.CodeReviewItem) string {
	if item == nil {
		return ""
	}
	return item.ID + ":" + fallbackStr(item.BaseCommitSHA, item.TargetBranch) + ":" + fallbackStr(item.HeadCommitSHA, fallbackStr(item.ToPatchSetBizID, item.SourceBranch))
}

func (m *Manager) cacheDiffFiles(key string, files []CodeupDiffFile) {
	if key == "" || len(files) == 0 {
		return
	}
	cp := append([]CodeupDiffFile(nil), files...)
	m.mu.Lock()
	if m.diffCache == nil {
		m.diffCache = make(map[string]cachedDiffEntry)
	}
	if len(m.diffCache) >= 12 {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range m.diffCache {
			if oldestKey == "" || v.fetchedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(m.diffCache, oldestKey)
		}
	}
	m.diffCache[key] = cachedDiffEntry{fetchedAt: time.Now(), files: cp}
	m.mu.Unlock()
}

func (m *Manager) getCachedDiffFiles(key string) ([]CodeupDiffFile, bool) {
	if key == "" {
		return nil, false
	}
	m.mu.Lock()
	ent, ok := m.diffCache[key]
	m.mu.Unlock()
	if !ok || time.Since(ent.fetchedAt) > 30*time.Minute {
		return nil, false
	}
	return ent.files, true
}

// GetReviewFileDiff fetches (with in-memory revision caching) the complete, untruncated line-numbered
// diff for a specific changed file so reviewers can inspect any file in large MRs interactively.
func (m *Manager) GetReviewFileDiff(ctx context.Context, id, filePath string) (*FileDiffResult, error) {
	item, err := m.store.GetCodeReview(ctx, strings.TrimSpace(id))
	if err != nil || item == nil {
		return nil, errors.New("未找到该代码评审记录")
	}
	cacheKey := reviewDiffCacheKey(item)
	diffFiles, ok := m.getCachedDiffFiles(cacheKey)
	if !ok {
		cfg, err := m.store.LoadSettings(ctx)
		if err != nil {
			return nil, err
		}
		orgID := strings.TrimSpace(item.OrgID)
		if orgID == "" {
			if ident, iErr := m.codeup.ResolveIdentity(ctx, cfg); iErr == nil {
				orgID = ident.OrgID
			}
		}
		repoRef := fallbackStr(item.RepoID, item.RepoPath)
		fromRef := fallbackStr(item.BaseCommitSHA, item.TargetBranch)
		toRef := fallbackStr(item.HeadCommitSHA, item.SourceBranch)
		if fromRef == "" || toRef == "" {
			return nil, errors.New("缺少源分支或目标分支引用，无法加载文件 Diff")
		}
		var diffErr error
		if orgID != "" && repoRef != "" {
			diffFiles, diffErr = m.codeup.CompareDiff(ctx, cfg, orgID, repoRef, fromRef, toRef)
		}
		if (diffErr != nil || len(diffFiles) == 0) && len(cfg.Repos) > 0 {
			if localRepoPath, _ := MatchLocalRepoPath(cfg.Repos, item.RepoName, item.RepoPath); localRepoPath != "" {
				if localFiles, lErr := ReadLocalGitDiffFallback(ctx, localRepoPath, fromRef, toRef); lErr == nil && len(localFiles) > 0 {
					diffFiles = localFiles
					diffErr = nil
				}
			}
		}
		if diffErr != nil || len(diffFiles) == 0 {
			if fallback := extractSingleFileFromPreview(item.DiffPreview, filePath); fallback != "" {
				return &FileDiffResult{
					FilePath: NormalizeDiffPath(filePath),
					Diff:     fallback,
				}, nil
			}
			if diffErr != nil {
				return nil, fmt.Errorf("拉取文件 Diff 失败: %w", diffErr)
			}
			return nil, errors.New("未获取到该 MR 的 Diff 内容")
		}
		m.cacheDiffFiles(cacheKey, diffFiles)
	}

	want := NormalizeDiffPath(filePath)
	var matched *CodeupDiffFile
	if want == "" && len(diffFiles) > 0 {
		matched = &diffFiles[0]
	} else {
		wantLow := strings.ToLower(want)
		for i := range diffFiles {
			np := NormalizeDiffPath(fallbackStr(diffFiles[i].NewPath, diffFiles[i].OldPath))
			op := NormalizeDiffPath(diffFiles[i].OldPath)
			if strings.EqualFold(np, want) || (op != "" && strings.EqualFold(op, want)) {
				matched = &diffFiles[i]
				break
			}
		}
		if matched == nil {
			for i := range diffFiles {
				npLow := strings.ToLower(NormalizeDiffPath(fallbackStr(diffFiles[i].NewPath, diffFiles[i].OldPath)))
				if strings.HasSuffix(npLow, "/"+wantLow) || strings.HasSuffix(wantLow, "/"+npLow) {
					matched = &diffFiles[i]
					break
				}
			}
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("未在本次变更中找到文件 %s", filePath)
	}
	annotated, validLines, add, del := AnnotateSingleFileDiff(*matched)
	fp := NormalizeDiffPath(fallbackStr(matched.NewPath, matched.OldPath))
	return &FileDiffResult{
		FilePath:     fp,
		OldPath:      NormalizeDiffPath(matched.OldPath),
		NewFile:      matched.NewFile,
		Deleted:      matched.DeletedFile,
		Renamed:      matched.RenamedFile,
		Added:        add,
		DeletedLines: del,
		Diff:         annotated,
		ValidLines:   validLines,
	}, nil
}

// extractSingleFileFromPreview extracts one file's annotated diff section from a stored DiffPreview
// when remote Codeup / local git compare is unavailable (offline, rate-limited, or branch deleted).
func extractSingleFileFromPreview(preview, filePath string) string {
	preview = strings.TrimSpace(preview)
	want := strings.ToLower(NormalizeDiffPath(filePath))
	if preview == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(preview, "\r\n", "\n"), "\n")
	var out []string
	capturing := false
	for _, ln := range lines {
		if strings.HasPrefix(ln, "=== FILE:") {
			if capturing {
				break
			}
			raw := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(ln, "=== FILE:"), "==="))
			if idx := strings.Index(raw, " (+"); idx > 0 {
				raw = strings.TrimSpace(raw[:idx])
			}
			if idx := strings.Index(raw, " ["); idx > 0 {
				raw = strings.TrimSpace(raw[:idx])
			}
			cur := strings.ToLower(NormalizeDiffPath(raw))
			if want == "" || cur == want || strings.HasSuffix(cur, "/"+want) || strings.HasSuffix(want, "/"+cur) {
				capturing = true
				out = append(out, ln)
			}
			continue
		}
		if capturing {
			out = append(out, ln)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// ListCodeupRepos queries Yunxiao Codeup repositories for quick repo selection in UI/Settings.
func (m *Manager) ListCodeupRepos(ctx context.Context, search string) ([]CodeupRepo, error) {
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	ident, err := m.codeup.ResolveIdentity(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return m.codeup.ListRepositories(ctx, cfg, ident.OrgID, search)
}

// SyncNow polls Yunxiao Codeup for MRs assigned to the current user, handles PatchSet dedup,
// incremental re-review triggers, manual-takeover detection, and closed/merged reconciliation.
func (m *Manager) SyncNow(ctx context.Context, manual bool) (*domain.CodeReviewSummaryStats, error) {
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.EffectiveFeatures().CodeReview && !manual {
		return m.SummaryStats(ctx), nil
	}
	crCfg := cfg.EffectiveCodeReviewConfig()

	m.mu.Lock()
	if m.syncing {
		m.mu.Unlock()
		return m.SummaryStats(ctx), nil
	}
	if !manual && m.retryAfterAt != nil && time.Now().Before(*m.retryAfterAt) {
		m.mu.Unlock()
		return m.SummaryStats(ctx), nil
	}
	m.syncing = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.syncing = false
		m.mu.Unlock()
	}()

	// P0-6d: Guard automatic background polling with multi-host execution policy deferral & a distributed
	// worker lease (TTL=3m) so multiple desktop hosts in the same Sync Space do not hammer Yunxiao Codeup
	// concurrently. Manual user-triggered refreshes (manual=true) always bypass both checks.
	// Even when Codeup polling is deferred or another host holds the poll lease, still scan locally synced
	// CRStatusQueued items so round_robin / random / least_busy peers pick up MRs assigned to this host.
	if !manual {
		if coord := m.activeSyncCoord(); coord != nil {
			if _, deferPoll := shouldDeferAutoExecution(ctx, coord, "worker:code_review_poll"); deferPoll {
				nowSkip := time.Now().UTC()
				m.mu.Lock()
				m.lastPollAt = &nowSkip
				m.mu.Unlock()
				if cfg.EffectiveFeatures().CodeReview {
					if picked := m.pickupQueuedReviews(ctx); picked > 0 {
						m.pumpQueue()
						m.emitChanged(nil)
					}
				}
				return m.SummaryStats(ctx), nil
			}
			lCtx, lCancel := context.WithTimeout(ctx, 5*time.Second)
			_, won, lErr := coord.AcquireLease(lCtx, "worker:code_review_poll", "code_review_poll", 3*time.Minute)
			lCancel()
			if !won || lErr != nil {
				nowSkip := time.Now().UTC()
				m.mu.Lock()
				m.lastPollAt = &nowSkip
				m.mu.Unlock()
				if cfg.EffectiveFeatures().CodeReview {
					if picked := m.pickupQueuedReviews(ctx); picked > 0 {
						m.pumpQueue()
						m.emitChanged(nil)
					}
				}
				return m.SummaryStats(ctx), nil
			}
		}
	}

	ident, err := m.codeup.ResolveIdentity(ctx, cfg)
	if err != nil {
		m.recordPollError(err)
		return m.SummaryStats(ctx), err
	}
	if ident.UserID == "" {
		e := errors.New("无法识别当前云效用户 ID，请检查云效授权状态")
		m.recordPollError(e)
		return m.SummaryStats(ctx), e
	}

	mrs, err := m.codeup.ListAssignedOpenMRs(ctx, cfg, ident.OrgID, ident.UserID, nil)
	if err != nil {
		m.recordPollError(err)
		return m.SummaryStats(ctx), err
	}

	now := time.Now().UTC()
	cutoff := computeSyncCutoff(crCfg, now)
	seenOpenKeys := map[string]bool{}
	changedAny := false

	type syncMRWork struct {
		mr            CodeupMR
		existing      *domain.CodeReviewItem
		manualOpinion string
		needPatchSets bool
		fromPS        CodeupPatchSet
		toPS          CodeupPatchSet
		psVerCount    int
	}
	works := make([]syncMRWork, 0, len(mrs))
	for _, mr := range mrs {
		if mr.LocalID == "" || (mr.RepoID == "" && mr.RepoName == "") {
			continue
		}
		seenKey := strings.ToLower(fallbackStr(mr.RepoID, mr.RepoName)) + "#" + mr.LocalID
		seenOpenKeys[seenKey] = true

		if !repoPassesFilters(mr.RepoName, mr.RepoID, mr.RepoPath, crCfg.IncludeRepos, crCfg.ExcludeRepos) {
			continue
		}
		if crCfg.SkipSelfAuthored && ident.UserID != "" && strings.EqualFold(mr.AuthorID, ident.UserID) {
			continue
		}
		if crCfg.SkipDraftOrWIP && IsDraftOrWIPTitle(mr.Title) {
			continue
		}

		existing, _ := m.store.GetCodeReviewByMR(ctx, mr.RepoID, mr.RepoName, mr.LocalID)
		if existing == nil && !cutoff.IsZero() {
			refTime := mr.UpdatedAt
			if refTime.IsZero() {
				refTime = mr.CreatedAt
			}
			if !refTime.IsZero() && refTime.Before(cutoff) {
				// Prevent ancient-MR avalanche when feature is first enabled!
				continue
			}
		}
		if existing != nil && existing.Status == domain.CRStatusSkipped {
			continue
		}

		manualOpinion := currentUserReviewerOpinion(mr.Reviewers, ident.UserID)
		// Skip ListPatchSets on non-manual polls when existing MR's UpdatedAt is unchanged and synced within 3m;
		// always fetch on manual refresh, new MRs, rejected MRs awaiting author fix pushes (Yunxiao may not bump updateTime),
		// changed UpdatedAt, or periodic 3m safety check.
		needPS := manual ||
			existing == nil ||
			existing.Status == domain.CRStatusRejected ||
			existing.ToPatchSetBizID == "" ||
			mr.UpdatedAt.IsZero() ||
			existing.MRUpdatedAt == nil ||
			!mr.UpdatedAt.Equal(*existing.MRUpdatedAt) ||
			existing.LastSyncedAt == nil ||
			now.Sub(*existing.LastSyncedAt) >= 3*time.Minute

		w := syncMRWork{
			mr:            mr,
			existing:      existing,
			manualOpinion: manualOpinion,
			needPatchSets: needPS,
		}
		if !needPS && existing != nil {
			w.fromPS = CodeupPatchSet{BizID: existing.FromPatchSetBizID, CommitID: existing.BaseCommitSHA}
			w.toPS = CodeupPatchSet{BizID: existing.ToPatchSetBizID, CommitID: existing.HeadCommitSHA}
			w.psVerCount = existing.PatchSetCount
		}
		works = append(works, w)
	}

	// Fetch required PatchSets concurrently with a bounded 6-worker pool.
	{
		psSem := make(chan struct{}, 6)
		var psWG sync.WaitGroup
		for i := range works {
			if !works[i].needPatchSets {
				continue
			}
			psWG.Add(1)
			go func(idx int) {
				defer psWG.Done()
				psSem <- struct{}{}
				defer func() { <-psSem }()
				mr := works[idx].mr
				patchSets, _ := m.codeup.ListPatchSets(ctx, cfg, ident.OrgID, fallbackStr(mr.RepoID, mr.RepoPath), mr.LocalID)
				fromPS, toPS := resolveLatestPatchSetPair(patchSets)
				works[idx].fromPS = fromPS
				works[idx].toPS = toPS
				works[idx].psVerCount = countSourcePatchSetVersions(patchSets, toPS)
			}(i)
		}
		psWG.Wait()
	}

	for _, w := range works {
		mr := w.mr
		existing := w.existing
		manualOpinion := w.manualOpinion
		fromPS := w.fromPS
		toPS := w.toPS
		psVerCount := w.psVerCount

		if existing != nil {
			prevToPS := existing.ToPatchSetBizID
			prevHeadSHA := existing.HeadCommitSHA
			updated := *existing
			applyMRMetaToItem(&updated, mr, ident.OrgID, fromPS, toPS, psVerCount, now)

			// 1. Self-heal an MR that is actually OPEN on Yunxiao (e.g., reopened or previously misclassified).
			if updated.Status == domain.CRStatusClosed && mr.State == "opened" {
				updated.MRState = "opened"
				updated.WritebackNote = ""
				updated.ErrorMsg = ""
				if updated.ReviewRound == 0 {
					updated.Status = domain.CRStatusQueued
					updated.UpdatedAt = now
					_ = m.store.UpsertCodeReview(ctx, updated)
					m.enqueue(updated.ID)
					changedAny = true
					continue
				}
				updated.Status = domain.CRStatusAwaitingConfirm
				updated.UpdatedAt = now
				_ = m.store.UpsertCodeReview(ctx, updated)
				changedAny = true
				continue
			}

			// 2. Detect new push BEFORE manualOpinion yield:
			//    - After a completed round: toPS differs from ReviewedPatchSetID / ReviewedCommitSHA.
			//    - While a review is already queued/running: toPS differs from previously recorded ToPatchSetBizID / HeadCommitSHA
			//      so stale in-flight analysis is cancelled and re-queued for the latest commit immediately.
			newRevisionAfterReview := (toPS.BizID != "" && updated.ReviewedPatchSetID != "" && toPS.BizID != updated.ReviewedPatchSetID) ||
				(toPS.CommitID != "" && updated.ReviewedCommitSHA != "" && toPS.CommitID != updated.ReviewedCommitSHA)
			newRevisionWhileActive := (updated.Status == domain.CRStatusQueued || updated.Status == domain.CRStatusReviewing) &&
				((toPS.BizID != "" && prevToPS != "" && toPS.BizID != prevToPS) ||
					(toPS.CommitID != "" && prevHeadSHA != "" && toPS.CommitID != prevHeadSHA))

			if newRevisionWhileActive {
				m.cancelItem(updated.ID)
				updated.TriggerSource = "incremental"
				updated.Status = domain.CRStatusQueued
				updated.ReviewerHostID = ""
				updated.ErrorMsg = ""
				updated.UpdatedAt = now
				_ = m.store.UpsertCodeReview(ctx, updated)
				m.enqueue(updated.ID)
				changedAny = true
				continue
			}
			if newRevisionAfterReview && updated.Status != domain.CRStatusQueued && updated.Status != domain.CRStatusReviewing {
				// Archive current round into history and clear round-scoped submission flags before incremental re-review.
				if updated.ReviewRound > 0 && (updated.Summary != "" || len(updated.Findings) > 0) {
					updated.History = appendRoundHistory(updated.History, updated)
				}
				updated.TriggerSource = "incremental"
				updated.Status = domain.CRStatusQueued
				updated.SubmittedOpinion = ""
				updated.DraftCommentIDs = nil
				updated.WritebackNote = ""
				updated.ErrorMsg = ""
				updated.UpdatedAt = now
				_ = m.store.UpsertCodeReview(ctx, updated)
				m.enqueue(updated.ID)
				changedAny = true
				continue
			}

			// 3. If user manually passed/rejected in Yunxiao web UI (not matching StarHelm's own submitted opinion
			//    from this or the prior round), yield cleanly.
			if manualOpinion != "" && !isOwnSubmittedOpinion(updated, manualOpinion) &&
				updated.Status != domain.CRStatusPassed && updated.Status != domain.CRStatusRejected {
				updated.Status = domain.CRStatusManualTaken
				updated.WritebackNote = fmt.Sprintf("检测到你已在云效手动提交评审结论（%s），星舵已自动退让。", manualOpinion)
				updated.UpdatedAt = now
				_ = m.store.UpsertCodeReview(ctx, updated)
				m.cancelItem(updated.ID)
				changedAny = true
				continue
			}

			// Metadata refresh only (no re-review): re-read latest row to avoid clobbering concurrent AI/draft/submit writes.
			if fresh, fErr := m.store.GetCodeReview(ctx, updated.ID); fErr == nil && fresh != nil {
				applyMRMetaToItem(fresh, mr, ident.OrgID, fromPS, toPS, psVerCount, now)
				_ = m.store.UpsertCodeReview(ctx, *fresh)
			} else {
				_ = m.store.UpsertCodeReview(ctx, updated)
			}
			continue
		}

		// Brand new MR assigned to current user!
		if manualOpinion != "" {
			// Already manually reviewed by user before StarHelm saw it — record quietly as manual_taken.
			item := newReviewItemFromMR(mr, ident.OrgID, fromPS, toPS, psVerCount, "auto", now)
			item.Status = domain.CRStatusManualTaken
			item.WritebackNote = fmt.Sprintf("已在云效完成人工评审（%s）。", manualOpinion)
			_ = m.store.UpsertCodeReview(ctx, item)
			changedAny = true
			continue
		}

		item := newReviewItemFromMR(mr, ident.OrgID, fromPS, toPS, psVerCount, "auto", now)
		item.Status = domain.CRStatusQueued
		if err := m.store.UpsertCodeReview(ctx, item); err == nil {
			m.enqueue(item.ID)
			changedAny = true
		}
	}

	// Reconcile existing open/queued/awaiting/rejected reviews that are no longer in the open assigned list (e.g. merged/closed).
	// ListCodeReviews(500) hits Store's write-through cache (<15µs), paired with a persistent round-robin cursor so MRs #9+ never starve.
	allActive, _ := m.store.ListCodeReviews(ctx, 500)
	reconcileCands := make([]domain.CodeReviewItem, 0, len(allActive))
	for _, ex := range allActive {
		if ex.Status == domain.CRStatusClosed || ex.Status == domain.CRStatusPassed || ex.Status == domain.CRStatusSkipped || ex.Status == domain.CRStatusManualTaken {
			continue
		}
		if ex.MRState == "merged" || ex.MRState == "closed" {
			continue
		}
		if !manual && ex.TriggerSource == "manual" && ex.ReviewRound > 0 {
			continue
		}
		k := strings.ToLower(fallbackStr(ex.RepoID, ex.RepoName)) + "#" + ex.LocalID
		if seenOpenKeys[k] {
			continue
		}
		reconcileCands = append(reconcileCands, ex)
	}
	sort.Slice(reconcileCands, func(i, j int) bool { return reconcileCands[i].ID < reconcileCands[j].ID })
	const maxReconcilePerPoll = 8
	var batch []domain.CodeReviewItem
	if len(reconcileCands) > 0 {
		m.mu.Lock()
		start := m.reconcileCursor
		if start < 0 || start >= len(reconcileCands) {
			start = 0
		}
		take := min(maxReconcilePerPoll, len(reconcileCands))
		batch = make([]domain.CodeReviewItem, 0, take)
		for i := 0; i < take; i++ {
			batch = append(batch, reconcileCands[(start+i)%len(reconcileCands)])
		}
		m.reconcileCursor = (start + take) % len(reconcileCands)
		m.mu.Unlock()
	} else {
		m.mu.Lock()
		m.reconcileCursor = 0
		m.mu.Unlock()
	}
	for _, ex := range batch {
		org := fallbackStr(ex.OrgID, ident.OrgID)
		repo := fallbackStr(ex.RepoID, ex.RepoPath)
		det, dErr := m.codeup.GetMRDetail(ctx, cfg, org, repo, ex.LocalID)
		if dErr == nil && (det.State == "merged" || det.State == "closed") {
			ex.MRState = det.State
			ex.Status = domain.CRStatusClosed
			ex.WritebackNote = "该 MR 已在云效" + map[string]string{"merged": "合并", "closed": "关闭"}[det.State] + "。"
			ex.UpdatedAt = now
			_ = m.store.UpsertCodeReview(ctx, ex)
			m.cancelItem(ex.ID)
			changedAny = true
		} else if dErr == nil && det.State == "opened" && ex.Status != domain.CRStatusQueued && ex.Status != domain.CRStatusReviewing {
			// Also detect author fix pushes on manually tracked open MRs not in reviewerIds list!
			if pss, pErr := m.codeup.ListPatchSets(ctx, cfg, org, repo, ex.LocalID); pErr == nil && len(pss) > 0 {
				fromPS, toPS := resolveLatestPatchSetPair(pss)
				psVerCount := countSourcePatchSetVersions(pss, toPS)
				newRev := (toPS.BizID != "" && ex.ReviewedPatchSetID != "" && toPS.BizID != ex.ReviewedPatchSetID) ||
					(toPS.CommitID != "" && ex.ReviewedCommitSHA != "" && toPS.CommitID != ex.ReviewedCommitSHA)
				if newRev {
					applyMRMetaToItem(&ex, det, org, fromPS, toPS, psVerCount, now)
					if ex.ReviewRound > 0 && (ex.Summary != "" || len(ex.Findings) > 0) {
						ex.History = appendRoundHistory(ex.History, ex)
					}
					ex.TriggerSource = "incremental"
					ex.Status = domain.CRStatusQueued
					ex.SubmittedOpinion = ""
					ex.DraftCommentIDs = nil
					ex.WritebackNote = ""
					ex.ErrorMsg = ""
					ex.UpdatedAt = now
					_ = m.store.UpsertCodeReview(ctx, ex)
					m.enqueue(ex.ID)
					changedAny = true
				}
			}
		}
	}

	m.mu.Lock()
	tNow := now
	m.lastPollAt = &tNow
	m.lastPollError = ""
	m.rateLimited = false
	m.retryAfterAt = nil
	m.consecutiveErr = 0
	m.mu.Unlock()

	if cfg.EffectiveFeatures().CodeReview {
		if picked := m.pickupQueuedReviews(ctx); picked > 0 {
			changedAny = true
		}
	}
	m.pumpQueue()
	if changedAny || manual {
		m.emitChanged(nil)
	}
	return m.SummaryStats(ctx), nil
}

// pickupQueuedReviews scans stored CRStatusQueued items and enqueues those assigned to this host
// under the active multi-host execution policy (per-item workKey "cr:<repo>#<localID>"), supporting
// both preferred-host failover and per-MR distribution in round_robin / random / least_busy modes.
func (m *Manager) pickupQueuedReviews(ctx context.Context) int {
	if m == nil || m.store == nil {
		return 0
	}
	coord := m.activeSyncCoord()
	items, err := m.store.ListActiveCodeReviews(ctx)
	if err != nil {
		return 0
	}
	selfHostID := ""
	if coord != nil {
		selfHostID = strings.TrimSpace(coord.SelfHostID())
	}
	picked := 0
	for _, it := range items {
		if it.Status != domain.CRStatusQueued {
			continue
		}
		reviewerHost := strings.TrimSpace(it.ReviewerHostID)
		if reviewerHost != "" && (selfHostID == "" || !strings.EqualFold(reviewerHost, selfHostID)) {
			continue
		}
		if coord != nil {
			workKey := "cr:" + it.RepoName + "#" + it.LocalID
			if _, deferExec := shouldDeferAutoExecution(ctx, coord, workKey); deferExec {
				continue
			}
		}
		m.mu.Lock()
		already := m.inQueue[it.ID]
		if !already {
			_, already = m.active[it.ID]
		}
		m.mu.Unlock()
		if already {
			continue
		}
		m.enqueue(it.ID)
		picked++
	}
	return picked
}

// TriggerManualReview parses a Codeup MR URL or shorthand (`bffoona #245`) or explicit repo+localID,
// creates or refreshes the review item, and queues it immediately.
func (m *Manager) TriggerManualReview(ctx context.Context, input, repoHint, localID string) (*domain.CodeReviewItem, error) {
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	orgHint := ""
	if strings.TrimSpace(input) != "" {
		if oh, rh, lid, ok := ParseManualMRInput(input); ok {
			orgHint, repoHint, localID = oh, rh, lid
		}
	}
	repoHint = strings.TrimSpace(repoHint)
	localID = strings.TrimSpace(strings.TrimPrefix(localID, "#"))
	if repoHint == "" || localID == "" {
		return nil, errors.New("请输入有效的云效 MR 链接或「仓库名 #编号」（如 bffoona #245）")
	}

	ident, err := m.codeup.ResolveIdentity(ctx, cfg)
	if err != nil {
		return nil, err
	}
	orgID := fallbackStr(ident.OrgID, orgHint)

	// Resolve short repo name (e.g. "bffoona") to Codeup repositoryId if needed.
	repoID := repoHint
	repoNameHint := ""
	repoPath := ""
	if !strings.Contains(repoHint, "/") && !isAllDigits(repoHint) {
		repoNameHint = repoHint
		if repos, rErr := m.codeup.ListRepositories(ctx, cfg, orgID, repoHint); rErr == nil {
			for _, r := range repos {
				if strings.EqualFold(r.Name, repoHint) || strings.HasSuffix(strings.ToLower(r.PathWithNS), "/"+strings.ToLower(repoHint)) {
					repoID = fallbackStr(r.ID, r.PathWithNS)
					repoNameHint = fallbackStr(r.Name, repoHint)
					repoPath = r.PathWithNS
					break
				}
			}
			if repoID == repoHint && len(repos) > 0 {
				repoID = fallbackStr(repos[0].ID, repos[0].PathWithNS)
				repoNameHint = fallbackStr(repos[0].Name, repoHint)
				repoPath = repos[0].PathWithNS
			}
		}
	} else if strings.Contains(repoHint, "/") {
		repoPath = repoHint
	}

	mr, err := m.codeup.GetMRDetail(ctx, cfg, orgID, repoID, localID)
	if err != nil {
		return nil, fmt.Errorf("获取云效 MR #%s 失败: %w", localID, err)
	}
	if mr.RepoID == "" {
		mr.RepoID = repoID
	}
	if mr.RepoPath == "" {
		mr.RepoPath = repoPath
	}
	if mr.RepoName == "" || isAllDigits(mr.RepoName) {
		if repoNameHint != "" {
			mr.RepoName = repoNameHint
		} else {
			mr.RepoName = deriveRepoShortName(mr.RepoPath, mr.WebURL, mr.RepoID)
		}
	}
	patchSets, _ := m.codeup.ListPatchSets(ctx, cfg, orgID, fallbackStr(mr.RepoID, mr.RepoPath), mr.LocalID)
	fromPS, toPS := resolveLatestPatchSetPair(patchSets)
	psVerCount := countSourcePatchSetVersions(patchSets, toPS)

	now := time.Now().UTC()
	existing, _ := m.store.GetCodeReviewByMR(ctx, mr.RepoID, mr.RepoName, mr.LocalID)
	var item domain.CodeReviewItem
	if existing != nil {
		m.cancelItem(existing.ID)
		item = *existing
		if item.ReviewRound > 0 && (item.Summary != "" || len(item.Findings) > 0) {
			item.History = appendRoundHistory(item.History, item)
		}
		applyMRMetaToItem(&item, mr, orgID, fromPS, toPS, psVerCount, now)
		item.TriggerSource = "manual"
		item.Status = domain.CRStatusQueued
		item.Stage = "排队等待评审…"
		item.ProgressText = ""
		item.SubmittedOpinion = ""
		item.DraftCommentIDs = nil
		item.ErrorMsg = ""
		item.UpdatedAt = now
	} else {
		item = newReviewItemFromMR(mr, orgID, fromPS, toPS, psVerCount, "manual", now)
		item.Status = domain.CRStatusQueued
		item.Stage = "排队等待评审…"
	}
	if err := m.store.UpsertCodeReview(ctx, item); err != nil {
		return nil, err
	}
	m.enqueueManual(item.ID, "")
	m.pumpQueue()
	m.emitChanged(item.ID)
	return &item, nil
}

// RerunReview re-queues an existing review item with optional extra focus instruction.
func (m *Manager) RerunReview(ctx context.Context, id, extraInstruction string) (*domain.CodeReviewItem, error) {
	item, err := m.store.GetCodeReview(ctx, id)
	if err != nil || item == nil {
		return nil, errors.New("未找到该代码评审记录")
	}
	m.cancelItem(item.ID)
	now := time.Now().UTC()
	if item.ReviewRound > 0 && (item.Summary != "" || len(item.Findings) > 0) {
		item.History = appendRoundHistory(item.History, *item)
	}
	item.TriggerSource = "manual"
	item.Status = domain.CRStatusQueued
	item.ReviewerHostID = ""
	item.Stage = "排队等待评审…"
	item.ProgressText = ""
	item.SubmittedOpinion = ""
	item.DraftCommentIDs = nil
	item.ErrorMsg = ""
	if strings.TrimSpace(extraInstruction) != "" {
		item.WritebackNote = "补充重点：" + strings.TrimSpace(extraInstruction)
	}
	item.UpdatedAt = now
	if err := m.store.UpsertCodeReview(ctx, *item); err != nil {
		return nil, err
	}
	m.enqueueManual(item.ID, strings.TrimSpace(extraInstruction))
	m.pumpQueue()
	m.emitChanged(item.ID)
	return item, nil
}

// StopReview cancels an in-flight or queued AI review without permanently dismissing future incremental updates.
func (m *Manager) StopReview(ctx context.Context, id string) (*domain.CodeReviewItem, error) {
	item, err := m.store.GetCodeReview(ctx, strings.TrimSpace(id))
	if err != nil || item == nil {
		return nil, errors.New("未找到该代码评审记录")
	}
	m.cancelItem(item.ID)
	now := time.Now().UTC()
	item.Stage = ""
	item.ProgressText = ""
	item.CompletedBatches = 0
	item.TotalBatches = 0
	item.StartedAt = nil
	if item.Status == domain.CRStatusQueued || item.Status == domain.CRStatusReviewing {
		item.Status = domain.CRStatusFailed
		item.ReviewerHostID = ""
		item.ErrorMsg = "已手动停止本轮评审，可随时点击「重评」继续。"
	}
	item.UpdatedAt = now
	if err := m.store.UpsertCodeReview(ctx, *item); err != nil {
		return nil, err
	}
	m.emitChanged(item.ID)
	return item, nil
}

// SaveDraft persists user edits to the review summary and findings without submitting to Yunxiao yet.
func (m *Manager) SaveDraft(ctx context.Context, id, summary string, findings []domain.CodeReviewFinding) (*domain.CodeReviewItem, error) {
	item, err := m.store.GetCodeReview(ctx, id)
	if err != nil || item == nil {
		return nil, errors.New("未找到该代码评审记录")
	}
	item.Summary = strings.TrimSpace(summary)
	if findings != nil {
		// Re-validate InlineValid against cached diff if available so edited FilePath/Line stay accurate.
		if cached, ok := m.getCachedDiffFiles(reviewDiffCacheKey(item)); ok && len(cached) > 0 {
			ann := AnnotateUnifiedDiff(cached, 1024, 0)
			for i := range findings {
				if findings[i].FilePath != "" && findings[i].Line > 0 {
					canon, aligned, vOK := ValidateInlineTarget(findings[i].FilePath, findings[i].Line, ann.ValidNewLines)
					if canon != "" {
						findings[i].FilePath = canon
					}
					if vOK {
						findings[i].Line = aligned
					}
					findings[i].InlineValid = vOK
				} else {
					findings[i].InlineValid = false
				}
			}
		}
		item.Findings = findings
	}
	item.UpdatedAt = time.Now().UTC()
	if err := m.store.UpsertCodeReview(ctx, *item); err != nil {
		return nil, err
	}
	m.emitChanged(item.ID)
	return item, nil
}

// DismissReview marks a review item as skipped and cancels any pending run.
func (m *Manager) DismissReview(ctx context.Context, id string) (*domain.CodeReviewItem, error) {
	item, err := m.store.GetCodeReview(ctx, id)
	if err != nil || item == nil {
		return nil, errors.New("未找到该代码评审记录")
	}
	m.cancelItem(item.ID)
	item.Status = domain.CRStatusSkipped
	item.WritebackNote = "已手动忽略该评审"
	item.UpdatedAt = time.Now().UTC()
	if err := m.store.UpsertCodeReview(ctx, *item); err != nil {
		return nil, err
	}
	m.emitChanged(item.ID)
	return item, nil
}

// DeleteReview permanently removes a review record from local history.
func (m *Manager) DeleteReview(ctx context.Context, id string) error {
	m.cancelItem(id)
	if err := m.store.DeleteCodeReview(ctx, id); err != nil {
		return err
	}
	m.emitChanged(id)
	return nil
}

// AddReviewRule appends a learned preference or ignore rule to global or repo-specific CodeReviewConfig.
func (m *Manager) AddReviewRule(ctx context.Context, repoKey, ruleLine string) (domain.CodeReviewConfig, error) {
	ruleLine = strings.TrimSpace(ruleLine)
	if ruleLine == "" {
		return domain.CodeReviewConfig{}, errors.New("规则内容不能为空")
	}
	repoKey = strings.TrimSpace(repoKey)
	var out domain.CodeReviewConfig
	_, err := m.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cr := cur.EffectiveCodeReviewConfig()
		if repoKey == "" {
			if !strings.Contains(cr.GlobalRules, ruleLine) {
				if strings.TrimSpace(cr.GlobalRules) != "" {
					cr.GlobalRules = strings.TrimRight(cr.GlobalRules, "\n") + "\n- " + strings.TrimPrefix(ruleLine, "- ")
				} else {
					cr.GlobalRules = "- " + strings.TrimPrefix(ruleLine, "- ")
				}
			}
		} else {
			if cr.RepoRules == nil {
				cr.RepoRules = map[string]string{}
			}
			prev := cr.RepoRules[repoKey]
			if !strings.Contains(prev, ruleLine) {
				if strings.TrimSpace(prev) != "" {
					cr.RepoRules[repoKey] = strings.TrimRight(prev, "\n") + "\n- " + strings.TrimPrefix(ruleLine, "- ")
				} else {
					cr.RepoRules[repoKey] = "- " + strings.TrimPrefix(ruleLine, "- ")
				}
			}
		}
		cur.CodeReview = &cr
		out = cr
		return nil
	})
	if err == nil {
		m.emitChanged(nil)
	}
	return out, err
}

// SubmitToYunxiao publishes user-confirmed (or auto-approved) review comments and verdict to Yunxiao Codeup.
func (m *Manager) SubmitToYunxiao(ctx context.Context, req domain.SubmitCodeReviewRequest) (*domain.CodeReviewItem, error) {
	reqID := strings.TrimSpace(req.ID)
	m.mu.Lock()
	if m.submitting[reqID] {
		m.mu.Unlock()
		return nil, errors.New("该评审正在提交到云效，请勿重复点击")
	}
	m.submitting[reqID] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.submitting, reqID)
		m.mu.Unlock()
	}()

	item, err := m.store.GetCodeReview(ctx, reqID)
	if err != nil || item == nil {
		return nil, errors.New("未找到该代码评审记录")
	}
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	crCfg := cfg.EffectiveCodeReviewConfig()
	if strings.TrimSpace(req.Summary) != "" {
		item.Summary = strings.TrimSpace(req.Summary)
	}
	if req.Findings != nil {
		item.Findings = req.Findings
	}
	commentFmt := strings.TrimSpace(req.CommentFormat)
	if commentFmt == "" {
		commentFmt = crCfg.CommentFormat
	}
	opinion := strings.ToUpper(strings.TrimSpace(req.Opinion))
	if opinion == "" {
		if item.Verdict == "pass" {
			opinion = "PASS"
		} else if crCfg.IssueAction == domain.CRIssueActionNotPass {
			opinion = "NOT_PASS"
		} else {
			opinion = "COMMENT_ONLY"
		}
	}

	if err := m.publishToYunxiao(ctx, cfg, item, opinion, commentFmt, req.AsDraft); err != nil {
		item.WritebackNote = "回写云效失败：" + err.Error()
		item.UpdatedAt = time.Now().UTC()
		_ = m.store.UpsertCodeReview(ctx, *item)
		m.emitChanged(item.ID)
		return item, err
	}
	_ = m.store.UpsertCodeReview(ctx, *item)
	m.emitChanged(item.ID)
	return item, nil
}

// --- Independent Concurrency Pool ---

func (m *Manager) enqueue(id string) {
	m.enqueueInternal(id, "", false)
}

func (m *Manager) enqueueWithHint(id, hint string) {
	m.enqueueInternal(id, hint, false)
}

func (m *Manager) enqueueManual(id, hint string) {
	m.enqueueInternal(id, hint, true)
}

func (m *Manager) enqueueInternal(id, hint string, manual bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if hint != "" {
		m.extraHints[id] = hint
	}
	if manual {
		if m.manualQueued == nil {
			m.manualQueued = make(map[string]bool)
		}
		m.manualQueued[id] = true
	}
	if _, running := m.active[id]; running {
		// Active worker is stopping or running stale revision; re-enqueue automatically once it exits!
		m.pendingRequeue[id] = true
		return
	}
	if m.inQueue[id] {
		return
	}
	m.queue = append(m.queue, id)
	m.inQueue[id] = true
}

func (m *Manager) cancelItem(id string) {
	m.mu.Lock()
	delete(m.pendingRequeue, id)
	delete(m.manualQueued, id)
	if cancel, ok := m.active[id]; ok && cancel != nil {
		cancel()
	}
	if m.inQueue[id] {
		delete(m.inQueue, id)
		nextQ := m.queue[:0]
		for _, qid := range m.queue {
			if qid != id {
				nextQ = append(nextQ, qid)
			}
		}
		m.queue = nextQ
	}
	m.mu.Unlock()
}

func (m *Manager) isCurrentRun(id string, gen uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.closed && m.activeGen[id] == gen && !m.pendingRequeue[id]
}

// persistReviewIfActive writes item only while (id, gen) is still the active run and the row still exists
// in the store, preventing DeleteReview / StopReview / DismissReview races from resurrecting or overwriting state.
func (m *Manager) persistReviewIfActive(ctx context.Context, id string, gen uint64, item domain.CodeReviewItem) bool {
	if ctx.Err() != nil || !m.isCurrentRun(id, gen) {
		return false
	}
	existing, err := m.store.GetCodeReview(ctx, id)
	if err != nil || existing == nil {
		return false
	}
	if ctx.Err() != nil || !m.isCurrentRun(id, gen) {
		return false
	}
	_ = m.store.UpsertCodeReview(ctx, item)
	m.emitChanged(item.ID)
	return true
}

func (m *Manager) pumpQueue() {
	cfg, _ := m.store.LoadSettings(m.baseCtx)
	maxConc := cfg.EffectiveCodeReviewConfig().MaxConcurrency
	if maxConc < 1 {
		maxConc = 1
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	var toStart []string
	for len(m.active) < maxConc && len(m.queue) > 0 {
		id := m.queue[0]
		m.queue = m.queue[1:]
		delete(m.inQueue, id)
		if _, exists := m.active[id]; exists {
			continue
		}
		m.runGen++
		gen := m.runGen
		wCtx, wCancel := context.WithCancel(m.baseCtx)
		m.active[id] = wCancel
		m.activeGen[id] = gen
		toStart = append(toStart, id)
		go m.runWorker(wCtx, id, gen)
	}
	m.mu.Unlock()

	if len(toStart) > 0 {
		m.emitChanged(nil)
	}
}

func (m *Manager) runWorker(ctx context.Context, id string, gen uint64) {
	defer func() {
		m.mu.Lock()
		if m.activeGen[id] == gen {
			delete(m.active, id)
			delete(m.activeGen, id)
		}
		requeue := m.pendingRequeue[id]
		delete(m.pendingRequeue, id)
		if requeue && !m.closed && !m.inQueue[id] {
			m.queue = append(m.queue, id)
			m.inQueue[id] = true
		}
		m.mu.Unlock()
		m.pumpQueue()
	}()

	m.mu.Lock()
	hint := m.extraHints[id]
	delete(m.extraHints, id)
	isManual := m.manualQueued[id]
	delete(m.manualQueued, id)
	m.mu.Unlock()

	m.executeReviewWithMode(ctx, id, gen, hint, isManual)
}

func isCodeReviewLeaseLostError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mailbox.ErrPreconditionFailed) || errors.Is(err, mailbox.ErrNotFound) {
		return true
	}
	var held *syncengine.LeaseHeldError
	return errors.As(err, &held)
}

func (m *Manager) executeReview(ctx context.Context, id string, gen uint64, extraHint string) {
	m.executeReviewWithMode(ctx, id, gen, extraHint, false)
}

func (m *Manager) executeReviewWithMode(ctx context.Context, id string, gen uint64, extraHint string, isManualTrigger bool) {
	item, err := m.store.GetCodeReview(ctx, id)
	if err != nil || item == nil {
		return
	}
	workCtx, cancelWork := context.WithCancel(ctx)
	defer cancelWork()

	prevStatus := item.Status
	if prevStatus == "" || prevStatus == domain.CRStatusReviewing {
		prevStatus = domain.CRStatusQueued
	}

	syncCoord := m.activeSyncCoord()
	if !isManualTrigger && syncCoord != nil {
		workKey := "cr:" + item.RepoName + "#" + item.LocalID
		if _, deferExec := shouldDeferAutoExecution(workCtx, syncCoord, workKey); deferExec {
			// Leave the item in CRStatusQueued without acquiring cr:* lease so the assigned host picks it up.
			return
		}
	}
	selfHostID := ""
	if syncCoord != nil {
		selfHostID = strings.TrimSpace(syncCoord.SelfHostID())
	}
	var leaseLost atomic.Bool
	var crLeaseMu sync.Mutex
	var activeCRLeaseTok *domain.SyncLeaseToken
	currentCRLeaseName := ""
	if syncCoord != nil {
		rk, lid, psid := crLeaseScopeKey(item)
		currentCRLeaseName = fmt.Sprintf("cr:%s:%s:%s", rk, lid, psid)
		tok, won, lErr := syncCoord.AcquireLease(workCtx, currentCRLeaseName, fmt.Sprintf("cr_%d", gen), 5*time.Minute)
		if !won || lErr != nil {
			return
		}
		activeCRLeaseTok = tok
		leaseRenewCtx, stopLeaseRenew := context.WithCancel(workCtx)
		renewInterval := m.leaseRenewInterval
		if renewInterval <= 0 {
			renewInterval = 60 * time.Second
		}
		go func() {
			ticker := time.NewTicker(renewInterval)
			defer ticker.Stop()
			for {
				select {
				case <-leaseRenewCtx.Done():
					return
				case <-ticker.C:
					crLeaseMu.Lock()
					if activeCRLeaseTok == nil {
						crLeaseMu.Unlock()
						continue
					}
					tokCopy := *activeCRLeaseTok
					crLeaseMu.Unlock()
					rCtx, rCancel := context.WithTimeout(leaseRenewCtx, 10*time.Second)
					rErr := syncCoord.RenewLease(rCtx, &tokCopy, 5*time.Minute)
					rCancel()
					if rErr == nil {
						crLeaseMu.Lock()
						if activeCRLeaseTok != nil && activeCRLeaseTok.LogicalName == tokCopy.LogicalName {
							*activeCRLeaseTok = tokCopy
						}
						crLeaseMu.Unlock()
					} else if isCodeReviewLeaseLostError(rErr) {
						leaseLost.Store(true)
						cancelWork()
						return
					}
				}
			}
		}()
		defer func() {
			stopLeaseRenew()
			crLeaseMu.Lock()
			tokToRelease := activeCRLeaseTok
			activeCRLeaseTok = nil
			crLeaseMu.Unlock()
			if tokToRelease != nil && !leaseLost.Load() {
				rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer rCancel()
				_ = syncCoord.ReleaseLease(rCtx, tokToRelease)
			}
		}()
	}
	cfg, err := m.store.LoadSettings(workCtx)
	if err != nil {
		return
	}
	crCfg := cfg.EffectiveCodeReviewConfig()
	now := time.Now().UTC()
	item.Status = domain.CRStatusReviewing
	if selfHostID != "" {
		item.ReviewerHostID = selfHostID
	}
	item.Stage = "正在拉取 MR 与代码变更…"
	item.ProgressText = ""
	item.CompletedBatches = 0
	item.TotalBatches = 0
	item.StartedAt = &now
	item.ErrorMsg = ""
	item.UpdatedAt = now
	if leaseLost.Load() || !m.persistReviewIfActive(workCtx, id, gen, *item) {
		return
	}

	var progMu sync.Mutex
	lastProgEmit := time.Time{}
	updateProgress := func(stage, progressText string, doneBatches, totalBatches int, force bool) {
		if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
			return
		}
		progMu.Lock()
		defer progMu.Unlock()
		if !force && time.Since(lastProgEmit) < 1200*time.Millisecond {
			return
		}
		lastProgEmit = time.Now()
		if stage != "" {
			item.Stage = stage
		}
		item.ProgressText = progressText
		if totalBatches > 0 {
			item.TotalBatches = totalBatches
		}
		if doneBatches >= 0 {
			item.CompletedBatches = doneBatches
		}
		// Keep item.UpdatedAt stable during streaming progress updates so concurrent
		// code reviews do not constantly jump around in the updated_at-ordered list.
		m.persistReviewIfActive(workCtx, id, gen, *item)
	}

	startAt := time.Now()
	fail := func(msg string) {
		if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
			return
		}
		item.Status = domain.CRStatusFailed
		item.ReviewerHostID = ""
		item.Verdict = "error"
		item.Stage = ""
		item.ProgressText = ""
		item.StartedAt = nil
		item.ErrorMsg = msg
		item.DurationMs = time.Since(startAt).Milliseconds()
		item.UpdatedAt = time.Now().UTC()
		if !m.persistReviewIfActive(workCtx, id, gen, *item) {
			return
		}
		if m.notifyFn != nil {
			m.notifyFn("代码评审失败", item.DisplayTitle+"："+truncateRunes(msg, 80))
		}
	}

	ident, err := m.codeup.ResolveIdentity(workCtx, cfg)
	if err != nil {
		fail("无法连接云效：" + err.Error())
		return
	}
	orgID := fallbackStr(item.OrgID, ident.OrgID)
	repoRef := fallbackStr(item.RepoID, item.RepoPath)

	mr, err := m.codeup.GetMRDetail(workCtx, cfg, orgID, repoRef, item.LocalID)
	if err != nil {
		fail("拉取 MR 详情失败：" + err.Error())
		return
	}
	if item.TriggerSource != "manual" && (mr.State == "merged" || mr.State == "closed") {
		if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
			return
		}
		item.MRState = mr.State
		item.Status = domain.CRStatusClosed
		item.WritebackNote = "评审开始前该 MR 已" + map[string]string{"merged": "合并", "closed": "关闭"}[mr.State] + "。"
		item.UpdatedAt = time.Now().UTC()
		m.persistReviewIfActive(workCtx, id, gen, *item)
		return
	}

	// Re-check manual takeover before spending AI tokens.
	if item.TriggerSource == "auto" {
		if op := currentUserReviewerOpinion(mr.Reviewers, ident.UserID); op != "" {
			if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
				return
			}
			item.Status = domain.CRStatusManualTaken
			item.WritebackNote = fmt.Sprintf("检测到你已在云效手动评审（%s），自动跳过。", op)
			item.UpdatedAt = time.Now().UTC()
			m.persistReviewIfActive(workCtx, id, gen, *item)
			return
		}
	}

	patchSets, _ := m.codeup.ListPatchSets(workCtx, cfg, orgID, repoRef, item.LocalID)
	fromPS, toPS := resolveLatestPatchSetPair(patchSets)
	applyMRMetaToItem(item, mr, orgID, fromPS, toPS, countSourcePatchSetVersions(patchSets, toPS), time.Now().UTC())
	if syncCoord != nil {
		rk2, lid2, ps2 := crLeaseScopeKey(item)
		nextLeaseName := fmt.Sprintf("cr:%s:%s:%s", rk2, lid2, ps2)
		if nextLeaseName != currentCRLeaseName {
			tok2, won2, lErr2 := syncCoord.AcquireLease(workCtx, nextLeaseName, fmt.Sprintf("cr_%d", gen), 5*time.Minute)
			if !won2 || lErr2 != nil {
				var heldErr *syncengine.LeaseHeldError
				if lErr2 != nil && !errors.As(lErr2, &heldErr) {
					fail("获取新 PatchSet 评审租约失败：" + lErr2.Error())
					return
				}
				// Another host already owns the upgraded patchset lease: revert local item cleanly
				// ONLY if the stored item still shows reviewing owned by selfHostID so we never
				// clobber a newer remote sync update.
				if workCtx.Err() == nil && !leaseLost.Load() && m.isCurrentRun(id, gen) {
					if cur, gErr := m.store.GetCodeReview(workCtx, id); gErr == nil && cur != nil {
						if cur.Status == domain.CRStatusReviewing && strings.TrimSpace(cur.ReviewerHostID) == selfHostID {
							reverted := *cur
							reverted.Status = prevStatus
							reverted.ReviewerHostID = ""
							reverted.Stage = ""
							reverted.ProgressText = ""
							reverted.CompletedBatches = 0
							reverted.TotalBatches = 0
							reverted.StartedAt = nil
							reverted.UpdatedAt = time.Now().UTC()
							m.persistReviewIfActive(workCtx, id, gen, reverted)
						}
					}
				}
				return
			}
			crLeaseMu.Lock()
			oldTok := activeCRLeaseTok
			activeCRLeaseTok = tok2
			currentCRLeaseName = nextLeaseName
			crLeaseMu.Unlock()
			if oldTok != nil {
				rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = syncCoord.ReleaseLease(rCtx, oldTok)
				rCancel()
			}
		}
	}

	fromRef := fallbackStr(fromPS.CommitID, mr.TargetBranch)
	toRef := fallbackStr(toPS.CommitID, mr.SourceBranch)
	if fromRef == "" || toRef == "" {
		fail("缺少源分支或目标分支引用，无法获取 Diff")
		return
	}

	localRepoPath, localRepoName := MatchLocalRepoPath(cfg.Repos, item.RepoName, item.RepoPath)
	diffFiles, diffErr := m.codeup.CompareDiff(workCtx, cfg, orgID, repoRef, fromRef, toRef)
	if (diffErr != nil || len(diffFiles) == 0) && localRepoPath != "" {
		if localFiles, lErr := ReadLocalGitDiffFallback(workCtx, localRepoPath, fromRef, toRef); lErr == nil && len(localFiles) > 0 {
			diffFiles = localFiles
			diffErr = nil
		}
	}
	if diffErr != nil {
		fail("获取 MR Diff 失败：" + diffErr.Error())
		return
	}
	m.cacheDiffFiles(reviewDiffCacheKey(item), diffFiles)

	annotated := AnnotateUnifiedDiff(diffFiles, 60000, 32000)
	item.Files = annotated.FileStats
	item.ChangedFiles = len(annotated.FileStats)
	item.AddedLines = annotated.TotalAdded
	item.DeletedLines = annotated.TotalDeleted
	item.DiffPreview = annotated.PreviewText

	// Compute incremental diff & follow-up convergence state when re-reviewing after a previous round.
	var prevRound *domain.CodeReviewRoundRecord
	var priorRounds []domain.CodeReviewRoundRecord
	var activePrevFindings []domain.CodeReviewFinding
	var dismissedFindings []domain.CodeReviewFinding
	var incDiffText string
	var mrIncFiles []CodeupDiffFile
	var incChangedLines map[string]map[int]bool
	hasIncrementalDiff := false
	if len(item.History) > 0 {
		last := item.History[len(item.History)-1]
		prevRound = &last
		if len(item.History) > 1 {
			priorRounds = item.History[:len(item.History)-1]
		}
		activePrevFindings, dismissedFindings = CollectFollowUpFindingSets(item.History)
		if last.CommitSHA != "" && toPS.CommitID != "" && last.CommitSHA != toPS.CommitID {
			rawIncFiles, iErr := m.codeup.CompareDiff(workCtx, cfg, orgID, repoRef, last.CommitSHA, toPS.CommitID)
			if (iErr != nil || len(rawIncFiles) == 0) && localRepoPath != "" {
				if localInc, lErr := ReadLocalGitDiffFallback(workCtx, localRepoPath, last.CommitSHA, toPS.CommitID); lErr == nil && len(localInc) > 0 {
					rawIncFiles = localInc
					iErr = nil
				}
			}
			if iErr == nil && len(rawIncFiles) > 0 {
				hasIncrementalDiff = true
				mrIncFiles = FilterIncrementalDiffToMR(diffFiles, rawIncFiles, activePrevFindings)
				if len(mrIncFiles) > 0 {
					incDiffText = AnnotateUnifiedDiff(mrIncFiles, 12000, 0).AnnotatedText
					incChangedLines = ExtractChangedNewLines(mrIncFiles)
				} else {
					incDiffText = AnnotateUnifiedDiff(rawIncFiles, 12000, 0).AnnotatedText
				}
			}
		}
	}
	isFollowUp := prevRound != nil && !isManualTrigger && item.TriggerSource != "manual"

	riskFlags, highRisk := EvaluateRiskGuardrails(mr, annotated.FileStats, annotated.TotalAdded, annotated.TotalDeleted, crCfg)
	item.RiskFlags = riskFlags
	item.HighRisk = highRisk

	linkedWorkitemInfo := m.resolveLinkedTaskContext(workCtx, cfg, orgID, item, mr)

	repoRule := ""
	if crCfg.RepoRules != nil {
		repoRule = fallbackStr(crCfg.RepoRules[item.RepoName], crCfg.RepoRules[item.RepoID])
	}

	var stations []domain.StationProbe
	if m.stationsFn != nil {
		stations = m.stationsFn()
	}
	prefStation := strings.TrimSpace(crCfg.Station)
	strictEngine := prefStation != "" && !strings.EqualFold(prefStation, "auto")
	if !strictEngine {
		prefStation = ""
	}

	// On automatic incremental follow-up rounds, scope review batches strictly to files touched in
	// the latest push plus files with unresolved previous findings so untouched files from earlier
	// rounds are not re-scanned and cannot trigger endless new minor suggestions.
	reviewFiles := diffFiles
	skippedUnchanged := 0
	usedIncrementalScope := false
	if isFollowUp && hasIncrementalDiff && len(diffFiles) > 0 {
		scoped, skipped, okInc := SelectIncrementalReviewFiles(diffFiles, mrIncFiles, activePrevFindings)
		if okInc && (len(scoped) > 0 || len(mrIncFiles) > 0 || len(activePrevFindings) == 0) {
			reviewFiles = scoped
			skippedUnchanged = skipped
			usedIncrementalScope = skipped > 0 || len(scoped) == 0
		}
	}
	prevBriefText := ""
	if prevRound != nil {
		prevBriefText = fallbackStr(prevRound.ChangeBrief, item.ChangeBrief)
	}
	hasPrevBrief := prevBriefText != ""

	var parsed ParsedReviewOutput
	engine := ""
	// Fast-path when an incremental push (e.g. clean target-branch merge) modified zero MR files
	// and there are zero unresolved findings from the previous round.
	if isFollowUp && usedIncrementalScope && len(reviewFiles) == 0 && len(mrIncFiles) == 0 && len(activePrevFindings) == 0 {
		parsed = ParsedReviewOutput{
			Verdict:     "pass",
			Summary:     "本轮推送未改动当前 MR 的变更文件，上一轮无未决问题，已通过。",
			ChangeBrief: prevRound.ChangeBrief,
		}
		engine = prevRound.Engine
	} else {
		// Partition review files into complete, non-truncated review batches so large MRs
		// (30~100+ files) achieve 100% file coverage in fast parallel 1-shot turns without 60KB truncation
		// or slow unbounded local-disk tool loops.
		batches := BuildReviewDiffBatches(reviewFiles, 48000)
		if usedIncrementalScope && skippedUnchanged > 0 {
			updateProgress(
				fmt.Sprintf("AI 正在增量复审 %d/%d 个变动文件（跳过 %d 个未改动文件，共 %d 批）…", len(reviewFiles), len(diffFiles), skippedUnchanged, len(batches)),
				"", 0, len(batches), true,
			)
		} else {
			updateProgress(
				fmt.Sprintf("AI 正在审查 %d 个变更文件（共 %d 批）…", len(annotated.FileStats), len(batches)),
				"", 0, len(batches), true,
			)
		}

		var doneBatchesMu sync.Mutex
		completedBatches := 0

		runOneBatch := func(bCtx context.Context, batch ReviewDiffBatch) (ParsedReviewOutput, string, error) {
			sysPrompt, userPrompt, allowTools := BuildReviewPrompt(ReviewPromptInput{
				MR:                    mr,
				AnnotatedDiff:         batch.AnnotatedText,
				IncrementalDiff:       incDiffText,
				FileStats:             annotated.FileStats,
				TotalAdded:            annotated.TotalAdded,
				TotalDeleted:          annotated.TotalDeleted,
				DiffTruncated:         batch.Truncated,
				LocalRepoPath:         localRepoPath,
				LocalRepoName:         localRepoName,
				GlobalRules:           crCfg.GlobalRules,
				RepoRules:             repoRule,
				PreviousRound:         prevRound,
				PriorRounds:           priorRounds,
				ActivePrevFindings:    activePrevFindings,
				DismissedFindings:     dismissedFindings,
				IncrementalScoped:     usedIncrementalScope,
				SkippedUnchangedCount: skippedUnchanged,
				HasPrevChangeBrief:    hasPrevBrief,
				PassCommentHint:       crCfg.PassCommentTemplate,
				ExtraInstruction:      extraHint,
				LinkedWorkitemInfo:    linkedWorkitemInfo,
				AlibabaP3CEnabled:     crCfg.IsAlibabaP3CEnabled(),
				BatchIndex:            batch.Index,
				BatchTotal:            batch.Total,
				BatchFiles:            batch.Files,
			})
			workDir := ""
			if allowTools {
				workDir = localRepoPath
			}
			var lastErr error
			var lastParseReason string
			for attempt := 0; attempt < 2; attempt++ {
				if bCtx.Err() != nil {
					return ParsedReviewOutput{}, "", bCtx.Err()
				}
				attemptPrompt := userPrompt
				if attempt > 0 && lastParseReason != "" {
					attemptPrompt = userPrompt + "\n\n【格式纠错】你上一轮输出的 JSON 无法解析（原因：" + lastParseReason + `）。请严格只输出一个完整合法的 JSON 对象：字符串内的换行必须写成 \n，双引号必须写成 \"，inspectedLocalRepo 必须为字符串或 ""，不要截断也不要输出额外文字。`
				}
				raw, eng, aiErr := m.runAIFn(bCtx, cfg, stations, sources.HelperAIOptions{
					PreferredEngine:    prefStation,
					SubAgent:           strings.TrimSpace(crCfg.SubAgent),
					StrictEngine:       strictEngine,
					Model:              strings.TrimSpace(crCfg.Model),
					SystemPrompt:       sysPrompt,
					UserPrompt:         attemptPrompt,
					Temperature:        0,
					NoTimeout:          true,
					WorkDir:            workDir,
					AllowReadOnlyTools: allowTools,
					Effort:             strings.TrimSpace(crCfg.Effort),
					ExecMode:           agents.HeadlessModeEphemeral,
					OnStatus: func(st string) {
						if s := strings.TrimSpace(st); s != "" {
							updateProgress(s, "", -1, len(batches), false)
						}
					},
					OnChunk: func(partial, engName string) {
						chunkLen := len([]rune(partial))
						doneBatchesMu.Lock()
						doneNow := completedBatches
						doneBatchesMu.Unlock()
						engPrefix := ""
						if strings.TrimSpace(engName) != "" {
							engPrefix = engName + " · "
						}
						if len(batches) > 1 {
							updateProgress(
								fmt.Sprintf("AI 并行审查中（已完成 %d/%d 批）…", doneNow, len(batches)),
								fmt.Sprintf("%s第 %d 批已输出约 %d 字", engPrefix, batch.Index, chunkLen),
								doneNow, len(batches), false,
							)
						} else {
							updateProgress("AI 正在生成评审结论…", fmt.Sprintf("%s已生成约 %d 字", engPrefix, chunkLen), 0, 1, false)
						}
					},
				})
				if aiErr != nil {
					lastErr = aiErr
					// Only retry automatically when multi-batch transient failure occurs on attempt 0
					if len(batches) > 1 && attempt == 0 && bCtx.Err() == nil {
						continue
					}
					return ParsedReviewOutput{}, eng, aiErr
				}
				p, parseReason := ParseReviewAIJSONWithReason(raw)
				if parseReason == "" {
					doneBatchesMu.Lock()
					completedBatches++
					doneNow := completedBatches
					doneBatchesMu.Unlock()
					updateProgress(
						fmt.Sprintf("已完成 %d/%d 批审查，正在校验行号…", doneNow, len(batches)),
						"", doneNow, len(batches), true,
					)
					return p, eng, nil
				}
				lastParseReason = parseReason
				flat := strings.ReplaceAll(strings.TrimSpace(raw), "\n", " ")
				preview := truncateRunes(flat, 80)
				if fr := []rune(flat); len(fr) > 130 {
					preview = string(fr[:65]) + " … " + string(fr[len(fr)-50:])
				}
				lastErr = fmt.Errorf("AI 返回格式无法解析（%s；%s）", parseReason, preview)
			}
			return ParsedReviewOutput{}, "", lastErr
		}

		batchOutputs := make([]ParsedReviewOutput, len(batches))
		batchEngines := make([]string, len(batches))
		batchErrs := make([]error, len(batches))

		if len(batches) == 1 {
			batchOutputs[0], batchEngines[0], batchErrs[0] = runOneBatch(workCtx, batches[0])
		} else {
			// Run up to 2 batches concurrently so large 3~6 batch MRs complete in ~30-60s total.
			sem := make(chan struct{}, 2)
			var wg sync.WaitGroup
			for i, b := range batches {
				wg.Add(1)
				go func(idx int, batch ReviewDiffBatch) {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-workCtx.Done():
						batchErrs[idx] = workCtx.Err()
						return
					}
					batchOutputs[idx], batchEngines[idx], batchErrs[idx] = runOneBatch(workCtx, batch)
				}(i, b)
			}
			wg.Wait()
		}

		if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
			return
		}
		var firstErr error
		for i := range batches {
			if batchErrs[i] != nil && firstErr == nil {
				firstErr = batchErrs[i]
			}
			if engine == "" && batchEngines[i] != "" {
				engine = batchEngines[i]
			}
		}
		if firstErr != nil {
			fail("AI 评审执行失败：" + firstErr.Error())
			return
		}
		parsed = MergeBatchReviewOutputs(batchOutputs)
		if isFollowUp {
			parsed, _ = FilterFollowUpFindings(parsed, incChangedLines, hasIncrementalDiff, activePrevFindings, dismissedFindings)
		}
		if usedIncrementalScope && hasPrevBrief {
			parsed.ChangeBrief = MergeFollowUpChangeBrief(prevBriefText, parsed.ChangeBrief)
		} else if len(batches) > 1 && m.runAIFn != nil && !leaseLost.Load() && workCtx.Err() == nil && m.isCurrentRun(id, gen) {
			nonEmptyBriefs := make([]string, 0, len(batchOutputs))
			for _, bo := range batchOutputs {
				if cb := strings.TrimSpace(bo.ChangeBrief); cb != "" {
					nonEmptyBriefs = append(nonEmptyBriefs, cb)
				}
			}
			if len(nonEmptyBriefs) >= 2 {
				updateProgress("正在汇总多批次改动解读…", "", len(batches), len(batches), true)
				synSys, synUser := BuildSynthesizeChangeBriefPrompt(ReviewPromptInput{
					MR:                 mr,
					FileStats:          annotated.FileStats,
					TotalAdded:         annotated.TotalAdded,
					TotalDeleted:       annotated.TotalDeleted,
					LinkedWorkitemInfo: linkedWorkitemInfo,
				}, nonEmptyBriefs)
				synCtx, synCancel := context.WithTimeout(workCtx, 45*time.Second)
				synRaw, _, synErr := m.runAIFn(synCtx, cfg, stations, sources.HelperAIOptions{
					PreferredEngine:  prefStation,
					SubAgent:         strings.TrimSpace(crCfg.SubAgent),
					StrictEngine:     strictEngine,
					Model:            strings.TrimSpace(crCfg.Model),
					SystemPrompt:     synSys,
					UserPrompt:       synUser,
					Temperature:      0,
					Timeout:          45 * time.Second,
					BackgroundBudget: false,
					Effort:           strings.TrimSpace(crCfg.Effort),
					ExecMode:         agents.HeadlessModeEphemeral,
				})
				synCancel()
				if synErr == nil {
					if unified := ParseChangeBriefOutput(synRaw); unified != "" {
						parsed.ChangeBrief = unified
					}
				}
			}
		}
	}
	allowTools := false

	findings := make([]domain.CodeReviewFinding, 0, len(parsed.Findings))
	for i, pf := range parsed.Findings {
		canonPath, alignedLine, inlineOK := ValidateInlineTarget(pf.FilePath, pf.Line, annotated.ValidNewLines)
		findings = append(findings, domain.CodeReviewFinding{
			ID:          fmt.Sprintf("crf_%d_%s", i+1, uuid.NewString()[:6]),
			Severity:    pf.Severity,
			FilePath:    fallbackStr(canonPath, pf.FilePath),
			Line:        alignedLine,
			LineEnd:     pf.LineEnd,
			Title:       pf.Title,
			Detail:      pf.Detail,
			Suggestion:  pf.Suggestion,
			Included:    true,
			InlineValid: inlineOK,
		})
	}

	doneAt := time.Now().UTC()
	item.Stage = ""
	item.ProgressText = ""
	item.CompletedBatches = 0
	item.TotalBatches = 0
	item.StartedAt = nil
	item.Verdict = parsed.Verdict
	item.Summary = parsed.Summary
	if strings.TrimSpace(parsed.ChangeBrief) != "" {
		item.ChangeBrief = parsed.ChangeBrief
	}
	item.Findings = findings
	item.Engine = engine
	if parsed.InspectedLocalRepo != "" {
		item.InspectedLocalRepo = parsed.InspectedLocalRepo
	} else if allowTools && localRepoName != "" {
		item.InspectedLocalRepo = localRepoName
	}
	item.DurationMs = time.Since(startAt).Milliseconds()
	item.ReviewRound++
	// Preserve previous ReviewedPatchSetID/ReviewedCommitSHA when ListPatchSets transiently returned empty.
	if toPS.BizID != "" {
		item.ReviewedPatchSetID = toPS.BizID
	}
	if toPS.CommitID != "" {
		item.ReviewedCommitSHA = toPS.CommitID
	}
	item.LastReviewedAt = &doneAt
	item.UpdatedAt = doneAt

	// Verify MR state & latest commit SHA before any unattended auto-writeback (prevents approving unreviewed new pushes).
	verifyAutoPublishFresh := func() (fresh bool, staleNote string, shouldRequeue bool) {
		detNow, dErr := m.codeup.GetMRDetail(workCtx, cfg, orgID, repoRef, item.LocalID)
		if dErr == nil {
			if detNow.State == "merged" || detNow.State == "closed" {
				item.MRState = detNow.State
				item.Status = domain.CRStatusClosed
				return false, "评审完成前该 MR 已" + map[string]string{"merged": "合并", "closed": "关闭"}[detNow.State] + "，已跳过自动回写。", false
			}
			if opNow := currentUserReviewerOpinion(detNow.Reviewers, ident.UserID); opNow != "" && !isOwnSubmittedOpinion(*item, opNow) {
				item.Status = domain.CRStatusManualTaken
				return false, fmt.Sprintf("检测到你已在云效手动提交评审结论（%s），已跳过自动回写。", opNow), false
			}
		}
		if pssNow, pErr := m.codeup.ListPatchSets(workCtx, cfg, orgID, repoRef, item.LocalID); pErr == nil && len(pssNow) > 0 {
			_, latestTo := resolveLatestPatchSetPair(pssNow)
			if latestTo.CommitID != "" && item.ReviewedCommitSHA != "" && latestTo.CommitID != item.ReviewedCommitSHA {
				return false, "评审期间作者推送了新提交，已取消自动通过并加入增量复审。", true
			}
		}
		return true, "", false
	}

	if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
		return
	}

	// Apply configured writeback scale cleanly.
	selfRequeue := false
	switch crCfg.WritebackMode {
	case domain.CRWritebackLocalOnly:
		item.Status = domain.CRStatusAwaitingConfirm
		item.WritebackNote = "仅本地生成评审报告，核对后可一键提交到云效。"
		if m.notifyFn != nil && item.Verdict == "issues" {
			m.notifyFn("代码评审发现问题", fmt.Sprintf("%s（%d 处问题，待确认）", item.DisplayTitle, len(findings)))
		}

	case domain.CRWritebackDraft:
		if item.Verdict == "issues" && len(findings) > 0 {
			if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
				return
			}
			pErr := m.publishToYunxiao(workCtx, cfg, item, "COMMENT_ONLY", crCfg.CommentFormat, true)
			if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
				return
			}
			if pErr != nil {
				item.Status = domain.CRStatusAwaitingConfirm
				item.WritebackNote = "写入云效草稿失败，已保留本地结果：" + pErr.Error()
			}
			if m.notifyFn != nil {
				m.notifyFn("代码评审草稿已生成", fmt.Sprintf("%s（%d 处问题，请确认发布）", item.DisplayTitle, len(findings)))
			}
		} else {
			item.Status = domain.CRStatusAwaitingConfirm
			item.WritebackNote = "评审未发现问题（草稿模式下待你确认后提交 PASS）。"
		}

	case domain.CRWritebackSemiAuto:
		if item.Verdict == "pass" && !item.HighRisk {
			okFresh, staleNote, requeue := verifyAutoPublishFresh()
			if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
				return
			}
			if !okFresh {
				item.WritebackNote = staleNote
				if requeue {
					item.History = appendRoundHistory(item.History, *item)
					item.Status = domain.CRStatusQueued
					item.TriggerSource = "incremental"
					selfRequeue = true
				}
			} else {
				pErr := m.publishToYunxiao(workCtx, cfg, item, "PASS", crCfg.CommentFormat, false)
				if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
					return
				}
				if pErr != nil {
					item.Status = domain.CRStatusAwaitingConfirm
					item.WritebackNote = "自动通过回写失败，请手动提交：" + pErr.Error()
				}
			}
			// Silent on clean auto-PASS so we never interrupt user flow!
		} else {
			item.Status = domain.CRStatusAwaitingConfirm
			if item.Verdict == "pass" && item.HighRisk {
				item.WritebackNote = "评审未发现问题，但命中高风险护栏，等待你确认后通过。"
			} else {
				item.WritebackNote = fmt.Sprintf("发现 %d 处问题，等待你确认后提交到云效。", len(findings))
			}
			if m.notifyFn != nil {
				m.notifyFn("代码评审待你确认", item.DisplayTitle+"："+item.WritebackNote)
			}
		}

	case domain.CRWritebackFullAuto:
		okFresh, staleNote, requeue := verifyAutoPublishFresh()
		if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
			return
		}
		if !okFresh {
			item.WritebackNote = staleNote
			if requeue {
				item.History = appendRoundHistory(item.History, *item)
				item.Status = domain.CRStatusQueued
				item.TriggerSource = "incremental"
				selfRequeue = true
			}
		} else if item.Verdict == "pass" {
			if IsDraftOrWIPTitle(item.Title) {
				item.Status = domain.CRStatusAwaitingConfirm
				item.WritebackNote = "评审未发现问题，但标题含 WIP / Draft 标记，禁止自动通过，等待你确认后再提交。"
				if m.notifyFn != nil {
					m.notifyFn("代码评审待你确认", item.DisplayTitle+"："+item.WritebackNote)
				}
			} else {
				pErr := m.publishToYunxiao(workCtx, cfg, item, "PASS", crCfg.CommentFormat, false)
				if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
					return
				}
				if pErr != nil {
					item.Status = domain.CRStatusAwaitingConfirm
					item.WritebackNote = "自动通过回写失败：" + pErr.Error()
				}
			}
		} else {
			op := "COMMENT_ONLY"
			if crCfg.IssueAction == domain.CRIssueActionNotPass {
				op = "NOT_PASS"
			}
			pErr := m.publishToYunxiao(workCtx, cfg, item, op, crCfg.CommentFormat, false)
			if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
				return
			}
			if pErr != nil {
				item.Status = domain.CRStatusAwaitingConfirm
				item.WritebackNote = "自动提交评审意见失败：" + pErr.Error()
			} else if m.notifyFn != nil {
				m.notifyFn("已自动提交代码评审意见", fmt.Sprintf("%s（%d 处问题）", item.DisplayTitle, len(findings)))
			}
		}
	}

	if leaseLost.Load() || workCtx.Err() != nil || !m.isCurrentRun(id, gen) {
		return
	}
	if !m.persistReviewIfActive(workCtx, id, gen, *item) {
		return
	}
	if selfRequeue {
		m.enqueue(item.ID)
	}
}

func (m *Manager) publishToYunxiao(ctx context.Context, cfg domain.AppSettings, item *domain.CodeReviewItem, opinion, commentFormat string, asDraft bool) (retErr error) {
	orgID := strings.TrimSpace(item.OrgID)
	if orgID == "" {
		if ident, err := m.codeup.ResolveIdentity(ctx, cfg); err == nil {
			orgID = ident.OrgID
			item.OrgID = orgID
		}
	}
	repoRef := fallbackStr(item.RepoID, item.RepoPath)
	if orgID == "" || repoRef == "" || item.LocalID == "" {
		return errors.New("缺少云效组织/仓库/MR 编号，无法回写")
	}

	// Ensure we have latest PatchSet BizIDs for comment anchoring.
	if item.PatchSetBizID == "" || (commentFormat == domain.CRCommentFormatInlineAndSummary && (item.FromPatchSetBizID == "" || item.ToPatchSetBizID == "")) {
		if pss, err := m.codeup.ListPatchSets(ctx, cfg, orgID, repoRef, item.LocalID); err == nil && len(pss) > 0 {
			fromPS, toPS := resolveLatestPatchSetPair(pss)
			if toPS.BizID != "" {
				item.PatchSetBizID = toPS.BizID
				item.ToPatchSetBizID = toPS.BizID
			}
			if fromPS.BizID != "" {
				item.FromPatchSetBizID = fromPS.BizID
			}
		}
	}

	// Cross-host submit lease & global writeback_ledger idempotency guard.
	submitWBKey := ""
	if coord := m.activeSyncCoord(); coord != nil {
		rk, lid, psid := crLeaseScopeKey(item)
		submitLeaseName := fmt.Sprintf("cr_submit:%s:%s:%s", rk, lid, psid)
		tok, won, lErr := coord.AcquireLease(ctx, submitLeaseName, item.ID, 60*time.Second)
		if !won || lErr != nil {
			return errors.New("其他主机正在提交该 MR 的评审意见，请稍候")
		}
		if tok != nil {
			defer func() {
				rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer rCancel()
				_ = coord.ReleaseLease(rCtx, tok)
			}()
		}
		opHash := crOpinionHash(opinion, commentFormat, asDraft, item)
		submitWBKey = fmt.Sprintf("cr_submit:%s:%s:%s:%s", rk, lid, psid, opHash)
		if has, _ := m.store.HasWritebackKey(ctx, submitWBKey); has {
			item.WritebackNote = "检测到相同评审意见已提交至云效，已自动去重跳过。"
			item.UpdatedAt = time.Now().UTC()
			return nil
		}
		defer func() {
			if retErr == nil && submitWBKey != "" {
				_ = m.store.RecordWritebackSuccess(ctx, submitWBKey, item.ID, domain.SourceYunxiao, item.LocalID, opinion)
			}
		}()
	}

	useInline := commentFormat == domain.CRCommentFormatInlineAndSummary &&
		item.FromPatchSetBizID != "" && item.ToPatchSetBizID != ""

	// Best-effort remote dedup to prevent duplicate comments on retry.
	existingRemoteKeys := map[string]bool{}
	if existingCmts, lErr := m.codeup.ListComments(ctx, cfg, orgID, repoRef, item.LocalID); lErr == nil {
		for _, cm := range existingCmts {
			k := strings.ToLower(NormalizeDiffPath(cm.FilePath)) + "|" + fmt.Sprintf("%d", cm.Line) + "|" + strings.TrimSpace(cm.Content)
			existingRemoteKeys[k] = true
		}
	}

	existingDraftSet := map[string]bool{}
	for _, did := range item.DraftCommentIDs {
		if d := strings.TrimSpace(did); d != "" {
			existingDraftSet[d] = true
		}
	}

	var fallbackFindings []domain.CodeReviewFinding
	var createdDraftIDs []string
	inlinePosted := 0
	hasExistingGlobalDraft := false
	inlineDraftIDs := map[string]bool{}
	for _, f := range item.Findings {
		if f.IsDraft && f.YunxiaoCommentID != "" {
			inlineDraftIDs[f.YunxiaoCommentID] = true
		}
	}
	for _, did := range item.DraftCommentIDs {
		if did != "" && !inlineDraftIDs[did] {
			hasExistingGlobalDraft = true
			break
		}
	}

	for i := range item.Findings {
		f := &item.Findings[i]
		if !f.Included {
			continue
		}
		// Skip already-published non-draft comments, AND skip already-created draft inline comments
		// when publishing drafts (SubmitReview with SubmitDraftCommentIDs publishes them cleanly without duplicates!).
		if !asDraft && f.Published && !f.IsDraft {
			continue
		}
		if !asDraft && f.IsDraft && f.YunxiaoCommentID != "" && existingDraftSet[f.YunxiaoCommentID] {
			inlinePosted++
			continue
		}
		body := FormatFindingComment(f)
		if useInline && f.InlineValid && f.FilePath != "" && f.Line > 0 {
			dedupKey := strings.ToLower(NormalizeDiffPath(f.FilePath)) + "|" + fmt.Sprintf("%d", f.Line) + "|" + strings.TrimSpace(body)
			if existingRemoteKeys[dedupKey] {
				f.Published = !asDraft
				f.IsDraft = asDraft
				f.FallbackToGlobal = false
				inlinePosted++
				continue
			}
			cid, err := m.codeup.CreateComment(ctx, cfg, CodeupCommentCreateReq{
				OrgID:             orgID,
				RepoID:            repoRef,
				LocalID:           item.LocalID,
				CommentType:       "INLINE_COMMENT",
				Content:           body,
				Draft:             asDraft,
				PatchSetBizID:     item.ToPatchSetBizID,
				FromPatchSetBizID: item.FromPatchSetBizID,
				ToPatchSetBizID:   item.ToPatchSetBizID,
				FilePath:          f.FilePath,
				LineNumber:        f.Line,
			})
			if err == nil {
				f.YunxiaoCommentID = cid
				f.Published = !asDraft
				f.IsDraft = asDraft
				f.FallbackToGlobal = false
				inlinePosted++
				if asDraft && cid != "" {
					createdDraftIDs = append(createdDraftIDs, cid)
				}
				continue
			}
			// Graceful fallback to global summary so feedback is NEVER silently dropped!
			f.FallbackToGlobal = true
		} else {
			f.FallbackToGlobal = true
		}
		fallbackFindings = append(fallbackFindings, *f)
	}

	globalComment := BuildFinalGlobalReviewComment(item.Summary, fallbackFindings, inlinePosted)

	if asDraft {
		var draftErr error
		if globalComment != "" && item.PatchSetBizID != "" {
			if cid, err := m.codeup.CreateComment(ctx, cfg, CodeupCommentCreateReq{
				OrgID:         orgID,
				RepoID:        repoRef,
				LocalID:       item.LocalID,
				CommentType:   "GLOBAL_COMMENT",
				Content:       globalComment,
				Draft:         true,
				PatchSetBizID: item.PatchSetBizID,
			}); err == nil && cid != "" {
				createdDraftIDs = append(createdDraftIDs, cid)
			} else if err != nil {
				draftErr = err
			}
		}
		if len(createdDraftIDs) == 0 && (len(fallbackFindings) > 0 || globalComment != "" || inlinePosted > 0) && draftErr != nil {
			return fmt.Errorf("保存云效草稿失败: %w", draftErr)
		}
		if len(createdDraftIDs) > 0 {
			item.DraftCommentIDs = append(item.DraftCommentIDs, createdDraftIDs...)
		}
		item.Status = domain.CRStatusDraftSaved
		item.SubmittedOpinion = "DRAFT"
		item.WritebackNote = fmt.Sprintf("已在云效保存草稿评论（行内 %d 条），确认后可一键发布。", inlinePosted)
		item.UpdatedAt = time.Now().UTC()
		return nil
	}

	submitDrafts := append([]string(nil), item.DraftCommentIDs...)
	// Avoid duplicating global review comment when an existing global draft is already in SubmitDraftCommentIDs.
	reviewCommentToSend := globalComment
	if hasExistingGlobalDraft && len(fallbackFindings) == 0 {
		reviewCommentToSend = ""
	}
	switch opinion {
	case "PASS", "NOT_PASS":
		if err := m.codeup.SubmitReview(ctx, cfg, CodeupReviewSubmitReq{
			OrgID:                 orgID,
			RepoID:                repoRef,
			LocalID:               item.LocalID,
			ReviewOpinion:         opinion,
			ReviewComment:         reviewCommentToSend,
			SubmitDraftCommentIDs: submitDrafts,
		}); err != nil {
			return err
		}
		now := time.Now().UTC()
		item.SubmittedAt = &now
		item.SubmittedOpinion = opinion
		item.DraftCommentIDs = nil
		for i := range item.Findings {
			if item.Findings[i].Included {
				item.Findings[i].Published = true
				item.Findings[i].IsDraft = false
			}
		}
		if opinion == "PASS" {
			item.Status = domain.CRStatusPassed
			item.WritebackNote = "已提交云效评审通过（PASS）。"
		} else {
			item.Status = domain.CRStatusRejected
			item.WritebackNote = fmt.Sprintf("已提交云效评审不通过（NOT_PASS，行内 %d 条）。", inlinePosted)
		}
		item.UpdatedAt = now
		return nil

	default: // COMMENT_ONLY
		if len(submitDrafts) > 0 {
			// Always publish existing drafts cleanly via SubmitReview (without ReviewOpinion) so drafts are never orphaned!
			if err := m.codeup.SubmitReview(ctx, cfg, CodeupReviewSubmitReq{
				OrgID:                 orgID,
				RepoID:                repoRef,
				LocalID:               item.LocalID,
				ReviewComment:         reviewCommentToSend,
				SubmitDraftCommentIDs: submitDrafts,
			}); err != nil {
				return err
			}
		} else if globalComment != "" {
			dedupGlobalKey := "|0|" + strings.TrimSpace(globalComment)
			if !existingRemoteKeys[dedupGlobalKey] && item.PatchSetBizID != "" {
				if _, err := m.codeup.CreateComment(ctx, cfg, CodeupCommentCreateReq{
					OrgID:         orgID,
					RepoID:        repoRef,
					LocalID:       item.LocalID,
					CommentType:   "GLOBAL_COMMENT",
					Content:       globalComment,
					Draft:         false,
					PatchSetBizID: item.PatchSetBizID,
				}); err != nil {
					return err
				}
			}
		}
		now := time.Now().UTC()
		item.SubmittedAt = &now
		item.SubmittedOpinion = "COMMENT_ONLY"
		item.DraftCommentIDs = nil
		for i := range item.Findings {
			if item.Findings[i].Included {
				item.Findings[i].Published = true
				item.Findings[i].IsDraft = false
			}
		}
		item.Status = domain.CRStatusCommented
		item.WritebackNote = fmt.Sprintf("已发布评审意见到云效（行内 %d 条）。", inlinePosted)
		item.UpdatedAt = now
		return nil
	}
}

// FormatFindingComment formats one finding in natural, crisp human review wording.
func FormatFindingComment(f *domain.CodeReviewFinding) string {
	var parts []string
	prefix := ""
	if f.Severity == "blocker" {
		prefix = "[需修改] "
	}
	if strings.TrimSpace(f.Title) != "" && strings.TrimSpace(f.Detail) != "" && !strings.Contains(f.Detail, f.Title) {
		parts = append(parts, prefix+strings.TrimSpace(f.Title)+"："+strings.TrimSpace(f.Detail))
	} else {
		parts = append(parts, prefix+fallbackStr(f.Detail, f.Title))
	}
	if sug := strings.TrimSpace(f.Suggestion); sug != "" {
		parts = append(parts, "建议："+sug)
	}
	return SanitizeReviewComment(strings.Join(parts, "\n"))
}

// BuildFinalGlobalReviewComment composes the global review comment, appending any findings that
// were not posted inline (either in global_only mode or after inline fallback).
func BuildFinalGlobalReviewComment(summary string, fallbackFindings []domain.CodeReviewFinding, inlinePosted int) string {
	var b strings.Builder
	if s := strings.TrimSpace(summary); s != "" {
		b.WriteString(s)
	}
	if len(fallbackFindings) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		for i, f := range fallbackFindings {
			loc := strings.TrimSpace(f.FilePath)
			if loc != "" && f.Line > 0 {
				loc = fmt.Sprintf("`%s:%d`", loc, f.Line)
			} else if loc != "" {
				loc = fmt.Sprintf("`%s`", loc)
			}
			tag := "建议"
			if f.Severity == "blocker" {
				tag = "需修改"
			}
			b.WriteString(fmt.Sprintf("%d. [%s]", i+1, tag))
			if loc != "" {
				b.WriteString(" " + loc)
			}
			b.WriteString(" " + strings.TrimSpace(f.Title))
			if d := strings.TrimSpace(f.Detail); d != "" && d != strings.TrimSpace(f.Title) {
				b.WriteString("：" + d)
			}
			if sug := strings.TrimSpace(f.Suggestion); sug != "" {
				b.WriteString("\n   改法：" + sug)
			}
			b.WriteByte('\n')
		}
	} else if inlinePosted > 0 && b.Len() == 0 {
		b.WriteString(fmt.Sprintf("已标注 %d 条行内意见，请查看具体位置。", inlinePosted))
	}
	return SanitizeReviewComment(b.String())
}

// --- Internal helpers ---

func (m *Manager) recordPollError(err error) {
	now := time.Now().UTC()
	msg := err.Error()
	low := strings.ToLower(msg)
	isRL := strings.Contains(low, "429") || strings.Contains(low, "rate limit") || strings.Contains(low, "rate_limit") || strings.Contains(low, "too many requests") || strings.Contains(low, "限流")

	m.mu.Lock()
	m.lastPollAt = &now
	m.lastPollError = msg
	m.consecutiveErr++
	if isRL {
		m.rateLimited = true
		backoff := time.Duration(minInt(m.consecutiveErr, 5)) * 2 * time.Minute
		ra := now.Add(backoff)
		m.retryAfterAt = &ra
	} else if m.consecutiveErr >= 3 {
		ra := now.Add(3 * time.Minute)
		m.retryAfterAt = &ra
	}
	m.mu.Unlock()
}

func computeSyncCutoff(cfg domain.CodeReviewConfig, now time.Time) time.Time {
	if cfg.OnlyAfterEnabled && strings.TrimSpace(cfg.EnabledAt) != "" {
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(cfg.EnabledAt)); err == nil {
			return t.UTC()
		}
	}
	if cfg.LookbackHours > 0 {
		return now.Add(-time.Duration(cfg.LookbackHours) * time.Hour)
	}
	return time.Time{}
}

func repoPassesFilters(repoName, repoID, repoPath string, include, exclude []string) bool {
	matchesAny := func(patterns []string) bool {
		for _, p := range patterns {
			pLow := strings.ToLower(strings.TrimSpace(p))
			if pLow == "" {
				continue
			}
			if strings.EqualFold(repoName, pLow) || strings.EqualFold(repoID, pLow) ||
				strings.EqualFold(repoPath, pLow) || strings.HasSuffix(strings.ToLower(repoPath), "/"+pLow) {
				return true
			}
		}
		return false
	}
	if len(exclude) > 0 && matchesAny(exclude) {
		return false
	}
	if len(include) > 0 {
		return matchesAny(include)
	}
	return true
}

func currentUserReviewerOpinion(reviewers []CodeupReviewer, userID string) string {
	if strings.TrimSpace(userID) == "" {
		return ""
	}
	for _, r := range reviewers {
		if strings.EqualFold(r.ID, userID) {
			op := strings.ToUpper(strings.TrimSpace(fallbackStr(r.ReviewOpinion, r.Status)))
			if op == "PASS" || op == "NOT_PASS" || op == "APPROVED" {
				return op
			}
		}
	}
	return ""
}

// isOwnSubmittedOpinion reports whether a Yunxiao reviewer opinion (e.g. NOT_PASS) was already
// submitted by StarHelm itself in the current or most recent archived round, preventing Round 2+
// incremental re-reviews from being falsely aborted as manual takeover.
func isOwnSubmittedOpinion(item domain.CodeReviewItem, manualOpinion string) bool {
	op := strings.ToUpper(strings.TrimSpace(manualOpinion))
	if op == "" {
		return false
	}
	same := func(sub string) bool {
		s := strings.ToUpper(strings.TrimSpace(sub))
		if s == "" {
			return false
		}
		if s == op {
			return true
		}
		return (s == "PASS" && op == "APPROVED") || (s == "APPROVED" && op == "PASS")
	}
	if same(item.SubmittedOpinion) {
		return true
	}
	for i := len(item.History) - 1; i >= 0; i-- {
		if strings.TrimSpace(item.History[i].SubmittedAs) != "" {
			return same(item.History[i].SubmittedAs)
		}
	}
	return false
}

func resolveLatestPatchSetPair(patchSets []CodeupPatchSet) (fromPS, toPS CodeupPatchSet) {
	if len(patchSets) == 0 {
		return CodeupPatchSet{}, CodeupPatchSet{}
	}
	sorted := append([]CodeupPatchSet(nil), patchSets...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].VersionNo != sorted[j].VersionNo {
			return sorted[i].VersionNo < sorted[j].VersionNo
		}
		return sorted[i].CreatedAt.Before(sorted[j].CreatedAt)
	})
	for _, ps := range sorted {
		if strings.Contains(ps.RefType, "TARGET") {
			fromPS = ps
		} else if strings.Contains(ps.RefType, "SOURCE") || ps.RefType == "" {
			toPS = ps
		}
	}
	if toPS.BizID == "" && toPS.CommitID == "" {
		toPS = sorted[len(sorted)-1]
	}
	if fromPS.BizID == "" && fromPS.CommitID == "" && len(sorted) >= 2 {
		fromPS = sorted[0]
	}
	return fromPS, toPS
}

func countSourcePatchSetVersions(patchSets []CodeupPatchSet, toPS CodeupPatchSet) int {
	if toPS.VersionNo > 0 {
		return toPS.VersionNo
	}
	n := 0
	for _, ps := range patchSets {
		if !strings.Contains(ps.RefType, "TARGET") {
			n++
		}
	}
	if n > 0 {
		return n
	}
	return len(patchSets)
}

func newReviewItemFromMR(mr CodeupMR, orgID string, fromPS, toPS CodeupPatchSet, psCount int, triggerSource string, now time.Time) domain.CodeReviewItem {
	it := domain.CodeReviewItem{
		ID:            "cr_" + uuid.NewString()[:8],
		TriggerSource: triggerSource,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	applyMRMetaToItem(&it, mr, orgID, fromPS, toPS, psCount, now)
	return it
}

func applyMRMetaToItem(it *domain.CodeReviewItem, mr CodeupMR, orgID string, fromPS, toPS CodeupPatchSet, psCount int, now time.Time) {
	it.OrgID = fallbackStr(orgID, fallbackStr(mr.OrgID, it.OrgID))
	it.RepoID = fallbackStr(mr.RepoID, it.RepoID)
	it.RepoPath = fallbackStr(mr.RepoPath, it.RepoPath)
	it.RepoName = fallbackStr(mr.RepoName, fallbackStr(it.RepoName, deriveRepoShortName(it.RepoPath, mr.WebURL, it.RepoID)))
	it.LocalID = fallbackStr(mr.LocalID, it.LocalID)
	it.Title = fallbackStr(mr.Title, it.Title)
	it.DisplayTitle = FormatReviewDisplayTitle(it.RepoName, it.LocalID, it.Title)
	if mr.Description != "" {
		it.Description = mr.Description
	}
	it.URL = normalizeCodeupMRURL(fallbackStr(mr.WebURL, it.URL), it.OrgID, it.RepoPath, it.LocalID)
	it.AuthorID = fallbackStr(mr.AuthorID, it.AuthorID)
	it.AuthorName = fallbackStr(mr.AuthorName, it.AuthorName)
	it.SourceBranch = fallbackStr(mr.SourceBranch, it.SourceBranch)
	it.TargetBranch = fallbackStr(mr.TargetBranch, it.TargetBranch)
	it.MRState = fallbackStr(mr.State, fallbackStr(it.MRState, "opened"))
	if toPS.BizID != "" {
		it.PatchSetBizID = toPS.BizID
		it.ToPatchSetBizID = toPS.BizID
	}
	if fromPS.BizID != "" {
		it.FromPatchSetBizID = fromPS.BizID
	}
	if toPS.CommitID != "" {
		it.HeadCommitSHA = toPS.CommitID
	}
	if fromPS.CommitID != "" {
		it.BaseCommitSHA = fromPS.CommitID
	}
	if psCount > 0 {
		it.PatchSetCount = psCount
	}
	if ser := ExtractLinkedWorkitemSerial(it.Title, it.Description, it.SourceBranch); ser != "" {
		it.LinkedWorkitemSerial = ser
	}
	if !mr.UpdatedAt.IsZero() {
		t := mr.UpdatedAt
		it.MRUpdatedAt = &t
	}
	tSync := now
	it.LastSyncedAt = &tSync
}

func appendRoundHistory(hist []domain.CodeReviewRoundRecord, item domain.CodeReviewItem) []domain.CodeReviewRoundRecord {
	if len(hist) > 0 {
		last := hist[len(hist)-1]
		if last.Round == item.ReviewRound && last.PatchSetID == item.ReviewedPatchSetID {
			return hist
		}
	}
	rec := domain.CodeReviewRoundRecord{
		Round:       item.ReviewRound,
		PatchSetID:  item.ReviewedPatchSetID,
		CommitSHA:   item.ReviewedCommitSHA,
		Verdict:     item.Verdict,
		Summary:     item.Summary,
		ChangeBrief: item.ChangeBrief,
		Findings:    append([]domain.CodeReviewFinding(nil), item.Findings...),
		Engine:      item.Engine,
		SubmittedAs: item.SubmittedOpinion,
		ReviewedAt:  time.Now().UTC(),
	}
	if item.LastReviewedAt != nil {
		rec.ReviewedAt = *item.LastReviewedAt
	}
	hist = append(hist, rec)
	if len(hist) > 10 {
		hist = hist[len(hist)-10:]
	}
	return hist
}

func isGenericReviewBranch(b string) bool {
	low := strings.ToLower(strings.TrimSpace(b))
	switch low {
	case "", "main", "master", "dev", "develop", "development", "test", "staging", "release", "head":
		return true
	}
	return strings.HasPrefix(low, "release/")
}

var (
	mdImageRe = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	mdLinkRe  = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	mdNoiseRe = regexp.MustCompile(`[*_` + "`" + `~>#]+`)
)

func summarizeLinkedDescription(raw string, maxRunes int) string {
	s := strings.TrimSpace(stripSimpleHTML(raw))
	if s == "" {
		return ""
	}
	s = mdImageRe.ReplaceAllString(s, " ")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = mdNoiseRe.ReplaceAllString(s, "")
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	kept := make([]string, 0, 6)
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		kept = append(kept, t)
		if len(kept) >= 6 {
			break
		}
	}
	return truncateRunes(strings.Join(kept, " "), maxRunes)
}

func formatLinkedWorkitemPromptInfo(lc LinkedWorkitemContext) string {
	var parts []string
	head := strings.TrimSpace(lc.Title)
	if lc.Serial != "" {
		if head != "" {
			head = fmt.Sprintf("[%s] %s", lc.Serial, head)
		} else {
			head = lc.Serial
		}
	}
	if head != "" {
		parts = append(parts, "标题："+head)
	}
	var meta []string
	if lc.Category != "" {
		meta = append(meta, "类型="+lc.Category)
	}
	if lc.StatusName != "" {
		meta = append(meta, "状态="+lc.StatusName)
	}
	if lc.Assignee != "" {
		meta = append(meta, "负责人="+lc.Assignee)
	}
	if len(meta) > 0 {
		parts = append(parts, strings.Join(meta, " · "))
	}
	if desc := strings.TrimSpace(lc.Description); desc != "" {
		parts = append(parts, "内容说明：\n"+truncateRunes(desc, 1000))
	}
	return strings.Join(parts, "\n")
}

func taskFieldValue(fields []domain.TaskField, keys ...string) string {
	for _, f := range fields {
		fk := strings.ToLower(strings.TrimSpace(f.Key))
		if fk == "" {
			continue
		}
		for _, want := range keys {
			if fk == strings.ToLower(strings.TrimSpace(want)) {
				if v := strings.TrimSpace(f.Value); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

// resolveLinkedTaskContext discovers the business task or Yunxiao workitem solved by this MR
// (checking manual link -> local StarHelm tasks -> Yunxiao Projex workitem lookup), updates
// item.Linked* metadata, and returns formatted context text for the AI review prompt.
func (m *Manager) resolveLinkedTaskContext(ctx context.Context, cfg domain.AppSettings, orgID string, item *domain.CodeReviewItem, mr CodeupMR) string {
	if item == nil {
		return ""
	}
	serial := strings.TrimSpace(item.LinkedWorkitemSerial)
	if serial == "" {
		serial = ExtractLinkedWorkitemSerial(mr.Title, mr.Description, mr.SourceBranch)
		if serial != "" {
			item.LinkedWorkitemSerial = serial
		}
	} else if item.LinkedWorkitemURL == "" && item.LinkedTaskID == "" {
		if norm := NormalizeWorkitemSerialCandidate(serial); norm != "" && norm != serial {
			serial = norm
			item.LinkedWorkitemSerial = norm
		}
	}
	urlWorkitemID := ExtractLinkedWorkitemIDFromURL(mr.Description)

	var matchedTask *domain.Task
	if m.store != nil {
		if explicitID := strings.TrimSpace(item.LinkedTaskID); explicitID != "" {
			if t, err := m.store.GetTask(ctx, explicitID); err == nil && t != nil {
				matchedTask = t
			}
		}
		if matchedTask == nil {
			if tasks, err := m.store.ListTasksLight(ctx); err == nil && len(tasks) > 0 {
				wantSerial := strings.ToUpper(strings.TrimSpace(serial))
				wantMRID := strings.TrimSpace(mr.LocalID)
				wantRepo := strings.ToLower(strings.TrimSpace(mr.RepoName))
				wantBranch := strings.TrimSpace(mr.SourceBranch)
				if isGenericReviewBranch(wantBranch) {
					wantBranch = ""
				}
				var bestIdx = -1
				bestScore := 0
				for i := range tasks {
					t := &tasks[i]
					score := 0
					if wantSerial != "" {
						if strings.EqualFold(strings.TrimSpace(t.ExternalID), wantSerial) {
							score = 100
						} else if strings.EqualFold(taskFieldValue(t.Fields, "serialNumber", "单号", "工作项编号", "编号"), wantSerial) {
							score = 100
						} else if strings.Contains(strings.ToUpper(t.Title), wantSerial) {
							score = 80
						} else {
							for _, sc := range t.SplitChildren {
								if strings.EqualFold(strings.TrimSpace(sc.YunxiaoSerial), wantSerial) {
									score = 70
									break
								}
							}
						}
					}
					if score < 90 && wantMRID != "" && t.DevOps != nil && strings.TrimSpace(t.DevOps.MRID) == wantMRID {
						repoLow := strings.ToLower(strings.TrimSpace(t.DevOps.RepoName))
						if wantRepo == "" || repoLow == "" || repoLow == wantRepo || strings.HasSuffix(repoLow, "/"+wantRepo) {
							score = 95
						}
					}
					if score < 60 && wantBranch != "" && strings.EqualFold(strings.TrimSpace(t.BranchName), wantBranch) {
						score = 60
					}
					if score > bestScore {
						bestScore = score
						bestIdx = i
					}
				}
				if bestIdx >= 0 {
					if full, gErr := m.store.GetTask(ctx, tasks[bestIdx].ID); gErr == nil && full != nil {
						matchedTask = full
					} else {
						cp := tasks[bestIdx]
						matchedTask = &cp
					}
				}
			}
		}
	}

	var lc LinkedWorkitemContext
	if matchedTask != nil {
		item.LinkedTaskID = matchedTask.ID
		lc.TaskID = matchedTask.ID
		lc.Title = strings.TrimSpace(matchedTask.Title)
		lc.Assignee = strings.TrimSpace(matchedTask.SourceAssignee)
		lc.URL = strings.TrimSpace(matchedTask.SourceURL)
		lc.StatusName = fallbackStr(taskFieldValue(matchedTask.Fields, "statusName", "status", "来源状态", "状态"), "")
		lc.Category = taskFieldValue(matchedTask.Fields, "workitemType", "工作项类型", "类型")
		if ser := strings.TrimSpace(serial); ser != "" {
			lc.Serial = ser
		} else if ext := strings.TrimSpace(matchedTask.ExternalID); workitemSerRe.MatchString(ext) {
			lc.Serial = ext
			item.LinkedWorkitemSerial = ext
		} else if fSer := taskFieldValue(matchedTask.Fields, "serialNumber", "单号", "工作项编号", "编号"); fSer != "" {
			lc.Serial = fSer
			item.LinkedWorkitemSerial = lc.Serial
		}
		descParts := make([]string, 0, 2)
		if d := strings.TrimSpace(matchedTask.Description); d != "" {
			descParts = append(descParts, d)
		}
		if en := strings.TrimSpace(matchedTask.ExtraNotes); en != "" {
			descParts = append(descParts, "补充说明："+truncateRunes(en, 300))
		}
		lc.Description = strings.Join(descParts, "\n")
	}

	// If no local StarHelm task matched (e.g. colleague's workitem assigned to them), query Yunxiao Projex directly.
	if (lc.Title == "" || lc.Description == "") && m.codeup != nil {
		if lookupCli, ok := m.codeup.(WorkitemLookupClient); ok {
			lookupKey := fallbackStr(serial, urlWorkitemID)
			if lookupKey != "" {
				if remoteCtx, found := lookupCli.LookupWorkitem(ctx, cfg, orgID, lookupKey); found {
					if remoteCtx.Serial != "" {
						lc.Serial = remoteCtx.Serial
						item.LinkedWorkitemSerial = remoteCtx.Serial
					}
					if lc.Title == "" && remoteCtx.Title != "" {
						lc.Title = remoteCtx.Title
					}
					if lc.Description == "" && remoteCtx.Description != "" {
						lc.Description = remoteCtx.Description
					}
					if lc.URL == "" && remoteCtx.URL != "" {
						lc.URL = remoteCtx.URL
					}
					if lc.StatusName == "" {
						lc.StatusName = remoteCtx.StatusName
					}
					if lc.Category == "" {
						lc.Category = remoteCtx.Category
					}
					if lc.Assignee == "" {
						lc.Assignee = remoteCtx.Assignee
					}
				}
			}
		}
	}

	if lc.Title != "" {
		item.LinkedWorkitemTitle = lc.Title
	}
	if lc.URL != "" {
		item.LinkedWorkitemURL = lc.URL
	}
	if sum := summarizeLinkedDescription(lc.Description, 220); sum != "" {
		item.LinkedWorkitemSummary = sum
	}
	return formatLinkedWorkitemPromptInfo(lc)
}

// LinkTask manually binds (or clears) a local StarHelm task or Yunxiao workitem serial on a CodeReviewItem,
// immediately resolving its title, summary, and link for reviewer context.
func (m *Manager) LinkTask(ctx context.Context, reviewID, taskID, workitemSerial string) (domain.CodeReviewItem, error) {
	id := strings.TrimSpace(reviewID)
	if id == "" {
		return domain.CodeReviewItem{}, errors.New("评审 ID 不能为空")
	}
	it, err := m.store.GetCodeReview(ctx, id)
	if err != nil {
		return domain.CodeReviewItem{}, err
	}
	if it == nil {
		return domain.CodeReviewItem{}, errors.New("评审记录不存在")
	}

	taskID = strings.TrimSpace(taskID)
	workitemSerial = strings.ToUpper(strings.TrimSpace(workitemSerial))
	if taskID == "" && workitemSerial == "" {
		it.LinkedTaskID = ""
		it.LinkedWorkitemSerial = ""
		it.LinkedWorkitemTitle = ""
		it.LinkedWorkitemURL = ""
		it.LinkedWorkitemSummary = ""
		it.UpdatedAt = time.Now().UTC()
		if err := m.store.UpsertCodeReview(ctx, *it); err != nil {
			return domain.CodeReviewItem{}, err
		}
		m.emitChanged(it.ID)
		return *it, nil
	}

	it.LinkedTaskID = taskID
	it.LinkedWorkitemSerial = workitemSerial
	it.LinkedWorkitemTitle = ""
	it.LinkedWorkitemURL = ""
	it.LinkedWorkitemSummary = ""

	cfg, _ := m.store.LoadSettings(ctx)
	orgID := fallbackStr(strings.TrimSpace(it.OrgID), strings.TrimSpace(cfg.YunxiaoOrgID))
	mr := CodeupMR{
		OrgID:        orgID,
		RepoID:       it.RepoID,
		RepoName:     it.RepoName,
		LocalID:      it.LocalID,
		Title:        it.Title,
		Description:  it.Description,
		SourceBranch: it.SourceBranch,
	}
	_ = m.resolveLinkedTaskContext(ctx, cfg, orgID, it, mr)
	it.UpdatedAt = time.Now().UTC()
	if err := m.store.UpsertCodeReview(ctx, *it); err != nil {
		return domain.CodeReviewItem{}, err
	}
	m.emitChanged(it.ID)
	return *it, nil
}

// GenerateChangeBrief generates or refreshes ONLY the ChangeBrief and linked task/workitem context
// for any MR (including historical passed/commented/closed MRs) without changing its review status,
// verdict, findings, summary, or round counter.
func (m *Manager) GenerateChangeBrief(ctx context.Context, reviewID string) (domain.CodeReviewItem, error) {
	id := strings.TrimSpace(reviewID)
	if id == "" {
		return domain.CodeReviewItem{}, errors.New("评审 ID 不能为空")
	}
	it, err := m.store.GetCodeReview(ctx, id)
	if err != nil {
		return domain.CodeReviewItem{}, err
	}
	if it == nil {
		return domain.CodeReviewItem{}, errors.New("评审记录不存在")
	}
	if it.Status == domain.CRStatusQueued || it.Status == domain.CRStatusReviewing {
		return *it, errors.New("该 MR 正在评审中，评审完成后会自动生成改动解读")
	}
	if m.runAIFn == nil {
		return *it, errors.New("AI 引擎尚未就绪")
	}

	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return *it, err
	}
	crCfg := cfg.EffectiveCodeReviewConfig()
	orgID := fallbackStr(strings.TrimSpace(it.OrgID), strings.TrimSpace(cfg.YunxiaoOrgID))
	if orgID == "" && m.codeup != nil {
		if ident, iErr := m.codeup.ResolveIdentity(ctx, cfg); iErr == nil {
			orgID = ident.OrgID
		}
	}

	mr := CodeupMR{
		OrgID:        orgID,
		RepoID:       it.RepoID,
		RepoName:     it.RepoName,
		RepoPath:     it.RepoPath,
		LocalID:      it.LocalID,
		Title:        it.Title,
		Description:  it.Description,
		WebURL:       it.URL,
		State:        it.MRState,
		AuthorID:     it.AuthorID,
		AuthorName:   it.AuthorName,
		SourceBranch: it.SourceBranch,
		TargetBranch: it.TargetBranch,
	}
	linkedInfo := m.resolveLinkedTaskContext(ctx, cfg, orgID, it, mr)

	// Obtain best available diff: prefer fresh CompareDiff from Codeup (for complete coverage),
	// falling back cleanly to cached DiffPreview if the MR branch was cleaned up or offline.
	diffText := strings.TrimSpace(it.DiffPreview)
	fileStats := append([]domain.CodeReviewDiffFileStat(nil), it.Files...)
	totalAdd, totalDel := it.AddedLines, it.DeletedLines
	repoRef := fallbackStr(it.RepoID, it.RepoPath)
	if m.codeup != nil && orgID != "" && repoRef != "" && it.LocalID != "" {
		fromSHA := strings.TrimSpace(it.BaseCommitSHA)
		toSHA := strings.TrimSpace(it.HeadCommitSHA)
		if fromSHA == "" || toSHA == "" {
			if pss, pErr := m.codeup.ListPatchSets(ctx, cfg, orgID, repoRef, it.LocalID); pErr == nil && len(pss) > 0 {
				fromPS, toPS := resolveLatestPatchSetPair(pss)
				if fromSHA == "" {
					fromSHA = fromPS.CommitID
				}
				if toSHA == "" {
					toSHA = toPS.CommitID
				}
			}
		}
		if fromSHA != "" && toSHA != "" {
			if diffFiles, dErr := m.codeup.CompareDiff(ctx, cfg, orgID, repoRef, fromSHA, toSHA); dErr == nil && len(diffFiles) > 0 {
				ann := AnnotateUnifiedDiff(diffFiles, 48000, 0)
				if strings.TrimSpace(ann.AnnotatedText) != "" {
					diffText = ann.AnnotatedText
				}
				if len(ann.FileStats) > 0 {
					fileStats = ann.FileStats
					totalAdd = ann.TotalAdded
					totalDel = ann.TotalDeleted
				}
			}
		}
	}

	var stations []domain.StationProbe
	if m.stationsFn != nil {
		stations = m.stationsFn()
	}
	prefStation := strings.TrimSpace(crCfg.Station)
	strictEngine := prefStation != "" && !strings.EqualFold(prefStation, "auto")
	if !strictEngine {
		prefStation = ""
	}

	sysPrompt, userPrompt := BuildChangeBriefPrompt(ReviewPromptInput{
		MR:                 mr,
		AnnotatedDiff:      diffText,
		FileStats:          fileStats,
		TotalAdded:         totalAdd,
		TotalDeleted:       totalDel,
		LinkedWorkitemInfo: linkedInfo,
	})

	aiCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	raw, _, aiErr := m.runAIFn(aiCtx, cfg, stations, sources.HelperAIOptions{
		PreferredEngine:  prefStation,
		SubAgent:         strings.TrimSpace(crCfg.SubAgent),
		StrictEngine:     strictEngine,
		Model:            strings.TrimSpace(crCfg.Model),
		SystemPrompt:     sysPrompt,
		UserPrompt:       userPrompt,
		Temperature:      0,
		Timeout:          120 * time.Second,
		BackgroundBudget: false,
		Effort:           strings.TrimSpace(crCfg.Effort),
		ExecMode:         agents.HeadlessModeEphemeral,
	})
	if aiErr != nil {
		return *it, fmt.Errorf("生成改动解读失败：%w", aiErr)
	}
	brief := ParseChangeBriefOutput(raw)
	if brief == "" {
		return *it, errors.New("AI 返回了空的改动解读，请重试")
	}

	// Re-read latest item before saving so concurrent status/comment edits are never clobbered.
	latest, lErr := m.store.GetCodeReview(ctx, id)
	if lErr == nil && latest != nil {
		latest.ChangeBrief = brief
		if it.LinkedTaskID != "" {
			latest.LinkedTaskID = it.LinkedTaskID
		}
		if it.LinkedWorkitemSerial != "" {
			latest.LinkedWorkitemSerial = it.LinkedWorkitemSerial
		}
		if it.LinkedWorkitemTitle != "" {
			latest.LinkedWorkitemTitle = it.LinkedWorkitemTitle
		}
		if it.LinkedWorkitemURL != "" {
			latest.LinkedWorkitemURL = it.LinkedWorkitemURL
		}
		if it.LinkedWorkitemSummary != "" {
			latest.LinkedWorkitemSummary = it.LinkedWorkitemSummary
		}
		if len(latest.History) > 0 && strings.TrimSpace(latest.History[len(latest.History)-1].ChangeBrief) == "" {
			latest.History[len(latest.History)-1].ChangeBrief = brief
		}
		latest.UpdatedAt = time.Now().UTC()
		if err := m.store.UpsertCodeReview(ctx, *latest); err != nil {
			return *latest, err
		}
		m.emitChanged(latest.ID)
		return *latest, nil
	}
	it.ChangeBrief = brief
	it.UpdatedAt = time.Now().UTC()
	if err := m.store.UpsertCodeReview(ctx, *it); err != nil {
		return *it, err
	}
	m.emitChanged(it.ID)
	return *it, nil
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
