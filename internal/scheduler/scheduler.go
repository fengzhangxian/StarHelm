package scheduler

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

// Notifier abstracts OS desktop notifications so scheduler stays cleanly testable.
type Notifier interface {
	Notify(title, body string, silent bool)
	UpdateTray(running, needsMe, review int)
	PlaySound(preset string, volume int)
}

// Scheduler coordinates the complete 9+1 task lifecycle, 4-slot FIFO concurrency queue,
// checkpoints, 10-min stall detection, 30-min auto-pause, attachments, review/writeback, and restart recovery.
type Scheduler struct {
	store     *store.Store
	prober    *probe.Prober
	syncer    *sources.Syncer
	registry  *agents.Registry
	workspace         *WorkspaceManager
	notifier          Notifier
	onChange          func(event string, payload any)
	inlineImageClient *http.Client // optional override for tests; defaults to inlineImageHTTPClient

	dispatchMu            sync.Mutex     // serializes Dispatch / Rework duplicate-check + queue insert
	promoteMu             sync.Mutex     // serializes PromoteQueue / WithdrawQueued to prevent double-launching a queued card
	promotePending        atomic.Bool    // coalesces concurrent PromoteQueue triggers so AbortTask never deadlocks on promoteMu
	writebackLocks        [64]sync.Mutex // FNV-32a striped per-task locks so slow remote writeback on Task A never stalls Task B
	remoteWBWG            sync.WaitGroup // tracks in-flight async UpdateRemoteTask goroutines for clean shutdown flush
	mediaLocks            [64]sync.Mutex // FNV-32a striped locks for media/blob download deduplication
	blobHydrateMu         sync.Mutex
	hydratedScreenSHA     map[string]string
	hydratedStepsSHA      map[string]string
	hydratedDiffs         map[string]*hydratedDiffsEntry
	diffsBlobLastUpload   map[string]time.Time
	blobFailUntil         map[string]time.Time
	screenEmitLocks       sync.Map    // taskID -> *sync.Mutex (serializes per-task screen delta & seq emission)
	splitRetryInFlight    sync.Map    // "parentID:childID" -> struct{} (prevents concurrent double-retry on Yunxiao)
	autoDraftCancels      sync.Map    // requestID -> *draftCancelEntry (explicit cancellation for AI automation draft generation)
	chatActive            sync.Map    // sessionID -> *chatRunState (active non-task AI chat turn)
	chatLockMu            sync.Mutex  // guards ref-counted per-session chat locks (race-free DeleteChatSession)
	chatLockEntries       map[string]*chatSessionLockEntry
	lastAutoRetentionSweepUnix atomic.Int64
	nextAutomationUnix         atomic.Int64
	automationsGen             atomic.Uint64
	automationsStoreGen        atomic.Uint64
	automationsDirty           atomic.Bool
	qrSearchMu                 sync.RWMutex
	qrSearchCache              *qrSearchCorpusCache
	syncInFlight          atomic.Bool
	yxCommentSyncInFlight atomic.Bool
	yxCommentLastRun      atomic.Int64
	dwsProbeInFlight      atomic.Bool
	dwsInstalling         atomic.Bool
	dtReconcileInFlight   atomic.Bool
	dtVoiceMu              sync.Mutex
	dtVoiceLoaded          bool
	dtVoiceSamples         []domain.DingTalkVoiceSample
	dtVoiceProfile         domain.DingTalkVoiceProfile
	dtVoiceExcluded        []string
	dtVoiceExcludedSet     map[string]bool
	dtVoiceSampleCh        chan domain.DingTalkVoiceSample
	dtVoiceEpoch           atomic.Uint64
	dtVoiceLearning        atomic.Bool
	dtVoiceLastAutoKick    time.Time
	dtVoiceSkipHistoryScan bool
	dtKnownSeedMu          sync.Mutex
	dtKnownSeedAt          time.Time
	initialSyncDone         atomic.Bool
	hasPendingTaskSchedules atomic.Bool
	nextScheduleUnix        atomic.Int64
	scheduleGen             atomic.Uint64
	taskSchedTickInFlight   atomic.Bool
	activeCount             atomic.Int32
	retentionDue            atomic.Int32
	snapCacheGen            atomic.Uint64
	dtContextHealOnce       sync.Once
	snapCacheMu             sync.Mutex
	snapCache               *snapshotCacheEntry
	dashCacheMu             sync.Mutex
	dashCache               *dashboardCacheEntry
	dwsBinCacheMu           sync.Mutex
	dwsBinCacheInput        string
	dwsBinCachePath         string
	dwsBinCacheAt           time.Time
	privilegeNoticeFn     func() *domain.DesktopPrivilegeNotice
	codeReviewStatsFn     func(context.Context) *domain.CodeReviewSummaryStats
	connectStatusFn       func(context.Context) *domain.ConnectStatus
	onWidgetRefreshHint       func(reason string)
	remoteAutomationTriggerFn func(ctx context.Context, targetHostID, ruleID, syncKey, reason string) error
	syncCoord             domain.SyncCoordinator
	taskLeases            map[string]*domain.SyncLeaseToken
	taskLeaseCancels      map[string]context.CancelFunc
	syncTaskRunLastPub    map[string]time.Time
	syncTaskRunLastSig    map[string]string
	screenBlobUploadMu       sync.Mutex
	screenBlobUploadInFlight map[string]bool
	screenBlobUploadPending  map[string]bool
	screenBlobLastPeriodic   map[string]time.Time
	soundAuditMu             sync.Mutex

	mu                  sync.Mutex
	sessions            map[string]agents.SessionHandle // taskID -> active session
	activeRunID         map[string]string               // taskID -> currently active runID (O(1) stale-event guard)
	abortedRuns         map[string]time.Time            // runID -> timestamp marked aborted/closed (pruned in watchdogTick)
	pendingResumePrompt    map[string]string    // taskID -> incremental message for resumed/reworked sessions
	pendingSubtaskPrompt   map[string]string    // taskID -> deferred dynamic subtask notice flushed after checkpoint reply
	suppressAutoDrainUntil map[string]time.Time // taskID -> temporary guard after manual CancelCurrentTurn so queue doesn't fire unexpectedly
	queueDrainInFlight     map[string]bool      // taskID -> prevents concurrent double-pop of QueuedMessages
	queueDrainFailCount    map[string]int       // taskID -> consecutive auto-drain failures (bounded backoff)
	queueDrainRetryAfter   map[string]time.Time // taskID -> earliest next background auto-drain retry time
	quitting            atomic.Bool
	quitKeepDetachable  atomic.Bool
	startupRecovered    atomic.Bool
	desktopReconciling   atomic.Bool
	desktopStartupReady  atomic.Bool
	desktopSweepInFlight atomic.Bool
	focusedTaskID        string
	visibleTaskIDs       []string
	remoteWatchedTasks   map[string]bool
	focusSkipSeq         map[string]uint64
	focusSkipHost        string
	desktopSweepEmptySeq  uint64
	desktopSweepEmptyHost string
	drainQueuedEmptySeq   uint64
	drainQueuedEmptyHost  string
	lastFocusFullSync    map[string]time.Time
	desktopSyncMu        map[string]*sync.Mutex
	lastAutoReopen       map[string]time.Time
	autoReopenAttempts   map[string]int
	lastT3OffFocusSweep  map[string]time.Time
	pendingReattachMeta  map[string]reattachRunMeta
	reattachRuns         map[string]reattachRunMeta
	reattachBackoffUntil map[string]time.Time
	reattachZeroStreak   map[string]int
	adoptedWatchCancels  map[string]adoptedWatchEntry
	lastCheckpointNotify map[string]checkpointNotifyRecord
	notifiedDueReminders map[string]time.Time
	lastDueReminderCheck time.Time
	startedAt            time.Time
	stations             []domain.StationProbe
	sourceStatus         []domain.SourceStatus
	syncInFlightByID     map[string]bool
	dingTalkJobs         []domain.DingTalkJobHealth
	yxCommentSeeded      map[string]bool
	yxCommentCursor      int
	stateVersion         atomic.Uint64
	lastStepTouch        map[string]time.Time
	lastScreenEmit       map[string]time.Time
	screenFlushTimers    map[string]*time.Timer
	pendingScreenEmit    map[string]pendingTermScreenEmit
	lastSentMainHash     map[string]string // taskID -> last emitted SSOT MainHash (enables <500B dockOnly IPC ticks)
	lastSentScreen       map[string]string // taskID -> last full emitted screen (enables ~200B line-delta IPC patches)
	lastSentLineCount    map[string]int    // taskID -> newline count in lastSentScreen (O(tail) keepLines calculation)
	lastSentSeq          map[string]uint64 // taskID -> monotonic per-task screen seq for lossless delta verification
	liveScreens          map[string]string // taskID -> latest live native terminal screen snapshot
	liveScreenRev        map[string]uint64 // taskID -> monotonic rev guarding against concurrent merge clobber
	livePickerScreens    map[string]string // taskID -> active transient TUI modal (/mcp, /model, /resume) preserved across Snapshot()
	livePTYs             map[string]agents.NativePTYHandle
	livePTYStation       map[string]domain.StationID
	livePTYFingerprint   map[string]string
	livePTYOrder         []string
	termBurstHotUntil    map[string]time.Time
	termBurstUntil       map[string]time.Time
	termBurstActive      map[string]bool
	termBurstGen         map[string]uint64
	termBurstSID         map[string]string
	termBurstWake        map[string]chan struct{}
	termSendMu           map[string]*sync.Mutex
	termSyncPending      map[string]bool
	termSyncDirty        map[string]bool
	termTouchInFlight    map[string]bool
	gitFilesScanAt       map[string]time.Time
	relTaskModeCache     sync.Map // taskID -> "none" | "deploy" | "rollback" (zero-DB fast path for EventTermScreen/EventStep)
	relLastMarkerSig     sync.Map // taskID -> last ingested checklist/marker signature
	relBackfilledTasks   sync.Map // taskID -> true once legacy deploy backfill has been attempted
	relDurMu             sync.Mutex
	dtWorker             *dingTalkWorker
	splitQueue           *splitJobManager
	bgCtx                context.Context
	lastSmartRec         *domain.SmartRecommendResult
	inspectDesktopFn     func(context.Context, domain.StationID, string, string) (agents.DesktopSessionInfo, error)
	closeDesktopFn       func(context.Context, domain.StationID, string, agents.OrcaRecoveryRequest) error
	sendDingTalkReplyFn  func(context.Context, domain.AppSettings, domain.DingTalkReplyRequest, func(string) error) (domain.DingTalkReplyResult, error)

	// Configurable thresholds (defaults per §§4.4–4.5, overridable in unit tests)
	StallThreshold         time.Duration
	NeedsMeTimeout         time.Duration
	taskLeaseRenewInterval time.Duration
}

type reattachRunMeta struct {
	fromReview    bool
	fromPaused    bool
	prevSummary   string
	hadNewOutput  bool
	recentInputAt time.Time
}

type checkpointNotifyRecord struct {
	sig string
	at  time.Time
}

type pendingTermScreenEmit struct {
	screen        string
	mainHash      string
	dockScreen    string
	summary       string
	dockOnlySafe  bool
	replaceScreen bool
}

type snapshotCacheEntry struct {
	stateVersion  uint64
	storeSeq      uint64
	cacheGen      uint64
	focusedTaskID string
	crSig         string
	liveScrSig    string
	hasRunning    bool
	builtAt       time.Time
	snap          domain.Snapshot
}

type dashboardCacheEntry struct {
	stateVersion uint64
	storeSeq     uint64
	cacheGen     uint64
	days         int
	localDate    string
	cachedAt     time.Time
	stats        domain.DashboardStats
}

func listTasksByStatusesFast(ctx context.Context, st *store.Store, statuses ...domain.TaskStatus) ([]domain.Task, error) {
	if q, ok := any(st).(interface {
		ListTasksByStatuses(context.Context, ...domain.TaskStatus) ([]domain.Task, error)
	}); ok {
		return q.ListTasksByStatuses(ctx, statuses...)
	}
	return st.ListTasksLight(ctx)
}

func listOpenTasksBySourceFast(ctx context.Context, st *store.Store, src domain.SourceKind) ([]domain.Task, error) {
	if q, ok := any(st).(interface {
		ListOpenTasksBySource(context.Context, domain.SourceKind) ([]domain.Task, error)
	}); ok {
		return q.ListOpenTasksBySource(ctx, src)
	}
	return st.ListTasksLight(ctx)
}

func listStaleTerminalTasksFast(ctx context.Context, st *store.Store, cutoff time.Time) ([]domain.Task, error) {
	if q, ok := any(st).(interface {
		ListStaleTerminalTasks(context.Context, time.Time) ([]domain.Task, error)
	}); ok {
		return q.ListStaleTerminalTasks(ctx, cutoff)
	}
	return st.ListTasksLight(ctx)
}

func listTasksForSnapshotFast(ctx context.Context, st *store.Store, focusedTaskID string) ([]domain.Task, error) {
	if q, ok := any(st).(interface {
		ListTasksForSnapshot(context.Context, string) ([]domain.Task, error)
	}); ok {
		return q.ListTasksForSnapshot(ctx, focusedTaskID)
	}
	return st.ListTasks(ctx)
}

func hasQueuedTasksFast(ctx context.Context, st *store.Store) (bool, bool, error) {
	if q, ok := any(st).(interface {
		HasQueuedTasks(context.Context) (bool, error)
	}); ok {
		has, err := q.HasQueuedTasks(ctx)
		return has, true, err
	}
	return true, false, nil
}

func codeReviewCountSig(st *domain.CodeReviewSummaryStats) string {
	if st == nil {
		return ""
	}
	return fmt.Sprintf("%v:%d:%d:%d:%d:%d:%d:%v:%s",
		st.Enabled, st.RunningCount, st.QueuedCount, st.PendingCount, st.PassedCount, st.IssuesCount, st.TotalCount, st.RateLimited, st.LastPollError)
}

func (s *Scheduler) liveScreenSigLocked() string {
	if len(s.liveScreens) == 0 && len(s.livePickerScreens) == 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(64)
	if len(s.liveScreens) > 0 {
		keys := make([]string, 0, len(s.liveScreens))
		for k := range s.liveScreens {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "s:%s:%d:%d;", k, len(s.liveScreens[k]), s.liveScreenRev[k])
		}
	}
	if len(s.livePickerScreens) > 0 {
		keys := make([]string, 0, len(s.livePickerScreens))
		for k := range s.livePickerScreens {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "p:%s:%d;", k, len(s.livePickerScreens[k]))
		}
	}
	return b.String()
}

func (s *Scheduler) cachedFindDWSBinary(preferred string) string {
	pref := strings.TrimSpace(preferred)
	now := time.Now()
	s.dwsBinCacheMu.Lock()
	if !s.dwsBinCacheAt.IsZero() && s.dwsBinCacheInput == pref && now.Sub(s.dwsBinCacheAt) < 5*time.Minute {
		p := s.dwsBinCachePath
		s.dwsBinCacheMu.Unlock()
		return p
	}
	s.dwsBinCacheMu.Unlock()

	found := sources.FindDWSBinary(pref)
	s.dwsBinCacheMu.Lock()
	s.dwsBinCacheInput = pref
	s.dwsBinCachePath = found
	s.dwsBinCacheAt = now
	s.dwsBinCacheMu.Unlock()
	return found
}

// InvalidateDWSBinaryCache clears the in-memory FindDWSBinary lookup cache.
func (s *Scheduler) InvalidateDWSBinaryCache() {
	if s == nil {
		return
	}
	s.dwsBinCacheMu.Lock()
	s.dwsBinCacheAt = time.Time{}
	s.dwsBinCachePath = ""
	s.dwsBinCacheInput = ""
	s.dwsBinCacheMu.Unlock()
}

func New(st *store.Store, pr *probe.Prober, sy *sources.Syncer, reg *agents.Registry, notifier Notifier, onChange func(string, any)) *Scheduler {
	s := &Scheduler{
		store:               st,
		prober:              pr,
		syncer:              sy,
		registry:            reg,
		workspace:           NewWorkspaceManager(st.RootDir(), st),
		notifier:            notifier,
		onChange:            onChange,
		sessions:            map[string]agents.SessionHandle{},
		activeRunID:         map[string]string{},
		abortedRuns:         map[string]time.Time{},
		pendingResumePrompt:    map[string]string{},
		pendingSubtaskPrompt:   map[string]string{},
		suppressAutoDrainUntil: map[string]time.Time{},
		queueDrainInFlight:     map[string]bool{},
		queueDrainFailCount:    map[string]int{},
		queueDrainRetryAfter:   map[string]time.Time{},
		lastFocusFullSync:    map[string]time.Time{},
		focusSkipSeq:         map[string]uint64{},
		desktopSyncMu:        map[string]*sync.Mutex{},
		lastAutoReopen:       map[string]time.Time{},
		autoReopenAttempts:   map[string]int{},
		lastT3OffFocusSweep:  map[string]time.Time{},
		pendingReattachMeta:  map[string]reattachRunMeta{},
		reattachRuns:         map[string]reattachRunMeta{},
		reattachBackoffUntil: map[string]time.Time{},
		reattachZeroStreak:   map[string]int{},
		lastCheckpointNotify: map[string]checkpointNotifyRecord{},
		notifiedDueReminders: map[string]time.Time{},
		startedAt:            time.Now(),
		syncInFlightByID:     map[string]bool{},
		yxCommentSeeded:      map[string]bool{},
		lastStepTouch:        map[string]time.Time{},
		lastScreenEmit:       map[string]time.Time{},
		screenFlushTimers:    map[string]*time.Timer{},
		pendingScreenEmit:    map[string]pendingTermScreenEmit{},
		lastSentMainHash:     map[string]string{},
		lastSentScreen:       map[string]string{},
		lastSentLineCount:    map[string]int{},
		lastSentSeq:          map[string]uint64{},
		liveScreens:          map[string]string{},
		liveScreenRev:        map[string]uint64{},
		livePickerScreens:    map[string]string{},
		livePTYs:             map[string]agents.NativePTYHandle{},
		livePTYStation:       map[string]domain.StationID{},
		livePTYFingerprint:   map[string]string{},
		termBurstHotUntil:    map[string]time.Time{},
		termBurstUntil:       map[string]time.Time{},
		termBurstActive:      map[string]bool{},
		termBurstGen:         map[string]uint64{},
		termBurstSID:         map[string]string{},
		termBurstWake:        map[string]chan struct{}{},
		termSendMu:           map[string]*sync.Mutex{},
		termSyncPending:      map[string]bool{},
		termSyncDirty:        map[string]bool{},
		termTouchInFlight:    map[string]bool{},
		gitFilesScanAt:       map[string]time.Time{},
		taskLeases:           map[string]*domain.SyncLeaseToken{},
		taskLeaseCancels:     map[string]context.CancelFunc{},
		syncTaskRunLastPub:   map[string]time.Time{},
		syncTaskRunLastSig:   map[string]string{},
		StallThreshold:       10 * time.Minute,
		NeedsMeTimeout:       30 * time.Minute,
	}
	s.hasPendingTaskSchedules.Store(true)
	s.automationsDirty.Store(true)
	s.dtWorker = newDingTalkWorker(s)
	s.splitQueue = newSplitJobManager(s)
	return s
}

func (s *Scheduler) Workspace() *WorkspaceManager { return s.workspace }

// RefreshRetentionDue recalculates the cached expired-workspace count immediately after cleanup.
func (s *Scheduler) RefreshRetentionDue(ctx context.Context) {
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	s.retentionDue.Store(int32(s.workspace.CountExpiredWorkspaces(ctx, cfg.RetentionDays)))
}

// ActiveCountFast returns the lock-free atomic count of active slot-occupying tasks (safe for Win32 main-thread OnBeforeExit).
func (s *Scheduler) ActiveCountFast() int { return int(s.activeCount.Load()) }

// Bootstrap probes local stations/sources, discovers repos if empty, recovers persisted sessions, and starts background monitors.
func (s *Scheduler) Bootstrap(ctx context.Context) error {
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return err
	}
	go s.pruneNoisySuggestedLinkedContexts(context.Background())
	if len(cfg.Repos) == 0 {
		var discovered []domain.RepoEntry
		if home, hErr := os.UserHomeDir(); hErr == nil && home != "" {
			discovered = probe.DiscoverRepos([]string{
				filepath.Join(home, "Projects"),
				filepath.Join(home, "workspace"),
				filepath.Join(home, "work"),
				filepath.Join(home, "code"),
			})
		}
		if len(discovered) > 0 {
			_, _ = s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
				if len(c.Repos) == 0 {
					c.Repos = discovered
				}
				return nil
			})
		}
	}

	s.RecoverOnStartup(ctx)
	s.seedFastDesktopStations(cfg)
	// Start desktop session recovery & DingTalk DWS auth detection IMMEDIATELY in parallel with CLI probing
	// so every Orca/T3 session is aligned and DWS auth is ready as fast as possible on startup!
	go s.ReconcileDesktopSessions(ctx)
	if s.dwsProbeInFlight.CompareAndSwap(false, true) {
		cfgCopy := cfg
		go func() {
			defer s.dwsProbeInFlight.Store(false)
			pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			sources.ProbeDWS(pCtx, cfgCopy)
			s.emit("state:changed", nil)
		}()
	}
	s.refreshProbes(ctx, true)
	// Safety net: if a custom station path was only discovered by RefreshProbes, re-trigger recovery for any still-reconnecting task.
	if s.hasPendingStartupReconnect(ctx) {
		go s.ReconcileDesktopSessions(ctx)
	}
	s.backfillTaskProvenance(ctx)
	s.AutoArchiveStaleHistory(ctx, time.Now())
	s.PromoteQueue(ctx)
	s.retentionDue.Store(int32(s.workspace.CountExpiredWorkspaces(ctx, cfg.RetentionDays)))
	s.refreshTrayBadge(ctx)
	return nil
}

func (s *Scheduler) hasPendingStartupReconnect(ctx context.Context) bool {
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return false
	}
	for _, t := range tasks {
		if s.isOwnedByOtherHost(t.OwnerHostID) {
			continue
		}
		if (t.StationID == domain.StationOrca || t.StationID == domain.StationT3Code) &&
			(t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe) &&
			t.Phase == "正在自动重连…" {
			s.mu.Lock()
			isLive := s.sessions[t.ID] != nil || s.activeRunID[t.ID] != ""
			s.mu.Unlock()
			if !isLive {
				return true
			}
		}
	}
	return false
}

// seedFastDesktopStations populates Orca / T3 Code station paths via <1ms LookPath/Stat before full RefreshProbes finishes,
// enabling startup session recovery to run immediately during the boot splash animation.
func (s *Scheduler) seedFastDesktopStations(cfg domain.AppSettings) {
	s.mu.Lock()
	alreadyPopulated := len(s.stations) > 0
	s.mu.Unlock()
	if alreadyPopulated {
		return
	}
	resolveFast := func(id domain.StationID) string {
		if ov, ok := cfg.StationOverrides[id]; ok && strings.TrimSpace(ov.CustomPath) != "" {
			return strings.TrimSpace(ov.CustomPath)
		}
		return agents.ResolveDesktopStationPath(id)
	}
	var seeded []domain.StationProbe
	if p := resolveFast(domain.StationOrca); p != "" {
		seeded = append(seeded, domain.StationProbe{
			ID: domain.StationOrca, Name: "Orca", Ready: true, SupportsDetach: true, EffectivePath: p,
		})
	}
	if p := resolveFast(domain.StationT3Code); p != "" {
		seeded = append(seeded, domain.StationProbe{
			ID: domain.StationT3Code, Name: "T3 Code", Ready: true, SupportsDetach: true, EffectivePath: p,
		})
	}
	if len(seeded) == 0 {
		return
	}
	s.mu.Lock()
	if len(s.stations) == 0 {
		s.stations = seeded
	}
	s.mu.Unlock()
}

// backfillTaskProvenance ensures previously synced DingTalk/Dida/Yunxiao tasks immediately show requester & channel metadata on launch.
func (s *Scheduler) backfillTaskProvenance(ctx context.Context) {
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	for _, t := range tasks {
		if t.Source == domain.SourceDingTalkDida && (t.SourceRequester == "" || t.SourceChannel == "") && t.Description != "" {
			parsed := sources.ParseDingTalkFromDida(t.SourceProject, t.Title, t.Description, t.Tags, nil)
			if parsed.Requester != "" || parsed.Channel != "" || parsed.CreatedAt != "" {
				_, _ = s.store.UpdateTaskQuiet(ctx, t.ID, func(cur *domain.Task) (bool, error) {
					changed := false
					if cur.SourceRequester == "" && parsed.Requester != "" {
						cur.SourceRequester = parsed.Requester
						changed = true
					}
					if cur.SourceChannel == "" && parsed.Channel != "" {
						cur.SourceChannel = parsed.Channel
						changed = true
					}
					if cur.SourceCreatedAt == "" && parsed.CreatedAt != "" {
						cur.SourceCreatedAt = parsed.CreatedAt
						changed = true
					}
					if cur.SourceCategory == "" && parsed.Category != "" {
						cur.SourceCategory = parsed.Category
						changed = true
					}
					if len(parsed.Fields) > len(cur.Fields) {
						cur.Fields = parsed.Fields
						changed = true
					}
					return changed, nil
				})
			}
		} else if t.SourceChannel == "" && t.SourceProject != "" && t.Source != domain.SourceLocal {
			_, _ = s.store.UpdateTaskQuiet(ctx, t.ID, func(cur *domain.Task) (bool, error) {
				if cur.SourceChannel == "" {
					cur.SourceChannel = cur.SourceProject
					return true, nil
				}
				return false, nil
			})
		}
	}
	// Also heal any pre-fix legacy DingTalk tasks whose `上下文` accidentally carried a sibling task's message or `@other` chatter.
	if cfg, cErr := s.store.LoadSettings(ctx); cErr == nil {
		s.dtContextHealOnce.Do(func() {
			if healedIdx := sources.HealDingTalkTasksContext(tasks, cfg.DingTalkSelfAliases); len(healedIdx) > 0 {
				for _, idx := range healedIdx {
					healed := tasks[idx]
					_, _ = s.store.UpdateTaskQuiet(ctx, healed.ID, func(cur *domain.Task) (bool, error) {
						cur.Fields = healed.Fields
						cur.Description = healed.Description
						cur.SourceMedia = healed.SourceMedia
						return true, nil
					})
				}
			}
		})
	}
}

// RefreshProbes runs live hot re-detection of all 4 agent stations, sources & T3 DingTalk health (§4.1 / J1-J2).
func (s *Scheduler) RefreshProbes(ctx context.Context) ([]domain.StationProbe, []domain.SourceStatus, []domain.DingTalkJobHealth) {
	return s.refreshProbes(ctx, false)
}

func (s *Scheduler) refreshProbes(ctx context.Context, fast bool) ([]domain.StationProbe, []domain.SourceStatus, []domain.DingTalkJobHealth) {
	cfg, _ := s.store.LoadSettings(ctx)
	rawStations := s.prober.ProbeAllStations(ctx, cfg, fast)
	if ctx.Err() != nil {
		s.mu.Lock()
		prevStations := append([]domain.StationProbe(nil), s.stations...)
		prevSrcs := append([]domain.SourceStatus(nil), s.sourceStatus...)
		prevJobs := append([]domain.DingTalkJobHealth(nil), s.dingTalkJobs...)
		s.mu.Unlock()
		return prevStations, prevSrcs, prevJobs
	}
	stations := s.prober.ApplyCachedUpdates(rawStations)
	srcs, jobs := s.prober.ProbeSources(ctx, cfg)
	_ = sources.ProbeDWS(ctx, cfg)

	s.mu.Lock()
	prevByID := make(map[domain.StationID]domain.StationProbe, len(s.stations))
	for _, ps := range s.stations {
		prevByID[ps.ID] = ps
	}
	// Never flip a previously-healthy built-in station offline purely because of a transient CLI version timeout
	// while its executable is still present on disk (prevents false "工位 orca 当前不可用" storms under load).
	for i := range stations {
		st := stations[i]
		if st.Ready || domain.IsCustomStationID(st.ID) {
			continue
		}
		if prev, ok := prevByID[st.ID]; ok && prev.Ready && prev.EffectivePath != "" && strings.Contains(st.Reason, "超时") {
			if _, statErr := os.Stat(prev.EffectivePath); statErr == nil {
				st.Ready = true
				st.EffectivePath = prev.EffectivePath
				if st.Version == "" {
					st.Version = prev.Version
				}
				st.Reason = ""
				st.FixHint = ""
				stations[i] = st
			}
		}
	}
	s.stations = stations
	s.sourceStatus = srcs
	s.dingTalkJobs = jobs
	s.mu.Unlock()

	s.emit("state:changed", nil)
	return stations, srcs, jobs
}

// markStationReady self-heals a cached station probe back to Ready=true once its CLI just responded cleanly.
func (s *Scheduler) markStationReady(id domain.StationID, effectivePath string) {
	effectivePath = strings.TrimSpace(effectivePath)
	changed := false
	s.mu.Lock()
	for i := range s.stations {
		if s.stations[i].ID == id {
			if !s.stations[i].Ready || (effectivePath != "" && s.stations[i].EffectivePath == "") {
				s.stations[i].Ready = true
				if effectivePath != "" {
					s.stations[i].EffectivePath = effectivePath
				}
				s.stations[i].Reason = ""
				s.stations[i].FixHint = ""
				changed = true
			}
			break
		}
	}
	s.mu.Unlock()
	if changed {
		s.emit("state:changed", nil)
	}
}

// reprobeStationOnDemand refreshes a single station probe before failing a dispatch/reattach with "当前不可用".
func (s *Scheduler) reprobeStationOnDemand(ctx context.Context, id domain.StationID, cfg domain.AppSettings) (domain.StationProbe, bool) {
	if s.prober == nil {
		return s.stationProbe(id)
	}
	pCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	fresh, ok := s.prober.ProbeSingleStation(pCtx, cfg, id)
	if !ok {
		return s.stationProbe(id)
	}
	if fresh.Ready {
		updated := false
		s.mu.Lock()
		for i := range s.stations {
			if s.stations[i].ID == id {
				s.stations[i] = fresh
				updated = true
				break
			}
		}
		if !updated {
			s.stations = append(s.stations, fresh)
		}
		s.mu.Unlock()
		s.emit("state:changed", nil)
		return fresh, true
	}
	return fresh, true
}

// RefreshCustomStationsFast immediately syncs Cloud AI, custom station probes, and built-in dock/mode visibility
// from current settings in <1ms without re-running slow CLI version probes.
func (s *Scheduler) RefreshCustomStationsFast(ctx context.Context) {
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	feats := cfg.EffectiveFeatures()
	customs := probe.BuildCustomStationProbes(cfg.CustomAgents, cfg.StationOverrides, cfg.MCPServers)
	s.mu.Lock()
	var builtIns []domain.StationProbe
	if feats.CLIStations {
		for _, st := range s.stations {
			if st.ID == domain.StationCloudAI || domain.IsCustomStationID(st.ID) {
				continue
			}
			if ov, ok := cfg.StationOverrides[st.ID]; ok {
				st.ShowInDock = !ov.HiddenInDock
				if strings.TrimSpace(ov.LaunchMode) != "" {
					st.LaunchMode = strings.ToLower(strings.TrimSpace(ov.LaunchMode))
				}
			} else {
				st.ShowInDock = true
			}
			builtIns = append(builtIns, st)
		}
	}
	var next []domain.StationProbe
	if feats.CloudAIStation && !feats.CLIStations {
		next = append(next, probe.BuildCloudAIStationProbe(cfg))
	}
	next = append(next, builtIns...)
	if feats.CloudAIStation && feats.CLIStations {
		next = append(next, probe.BuildCloudAIStationProbe(cfg))
	}
	next = append(next, customs...)
	s.stations = next
	s.mu.Unlock()
	s.emit("state:changed", nil)
}

// CheckStationUpdates checks latest upstream versions for all agent stations and updates cached probe metadata.
func (s *Scheduler) CheckStationUpdates(ctx context.Context, force bool) []domain.StationProbe {
	s.mu.Lock()
	cur := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()
	if len(cur) == 0 {
		cfg, _ := s.store.LoadSettings(ctx)
		cur = s.prober.ProbeAllStations(ctx, cfg, false)
	}
	updated := s.prober.CheckStationUpdates(ctx, cur, force)
	updByID := make(map[domain.StationID]domain.StationProbe, len(updated))
	for _, st := range updated {
		updByID[st.ID] = st
	}
	s.mu.Lock()
	if len(s.stations) == 0 {
		s.stations = updated
	} else {
		// Merge only upstream version/install-capability fields into the live station slice so a concurrent
		// RefreshProbes result (fresh Ready/EffectivePath/Version/AvailableModels) is never clobbered.
		merged := make([]domain.StationProbe, len(s.stations))
		for i, live := range s.stations {
			if u, ok := updByID[live.ID]; ok {
				live.UpdateChecked = u.UpdateChecked
				live.LatestVersion = u.LatestVersion
				live.HasUpdate = live.Ready && u.HasUpdate && live.Version == u.Version
				live.DownloadURL = u.DownloadURL
				live.CanAutoInstall = u.CanAutoInstall
				live.CanAutoUpdate = u.CanAutoUpdate
			}
			merged[i] = live
		}
		s.stations = merged
	}
	result := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()
	s.emit("state:changed", nil)
	return result
}

// InstallOrUpdateStation installs or updates a specific agent station and refreshes local probes if completed in-place.
func (s *Scheduler) InstallOrUpdateStation(ctx context.Context, stationID domain.StationID, mode string) (probe.StationActionResult, error) {
	s.mu.Lock()
	var target domain.StationProbe
	found := false
	for _, st := range s.stations {
		if st.ID == stationID {
			target = st
			found = true
			break
		}
	}
	s.mu.Unlock()
	if !found {
		target = domain.StationProbe{ID: stationID}
	}
	res, err := s.prober.InstallOrUpdateStation(ctx, target, mode)
	if err != nil {
		return res, err
	}
	if res.NeedReprobe {
		rCtx, rCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer rCancel()
		s.RefreshProbes(rCtx)
		s.CheckStationUpdates(rCtx, true)
	}
	return res, nil
}

func mergeSourceStatusesByID(existing, updates []domain.SourceStatus) []domain.SourceStatus {
	out := make([]domain.SourceStatus, len(existing))
	copy(out, existing)
	indexByID := make(map[string]int, len(out))
	for i, st := range out {
		indexByID[st.ID] = i
	}
	for _, upd := range updates {
		if upd.ID == "" {
			continue
		}
		if idx, ok := indexByID[upd.ID]; ok {
			prev := out[idx]
			if prev.LastSuccessAt != nil && upd.LastSuccessAt != nil && prev.LastSuccessAt.After(*upd.LastSuccessAt) {
				continue
			}
			out[idx] = upd
		} else {
			indexByID[upd.ID] = len(out)
			out = append(out, upd)
		}
	}
	return out
}

func (s *Scheduler) detachedPostSyncContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	s.mu.Lock()
	baseCtx := s.bgCtx
	s.mu.Unlock()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	return context.WithTimeout(baseCtx, timeout)
}

// SyncSources triggers immediate synchronization across Dida365 & Yunxiao without blocking UI or overlapping runs (§4.2).
func (s *Scheduler) SyncSources(ctx context.Context) []domain.SourceStatus {
	if !s.syncInFlight.CompareAndSwap(false, true) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return append([]domain.SourceStatus(nil), s.sourceStatus...)
	}
	defer s.syncInFlight.Store(false)

	cfg, _ := s.store.LoadSettings(ctx)
	syncSt, newlyAdded := s.syncer.SyncAllWithNew(sources.WithForceDidaRefresh(ctx), cfg)
	merged := append([]domain.SourceStatus{}, syncSt...)
	var jobs []domain.DingTalkJobHealth
	var dt domain.SourceStatus
	if cfg.DingTalkMode == "" || cfg.DingTalkMode == "native_dws" {
		rt := s.dtWorker.Status(cfg)
		dt = domain.SourceStatus{
			ID:        "dingtalk_t3",
			Name:      "钉钉消息直收",
			Ready:     rt.Running && rt.LastError == "",
			ItemCount: rt.CreatedCount,
			Detail:    fmt.Sprintf("星舵直收 · %s（本次已判定 %d 条）", rt.ScheduleText, rt.HandledCount),
			Reason:    rt.LastError,
		}
		if !rt.Running && rt.LastError == "" {
			hasDws := sources.FindDWSBinary(cfg.DWSPath) != ""
			dt.Ready = hasDws
			if hasDws {
				dt.Detail = fmt.Sprintf("星舵直收就绪 · %s", rt.ScheduleText)
			} else if strings.TrimSpace(cfg.DWSPath) == "" {
				dt.Unconfigured = true
				dt.Detail = "未接入（可选，可在「设置 → 钉钉」按需安装）"
			}
		}
	} else if cfg.DingTalkMode == "mcp" {
		dt = domain.SourceStatus{ID: "dingtalk_t3", Name: "钉钉 MCP 直连", Endpoint: strings.TrimSpace(cfg.DingTalkMCPEndpoint)}
		if dt.Endpoint == "" {
			dt.Unconfigured = true
			dt.Detail = "未接入（可选，可在「设置 → 钉钉」填写 MCP 端点）"
		} else {
			dt.Ready = true
			dt.Detail = "钉钉 MCP 端点已配置"
		}
	} else {
		jobs, _ = probe.ReadT3DingTalkHealth(cfg.T3DBPath)
		dtName := "钉钉定时同步链路"
		if cfg.EffectiveFeatures().Dida365 {
			dtName = "钉钉→滴答同步链路"
		}
		dt = domain.SourceStatus{ID: "dingtalk_t3", Name: dtName}
		if len(jobs) > 0 {
			totalRuns := 0
			allOK := true
			for _, j := range jobs {
				totalRuns += j.RunCount
				if !j.Enabled || (j.LastRunStatus != "" && j.LastRunStatus != "succeeded") {
					allOK = false
				}
			}
			dt.Ready = allOK
			dt.ItemCount = len(jobs)
			dt.Detail = fmt.Sprintf("已复用 %d 条 T3 定时任务（累计 %d 次）", len(jobs), totalRuns)
			if !allOK {
				dt.Reason = "部分定时任务未启用或最近一次执行异常"
			}
		} else {
			dt.Reason = "未检测到 T3 Code 定时任务"
		}
	}
	merged = append(merged, dt)

	s.mu.Lock()
	s.sourceStatus = mergeSourceStatusesByID(s.sourceStatus, merged)
	s.dingTalkJobs = jobs
	result := append([]domain.SourceStatus(nil), s.sourceStatus...)
	s.mu.Unlock()

	wasInit := s.initialSyncDone.Swap(true)
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	if wasInit && len(newlyAdded) > 0 {
		played := false
		if hasFreshIncomingTask(newlyAdded, time.Now()) {
			played = s.playSoundForEvent(ctx, "incoming")
		} else {
			// Quiet historical catch-up (>2h old) so re-syncing old items never triggers phantom incoming sound.
			played = true
		}
		s.emit("tasks:incoming", domain.IncomingTasksPayload{
			Tasks:       newlyAdded,
			TimeoutSec:  cfg.IncomingToastSec,
			SoundPlayed: played,
		})
	}
	if ctx.Err() == nil {
		yxReady := false
		for _, st := range result {
			if st.ID == "yunxiao" && st.Ready {
				yxReady = true
				break
			}
		}
		if yxReady {
			go func() {
				postCtx, postCancel := s.detachedPostSyncContext(45 * time.Second)
				defer postCancel()
				s.checkYunxiaoComments(postCtx, true)
			}()
			go func() {
				postCtx, postCancel := s.detachedPostSyncContext(45 * time.Second)
				defer postCancel()
				s.RefreshTrackedSplitParents(postCtx, false)
			}()
		}
	}
	return result
}

// SyncSourcesBackground performs lease-guarded background synchronization on app startup so multiple
// hosts booting concurrently in the same Sync Space do not hammer Dida365 / Yunxiao / comment pollers.
// Explicit manual user syncs continue to use SyncSources (which bypasses worker leases).
func (s *Scheduler) SyncSourcesBackground(ctx context.Context) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	if cfg.EffectiveFeatures().Dida365 && sources.IsSourceConfigured(cfg, "dida365") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.SyncSourceByID(ctx, "dida365")
		}()
	}
	if cfg.EffectiveFeatures().YunxiaoSource && sources.IsSourceConfigured(cfg, "yunxiao") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.SyncSourceByID(ctx, "yunxiao")
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	// Refresh local DingTalk source status entry without acquiring external network leases.
	var jobs []domain.DingTalkJobHealth
	var dt domain.SourceStatus
	if cfg.DingTalkMode == "" || cfg.DingTalkMode == "native_dws" {
		rt := s.dtWorker.Status(cfg)
		dt = domain.SourceStatus{
			ID:        "dingtalk_t3",
			Name:      "钉钉消息直收",
			Ready:     rt.Running && rt.LastError == "",
			ItemCount: rt.CreatedCount,
			Detail:    fmt.Sprintf("星舵直收 · %s（本次已判定 %d 条）", rt.ScheduleText, rt.HandledCount),
			Reason:    rt.LastError,
		}
		if !rt.Running && rt.LastError == "" {
			hasDws := sources.FindDWSBinary(cfg.DWSPath) != ""
			dt.Ready = hasDws
			if hasDws {
				dt.Detail = fmt.Sprintf("星舵直收就绪 · %s", rt.ScheduleText)
			} else if strings.TrimSpace(cfg.DWSPath) == "" {
				dt.Unconfigured = true
				dt.Detail = "未接入（可选，可在「设置 → 钉钉」按需安装）"
			}
		}
	} else if cfg.DingTalkMode == "mcp" {
		dt = domain.SourceStatus{ID: "dingtalk_t3", Name: "钉钉 MCP 直连", Endpoint: strings.TrimSpace(cfg.DingTalkMCPEndpoint)}
		if dt.Endpoint == "" {
			dt.Unconfigured = true
			dt.Detail = "未接入（可选，可在「设置 → 钉钉」填写 MCP 端点）"
		} else {
			dt.Ready = true
			dt.Detail = "钉钉 MCP 端点已配置"
		}
	} else {
		jobs, _ = probe.ReadT3DingTalkHealth(cfg.T3DBPath)
		dtName := "钉钉定时同步链路"
		if cfg.EffectiveFeatures().Dida365 {
			dtName = "钉钉→滴答同步链路"
		}
		dt = domain.SourceStatus{ID: "dingtalk_t3", Name: dtName}
		if len(jobs) > 0 {
			totalRuns := 0
			allOK := true
			for _, j := range jobs {
				totalRuns += j.RunCount
				if !j.Enabled || (j.LastRunStatus != "" && j.LastRunStatus != "succeeded") {
					allOK = false
				}
			}
			dt.Ready = allOK
			dt.ItemCount = len(jobs)
			dt.Detail = fmt.Sprintf("已复用 %d 条 T3 定时任务（累计 %d 次）", len(jobs), totalRuns)
			if !allOK {
				dt.Reason = "部分定时任务未启用或最近一次执行异常"
			}
		} else {
			dt.Reason = "未检测到 T3 Code 定时任务"
		}
	}
	s.mu.Lock()
	replaced := false
	for i := range s.sourceStatus {
		if s.sourceStatus[i].ID == "dingtalk_t3" {
			s.sourceStatus[i] = dt
			replaced = true
			break
		}
	}
	if !replaced {
		s.sourceStatus = append(s.sourceStatus, dt)
	}
	s.dingTalkJobs = jobs
	s.mu.Unlock()

	s.initialSyncDone.Store(true)
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	if ctx.Err() == nil && cfg.EffectiveFeatures().YunxiaoSource && sources.IsSourceConfigured(cfg, "yunxiao") {
		go s.CheckYunxiaoComments(ctx)
		go s.refreshTrackedSplitParentsBackground(ctx)
	}
}

// SyncSourceByID synchronizes one source ("dida365" or "yunxiao") on its own real-time/custom cadence without waiting for other sources.
func (s *Scheduler) SyncSourceByID(ctx context.Context, adapterID string) {
	if s.syncInFlight.Load() {
		return
	}
	s.mu.Lock()
	if s.syncInFlightByID[adapterID] {
		s.mu.Unlock()
		return
	}
	s.syncInFlightByID[adapterID] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.syncInFlightByID, adapterID)
		s.mu.Unlock()
	}()

	switch adapterID {
	case "dida365":
		if !s.tryAcquireSyncLease(ctx, "worker:dida365_poll", 2*time.Minute) {
			return
		}
	case "yunxiao":
		if !s.tryAcquireSyncLease(ctx, "worker:yunxiao_poll", 5*time.Minute) {
			return
		}
	}

	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	st, newlyAdded, mutatedCount, ok := s.syncer.SyncByIDWithChanges(ctx, cfg, adapterID)
	if !ok {
		return
	}
	s.mu.Lock()
	replaced := false
	statusChanged := false
	for i := range s.sourceStatus {
		if s.sourceStatus[i].ID == adapterID {
			prev := s.sourceStatus[i]
			if prev.LastSuccessAt != nil && st.LastSuccessAt != nil && prev.LastSuccessAt.After(*st.LastSuccessAt) {
				replaced = true
				break
			}
			if prev.Ready != st.Ready || prev.LastError != st.LastError || prev.ItemCount != st.ItemCount || prev.Reason != st.Reason || prev.Detail != st.Detail || prev.Name != st.Name {
				statusChanged = true
			}
			s.sourceStatus[i] = st
			replaced = true
			break
		}
	}
	if !replaced {
		s.sourceStatus = append(s.sourceStatus, st)
		statusChanged = true
	}
	s.mu.Unlock()

	wasInit := s.initialSyncDone.Load()
	if !wasInit || len(newlyAdded) > 0 || mutatedCount > 0 || statusChanged {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	if wasInit && len(newlyAdded) > 0 {
		played := false
		if hasFreshIncomingTask(newlyAdded, time.Now()) {
			played = s.playSoundForEvent(ctx, "incoming")
		} else {
			// Quiet historical catch-up (>2h old) so re-syncing old items never triggers phantom incoming sound.
			played = true
		}
		s.emit("tasks:incoming", domain.IncomingTasksPayload{
			Tasks:       newlyAdded,
			TimeoutSec:  cfg.IncomingToastSec,
			SoundPlayed: played,
		})
	}
	if adapterID == "yunxiao" && st.Ready && ctx.Err() == nil {
		if time.Since(time.Unix(s.yxCommentLastRun.Load(), 0)) >= 45*time.Second {
			go s.CheckYunxiaoComments(ctx)
		}
		go s.refreshTrackedSplitParentsBackground(ctx)
	}
}

// CheckYunxiaoComments polls remote comments for open Yunxiao tasks, updates local SQLite in place,
// pushes live UI updates, and notifies the user with desktop toast + sound when others add or edit comments.
func (s *Scheduler) CheckYunxiaoComments(ctx context.Context) {
	s.checkYunxiaoComments(ctx, false)
}

func (s *Scheduler) checkYunxiaoComments(ctx context.Context, bypassLease bool) {
	if ctx.Err() != nil {
		return
	}
	if !s.yxCommentSyncInFlight.CompareAndSwap(false, true) {
		return
	}
	defer s.yxCommentSyncInFlight.Store(false)

	cfg, err := s.store.LoadSettings(ctx)
	if err != nil || !sources.IsSourceConfigured(cfg, "yunxiao") {
		return
	}
	if !bypassLease && !s.tryAcquireSyncLease(ctx, "worker:yunxiao_comments", 2*time.Minute) {
		return
	}
	s.yxCommentLastRun.Store(time.Now().Unix())
	tasks, err := listOpenTasksBySourceFast(ctx, s.store, domain.SourceYunxiao)
	if err != nil {
		return
	}
	var eligible []domain.Task
	eligibleSet := make(map[string]struct{}, len(tasks))
	for _, t := range tasks {
		if t.Source != domain.SourceYunxiao || t.ExternalID == "" || t.SourceOrgID == "" {
			continue
		}
		if t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled || t.Status == domain.StatusDone {
			continue
		}
		eligible = append(eligible, t)
		eligibleSet[t.ID] = struct{}{}
	}
	s.mu.Lock()
	for id := range s.yxCommentSeeded {
		if _, ok := eligibleSet[id]; !ok {
			delete(s.yxCommentSeeded, id)
		}
	}
	s.mu.Unlock()
	if len(eligible) == 0 {
		s.refreshLinkedYunxiaoComments(ctx, cfg)
		return
	}

	// Round-robin through all open Yunxiao tasks (up to 15 per tick) so large queues never starve.
	const batchLimit = 15
	var targets []domain.Task
	if len(eligible) <= batchLimit {
		targets = eligible
	} else {
		s.mu.Lock()
		start := s.yxCommentCursor % len(eligible)
		s.yxCommentCursor = (start + batchLimit) % len(eligible)
		s.mu.Unlock()
		targets = make([]domain.Task, 0, batchLimit)
		for i := 0; i < batchLimit; i++ {
			targets = append(targets, eligible[(start+i)%len(eligible)])
		}
	}

	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for _, task := range targets {
		wg.Add(1)
		sem <- struct{}{}
		go func(t domain.Task) {
			defer wg.Done()
			defer func() { <-sem }()

			cCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
			remote, err := s.syncer.FetchRemoteComments(cCtx, cfg, t)
			cancel()
			if err != nil || remote == nil {
				return
			}

			s.mu.Lock()
			wasSeeded := s.yxCommentSeeded[t.ID]
			s.yxCommentSeeded[t.ID] = true
			s.mu.Unlock()

			// Fast read-only pre-diff before opening a SQLite write transaction.
			var prevRemotePre []domain.TaskComment
			for _, c := range t.Comments {
				if c.Source != "dingtalk_reply" && !strings.HasPrefix(c.ID, "local_") && !strings.HasPrefix(c.ID, "dt_reply_") {
					prevRemotePre = append(prevRemotePre, c)
				}
			}
			if !wasSeeded && len(prevRemotePre) == 0 {
				if len(remote) == 0 {
					return
				}
			} else if preChanged, _, _, _ := sources.DiffRemoteComments(prevRemotePre, remote); !preChanged {
				return
			}

			var (
				didChange   bool
				seededNow   bool
				author      string
				kind        string
				snippet     string
				finalMerged []domain.TaskComment
			)
			_, _ = s.store.UpdateTaskQuiet(ctx, t.ID, func(cur *domain.Task) (bool, error) {
				var preservedLocal []domain.TaskComment
				var prevRemote []domain.TaskComment
				for _, c := range cur.Comments {
					if c.Source == "dingtalk_reply" || strings.HasPrefix(c.ID, "local_") || strings.HasPrefix(c.ID, "dt_reply_") {
						preservedLocal = append(preservedLocal, c)
					} else {
						prevRemote = append(prevRemote, c)
					}
				}
				mergedComments := func(rem []domain.TaskComment) []domain.TaskComment {
					if len(preservedLocal) == 0 {
						return rem
					}
					out := make([]domain.TaskComment, 0, len(preservedLocal)+len(rem))
					out = append(out, preservedLocal...)
					out = append(out, rem...)
					return out
				}
				// First check on a task with no persisted remote comments yet: silently seed baseline without bumping UpdatedAt or notification storm.
				if !wasSeeded && len(prevRemote) == 0 {
					if len(remote) == 0 {
						return false, nil
					}
					finalMerged = mergedComments(remote)
					cur.Comments = finalMerged
					seededNow = true
					return true, nil
				}
				changed, a, k, sn := sources.DiffRemoteComments(prevRemote, remote)
				if !changed {
					return false, nil
				}
				didChange = true
				author, kind, snippet = a, k, sn
				finalMerged = mergedComments(remote)
				cur.Comments = finalMerged
				if author != "" && (cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusPaused || cur.Status == domain.StatusReview || cur.Status == domain.StatusQueued) {
					cur.SourceChanged = true
					cur.SourceUpdateMsg = fmt.Sprintf("云效有新评论（%s）：%s", author, clipLinkedSnippet(snippet, 90))
					sources.AppendSourceNoticeEvent(cur, "yunxiao_comment", cur.SourceStatus, author, cur.SourceUpdateMsg, false)
				}
				cur.UpdatedAt = time.Now().UTC()
				return true, nil
			})
			if seededNow {
				s.emit("task:comment_updated", domain.CommentUpdatedPayload{
					TaskID:    t.ID,
					TaskTitle: t.Title,
					SourceKey: t.SourceLabel,
					Comments:  finalMerged,
				})
				return
			}
			if !didChange {
				return
			}
			s.emit("task:comment_updated", domain.CommentUpdatedPayload{
				TaskID:    t.ID,
				TaskTitle: t.Title,
				SourceKey: t.SourceLabel,
				Author:    author,
				Kind:      kind,
				Snippet:   snippet,
				Comments:  finalMerged,
			})
			if author != "" {
				verb := "发表了新评论"
				notifTitle := "星舵 · 云效新评论"
				if kind == "edited" {
					verb = "更新了评论"
					notifTitle = "星舵 · 云效评论已更新"
				}
				body := fmt.Sprintf("%s 在「%s」%s：%s", author, t.Title, verb, snippet)
				// Use gentle comment chime instead of incoming "duang" so colleague comments never trigger phantom new-task duang!
				s.notifyWithSound(ctx, notifTitle, body, "comment")
			}
		}(task)
	}
	wg.Wait()
	s.refreshLinkedYunxiaoComments(ctx, cfg)
}

// CreateTask creates a new task locally, and optionally pushes it immediately to Dida365 or Yunxiao (two-way sync).
func (s *Scheduler) CreateTask(ctx context.Context, targetSource, title, desc, due, projectID string, priority int, isCode bool) (*domain.Task, error) {
	return s.CreateTaskWithSyncKey(ctx, targetSource, title, desc, due, projectID, priority, isCode, "")
}

// CreateTaskWithSyncKey creates a new task with an optional caller-supplied SyncKey for cross-host failover idempotency.
// When syncKey already maps to an existing local/synced task, the existing task is returned without creating a duplicate.
func (s *Scheduler) CreateTaskWithSyncKey(ctx context.Context, targetSource, title, desc, due, projectID string, priority int, isCode bool, syncKey string) (*domain.Task, error) {
	syncKey = strings.TrimSpace(syncKey)
	if syncKey != "" && s.store != nil {
		if existID, rErr := s.store.ResolveTaskIDBySyncKey(ctx, syncKey); rErr == nil && strings.TrimSpace(existID) != "" {
			if existTask, gErr := s.store.GetTask(ctx, existID); gErr == nil && existTask != nil {
				return existTask, nil
			}
		}
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, errors.New("任务标题不能为空")
	}
	id := "loc_" + uuid.NewString()[:8]
	t := domain.Task{
		ID: id, SyncKey: syncKey, Source: domain.SourceLocal, ExternalID: id, SourceLabel: "本地临时任务",
		SourceProjectID: strings.TrimSpace(projectID),
		Title: title, Description: strings.TrimSpace(desc), DueAt: strings.TrimSpace(due),
		Priority: priority, IsCodeTask: isCode,
		Status: domain.StatusInbox, WritebackStatus: domain.WritebackNone,
	}
	if t.Description != "" {
		t.Fields = []domain.TaskField{{Key: "说明", Value: t.Description}}
	}
	cfg, _ := s.store.LoadSettings(ctx)
	if targetSource == "dida365" {
		if !cfg.EffectiveFeatures().Dida365 {
			targetSource = "local"
		}
	}
	if targetSource == "dida365" || targetSource == "yunxiao" {
		created, err := s.syncer.CreateRemoteTask(ctx, cfg, targetSource, t)
		if err != nil {
			return nil, err
		}
		t = created
		t.ID = "tsk_" + uuid.NewString()[:8]
		if syncKey != "" && strings.TrimSpace(t.SyncKey) == "" {
			t.SyncKey = syncKey
		}
	}
	if err := s.store.SaveTask(ctx, t); err != nil {
		return nil, err
	}
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return &t, nil
}

// UpdateTaskDetails updates title/description/due/priority locally and pushes to Dida365 or Yunxiao when two-way sync is enabled.
func (s *Scheduler) UpdateTaskDetails(ctx context.Context, taskID, title, desc, due string, priority int) (*domain.Task, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, errors.New("任务标题不能为空")
	}
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		cur.Title = title
		for i := range cur.Subtasks {
			if cur.Subtasks[i].IsHost || strings.TrimSpace(cur.Subtasks[i].TaskID) == cur.ID {
				cur.Subtasks[i].Title = title
			}
		}
		cur.Description = strings.TrimSpace(desc)
		prevStart := cur.StartAt
		prevDue := cur.DueAt
		cur.DueAt = strings.TrimSpace(due)
		if cur.Source == domain.SourceDida || cur.Source == domain.SourceDingTalkDida {
			cur.StartAt = sources.AlignDidaStartWithDue(prevStart, prevDue, cur.StartAt, cur.DueAt)
		}
		cur.Priority = priority
		if cur.Description != "" {
			hasDesc := false
			for i := range cur.Fields {
				if cur.Fields[i].Key == "描述" || cur.Fields[i].Key == "说明" {
					cur.Fields[i].Value = cur.Description
					hasDesc = true
					break
				}
			}
			if !hasDesc {
				cur.Fields = append(cur.Fields, domain.TaskField{Key: "描述", Value: cur.Description})
			}
		}
		return true, nil
	})
	if err != nil || updated == nil {
		return nil, errors.New("任务不存在")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	if wbErr := s.syncer.UpdateRemoteTask(ctx, cfg, *updated); wbErr != nil {
		s.emit("state:changed", nil)
		return updated, wbErr
	}
	s.emit("state:changed", nil)
	return updated, nil
}

// UpdateTaskMetaExtras applies optional tags and repoPath metadata onto a freshly created task (used by MCP create_task).
func (s *Scheduler) UpdateTaskMetaExtras(ctx context.Context, taskID string, tags []string, repoPath string) (*domain.Task, error) {
	return s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		changed := false
		if len(tags) > 0 {
			var clean []string
			for _, tg := range tags {
				if x := strings.TrimSpace(tg); x != "" {
					clean = append(clean, x)
				}
			}
			if len(clean) > 0 {
				cur.Tags = clean
				changed = true
			}
		}
		if repoPath != "" && cur.RepoPath == "" {
			cur.RepoPath = repoPath
			changed = true
		}
		return changed, nil
	})
}

func (s *Scheduler) taskScreenEmitMu(taskID string) *sync.Mutex {
	if v, ok := s.screenEmitLocks.Load(taskID); ok {
		return v.(*sync.Mutex)
	}
	mu := &sync.Mutex{}
	actual, _ := s.screenEmitLocks.LoadOrStore(taskID, mu)
	return actual.(*sync.Mutex)
}

// GetLiveOrStoredScreen returns the freshest live in-memory terminal screen if active, falling back to SQLite.
func (s *Scheduler) GetLiveOrStoredScreen(ctx context.Context, taskID string) string {
	scr, _ := s.GetLiveOrStoredScreenWithSeq(ctx, taskID)
	return scr
}

// GetLiveOrStoredScreenWithSeq returns the freshest terminal screen along with an aligned monotonic seq
// so subsequent line-delta IPC frames stay seamlessly synchronized with the client!
func (s *Scheduler) GetLiveOrStoredScreenWithSeq(ctx context.Context, taskID string) (string, uint64) {
	emitMu := s.taskScreenEmitMu(taskID)
	emitMu.Lock()
	defer emitMu.Unlock()

	s.mu.Lock()
	scr := s.livePickerScreens[taskID]
	if scr == "" {
		scr = s.liveScreens[taskID]
	}
	hasLiveMem := scr != ""
	s.mu.Unlock()
	if scr == "" && s.store != nil {
		if dbScr, err := s.store.GetTaskScreen(ctx, taskID); err == nil {
			scr = dbScr
		}
	}
	if !hasLiveMem {
		if hydrated, ok := s.HydrateTaskScreenFromBlob(ctx, taskID); ok && hydrated != "" {
			scr = hydrated
		}
	}
	s.mu.Lock()
	delete(s.lastSentMainHash, taskID)
	var seq uint64
	if scr != "" {
		seq = s.lastSentSeq[taskID] + 1
		s.lastSentSeq[taskID] = seq
		s.lastSentScreen[taskID] = scr
		s.lastSentLineCount[taskID] = strings.Count(scr, "\n")
	} else {
		s.resetSentScreenLocked(taskID)
	}
	s.mu.Unlock()
	return scr, seq
}

// GetLiveOrStoredScreenReadOnly returns the freshest terminal screen and current seq WITHOUT
// mutating Desktop WebView's delta/dock cursor (lastSentMainHash / lastSentSeq), so remote
// peer polling or mobile reads never disrupt local desktop streaming.
func (s *Scheduler) GetLiveOrStoredScreenReadOnly(ctx context.Context, taskID string) (string, uint64) {
	s.mu.Lock()
	scr := s.livePickerScreens[taskID]
	if scr == "" {
		scr = s.liveScreens[taskID]
	}
	hasLiveMem := scr != ""
	seq := s.lastSentSeq[taskID]
	// Never return a stale seq when live memory has moved ahead of lastSentScreen (e.g. pending
	// throttled EventTermScreen or idle burst update), otherwise getTaskScreen(sinceSeq) would
	// falsely report unchanged=true and freeze remote terminal updates!
	if scr != "" && seq > 0 && s.lastSentScreen[taskID] != scr {
		seq = 0
	}
	s.mu.Unlock()
	if scr == "" && s.store != nil {
		if dbScr, err := s.store.GetTaskScreen(ctx, taskID); err == nil {
			scr = dbScr
		}
		if scr != "" {
			s.mu.Lock()
			if seq > 0 && s.lastSentScreen[taskID] != scr {
				seq = 0
			}
			s.mu.Unlock()
		}
	}
	if !hasLiveMem {
		if hydrated, ok := s.HydrateTaskScreenFromBlob(ctx, taskID); ok && hydrated != "" {
			scr = hydrated
			seq = 0
		}
	}
	return scr, seq
}

// emitSerializedFullTermScreen emits a full task:screen frame with a strictly monotonic seq
// synchronized with s.lastSentSeq / s.lastSentScreen so local WebView and remote desktop peers
// never experience delta baseSeq mismatches or stale sinceSeq responses during idle/review bursts.
func (s *Scheduler) emitSerializedFullTermScreen(taskID, screen, summary string) {
	if taskID == "" || screen == "" {
		return
	}
	emitMu := s.taskScreenEmitMu(taskID)
	emitMu.Lock()
	s.mu.Lock()
	nextSeq := s.lastSentSeq[taskID] + 1
	s.lastSentSeq[taskID] = nextSeq
	s.lastSentScreen[taskID] = screen
	s.lastSentLineCount[taskID] = strings.Count(screen, "\n")
	delete(s.lastSentMainHash, taskID)
	s.mu.Unlock()
	s.emit("task:screen", map[string]any{
		"taskId":  taskID,
		"screen":  screen,
		"seq":     nextSeq,
		"summary": summary,
	})
	emitMu.Unlock()
}

func (s *Scheduler) resetSentScreenLocked(taskID string) {
	delete(s.lastSentMainHash, taskID)
	delete(s.lastSentScreen, taskID)
	delete(s.lastSentLineCount, taskID)
	delete(s.lastSentSeq, taskID)
	if tm := s.screenFlushTimers[taskID]; tm != nil {
		tm.Stop()
		delete(s.screenFlushTimers, taskID)
	}
	delete(s.pendingScreenEmit, taskID)
}

// resetSentScreenDiffLocked clears delta/dock diff trackers and pending flush timers for taskID
// while preserving s.lastSentSeq[taskID] so sequence numbers remain strictly monotonic across focus switches.
func (s *Scheduler) resetSentScreenDiffLocked(taskID string) {
	delete(s.lastSentMainHash, taskID)
	delete(s.lastSentScreen, taskID)
	delete(s.lastSentLineCount, taskID)
	if tm := s.screenFlushTimers[taskID]; tm != nil {
		tm.Stop()
		delete(s.screenFlushTimers, taskID)
	}
	delete(s.pendingScreenEmit, taskID)
}

func (s *Scheduler) clearAllSentScreensLocked() {
	clear(s.lastSentMainHash)
	clear(s.lastSentScreen)
	clear(s.lastSentLineCount)
	clear(s.lastSentSeq)
	for id, tm := range s.screenFlushTimers {
		if tm != nil {
			tm.Stop()
		}
		delete(s.screenFlushTimers, id)
	}
	clear(s.pendingScreenEmit)
}

// ClearSentScreenHashes resets the dockOnly & line-delta screen trackers so the next frame after
// window restore or client reconnect always sends a full authoritative terminal screen.
func (s *Scheduler) ClearSentScreenHashes() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.clearAllSentScreensLocked()
	s.mu.Unlock()
}

// flushPendingTermScreen delivers the latest throttled terminal screen frame once its cooldown expires,
// preventing burst-ending tokens/prompts from being dropped until an unrelated future poll tick.
func (s *Scheduler) flushPendingTermScreen(taskID string) {
	if s == nil || taskID == "" {
		return
	}
	emitMu := s.taskScreenEmitMu(taskID)
	emitMu.Lock()
	defer emitMu.Unlock()

	s.mu.Lock()
	delete(s.screenFlushTimers, taskID)
	pending, ok := s.pendingScreenEmit[taskID]
	delete(s.pendingScreenEmit, taskID)
	if !ok || pending.screen == "" {
		s.mu.Unlock()
		return
	}
	now := time.Now()
	s.lastScreenEmit[taskID] = now
	canDockOnly := pending.replaceScreen && pending.dockOnlySafe && pending.mainHash != "" && s.lastSentMainHash[taskID] == pending.mainHash
	if !canDockOnly && s.lastSentScreen[taskID] == pending.screen {
		s.mu.Unlock()
		return
	}
	var prevSentStr string
	var prevSentNL int
	var baseSeq uint64
	var nextSeq uint64
	if !canDockOnly {
		prevSentStr = s.lastSentScreen[taskID]
		prevSentNL = s.lastSentLineCount[taskID]
		baseSeq = s.lastSentSeq[taskID]
		nextSeq = baseSeq + 1
	}
	s.mu.Unlock()

	if canDockOnly {
		s.emit("task:screen", map[string]any{
			"taskId":     taskID,
			"dockOnly":   true,
			"mainHash":   pending.mainHash,
			"dockScreen": pending.dockScreen,
			"summary":    pending.summary,
		})
		return
	}
	var keepLines int
	var tailStr string
	var nextNL int
	var useDelta bool
	if baseSeq > 0 && prevSentStr != "" {
		keepLines, tailStr, nextNL, useDelta = computeScreenLineDelta(prevSentStr, prevSentNL, pending.screen)
	} else {
		nextNL = strings.Count(pending.screen, "\n")
	}
	s.mu.Lock()
	s.lastSentSeq[taskID] = nextSeq
	s.lastSentScreen[taskID] = pending.screen
	s.lastSentLineCount[taskID] = nextNL
	if pending.replaceScreen && pending.dockOnlySafe && pending.mainHash != "" {
		s.lastSentMainHash[taskID] = pending.mainHash
	} else {
		delete(s.lastSentMainHash, taskID)
	}
	s.mu.Unlock()

	if useDelta {
		payload := map[string]any{
			"taskId":    taskID,
			"delta":     true,
			"baseSeq":   baseSeq,
			"seq":       nextSeq,
			"keepLines": keepLines,
			"tail":      tailStr,
			"summary":   pending.summary,
		}
		if pending.mainHash != "" && pending.dockOnlySafe {
			payload["mainHash"] = pending.mainHash
		}
		s.emit("task:screen", payload)
		return
	}
	payload := map[string]any{
		"taskId":  taskID,
		"seq":     nextSeq,
		"screen":  pending.screen,
		"summary": pending.summary,
	}
	if pending.mainHash != "" && pending.dockOnlySafe {
		payload["mainHash"] = pending.mainHash
	}
	s.emit("task:screen", payload)
}

// computeScreenLineDelta compares two consecutive terminal screens using fast 4KB chunked equality
// and returns a UTF-8/UTF-16-safe line-boundary tail patch when the unchanged prefix is substantial
// (>=512 bytes) and the tail patch saves >50% bandwidth (typically >99% during live streaming).
func computeScreenLineDelta(prev string, prevNL int, next string) (keepLines int, tail string, nextNL int, ok bool) {
	if len(prev) < 512 || len(next) < 512 {
		return 0, "", strings.Count(next, "\n"), false
	}
	minLen := len(prev)
	if len(next) < minLen {
		minLen = len(next)
	}
	// Fast 4KB chunk scan (compiles to SIMD memeq in Go runtime)
	const chunk = 4096
	i := 0
	for i+chunk <= minLen && prev[i:i+chunk] == next[i:i+chunk] {
		i += chunk
	}
	for i < minLen && prev[i] == next[i] {
		i++
	}
	if i == len(prev) && i == len(next) {
		return 0, "", prevNL, false
	}
	// Back up to the '\n' right before the first differing byte so cut point is strictly a line boundary!
	var cutByte int
	if i == len(prev) && i < len(next) && next[i] == '\n' {
		// Pure newline-prefixed append right after prev!
		keepLines = prevNL + 1
		tail = next[i+1:]
		nextNL = prevNL + 1 + strings.Count(tail, "\n")
		if len(tail) < len(next)/2 {
			return keepLines, tail, nextNL, true
		}
		return 0, "", nextNL, false
	}
	lastNL := strings.LastIndexByte(prev[:i], '\n')
	if lastNL < 512 {
		return 0, "", strings.Count(next, "\n"), false
	}
	cutByte = lastNL + 1
	tail = next[cutByte:]
	prevTailNL := strings.Count(prev[cutByte:], "\n")
	keepLines = prevNL - prevTailNL
	if keepLines < 1 {
		return 0, "", strings.Count(next, "\n"), false
	}
	nextNL = keepLines + strings.Count(tail, "\n")
	if len(tail) >= len(next)/2 {
		return 0, "", nextNL, false
	}
	return keepLines, tail, nextNL, true
}

// EditTask applies comprehensive edits (title, description, notes, start/due dates, priority, tags, assignee, status, progress)
// locally and syncs them back to Dida365 or Yunxiao when two-way sync is enabled.
func (s *Scheduler) EditTask(ctx context.Context, req domain.TaskEditRequest) (*domain.Task, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, errors.New("任务标题不能为空")
	}
	cfgPre, _ := s.store.LoadSettings(ctx)
	yxMyUID, yxMyName := "", ""
	if s.syncer != nil {
		yxMyUID, yxMyName = s.syncer.CachedYunxiaoUser()
		if yxMyUID == "" && yxMyName == "" && req.ReclaimToSelf {
			uCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			yxMyUID, yxMyName = s.syncer.WarmYunxiaoUser(uCtx, cfgPre)
			cancel()
		}
		if req.ReclaimToSelf {
			if strings.TrimSpace(req.Assignee) == "" && yxMyName != "" {
				req.Assignee = yxMyName
			}
			if strings.TrimSpace(req.AssigneeID) == "" && yxMyUID != "" {
				req.AssigneeID = yxMyUID
			}
		}
	}
	var (
		preEditSnap   domain.Task
		statusChanged bool
		demotedSubs   []domain.BatchSubtask
	)
	updated, err := s.store.UpdateTask(ctx, req.TaskID, func(cur *domain.Task) (bool, error) {
		preEditSnap = *cur
		cur.Title = title
		for i := range cur.Subtasks {
			if cur.Subtasks[i].IsHost || strings.TrimSpace(cur.Subtasks[i].TaskID) == cur.ID {
				cur.Subtasks[i].Title = title
			}
		}
		if !req.PreserveOmittedBody || strings.TrimSpace(req.Description) != "" {
			cur.Description = strings.TrimSpace(req.Description)
		}
		if !req.PreserveOmittedBody || strings.TrimSpace(req.ExtraNotes) != "" {
			cur.ExtraNotes = strings.TrimSpace(req.ExtraNotes)
		}
		prevStart := cur.StartAt
		prevDue := cur.DueAt
		cur.StartAt = strings.TrimSpace(req.StartAt)
		cur.DueAt = strings.TrimSpace(req.Due)
		if cur.Source == domain.SourceDida || cur.Source == domain.SourceDingTalkDida {
			cur.StartAt = sources.AlignDidaStartWithDue(prevStart, prevDue, cur.StartAt, cur.DueAt)
		}
		cur.Priority = req.Priority
		if req.Tags != nil {
			var cleanTags []string
			for _, tg := range req.Tags {
				if x := strings.TrimSpace(tg); x != "" {
					cleanTags = append(cleanTags, x)
				}
			}
			cur.Tags = cleanTags
		}
		if req.HasProgress {
			if req.Progress < 0 {
				req.Progress = 0
			} else if req.Progress > 100 {
				req.Progress = 100
			}
			cur.Progress = req.Progress
		}
		if strings.TrimSpace(req.Assignee) != "" || strings.TrimSpace(req.AssigneeID) != "" || req.ReclaimToSelf {
			prevAsgName := strings.TrimSpace(cur.SourceAssignee)
			prevAsgID := strings.TrimSpace(cur.SourceAssigneeID)
			nextName := strings.TrimSpace(req.Assignee)
			nextID := strings.TrimSpace(req.AssigneeID)
			// Preserve existing AssigneeID if caller kept the same assignee name without resending ID.
			if nextID == "" && nextName == cur.SourceAssignee && cur.SourceAssigneeID != "" {
				nextID = cur.SourceAssigneeID
			}
			if nextName != "" || nextID != "" {
				cur.SourceAssignee = nextName
				cur.SourceAssigneeID = nextID
				if cur.SourceAssignee == "" {
					cur.SourceAssignee = cur.SourceAssigneeID
				}
			}
			asgChanged := req.ReclaimToSelf ||
				!strings.EqualFold(prevAsgName, cur.SourceAssignee) ||
				(prevAsgID != "" && cur.SourceAssigneeID != "" && !strings.EqualFold(prevAsgID, cur.SourceAssigneeID))
			if cur.Source == domain.SourceYunxiao && asgChanged {
				scope := strings.ToLower(strings.TrimSpace(cfgPre.YunxiaoScope))
				trackSelfHandoff := scope == "" || scope == "assigned_self" || scope == "both"
				isMe := req.ReclaimToSelf ||
					(yxMyUID != "" && cur.SourceAssigneeID != "" && strings.EqualFold(yxMyUID, cur.SourceAssigneeID)) ||
					(yxMyName != "" && cur.SourceAssignee != "" && strings.EqualFold(yxMyName, cur.SourceAssignee) && (yxMyUID == "" || cur.SourceAssigneeID == ""))
				isOther := false
				if trackSelfHandoff && !isMe {
					if yxMyUID != "" || yxMyName != "" {
						isOther = true
					} else if cur.Status == domain.StatusArchived && strings.TrimSpace(cur.HandedOffTo) != "" {
						isOther = true
					} else if cur.Status == domain.StatusInbox && strings.TrimSpace(cur.HandedOffTo) == "" && prevAsgName != "" && !strings.EqualFold(prevAsgName, cur.SourceAssignee) {
						isOther = true
					}
				}
				nowHandoff := time.Now().UTC()
				if isMe {
					cur.HandedOffTo = ""
					cur.HandedOffToID = ""
					cur.HandedOffAt = nil
					if strings.Contains(cur.SourceUpdateMsg, "已转派") {
						cur.SourceChanged = false
						cur.SourceUpdateMsg = ""
					}
					if cur.Status == domain.StatusArchived && strings.TrimSpace(cur.ParentBatchID) == "" {
						cur.Status = domain.StatusInbox
						cur.ManuallyArchived = false
						cur.CompletedAt = nil
						cur.Phase = ""
						cur.Stalled = false
						cur.LastError = ""
						cur.ActiveRunID = ""
						// Preserve prior resumable session handles so re-dispatching to the same station continues history seamlessly.
					}
				} else if isOther {
					cur.HandedOffTo = cur.SourceAssignee
					cur.HandedOffToID = cur.SourceAssigneeID
					cur.HandedOffAt = &nowHandoff
					stLbl := fallbackStr(strings.TrimSpace(cur.SourceStatus), "处理中")
					if cur.Status == domain.StatusInbox || cur.Status == domain.StatusReview || cur.Status == domain.StatusPaused || cur.Status == domain.StatusShelved {
						cur.Status = domain.StatusArchived
						cur.ManuallyArchived = false
						cur.Pinned = false
						cur.ActiveCheckpoint = nil
						cur.NeedsMeSince = nil
						cur.Stalled = false
						cur.ShelvedUntil = nil
						cur.ShelvedFrom = ""
						cur.Phase = "已转交给 " + cur.SourceAssignee
						cur.SourceChanged = false
						cur.SourceUpdateMsg = fmt.Sprintf("云效工作项已转派给「%s」（当前状态：%s），已移入已转交", cur.SourceAssignee, stLbl)
						sources.AppendSourceNoticeEvent(cur, string(sources.RemoteStateReassigned), cur.SourceStatus, cur.SourceAssignee, cur.SourceUpdateMsg, false)
					} else if cur.Status == domain.StatusArchived {
						cur.ManuallyArchived = false
						cur.Phase = "已转交给 " + cur.SourceAssignee
						cur.SourceChanged = false
						cur.SourceUpdateMsg = fmt.Sprintf("云效工作项已转派给「%s」（当前状态：%s），已移入已转交", cur.SourceAssignee, stLbl)
					} else {
						cur.SourceChanged = true
						cur.SourceUpdateMsg = fmt.Sprintf("云效工作项已转派给「%s」（当前状态：%s），本轮结束后将自动移入已转交", cur.SourceAssignee, stLbl)
						sources.AppendSourceNoticeEvent(cur, string(sources.RemoteStateReassigned), cur.SourceStatus, cur.SourceAssignee, cur.SourceUpdateMsg, false)
					}
				}
			}
		}
		reqSID := strings.TrimSpace(req.StatusID)
		reqSName := strings.TrimSpace(req.StatusName)
		curSID := strings.TrimSpace(cur.SourceStatusID)
		curSName := strings.TrimSpace(cur.SourceStatus)
		sidDiff := reqSID != "" && reqSID != curSID
		snameDiff := reqSName != "" && reqSName != curSName
		if sidDiff && !snameDiff && curSID == "" && reqSName != "" && reqSName == curSName {
			// Caller merely backfilled the missing SourceStatusID while keeping the exact same status name.
			cur.SourceStatusID = reqSID
			sidDiff = false
		}
		reqKey := strings.ToLower(reqSID)
		if reqKey == "" {
			reqKey = strings.ToLower(reqSName)
		}
		// Even when SourceStatusID/SourceStatus already holds a terminal label (e.g. "done"/"已完成"
		// after a split-key CRDT divergence), explicitly choosing a terminal status on a non-terminal
		// task must still transition cur.Status to StatusDone / StatusCancelled.
		forceTerminalSync := false
		if reqSID != "" || reqSName != "" {
			if (isDoneSourceStatus(reqKey, reqSName) && cur.Status != domain.StatusDone && cur.Status != domain.StatusArchived) ||
				(isCancelledSourceStatus(reqKey, reqSName) && cur.Status != domain.StatusCancelled && cur.Status != domain.StatusArchived) {
				forceTerminalSync = true
			}
		}
		if sidDiff || snameDiff || forceTerminalSync {
			if cur.Status == domain.StatusArchived {
				return false, errors.New("已归档任务请先通过「恢复到待派发」取消归档后再更改状态")
			}
			statusChanged = true
			prevStatus := cur.Status
			if reqSID != "" {
				cur.SourceStatusID = reqSID
			}
			if reqSName != "" {
				cur.SourceStatus = reqSName
			} else if cur.SourceStatus == "" && cur.SourceStatusID != "" {
				cur.SourceStatus = cur.SourceStatusID
			}
			stKey := strings.ToLower(strings.TrimSpace(cur.SourceStatusID))
			if stKey == "" {
				stKey = strings.ToLower(strings.TrimSpace(cur.SourceStatus))
			}
			if cur.Source == domain.SourceLocal {
				switch stKey {
				case "done", "completed", "已完成":
					cur.Status = domain.StatusDone
				case "cancelled", "已中止":
					cur.Status = domain.StatusCancelled
				case "inbox", "undone", "待派发", "未完成":
					cur.Status = domain.StatusInbox
				}
			} else if isCancelledSourceStatus(stKey, cur.SourceStatus) {
				cur.Status = domain.StatusCancelled
			} else if isDoneSourceStatus(stKey, cur.SourceStatus) {
				cur.Status = domain.StatusDone
			} else if (stKey == "inbox" || stKey == "undone" || cur.SourceStatus == "待派发") && sources.IsPureNativeDingTalk(*cur) {
				cur.Status = domain.StatusInbox
			} else if cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled || cur.Status == domain.StatusFailed {
				cur.Status = domain.StatusInbox
			}
			if cur.Status == domain.StatusDone && prevStatus != domain.StatusDone {
				doneAt := time.Now().UTC()
				freezeElapsed(cur, doneAt)
				cur.Status = prevStatus
				recordTerminalTransition(cur, domain.StatusDone, doneAt)
				if cur.SourceStatus != "" && cur.SourceStatus != "已完成" {
					cur.Phase = "已流转：" + cur.SourceStatus
				} else {
					cur.Phase = "已完成"
				}
				cur.Pinned = false
				if cur.Release != nil && cur.Release.Stage == domain.ReleaseStagePendingProd && cur.Release.Blocked {
					cur.Release.Blocked = false
					cur.Release.BlockedReason = ""
					cur.Release.UpdatedAt = doneAt
				}
				reconcileReleasePipelineOnTaskIdleLocked(cur, doneAt)
			} else if cur.Status == domain.StatusCancelled && prevStatus != domain.StatusCancelled {
				cancelAt := time.Now().UTC()
				freezeElapsed(cur, cancelAt)
				cur.Status = prevStatus
				recordTerminalTransition(cur, domain.StatusCancelled, cancelAt)
				if cur.SourceStatus != "" && cur.SourceStatus != "已中止" && cur.SourceStatus != "已取消" {
					cur.Phase = "已流转：" + cur.SourceStatus
				} else {
					cur.Phase = "已取消"
				}
				cur.CompletedAt = nil
				cur.Pinned = false
				reconcileReleasePipelineOnTaskIdleLocked(cur, cancelAt)
			} else if cur.Status == domain.StatusInbox && prevStatus != domain.StatusInbox {
				markReleaseBlockedLocked(cur, "任务已重开/退回待派发")
				cur.QueueOrder = 0
				cur.ActiveRunID = ""
				cur.SessionID = ""
				cur.OrcaPaneKey = ""
				cur.OrcaSessionID = ""
				cur.OrcaWorktreeID = ""
				cur.OrcaResumeCmd = ""
				cur.Detachable = false
				cur.WorkspacePath = ""
				cur.BranchName = ""
				cur.Phase = ""
				cur.ElapsedSec = 0
				cur.StartedAt = nil
				cur.Stalled = false
				cur.LastOutputAt = nil
				cur.NeedsMeSince = nil
				cur.CompletedAt = nil
				cur.Summary = ""
				cur.VerifyResult = ""
				cur.Caveats = ""
				cur.ArtifactRef = ""
				cur.LastError = ""
				cur.Files = nil
				cur.LiveScreen = ""
				cur.WritebackStatus = domain.WritebackNone
				cur.WritebackError = ""
				cur.WritebackKey = ""
				cur.WritebackDraft = ""
				cur.SourceChanged = false
				cur.SourceUpdateMsg = ""
				cur.ManuallyArchived = false
				if hasHostSubtask(cur.Subtasks, cur.ID) {
					demotedSubs = append([]domain.BatchSubtask(nil), cur.Subtasks...)
					cur.Subtasks = nil
				} else {
					for i := range cur.Subtasks {
						cur.Subtasks[i].Done = false
					}
				}
			} else if cur.Status != domain.StatusDone && cur.Status != domain.StatusArchived && cur.CompletedAt != nil {
				cur.CompletedAt = nil
			}
		}
		if cur.Description != "" {
			hasDesc := false
			for i := range cur.Fields {
				if cur.Fields[i].Key == "描述" || cur.Fields[i].Key == "说明" {
					cur.Fields[i].Value = cur.Description
					hasDesc = true
					break
				}
			}
			if !hasDesc {
				cur.Fields = append(cur.Fields, domain.TaskField{Key: "描述", Value: cur.Description})
			}
		} else if len(cur.Fields) > 0 {
			filtered := cur.Fields[:0]
			for _, f := range cur.Fields {
				if f.Key == "描述" || f.Key == "说明" {
					continue
				}
				filtered = append(filtered, f)
			}
			cur.Fields = filtered
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("任务不存在")
	}
	if statusChanged && !updated.Status.OccupiesSlot() {
		if updated.Status == domain.StatusDone || updated.Status == domain.StatusCancelled || (updated.Status == domain.StatusInbox && preEditSnap.Status != domain.StatusInbox) {
			s.stopAdoptedWatcher(updated.ID)
			if updated.Status == domain.StatusInbox {
				_ = s.store.SaveTaskScreen(ctx, updated.ID, "")
				_ = s.store.ClearTaskSteps(ctx, updated.ID)
				_ = s.store.DeleteWritebackKeysForTask(ctx, updated.ID)
				_ = s.store.ResolveAllCheckpoints(ctx, updated.ID, "任务已退回待派发")
			}
			s.releaseTaskLease(ctx, updated.ID)
			s.publishTaskRunProjection(ctx, *updated, "", "")
			s.closeDesktopSessionForTask(ctx, preEditSnap)
			if updated.Status == domain.StatusDone || updated.Status == domain.StatusCancelled {
				s.DismissSplitJob(updated.ID)
				s.tryUnblockParentBatchReleases(ctx, updated.ID)
				go s.notifySplitParentsOnChildDone(context.Background(), updated.ID, updated.ExternalID, updated.SourceStatus)
				if updated.Status == domain.StatusDone {
					s.uploadTaskScreenAndStepsAsync(updated.ID)
					go s.TriggerDependentTasks(withExplicitLocalDepTrigger(context.Background()), updated.ID)
				}
			}
		} else if updated.StationID == domain.StationOrca || updated.StationID == domain.StationT3Code {
			s.detachActiveSession(ctx, updated.ID)
		} else {
			s.abortActiveSession(ctx, updated.ID)
		}
		if preEditSnap.Status.OccupiesSlot() {
			s.PromoteQueue(ctx)
		}
	}
	if len(demotedSubs) > 0 {
		for _, st := range demotedSubs {
			if st.IsHost || strings.TrimSpace(st.TaskID) == updated.ID {
				continue
			}
			_ = s.store.DeleteWritebackKeysForTask(ctx, st.TaskID)
			_, _ = s.store.UpdateTask(ctx, st.TaskID, func(sub *domain.Task) (bool, error) {
				if sub.ParentBatchID != updated.ID {
					return false, nil
				}
				sub.Status = domain.StatusInbox
				sub.ParentBatchID = ""
				sub.CompletedAt = nil
				sub.Phase = ""
				sub.ManuallyArchived = false
				sub.WritebackStatus = domain.WritebackNone
				sub.WritebackError = ""
				sub.WritebackKey = ""
				return true, nil
			})
		}
	}
	cfg, _ := s.store.LoadSettings(ctx)
	dueChanged := strings.TrimSpace(updated.DueAt) != strings.TrimSpace(preEditSnap.DueAt)
	if req.AsyncRemoteSync && !statusChanged {
		// Fast local-first path: SQLite is already durably committed; push remote Dida/Yunxiao updates
		// asynchronously so due-date / priority / title / note edits feel instant (<2ms).
		taskCopy := *updated
		if taskCopy.Source == domain.SourceYunxiao {
			// Status did not change on this async metadata edit; omit redundant status field on Yunxiao update.
			taskCopy.SourceStatusID = ""
		}
		s.remoteWBWG.Add(1)
		go func() {
			defer s.remoteWBWG.Done()
			bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if wbErr := s.syncer.UpdateRemoteTask(bgCtx, cfg, taskCopy); wbErr != nil {
				s.emit("task:sync_error", map[string]any{
					"taskId": taskCopy.ID,
					"title":  taskCopy.Title,
					"error":  wbErr.Error(),
				})
				return
			}
			if taskCopy.Source == domain.SourceLocal && len(taskCopy.Subtasks) > 0 && dueChanged {
				var subSyncErrs []string
				for _, st := range taskCopy.Subtasks {
					subID := strings.TrimSpace(st.TaskID)
					if subID == "" || subID == taskCopy.ID || st.Done {
						continue
					}
					subUpdated, uErr := s.store.UpdateTask(bgCtx, subID, func(sub *domain.Task) (bool, error) {
						if sub.Status == domain.StatusDone || sub.Status == domain.StatusCancelled {
							return false, nil
						}
						if sub.Source != domain.SourceDida && sub.Source != domain.SourceDingTalkDida {
							return false, nil
						}
						pStart, pDue := sub.StartAt, sub.DueAt
						sub.DueAt = taskCopy.DueAt
						sub.StartAt = sources.AlignDidaStartWithDue(pStart, pDue, sub.StartAt, sub.DueAt)
						return true, nil
					})
					if uErr == nil && subUpdated != nil && (subUpdated.Source == domain.SourceDida || subUpdated.Source == domain.SourceDingTalkDida) {
						if sErr := s.syncer.UpdateRemoteTask(bgCtx, cfg, *subUpdated); sErr != nil {
							subSyncErrs = append(subSyncErrs, fmt.Sprintf("《%s》：%v", subUpdated.Title, sErr))
						}
					}
				}
				if len(subSyncErrs) > 0 {
					s.emit("task:sync_error", map[string]any{
						"taskId": taskCopy.ID,
						"title":  taskCopy.Title,
						"error":  strings.Join(subSyncErrs, "；"),
					})
				}
			}
		}()
		s.emit("state:changed", nil)
		return updated, nil
	}
	if statusChanged && len(updated.Subtasks) > 0 && (updated.Status == domain.StatusDone || updated.Status == domain.StatusCancelled) {
		_, subErrs := s.finalizeBatchSubtasks(ctx, cfg, *updated, updated.Status, true, true, updated.WritebackDraft, updated.SourceStatusID, updated.SourceStatus, nil, false, nil)
		if ref, rErr := s.store.GetTask(ctx, updated.ID); rErr == nil && ref != nil {
			updated = ref
		}
		if len(subErrs) > 0 {
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
			return updated, errors.New(strings.Join(subErrs, "；"))
		}
	} else if statusChanged && (updated.Status == domain.StatusDone || updated.Status == domain.StatusCancelled) && updated.Source != domain.SourceLocal && updated.ExternalID != "" && !sources.IsPureNativeDingTalk(*updated) && s.syncer.WillSyncRemoteTask(cfg, *updated) {
		// Explicit terminal status change via EditTask/Inspector: always sync completion/close via CloseRemoteTask
		// (using official Dida365 complete_task / Yunxiao workflow transition) and record WritebackStatus for retryability!
		taskForClose := *updated
		taskForClose.SourceStatusID = preEditSnap.SourceStatusID
		taskForClose.SourceStatus = preEditSnap.SourceStatus
		rID, rName, wbErr := s.closeRemoteTaskGuarded(ctx, cfg, taskForClose, "", updated.SourceStatusID, updated.SourceStatus)
		if wbErr != nil {
			_, _ = s.store.UpdateTask(ctx, updated.ID, func(cur *domain.Task) (bool, error) {
				cur.WritebackStatus = domain.WritebackFailed
				cur.WritebackError = wbErr.Error()
				return true, nil
			})
			if ref, rErr := s.store.GetTask(ctx, updated.ID); rErr == nil && ref != nil {
				updated = ref
			}
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
			return updated, wbErr
		}
		_, _ = s.store.UpdateTask(ctx, updated.ID, func(cur *domain.Task) (bool, error) {
			cur.WritebackStatus = domain.WritebackSucceeded
			cur.WritebackError = ""
			if rID != "" {
				cur.SourceStatusID = rID
			}
			if rName != "" {
				cur.SourceStatus = rName
			}
			return true, nil
		})
		if ref, rErr := s.store.GetTask(ctx, updated.ID); rErr == nil && ref != nil {
			updated = ref
		}
	} else {
		syncTask := *updated
		if !statusChanged && syncTask.Source == domain.SourceYunxiao {
			syncTask.SourceStatusID = ""
		}
		if wbErr := s.syncer.UpdateRemoteTask(ctx, cfg, syncTask); wbErr != nil {
			s.emit("state:changed", nil)
			return updated, wbErr
		}
	}
	// If user edited the due time on a local batch task, propagate the due-date change to its non-done Dida subtasks too.
	if updated.Source == domain.SourceLocal && len(updated.Subtasks) > 0 && dueChanged {
		var subSyncErrs []string
		for _, st := range updated.Subtasks {
			subID := strings.TrimSpace(st.TaskID)
			if subID == "" || subID == updated.ID || st.Done {
				continue
			}
			subUpdated, uErr := s.store.UpdateTask(ctx, subID, func(sub *domain.Task) (bool, error) {
				if sub.Status == domain.StatusDone || sub.Status == domain.StatusCancelled {
					return false, nil
				}
				if sub.Source != domain.SourceDida && sub.Source != domain.SourceDingTalkDida {
					return false, nil
				}
				pStart, pDue := sub.StartAt, sub.DueAt
				sub.DueAt = updated.DueAt
				sub.StartAt = sources.AlignDidaStartWithDue(pStart, pDue, sub.StartAt, sub.DueAt)
				return true, nil
			})
			if uErr == nil && subUpdated != nil && (subUpdated.Source == domain.SourceDida || subUpdated.Source == domain.SourceDingTalkDida) {
				if sErr := s.syncer.UpdateRemoteTask(ctx, cfg, *subUpdated); sErr != nil {
					subSyncErrs = append(subSyncErrs, fmt.Sprintf("《%s》：%v", subUpdated.Title, sErr))
				}
			}
		}
		if len(subSyncErrs) > 0 {
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
			return updated, errors.New(strings.Join(subSyncErrs, "；"))
		}
	}
	if statusChanged {
		if updated.Status == domain.StatusDone && preEditSnap.Status != domain.StatusDone && !strings.HasPrefix(updated.ID, "auto_tsk_") {
			s.playSoundForEvent(ctx, "completed")
		}
		s.refreshTrayBadge(ctx)
	}
	s.emit("state:changed", nil)
	return updated, nil
}

// ComputePostponedDue shifts an overdue due string onto targetDate (YYYY-MM-DD, defaults to local today),
// preserving any explicit non-midnight HH:MM and otherwise defaulting to 23:59.
func ComputePostponedDue(rawDue, targetDate string, now time.Time) string {
	nowLocal := now.In(time.Local)
	todayStr := nowLocal.Format("2006-01-02")
	day := strings.TrimSpace(targetDate)
	if day == "" {
		day = todayStr
	}
	hm := "23:59"
	s := strings.TrimSpace(rawDue)
	for i := 0; i+4 < len(s); i++ {
		if s[i+2] != ':' {
			continue
		}
		if i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
			continue
		}
		if i+5 < len(s) && s[i+5] >= '0' && s[i+5] <= '9' {
			continue
		}
		hh, errH := strconv.Atoi(s[i : i+2])
		mm, errM := strconv.Atoi(s[i+3 : i+5])
		if errH == nil && errM == nil && hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59 {
			if !(hh == 0 && mm == 0) {
				cand := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), hh, mm, 59, 0, time.Local)
				if !(day == todayStr && cand.Before(nowLocal)) {
					hm = fmt.Sprintf("%02d:%02d", hh, mm)
				}
			}
			break
		}
	}
	return day + " " + hm
}

// PostponeTasks updates only DueAt (and aligns Dida365 StartAt) for one or more tasks without
// touching Title/Description/Notes/Tags/Status, then pushes remote sync asynchronously.
func (s *Scheduler) PostponeTasks(ctx context.Context, taskIDs []string, targetDate string, overrides map[string]string) ([]*domain.Task, map[string]string, error) {
	seen := make(map[string]struct{}, len(taskIDs))
	cleanIDs := make([]string, 0, len(taskIDs))
	for _, rawID := range taskIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleanIDs = append(cleanIDs, id)
	}
	if len(cleanIDs) == 0 {
		return nil, nil, errors.New("未指定需要顺延的任务")
	}

	now := time.Now()
	prevDue := make(map[string]string, len(cleanIDs))
	updatedList := make([]*domain.Task, 0, len(cleanIDs))

	for _, id := range cleanIDs {
		var oldDue string
		updated, err := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
			oldDue = cur.DueAt
			nextDue := ""
			if overrides != nil {
				if ov, ok := overrides[id]; ok {
					nextDue = strings.TrimSpace(ov)
				} else {
					nextDue = ComputePostponedDue(cur.DueAt, targetDate, now)
				}
			} else {
				nextDue = ComputePostponedDue(cur.DueAt, targetDate, now)
			}
			if strings.TrimSpace(cur.DueAt) == nextDue {
				return false, nil
			}
			prevStart, prevD := cur.StartAt, cur.DueAt
			cur.DueAt = nextDue
			if cur.Source == domain.SourceDida || cur.Source == domain.SourceDingTalkDida {
				cur.StartAt = sources.AlignDidaStartWithDue(prevStart, prevD, cur.StartAt, cur.DueAt)
			}
			return true, nil
		})
		if err != nil || updated == nil {
			continue
		}
		if strings.TrimSpace(oldDue) != strings.TrimSpace(updated.DueAt) {
			prevDue[id] = oldDue
			updatedList = append(updatedList, updated)
		}
	}

	if len(updatedList) == 0 {
		return updatedList, prevDue, nil
	}

	cfg, _ := s.store.LoadSettings(ctx)
	s.emit("state:changed", nil)

	// Push remote two-way sync asynchronously with bounded concurrency so UI feels instant.
	copies := make([]domain.Task, 0, len(updatedList))
	for _, t := range updatedList {
		cp := *t
		if cp.Source == domain.SourceYunxiao {
			cp.SourceStatusID = ""
		}
		copies = append(copies, cp)
	}
	s.remoteWBWG.Add(1)
	go func(tasks []domain.Task, settings domain.AppSettings) {
		defer s.remoteWBWG.Done()
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for _, tc := range tasks {
			tc := tc
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if wbErr := s.syncer.UpdateRemoteTask(bgCtx, settings, tc); wbErr != nil {
					s.emit("task:sync_error", map[string]any{
						"taskId": tc.ID,
						"title":  tc.Title,
						"error":  wbErr.Error(),
					})
					return
				}
				if tc.Source == domain.SourceLocal && len(tc.Subtasks) > 0 {
					for _, st := range tc.Subtasks {
						subID := strings.TrimSpace(st.TaskID)
						if subID == "" || subID == tc.ID || st.Done {
							continue
						}
						subUpdated, uErr := s.store.UpdateTask(bgCtx, subID, func(sub *domain.Task) (bool, error) {
							if sub.Status == domain.StatusDone || sub.Status == domain.StatusCancelled {
								return false, nil
							}
							if sub.Source != domain.SourceDida && sub.Source != domain.SourceDingTalkDida {
								return false, nil
							}
							pStart, pDue := sub.StartAt, sub.DueAt
							sub.DueAt = tc.DueAt
							sub.StartAt = sources.AlignDidaStartWithDue(pStart, pDue, sub.StartAt, sub.DueAt)
							return true, nil
						})
						if uErr == nil && subUpdated != nil && (subUpdated.Source == domain.SourceDida || subUpdated.Source == domain.SourceDingTalkDida) {
							_ = s.syncer.UpdateRemoteTask(bgCtx, settings, *subUpdated)
						}
					}
				}
			}()
		}
		wg.Wait()
	}(copies, cfg)

	return updatedList, prevDue, nil
}

// FetchYunxiaoStatuses returns live Yunxiao workflow statuses across Bug/Req/Task for multi-select filtering in Settings.
func (s *Scheduler) FetchYunxiaoStatuses(ctx context.Context, force bool) []domain.TaskStatusOption {
	cfg, _ := s.store.LoadSettings(ctx)
	return s.syncer.FetchYunxiaoStatuses(ctx, cfg, force)
}

// FetchTaskMeta loads tool-specific comment history, source media/attachments, workflow statuses, and assignable members.
func (s *Scheduler) FetchTaskMeta(ctx context.Context, taskID string, force ...bool) (domain.TaskRemoteMeta, error) {
	forceRefresh := len(force) > 0 && force[0]
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return domain.TaskRemoteMeta{}, errors.New("任务不存在")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	meta, err := s.syncer.FetchTaskMeta(ctx, cfg, *t)
	if err != nil {
		return meta, err
	}
	// Normalize existing media remoteIDs (backfill fileIdentifier= from previously synced Yunxiao records)
	normExisting := make([]domain.SourceMedia, 0, len(t.SourceMedia))
	for _, m := range t.SourceMedia {
		if m.RemoteID == "" && m.RemoteURL != "" {
			m.RemoteID = sources.ExtractYunxiaoFileID(m.RemoteURL)
		}
		normExisting = append(normExisting, m)
	}
	media := sources.MergeSourceMedia(normExisting, meta.SourceMedia)
	if t.Source == domain.SourceDingTalkDida {
		if dtMedia, dErr := sources.FetchDingTalkTaskMedia(ctx, cfg, *t, s.workspace.SourceMediaDir(taskID), forceRefresh); dErr == nil && len(dtMedia) > 0 {
			media = sources.MergeSourceMedia(media, dtMedia)
		}
	}
	meta.SourceMedia = media
	// Enrich member directory with all people already known across locally synced same-source tasks (instant fallback & org-wide coverage)
	if allTasks, lErr := s.store.ListTasksLight(ctx); lErr == nil && len(allTasks) > 0 {
		var localMembers []domain.TaskMemberOption
		for _, other := range allTasks {
			if other.Source != t.Source {
				continue
			}
			role := "组织成员"
			if t.SourceProjectID != "" && other.SourceProjectID == t.SourceProjectID {
				role = "本项目成员"
			}
			if other.SourceAssignee != "" {
				localMembers = append(localMembers, domain.TaskMemberOption{
					ID:   other.SourceAssigneeID,
					Name: other.SourceAssignee,
					Role: role,
				})
			}
			if other.SourceRequester != "" {
				localMembers = append(localMembers, domain.TaskMemberOption{
					ID:   other.SourceRequester,
					Name: other.SourceRequester,
					Role: role,
				})
			}
			for _, c := range other.Comments {
				if c.Author != "" && c.Author != "我" {
					localMembers = append(localMembers, domain.TaskMemberOption{
						ID:   c.Author,
						Name: c.Author,
						Role: role,
					})
				}
			}
		}
		meta.Members = sources.MergeMemberOptions(meta.Members, localMembers)
	}
	// Preserve local comments (dt_p_*, dt_c_*, dt_reply_*, local_*, dingtalk_reply) across all non-local sources
	if t.Source != domain.SourceLocal {
		meta.Comments = mergeTaskCommentsPreservingLocal(meta.Comments, t.Comments)
	}
	statusChanged := (meta.CurrentStatus != "" && meta.CurrentStatus != t.SourceStatus) ||
		(meta.CurrentStatusID != "" && meta.CurrentStatusID != t.SourceStatusID) ||
		(meta.CurrentAssignee != "" && meta.CurrentAssignee != t.SourceAssignee)
	statusRealTransition := (t.SourceStatus != "" && meta.CurrentStatus != "" && meta.CurrentStatus != t.SourceStatus) ||
		(t.SourceStatusID != "" && meta.CurrentStatusID != "" && meta.CurrentStatusID != t.SourceStatusID) ||
		(t.SourceAssignee != "" && meta.CurrentAssignee != "" && meta.CurrentAssignee != t.SourceAssignee)
	normDesc := func(s string) string {
		return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	}
	if (len(meta.Comments) > 0 && t.Source != domain.SourceLocal) || len(media) > 0 || (meta.Description != "" && meta.Description != t.Description) || statusChanged {
		nowSync := time.Now().UTC()
		_, _ = s.store.UpdateTaskQuiet(ctx, taskID, func(cur *domain.Task) (bool, error) {
			beforeSnap := *cur
			beforeSnap.LastSyncedAt = nil
			beforeSnap.UpdatedAt = time.Time{}
			beforeBytes, _ := json.Marshal(beforeSnap)

			hadCommentsBefore := len(cur.Comments) > 0
			realUpdate := statusRealTransition
			if len(meta.Comments) > 0 && cur.Source != domain.SourceLocal {
				mergedComments := mergeTaskCommentsPreservingLocal(meta.Comments, cur.Comments)
				if hadCommentsBefore {
					if cChanged, _, _, _ := sources.DiffRemoteComments(cur.Comments, mergedComments); cChanged {
						realUpdate = true
					}
				}
				meta.Comments = mergedComments
				cur.Comments = mergedComments
			}
			if len(media) > 0 {
				cur.SourceMedia = media
			}
			if meta.Description != "" && meta.Description != cur.Description {
				if normDesc(cur.Description) != "" && normDesc(meta.Description) != normDesc(cur.Description) {
					realUpdate = true
				}
				cur.Description = meta.Description
				for i := range cur.Fields {
					if cur.Fields[i].Key == "描述" || cur.Fields[i].Key == "说明" {
						cur.Fields[i].Value = meta.Description
						break
					}
				}
			}
			if meta.CurrentStatus != "" {
				cur.SourceStatus = meta.CurrentStatus
			}
			if meta.CurrentStatusID != "" {
				cur.SourceStatusID = meta.CurrentStatusID
			}
			if meta.CurrentAssignee != "" {
				cur.SourceAssignee = meta.CurrentAssignee
			}
			afterSnap := *cur
			afterSnap.LastSyncedAt = nil
			afterSnap.UpdatedAt = time.Time{}
			afterBytes, _ := json.Marshal(afterSnap)
			if bytes.Equal(beforeBytes, afterBytes) {
				return false, nil
			}
			if statusChanged {
				cur.LastSyncedAt = &nowSync
			}
			if realUpdate {
				cur.UpdatedAt = nowSync
			}
			return true, nil
		})
		if statusRealTransition {
			s.emit("state:changed", nil)
		}
	}
	return meta, nil
}

func normCommentContent(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}

// isCommentContentEquivalent detects both exact matches and Dida365's 1020-char "..." truncated mirror copies.
func isCommentContentEquivalent(a, b string) bool {
	na := normCommentContent(a)
	nb := normCommentContent(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	checkTrunc := func(shortStr, longStr string) bool {
		if strings.HasSuffix(shortStr, "...") || strings.HasSuffix(shortStr, "…") {
			prefix := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(shortStr, "..."), "…"))
			if len([]rune(prefix)) >= 60 && strings.HasPrefix(longStr, prefix) {
				return true
			}
		}
		return false
	}
	return checkTrunc(na, nb) || checkTrunc(nb, na)
}

func hasDuplicateCommentContent(comments []domain.TaskComment, content string) bool {
	norm := normCommentContent(content)
	if norm == "" {
		return false
	}
	for _, c := range comments {
		if isCommentContentEquivalent(c.Content, norm) {
			return true
		}
	}
	return false
}

func mergeTaskCommentsPreservingLocal(remote, existing []domain.TaskComment) []domain.TaskComment {
	localByContent := make(map[string]domain.TaskComment, len(existing))
	for _, c := range existing {
		if norm := normCommentContent(c.Content); norm != "" {
			if _, exists := localByContent[norm]; !exists {
				localByContent[norm] = c
			}
		}
	}
	findLocalMatch := func(norm string) (domain.TaskComment, bool) {
		if loc, ok := localByContent[norm]; ok {
			return loc, true
		}
		for _, c := range existing {
			if isCommentContentEquivalent(c.Content, norm) {
				return c, true
			}
		}
		return domain.TaskComment{}, false
	}
	seenID := map[string]bool{}
	seenContent := map[string]bool{}
	seenNorms := make([]string, 0, len(remote)+len(existing))
	hasSeenEquiv := func(norm string) bool {
		if norm == "" {
			return false
		}
		if seenContent[norm] {
			return true
		}
		for _, prev := range seenNorms {
			if isCommentContentEquivalent(prev, norm) {
				return true
			}
		}
		return false
	}
	out := make([]domain.TaskComment, 0, len(remote)+len(existing))
	for _, c := range remote {
		if c.ID != "" && seenID[c.ID] {
			continue
		}
		norm := normCommentContent(c.Content)
		if hasSeenEquiv(norm) {
			continue
		}
		// Dida365 always attributes mirrored comments to the token owner ("我") and may truncate at 1020 chars;
		// preserve the real DingTalk speaker and full local text when we already recorded it locally.
		if loc, ok := findLocalMatch(norm); ok {
			if (c.Author == "" || c.Author == "我") && loc.Author != "" && loc.Author != "我" {
				c.Author = loc.Author
				c.IsMine = loc.IsMine
			}
			if len([]rune(loc.Content)) > len([]rune(c.Content)) && isCommentContentEquivalent(c.Content, loc.Content) {
				c.Content = loc.Content
				norm = normCommentContent(c.Content)
			}
			if c.SourceMsgID == "" && loc.SourceMsgID != "" {
				c.SourceMsgID = loc.SourceMsgID
			}
		}
		if c.ID != "" {
			seenID[c.ID] = true
		}
		if norm != "" {
			seenContent[norm] = true
			seenNorms = append(seenNorms, norm)
		}
		out = append(out, c)
	}
	for _, c := range existing {
		isLocalDT := strings.HasPrefix(c.ID, "dt_p_") ||
			strings.HasPrefix(c.ID, "dt_c_") ||
			strings.HasPrefix(c.ID, "dt_reply_") ||
			strings.HasPrefix(c.ID, "local_") ||
			c.Source == "dingtalk_reply"
		if !isLocalDT {
			continue
		}
		if c.ID != "" && seenID[c.ID] {
			continue
		}
		norm := normCommentContent(c.Content)
		if hasSeenEquiv(norm) {
			continue
		}
		if c.ID != "" {
			seenID[c.ID] = true
		}
		if norm != "" {
			seenContent[norm] = true
			seenNorms = append(seenNorms, norm)
		}
		out = append(out, c)
	}
	return out
}

// SourceMediaLookupHint carries optional fallback identifiers so cross-device SourceMedia.ID
// mismatches (e.g. dt_f_xxx vs dt_in_xxx for the same file) still resolve reliably.
type SourceMediaLookupHint struct {
	RemoteID   string
	RemoteURL  string
	Name       string
	BlobSHA256 string
}

func canonicalSourceMediaURLKey(rawURL string) string {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return ""
	}
	if strings.HasPrefix(u, "dingtalk-file://") || strings.HasPrefix(u, "dingtalk-media://") {
		rawSpec := strings.TrimPrefix(strings.TrimPrefix(u, "dingtalk-file://"), "dingtalk-media://")
		if parts := strings.SplitN(rawSpec, ":", 2); len(parts) == 2 && (parts[0] == "mediaId" || parts[0] == "fileId") {
			rawSpec = parts[1]
		}
		return sources.CanonicalDingTalkMediaKey(rawSpec)
	}
	if yxID := sources.ExtractYunxiaoFileID(u); yxID != "" {
		return yxID
	}
	return ""
}

func isHexSHA256Token(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// EnsureSourceMediaLocal ensures a remote Yunxiao/Dida/DingTalk image or file attachment is downloaded to local disk cache.
func (s *Scheduler) EnsureSourceMediaLocal(ctx context.Context, taskID, mediaID string) (domain.SourceMedia, error) {
	return s.EnsureSourceMediaLocalWithHint(ctx, taskID, mediaID, SourceMediaLookupHint{})
}

// EnsureSourceMediaLocalWithHint resolves a task's SourceMedia using mediaID plus optional cross-device
// fallback hints (remoteId, remoteUrl, blobSha256, name) and ensures the file exists on local disk.
func (s *Scheduler) EnsureSourceMediaLocalWithHint(ctx context.Context, taskID, mediaID string, hint SourceMediaLookupHint) (domain.SourceMedia, error) {
	lockKey := strings.TrimSpace(mediaID)
	if lockKey == "" {
		lockKey = strings.TrimSpace(hint.BlobSHA256)
	}
	if lockKey == "" {
		lockKey = strings.TrimSpace(hint.RemoteID)
	}
	ml := s.mediaLockFor(taskID + ":" + lockKey)
	ml.Lock()
	defer ml.Unlock()

	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return domain.SourceMedia{}, errors.New("任务不存在")
	}
	idx := -1
	normTargetID := strings.TrimSpace(mediaID)
	if strings.HasPrefix(normTargetID, "dingtalk-file://") || strings.HasPrefix(normTargetID, "dingtalk-media://") {
		rawSpec := strings.TrimPrefix(strings.TrimPrefix(normTargetID, "dingtalk-file://"), "dingtalk-media://")
		if parts := strings.SplitN(rawSpec, ":", 2); len(parts) == 2 && (parts[0] == "mediaId" || parts[0] == "fileId") {
			normTargetID = parts[1]
		} else {
			normTargetID = rawSpec
		}
	}
	cleanTargetID := strings.TrimLeft(normTargetID, "@$")
	targetCanon := sources.CanonicalDingTalkMediaKey(normTargetID)
	hintRemoteID := strings.TrimSpace(hint.RemoteID)
	hintRemoteCanon := sources.CanonicalDingTalkMediaKey(hintRemoteID)
	hintRemoteURL := strings.TrimSpace(hint.RemoteURL)
	hintURLCanon := canonicalSourceMediaURLKey(hintRemoteURL)
	hintBlobSHA := strings.ToLower(strings.TrimSpace(hint.BlobSHA256))
	hintName := strings.TrimSpace(hint.Name)

	// Pass 1: exact / canonical / content-hash match.
	for i := range t.SourceMedia {
		sm := t.SourceMedia[i]
		smSHA := strings.TrimSpace(sm.BlobSHA256)
		smCanon := ""
		if sm.RemoteID != "" {
			smCanon = sources.CanonicalDingTalkMediaKey(sm.RemoteID)
		}
		if smCanon == "" && sm.RemoteURL != "" {
			smCanon = canonicalSourceMediaURLKey(sm.RemoteURL)
		}
		if (mediaID != "" && (sm.ID == mediaID || sm.RemoteID == mediaID || sm.RemoteURL == mediaID)) ||
			(normTargetID != "" && (sm.RemoteID == normTargetID || sm.ID == normTargetID || (smSHA != "" && strings.EqualFold(smSHA, normTargetID)))) ||
			(targetCanon != "" && smCanon != "" && smCanon == targetCanon) ||
			(hintRemoteID != "" && (sm.RemoteID == hintRemoteID || sm.ID == hintRemoteID || (hintRemoteCanon != "" && smCanon != "" && smCanon == hintRemoteCanon))) ||
			(hintRemoteURL != "" && (sm.RemoteURL == hintRemoteURL || (hintURLCanon != "" && smCanon != "" && smCanon == hintURLCanon))) ||
			(hintBlobSHA != "" && smSHA != "" && strings.EqualFold(smSHA, hintBlobSHA)) {
			idx = i
			break
		}
	}
	// Pass 2: exact filename (case-insensitive) or long token substring match.
	if idx == -1 {
		for i := range t.SourceMedia {
			sm := t.SourceMedia[i]
			smName := strings.TrimSpace(sm.Name)
			if (normTargetID != "" && smName != "" && strings.EqualFold(smName, normTargetID)) ||
				(hintName != "" && smName != "" && strings.EqualFold(smName, hintName)) ||
				(len(cleanTargetID) >= 12 && strings.Contains(sm.Name, cleanTargetID)) {
				idx = i
				break
			}
		}
	}
	var m domain.SourceMedia
	var autoCreated bool
	if idx == -1 {
		// Direct blob hydration fallback when caller supplied a known BlobSHA256 (or mediaID itself is a SHA-256)
		// even if this device's task.SourceMedia list hasn't synced that item's ID yet.
		directBlobSHA := hintBlobSHA
		if directBlobSHA == "" && isHexSHA256Token(normTargetID) {
			directBlobSHA = strings.ToLower(normTargetID)
		}
		if directBlobSHA != "" && s.getBlobDownloadFn() != nil {
			transID := normTargetID
			if transID == "" {
				transID = "blob_" + directBlobSHA[:min(8, len(directBlobSHA))]
			}
			transName := hintName
			if transName == "" {
				transName = transID
			}
			transient := domain.SourceMedia{
				ID:         transID,
				Name:       transName,
				Kind:       "file",
				RemoteID:   hintRemoteID,
				RemoteURL:  hintRemoteURL,
				BlobSHA256: directBlobSHA,
			}
			if hydrated, ok := s.hydrateSourceMediaFromBlob(ctx, taskID, transient); ok {
				return hydrated, nil
			}
		}
		// On-demand DingTalk inline file/video/media open (`dingtalk-file://<idType>:<resourceID>` or `dingtalk-media://<resourceID>`)
		dtSpecURL := ""
		if strings.HasPrefix(mediaID, "dingtalk-file://") || strings.HasPrefix(mediaID, "dingtalk-media://") {
			dtSpecURL = mediaID
		} else if strings.HasPrefix(hintRemoteURL, "dingtalk-file://") || strings.HasPrefix(hintRemoteURL, "dingtalk-media://") {
			dtSpecURL = hintRemoteURL
		}
		if dtSpecURL != "" {
			rawSpec := strings.TrimPrefix(strings.TrimPrefix(dtSpecURL, "dingtalk-file://"), "dingtalk-media://")
			resID := rawSpec
			if parts := strings.SplitN(rawSpec, ":", 2); len(parts) == 2 && (parts[0] == "mediaId" || parts[0] == "fileId") {
				resID = parts[1]
			}
			transName := hintName
			if transName == "" {
				transName = "dingtalk-file"
			}
			m = domain.SourceMedia{
				ID:        "dt_on_" + uuid.NewString()[:8],
				Name:      transName,
				Kind:      "file",
				Source:    "dingtalk",
				RemoteID:  resID,
				RemoteURL: dtSpecURL,
			}
			autoCreated = true
		} else {
			return domain.SourceMedia{}, errors.New("未找到指定的来源附件")
		}
	} else {
		m = t.SourceMedia[idx]
		if strings.TrimSpace(m.BlobSHA256) == "" && hintBlobSHA != "" {
			m.BlobSHA256 = hintBlobSHA
		}
	}
	if m.RemoteID == "" && m.RemoteURL != "" {
		m.RemoteID = sources.ExtractYunxiaoFileID(m.RemoteURL)
	}
	if m.LocalPath != "" {
		if st, sErr := os.Stat(m.LocalPath); sErr == nil && st.Size() > 0 {
			if strings.TrimSpace(m.BlobSHA256) == "" && s.getBlobUploadFn() != nil {
				s.uploadSourceMediaBlobAsync(taskID, m)
			}
			return m, nil
		}
	}
	// Blob-first cross-device hydration: works even when all other PCs are offline and without DingTalk/Yunxiao auth!
	if strings.TrimSpace(m.BlobSHA256) != "" && s.getBlobDownloadFn() != nil {
		if hydrated, ok := s.hydrateSourceMediaFromBlob(ctx, taskID, m); ok {
			return hydrated, nil
		}
	}
	cfg, _ := s.store.LoadSettings(ctx)
	if m.Source == "dida365" && !cfg.EffectiveFeatures().Dida365 {
		return domain.SourceMedia{}, errors.New("滴答清单同步插件未启用")
	}
	dlURL := strings.TrimSpace(m.RemoteURL)
	bearer := ""
	if cfg.EffectiveFeatures().Dida365 && (m.Source == "dida365" || m.Source == "dingtalk") && isDidaMediaHost(dlURL, cfg.DidaEndpoint) {
		bearer = cfg.DidaToken
	}

	var (
		localPath string
		sz        int64
		mt        string
		dlErr     error
	)
	scopedMediaName := func(id, name string) string {
		id = strings.TrimSpace(id)
		name = strings.TrimSpace(name)
		if id == "" {
			return name
		}
		if name == "" {
			return id
		}
		if strings.HasPrefix(name, id+"_") {
			return name
		}
		return id + "_" + name
	}
	// Fast path 1: DingTalk inline/resource media (`dingtalk-media://<mediaId>`, `dingtalk-media://fileId:<resId>`, or `dingtalk-file://<idType>:<resId>`)
	if strings.HasPrefix(dlURL, "dingtalk-media://") || strings.HasPrefix(dlURL, "dingtalk-file://") {
		rawSpec := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(dlURL, "dingtalk-file://"), "dingtalk-media://"))
		explicitType := ""
		dtResID := rawSpec
		if parts := strings.SplitN(rawSpec, ":", 2); len(parts) == 2 && (parts[0] == "mediaId" || parts[0] == "fileId") {
			explicitType = parts[0]
			dtResID = parts[1]
		}
		var dtName string
		localPath, dtName, sz, mt, dlErr = sources.DownloadDingTalkMediaResourceWithMsg(ctx, cfg, *t, dtResID, explicitType, m.RemoteCID, m.RemoteMsgID, s.workspace.SourceMediaDir(taskID))
		if dlErr == nil && dtName != "" {
			m.Name = dtName
			if sources.IsImageMedia(dtName, mt) {
				m.Kind = "image"
			}
		}
	} else if dlURL != "" && !sources.IsYunxiaoAuthGateURL(dlURL) {
		// Fast path 2: direct OSS/CDN URL (not cookie-gated devops.aliyun.com)
		localPath, sz, mt, dlErr = sources.DownloadMediaFile(ctx, dlURL, scopedMediaName(m.ID, m.Name), bearer, s.workspace.SourceMediaDir(taskID))
	} else {
		dlErr = errors.New("need fresh signed URL")
	}
	// Refresh temporary signed OSS URL via Yunxiao MCP when cookie-gated OR when direct OSS link expired!
	if dlErr != nil && m.Source == "yunxiao" && strings.TrimSpace(m.RemoteID) != "" {
		if freshURL, freshName, rErr := sources.ResolveYunxiaoFileURL(ctx, cfg, *t, m.RemoteID); rErr == nil && freshURL != "" {
			if freshName != "" {
				m.Name = freshName
			}
			m.RemoteURL = freshURL
			localPath, sz, mt, dlErr = sources.DownloadMediaFile(ctx, freshURL, scopedMediaName(m.ID, m.Name), "", s.workspace.SourceMediaDir(taskID))
		} else if rErr != nil {
			dlErr = rErr
		}
	}
	if dlErr != nil {
		return m, dlErr
	}
	m.LocalPath = localPath
	if sz > 0 {
		m.SizeBytes = sz
	}
	if mt != "" {
		m.MimeType = mt
	}
	mCanon := sources.CanonicalDingTalkMediaKey(m.RemoteID)
	_, _ = s.store.UpdateTaskQuiet(ctx, taskID, func(cur *domain.Task) (bool, error) {
		for i := range cur.SourceMedia {
			if cur.SourceMedia[i].ID == m.ID ||
				(m.RemoteID != "" && (cur.SourceMedia[i].RemoteID == m.RemoteID || (mCanon != "" && sources.CanonicalDingTalkMediaKey(cur.SourceMedia[i].RemoteID) == mCanon))) {
				cur.SourceMedia[i] = m
				return true, nil
			}
		}
		if autoCreated {
			cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, []domain.SourceMedia{m})
			return true, nil
		}
		return false, nil
	})
	if strings.TrimSpace(m.BlobSHA256) == "" && s.getBlobUploadFn() != nil {
		s.uploadSourceMediaBlobAsync(taskID, m)
	}
	return m, nil
}

// PreviewSourceMedia downloads an image attachment (if not cached) and returns a fast thumbnail (thumb=true) or full-res data URL.
func (s *Scheduler) PreviewSourceMedia(ctx context.Context, taskID, mediaID string, thumb bool) (map[string]string, error) {
	return s.PreviewSourceMediaWithHint(ctx, taskID, mediaID, thumb, SourceMediaLookupHint{})
}

// PreviewSourceMediaWithHint downloads/hydrates an image attachment using optional cross-device lookup hints
// and returns a fast thumbnail (thumb=true) or full-res data URL.
func (s *Scheduler) PreviewSourceMediaWithHint(ctx context.Context, taskID, mediaID string, thumb bool, hint SourceMediaLookupHint) (map[string]string, error) {
	m, err := s.EnsureSourceMediaLocalWithHint(ctx, taskID, mediaID, hint)
	if err != nil {
		return nil, err
	}
	var dataURL string
	if thumb {
		dataURL, err = s.workspace.ReadImageThumbnailFromPath(m.LocalPath, m.MimeType, 960)
	} else {
		dataURL, err = s.workspace.ReadImagePreviewFromPath(m.LocalPath, m.MimeType)
	}
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"dataUrl":   dataURL,
		"localPath": m.LocalPath,
		"name":      m.Name,
		"mimeType":  m.MimeType,
	}, nil
}

// PreviewInlineURL resolves & caches an inline image URL embedded in description/comments/markdown
// (including Yunxiao fileIdentifier=, DingTalk media, and standalone HTTP/HTTPS images via desktop proxy).
func (s *Scheduler) PreviewInlineURL(ctx context.Context, taskID, rawURL string, thumb bool) (map[string]string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("图片链接为空")
	}
	isHTTP := strings.HasPrefix(strings.ToLower(rawURL), "http://") || strings.HasPrefix(strings.ToLower(rawURL), "https://")
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		if isHTTP {
			return s.fetchStandaloneInlineImageURL(ctx, rawURL, thumb)
		}
		return nil, errors.New("任务不存在")
	}
	rid := sources.ExtractYunxiaoFileID(rawURL)
	if rid == "" && strings.HasPrefix(rawURL, "dingtalk-media://") {
		rawSpec := strings.TrimSpace(strings.TrimPrefix(rawURL, "dingtalk-media://"))
		if parts := strings.SplitN(rawSpec, ":", 2); len(parts) == 2 && (parts[0] == "mediaId" || parts[0] == "fileId") {
			rid = parts[1]
		} else {
			rid = rawSpec
		}
	}
	// Reuse existing matching SourceMedia record if already tracked (exact ID/URL, canonical DingTalk key, or filename containing stripped resourceId)
	cleanRid := strings.TrimLeft(rid, "@$")
	ridCanon := sources.CanonicalDingTalkMediaKey(rid)
	for _, m := range t.SourceMedia {
		if (rid != "" && (m.RemoteID == rid || m.ID == rid)) ||
			(ridCanon != "" && m.RemoteID != "" && sources.CanonicalDingTalkMediaKey(m.RemoteID) == ridCanon) ||
			strings.EqualFold(strings.TrimSpace(m.RemoteURL), rawURL) ||
			(cleanRid != "" && len(cleanRid) >= 12 && strings.Contains(m.Name, cleanRid)) {
			if out, pErr := s.PreviewSourceMedia(ctx, taskID, m.ID, thumb); pErr == nil {
				return out, nil
			}
			break
		}
	}
	// Register an inline-only SourceMedia record on the fly so it caches cleanly without cluttering standalone attachments
	newID := "inl_" + uuid.NewString()[:8]
	srcName := string(t.Source)
	if t.Source == domain.SourceDingTalkDida {
		srcName = "dingtalk"
	}
	item := domain.SourceMedia{
		ID:        newID,
		Name:      "inline-image.png",
		Kind:      "image",
		Source:    srcName,
		RemoteID:  rid,
		RemoteURL: rawURL,
		Inline:    true,
	}
	_, _ = s.store.UpdateTaskQuiet(ctx, taskID, func(cur *domain.Task) (bool, error) {
		cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, []domain.SourceMedia{item})
		return true, nil
	})
	res, pErr := s.PreviewSourceMedia(ctx, taskID, newID, thumb)
	if pErr != nil && isHTTP {
		return s.fetchStandaloneInlineImageURL(ctx, rawURL, thumb)
	}
	return res, pErr
}

var errBlockedInlineImageTarget = errors.New("图片目标地址被安全策略拦截（禁止访问本机回环、链路本地、云元数据、组播或未指定地址）")

func isBlockedInlineImageAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	return addr.IsLoopback() ||
		addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast()
}

func isBlockedInlineImageIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isBlockedInlineImageAddr(addr)
}

func validateInlineImageURL(u *url.URL) error {
	if u == nil {
		return errors.New("无效的图片地址")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return errors.New("无效的图片地址")
	}
	host := strings.TrimSpace(u.Hostname())
	if strings.TrimSpace(u.Host) == "" || host == "" {
		return errors.New("无效的图片地址")
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return errBlockedInlineImageTarget
	}
	if addr, err := netip.ParseAddr(host); err == nil && isBlockedInlineImageAddr(addr) {
		return errBlockedInlineImageTarget
	}
	return nil
}

func inlineImageSafeDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, addr string, _ syscall.RawConn) error {
			h, _, sErr := net.SplitHostPort(addr)
			if sErr != nil {
				return sErr
			}
			parsed, pErr := netip.ParseAddr(h)
			if pErr != nil || isBlockedInlineImageAddr(parsed) {
				return errBlockedInlineImageTarget
			}
			return nil
		},
	}
	if addr, pErr := netip.ParseAddr(host); pErr == nil {
		if isBlockedInlineImageAddr(addr) {
			return nil, errBlockedInlineImageTarget
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("无法解析图片主机地址：%s", host)
	}
	for _, ipAddr := range ips {
		if isBlockedInlineImageIP(ipAddr.IP) {
			return nil, errBlockedInlineImageTarget
		}
	}
	var lastErr error
	for _, ipAddr := range ips {
		targetHost := ipAddr.IP.String()
		if ipAddr.Zone != "" {
			targetHost += "%" + ipAddr.Zone
		}
		conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(targetHost, port))
		if dErr == nil {
			return conn, nil
		}
		lastErr = dErr
	}
	return nil, lastErr
}

func inlineImageCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 5 {
		return errors.New("远端图片重定向次数过多")
	}
	return validateInlineImageURL(req.URL)
}

func newInlineImageHTTPClient() *http.Client {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.DialContext = inlineImageSafeDialContext
	return &http.Client{
		Timeout:       15 * time.Second,
		Transport:     tr,
		CheckRedirect: inlineImageCheckRedirect,
	}
}

var inlineImageHTTPClient = newInlineImageHTTPClient()

func sniffInlineImageMIME(head []byte) string {
	if len(head) == 0 {
		return ""
	}
	sniff := strings.TrimSpace(strings.Split(http.DetectContentType(head), ";")[0])
	if strings.HasPrefix(strings.ToLower(sniff), "image/") {
		return sniff
	}
	if strings.Contains(strings.ToLower(string(head[:min(512, len(head))])), "<svg") {
		return "image/svg+xml"
	}
	return ""
}

// SetInlineImageHTTPClient overrides the HTTP client used by fetchStandaloneInlineImageURL (intended for tests).
// Passing nil restores the default SSRF-guarded shared client.
func (s *Scheduler) SetInlineImageHTTPClient(c *http.Client) {
	if s == nil {
		return
	}
	s.inlineImageClient = c
}

func (s *Scheduler) fetchStandaloneInlineImageURL(ctx context.Context, rawURL string, thumb bool) (map[string]string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, errors.New("无效的图片地址")
	}
	client := s.inlineImageClient
	if client == nil {
		if vErr := validateInlineImageURL(u); vErr != nil {
			return nil, vErr
		}
		client = inlineImageHTTPClient
	} else {
		scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
		if (scheme != "http" && scheme != "https") || strings.TrimSpace(u.Host) == "" || strings.TrimSpace(u.Hostname()) == "" {
			return nil, errors.New("无效的图片地址")
		}
	}
	sum := sha1.Sum([]byte(rawURL))
	cacheDir := filepath.Join(s.store.RootDir(), "thumb-cache")
	_ = os.MkdirAll(cacheDir, 0o755)
	ext := strings.ToLower(filepath.Ext(u.Path))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".svg", ".ico", ".avif":
	default:
		ext = ".img"
	}
	localPath := filepath.Join(cacheDir, "url_"+hex.EncodeToString(sum[:8])+ext)
	mt := strings.TrimSpace(strings.Split(mime.TypeByExtension(ext), ";")[0])
	if _, statErr := os.Stat(localPath); statErr != nil {
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		req, rErr := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
		if rErr != nil {
			return nil, rErr
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) StarHelm/1.0")
		req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
		resp, dErr := client.Do(req)
		if dErr != nil {
			return nil, fmt.Errorf("桌面端拉取远端图片失败: %w", dErr)
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("远端图片返回状态码 %d", resp.StatusCode)
		}
		data, rdErr := io.ReadAll(io.LimitReader(resp.Body, 15*1024*1024+1))
		if rdErr != nil {
			return nil, rdErr
		}
		if len(data) == 0 || len(data) > 15*1024*1024 {
			return nil, errors.New("远端图片为空或超过 15MB 限制")
		}
		if ct := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]); strings.HasPrefix(strings.ToLower(ct), "image/") {
			mt = ct
		} else if sniffed := sniffInlineImageMIME(data); sniffed != "" {
			mt = sniffed
		}
		if mt == "" {
			mt = "image/png"
		}
		if wErr := writeBytesAtomically(cacheDir, localPath, data); wErr != nil {
			return nil, wErr
		}
	} else if mt == "" {
		if f, fErr := os.Open(localPath); fErr == nil {
			var head [512]byte
			n, _ := io.ReadFull(f, head[:])
			_ = f.Close()
			if sniffed := sniffInlineImageMIME(head[:n]); sniffed != "" {
				mt = sniffed
			}
		}
	}
	if mt == "" {
		mt = "image/png"
	}
	var dataURL string
	if thumb && mt != "image/svg+xml" && mt != "image/gif" {
		dataURL, err = s.workspace.ReadImageThumbnailFromPath(localPath, mt, 1080)
	} else {
		dataURL, err = s.workspace.ReadImagePreviewFromPath(localPath, mt)
	}
	if err != nil {
		return nil, err
	}
	name := filepath.Base(u.Path)
	if name == "" || name == "/" || name == "." {
		name = "remote-image"
	}
	return map[string]string{
		"dataUrl":   dataURL,
		"localPath": localPath,
		"name":      name,
		"mimeType":  mt,
	}, nil
}

// AddTaskComment appends a comment/remark locally and posts it directly to Dida365 or Yunxiao when applicable.
func (s *Scheduler) AddTaskComment(ctx context.Context, taskID, content string) (domain.TaskComment, error) {
	return s.AddTaskCommentWithReply(ctx, taskID, content, "", "", "")
}

// AddTaskCommentWithReply posts a new comment or a quoted reply to an existing comment.
func (s *Scheduler) AddTaskCommentWithReply(ctx context.Context, taskID, content, replyToID, replyToAuthor, replyToSnippet string) (domain.TaskComment, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return domain.TaskComment{}, errors.New("评论或备注内容不能为空")
	}
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return domain.TaskComment{}, errors.New("任务不存在")
	}
	finalContent := content
	replyToAuthor = strings.TrimSpace(replyToAuthor)
	replyToSnippet = strings.TrimSpace(replyToSnippet)
	if replyToAuthor != "" {
		snip := strings.ReplaceAll(replyToSnippet, "\r", " ")
		snip = strings.ReplaceAll(snip, "\n", " ")
		if rs := []rune(snip); len(rs) > 64 {
			snip = string(rs[:64]) + "…"
		}
		if t.Source == domain.SourceYunxiao || t.Source == domain.SourceLocal {
			mention := "@" + replyToAuthor
			if replyToAuthor == "我" {
				mention = "我"
			}
			if snip != "" {
				finalContent = fmt.Sprintf("> 回复 %s：%s\n\n%s", mention, snip, content)
			} else {
				finalContent = fmt.Sprintf("> 回复 %s\n\n%s", mention, content)
			}
		} else {
			if snip != "" {
				finalContent = fmt.Sprintf("回复 @%s「%s」：\n%s", replyToAuthor, snip, content)
			} else {
				finalContent = fmt.Sprintf("回复 @%s：%s", replyToAuthor, content)
			}
		}
	}

	cfg, _ := s.store.LoadSettings(ctx)
	nowTime := time.Now()
	var comment domain.TaskComment
	if t.Source == domain.SourceLocal || t.ExternalID == "" || sources.IsPureNativeDingTalk(*t) {
		comment = domain.TaskComment{
			ID:            "loc_c_" + uuid.NewString()[:8],
			Author:        "我",
			Content:       finalContent,
			CreatedAt:     nowTime.Local().Format("01-02 15:04"),
			CreatedAtMs:   nowTime.UnixMilli(),
			Source:        "local",
			IsMine:        true,
			ReplyToID:     strings.TrimSpace(replyToID),
			ReplyToAuthor: replyToAuthor,
		}
	} else {
		taskSyncKey := taskCanonicalSyncKey(*t)
		wbKey := "comment_wb:" + taskSyncKey + ":" + syncShortHash(finalContent)
		const commentDedupWindow = 2 * time.Minute
		findExistingComment := func() domain.TaskComment {
			for _, existing := range t.Comments {
				if strings.TrimSpace(existing.Content) == finalContent {
					return existing
				}
			}
			return domain.TaskComment{
				ID:            "dup_c_" + syncShortHash(wbKey),
				Author:        "我",
				Content:       finalContent,
				CreatedAt:     nowTime.Local().Format("01-02 15:04"),
				CreatedAtMs:   nowTime.UnixMilli(),
				Source:        string(t.Source),
				IsMine:        true,
				ReplyToID:     strings.TrimSpace(replyToID),
				ReplyToAuthor: replyToAuthor,
			}
		}
		releaseLease, won := s.acquireShortSyncLease(ctx, "comment_wb:"+taskSyncKey, 30*time.Second)
		if !won {
			if s.store != nil {
				if already, hErr := s.store.HasRecentWritebackKey(ctx, wbKey, commentDedupWindow); hErr == nil && already {
					return findExistingComment(), nil
				}
			}
			return domain.TaskComment{}, errors.New("另一台主机正在同步发表该任务的评论，请稍后重试")
		}
		defer releaseLease()
		if s.store != nil {
			if already, hErr := s.store.HasRecentWritebackKey(ctx, wbKey, commentDedupWindow); hErr == nil && already {
				return findExistingComment(), nil
			}
		}
		var rErr error
		comment, rErr = s.syncer.AddRemoteComment(ctx, cfg, *t, finalContent)
		if rErr != nil {
			return domain.TaskComment{}, rErr
		}
		if s.store != nil {
			_ = s.store.RecordWritebackSuccess(ctx, wbKey, t.ID, t.Source, t.ExternalID, finalContent)
		}
		if comment.CreatedAtMs == 0 {
			comment.CreatedAtMs = nowTime.UnixMilli()
		}
		comment.IsMine = true
		comment.ReplyToID = strings.TrimSpace(replyToID)
		comment.ReplyToAuthor = replyToAuthor
	}
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		cur.Comments = append([]domain.TaskComment{comment}, cur.Comments...)
		if strings.HasPrefix(content, "【进展】") {
			cur.LatestProgress = content
		}
		return true, nil
	})
	s.emit("state:changed", nil)
	return comment, nil
}

// EditTaskComment edits an existing comment in place locally and on the remote platform.
func (s *Scheduler) EditTaskComment(ctx context.Context, taskID, commentID, newContent string) (domain.TaskComment, bool, string, error) {
	newContent = strings.TrimSpace(newContent)
	commentID = strings.TrimSpace(commentID)
	if newContent == "" || commentID == "" {
		return domain.TaskComment{}, false, "", errors.New("评论 ID 或内容不能为空")
	}
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return domain.TaskComment{}, false, "", errors.New("任务不存在")
	}
	cfg, _ := s.store.LoadSettings(ctx)

	var updated domain.TaskComment
	var remoteSynced bool
	var notice string

	if t.Source == domain.SourceLocal || t.ExternalID == "" {
		updated = domain.TaskComment{
			ID:        commentID,
			Author:    "我",
			Content:   newContent,
			CreatedAt: time.Now().Local().Format("01-02 15:04"),
			Source:    "local",
			IsMine:    true,
			Edited:    true,
		}
		remoteSynced = true
	} else {
		var rErr error
		updated, remoteSynced, notice, rErr = s.syncer.UpdateRemoteComment(ctx, cfg, *t, commentID, newContent)
		if rErr != nil {
			return domain.TaskComment{}, false, "", rErr
		}
	}

	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		found := false
		for i := range cur.Comments {
			if cur.Comments[i].ID == commentID {
				if updated.ID != "" {
					cur.Comments[i].ID = updated.ID
				}
				cur.Comments[i].Content = updated.Content
				cur.Comments[i].Edited = true
				cur.Comments[i].IsMine = true
				updated = cur.Comments[i]
				found = true
				break
			}
		}
		if !found {
			cur.Comments = append(cur.Comments, updated)
		}
		return true, nil
	})
	s.emit("state:changed", nil)
	return updated, remoteSynced, notice, nil
}

// DeleteTaskComment deletes an existing comment locally and on the remote platform when supported.
func (s *Scheduler) DeleteTaskComment(ctx context.Context, taskID, commentID string) (bool, string, error) {
	commentID = strings.TrimSpace(commentID)
	if commentID == "" {
		return false, "", errors.New("评论 ID 不能为空")
	}
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return false, "", errors.New("任务不存在")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	remoteSynced := true
	notice := ""
	if t.Source != domain.SourceLocal && t.ExternalID != "" {
		var rErr error
		remoteSynced, notice, rErr = s.syncer.DeleteRemoteComment(ctx, cfg, *t, commentID)
		if rErr != nil {
			return false, "", rErr
		}
	}
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		next := make([]domain.TaskComment, 0, len(cur.Comments))
		for _, c := range cur.Comments {
			if c.ID != commentID {
				next = append(next, c)
			}
		}
		cur.Comments = next
		return true, nil
	})
	s.emit("state:changed", nil)
	return remoteSynced, notice, nil
}

func isCancelledSourceStatus(stKey, name string) bool {
	s := strings.TrimSpace(name)
	switch stKey {
	case "abandoned", "cancelled", "canceled", "rejected":
		return true
	}
	for _, kw := range []string{"已放弃", "已取消", "已拒绝", "暂不修复", "无需修复", "不予解决", "重复缺陷", "无法重现"} {
		if s == kw {
			return true
		}
	}
	return false
}

func isDoneSourceStatus(stKey, name string) bool {
	s := strings.TrimSpace(name)
	switch stKey {
	case "completed", "done", "closed", "resolved", "fixed":
		return true
	}
	for _, kw := range []string{"已修复", "待验证", "已解决", "开发完成", "已完成", "已关闭", "已验收", "已发布", "已上线"} {
		if s == kw {
			return true
		}
	}
	return false
}

// ReconcileTerminalSourceInboxTasks heals Dida365 / DingTalk-Dida inbox tasks whose SourceStatusID
// or SourceStatus is already terminal ("done"/"completed"/"已完成") — e.g., after a legacy split-key
// CRDT sync divergence — by transitioning them cleanly to StatusDone.
func (s *Scheduler) ReconcileTerminalSourceInboxTasks(ctx context.Context) int {
	if s == nil || s.store == nil {
		return 0
	}
	inboxTasks, err := listTasksByStatusesFast(ctx, s.store, domain.StatusInbox)
	if err != nil || len(inboxTasks) == 0 {
		return 0
	}
	healed := 0
	now := time.Now().UTC()
	for _, t := range inboxTasks {
		if t.Status != domain.StatusInbox {
			continue
		}
		if t.Source != domain.SourceDida && t.Source != domain.SourceDingTalkDida {
			continue
		}
		stKey := strings.ToLower(strings.TrimSpace(t.SourceStatusID))
		if stKey == "" {
			stKey = strings.ToLower(strings.TrimSpace(t.SourceStatus))
		}
		if !isDoneSourceStatus(stKey, t.SourceStatus) {
			continue
		}
		changed := false
		_, uErr := s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusInbox {
				return false, nil
			}
			curKey := strings.ToLower(strings.TrimSpace(cur.SourceStatusID))
			if curKey == "" {
				curKey = strings.ToLower(strings.TrimSpace(cur.SourceStatus))
			}
			if !isDoneSourceStatus(curKey, cur.SourceStatus) {
				return false, nil
			}
			freezeElapsed(cur, now)
			recordTerminalTransition(cur, domain.StatusDone, now)
			cur.Pinned = false
			changed = true
			return true, nil
		})
		if uErr == nil && changed {
			healed++
		}
	}
	if healed > 0 {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	return healed
}

// CloseTask marks a task done/closed directly inside StarHelm and optionally closes it on Dida365/Yunxiao.
func (s *Scheduler) CloseTask(ctx context.Context, taskID, note string, syncRemote bool) error {
	return s.CloseTaskWithStatus(ctx, taskID, note, syncRemote, "", "")
}

// CloseTaskWithStatus completes or transitions a task locally and optionally syncs the chosen target status to Dida365/Yunxiao.
func (s *Scheduler) CloseTaskWithStatus(ctx context.Context, taskID, note string, syncRemote bool, targetStatusID, targetStatusName string) error {
	return s.closeTaskWithStatus(ctx, taskID, note, syncRemote, targetStatusID, targetStatusName, false, nil, false, nil)
}

// CloseTaskWithSubtasks completes or transitions a batch task and applies the chosen completion selection to its child subtasks.
// When hasSelection is true, checked subtask IDs follow the final status (and remote close), while unchecked subtasks return to StatusInbox.
func (s *Scheduler) CloseTaskWithSubtasks(ctx context.Context, taskID, note string, syncRemote bool, targetStatusID, targetStatusName string, selectedSubtaskIDs []string, hasSelection bool) error {
	return s.closeTaskWithStatus(ctx, taskID, note, syncRemote, targetStatusID, targetStatusName, false, selectedSubtaskIDs, hasSelection, nil)
}

// CloseTaskWithSubtaskStatuses completes or transitions a batch task with optional per-subtask target status overrides.
func (s *Scheduler) CloseTaskWithSubtaskStatuses(ctx context.Context, taskID, note string, syncRemote bool, targetStatusID, targetStatusName string, selectedSubtaskIDs []string, hasSelection bool, subtaskStatuses []domain.SubtaskTargetStatus) error {
	return s.closeTaskWithStatus(ctx, taskID, note, syncRemote, targetStatusID, targetStatusName, false, selectedSubtaskIDs, hasSelection, subtaskStatusMap(subtaskStatuses))
}

func subtaskStatusMap(list []domain.SubtaskTargetStatus) map[string]domain.SubtaskTargetStatus {
	if len(list) == 0 {
		return nil
	}
	m := make(map[string]domain.SubtaskTargetStatus, len(list))
	for _, item := range list {
		if tid := strings.TrimSpace(item.TaskID); tid != "" {
			m[tid] = domain.SubtaskTargetStatus{
				TaskID:     tid,
				StatusID:   strings.TrimSpace(item.StatusID),
				StatusName: strings.TrimSpace(item.StatusName),
			}
		}
	}
	return m
}

// CloseTasksBatchWithStatus transitions multiple tasks in one batch, emitting sound/tray/UI refresh once at the end.
func (s *Scheduler) CloseTasksBatchWithStatus(ctx context.Context, taskIDs []string, note string, syncRemote bool, targetStatusID, targetStatusName string) (int, []string) {
	succeeded := 0
	var errs []string
	for _, tid := range taskIDs {
		tid = strings.TrimSpace(tid)
		if tid == "" {
			continue
		}
		tCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		err := s.closeTaskWithStatus(tCtx, tid, note, syncRemote, targetStatusID, targetStatusName, true, nil, false, nil)
		cancel()
		if err != nil {
			errs = append(errs, err.Error())
		} else {
			succeeded++
		}
	}
	if succeeded > 0 {
		s.playSoundForEvent(ctx, "completed")
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	return succeeded, errs
}

func (s *Scheduler) closeTaskWithStatus(ctx context.Context, taskID, note string, syncRemote bool, targetStatusID, targetStatusName string, quiet bool, selectedSubtaskIDs []string, hasSelection bool, subtaskOverrides map[string]domain.SubtaskTargetStatus) error {
	s.stopAdoptedWatcher(taskID)
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return errors.New("任务不存在")
	}
	note = strings.TrimSpace(note)
	resID := strings.TrimSpace(targetStatusID)
	resName := strings.TrimSpace(targetStatusName)
	if ov, ok := subtaskOverrides[taskID]; ok && (ov.StatusID != "" || ov.StatusName != "") {
		resID = strings.TrimSpace(ov.StatusID)
		resName = strings.TrimSpace(ov.StatusName)
	}

	// Pure native-dws DingTalk tasks have no Dida365 project; skip remote Dida close cleanly instead of failing.
	isBatch := len(t.Subtasks) > 0
	if isBatch && hasSelection && hasHostSubtask(t.Subtasks, t.ID) && !selectionContainsID(selectedSubtaskIDs, t.ID) {
		return errors.New("主任务承载当前会话，需随本次完结一并勾选；若暂不完结附加子项可取消勾选其他子项")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	canSyncRemote := !isBatch && syncRemote && s.syncer.WillSyncRemoteTask(cfg, *t)
	if canSyncRemote {
		rID, rName, cErr := s.closeRemoteTaskGuarded(ctx, cfg, *t, note, resID, resName)
		if cErr != nil {
			return cErr
		}
		if rID != "" {
			resID = rID
		}
		if rName != "" {
			resName = rName
		}
	}
	targetSt := domain.StatusDone
	if isCancelledSourceStatus(strings.ToLower(strings.TrimSpace(resID)), resName) {
		targetSt = domain.StatusCancelled
	}
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if len(cur.Subtasks) > 0 && hasSelection && hasHostSubtask(cur.Subtasks, cur.ID) && !selectionContainsID(selectedSubtaskIDs, cur.ID) {
			return false, errors.New("主任务承载当前会话，需随本次完结一并勾选；若暂不完结附加子项可取消勾选其他子项")
		}
		nowDone := time.Now().UTC()
		freezeElapsed(cur, nowDone)
		recordTerminalTransition(cur, targetSt, nowDone)
		if resName != "" {
			cur.Phase = "已流转：" + resName
		} else if targetSt == domain.StatusCancelled {
			cur.Phase = "已取消"
		} else {
			cur.Phase = "已手动完成"
		}
		if canSyncRemote || cur.Source == domain.SourceLocal {
			if resID != "" {
				cur.SourceStatusID = resID
			}
			if resName != "" {
				cur.SourceStatus = resName
			} else if cur.Source == domain.SourceDida || cur.Source == domain.SourceDingTalkDida {
				cur.SourceStatusID = "completed"
				cur.SourceStatus = "已完成"
			} else if cur.Source == domain.SourceYunxiao {
				if cur.SourceStatus == "" {
					cur.SourceStatus = "已修复"
				}
			} else {
				cur.SourceStatusID = "done"
				cur.SourceStatus = "已完成"
			}
		}
		if note != "" {
			nowC := time.Now()
			cur.Comments = append([]domain.TaskComment{{
				ID:          "close_" + uuid.NewString()[:8],
				Author:      "我",
				Content:     note,
				CreatedAt:   nowC.Local().Format("01-02 15:04"),
				CreatedAtMs: nowC.UnixMilli(),
				Source:      string(cur.Source),
				IsMine:      true,
			}}, cur.Comments...)
			cur.WritebackDraft = note
		}
		if canSyncRemote {
			cur.WritebackStatus = domain.WritebackSucceeded
		} else if !isBatch && (cur.Source == domain.SourceDida || cur.Source == domain.SourceDingTalkDida) {
			cur.WritebackStatus = domain.WritebackNone
		}
		cur.SourceChanged = false
		cur.SourceUpdateMsg = ""
		cur.Pinned = false
		if targetSt == domain.StatusDone && cur.Release != nil && cur.Release.Stage == domain.ReleaseStagePendingProd && cur.Release.Blocked {
			cur.Release.Blocked = false
			cur.Release.BlockedReason = ""
			cur.Release.UpdatedAt = nowDone
		}
		if targetSt == domain.StatusDone || targetSt == domain.StatusCancelled {
			reconcileReleasePipelineOnTaskIdleLocked(cur, nowDone)
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	taskSnap := *t
	if updated != nil {
		taskSnap = *updated
	}
	// Once a task is completed/closed in StarHelm, stop active runner process trees (Claude/Agy/Orca/T3Code)
	// and close any desktop session tab opened for this task.
	s.releaseTaskLease(ctx, taskID)
	s.publishTaskRunProjection(ctx, taskSnap, "", "")
	s.closeDesktopSessionForTask(ctx, taskSnap)
	if t.Status.OccupiesSlot() {
		s.PromoteQueue(ctx)
	}

	// Batch task: propagate final status (and optional remote Dida/Yunxiao close) to selected merged child subtasks,
	// and cleanly return any unchecked subtasks back to StatusInbox. Check post-tx taskSnap.Subtasks so concurrently appended children are never orphaned.
	var batchErr error
	if len(taskSnap.Subtasks) > 0 {
		cfg, _ := s.store.LoadSettings(ctx)
		_, subErrs := s.finalizeBatchSubtasks(ctx, cfg, taskSnap, targetSt, syncRemote, true, note, resID, resName, selectedSubtaskIDs, hasSelection, subtaskOverrides)
		if len(subErrs) > 0 {
			batchErr = errors.New(strings.Join(subErrs, "；"))
		}
	}
	if updated != nil && (updated.Status == domain.StatusDone || updated.Status == domain.StatusCancelled) {
		indexTaskID := updated.ID
		go func() {
			fCtx, fCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer fCancel()
			_ = s.store.IndexTaskScreenFTS(fCtx, indexTaskID)
		}()
		s.DismissSplitJob(updated.ID)
		s.tryUnblockParentBatchReleases(ctx, updated.ID)
		go s.notifySplitParentsOnChildDone(context.Background(), updated.ID, updated.ExternalID, updated.SourceStatus)
		if updated.Status == domain.StatusDone {
			s.uploadTaskScreenAndStepsAsync(updated.ID)
		}
	}
	if !quiet {
		if !isAutomationTaskID(taskID) {
			s.playSoundForEvent(ctx, "completed")
		}
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	if targetSt == domain.StatusDone {
		go s.TriggerDependentTasks(withExplicitLocalDepTrigger(context.Background()), taskID)
	}
	return batchErr
}

// finalizeBatchSubtasks propagates a batch task's terminal status (StatusDone / StatusCancelled)
// to selected merged original subtasks both locally and (when syncRemote is true) in their remote source (Dida365 / Yunxiao).
// When hasSelection is true, unchecked subtasks are cleanly returned to StatusInbox with ParentBatchID cleared.
func (s *Scheduler) finalizeBatchSubtasks(
	ctx context.Context,
	cfg domain.AppSettings,
	batch domain.Task,
	targetStatus domain.TaskStatus,
	syncRemote bool,
	useCloseAPI bool,
	note string,
	targetStatusID string,
	targetStatusName string,
	selectedSubtaskIDs []string,
	hasSelection bool,
	subtaskOverrides map[string]domain.SubtaskTargetStatus,
) (hints []string, errs []string) {
	if len(batch.Subtasks) == 0 {
		return nil, nil
	}
	note = strings.TrimSpace(note)
	nowDone := time.Now().UTC()
	wroteAny := false
	doneIdx := map[int]bool{}
	selectedSet := map[string]bool{}
	if hasSelection {
		for _, id := range selectedSubtaskIDs {
			if trimmed := strings.TrimSpace(id); trimmed != "" {
				selectedSet[trimmed] = true
			}
		}
	}

	var (
		hostRemoteUpdated bool
		hostResID         string
		hostResName       string
		hostWBKey         string
	)
	for i := range batch.Subtasks {
		subID := strings.TrimSpace(batch.Subtasks[i].TaskID)
		isHost := batch.Subtasks[i].IsHost || subID == batch.ID
		checked := !hasSelection || selectedSet[subID]
		if isHost {
			if !checked {
				continue
			}
			rID := strings.TrimSpace(targetStatusID)
			rName := strings.TrimSpace(targetStatusName)
			if ov, ok := subtaskOverrides[subID]; ok && (ov.StatusID != "" || ov.StatusName != "") {
				rID = strings.TrimSpace(ov.StatusID)
				rName = strings.TrimSpace(ov.StatusName)
			}
			hostResID = rID
			hostResName = rName
			canRemoteHost := !batch.Subtasks[i].Done && syncRemote && batch.Source != domain.SourceLocal && batch.ExternalID != "" && !sources.IsPureNativeDingTalk(batch) &&
				s.syncer.WillSyncRemoteTask(cfg, batch) &&
				batch.WritebackStatus != domain.WritebackSucceeded
			if canRemoteHost {
				wroteAny = true
				hostRemoteUpdated = true
				hostWBKey = batch.WritebackKey
				if hostWBKey == "" {
					hostWBKey = taskCanonicalSyncKey(batch)
				}
				hostCopy := batch
				hostCopy.WritebackKey = hostWBKey
				var hint string
				var wbErr error
				if useCloseAPI {
					var cID, cName string
					cID, cName, wbErr = s.closeRemoteTaskGuarded(ctx, cfg, hostCopy, note, rID, rName)
					if cID != "" {
						rID = cID
					}
					if cName != "" {
						rName = cName
					}
				} else {
					var cID, cName string
					cID, cName, hint, wbErr = s.syncer.WritebackWithStatus(ctx, cfg, hostCopy, note, rID, rName)
					if cID != "" {
						rID = cID
					}
					if cName != "" {
						rName = cName
					}
				}
				hostResID = rID
				hostResName = rName
				if wbErr != nil {
					errs = append(errs, fmt.Sprintf("%s: %v", batch.Title, wbErr))
				} else {
					doneIdx[i] = true
					if hint != "" {
						hints = append(hints, hint)
					}
				}
			} else {
				doneIdx[i] = true
			}
			continue
		}
		sub, sErr := s.store.GetTask(ctx, subID)
		if !checked {
			if sErr == nil && sub != nil && sub.ParentBatchID == batch.ID {
				_, _ = s.store.UpdateTask(ctx, sub.ID, func(cur *domain.Task) (bool, error) {
					if cur.ParentBatchID != batch.ID {
						return false, nil
					}
					cur.Status = domain.StatusInbox
					cur.ParentBatchID = ""
					cur.Phase = ""
					cur.CompletedAt = nil
					cur.Pinned = false
					return true, nil
				})
			}
			continue
		}
		if sErr != nil || sub == nil {
			doneIdx[i] = true
			continue
		}
		// Never clobber a subtask that was already detached/returned to inbox or is running independently!
		if sub.ParentBatchID != batch.ID {
			continue
		}
		canRemote := syncRemote && sub.Source != domain.SourceLocal && sub.ExternalID != "" && !sources.IsPureNativeDingTalk(*sub) &&
			s.syncer.WillSyncRemoteTask(cfg, *sub) &&
			sub.WritebackStatus != domain.WritebackSucceeded

		var (
			rID   = strings.TrimSpace(targetStatusID)
			rName = strings.TrimSpace(targetStatusName)
			hint  string
			wbErr error
		)
		if ov, ok := subtaskOverrides[subID]; ok && (ov.StatusID != "" || ov.StatusName != "") {
			rID = strings.TrimSpace(ov.StatusID)
			rName = strings.TrimSpace(ov.StatusName)
		}
		subTargetStatus := targetStatus
		if rID != "" || rName != "" {
			if isCancelledSourceStatus(strings.ToLower(rID), rName) {
				subTargetStatus = domain.StatusCancelled
			} else {
				subTargetStatus = domain.StatusDone
			}
		}
		if canRemote {
			wroteAny = true
			if sub.WritebackKey == "" {
				sub.WritebackKey = taskCanonicalSyncKey(*sub)
			}
			if useCloseAPI {
				var cID, cName string
				cID, cName, wbErr = s.closeRemoteTaskGuarded(ctx, cfg, *sub, note, rID, rName)
				if cID != "" {
					rID = cID
				}
				if cName != "" {
					rName = cName
				}
			} else {
				var cID, cName string
				cID, cName, hint, wbErr = s.syncer.WritebackWithStatus(ctx, cfg, *sub, note, rID, rName)
				if cID != "" {
					rID = cID
				}
				if cName != "" {
					rName = cName
				}
			}
		}

		_, _ = s.store.UpdateTask(ctx, sub.ID, func(cur *domain.Task) (bool, error) {
			freezeElapsed(cur, nowDone)
			cur.Status = subTargetStatus
			cur.Pinned = false
			if subTargetStatus == domain.StatusDone && cur.CompletedAt == nil {
				cur.CompletedAt = &nowDone
			}
			if rName != "" {
				cur.Phase = "已随批处理流转：" + rName
			} else if subTargetStatus == domain.StatusCancelled {
				cur.Phase = "已随批处理取消"
			} else {
				cur.Phase = "已随批处理完成"
			}
			if (canRemote && wbErr == nil) || cur.Source == domain.SourceLocal {
				if rID != "" {
					cur.SourceStatusID = rID
				}
				if rName != "" {
					cur.SourceStatus = rName
				} else if subTargetStatus == domain.StatusCancelled {
					cur.SourceStatusID = "cancelled"
					cur.SourceStatus = "已取消"
				} else if cur.Source == domain.SourceDida || cur.Source == domain.SourceDingTalkDida {
					cur.SourceStatusID = "completed"
					cur.SourceStatus = "已完成"
				} else if cur.Source == domain.SourceYunxiao {
					if cur.SourceStatus == "" {
						cur.SourceStatus = "已修复"
					}
				} else {
					cur.SourceStatusID = "done"
					cur.SourceStatus = "已完成"
				}
			}
			if note != "" {
				cur.WritebackDraft = note
			}
			if canRemote {
				cur.WritebackKey = sub.WritebackKey
				if wbErr != nil {
					cur.WritebackStatus = domain.WritebackFailed
					cur.WritebackError = wbErr.Error()
				} else {
					cur.WritebackStatus = domain.WritebackSucceeded
					cur.WritebackError = ""
				}
			} else if cur.WritebackStatus == domain.WritebackNone {
				cur.WritebackError = ""
			}
			return true, nil
		})

		if wbErr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", sub.Title, wbErr))
		} else {
			doneIdx[i] = true
			if hint != "" {
				hints = append(hints, hint)
			}
		}
	}

	_, _ = s.store.UpdateTask(ctx, batch.ID, func(cur *domain.Task) (bool, error) {
		for idx := range cur.Subtasks {
			cur.Subtasks[idx].Done = doneIdx[idx]
		}
		if hostRemoteUpdated && hostWBKey != "" {
			cur.WritebackKey = hostWBKey
		}
		if hostResID != "" {
			cur.SourceStatusID = hostResID
		}
		if hostResName != "" {
			cur.SourceStatus = hostResName
		}
		if hostResID != "" || hostResName != "" {
			endNow := time.Now().UTC()
			if isCancelledSourceStatus(strings.ToLower(hostResID), hostResName) {
				recordTerminalTransition(cur, domain.StatusCancelled, endNow)
				cur.Phase = "已取消"
				if hostResName != "" {
					cur.Phase = "已流转：" + hostResName
				}
			} else if cur.Status == domain.StatusCancelled {
				recordTerminalTransition(cur, domain.StatusDone, endNow)
				if hostResName != "" {
					cur.Phase = "已流转：" + hostResName
				} else {
					cur.Phase = "已完成"
				}
			} else if hostResName != "" {
				cur.Phase = "已流转：" + hostResName
			}
		}
		if cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled {
			cur.ShelvedUntil = nil
			cur.ScheduledDispatchAt = nil
			cur.ScheduledDispatch = nil
		}
		if !wroteAny {
			cur.WritebackStatus = domain.WritebackNone
			cur.WritebackError = ""
		} else if len(errs) > 0 {
			cur.WritebackStatus = domain.WritebackFailed
			cur.WritebackError = strings.Join(errs, "；")
		} else {
			cur.WritebackStatus = domain.WritebackSucceeded
			cur.WritebackError = ""
		}
		return true, nil
	})
	return hints, errs
}

// closeDesktopSessionForTask stops any active StarHelm watcher and asynchronously closes
// the Orca / T3 Code session opened for this task when the task finishes (`StatusDone` / `StatusCancelled`).
func (s *Scheduler) closeDesktopSessionForTask(ctx context.Context, t domain.Task) {
	s.stopAdoptedWatcher(t.ID)
	s.abortActiveSession(ctx, t.ID)
	s.closeManagedPTYAsync(t.ID)
	s.mu.Lock()
	s.pruneDesktopTaskMapsLocked(t.ID)
	s.mu.Unlock()
	agents.EvictOrcaRecentReopen(t.ID)
	if t.StationID != domain.StationOrca && t.StationID != domain.StationT3Code {
		return
	}
	if strings.TrimSpace(t.SessionID) == "" && strings.TrimSpace(t.OrcaPaneKey) == "" && strings.TrimSpace(t.OrcaSessionID) == "" {
		return
	}
	station, ok := s.stationProbe(t.StationID)
	if !ok || station.EffectivePath == "" {
		return
	}
	req := agents.OrcaRecoveryRequest{
		TaskID:         t.ID,
		SessionID:      t.SessionID,
		TaskTitle:      t.Title,
		RepoPath:       t.RepoPath,
		WorkspacePath:  t.WorkspacePath,
		OrcaPaneKey:    t.OrcaPaneKey,
		OrcaSessionID:  t.OrcaSessionID,
		OrcaWorktreeID: t.OrcaWorktreeID,
		OrcaResumeCmd:  t.OrcaResumeCmd,
		AllowReopen:    false,
		ExactOnly:      true,
		BypassCache:    true,
	}
	closeFn := s.closeDesktopFn
	if closeFn == nil {
		closeFn = agents.CloseDesktopSession
	}
	exePath := station.EffectivePath
	stationID := t.StationID
	go func() {
		cCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		req.UsedHandles = s.collectOtherOrcaHandles(cCtx, req.TaskID)
		_ = closeFn(cCtx, stationID, exePath, req)
	}()
}

func (s *Scheduler) isRunAbortedOrQuitting(taskID, runID string) bool {
	if s.quitting.Load() {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, aborted := s.abortedRuns[runID]; aborted {
		return true
	}
	if cur := s.activeRunID[taskID]; cur != "" && cur != runID {
		return true
	}
	return false
}

func (s *Scheduler) flushLiveScreen(ctx context.Context, taskID string) {
	s.mu.Lock()
	scr := s.liveScreens[taskID]
	s.mu.Unlock()
	if scr != "" {
		_ = s.store.SaveTaskScreen(ctx, taskID, scr)
	}
}

func (s *Scheduler) loadLiveScreenBase(ctx context.Context, taskID string) string {
	s.mu.Lock()
	prev := s.liveScreens[taskID]
	s.mu.Unlock()
	if prev != "" {
		return prev
	}
	dbScr, _ := s.store.GetTaskScreen(ctx, taskID)
	if dbScr == "" {
		return ""
	}
	dbScr = agents.CleanOrcaStartupPreamble(dbScr)
	s.mu.Lock()
	if cur := s.liveScreens[taskID]; cur != "" {
		s.mu.Unlock()
		return cur
	}
	if s.sessions[taskID] != nil || s.termBurstActive[taskID] {
		s.liveScreens[taskID] = dbScr
	}
	s.mu.Unlock()
	return dbScr
}

func (s *Scheduler) detachActiveSession(ctx context.Context, taskID string) {
	s.mu.Lock()
	h := s.sessions[taskID]
	runID := s.activeRunID[taskID]
	scr := s.liveScreens[taskID]
	hadActive := h != nil || runID != ""
	delete(s.sessions, taskID)
	delete(s.activeRunID, taskID)
	delete(s.lastStepTouch, taskID)
	delete(s.pendingResumePrompt, taskID)
	delete(s.pendingSubtaskPrompt, taskID)
	delete(s.pendingReattachMeta, taskID)
	if !s.termBurstActive[taskID] {
		delete(s.liveScreens, taskID)
	}
	if runID != "" {
		s.abortedRuns[runID] = time.Now()
		delete(s.reattachRuns, runID)
	}
	s.mu.Unlock()
	if scr != "" {
		_ = s.store.SaveTaskScreen(ctx, taskID, scr)
		_ = s.store.IndexTaskScreenFTS(ctx, taskID)
	}
	_ = s.store.ResolveAllCheckpoints(ctx, taskID, "已关闭并在桌面端接管")
	if h != nil {
		_ = h.Detach()
	}
	if hadActive {
		s.PromoteQueue(ctx)
	}
}

func (s *Scheduler) abortActiveSessionWithPromote(ctx context.Context, taskID string, promoteAfter bool) {
	s.mu.Lock()
	h := s.sessions[taskID]
	runID := s.activeRunID[taskID]
	scr := s.liveScreens[taskID]
	hadActive := h != nil || runID != ""
	delete(s.sessions, taskID)
	delete(s.activeRunID, taskID)
	delete(s.lastStepTouch, taskID)
	delete(s.pendingResumePrompt, taskID)
	delete(s.pendingSubtaskPrompt, taskID)
	delete(s.pendingReattachMeta, taskID)
	if !s.termBurstActive[taskID] {
		delete(s.liveScreens, taskID)
	}
	if runID != "" {
		s.abortedRuns[runID] = time.Now()
		delete(s.reattachRuns, runID)
	}
	s.mu.Unlock()
	if scr != "" {
		_ = s.store.SaveTaskScreen(ctx, taskID, scr)
		go func(id string) {
			fCtx, fCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer fCancel()
			_ = s.store.IndexTaskScreenFTS(fCtx, id)
		}(taskID)
	}
	_ = s.store.ResolveAllCheckpoints(ctx, taskID, "已中止/关闭")
	if h != nil {
		_ = h.Abort()
	}
	if hadActive && promoteAfter {
		s.PromoteQueue(ctx)
	}
}

func (s *Scheduler) abortActiveSession(ctx context.Context, taskID string) {
	s.abortActiveSessionWithPromote(ctx, taskID, true)
}

// OpenInDesktopApp brings Orca Desktop or T3 Code Desktop directly to the task's live session/workspace.
// For Orca sessions whose handle rotated or tab closed across a PC reboot, automatically rebinds/reopens the original conversation first!
func (s *Scheduler) OpenInDesktopApp(ctx context.Context, taskID string) error {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return errors.New("任务不存在")
	}
	station, ok := s.stationProbe(t.StationID)
	if !ok {
		return fmt.Errorf("工位 %s 未就绪", t.StationID)
	}
	exeOrDesktop := station.EffectivePath
	if t.StationID == domain.StationCursor {
		exeOrDesktop = station.DesktopPath
		if !station.DesktopReady && exeOrDesktop == "" {
			return errors.New("未检测到本机 Cursor 桌面端")
		}
	} else if t.StationID == domain.StationCodex {
		if !station.DesktopReady && !station.Ready {
			return errors.New("未检测到本机 Codex 桌面端")
		}
	} else if exeOrDesktop == "" {
		return fmt.Errorf("工位 %s 未就绪", t.StationID)
	}
	sid := t.SessionID
	if t.StationID == domain.StationOrca && !strings.HasPrefix(strings.TrimSpace(sid), "orca_session_id:") {
		s.resetAutoReopenBackoff(taskID)
		if upd, _, sErr := s.syncDesktopSessionWithOpts(ctx, taskID, true, false); sErr == nil && upd != nil && upd.SessionID != "" {
			sid = upd.SessionID
		}
	}
	return agents.OpenInDesktopApp(ctx, t.StationID, exeOrDesktop, sid, t.RepoPath, t.WorkspacePath)
}

func (s *Scheduler) collectOtherOrcaHandles(ctx context.Context, excludeTaskID string) map[string]bool {
	used := map[string]bool{}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return used
	}
	for _, tk := range tasks {
		if tk.ID == excludeTaskID || tk.StationID != domain.StationOrca {
			continue
		}
		if tk.Status == domain.StatusDone || tk.Status == domain.StatusArchived || tk.Status == domain.StatusCancelled || tk.Status == domain.StatusShelved {
			continue
		}
		if h := strings.TrimSpace(tk.SessionID); h != "" && !strings.HasPrefix(h, "orca_session_id:") {
			used[h] = true
		}
	}
	return used
}

// SyncDesktopSession pulls the latest state, assistant reply, and git diff directly from Orca or T3 Code Desktop,
// seamlessly rebinding rotated reboot handles, reopening closed Orca conversations from history,
// and re-attaching live tracking if the user triggered a new turn inside the desktop app.
func (s *Scheduler) SyncDesktopSession(ctx context.Context, taskID string) (*domain.Task, string, error) {
	return s.syncDesktopSessionWithOpts(ctx, taskID, true, false)
}

func isExternalSessionStation(id domain.StationID) bool {
	switch id {
	case domain.StationOrca, domain.StationT3Code, domain.StationCodex, domain.StationClaude, domain.StationAgy:
		return true
	default:
		return false
	}
}

func isTransientDesktopErr(errStr string) bool {
	low := strings.ToLower(errStr)
	return strings.Contains(errStr, "无法读取") ||
		strings.Contains(errStr, "重启") ||
		strings.Contains(errStr, "不可达") ||
		strings.Contains(errStr, "当前不可用") ||
		strings.Contains(errStr, "未就绪") ||
		strings.Contains(errStr, "已关闭") ||
		strings.Contains(errStr, "已退出") ||
		strings.Contains(errStr, "未自动恢复") ||
		strings.Contains(errStr, "发送任务内容失败") ||
		strings.Contains(errStr, "发送到 Orca 终端失败") ||
		strings.Contains(errStr, "超时") ||
		strings.Contains(low, "context deadline exceeded") ||
		strings.Contains(low, "timeout")
}

func isGenericCompletionSummary(sum string) bool {
	s := strings.TrimSpace(sum)
	if s == "" {
		return true
	}
	for _, prefix := range []string{
		"Orca 桌面端本轮执行已完成",
		"Orca 桌面端本轮对话已完成",
		"Orca 托管终端会话已结束",
		"Orca 桌面端对话会话已结束",
		"T3 Code 桌面端线程本轮已完成",
	} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// tryAcquireAutoReopen enforces exponential backoff (30s -> 60s -> 120s -> 240s, max 5 consecutive retries)
// with automatic 30-minute decay so transient failure bursts never permanently disable auto-recovery.
func (s *Scheduler) tryAcquireAutoReopen(taskID string) bool {
	const maxAutoReopenAttempts = 5
	const attemptDecayWindow = 30 * time.Minute
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, hasPrev := s.lastAutoReopen[taskID]
	attempts := s.autoReopenAttempts[taskID]
	if hasPrev && now.Sub(prev) >= attemptDecayWindow {
		attempts = 0
		s.autoReopenAttempts[taskID] = 0
	}
	if attempts >= maxAutoReopenAttempts {
		return false
	}
	if hasPrev && attempts > 0 {
		cooldown := 30 * time.Second
		for i := 1; i < attempts && cooldown < 5*time.Minute; i++ {
			cooldown *= 2
		}
		if cooldown > 5*time.Minute {
			cooldown = 5 * time.Minute
		}
		if now.Sub(prev) < cooldown {
			return false
		}
	}
	s.lastAutoReopen[taskID] = now
	s.autoReopenAttempts[taskID] = attempts + 1
	return true
}

func (s *Scheduler) resetAutoReopenBackoff(taskID string) {
	s.mu.Lock()
	delete(s.autoReopenAttempts, taskID)
	delete(s.lastAutoReopen, taskID)
	s.mu.Unlock()
}

// resetAutoReopenBackoffIfStable only resets auto-reopen backoff after a reopened session has stayed
// healthy for >=2 minutes (so a tab that closes/crashes shortly after reopening still honors backoff!).
func (s *Scheduler) resetAutoReopenBackoffIfStable(taskID string, status domain.TaskStatus) {
	if status == domain.StatusFailed {
		return
	}
	s.mu.Lock()
	prev, ok := s.lastAutoReopen[taskID]
	if !ok || time.Since(prev) >= 2*time.Minute {
		delete(s.autoReopenAttempts, taskID)
		delete(s.lastAutoReopen, taskID)
	}
	s.mu.Unlock()
}

func (s *Scheduler) inReattachBackoff(taskID string) bool {
	s.mu.Lock()
	until := s.reattachBackoffUntil[taskID]
	s.mu.Unlock()
	return !until.IsZero() && time.Now().Before(until)
}

func (s *Scheduler) armZeroOutputReattachBackoff(taskID string) {
	s.mu.Lock()
	streak := s.reattachZeroStreak[taskID] + 1
	s.reattachZeroStreak[taskID] = streak
	cooldown := 30 * time.Second
	if streak == 2 {
		cooldown = 60 * time.Second
	} else if streak >= 3 {
		cooldown = 120 * time.Second
	}
	s.reattachBackoffUntil[taskID] = time.Now().Add(cooldown)
	s.mu.Unlock()
}

func (s *Scheduler) clearReattachBackoff(taskID string) {
	s.mu.Lock()
	delete(s.reattachBackoffUntil, taskID)
	delete(s.reattachZeroStreak, taskID)
	s.mu.Unlock()
}

// SetFocusedTask records the task currently viewed in the UI and immediately wakes live watchers,
// flushes any cached screen snapshot, or triggers a non-blocking silent catch-up sync for external sessions.
func (s *Scheduler) SetFocusedTask(ctx context.Context, taskID string) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		s.mu.Lock()
		s.focusedTaskID = ""
		s.mu.Unlock()
		return
	}

	// Acquire per-task screen emit lock OUTSIDE s.mu (matching handleAgentEvent & flushPendingTermScreen)
	// so diff reset, monotonic seq advancement, and task:screen emit are strictly serialized per task.
	emitMu := s.taskScreenEmitMu(taskID)
	emitMu.Lock()
	defer emitMu.Unlock()

	s.mu.Lock()
	s.focusedTaskID = taskID
	delete(s.focusSkipSeq, taskID)
	s.resetSentScreenDiffLocked(taskID)
	bg := s.bgCtx
	sess := s.sessions[taskID]
	cachedPicker := s.livePickerScreens[taskID]
	cachedLive := s.liveScreens[taskID]
	var emitScr string
	var focusSeq uint64
	if sess != nil {
		if cachedPicker != "" {
			emitScr = cachedPicker
		} else if cachedLive != "" {
			emitScr = cachedLive
		}
		if emitScr != "" {
			focusSeq = s.lastSentSeq[taskID] + 1
			s.lastSentSeq[taskID] = focusSeq
			s.lastSentScreen[taskID] = emitScr
			s.lastSentLineCount[taskID] = strings.Count(emitScr, "\n")
		}
	}
	s.mu.Unlock()
	if s.quitting.Load() {
		return
	}
	if sess != nil {
		if fh, ok := sess.(agents.FastRefreshHandle); ok {
			fh.TriggerFastRefresh()
		}
		if emitScr != "" {
			s.emit("task:screen", map[string]any{"taskId": taskID, "screen": emitScr, "seq": focusSeq})
		}
		return
	}
	if !s.desktopStartupReady.Load() {
		return
	}
	if bg == nil {
		if ctx != nil {
			bg = ctx
		} else {
			bg = context.Background()
		}
	}
	go s.syncFocusedTaskSilent(bg, taskID)
}

// SetVisibleTasks records currently visible task IDs (e.g. Matrix view panes) so background reverse sync
// keeps visible panes responsive even when no single Focus task is selected.
func (s *Scheduler) SetVisibleTasks(ctx context.Context, taskIDs []string) {
	clean := make([]string, 0, min(len(taskIDs), 12))
	seen := map[string]bool{}
	for _, id := range taskIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			clean = append(clean, id)
			if len(clean) >= 12 {
				break
			}
		}
	}
	s.mu.Lock()
	s.visibleTaskIDs = clean
	for _, id := range clean {
		delete(s.focusSkipSeq, id)
		s.resetSentScreenLocked(id)
	}
	s.mu.Unlock()
}

// SetRemoteWatchedTasks updates the set of task IDs currently being watched in real time
// by remote desktop peers over StarHelm Connect WebSocket so their Orca/PTY pollers and
// screen emitters run at full focused responsiveness even when this PC is unfocused.
func (s *Scheduler) SetRemoteWatchedTasks(taskIDs []string) {
	next := make(map[string]bool, len(taskIDs))
	for _, id := range taskIDs {
		id = strings.TrimSpace(id)
		if id != "" {
			next[id] = true
		}
	}
	s.mu.Lock()
	s.remoteWatchedTasks = next
	s.mu.Unlock()
}

func (s *Scheduler) isTaskFocusedLocked(taskID string) bool {
	if s.focusedTaskID == "" || s.focusedTaskID == taskID {
		return true
	}
	for _, vid := range s.visibleTaskIDs {
		if vid == taskID {
			return true
		}
	}
	return s.remoteWatchedTasks[taskID]
}

func (s *Scheduler) shouldSkipFocusSyncLocked(taskID string, storeSeq uint64, selfHost string) bool {
	if taskID == "" || s.sessions[taskID] != nil || s.activeRunID[taskID] != "" || s.termBurstActive[taskID] {
		return true
	}
	if storeSeq > 0 && s.focusSkipHost == selfHost {
		if skipSeq, ok := s.focusSkipSeq[taskID]; ok && skipSeq == storeSeq {
			return true
		}
	}
	return false
}

func (s *Scheduler) shouldSkipIdleDesktopSweep() bool {
	curSeq := s.store.MutationSeq()
	if curSeq == 0 {
		return false
	}
	selfHost := s.syncSelfHostID()
	s.mu.Lock()
	skip := s.desktopSweepEmptySeq == curSeq && s.desktopSweepEmptyHost == selfHost &&
		s.drainQueuedEmptySeq == curSeq && s.drainQueuedEmptyHost == selfHost
	s.mu.Unlock()
	return skip
}

func (s *Scheduler) syncFocusedTaskSilent(ctx context.Context, taskID string) {
	if taskID == "" || s.quitting.Load() || ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	isLive := s.sessions[taskID] != nil || s.activeRunID[taskID] != ""
	burstActive := s.termBurstActive[taskID]
	lastFull := s.lastFocusFullSync[taskID]
	s.mu.Unlock()
	if isLive || burstActive {
		return
	}
	seqBefore := s.store.MutationSeq()
	selfHost := s.syncSelfHostID()
	recordSkip := func() {
		if seqBefore > 0 && s.store.MutationSeq() == seqBefore {
			s.mu.Lock()
			if s.focusSkipHost != selfHost || s.focusSkipSeq == nil || len(s.focusSkipSeq) > 32 {
				s.focusSkipSeq = make(map[string]uint64)
				s.focusSkipHost = selfHost
			}
			s.focusSkipSeq[taskID] = seqBefore
			s.mu.Unlock()
		}
	}
	t, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil {
		return
	}
	if t == nil || s.isOwnedByOtherHost(t.OwnerHostID) || !isExternalSessionStation(t.StationID) {
		recordSkip()
		return
	}
	switch t.Status {
	case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusFailed:
	default:
		recordSkip()
		return
	}
	sid := strings.TrimSpace(t.SessionID)
	if sid == "" && t.StationID != domain.StationOrca {
		recordSkip()
		return
	}
	var stationExe string
	if (t.StationID == domain.StationOrca || t.StationID == domain.StationT3Code) && s.inspectDesktopFn == nil {
		st, ok := s.stationProbe(t.StationID)
		if !ok || st.EffectivePath == "" {
			return
		}
		stationExe = st.EffectivePath
	}

	// Fast single-CLI reverse-sync path for focused idle/review Orca tabs with a valid term_* handle:
	// skips heavy `orca terminal list` + `orca agent list` (~5.6s) and reads `--screen` directly (~0.7s).
	// Escalates to full Inspect only on terminal gone error, newly detected active work, or every >=8s!
	if t.StationID == domain.StationOrca && s.inspectDesktopFn == nil && stationExe != "" &&
		strings.HasPrefix(sid, "term_") && (t.Status == domain.StatusReview || t.Status == domain.StatusPaused) &&
		!lastFull.IsZero() && time.Since(lastFull) < 8*time.Second {
		s.mu.Lock()
		tmu := s.desktopSyncMu[taskID]
		if tmu == nil {
			tmu = &sync.Mutex{}
			s.desktopSyncMu[taskID] = tmu
		}
		s.mu.Unlock()
		if !tmu.TryLock() {
			return
		}
		rCtx, rCancel := context.WithTimeout(ctx, 4*time.Second)
		scr, sum, termStatus, exitCmd, rErr := agents.ReadOrcaTerminalScreenWithExit(rCtx, stationExe, sid)
		rCancel()
		if rErr == nil && (strings.EqualFold(termStatus, "exited") || exitCmd != "") {
			// CLI exited inside Orca tab (e.g. printed `Resume with -c ... agy --conversation=...`):
			// NEVER push or persist the exited screen; capture any discovered resume command and fall through to auto-reopen!
			tmu.Unlock()
			if exitCmd != "" && strings.TrimSpace(t.OrcaResumeCmd) == "" {
				pCtx, pCancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, _ = s.store.UpdateTask(pCtx, taskID, func(cur *domain.Task) (bool, error) {
					if strings.TrimSpace(cur.OrcaResumeCmd) != "" {
						return false, nil
					}
					cur.OrcaResumeCmd = exitCmd
					return true, nil
				})
				pCancel()
			}
		} else if rErr == nil && scr != "" {
			isPicker := agents.IsOrcaTUIPickerScreen(scr)
			activeNow := !isPicker && agents.OrcaScreenShowsLiveExecution(scr)
			if isPicker {
				s.mu.Lock()
				prevP := s.livePickerScreens[taskID]
				s.livePickerScreens[taskID] = scr
				s.mu.Unlock()
				tmu.Unlock()
				if scr != prevP {
					s.emit("task:screen", map[string]any{"taskId": taskID, "screen": scr, "summary": sum})
				}
				return
			}
			s.mu.Lock()
			prevRev := s.liveScreenRev[taskID]
			s.mu.Unlock()
			prevBase := s.loadLiveScreenBase(ctx, taskID)
			var merged string
			ssotCtx, ssotCancel := context.WithTimeout(ctx, 3*time.Second)
			if ssotScr, ok := agents.ResolveOrcaTranscriptScreen(ssotCtx, stationExe, sid, taskID, t.OrcaResumeCmd, scr); ok && ssotScr != "" {
				merged = ssotScr
			} else {
				merged = agents.MergeOrcaScreenHistory(prevBase, scr)
			}
			ssotCancel()
			shouldPersist := false
			shouldEmit := false
			s.mu.Lock()
			if s.sessions[taskID] == nil && !s.termBurstActive[taskID] && s.liveScreenRev[taskID] == prevRev {
				hadPicker := s.livePickerScreens[taskID] != ""
				delete(s.livePickerScreens, taskID)
				if merged != "" && merged != prevBase {
					s.liveScreenRev[taskID]++
					shouldPersist = true
					shouldEmit = true
				} else if hadPicker && merged != "" {
					shouldEmit = true
				}
			}
			s.mu.Unlock()
			if shouldPersist {
				pCtx, pCancel := context.WithTimeout(context.Background(), 4*time.Second)
				_ = s.store.SaveTaskScreen(pCtx, taskID, merged)
				pCancel()
			}
			tmu.Unlock()
			if shouldEmit {
				s.emit("task:screen", map[string]any{"taskId": taskID, "screen": merged, "summary": sum})
			}
			if !activeNow {
				return
			}
		} else {
			tmu.Unlock()
			if rErr != nil && !agents.IsOrcaTerminalGoneErr(rErr.Error(), rErr) {
				return
			}
		}
	}

	s.mu.Lock()
	s.lastFocusFullSync[taskID] = time.Now()
	s.mu.Unlock()

	// Automatically recover closed or CLI-exited Orca sessions for any active, paused, or currently viewed review task
	// so users never see stale "Resume with -c ..." prompts and can continue seamlessly.
	allowReopen := t.StationID == domain.StationOrca &&
		(t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe ||
			t.Status == domain.StatusPaused || t.Status == domain.StatusReview ||
			(t.Status == domain.StatusFailed && isTransientDesktopErr(t.LastError)))
	timeout := 15 * time.Second
	if allowReopen {
		timeout = 30 * time.Second
	}
	sCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, _, _ = s.syncDesktopSessionInternal(sCtx, taskID, allowReopen, true, true, true)
}

func (s *Scheduler) syncDesktopSessionWithOpts(ctx context.Context, taskID string, allowReopen, fastStartup bool) (*domain.Task, string, error) {
	return s.syncDesktopSessionInternal(ctx, taskID, allowReopen, fastStartup, false, false)
}

func fileChangesEqual(a, b []domain.FileChange) bool {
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

func (s *Scheduler) pruneDesktopTaskMapsLocked(taskID string) {
	delete(s.lastAutoReopen, taskID)
	delete(s.autoReopenAttempts, taskID)
	delete(s.lastT3OffFocusSweep, taskID)
	delete(s.pendingReattachMeta, taskID)
	delete(s.reattachBackoffUntil, taskID)
	delete(s.reattachZeroStreak, taskID)
	delete(s.lastCheckpointNotify, taskID)
	delete(s.lastFocusFullSync, taskID)
	if mu := s.desktopSyncMu[taskID]; mu != nil && mu.TryLock() {
		mu.Unlock()
		delete(s.desktopSyncMu, taskID)
	}
	if mu := s.termSendMu[taskID]; mu != nil && mu.TryLock() {
		mu.Unlock()
		delete(s.termSendMu, taskID)
	}
}

func (s *Scheduler) pruneInactiveSyncMaps(activeIDs map[string]bool) {
	s.screenEmitLocks.Range(func(k, v any) bool {
		if tid, ok := k.(string); ok && !activeIDs[tid] {
			if mu, ok := v.(*sync.Mutex); ok {
				if mu.TryLock() {
					mu.Unlock()
					s.screenEmitLocks.Delete(k)
				}
			} else {
				s.screenEmitLocks.Delete(k)
			}
		}
		return true
	})
	for _, sm := range []*sync.Map{&s.relTaskModeCache, &s.relLastMarkerSig, &s.relBackfilledTasks} {
		sm.Range(func(k, _ any) bool {
			if tid, ok := k.(string); ok && !activeIDs[tid] {
				sm.Delete(k)
			}
			return true
		})
	}
}

func (s *Scheduler) syncDesktopSessionInternal(ctx context.Context, taskID string, allowReopen, fastStartup, silentBg, isFocused bool) (*domain.Task, string, error) {
	// Per-task coordination: silent background ticks use TryLock so overlapping 2s/10s/focus calls skip
	// immediately with zero queuing, while interactive callers serialize on taskSyncMu to prevent duplicate tabs.
	s.mu.Lock()
	taskSyncMu := s.desktopSyncMu[taskID]
	if taskSyncMu == nil {
		taskSyncMu = &sync.Mutex{}
		s.desktopSyncMu[taskID] = taskSyncMu
	}
	s.mu.Unlock()

	if silentBg {
		if !taskSyncMu.TryLock() {
			return nil, "", nil
		}
	} else {
		taskSyncMu.Lock()
	}
	defer taskSyncMu.Unlock()

	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return nil, "", errors.New("任务不存在")
	}
	if silentBg && s.isOwnedByOtherHost(t.OwnerHostID) {
		return t, "任务归属其他主机，跳过本地后台桌面会话同步", nil
	}
	if !isExternalSessionStation(t.StationID) {
		return nil, "", errors.New("当前工位暂不支持外部会话双向同步")
	}
	if strings.TrimSpace(t.SessionID) == "" && t.StationID != domain.StationOrca {
		return nil, "", errors.New("该任务尚未建立外部会话标识")
	}
	prevStatus := t.Status
	origActiveRunID := t.ActiveRunID
	if prevStatus == domain.StatusInbox {
		return t, "任务已在待派发状态，无需同步旧桌面会话", nil
	}
	if prevStatus == domain.StatusShelved && silentBg {
		return t, "任务已搁置，跳过后台桌面会话同步", nil
	}
	isTerminal := prevStatus == domain.StatusDone || prevStatus == domain.StatusCancelled || prevStatus == domain.StatusArchived
	if isTerminal || (prevStatus == domain.StatusShelved && silentBg) {
		allowReopen = false
	}
	isLocalFileSync := t.StationID == domain.StationCodex || t.StationID == domain.StationClaude || t.StationID == domain.StationAgy
	exePath := ""
	if !isLocalFileSync {
		station, ok := s.stationProbe(t.StationID)
		if !ok || station.EffectivePath == "" {
			if s.inspectDesktopFn == nil {
				return nil, "", fmt.Errorf("工位 %s 未就绪", t.StationID)
			}
		} else {
			exePath = station.EffectivePath
		}
	}
	var info agents.DesktopSessionInfo
	if s.inspectDesktopFn != nil {
		info, err = s.inspectDesktopFn(ctx, t.StationID, exePath, t.SessionID)
	} else if isLocalFileSync && strings.TrimSpace(t.ExternalTranscriptPath) != "" {
		info = agents.InspectLocalTranscriptFile(t.StationID, t.SessionID, t.ExternalTranscriptPath)
	} else {
		var tryReopen func() bool
		if allowReopen {
			tryReopen = func() bool {
				if s.quitting.Load() {
					return false
				}
				chkCtx, chkCancel := context.WithTimeout(context.Background(), 3*time.Second)
				latestMeta, mErr := s.store.GetTaskMeta(chkCtx, taskID)
				chkCancel()
				if mErr != nil || latestMeta == nil || latestMeta.ActiveRunID != origActiveRunID || s.isOwnedByOtherHost(latestMeta.OwnerHostID) {
					return false
				}
				switch latestMeta.Status {
				case domain.StatusInbox, domain.StatusQueued, domain.StatusDone, domain.StatusCancelled, domain.StatusArchived:
					return false
				case domain.StatusShelved:
					if silentBg {
						return false
					}
				}
				if silentBg {
					return s.tryAcquireAutoReopen(taskID)
				}
				return true
			}
		}
		resumeHint := strings.TrimSpace(t.OrcaResumeCmd)
		if resumeHint == "" && allowReopen {
			if savedScr, sErr := s.store.GetTaskScreen(ctx, taskID); sErr == nil && savedScr != "" {
				resumeHint = agents.ExtractOrcaScreenResumeCommand(savedScr)
			}
		}
		req := agents.OrcaRecoveryRequest{
			TaskID:                   t.ID,
			SessionID:                t.SessionID,
			TaskTitle:                t.Title,
			RepoPath:                 t.RepoPath,
			WorkspacePath:            t.WorkspacePath,
			OrcaPaneKey:              t.OrcaPaneKey,
			OrcaSessionID:            t.OrcaSessionID,
			OrcaWorktreeID:           t.OrcaWorktreeID,
			OrcaResumeCmd:            resumeHint,
			ExternalTranscriptPath:   t.ExternalTranscriptPath,
			PermissionMode:           t.PermissionMode,
			Sandbox:                  t.Sandbox,
			AllowReopen:              allowReopen,
			TryAcquireReopen:         tryReopen,
			SkipFullScreenIfActive:   fastStartup,
			SkipScreenIfIdle:         fastStartup && !isFocused && (t.Status == domain.StatusReview || t.Status == domain.StatusPaused || t.Status == domain.StatusFailed),
			CheckInterruptedOnActive: t.Status == domain.StatusPaused,
			UsedHandles:              s.collectOtherOrcaHandles(ctx, taskID),
		}
		info, err = agents.InspectDesktopSessionWithRecovery(ctx, t.StationID, exePath, req)
	}
	if err != nil {
		return nil, "", err
	}
	// If the desktop CLI just returned a live session, immediately self-heal any stale Ready=false probe cache
	// so reattach -> PromoteQueue -> startTaskRun never fails with a bogus "工位 orca 当前不可用".
	if info.Found && (t.StationID == domain.StationOrca || t.StationID == domain.StationT3Code) {
		s.markStationReady(t.StationID, exePath)
	}
	closeOrphanedReopen := func(reopenedSID string) {
		if reopenedSID == "" || t.StationID != domain.StationOrca {
			return
		}
		agents.EvictOrcaRecentReopen(taskID)
		closeFn := s.closeDesktopFn
		if closeFn == nil {
			closeFn = agents.CloseDesktopSession
		}
		cCtx, cCancel := context.WithTimeout(context.Background(), 8*time.Second)
		_ = closeFn(cCtx, t.StationID, exePath, agents.OrcaRecoveryRequest{
			TaskID:      taskID,
			SessionID:   reopenedSID,
			AllowReopen: false,
			ExactOnly:   true,
			BypassCache: true,
		})
		cCancel()
	}
	handleQuitAfterInspect := func() {
		if info.Reopened && info.SessionID != "" {
			if !s.quitKeepDetachable.Load() {
				closeOrphanedReopen(info.SessionID)
			} else {
				qCtx, qCancel := context.WithTimeout(context.Background(), 2*time.Second)
				_, _ = s.store.UpdateTask(qCtx, taskID, func(cur *domain.Task) (bool, error) {
					if cur.ActiveRunID != origActiveRunID || cur.StationID != domain.StationOrca ||
						cur.Status == domain.StatusInbox || cur.Status == domain.StatusQueued ||
						cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled || cur.Status == domain.StatusArchived {
						return false, nil
					}
					cur.SessionID = info.SessionID
					cur.OrcaPaneKey = info.OrcaPaneKey
					if info.OrcaSessionID == "" {
						cur.OrcaSessionID = ""
					}
					return true, nil
				})
				qCancel()
			}
		}
	}
	// If StarHelm began shutting down while inspect/reopen was in flight, never mutate task statuses or s.activeCount!
	if s.quitting.Load() {
		handleQuitAfterInspect()
		return t, "", nil
	}
	if info.Found && !info.Reopened {
		s.resetAutoReopenBackoffIfStable(taskID, prevStatus)
	}
	workPath := info.WorkspacePath
	if workPath == "" {
		workPath = t.WorkspacePath
	}
	hasNewReply := !isTerminal && info.LatestMessage != "" && info.LatestMessage != t.Summary
	var gitFiles []domain.FileChange
	if (t.IsCodeTask || t.Source == domain.SourceYunxiao) && workPath != "" && (!fastStartup || hasNewReply) {
		shouldScanGit := !silentBg || hasNewReply
		if !shouldScanGit && len(t.Files) == 0 {
			s.mu.Lock()
			lastAt := s.gitFilesScanAt[taskID]
			if lastAt.IsZero() || time.Since(lastAt) >= 45*time.Second {
				shouldScanGit = true
			}
			s.mu.Unlock()
		}
		if shouldScanGit {
			s.mu.Lock()
			s.gitFilesScanAt[taskID] = time.Now()
			s.mu.Unlock()
			gCtx, gCancel := context.WithTimeout(ctx, 8*time.Second)
			taskForGit := *t
			taskForGit.WorkspacePath = workPath
			if info.LatestMessage != "" {
				taskForGit.Summary = info.LatestMessage
			}
			gitFiles = s.CollectTaskGitChanges(gCtx, &taskForGit)
			gCancel()
		}
	}

	s.mu.Lock()
	hasWatcher := s.sessions[taskID] != nil || s.activeRunID[taskID] != ""
	s.mu.Unlock()

	var mergedSyncScreen string
	s.mu.Lock()
	syncPrevRev := s.liveScreenRev[taskID]
	s.mu.Unlock()
	if info.LiveScreen != "" && !agents.IsOrcaTUIPickerScreen(info.LiveScreen) {
		resumeForSSOT := info.OrcaResumeCmd
		if resumeForSSOT == "" {
			resumeForSSOT = t.OrcaResumeCmd
		}
		sidForSSOT := info.SessionID
		if sidForSSOT == "" {
			sidForSSOT = t.SessionID
		}
		if t.StationID == domain.StationOrca {
			ssotCtx, ssotCancel := context.WithTimeout(context.Background(), 3*time.Second)
			if ssotScr, ok := agents.ResolveOrcaTranscriptScreen(ssotCtx, exePath, sidForSSOT, taskID, resumeForSSOT, info.LiveScreen); ok && ssotScr != "" {
				mergedSyncScreen = ssotScr
			}
			ssotCancel()
		}
		if mergedSyncScreen == "" {
			cleanedLive := agents.CleanOrcaStartupPreamble(info.LiveScreen)
			loadCtx, loadCancel := context.WithTimeout(context.Background(), 3*time.Second)
			prevScr := s.loadLiveScreenBase(loadCtx, taskID)
			loadCancel()
			if prevScr != "" {
				mergedSyncScreen = agents.MergeOrcaScreenHistory(prevScr, cleanedLive)
			} else {
				mergedSyncScreen = cleanedLive
			}
		}
	}

	// Always use a fresh bounded context created AFTER SSOT screen resolution for persisting recovered handles/state
	// to SQLite so a slow transcript scan can NEVER expire persistCtx and drop a freshly reopened Orca handle!
	persistCtx, persistCancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer persistCancel()

	now := time.Now().UTC()
	nextOrd := s.nextQueueOrder(persistCtx)
	var dbChanged bool
	var replyChanged bool
	var reattached bool
	var handleRebound bool
	var updatedSummary string
	prevLiveScreen := t.LiveScreen

	// Re-check quit state after bounded CollectGitChanges so PrepareQuit racing with git status never mutates status or activeCount.
	if s.quitting.Load() {
		handleQuitAfterInspect()
		return t, "", nil
	}

	var reattachFromReview bool
	var reattachFromPaused bool
	var reattachPrevSummary string
	var resolveCheckpointsNote string
	var rejectedByRace bool
	var rejectedByQuit bool
	var shouldCloseOrphanedReopen bool
	var preUpdateStatus domain.TaskStatus
	updated, err := s.store.UpdateTaskQuiet(persistCtx, taskID, func(cur *domain.Task) (bool, error) {
		origStatus := cur.Status
		preUpdateStatus = origStatus
		origPhase := cur.Phase
		filesMutated := false
		if s.quitting.Load() {
			rejectedByQuit = true
			return false, nil
		}
		if cur.Status == domain.StatusInbox || cur.Status == domain.StatusQueued || cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled || cur.Status == domain.StatusArchived || (cur.Status == domain.StatusShelved && silentBg) {
			rejectedByRace = true
			if cur.Status != domain.StatusQueued || cur.StationID != domain.StationOrca {
				shouldCloseOrphanedReopen = true
			}
			return false, nil
		}
		// Guard against race with startTask launching a brand-new StarHelm run while inspect was running.
		// Never close info.SessionID if the new run may have adopted it via Stage 0.5!
		if cur.ActiveRunID != origActiveRunID {
			rejectedByRace = true
			if cur.StationID != domain.StationOrca || (cur.SessionID != "" && cur.SessionID != t.SessionID && cur.SessionID != info.SessionID) {
				shouldCloseOrphanedReopen = true
			}
			return false, nil
		}
		s.mu.Lock()
		liveNow := s.sessions[taskID] != nil || s.activeRunID[taskID] != ""
		s.mu.Unlock()
		if liveNow {
			hasWatcher = true
		}
		changed := false
		if info.Found && strings.TrimSpace(cur.OwnerHostID) == "" {
			if selfID := s.syncSelfHostID(); selfID != "" {
				cur.OwnerHostID = selfID
				cur.OwnerHostName = s.syncSelfHostName()
				changed = true
			}
		}
		if cur.Status == domain.StatusShelved && !silentBg && info.Found {
			cur.Status = domain.StatusReview
			cur.ShelvedFrom = ""
			cur.ShelvedAt = nil
			cur.Phase = "待验收"
			changed = true
		}
		if info.SessionID != "" && info.SessionID != cur.SessionID {
			cur.SessionID = info.SessionID
			handleRebound = true
			changed = true
		}
		if info.Reopened && info.OrcaPaneKey == "" && cur.OrcaPaneKey != "" {
			cur.OrcaPaneKey = ""
			changed = true
		} else if info.OrcaPaneKey != "" && info.OrcaPaneKey != cur.OrcaPaneKey {
			cur.OrcaPaneKey = info.OrcaPaneKey
			changed = true
		}
		if info.Reopened && info.OrcaSessionID == "" && cur.OrcaSessionID != "" {
			cur.OrcaSessionID = ""
			changed = true
		} else if info.OrcaSessionID != "" && info.OrcaSessionID != cur.OrcaSessionID {
			cur.OrcaSessionID = info.OrcaSessionID
			changed = true
		}
		if info.OrcaWorktreeID != "" && info.OrcaWorktreeID != cur.OrcaWorktreeID {
			cur.OrcaWorktreeID = info.OrcaWorktreeID
			changed = true
		}
		if info.OrcaResumeCmd != "" && info.OrcaResumeCmd != cur.OrcaResumeCmd {
			cur.OrcaResumeCmd = info.OrcaResumeCmd
			changed = true
		} else if strings.TrimSpace(cur.OrcaResumeCmd) == "" {
			if scrCmd := agents.ExtractOrcaScreenResumeCommand(mergedSyncScreen); scrCmd != "" {
				cur.OrcaResumeCmd = scrCmd
				changed = true
			} else if scrCmd := agents.ExtractOrcaScreenResumeCommand(info.LiveScreen); scrCmd != "" {
				cur.OrcaResumeCmd = scrCmd
				changed = true
			}
		}
		if info.WorkspacePath != "" && info.WorkspacePath != cur.WorkspacePath {
			cur.WorkspacePath = info.WorkspacePath
			changed = true
		}
		if len(gitFiles) > 0 && !fileChangesEqual(cur.Files, gitFiles) {
			cur.Files = gitFiles
			filesMutated = true
			changed = true
		}
		// LiveScreen is persisted directly via SaveTaskScreen outside UpdateTask below so screen-only
		// updates emit `task:screen` without triggering a full Snapshot (`state:changed`) every tick!
		localFileFresh := !isLocalFileSync || (!info.UpdatedAt.IsZero() && info.UpdatedAt.After(cur.UpdatedAt.Add(3*time.Second)))
		isTimeoutWaitingSnap := cur.Status == domain.StatusPaused && cur.Phase == "超时已暂停" && info.State == "waiting"
		staleLocalPausedOrFailed := isLocalFileSync && (cur.Status == domain.StatusFailed || cur.Status == domain.StatusPaused) && !localFileFresh
		if !isTerminal && !info.Reopened && !isTimeoutWaitingSnap && !staleLocalPausedOrFailed && info.LatestMessage != "" && info.LatestMessage != cur.Summary {
			cur.Summary = info.LatestMessage
			if autoWB := buildAutoWritebackDraft(cur.Source, len(cur.Subtasks) > 0, now, info.LatestMessage); autoWB != "" {
				cur.WritebackDraft = autoWB
			}
			cur.LastOutputAt = &now
			replyChanged = true
			updatedSummary = info.LatestMessage
			changed = true
		}

		// When Stage-2 reopened a closed Orca terminal tab, the restored CLI starts idle at prompt —
		// NEVER falsely promote running/needs_me/paused to StatusReview or wipe ActiveCheckpoint!
		if !isTerminal && !hasWatcher && info.Found && info.Reopened {
			switch cur.Status {
			case domain.StatusRunning, domain.StatusNeedsMe:
				freezeElapsed(cur, now)
				if isAutomationTaskID(cur.ID) {
					recordTerminalTransition(cur, domain.StatusFailed, now)
					cur.Phase = "桌面会话已中断"
					cur.LastError = "自动化任务的桌面终端已关闭并重置，已自动标记为失败"
				} else {
					cur.Status = domain.StatusPaused
					cur.Phase = "终端已自动恢复，待继续"
				}
				cur.Stalled = false
				changed = true
			case domain.StatusPaused:
				if cur.Phase != "终端已自动恢复，待继续" && cur.Phase != "超时已暂停" {
					cur.Phase = "终端已自动恢复，待继续"
					changed = true
				}
			case domain.StatusFailed:
				if isTransientDesktopErr(cur.LastError) && !isAutomationTaskID(cur.ID) {
					cur.Status = domain.StatusPaused
					cur.Phase = "终端已自动恢复，待继续"
					cur.LastError = ""
					cur.Stalled = false
					changed = true
				}
			}
			// StatusReview stays StatusReview quietly (zero sound!); any unresolved checkpoint in task_checkpoints stays intact!
		} else if !isTerminal && !hasWatcher && info.Found && (info.State == "working" || info.State == "waiting") &&
			(cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusReview || cur.Status == domain.StatusPaused || cur.Status == domain.StatusFailed) {
			skipTimeoutPingPong := cur.Status == domain.StatusPaused &&
				(cur.Phase == "超时已暂停" || cur.Phase == "已停止本轮，可继续" || cur.Phase == "外部会话已中断，可继续") &&
				info.State == "waiting"
			skipZeroOutputStorm := silentBg && (cur.Status == domain.StatusReview || cur.Status == domain.StatusPaused) && !replyChanged && s.inReattachBackoff(taskID)
			skipStaleLocalFile := isLocalFileSync && (cur.Status == domain.StatusFailed || cur.Status == domain.StatusPaused) &&
				(info.UpdatedAt.IsZero() || !info.UpdatedAt.After(cur.UpdatedAt.Add(3*time.Second)))
			if !skipTimeoutPingPong && !skipZeroOutputStorm && !skipStaleLocalFile {
				if isLocalFileSync {
					// External Codex/Claude desktop or CLI session is actively working on this sessionId:
					// mirror its running state passively without spawning a conflicting CLI subprocess!
					if cur.Status == domain.StatusPaused || cur.Status == domain.StatusNeedsMe {
						resolveCheckpointsNote = "外部会话已继续执行"
					}
					needTouchOutput := !info.UpdatedAt.IsZero() && (cur.LastOutputAt == nil || info.UpdatedAt.After(*cur.LastOutputAt))
					if cur.Status != domain.StatusRunning || cur.Phase != "外部会话执行中（自动同步）" || cur.LastError != "" || cur.Stalled || needTouchOutput {
						if cur.StartedAt == nil {
							cur.StartedAt = &now
						}
						cur.Status = domain.StatusRunning
						cur.Phase = "外部会话执行中（自动同步）"
						cur.LastError = ""
						cur.NeedsMeSince = nil
						cur.Stalled = false
						if !info.UpdatedAt.IsZero() {
							ts := info.UpdatedAt.UTC()
							cur.LastOutputAt = &ts
						} else {
							cur.LastOutputAt = &now
						}
						changed = true
					}
				} else {
					if info.State == "working" && (cur.Status == domain.StatusPaused || cur.Status == domain.StatusNeedsMe) {
						resolveCheckpointsNote = "桌面端已继续执行"
					}
					reattachFromReview = cur.Status == domain.StatusReview
					reattachFromPaused = cur.Status == domain.StatusPaused
					reattachPrevSummary = cur.Summary
					cur.Status = domain.StatusQueued
					cur.Phase = "正在重连桌面端实时追踪"
					cur.LastError = ""
					cur.NeedsMeSince = nil
					cur.Stalled = false
					cur.QueueOrder = nextOrd
					reattached = true
					changed = true
				}
			}
		} else if !isTerminal && !hasWatcher && info.Found && info.State == "interrupted" && cur.Status == domain.StatusRunning {
			freezeElapsed(cur, now)
			if isAutomationTaskID(cur.ID) {
				recordTerminalTransition(cur, domain.StatusFailed, now)
				cur.Phase = "外部会话已中断"
				cur.LastError = "自动化任务关联的外部会话已中断"
			} else {
				cur.Status = domain.StatusPaused
				cur.Phase = "外部会话已中断，可继续"
			}
			cur.NeedsMeSince = nil
			cur.Stalled = false
			changed = true
		} else if !isTerminal && !hasWatcher && info.Found && !info.Reopened && info.State == "done" &&
			((cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe) ||
				(cur.Status == domain.StatusPaused && localFileFresh && (replyChanged || cur.Phase == "重启待续接" || cur.Phase == "正在自动重连…"))) {
			if cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusPaused {
				resolveCheckpointsNote = "桌面端已完成本轮处理"
			}
			freezeElapsed(cur, now)
			cur.NeedsMeSince = nil
			cur.ActiveCheckpoint = nil
			cur.Stalled = false
			if applyAutoHandoffOnTurnDoneLocked(cur) {
				// Already reassigned remotely during the run -> transition seamlessly into 已转交!
			} else {
				cur.Status = domain.StatusReview
				cur.Phase = "待验收"
			}
			reconcileReleasePipelineOnTaskIdleLocked(cur, now)
			changed = true
		} else if !isTerminal && !hasWatcher && info.Found && !info.Reopened && cur.Status == domain.StatusFailed && info.State == "done" && localFileFresh && (info.Rebound || replyChanged || isTransientDesktopErr(cur.LastError)) {
			cur.LastError = ""
			cur.NeedsMeSince = nil
			cur.ActiveCheckpoint = nil
			cur.Stalled = false
			if !applyAutoHandoffOnTurnDoneLocked(cur) {
				cur.Status = domain.StatusReview
				cur.Phase = "待验收"
			}
			reconcileReleasePipelineOnTaskIdleLocked(cur, now)
			changed = true
		} else if !isTerminal && !hasWatcher && info.Found && (cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || (cur.Status == domain.StatusPaused && localFileFresh)) && info.State == "failed" {
			if cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusPaused {
				resolveCheckpointsNote = "桌面端会话执行异常"
			}
			freezeElapsed(cur, now)
			recordTerminalTransition(cur, domain.StatusFailed, now)
			cur.Phase = "执行异常"
			if cur.LastError == "" {
				cur.LastError = "桌面端会话执行异常"
			}
			cur.NeedsMeSince = nil
			cur.ActiveCheckpoint = nil
			cur.Stalled = false
			reconcileReleasePipelineOnTaskIdleLocked(cur, now)
			changed = true
		}
		if changed {
			// Only bump UpdatedAt when real user-visible progress occurred (status/phase change, new AI reply, or changed files),
			// never on silent Orca pane/worktree/session metadata rebinding!
			if replyChanged || filesMutated || cur.Status != origStatus || cur.Phase != origPhase {
				cur.UpdatedAt = now
			}
			dbChanged = true
		}
		return changed, nil
	})
	if err != nil {
		return nil, "", err
	}
	if rejectedByQuit {
		handleQuitAfterInspect()
		return updated, "", nil
	}
	if rejectedByRace {
		if shouldCloseOrphanedReopen && info.Reopened && info.SessionID != "" {
			s.mu.Lock()
			sessOwned := s.sessions[taskID] != nil
			s.mu.Unlock()
			if !sessOwned {
				closeOrphanedReopen(info.SessionID)
			}
		}
		return updated, "", nil
	}
	if resolveCheckpointsNote != "" {
		_ = s.store.ResolveAllCheckpoints(persistCtx, taskID, resolveCheckpointsNote)
	}
	if dbChanged && updated != nil && updated.Status != preUpdateStatus && isAutomationTaskID(updated.ID) {
		switch updated.Status {
		case domain.StatusFailed:
			s.onTaskTerminalForAutomation(persistCtx, taskID, "failed", "", firstNonEmpty(updated.LastError, "桌面端自动化会话已中断"))
		case domain.StatusReview:
			s.onTaskTerminalForAutomation(persistCtx, taskID, "completed", updated.Summary, "")
		}
	}
	if dbChanged && updated != nil && updated.Status == domain.StatusReview && updated.Source == domain.SourceYunxiao && strings.TrimSpace(updated.ExternalID) != "" {
		if looksLikeAgentReassignedTask(updated.Summary, info.LiveScreen) {
			go s.verifyYunxiaoHandoffAfterTurn(taskID)
		}
	}
	if info.LiveScreen != "" && agents.IsOrcaTUIPickerScreen(info.LiveScreen) {
		s.mu.Lock()
		s.livePickerScreens[taskID] = info.LiveScreen
		s.mu.Unlock()
		s.emit("task:screen", map[string]any{
			"taskId": taskID,
			"screen": info.LiveScreen,
		})
	} else if mergedSyncScreen != "" {
		s.mu.Lock()
		// Never let a slow desktop sync clobber fresher live frames streamed during the sync!
		staleRev := s.liveScreenRev[taskID] != syncPrevRev
		if !staleRev {
			delete(s.livePickerScreens, taskID)
			if _, active := s.sessions[taskID]; active || s.termBurstActive[taskID] {
				s.liveScreens[taskID] = mergedSyncScreen
			}
			s.liveScreenRev[taskID]++
		}
		s.mu.Unlock()
		if !staleRev && mergedSyncScreen != prevLiveScreen {
			s.emit("task:screen", map[string]any{
				"taskId": taskID,
				"screen": mergedSyncScreen,
			})
			_ = s.store.SaveTaskScreen(persistCtx, taskID, mergedSyncScreen)
			s.maybeUploadTaskScreenPeriodic(taskID, mergedSyncScreen)
		}
	}
	if dbChanged && updated != nil && updated.Status != preUpdateStatus {
		switch updated.Status {
		case domain.StatusReview, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusDone, domain.StatusFailed, domain.StatusCancelled:
			_ = s.store.IndexTaskScreenFTS(persistCtx, taskID)
			if updated.Status != domain.StatusCancelled {
				s.uploadTaskScreenAndStepsAsync(taskID)
			}
		}
	}
	if info.Reopened && handleRebound {
		_, _ = s.store.AppendStep(persistCtx, domain.StepEvent{
			TaskID: taskID, RunID: "desktop_sync", Kind: "SYSTEM",
			Title: "检测到 Orca 终端已关闭，已自动在 Orca 中恢复原会话终端：" + info.SessionID,
		})
	}
	if replyChanged && updatedSummary != "" {
		s.clearReattachBackoff(taskID)
		stepTitle := strings.ReplaceAll(strings.TrimSpace(updatedSummary), "\r\n", "\n")
		if runes := []rune(stepTitle); len(runes) > 16000 {
			stepTitle = string(runes[:16000]) + "\n\n…"
		}
		_, _ = s.store.AppendStep(persistCtx, domain.StepEvent{
			TaskID: taskID, RunID: "desktop_sync", Kind: "OUT",
			Title: stepTitle, Raw: updatedSummary,
		})
	}
	if reattached {
		s.mu.Lock()
		delete(s.pendingResumePrompt, taskID)
		if reattachFromReview || reattachFromPaused {
			s.pendingReattachMeta[taskID] = reattachRunMeta{
				fromReview:  reattachFromReview,
				fromPaused:  reattachFromPaused,
				prevSummary: reattachPrevSummary,
			}
		} else {
			delete(s.pendingReattachMeta, taskID)
		}
		s.mu.Unlock()
		if !fastStartup {
			_, _ = s.store.AppendStep(persistCtx, domain.StepEvent{
				TaskID: taskID, RunID: "desktop_sync", Kind: "SYSTEM",
				Title: "检测到桌面端正在继续执行，已自动重新挂载实时进度追踪。",
			})
		}
		s.PromoteQueue(persistCtx)
		if ref, rErr := s.store.GetTask(persistCtx, taskID); rErr == nil && ref != nil {
			updated = ref
		}
	} else if updated != nil && !updated.Status.OccupiesSlot() {
		if prevStatus.OccupiesSlot() {
			s.PromoteQueue(persistCtx)
		}
		// External/desktop-synced turn completion (or already-settled StatusReview with stranded QueuedMessages)
		// must auto-drain pending QueuedMessages FIFO, unless the user explicitly cancelled this turn ("已取消本轮").
		if updated.Status == domain.StatusReview && updated.Phase != "已取消本轮" && len(updated.QueuedMessages) > 0 {
			if s.tryTriggerAutoDrainQueued(persistCtx, taskID, false) {
				dbChanged = true
			}
		}
	}
	if dbChanged || replyChanged || reattached || handleRebound {
		if !s.quitting.Load() {
			s.refreshTrayBadge(persistCtx)
		}
		s.emit("state:changed", nil)
	}

	stateZh := map[string]string{
		"working":     "正在执行中",
		"waiting":     "等待确认",
		"done":        "已完成/空闲",
		"failed":      "异常",
		"interrupted": "已中断（可继续）",
		"unknown":     "状态待确认",
	}[info.State]
	if stateZh == "" {
		stateZh = "在线"
	}
	hint := "已同步桌面端最新状态"
	if reattached {
		hint = "检测到桌面端新对话正在运行，已自动重新接入实时追踪"
	} else if info.Reopened {
		hint = "已从历史对话找回并在 Orca 桌面端重新打开原会话，可直接继续对话"
	} else if handleRebound {
		hint = "已自动重新绑定重启后的 Orca 会话终端，状态：" + stateZh
	} else if replyChanged {
		hint = "已同步桌面端最新回复与文件改动"
	} else if !info.Found {
		hint = "未在桌面端找到活跃会话（可能已被关闭），已刷新本地文件改动"
	} else if len(gitFiles) > 0 {
		hint = fmt.Sprintf("桌面端状态：%s，已同步 %d 个改动文件", stateZh, len(gitFiles))
	} else {
		hint = "已同步桌面端状态：" + stateZh
	}
	return updated, hint, nil
}

// ReconcileDesktopSessions automatically aligns persisted Orca / T3 Code desktop sessions
// with their real live desktop state during startup splash or OS sleep/wake, without requiring manual sync.
func (s *Scheduler) ReconcileDesktopSessions(ctx context.Context) {
	if s.quitting.Load() || !s.desktopReconciling.CompareAndSwap(false, true) {
		return
	}
	defer func() {
		s.desktopStartupReady.Store(true)
		s.desktopReconciling.Store(false)
		s.InvalidateSnapshotCache()
		s.emit("state:changed", nil)
	}()

	needRetry := s.reconcileDesktopPass(ctx, true)
	// Signal boot splash immediately after the fast first pass (~0.5–1.2s) so the UI enters directly into recovered states!
	s.desktopStartupReady.Store(true)
	s.InvalidateSnapshotCache()
	s.emit("state:changed", nil)
	if !needRetry {
		return
	}
	// If any desktop task was temporarily unreachable (e.g. Windows autostart launched StarHelm before Orca Desktop),
	// retry gently at 6s and 15s; if still unreachable afterwards, fall back any still-unattached reconnecting slots to StatusPaused.
	for _, waitDur := range []time.Duration{6 * time.Second, 9 * time.Second} {
		select {
		case <-ctx.Done():
			return
		case <-time.After(waitDur):
		}
		if s.quitting.Load() {
			return
		}
		if !s.reconcileDesktopPass(ctx, false) {
			return
		}
	}
	s.settleUnreachableStartupDesktopTasks(ctx)
}

func (s *Scheduler) settleUnreachableStartupDesktopTasks(ctx context.Context) {
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	changed := false
	for _, t := range tasks {
		if s.isOwnedByOtherHost(t.OwnerHostID) {
			continue
		}
		if (t.StationID != domain.StationOrca && t.StationID != domain.StationT3Code) ||
			(t.Status != domain.StatusRunning && t.Status != domain.StatusNeedsMe) ||
			t.Phase != "正在自动重连…" {
			continue
		}
		s.mu.Lock()
		isLive := s.sessions[t.ID] != nil || s.activeRunID[t.ID] != ""
		s.mu.Unlock()
		if isLive {
			continue
		}
		isAuto := isAutomationTaskID(t.ID)
		_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			if (cur.Status != domain.StatusRunning && cur.Status != domain.StatusNeedsMe) || cur.Phase != "正在自动重连…" {
				return false, nil
			}
			nowS := time.Now().UTC()
			freezeElapsed(cur, nowS)
			if isAuto {
				recordTerminalTransition(cur, domain.StatusFailed, nowS)
				cur.Phase = "重启已中断"
				cur.LastError = "重启后自动化桌面会话不可达，已中断"
			} else {
				cur.Status = domain.StatusPaused
				cur.Phase = "重启待续接"
			}
			return true, nil
		})
		if isAuto {
			s.onTaskTerminalForAutomation(ctx, t.ID, "failed", "", "重启后自动化桌面会话不可达，已中断")
		}
		s.uploadTaskScreenAndStepsAsync(t.ID)
		changed = true
	}
	if changed {
		s.PromoteQueue(ctx)
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
}

func (s *Scheduler) reconcileDesktopPass(ctx context.Context, fastStartup bool) bool {
	curSeq := s.store.MutationSeq()
	selfHost := s.syncSelfHostID()
	if fastStartup && curSeq > 0 {
		s.mu.Lock()
		skip := s.desktopSweepEmptySeq == curSeq && s.desktopSweepEmptyHost == selfHost
		s.mu.Unlock()
		if skip {
			return false
		}
	}
	tasks, err := listTasksByStatusesFast(ctx, s.store,
		domain.StatusRunning,
		domain.StatusNeedsMe,
		domain.StatusPaused,
		domain.StatusReview,
		domain.StatusFailed,
	)
	if err != nil {
		return false
	}
	s.mu.Lock()
	focusedID := s.focusedTaskID
	s.mu.Unlock()
	var candidates []domain.Task
	missingStationForActive := false
	hasLocalExternal := false
	for _, t := range tasks {
		if s.isOwnedByOtherHost(t.OwnerHostID) {
			continue
		}
		if !isExternalSessionStation(t.StationID) {
			continue
		}
		if strings.TrimSpace(t.SessionID) == "" && t.StationID != domain.StationOrca {
			continue
		}
		switch t.Status {
		case domain.StatusPaused, domain.StatusReview, domain.StatusRunning, domain.StatusNeedsMe:
		case domain.StatusFailed:
			// Always allow passive reconciliation for failed external sessions that still carry a SessionID
			// (so an actually-alive working/completed Orca/T3 tab ALWAYS self-heals instead of staying stuck failed!).
			// Auto-reopening closed tabs remains strictly gated on isTransientDesktopErr(t.LastError) below.
			if !isTransientDesktopErr(t.LastError) && strings.TrimSpace(t.SessionID) == "" {
				continue
			}
		default:
			continue
		}
		hasLocalExternal = true
		// Throttle off-focus idle external review/paused/non-transient-failed sweeps to 60s to avoid spawning CLI probes every 10s per card.
		if fastStartup && t.ID != focusedID &&
			(t.Status == domain.StatusReview || t.Status == domain.StatusPaused ||
				(t.Status == domain.StatusFailed && !isTransientDesktopErr(t.LastError))) {
			nowSweep := time.Now()
			s.mu.Lock()
			lastSweep := s.lastT3OffFocusSweep[t.ID]
			if !lastSweep.IsZero() && nowSweep.Sub(lastSweep) < 60*time.Second {
				s.mu.Unlock()
				continue
			}
			s.lastT3OffFocusSweep[t.ID] = nowSweep
			s.mu.Unlock()
		}
		s.mu.Lock()
		isLive := s.sessions[t.ID] != nil || s.activeRunID[t.ID] != ""
		s.mu.Unlock()
		if isLive {
			continue
		}
		if (t.StationID == domain.StationOrca || t.StationID == domain.StationT3Code) && s.inspectDesktopFn == nil {
			if st, ok := s.stationProbe(t.StationID); !ok || st.EffectivePath == "" {
				if t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe || t.Phase == "正在自动重连…" || t.Phase == "重启待续接" {
					missingStationForActive = true
				}
				continue
			}
		}
		candidates = append(candidates, t)
	}
	if len(candidates) == 0 {
		s.mu.Lock()
		if !hasLocalExternal && !missingStationForActive && curSeq > 0 && s.store.MutationSeq() == curSeq {
			s.desktopSweepEmptySeq = curSeq
			s.desktopSweepEmptyHost = selfHost
		} else {
			s.desktopSweepEmptySeq = 0
		}
		s.mu.Unlock()
		return missingStationForActive
	}
	s.mu.Lock()
	s.desktopSweepEmptySeq = 0
	s.mu.Unlock()
	// Prioritize focused, then active/reconnecting/paused tasks first so running terminals attach before background review refreshes!
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].ID == focusedID && candidates[j].ID != focusedID {
			return true
		}
		if candidates[j].ID == focusedID && candidates[i].ID != focusedID {
			return false
		}
		rank := func(st domain.TaskStatus) int {
			switch st {
			case domain.StatusRunning, domain.StatusNeedsMe:
				return 0
			case domain.StatusPaused:
				return 1
			default:
				return 2
			}
		}
		return rank(candidates[i].Status) < rank(candidates[j].Status)
	})
	conc := 2
	if fastStartup && !s.desktopStartupReady.Load() {
		conc = 6
	}
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	var retryUnreachable atomic.Bool
	for _, cand := range candidates {
		if ctx.Err() != nil || s.quitting.Load() {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(t domain.Task) {
			defer wg.Done()
			defer func() { <-sem }()
			isInterrupted := (t.Status == domain.StatusPaused && t.Phase == "重启待续接") ||
				((t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe) && t.Phase == "正在自动重连…")
			allowReopen := isInterrupted || (t.StationID == domain.StationOrca &&
				(t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe ||
					t.Status == domain.StatusPaused ||
					(t.Status == domain.StatusReview && t.ID == focusedID) ||
					(t.Status == domain.StatusFailed && isTransientDesktopErr(t.LastError))))
			timeout := 20 * time.Second
			if allowReopen {
				timeout = 35 * time.Second
			}
			sCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			upd, _, sErr := s.syncDesktopSessionInternal(sCtx, t.ID, allowReopen, fastStartup, true, t.ID == focusedID)
			if isInterrupted {
				s.mu.Lock()
				hasLive := s.sessions[t.ID] != nil || s.activeRunID[t.ID] != ""
				s.mu.Unlock()
				if !hasLive && (sErr != nil || upd == nil ||
					((upd.Status == domain.StatusRunning || upd.Status == domain.StatusNeedsMe) && upd.Phase == "正在自动重连…") ||
					(upd.Status == domain.StatusPaused && upd.Phase == "重启待续接")) {
					retryUnreachable.Store(true)
				}
			}
		}(cand)
	}
	wg.Wait()
	return missingStationForActive || retryUnreachable.Load()
}

// SendTerminalInput forwards interactive keystrokes, control codes, or prompts directly to a live Orca terminal
// and immediately refreshes the rendered terminal screen so StarHelm feels like a native interactive terminal.
func (s *Scheduler) SendTerminalInput(ctx context.Context, taskID, text string, enter, interrupt, raw bool) (string, error) {
	return s.SendTerminalInputWithOpts(ctx, taskID, text, enter, interrupt, raw, false)
}

// SendTerminalInputWithOpts forwards interactive keystrokes or prompts and, when immediate is true,
// triggers CLI-specific mid-turn immediate delivery (such as Antigravity CLI Alt+M flush).
func (s *Scheduler) SendTerminalInputWithOpts(ctx context.Context, taskID, text string, enter, interrupt, raw, immediate bool) (string, error) {
	s.mu.Lock()
	sendMu := s.termSendMu[taskID]
	if sendMu == nil {
		sendMu = &sync.Mutex{}
		s.termSendMu[taskID] = sendMu
	}
	s.mu.Unlock()

	// Preserve strict FIFO ordering when user taps rapid ↑/↓/Enter keys inside /resume or /model pickers
	sendMu.Lock()
	defer sendMu.Unlock()

	trimText := strings.TrimSpace(text)
	isSlashCmd := strings.HasPrefix(trimText, "/")
	emitUserStep := func(runID string) {
		ev := domain.StepEvent{
			TaskID: taskID, RunID: runID, Timestamp: time.Now().Local().Format("15:04:05"),
			Kind: "USER", Title: trimText, CreatedAt: time.Now().UTC(),
		}
		s.emit("task:step", map[string]any{
			"taskId": taskID, "ts": ev.Timestamp, "kind": ev.Kind, "title": ev.Title,
		})
		_, _ = s.store.AppendStep(ctx, ev)
	}

	// Fast path: check active interactive session handle BEFORE touching SQLite so live arrow/TUI keystrokes do zero DB I/O!
	s.resetAutoReopenBackoff(taskID)
	s.clearReattachBackoff(taskID)
	if enter && !raw && !interrupt && trimText != "" && !isSlashCmd {
		s.clearAutoDrainGuard(taskID)
	}
	s.mu.Lock()
	h := s.sessions[taskID]
	if h == nil {
		if parked := s.livePTYs[taskID]; parked != nil && parked.IsAlive() {
			h = parked.(agents.SessionHandle)
		}
	}
	activeRunID := s.activeRunID[taskID]
	s.mu.Unlock()
	watcherGone := false
	if ih, ok := h.(agents.TerminalInteractiveHandle); ok {
		var err error
		if immediate {
			if imh, okImm := h.(agents.ImmediateTerminalHandle); okImm {
				err = imh.SendTerminalInputImmediate(ctx, text, enter, interrupt, raw)
			} else {
				err = ih.SendTerminalInput(ctx, text, enter, interrupt, raw)
			}
		} else {
			err = ih.SendTerminalInput(ctx, text, enter, interrupt, raw)
		}
		if err == nil {
			// If a parked live PTY just received a follow-up prompt, synchronously promote StatusReview/Paused -> StatusRunning
			// BEFORE returning RPC so the UI task list transitions immediately on the same frame!
			if activeRunID == "" {
				shouldPromote := enter && !raw && !interrupt && trimText != "" && !isSlashCmd
				if !shouldPromote {
					if tc, ok := ih.(agents.TurnActiveChecker); ok && tc.IsTurnActive() {
						shouldPromote = true
					}
				}
				if shouldPromote {
					s.handlePTYTurnActive(ctx, taskID)
					s.mu.Lock()
					activeRunID = s.activeRunID[taskID]
					s.mu.Unlock()
				}
			}
			// Keep CLI slash control commands (/model, /help, /skills...) in the terminal only; never pollute business chat bubbles!
			if enter && !raw && !interrupt && trimText != "" && !isSlashCmd {
				emitUserStep(activeRunID)
			}
			return "", nil
		}
		errMsg := err.Error()
		// If an outgoing Orca handle just detached/stopped mid-transition, fall through cleanly to direct SQLite SessionID send.
		detachedTransition := strings.Contains(errMsg, "已停止或已分离") || strings.Contains(errMsg, "不支持直接终端键盘交互")
		if !agents.IsOrcaTerminalGoneErr("", err) && !detachedTransition {
			return "", err
		}
		// Active handle's Orca terminal was closed: cleanly retire the dead watcher so recovery + burst attach cleanly to the reopened tab!
		watcherGone = agents.IsOrcaTerminalGoneErr("", err)
		s.mu.Lock()
		if rid := s.activeRunID[taskID]; rid != "" {
			s.abortedRuns[rid] = time.Now().UTC()
			delete(s.reattachRuns, rid)
		}
		if s.sessions[taskID] == h {
			delete(s.sessions, taskID)
			delete(s.activeRunID, taskID)
			delete(s.lastStepTouch, taskID)
		}
		delete(s.pendingReattachMeta, taskID)
		s.mu.Unlock()
		_ = h.Detach()
	}

	t, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || t == nil {
		return "", errors.New("任务不存在")
	}
	if t.StationID != domain.StationOrca {
		// Dormant/evicted native PTY or locally handed-off review/paused task: continue via SendSteer!
		isLocalFollowUpState := t.Status == domain.StatusPaused || t.Status == domain.StatusReview || t.Status == domain.StatusShelved
		canResume := isLocalFollowUpState && t.StationID != "" && t.StationID != domain.StationID("external") &&
			((t.Detachable && strings.TrimSpace(t.SessionID) != "") || t.Status == domain.StatusReview || t.Status == domain.StatusPaused)
		if canResume && enter && !raw && !interrupt && trimText != "" && !isSlashCmd {
			return "", s.SendSteerWithOpts(ctx, taskID, trimText, immediate)
		}
		if t.Status == domain.StatusFailed || t.Status == domain.StatusDone || t.Status == domain.StatusInbox || !canResume {
			return "", errors.New("当前终端会话已结束且不可自动续接，请重新派发任务")
		}
		return "", errors.New("当前任务工位终端已休眠，请发送文本指令自动续接")
	}
	sid := strings.TrimSpace(t.SessionID)
	if strings.HasPrefix(sid, "orca_session_id:") {
		return "", errors.New("该会话不是托管终端，无法直接发送终端按键")
	}
	isLocalFollowUpPrompt := (t.Status == domain.StatusPaused || t.Status == domain.StatusReview || t.Status == domain.StatusShelved) &&
		enter && !raw && !interrupt && trimText != "" && !isSlashCmd
	if sid == "" || watcherGone {
		hasSavedResume := false
		if sid == "" && t.OrcaPaneKey == "" && t.OrcaResumeCmd == "" && t.OrcaSessionID == "" {
			if savedScr, sErr := s.store.GetTaskScreen(ctx, taskID); sErr == nil && agents.ExtractOrcaScreenResumeCommand(savedScr) != "" {
				hasSavedResume = true
			}
			if !hasSavedResume {
				if isLocalFollowUpPrompt {
					// Task handed off to this host (no local Orca terminal yet): launch a fresh local Orca turn with handoff context!
					return "", s.SendSteerWithOpts(ctx, taskID, trimText, immediate)
				}
				return "", errors.New("该会话不是托管终端，无法直接发送终端按键")
			}
		}
		recCtx, recCancel := context.WithTimeout(ctx, 25*time.Second)
		upd, _, recErr := s.syncDesktopSessionWithOpts(recCtx, taskID, true, true)
		recCancel()
		if recErr != nil || upd == nil || strings.TrimSpace(upd.SessionID) == "" || strings.HasPrefix(strings.TrimSpace(upd.SessionID), "orca_session_id:") {
			if isLocalFollowUpPrompt {
				return "", s.SendSteerWithOpts(ctx, taskID, trimText, immediate)
			}
			return "", errors.New("未能恢复 Orca 托管终端，请点击「打开桌面端」检查会话")
		}
		sid = strings.TrimSpace(upd.SessionID)
		t = upd
	}

	// No active watcher (e.g., task in review/paused/failed while Orca terminal is still open): send directly!
	station, ok := s.stationProbe(t.StationID)
	if !ok || station.EffectivePath == "" {
		return "", errors.New("Orca 工位未就绪")
	}
	// Speculatively start the burst reader 150ms into send so `orca.exe terminal read` boots in parallel with send teardown!
	sendStartedAt := time.Now()
	var specGen atomic.Uint64
	var specCancelled atomic.Bool
	specTimer := time.AfterFunc(150*time.Millisecond, func() {
		if !s.quitting.Load() && !specCancelled.Load() {
			g := s.startIdleTermBurst(taskID, station.EffectivePath, sid)
			specGen.Store(g)
			if specCancelled.Load() && g != 0 {
				s.mu.Lock()
				if s.termBurstGen[taskID] == g {
					s.termBurstHotUntil[taskID] = time.Time{}
					s.termBurstUntil[taskID] = time.Time{}
				}
				s.mu.Unlock()
			}
		}
	})
	if err := agents.SendOrcaTerminalInputWithOpts(ctx, station.EffectivePath, sid, text, enter, interrupt, raw, immediate, t.SubAgent); err != nil {
		specCancelled.Store(true)
		specTimer.Stop()
		// Expire speculative burst ONLY if it already fired and wasn't superseded by a newer burst generation.
		if g := specGen.Load(); g != 0 {
			s.mu.Lock()
			if s.termBurstGen[taskID] == g {
				s.termBurstHotUntil[taskID] = time.Time{}
				s.termBurstUntil[taskID] = time.Time{}
			}
			s.mu.Unlock()
		}
		// If the stored handle rotated or tab was closed, auto-rebind/reopen (fastStartup=true avoids slow 12s scrollback) and retry once!
		recCtx, recCancel := context.WithTimeout(ctx, 25*time.Second)
		upd, _, recErr := s.syncDesktopSessionWithOpts(recCtx, taskID, true, true)
		recCancel()
		if recErr != nil || upd == nil || strings.TrimSpace(upd.SessionID) == "" || strings.TrimSpace(upd.SessionID) == sid {
			return "", err
		}
		sid = strings.TrimSpace(upd.SessionID)
		t = upd
		sendStartedAt = time.Now()
		if retryErr := agents.SendOrcaTerminalInputWithOpts(ctx, station.EffectivePath, sid, text, enter, interrupt, raw, immediate, t.SubAgent); retryErr != nil {
			return "", retryErr
		}
	}
	specTimer.Stop()
	isFollowUpSubmit := enter && !raw && !interrupt && trimText != "" && !isSlashCmd
	if isFollowUpSubmit {
		emitUserStep("term_input")
	}
	// Immediately extend & wake the hot burst loop so every repaint frame streams back-to-back with zero idle sleep!
	s.startIdleTermBurst(taskID, station.EffectivePath, sid)

	// Fast-path immediate state transition for Orca review/paused/failed terminals (or running without watcher
	// during queued-message handoff): follow-up prompt was ALREADY delivered into Orca, so mount live watcher immediately!
	promotedImmediately := false
	s.mu.Lock()
	_, hasWatcherNow := s.sessions[taskID]
	s.mu.Unlock()
	needWatcherMount := t.Status == domain.StatusReview || t.Status == domain.StatusPaused || t.Status == domain.StatusFailed ||
		(t.Status == domain.StatusRunning && !hasWatcherNow)
	if isFollowUpSubmit && needWatcherMount {
		nextOrd := s.nextQueueOrder(ctx)
		var prevWasReview bool
		var prevSummary string
		var queuedOK bool
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusReview && cur.Status != domain.StatusPaused && cur.Status != domain.StatusFailed && cur.Status != domain.StatusRunning {
				return false, nil
			}
			prevWasReview = cur.Status == domain.StatusReview
			prevSummary = cur.Summary
			cur.Status = domain.StatusQueued
			cur.ActiveRunID = ""
			cur.Phase = "终端交互执行中"
			cur.LastError = ""
			cur.NeedsMeSince = nil
			cur.Stalled = false
			cur.QueueOrder = nextOrd
			queuedOK = true
			return true, nil
		})
		if queuedOK {
			promotedImmediately = true
			s.mu.Lock()
			delete(s.lastCheckpointNotify, taskID)
			delete(s.pendingResumePrompt, taskID)
			s.pendingReattachMeta[taskID] = reattachRunMeta{
				fromReview:    prevWasReview,
				prevSummary:   prevSummary,
				recentInputAt: sendStartedAt,
			}
			s.mu.Unlock()
			_ = s.store.ResolveAllCheckpoints(ctx, taskID, "终端已发送新指令，继续执行")
			s.PromoteQueue(ctx)
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
		}
	}

	// Fallback SyncDesktopSession reattach when task was already running/needs_me without a watcher (or watcherGone).
	if !promotedImmediately && isFollowUpSubmit &&
		(watcherGone || t.Status == domain.StatusReview || t.Status == domain.StatusPaused || t.Status == domain.StatusFailed || t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe) {
		s.mu.Lock()
		alreadySyncing := s.termSyncPending[taskID]
		if !alreadySyncing {
			s.termSyncPending[taskID] = true
			delete(s.termSyncDirty, taskID)
		} else {
			s.termSyncDirty[taskID] = true
		}
		s.mu.Unlock()
		if !alreadySyncing {
			go func() {
				defer func() {
					s.mu.Lock()
					delete(s.termSyncPending, taskID)
					delete(s.termSyncDirty, taskID)
					s.mu.Unlock()
				}()
				for round := 0; round < 4; round++ {
					time.Sleep(450 * time.Millisecond)
					if s.quitting.Load() {
						return
					}
					s.mu.Lock()
					delete(s.termSyncDirty, taskID)
					s.mu.Unlock()
					sCtx, sCancel := context.WithTimeout(context.Background(), 15*time.Second)
					upd, _, _ := s.SyncDesktopSession(sCtx, taskID)
					sCancel()
					if !s.quitting.Load() && (upd == nil || upd.Status == domain.StatusReview || upd.Status == domain.StatusPaused || upd.Status == domain.StatusFailed) {
						s.mu.Lock()
						_, hasW := s.sessions[taskID]
						dirtyNow := s.termSyncDirty[taskID]
						s.mu.Unlock()
						if !hasW && !dirtyNow {
							time.Sleep(1500 * time.Millisecond)
							if !s.quitting.Load() {
								sCtx2, sCancel2 := context.WithTimeout(context.Background(), 15*time.Second)
								_, _, _ = s.SyncDesktopSession(sCtx2, taskID)
								sCancel2()
							}
						}
					}
					s.mu.Lock()
					again := s.termSyncDirty[taskID]
					s.mu.Unlock()
					if !again {
						return
					}
				}
			}()
		}
	}
	return "", nil
}

// startIdleTermBurst runs a coalesced 8-second high-frequency screen refresh loop for an idle/review Orca terminal
// whenever the user interacts with it (/resume, /model, arrow keys, Esc, prompts), streaming every visual frame via SSE.
func (s *Scheduler) startIdleTermBurst(taskID, exePath, sid string) uint64 {
	if taskID == "" || exePath == "" || sid == "" {
		return 0
	}
	now := time.Now()
	s.mu.Lock()
	hotDur := 2500 * time.Millisecond
	burstDur := 8 * time.Second
	if s.isTaskFocusedLocked(taskID) {
		hotDur = 4 * time.Second
		burstDur = 20 * time.Second
	}
	s.termBurstHotUntil[taskID] = now.Add(hotDur)
	s.termBurstUntil[taskID] = now.Add(burstDur)
	already := s.termBurstActive[taskID]
	// Only bump generation when starting fresh or switching to a different terminal handle (never cancel an in-flight speculative read for the same sid!).
	if !already || s.termBurstSID[taskID] != sid {
		s.termBurstGen[taskID]++
		s.termBurstSID[taskID] = sid
	}
	gen := s.termBurstGen[taskID]
	ch := s.termBurstWake[taskID]
	if ch == nil {
		ch = make(chan struct{}, 1)
		s.termBurstWake[taskID] = ch
	}
	if !already {
		s.termBurstActive[taskID] = true
	}
	s.mu.Unlock()

	select {
	case ch <- struct{}{}:
	default:
	}
	if already {
		return gen
	}
	go func() {
		var lastEmitted string
		var lastRawScreen string
		var lastReadStart time.Time
		var exitedClean bool
		var triggeredActiveSync bool
		var lastSeenGen uint64
		var burstResumeCmd string
		if meta, mErr := s.store.GetTaskMeta(context.Background(), taskID); mErr == nil && meta != nil {
			burstResumeCmd = meta.OrcaResumeCmd
		}
		defer func() {
			s.mu.Lock()
			if !exitedClean {
				delete(s.termBurstActive, taskID)
			}
			scr := s.liveScreens[taskID]
			_, hasW := s.sessions[taskID]
			if !hasW && !s.termBurstActive[taskID] {
				delete(s.liveScreens, taskID)
				delete(s.termBurstHotUntil, taskID)
				delete(s.termBurstUntil, taskID)
				delete(s.termBurstWake, taskID)
				delete(s.termBurstGen, taskID)
				delete(s.termBurstSID, taskID)
			}
			s.mu.Unlock()
			if scr != "" {
				if meta, mErr := s.store.GetTaskMeta(context.Background(), taskID); mErr == nil && meta != nil && meta.Status != domain.StatusArchived {
					_ = s.store.SaveTaskScreen(context.Background(), taskID, scr)
				}
			}
		}()
		for {
			if s.quitting.Load() {
				return
			}
			now := time.Now()
			s.mu.Lock()
			_, hasWatcher := s.sessions[taskID]
			hotUntil := s.termBurstHotUntil[taskID]
			until := s.termBurstUntil[taskID]
			curGen := s.termBurstGen[taskID]
			curSID := s.termBurstSID[taskID]
			if curSID == "" {
				curSID = sid
			}
			if hasWatcher || now.After(until) {
				// Clear active flag atomically under the same lock so a concurrent keypress never drops its burst!
				delete(s.termBurstActive, taskID)
				exitedClean = true
				s.mu.Unlock()
				return
			}
			if curGen != lastSeenGen {
				lastSeenGen = curGen
				lastRawScreen = ""
				triggeredActiveSync = false
			}
			s.mu.Unlock()

			target := 160 * time.Millisecond
			if now.Before(hotUntil) {
				target = 60 * time.Millisecond
			}
			wait := target
			if !lastReadStart.IsZero() {
				wait = target - time.Since(lastReadStart)
				if wait < 30*time.Millisecond {
					wait = 30 * time.Millisecond
				}
			}
			timer := time.NewTimer(wait)
			select {
			case <-ch:
				timer.Stop()
			case <-timer.C:
			}
			if s.quitting.Load() {
				return
			}
			lastReadStart = time.Now()
			rCtx, rCancel := context.WithTimeout(context.Background(), 6*time.Second)
			screen, summary, termStatus, exitCmd, rErr := agents.ReadOrcaTerminalScreenWithExit(rCtx, exePath, curSID)
			rCancel()
			if rErr == nil && (strings.EqualFold(termStatus, "exited") || exitCmd != "") {
				if exitCmd != "" && burstResumeCmd == "" {
					burstResumeCmd = exitCmd
					pCtx, pCancel := context.WithTimeout(context.Background(), 3*time.Second)
					_, _ = s.store.UpdateTask(pCtx, taskID, func(cur *domain.Task) (bool, error) {
						if strings.TrimSpace(cur.OrcaResumeCmd) != "" {
							return false, nil
						}
						cur.OrcaResumeCmd = exitCmd
						return true, nil
					})
					pCancel()
				}
				if !triggeredActiveSync {
					triggeredActiveSync = true
					go func(tid string) {
						sCtx, sCancel := context.WithTimeout(context.Background(), 30*time.Second)
						defer sCancel()
						_, _, _ = s.syncDesktopSessionWithOpts(sCtx, tid, true, true)
					}(taskID)
				}
				continue
			}
			if rErr == nil && screen != "" {
				if agents.IsOrcaTUIPickerScreen(screen) {
					if screen == lastRawScreen {
						continue
					}
					s.mu.Lock()
					genValid := !s.quitting.Load() && s.termBurstActive[taskID] && s.termBurstGen[taskID] == curGen
					if genValid {
						s.livePickerScreens[taskID] = screen
					}
					s.mu.Unlock()
					if !genValid {
						continue
					}
					lastRawScreen = screen
					// Deduplicate static TUI picker frames and never emit after reset/generation bump!
					if screen != lastEmitted {
						lastEmitted = screen
						s.emitSerializedFullTermScreen(taskID, screen, summary)
					}
				} else {
					var merged string
					usedSSOT := false
					ssotCtx, ssotCancel := context.WithTimeout(context.Background(), 3*time.Second)
					if ssotScr, ok := agents.ResolveOrcaTranscriptScreen(ssotCtx, exePath, curSID, taskID, burstResumeCmd, screen); ok && ssotScr != "" {
						merged = ssotScr
						usedSSOT = true
					}
					ssotCancel()
					if usedSSOT && merged == lastEmitted {
						lastRawScreen = screen
						continue
					}
					if !usedSSOT && screen == lastRawScreen {
						continue
					}
					s.mu.Lock()
					burstPrevRev := s.liveScreenRev[taskID]
					s.mu.Unlock()
					var latestPrev string
					if !usedSSOT {
						latestPrev = s.loadLiveScreenBase(context.Background(), taskID)
						// Merge outside global s.mu so 512KB screen stitching never blocks Snapshot/SendTerminalInput!
						merged = agents.MergeOrcaScreenHistory(latestPrev, screen)
					}
					canUpdate := false
					s.mu.Lock()
					if !s.quitting.Load() && s.sessions[taskID] == nil && s.termBurstActive[taskID] && s.termBurstGen[taskID] == curGen {
						if !usedSSOT && s.liveScreenRev[taskID] != burstPrevRev && s.liveScreens[taskID] != "" {
							newestBase := s.liveScreens[taskID]
							s.mu.Unlock()
							merged = agents.MergeOrcaScreenHistory(newestBase, screen)
							s.mu.Lock()
						}
						if !s.quitting.Load() && s.sessions[taskID] == nil && s.termBurstActive[taskID] && s.termBurstGen[taskID] == curGen {
							canUpdate = true
							delete(s.livePickerScreens, taskID)
							if merged != latestPrev {
								s.liveScreens[taskID] = merged
								s.liveScreenRev[taskID]++
							}
						}
					}
					s.mu.Unlock()
					if !canUpdate {
						continue
					}
					lastRawScreen = screen
					// Always emit when transitioning back from a dismissed picker (lastEmitted != merged) even if merged == latestPrev!
					if merged != lastEmitted {
						lastEmitted = merged
						s.emitSerializedFullTermScreen(taskID, merged, summary)
					}
					// If the terminal visibly started live execution, reattach full watcher immediately instead of waiting!
					if !triggeredActiveSync && agents.OrcaScreenShowsLiveExecution(screen) {
						triggeredActiveSync = true
						go func(tid string) {
							sCtx, sCancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer sCancel()
							_, _, _ = s.SyncDesktopSession(sCtx, tid)
						}(taskID)
					}
				}
			}
		}
	}()
	return gen
}

// ReadImageThumbnail returns a cached high-DPI JPEG preview data URL for fast inline image display.
func (s *Scheduler) ReadImageThumbnail(filePath, mimeHint string) (string, error) {
	return s.workspace.ReadImageThumbnailFromPath(filePath, mimeHint, 1080)
}

// LoadTerminalHistory backfills full retained scrollback history from Orca and stitches it above the live screen.
func (s *Scheduler) LoadTerminalHistory(ctx context.Context, taskID string) (string, error) {
	t, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || t == nil {
		return "", errors.New("任务不存在")
	}
	if t.StationID != domain.StationOrca {
		return "", errors.New("当前工位不支持终端历史回溯")
	}
	sid := strings.TrimSpace(t.SessionID)
	if sid == "" || strings.HasPrefix(sid, "orca_session_id:") {
		return "", errors.New("当前会话没有可读取的托管终端")
	}
	station, ok := s.stationProbe(t.StationID)
	if !ok || station.EffectivePath == "" {
		return "", errors.New("Orca 工位未就绪")
	}
	fullScr, summary, _, fromTranscript, err := agents.ReadOrcaTerminalFullScreenForTask(ctx, station.EffectivePath, sid, t.ID, t.OrcaResumeCmd)
	if err != nil {
		if agents.IsOrcaTerminalGoneErr("", err) {
			if upd, _, rErr := s.syncDesktopSessionWithOpts(ctx, taskID, false, true); rErr == nil && upd != nil && strings.TrimSpace(upd.SessionID) != "" && strings.TrimSpace(upd.SessionID) != sid {
				sid = strings.TrimSpace(upd.SessionID)
				fullScr, summary, _, fromTranscript, err = agents.ReadOrcaTerminalFullScreenForTask(ctx, station.EffectivePath, sid, t.ID, upd.OrcaResumeCmd)
			}
		}
		if err != nil {
			if existing, _ := s.store.GetTaskScreen(ctx, taskID); existing != "" {
				return existing, nil
			}
			return "", err
		}
	}
	existing, _ := s.store.GetTaskScreen(ctx, taskID)
	if fullScr == "" {
		if existing != "" {
			return existing, nil
		}
		return t.LiveScreen, nil
	}
	s.mu.Lock()
	// Prefer live in-memory scrollback over stale SQLite during active runs so we never lose live turns!
	if live := s.liveScreens[taskID]; live != "" {
		existing = live
	}
	s.mu.Unlock()
	// Perform O(N) screen stitching OUTSIDE global s.mu so Snapshot/SendTerminalInput never block!
	merged := fullScr
	if !fromTranscript && existing != "" && len(existing) > len(fullScr)+200 {
		merged = agents.MergeOrcaScreenHistory(existing, fullScr)
	}
	emitMu := s.taskScreenEmitMu(taskID)
	emitMu.Lock()
	defer emitMu.Unlock()
	s.mu.Lock()
	sameAsSent := s.lastSentScreen[taskID] == merged && merged != ""
	var nextSeq uint64
	if !sameAsSent {
		nextSeq = s.lastSentSeq[taskID] + 1
		s.lastSentSeq[taskID] = nextSeq
		s.lastSentScreen[taskID] = merged
		s.lastSentLineCount[taskID] = strings.Count(merged, "\n")
		delete(s.lastSentMainHash, taskID)
		if tm := s.screenFlushTimers[taskID]; tm != nil {
			tm.Stop()
			delete(s.screenFlushTimers, taskID)
		}
		delete(s.pendingScreenEmit, taskID)
	}
	if s.sessions[taskID] != nil || s.termBurstActive[taskID] {
		s.liveScreens[taskID] = merged
		s.liveScreenRev[taskID]++
	} else {
		delete(s.liveScreens, taskID)
	}
	s.mu.Unlock()

	if !sameAsSent {
		s.emit("task:screen", map[string]any{
			"taskId":  taskID,
			"seq":     nextSeq,
			"screen":  merged,
			"summary": summary,
			"prepend": true,
		})
	}
	_ = s.store.SaveTaskScreen(ctx, taskID, merged)
	return merged, nil
}

// GenerateCloseComment drafts/polishes a completion or workflow-transition comment via Helper AI.
func (s *Scheduler) GenerateCloseComment(ctx context.Context, req domain.GenerateCloseCommentRequest) (domain.GenerateCloseCommentResult, error) {
	cfg, _ := s.store.LoadSettings(ctx)
	var task *domain.Task
	if strings.TrimSpace(req.TaskID) != "" {
		task, _ = s.store.GetTask(ctx, req.TaskID)
	}
	s.mu.Lock()
	stations := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()
	return sources.GenerateCloseComment(ctx, cfg, task, req, stations)
}

// ProbeDWS checks live availability of local DingTalk Workspace CLI (dws).
func (s *Scheduler) ProbeDWS(ctx context.Context) domain.DWSStatus {
	cfg, _ := s.store.LoadSettings(ctx)
	return sources.ProbeDWS(ctx, cfg)
}

// SearchDingTalkGroups searches DingTalk groups via dws for reply target selection.
func (s *Scheduler) SearchDingTalkGroups(ctx context.Context, query string) ([]sources.DingTalkGroupCandidate, error) {
	cfg, _ := s.store.LoadSettings(ctx)
	return sources.SearchDingTalkGroups(ctx, cfg, query)
}

// PolishDingTalkReply runs multi-style AI reply polishing via configured API or local Claude/Codex CLI.
func (s *Scheduler) PolishDingTalkReply(ctx context.Context, req domain.PolishReplyRequest) (domain.PolishReplyResult, error) {
	cfg, _ := s.store.LoadSettings(ctx)
	var task *domain.Task
	if strings.TrimSpace(req.TaskID) != "" {
		task, _ = s.store.GetTask(ctx, req.TaskID)
		if task != nil {
			if live := s.loadLiveScreenBase(ctx, task.ID); live != "" {
				task.LiveScreen = live
			}
		}
	}
	if strings.EqualFold(strings.TrimSpace(req.Style), "my_voice") && (req.VoiceProfile == nil || !req.VoiceProfile.Ready) {
		prof := s.GetDingTalkVoiceProfile(ctx)
		persistedReady := prof.Ready
		if !persistedReady && prof.SampleCount >= 3 {
			// Synthesize an instant (<1ms) local profile from cached samples without blocking reply polishing
			samples := s.getVoiceSamplesSnapshot(ctx)
			localProf := sources.BuildLocalDingTalkVoiceProfile(samples)
			if localProf.Ready {
				prof = localProf
			}
		}
		if !persistedReady && cfg.DingTalkVoiceLearnEnabled && !s.dtVoiceLearning.Load() {
			// Trigger detached background learning so future replies get full AI-distilled voice without stalling this click
			s.mu.Lock()
			bgParent := s.bgCtx
			s.mu.Unlock()
			if bgParent != nil {
				go func() {
					lCtx, cancel := context.WithTimeout(bgParent, 90*time.Second)
					defer cancel()
					_, _ = s.LearnDingTalkVoiceProfile(lCtx, false)
				}()
			}
		}
		if prof.Ready {
			cp := prof
			req.VoiceProfile = &cp
		}
	}
	s.mu.Lock()
	stations := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()
	res, err := sources.PolishDingTalkReply(ctx, cfg, task, req, stations)
	if err == nil && strings.TrimSpace(res.Reply) != "" {
		// Exclude AI-polished AND fallback-template outputs so manual copy-paste into DingTalk never feeds back into "My Voice".
		s.MarkDingTalkVoiceExcluded(ctx, "", res.Reply)
	}
	return res, err
}

func (s *Scheduler) seedKnownDingTalkContactsFromStore(_ context.Context) {
	s.dtKnownSeedMu.Lock()
	defer s.dtKnownSeedMu.Unlock()
	if !s.dtKnownSeedAt.IsZero() && time.Since(s.dtKnownSeedAt) < 60*time.Second {
		return
	}
	qCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tasks, err := s.store.ListTasksLight(qCtx)
	if err != nil || len(tasks) == 0 {
		return
	}
	known := make([]domain.DingTalkPersonOption, 0, 32)
	seen := map[string]bool{}
	for _, t := range tasks {
		oid := strings.TrimSpace(t.DingTalkSenderID)
		name := strings.TrimSpace(t.SourceRequester)
		if oid == "" || name == "" || strings.HasPrefix(oid, "cid") || seen[oid] {
			continue
		}
		seen[oid] = true
		grp := strings.TrimSpace(t.SourceChannel)
		if grp == "单聊" || strings.EqualFold(grp, name) {
			grp = "单聊"
		}
		known = append(known, domain.DingTalkPersonOption{
			OpenDingTalkID: oid,
			Name:           name,
			DisplayName:    name,
			GroupName:      grp,
		})
	}
	if len(known) > 0 {
		sources.SeedKnownDingTalkPeople(known)
	}
	s.dtKnownSeedAt = time.Now()
}

// GetDingTalkReplyContext resolves original DingTalk chat type (group/dm), quote message, sender ID, group members,
// and smart target/draft recommendations from the agent's latest output.
func (s *Scheduler) GetDingTalkReplyContext(ctx context.Context, taskID string) (domain.DingTalkReplyContext, error) {
	cfg, _ := s.store.LoadSettings(ctx)
	s.seedKnownDingTalkContactsFromStore(ctx)
	var task *domain.Task
	if strings.TrimSpace(taskID) != "" {
		task, _ = s.store.GetTask(ctx, taskID)
		if task != nil {
			if live := s.loadLiveScreenBase(ctx, task.ID); live != "" {
				task.LiveScreen = live
			}
		}
	}
	return sources.ResolveDingTalkReplyContext(ctx, cfg, task)
}

// ListDingTalkDirectory returns selectable DingTalk groups and colleagues (cached for instant modal UX).
func (s *Scheduler) ListDingTalkDirectory(ctx context.Context, refresh bool) (domain.DingTalkDirectory, error) {
	cfg, _ := s.store.LoadSettings(ctx)
	s.seedKnownDingTalkContactsFromStore(ctx)
	return sources.ListDingTalkDirectory(ctx, cfg, refresh)
}

// ListDingTalkGroupMembers returns selectable user members for a specific DingTalk group.
func (s *Scheduler) ListDingTalkGroupMembers(ctx context.Context, groupID, groupName string) ([]domain.DingTalkPersonOption, error) {
	cfg, _ := s.store.LoadSettings(ctx)
	return sources.ListDingTalkGroupMembers(ctx, cfg, groupID, groupName)
}

func buildDingTalkReplyDedupKey(taskSyncKey string, req domain.DingTalkReplyRequest) string {
	targetScope := strings.ToLower(strings.TrimSpace(req.TargetMode)) + ":" + firstNonEmpty(strings.TrimSpace(req.TargetID), strings.TrimSpace(req.Target))
	hashInput := targetScope + "\x00" + strings.TrimSpace(req.Content)
	if len(req.Attachments) > 0 {
		parts := make([]string, 0, len(req.Attachments))
		for _, a := range req.Attachments {
			attPath := strings.TrimSpace(a.Path)
			attPart := strings.TrimSpace(a.Name) + "|" + attPath
			if attPath == "" {
				if dataB64 := strings.TrimSpace(a.DataBase64); dataB64 != "" {
					attPart += "|b64:" + syncShortHash(dataB64)
				}
			}
			parts = append(parts, attPart)
		}
		hashInput += "\x00att:" + strings.Join(parts, ",")
	}
	return fmt.Sprintf("dt_reply:%s:%s:%s", taskSyncKey, strings.TrimSpace(req.RefMsgID), syncShortHash(hashInput))
}

// SendDingTalkReply delivers a user-confirmed reply via dws or falls back to clipboard + DingTalk launch.
func (s *Scheduler) SendDingTalkReply(ctx context.Context, req domain.DingTalkReplyRequest, copyAndOpen func(string) error) (domain.DingTalkReplyResult, error) {
	cfg, _ := s.store.LoadSettings(ctx)

	taskID := strings.TrimSpace(req.TaskID)
	var taskMeta *domain.Task
	taskSyncKey := ""
	if taskID != "" && s.store != nil {
		if meta, mErr := s.store.GetTaskMeta(ctx, taskID); mErr == nil && meta != nil {
			taskMeta = meta
			taskSyncKey = taskCanonicalSyncKey(*meta)
		}
	}
	if taskSyncKey == "" {
		taskSyncKey = firstNonEmpty(taskID, strings.TrimSpace(req.TargetID), strings.TrimSpace(req.Target), "adhoc")
	}

	dedupKey := buildDingTalkReplyDedupKey(taskSyncKey, req)
	const dtReplyDedupWindow = 2 * time.Minute

	releaseLease, won := s.acquireShortSyncLease(ctx, "dt_reply:"+taskSyncKey, 30*time.Second)
	if !won {
		if s.store != nil {
			if already, hErr := s.store.HasRecentWritebackKey(ctx, dedupKey, dtReplyDedupWindow); hErr == nil && already {
				return domain.DingTalkReplyResult{
					Sent:    true,
					Method:  "idempotent_skip",
					Target:  req.Target,
					Message: "该钉钉回复刚刚已发送，已跳过重复发送。",
				}, nil
			}
		}
		return domain.DingTalkReplyResult{}, errors.New("另一台主机正在发送该任务的钉钉回复，请稍后再试")
	}
	defer releaseLease()

	if s.store != nil {
		if already, hErr := s.store.HasRecentWritebackKey(ctx, dedupKey, dtReplyDedupWindow); hErr == nil && already {
			return domain.DingTalkReplyResult{
				Sent:    true,
				Method:  "idempotent_skip",
				Target:  req.Target,
				Message: "该钉钉回复刚刚已发送，已跳过重复发送。",
			}, nil
		}
	}

	// Mark StarHelm-sent replies as excluded BEFORE sending so neither immediate DingTalk stream echoes
	// nor future history scans ever ingest them into "My Voice" (prevents self-reinforcing overfitting).
	if strings.TrimSpace(req.Content) != "" {
		s.MarkDingTalkVoiceExcluded(ctx, "", req.Content)
	}
	sendFn := s.sendDingTalkReplyFn
	if sendFn == nil {
		sendFn = sources.SendDingTalkReply
	}
	res, err := sendFn(ctx, cfg, req, copyAndOpen)
	if err != nil {
		return res, err
	}
	if res.Sent && strings.TrimSpace(res.MessageID) != "" {
		s.MarkDingTalkVoiceExcluded(ctx, res.MessageID, req.Content)
	}
	bodyPreview := strings.TrimSpace(req.Content)
	if bodyPreview == "" && res.SentAttachments > 0 {
		bodyPreview = fmt.Sprintf("发送了 %d 个文件/图片", res.SentAttachments)
	}
	if res.Sent && s.store != nil {
		srcKind := domain.SourceDingTalkDida
		extID := strings.TrimSpace(req.RefMsgID)
		if taskMeta != nil {
			srcKind = taskMeta.Source
			if strings.TrimSpace(taskMeta.ExternalID) != "" {
				extID = taskMeta.ExternalID
			}
		}
		_ = s.store.RecordWritebackSuccess(ctx, dedupKey, taskID, srcKind, extID, bodyPreview)
	}
	if taskID != "" {
		modeStr := "群聊"
		if strings.EqualFold(req.TargetMode, "dm") {
			modeStr = "单聊"
		}
		var extras []string
		if req.Quote && strings.TrimSpace(req.RefMsgID) != "" {
			extras = append(extras, "引用")
		}
		if req.AtAll {
			extras = append(extras, "@所有人")
		} else if len(req.Mentions) > 0 {
			names := make([]string, 0, len(req.Mentions))
			for _, m := range req.Mentions {
				nm := strings.TrimSpace(m.Name)
				if nm == "" {
					nm = m.OpenDingTalkID
				}
				if nm != "" {
					names = append(names, "@"+nm)
				}
			}
			if len(names) > 0 {
				extras = append(extras, strings.Join(names, " "))
			}
		}
		if res.SentAttachments > 0 {
			attNames := make([]string, 0, len(req.Attachments))
			for _, a := range req.Attachments {
				nm := strings.TrimSpace(a.Name)
				if nm == "" && strings.TrimSpace(a.Path) != "" {
					nm = filepath.Base(strings.TrimSpace(a.Path))
				}
				if nm != "" {
					attNames = append(attNames, nm)
				}
			}
			if len(attNames) > 0 {
				extras = append(extras, fmt.Sprintf("附件 %d 个(%s)", res.SentAttachments, strings.Join(attNames, ", ")))
			} else {
				extras = append(extras, fmt.Sprintf("附件 %d 个", res.SentAttachments))
			}
		}
		prefix := "已回复钉钉"
		if !res.Sent {
			prefix = "已复制钉钉回复"
		}
		extraTag := ""
		if len(extras) > 0 {
			extraTag = " · " + strings.Join(extras, " ")
		}
		stepTitle := fmt.Sprintf("[%s · %s %s%s] %s", prefix, modeStr, req.Target, extraTag, bodyPreview)
		_, _ = s.store.AppendStep(ctx, domain.StepEvent{
			TaskID: taskID, RunID: "dingtalk_reply", Kind: "USER",
			Title: stepTitle,
		})
		if res.Sent && s.store != nil {
			hostName := s.syncSelfHostName()
			crossHostPrefix := "已回复钉钉"
			author := "我"
			if hostName != "" {
				crossHostPrefix = "已在 " + hostName + " 回复钉钉"
				author = "我 (" + hostName + ")"
			}
			commentID := "dt_reply_" + syncShortHash(dedupKey)
			commentText := fmt.Sprintf("[%s · %s %s%s] %s", crossHostPrefix, modeStr, req.Target, extraTag, bodyPreview)
			nowC := time.Now()
			_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
				for _, existing := range cur.Comments {
					if existing.ID == commentID {
						return false, nil
					}
				}
				cur.Comments = append([]domain.TaskComment{{
					ID:          commentID,
					Author:      author,
					Content:     commentText,
					CreatedAt:   nowC.Local().Format("01-02 15:04"),
					CreatedAtMs: nowC.UnixMilli(),
					Source:      "dingtalk_reply",
					SourceMsgID: strings.TrimSpace(res.MessageID),
					IsMine:      true,
				}}, cur.Comments...)
				return true, nil
			})
		}
		s.emit("state:changed", nil)
	}
	return res, nil
}

// ReconcileDingTalk starts/stops/updates the built-in DingTalk DWS listener immediately after settings change.
func (s *Scheduler) ReconcileDingTalk(ctx context.Context) {
	if s.dwsInstalling.Load() {
		return
	}
	s.dtWorker.invalidateCaches()
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	s.mu.Lock()
	parent := s.bgCtx
	s.mu.Unlock()
	if parent == nil {
		return
	}
	s.dtWorker.Reconcile(parent, cfg)
	s.emit("state:changed", nil)
}

// InvalidateDingTalkCache forces dingTalkWorker to reload filter/identity settings immediately.
func (s *Scheduler) InvalidateDingTalkCache() {
	s.dtWorker.invalidateCaches()
}

// SetPrivilegeNoticeProvider registers a platform callback that reports Windows UIPI integrity mismatches.
func (s *Scheduler) SetPrivilegeNoticeProvider(fn func() *domain.DesktopPrivilegeNotice) {
	s.mu.Lock()
	s.privilegeNoticeFn = fn
	s.mu.Unlock()
}

// SetCodeReviewStatsProvider registers the optional Code Review plugin's lightweight badge stats callback.
func (s *Scheduler) SetCodeReviewStatsProvider(fn func(context.Context) *domain.CodeReviewSummaryStats) {
	s.mu.Lock()
	s.codeReviewStatsFn = fn
	s.mu.Unlock()
}

// SetConnectStatusProvider registers the StarHelm Connect manager's live status callback.
func (s *Scheduler) SetConnectStatusProvider(fn func(context.Context) *domain.ConnectStatus) {
	s.mu.Lock()
	s.connectStatusFn = fn
	s.mu.Unlock()
}

var errRemoteLeaseHeld = errors.New("task lease held by another host")

// SetWidgetRefreshHint registers a callback invoked on task-mutating state events (state:changed / tasks:incoming)
// so connected mobile home screen widgets receive a debounced silent refresh push.
func (s *Scheduler) SetWidgetRefreshHint(fn func(reason string)) {
	s.mu.Lock()
	s.onWidgetRefreshHint = fn
	s.mu.Unlock()
}

// SetSyncCoordinator wires the distributed multi-host sync coordinator into Scheduler.
// When coord is nil or disabled, all multi-host guards are transparent no-ops.
func (s *Scheduler) SetSyncCoordinator(coord domain.SyncCoordinator) {
	s.mu.Lock()
	s.syncCoord = coord
	s.focusSkipSeq = make(map[string]uint64)
	s.focusSkipHost = ""
	s.desktopSweepEmptySeq = 0
	s.desktopSweepEmptyHost = ""
	s.drainQueuedEmptySeq = 0
	s.drainQueuedEmptyHost = ""
	s.mu.Unlock()
}

func (s *Scheduler) activeSyncCoord() domain.SyncCoordinator {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	coord := s.syncCoord
	s.mu.Unlock()
	if coord == nil || !coord.IsEnabled() {
		return nil
	}
	return coord
}

func (s *Scheduler) syncSelfHostID() string {
	if coord := s.activeSyncCoord(); coord != nil {
		return strings.TrimSpace(coord.SelfHostID())
	}
	return ""
}

func (s *Scheduler) syncSelfHostName() string {
	if coord := s.activeSyncCoord(); coord != nil {
		return strings.TrimSpace(coord.SelfHostName())
	}
	return ""
}

func (s *Scheduler) isOwnedByOtherHost(ownerHostID string) bool {
	owner := strings.TrimSpace(ownerHostID)
	if owner == "" {
		return false
	}
	selfID := s.syncSelfHostID()
	return selfID != "" && owner != selfID
}

func (s *Scheduler) isTargetedToOtherHost(targetHostID string) bool {
	target := strings.TrimSpace(targetHostID)
	if target == "" {
		return false
	}
	selfID := s.syncSelfHostID()
	if selfID == "" {
		return false
	}
	if strings.EqualFold(target, selfID) {
		return false
	}
	if selfName := s.syncSelfHostName(); selfName != "" && strings.EqualFold(target, selfName) {
		return false
	}
	return true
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

func (s *Scheduler) shouldDeferAutoExecForWork(ctx context.Context, workKey string) bool {
	if s == nil {
		return false
	}
	_, deferExec := shouldDeferAutoExecution(ctx, s.activeSyncCoord(), workKey)
	return deferExec
}

func (s *Scheduler) shouldDeferAutoExecToPreferredHost(ctx context.Context) bool {
	return s.shouldDeferAutoExecForWork(ctx, "")
}

func (s *Scheduler) resolveHostDisplayName(ctx context.Context, hostID, fallbackName string) string {
	hid := strings.TrimSpace(hostID)
	fb := strings.TrimSpace(fallbackName)
	if hid == "" {
		return fb
	}
	if coord := s.activeSyncCoord(); coord != nil {
		if st := coord.Status(ctx); st != nil {
			for k, v := range st.MemberAliases {
				if strings.EqualFold(strings.TrimSpace(k), hid) && strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
			for _, m := range st.Members {
				if strings.EqualFold(strings.TrimSpace(m.HostID), hid) {
					if cn := strings.TrimSpace(m.CustomName); cn != "" {
						return cn
					}
					if hn := strings.TrimSpace(m.HostName); hn != "" && fb == "" {
						fb = hn
					}
				}
			}
			for _, p := range st.Peers {
				if strings.EqualFold(strings.TrimSpace(p.HostID), hid) {
					if hn := strings.TrimSpace(p.HostName); hn != "" && fb == "" {
						fb = hn
					}
				}
			}
			if strings.EqualFold(strings.TrimSpace(st.HostID), hid) && strings.TrimSpace(st.HostName) != "" && fb == "" {
				fb = strings.TrimSpace(st.HostName)
			}
		}
	}
	if fb != "" {
		return fb
	}
	return hid
}

func syncShortHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

func taskCanonicalSyncKey(t domain.Task) string {
	if sk := strings.TrimSpace(t.SyncKey); sk != "" {
		return sk
	}
	return store.ComputeTaskSyncKey(t)
}

// tryAcquireSyncLease acquires a distributed worker lease for background polling loops.
// When multi-host sync is disabled (or syncCoord is nil), it returns true so single-host mode is unaffected.
// Worker leases are intentionally retained until natural TTL expiry so peer hosts skip redundant polls in the same window.
func (s *Scheduler) tryAcquireSyncLease(ctx context.Context, logicalName string, ttl time.Duration) bool {
	coord := s.activeSyncCoord()
	if coord == nil {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	aCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, won, err := coord.AcquireLease(aCtx, logicalName, logicalName, ttl)
	cancel()
	return won && err == nil
}

// acquireShortSyncLease acquires a short-lived critical-section lease (e.g. remote close, DingTalk reply, dependency trigger)
// and returns a release closure that must be deferred by the caller.
func (s *Scheduler) acquireShortSyncLease(ctx context.Context, logicalName string, ttl time.Duration) (func(), bool) {
	coord := s.activeSyncCoord()
	if coord == nil {
		return func() {}, true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	aCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	tok, won, err := coord.AcquireLease(aCtx, logicalName, logicalName, ttl)
	cancel()
	if !won || err != nil {
		return nil, false
	}
	return func() {
		if tok == nil {
			return
		}
		c := s.activeSyncCoord()
		if c == nil {
			return
		}
		go func(coord domain.SyncCoordinator, leaseTok *domain.SyncLeaseToken) {
			rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer rCancel()
			_ = coord.ReleaseLease(rCtx, leaseTok)
		}(c, tok)
	}, true
}

func (s *Scheduler) refreshTrackedSplitParentsBackground(ctx context.Context) {
	if !s.tryAcquireSyncLease(ctx, "worker:split_refresh", 3*time.Minute) {
		return
	}
	s.RefreshTrackedSplitParents(ctx, false)
}

// closeRemoteTaskGuarded serializes concurrent cross-host CloseRemoteTask calls with a short distributed lease
// and relies on Syncer's writeback_ledger idempotency key to prevent duplicate remote close/comment calls.
func (s *Scheduler) closeRemoteTaskGuarded(ctx context.Context, cfg domain.AppSettings, task domain.Task, note, targetStatusID, targetStatusName string) (string, string, error) {
	if task.Source == domain.SourceLocal || task.ExternalID == "" || sources.IsPureNativeDingTalk(task) ||
		((task.Source == domain.SourceDida || task.Source == domain.SourceDingTalkDida) && !cfg.EffectiveFeatures().Dida365) {
		return targetStatusID, targetStatusName, nil
	}
	taskSyncKey := taskCanonicalSyncKey(task)
	wbKey := sources.CloseWritebackKey(task, targetStatusID, note)
	releaseLease, won := s.acquireShortSyncLease(ctx, "wb_close:"+taskSyncKey, 45*time.Second)
	if !won {
		if s.store != nil {
			if already, hErr := s.store.HasWritebackKey(ctx, wbKey); hErr == nil && already {
				return targetStatusID, targetStatusName, nil
			}
		}
		return "", "", errors.New("另一台主机正在同步关闭该远端任务，请稍后重试")
	}
	defer releaseLease()
	return s.syncer.CloseRemoteTask(ctx, cfg, task, note, targetStatusID, targetStatusName)
}

// AbortLocalRunIfActive stops any locally running agent session, PTY, and task execution lease for taskID
// without modifying the persisted task status/phase in SQLite (preserving remote terminal states such as
// done, cancelled, archived, or shelved synced from another host).
func (s *Scheduler) AbortLocalRunIfActive(ctx context.Context, taskID string) {
	taskID = strings.TrimSpace(taskID)
	if s == nil || taskID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	h := s.sessions[taskID]
	runID := s.activeRunID[taskID]
	ptyH := s.livePTYs[taskID]
	leaseTok := s.taskLeases[taskID]
	scr := s.liveScreens[taskID]
	termBurst := s.termBurstActive[taskID]
	hasLocal := h != nil || runID != "" || ptyH != nil || leaseTok != nil || termBurst
	if !hasLocal {
		s.mu.Unlock()
		return
	}
	if runID != "" {
		s.abortedRuns[runID] = time.Now()
		delete(s.reattachRuns, runID)
	}
	delete(s.sessions, taskID)
	delete(s.activeRunID, taskID)
	delete(s.lastStepTouch, taskID)
	delete(s.pendingResumePrompt, taskID)
	delete(s.pendingSubtaskPrompt, taskID)
	delete(s.pendingReattachMeta, taskID)
	delete(s.livePickerScreens, taskID)
	s.pruneDesktopTaskMapsLocked(taskID)
	if termBurst {
		s.termBurstHotUntil[taskID] = time.Time{}
		s.termBurstUntil[taskID] = time.Time{}
		s.termBurstGen[taskID]++
		if wakeCh := s.termBurstWake[taskID]; wakeCh != nil {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		}
	} else {
		delete(s.liveScreens, taskID)
	}
	s.mu.Unlock()

	if scr != "" && s.store != nil {
		_ = s.store.SaveTaskScreen(ctx, taskID, scr)
		_ = s.store.IndexTaskScreenFTS(ctx, taskID)
	}
	if s.store != nil {
		_ = s.store.ResolveAllCheckpoints(ctx, taskID, "任务已由其他主机结束，本机残留运行已中止")
	}
	if h != nil {
		_ = h.Abort()
	}
	if ptyH != nil {
		s.closeManagedPTY(ctx, taskID)
	}
	s.releaseTaskLease(ctx, taskID)
	if leaseTok == nil {
		if coord := s.activeSyncCoord(); coord != nil && s.store != nil {
			if meta, mErr := s.store.GetTaskMeta(ctx, taskID); mErr == nil && meta != nil {
				leaseName := "task:" + taskCanonicalSyncKey(*meta)
				if coord.IsLeaseHeldBySelf(leaseName) {
					rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = coord.ReleaseLease(rCtx, &domain.SyncLeaseToken{
						LogicalName: leaseName,
						OwnerHostID: coord.SelfHostID(),
					})
					rCancel()
				}
			}
		}
	}
	if h != nil || runID != "" || ptyH != nil {
		s.PromoteQueue(ctx)
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
}

func formatTaskLeaseHeldErr(title string, tok *domain.SyncLeaseToken, t *domain.Task, err error) error {
	owner := ""
	if tok != nil && strings.TrimSpace(tok.OwnerHostID) != "" {
		owner = strings.TrimSpace(tok.OwnerHostID)
	}
	if owner == "" && t != nil {
		owner = strings.TrimSpace(t.OwnerHostName)
		if owner == "" {
			owner = strings.TrimSpace(t.OwnerHostID)
		}
	}
	if owner == "" && err != nil {
		owner = strings.TrimSpace(err.Error())
	}
	if owner == "" {
		owner = "其他主机"
	}
	return fmt.Errorf("%w: 任务「%s」正由 %s 持有执行租约，已拦截重复派发", errRemoteLeaseHeld, title, owner)
}

func (s *Scheduler) buildTaskRunProjection(t domain.Task, checkpointID, checkpointSummary string) domain.TaskRunProjection {
	now := time.Now().UTC()
	ownerID := strings.TrimSpace(t.OwnerHostID)
	ownerName := strings.TrimSpace(t.OwnerHostName)
	if coord := s.activeSyncCoord(); coord != nil {
		if ownerID == "" {
			ownerID = strings.TrimSpace(coord.SelfHostID())
		}
		if ownerName == "" {
			ownerName = strings.TrimSpace(coord.SelfHostName())
		}
	}
	runID := strings.TrimSpace(t.ActiveRunID)
	if runID == "" {
		runID = "run_" + strings.TrimSpace(t.ID)
	}
	repoName := strings.TrimSpace(t.RepoLabel)
	if repoName == "" && strings.TrimSpace(t.RepoPath) != "" {
		repoName = filepath.Base(strings.TrimSpace(t.RepoPath))
	}
	return domain.TaskRunProjection{
		RunID:             runID,
		SyncKey:           store.ComputeTaskSyncKey(t),
		OwnerHostID:       ownerID,
		OwnerHostName:     ownerName,
		Status:            t.Status,
		Phase:             t.Phase,
		StationID:         t.StationID,
		RepoName:          repoName,
		BranchName:        t.BranchName,
		LatestProgress:    firstNonEmpty(t.LatestProgress, t.Summary, t.Phase),
		HandoffContext:    t.HandoffContext,
		Files:             append([]domain.FileChange(nil), t.Files...),
		CheckpointID:      strings.TrimSpace(checkpointID),
		CheckpointSummary: strings.TrimSpace(checkpointSummary),
		StartedAt:         t.StartedAt,
		HeartbeatAt:       now,
		UpdatedAt:         now,
	}
}

func (s *Scheduler) publishTaskRunProjection(ctx context.Context, t domain.Task, checkpointID, checkpointSummary string) {
	coord := s.activeSyncCoord()
	if coord == nil {
		return
	}
	if s.isOwnedByOtherHost(t.OwnerHostID) {
		return
	}
	proj := s.buildTaskRunProjection(t, checkpointID, checkpointSummary)
	sig := string(t.Status) + "|" + t.Phase
	s.mu.Lock()
	s.syncTaskRunLastPub[t.ID] = time.Now()
	s.syncTaskRunLastSig[t.ID] = sig
	s.mu.Unlock()
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = coord.PublishTaskRun(pCtx, proj)
}

func (s *Scheduler) maybePublishTaskRunHeartbeat(ctx context.Context, taskID, runID string) {
	coord := s.activeSyncCoord()
	if coord == nil {
		return
	}
	now := time.Now()
	s.mu.Lock()
	if s.activeRunID[taskID] != runID {
		s.mu.Unlock()
		return
	}
	if last := s.syncTaskRunLastPub[taskID]; !last.IsZero() && now.Sub(last) < 90*time.Second {
		s.mu.Unlock()
		return
	}
	s.syncTaskRunLastPub[taskID] = now
	s.mu.Unlock()
	go func() {
		hCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if meta, err := s.store.GetTaskMeta(hCtx, taskID); err == nil && meta != nil && meta.ActiveRunID == runID {
			s.publishTaskRunProjection(hCtx, *meta, "", "")
		}
	}()
}

func isLeaseLostError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mailbox.ErrPreconditionFailed) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "lease held") ||
		strings.Contains(msg, "precondition failed") ||
		strings.Contains(msg, "claim")
}

func (s *Scheduler) startTaskLeaseRenewal(taskID, runID string, tok *domain.SyncLeaseToken) {
	coord := s.activeSyncCoord()
	if coord == nil || tok == nil {
		return
	}
	s.mu.Lock()
	if prevCancel := s.taskLeaseCancels[taskID]; prevCancel != nil {
		prevCancel()
	}
	baseCtx := s.bgCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	interval := s.taskLeaseRenewInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	rCtx, cancel := context.WithCancel(baseCtx)
	s.taskLeases[taskID] = tok
	s.taskLeaseCancels[taskID] = cancel
	s.mu.Unlock()

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-rCtx.Done():
				return
			case <-ticker.C:
				c := s.activeSyncCoord()
				if c == nil || s.quitting.Load() {
					return
				}
				s.mu.Lock()
				stillActive := s.activeRunID[taskID] == runID
				curTok := s.taskLeases[taskID]
				s.mu.Unlock()
				if !stillActive || curTok == nil || curTok != tok {
					return
				}
				tCtx, tCancel := context.WithTimeout(rCtx, 8*time.Second)
				err := c.RenewLease(tCtx, tok, 90*time.Second)
				if err != nil {
					tCancel()
					if isLeaseLostError(err) {
						s.PauseTaskForSyncConflict(baseCtx, runID, "其他主机")
						return
					}
					continue
				}
				if meta, err := s.store.GetTaskMeta(tCtx, taskID); err == nil && meta != nil && meta.ActiveRunID == runID {
					sig := string(meta.Status) + "|" + meta.Phase
					s.mu.Lock()
					lastPub := s.syncTaskRunLastPub[taskID]
					lastSig := s.syncTaskRunLastSig[taskID]
					s.mu.Unlock()
					if lastPub.IsZero() || lastSig != sig || time.Since(lastPub) >= 90*time.Second {
						s.publishTaskRunProjection(tCtx, *meta, "", "")
					}
				}
				tCancel()
			}
		}
	}()
}

func (s *Scheduler) releaseTaskLease(ctx context.Context, taskID string) {
	s.mu.Lock()
	cancel := s.taskLeaseCancels[taskID]
	delete(s.taskLeaseCancels, taskID)
	tok := s.taskLeases[taskID]
	delete(s.taskLeases, taskID)
	delete(s.syncTaskRunLastPub, taskID)
	delete(s.syncTaskRunLastSig, taskID)
	coord := s.syncCoord
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if tok != nil && coord != nil && coord.IsEnabled() {
		go func(c domain.SyncCoordinator, leaseTok *domain.SyncLeaseToken) {
			rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer rCancel()
			_ = c.ReleaseLease(rCtx, leaseTok)
		}(coord, tok)
	}
}

// PauseTaskForSyncConflict pauses a locally active task that lost an offline dual-run conflict (§5.2),
// aborting its live agent session so it cannot execute Git Push or remote writeback, releasing its lease,
// and emitting "sync:conflict" and "state:changed" events.
func (s *Scheduler) PauseTaskForSyncConflict(ctx context.Context, runID, winnerHostName string) {
	runID = strings.TrimSpace(runID)
	if s == nil || runID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	winner := strings.TrimSpace(winnerHostName)
	if winner == "" {
		winner = "其他主机"
	}
	phase := "离线双开冲突已暂停（主机 " + winner + " 优先）"

	var targetID string
	s.mu.Lock()
	for tid, rid := range s.activeRunID {
		if strings.TrimSpace(rid) == runID {
			targetID = tid
			break
		}
	}
	s.mu.Unlock()

	if targetID == "" {
		tasks, err := s.store.ListTasksLight(ctx)
		if err != nil {
			return
		}
		for _, t := range tasks {
			if s.isOwnedByOtherHost(t.OwnerHostID) {
				continue
			}
			if !t.Status.OccupiesSlot() && t.Status != domain.StatusQueued {
				continue
			}
			tid := strings.TrimSpace(t.ID)
			ar := strings.TrimSpace(t.ActiveRunID)
			if ar == runID || (ar == "" && runID == "run_"+tid) {
				targetID = tid
				break
			}
		}
	}
	if targetID == "" {
		return
	}

	now := time.Now().UTC()
	paused := false
	var pausedRunID string
	// Wrap UpdateTask with OriginRemoteSync so pausing the LOSER host never emits a new HLC
	// `paused` op that would clobber the WINNER host's running state across the sync space.
	remoteCtx := store.WithWriteOrigin(ctx, store.OriginRemoteSync)
	pausedSnap, err := s.store.UpdateTask(remoteCtx, targetID, func(cur *domain.Task) (bool, error) {
		if s.isOwnedByOtherHost(cur.OwnerHostID) {
			return false, nil
		}
		if !cur.Status.OccupiesSlot() && cur.Status != domain.StatusQueued {
			return false, nil
		}
		curRun := strings.TrimSpace(cur.ActiveRunID)
		if curRun != "" && curRun != runID {
			return false, nil
		}
		freezeElapsed(cur, now)
		cur.Status = domain.StatusPaused
		cur.Phase = phase
		cur.NeedsMeSince = nil
		cur.Stalled = false
		paused = true
		pausedRunID = curRun
		if pausedRunID == "" {
			pausedRunID = runID
		}
		return true, nil
	})
	if err != nil || !paused || pausedSnap == nil {
		return
	}

	s.mu.Lock()
	h := s.sessions[targetID]
	scr := s.liveScreens[targetID]
	if rid := s.activeRunID[targetID]; rid != "" {
		s.abortedRuns[rid] = now
		delete(s.reattachRuns, rid)
	} else {
		s.abortedRuns[runID] = now
		delete(s.reattachRuns, runID)
	}
	delete(s.sessions, targetID)
	delete(s.activeRunID, targetID)
	delete(s.lastStepTouch, targetID)
	delete(s.pendingResumePrompt, targetID)
	delete(s.pendingSubtaskPrompt, targetID)
	delete(s.livePickerScreens, targetID)
	s.pruneDesktopTaskMapsLocked(targetID)
	if !s.termBurstActive[targetID] {
		delete(s.liveScreens, targetID)
	}
	s.mu.Unlock()

	if scr != "" {
		_ = s.store.SaveTaskScreen(ctx, targetID, scr)
		_ = s.store.IndexTaskScreenFTS(ctx, targetID)
	}
	if h != nil {
		_ = h.Abort()
	}

	s.releaseTaskLease(ctx, targetID)
	if coord := s.activeSyncCoord(); coord != nil {
		proj := s.buildTaskRunProjection(*pausedSnap, "", "")
		if pausedRunID != "" {
			proj.RunID = pausedRunID
		}
		proj.ConflictPaused = true
		s.mu.Lock()
		s.syncTaskRunLastPub[targetID] = time.Now()
		s.mu.Unlock()
		pCtx, pCancel := context.WithTimeout(ctx, 5*time.Second)
		_ = coord.PublishTaskRun(pCtx, proj)
		pCancel()
	}

	_, _ = s.store.AppendStep(ctx, domain.StepEvent{
		TaskID: targetID,
		RunID:  pausedRunID,
		Kind:   "SYSTEM",
		Title:  phase + "（已阻止自动推送与回写，请人工核对冲突）",
	})

	s.PromoteQueue(ctx)
	s.refreshTrayBadge(ctx)
	s.emit("sync:conflict", map[string]any{
		"taskId":         targetID,
		"runId":          pausedRunID,
		"syncKey":        store.ComputeTaskSyncKey(*pausedSnap),
		"winnerHostName": winner,
		"phase":          phase,
	})
	s.emit("state:changed", nil)
}

func (s *Scheduler) maybeUploadWorkspaceDeltaAsync(t domain.Task) {
	coord := s.activeSyncCoord()
	if coord == nil {
		return
	}
	if s.isOwnedByOtherHost(t.OwnerHostID) {
		return
	}
	repoDir := strings.TrimSpace(t.WorkspacePath)
	if repoDir == "" {
		repoDir = strings.TrimSpace(t.RepoPath)
	}
	if repoDir == "" {
		return
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		return
	}
	go func(task domain.Task, dir string) {
		uCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cfg, err := s.store.LoadSettings(uCtx)
		if err != nil || !cfg.EffectiveSyncConfig().AutoDeltaOnPause {
			return
		}
		blobSHA, baseSHA, canonicalID, err := coord.UploadWorkspaceDelta(uCtx, dir)
		if err != nil || (strings.TrimSpace(blobSHA) == "" && strings.TrimSpace(baseSHA) == "") {
			return
		}
		proj := s.buildTaskRunProjection(task, "", "")
		proj.DeltaBlobSHA256 = strings.TrimSpace(blobSHA)
		proj.BaseCommitSHA = strings.TrimSpace(baseSHA)
		if strings.TrimSpace(canonicalID) != "" {
			proj.RepoCanonicalID = strings.TrimSpace(canonicalID)
		}
		_ = coord.PublishTaskRun(uCtx, proj)
	}(t, repoDir)
}

// StationProbesSnapshot returns a thread-safe copy of the latest probed stations for plugin modules.
func (s *Scheduler) StationProbesSnapshot() []domain.StationProbe {
	return s.intelSnapshotStations()
}

// SyncDingTalkNow manually triggers one immediate DingTalk @me & watch-group scan using StarHelm's AI agent.
// If the live stream worker currently has a stale error, also force-restarts its streams cleanly.
func (s *Scheduler) SyncDingTalkNow(ctx context.Context) (int, error) {
	if cfg, err := s.store.LoadSettings(ctx); err == nil {
		if st := s.dtWorker.Status(cfg); st != nil && strings.TrimSpace(st.LastError) != "" {
			s.mu.Lock()
			parent := s.bgCtx
			s.mu.Unlock()
			if parent == nil {
				parent = context.Background()
			}
			s.dtWorker.RestartStreams(parent)
		}
	}
	return s.dtWorker.RunFallbackPoll(ctx, true)
}

// InstallDWS downloads and installs the official DingTalk Workspace CLI (dws.exe) into StarHelm's managed bin dir.
func (s *Scheduler) InstallDWS(ctx context.Context) (sources.DWSInstallResult, domain.DWSStatus, error) {
	if !s.dwsInstalling.CompareAndSwap(false, true) {
		return sources.DWSInstallResult{}, domain.DWSStatus{}, errors.New("正在下载安装 dws 组件，请稍候")
	}
	defer func() {
		s.dwsInstalling.Store(false)
		s.ReconcileDingTalk(context.Background())
	}()

	// Stop running dws listener child processes AND its shared background `_bus` daemon first so Windows
	// never rejects replacing dws.exe or leaves a stale named pipe behind.
	s.dtWorker.Stop()
	curCfg, _ := s.store.LoadSettings(ctx)
	existingBin := sources.FindDWSBinary(curCfg.DWSPath)
	if existingBin != "" {
		sources.StopDWSEventBus(ctx, existingBin)
		time.Sleep(400 * time.Millisecond)
	}

	var res sources.DWSInstallResult
	var err error
	if existingBin != "" {
		res, err = sources.UpgradeExistingDWS(ctx, existingBin)
	}
	if existingBin == "" || err != nil {
		installRoot := s.store.RootDir()
		if strings.EqualFold(filepath.Base(installRoot), "Data") {
			installRoot = filepath.Dir(installRoot)
		}
		res, err = sources.InstallDWS(ctx, installRoot)
		if err != nil {
			return res, domain.DWSStatus{}, err
		}
	}
	cfg, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.DWSPath = res.Path
		return nil
	})
	if err != nil {
		cfg, _ = s.store.LoadSettings(ctx)
		cfg.DWSPath = res.Path
	}
	sources.InvalidateDWSProbeCache()
	s.InvalidateDWSBinaryCache()
	st := sources.ProbeDWS(ctx, cfg)
	s.RefreshProbes(ctx)
	return res, st, nil
}

// StartDWSLogin launches `dws auth login --recommend --no-browser`, streams the OAuth URL immediately,
// opens it via StarHelm's native browser opener, and emits `dws:login_url` + `dws:login_result` events.
func (s *Scheduler) StartDWSLogin(ctx context.Context, openBrowser func(string) error) error {
	cfg, _ := s.store.LoadSettings(ctx)
	s.mu.Lock()
	parent := s.bgCtx
	s.mu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	return sources.StartDWSLoginWithHooks(parent, cfg, openBrowser, func(authURL string, openErr error) {
		payload := map[string]any{"url": authURL}
		if openErr != nil {
			payload["openError"] = openErr.Error()
		}
		s.emit("dws:login_url", payload)
	}, func(st domain.DWSStatus, err error) {
		bg := context.Background()
		s.RefreshProbes(bg)
		if err == nil && st.Ready {
			// Force-restart all dws event listeners cleanly with the newly issued token so any pre-login
			// `token data not found` stream error is cleared immediately!
			s.dtWorker.RestartStreams(parent)
		} else {
			s.ReconcileDingTalk(bg)
		}
		cancelled := errors.Is(err, sources.ErrDWSLoginCancelled)
		payload := map[string]any{
			"ok":        err == nil && st.Ready,
			"status":    st,
			"cancelled": cancelled,
		}
		if err != nil && !cancelled {
			payload["error"] = err.Error()
		}
		s.emit("dws:login_result", payload)
		s.emit("state:changed", nil)
	})
}

// CancelDWSLogin cancels an in-progress DingTalk dws QR login flow.
func (s *Scheduler) CancelDWSLogin() bool {
	return sources.CancelDWSLogin()
}

// EmitEvent broadcasts an event to connected UI listeners via the scheduler event channel.
func (s *Scheduler) EmitEvent(ev string, payload any) {
	s.emit(ev, payload)
}

// RunBackgroundLoops runs independent Dida365, Yunxiao, and native DingTalk real-time/fallback loops, 5s watchdog, and 60s retention check.
func (s *Scheduler) RunBackgroundLoops(ctx context.Context) {
	s.startDingTalkVoiceWorker(ctx)
	s.mu.Lock()
	s.bgCtx = ctx
	s.mu.Unlock()
	defer s.dtWorker.Stop()
	s.reconcileOrphanedAutomationRuns(ctx)

	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	focusTick := time.NewTicker(2 * time.Second)
	defer focusTick.Stop()
	lastDidaSync := time.Now()
	lastYxSync := time.Now()
	lastYxCommentSync := time.Now()
	lastDtFallback := time.Now()
	lastCadenceCheck := time.Now()
	lastRetCheck := time.Now()
	lastAutoArchiveCheck := time.Now()
	lastDesktopSweep := time.Now()
	prevWall := time.Now().Round(0)
	didaSec := 60
	yxSec := 300
	dtFallbackMin := 15
	dtMode := "native_dws"
	retentionDays := 30
	didaConfigured := false
	yxConfigured := false
	dtConfigured := false
	var cachedCfg domain.AppSettings
	var lastCadenceStoreSeq uint64
	cadenceLoaded := false
	var lastPromoteStoreSeq uint64
	var lastPromoteActive int32 = -1
	lastPromoteAt := time.Time{}
	reloadCadence := func() {
		curSeq := s.store.MutationSeq()
		if !cadenceLoaded || curSeq != lastCadenceStoreSeq {
			if cfg, err := s.store.LoadSettings(ctx); err == nil {
				cachedCfg = cfg
				lastCadenceStoreSeq = curSeq
				cadenceLoaded = true
				didaSec = cfg.DidaSyncIntervalSec
				yxSec = cfg.YunxiaoSyncIntervalSec
				dtFallbackMin = cfg.DingTalkFallbackMin
				dtMode = cfg.DingTalkMode
				didaConfigured = sources.IsSourceConfigured(cfg, "dida365")
				yxConfigured = sources.IsSourceConfigured(cfg, "yunxiao")
				if cfg.RetentionDays >= 1 {
					retentionDays = cfg.RetentionDays
				}
			}
		}
		if cadenceLoaded {
			dtConfigured = (dtMode == "" || dtMode == "native_dws") && s.cachedFindDWSBinary(cachedCfg.DWSPath) != ""
			if !s.dwsInstalling.Load() && (dtConfigured || s.dtWorker.Status(cachedCfg).Running) {
				if s.dtReconcileInFlight.CompareAndSwap(false, true) {
					cfgCopy := cachedCfg
					go func() {
						defer s.dtReconcileInFlight.Store(false)
						s.dtWorker.Reconcile(ctx, cfgCopy)
					}()
				}
			}
		}
	}
	reloadCadence()

	// Startup catch-up: run an initial DingTalk fallback check 12s after launch ONLY when dws is actually installed.
	if dtConfigured && dtFallbackMin > 0 {
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(12 * time.Second):
				if !s.dwsInstalling.Load() {
					_, _ = s.dtWorker.RunFallbackPoll(ctx, false)
				}
			}
		}()
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-focusTick.C:
			// Seamless real-time reverse sync (<=2s) for the currently viewed external-session task
			// (or visible Matrix panes) so interactions in desktop/CLI apps appear automatically.
			if s.desktopStartupReady.Load() && !s.quitting.Load() {
				curSeq := s.store.MutationSeq()
				selfHost := s.syncSelfHostID()
				s.mu.Lock()
				fid := s.focusedTaskID
				var targets []string
				if fid != "" {
					if !s.shouldSkipFocusSyncLocked(fid, curSeq, selfHost) {
						targets = []string{fid}
					}
				} else if len(s.visibleTaskIDs) > 0 {
					for i, vid := range s.visibleTaskIDs {
						if i >= 4 {
							break
						}
						if !s.shouldSkipFocusSyncLocked(vid, curSeq, selfHost) {
							targets = append(targets, vid)
						}
					}
				}
				s.mu.Unlock()
				for _, tid := range targets {
					go s.syncFocusedTaskSilent(ctx, tid)
				}
			}
		case now := <-tick.C:
			// Detect OS sleep/hibernate wake via wall-clock jump (>90s between 5s ticks):
			// force-reconnect stale dws real-time streams and trigger a catch-up fallback poll.
			nowWall := now.Round(0)
			if nowWall.Sub(prevWall) > 90*time.Second {
				sources.CloseIdleMCPConnections()
				shouldSyncDida := didaConfigured && didaSec > 0
				if shouldSyncDida {
					lastDidaSync = now
				}
				shouldSyncYx := yxConfigured && yxSec > 0
				if shouldSyncYx {
					lastYxSync = now
				}
				shouldRestartDt := dtConfigured && !s.dwsInstalling.Load()
				if shouldRestartDt {
					lastDtFallback = now
				}
				dtFallback := dtFallbackMin
				go func() {
					// Pull peer CRDT ops sequentially FIRST (bounded 6s) so waking PCs see remote completions,
					// deletions, and edits before ReconcileDesktopSessions or Dida365 / Yunxiao source sync run.
					if coord := s.activeSyncCoord(); coord != nil {
						wakeCtx, wakeCancel := context.WithTimeout(ctx, 6*time.Second)
						coord.OnSystemWake(wakeCtx)
						if syncer, ok := coord.(interface{ SyncOnce(context.Context) error }); ok {
							_ = syncer.SyncOnce(wakeCtx)
						}
						wakeCancel()
					}
					if ctx.Err() != nil {
						return
					}
					go s.ReconcileDesktopSessions(ctx)
					// Immediately catch up Dida365 & Yunxiao after OS sleep/hibernate instead of waiting up to 5m on paused monotonic timers.
					if shouldSyncDida {
						go s.SyncSourceByID(ctx, "dida365")
					}
					if shouldSyncYx {
						go s.SyncSourceByID(ctx, "yunxiao")
					}
					if shouldRestartDt {
						go func() {
							s.dtWorker.RestartStreams(ctx)
							select {
							case <-ctx.Done():
								return
							case <-time.After(8 * time.Second):
								if dtFallback > 0 {
									_, _ = s.dtWorker.RunFallbackPoll(ctx, false)
								}
							}
						}()
					}
				}()
			}
			prevWall = nowWall

			// Continuous zero-button background sweep (every 10s) for all external-session tasks
			// (Orca, T3 Code, Codex, Claude) so off-focus external interactions & anomaly recoveries stay in sync!
			if s.desktopStartupReady.Load() && !s.quitting.Load() && now.Sub(lastDesktopSweep) >= 10*time.Second {
				lastDesktopSweep = now
				if !s.shouldSkipIdleDesktopSweep() && s.desktopSweepInFlight.CompareAndSwap(false, true) {
					go func() {
						defer s.desktopSweepInFlight.Store(false)
						s.reconcileDesktopPass(ctx, true)
						s.drainIdleQueuedTasks(ctx)
					}()
				}
			}

			if s.activeCount.Load() > 0 {
				s.watchdogTick(ctx, now)
			}
			s.tickAutomations(ctx, now)
			s.tickTaskSchedules(ctx, now)
			s.tickDueReminders(ctx, now)
			if now.Sub(lastCadenceCheck) >= 15*time.Second {
				s.maybeAutoLearnDingTalkVoice(ctx, now)
			}
			// Reload cadence periodically (every 15s) and keep queued tasks promoted if any slot freed up
			if now.Sub(lastCadenceCheck) >= 15*time.Second {
				lastCadenceCheck = now
				reloadCadence()
				curSeq := s.store.MutationSeq()
				curActive := s.activeCount.Load()
				if curSeq != lastPromoteStoreSeq || curActive != lastPromoteActive || now.Sub(lastPromoteAt) >= 60*time.Second {
					if curSeq != lastPromoteStoreSeq {
						s.ReconcileTerminalSourceInboxTasks(ctx)
					}
					lastPromoteStoreSeq = curSeq
					lastPromoteActive = curActive
					lastPromoteAt = now
					s.PromoteQueue(ctx)
				}
			}
			if now.Sub(lastRetCheck) >= 30*time.Minute {
				lastRetCheck = now
				s.retentionDue.Store(int32(s.workspace.CountExpiredWorkspaces(ctx, retentionDays)))
				// Prune stale abortedRuns and per-task desktop sync maps so long-running sessions stay bounded.
				activeIDs := map[string]bool{}
				liveTasks, lErr := s.store.ListTasksLight(ctx)
				listOK := lErr == nil
				if listOK {
					for _, lt := range liveTasks {
						if lt.Status != domain.StatusDone && lt.Status != domain.StatusCancelled && lt.Status != domain.StatusArchived {
							activeIDs[lt.ID] = true
						}
					}
				}
				s.mu.Lock()
				for rid, ts := range s.abortedRuns {
					if now.Sub(ts) > 10*time.Minute {
						delete(s.abortedRuns, rid)
					}
				}
				activeRunSet := map[string]bool{}
				for _, rid := range s.activeRunID {
					activeRunSet[rid] = true
				}
				for rid := range s.reattachRuns {
					if !activeRunSet[rid] {
						delete(s.reattachRuns, rid)
					}
				}
				if listOK {
					for tid := range s.desktopSyncMu {
						if !activeIDs[tid] {
							s.pruneDesktopTaskMapsLocked(tid)
						}
					}
					for tid := range s.lastAutoReopen {
						if !activeIDs[tid] {
							delete(s.lastAutoReopen, tid)
						}
					}
					for tid := range s.autoReopenAttempts {
						if !activeIDs[tid] {
							delete(s.autoReopenAttempts, tid)
						}
					}
					for tid := range s.lastT3OffFocusSweep {
						if !activeIDs[tid] {
							delete(s.lastT3OffFocusSweep, tid)
						}
					}
					for tid := range s.pendingReattachMeta {
						if !activeIDs[tid] {
							delete(s.pendingReattachMeta, tid)
						}
					}
					for tid := range s.reattachBackoffUntil {
						if !activeIDs[tid] {
							delete(s.reattachBackoffUntil, tid)
						}
					}
					for tid := range s.reattachZeroStreak {
						if !activeIDs[tid] {
							delete(s.reattachZeroStreak, tid)
						}
					}
					for tid := range s.lastCheckpointNotify {
						if !activeIDs[tid] {
							delete(s.lastCheckpointNotify, tid)
						}
					}
					for tid := range s.suppressAutoDrainUntil {
						if !activeIDs[tid] {
							delete(s.suppressAutoDrainUntil, tid)
						}
					}
					for tid := range s.queueDrainFailCount {
						if !activeIDs[tid] {
							delete(s.queueDrainFailCount, tid)
						}
					}
					for tid := range s.queueDrainRetryAfter {
						if !activeIDs[tid] {
							delete(s.queueDrainRetryAfter, tid)
						}
					}
					for tid := range s.lastFocusFullSync {
						if !activeIDs[tid] {
							delete(s.lastFocusFullSync, tid)
						}
					}
					for tid := range s.liveScreenRev {
						if !activeIDs[tid] {
							delete(s.liveScreenRev, tid)
						}
					}
					for tid := range s.gitFilesScanAt {
						if !activeIDs[tid] {
							delete(s.gitFilesScanAt, tid)
						}
					}
					for tid := range s.lastSentScreen {
						if !activeIDs[tid] && tid != s.focusedTaskID {
							s.resetSentScreenLocked(tid)
						}
					}
					for tid := range s.lastScreenEmit {
						if !activeIDs[tid] && tid != s.focusedTaskID {
							delete(s.lastScreenEmit, tid)
						}
					}
					for tid := range s.lastStepTouch {
						if !activeIDs[tid] && tid != s.focusedTaskID {
							delete(s.lastStepTouch, tid)
						}
					}
					for tid := range s.syncTaskRunLastPub {
						if !activeIDs[tid] && tid != s.focusedTaskID {
							delete(s.syncTaskRunLastPub, tid)
						}
					}
					for tid := range s.syncTaskRunLastSig {
						if !activeIDs[tid] && tid != s.focusedTaskID {
							delete(s.syncTaskRunLastSig, tid)
						}
					}
				}
				focusedID := s.focusedTaskID
				s.mu.Unlock()
				if listOK {
					s.pruneInactiveSyncMaps(activeIDs)
					s.pruneScreenBlobPeriodic(now, activeIDs, focusedID)
				} else {
					s.pruneScreenBlobPeriodic(now, nil, focusedID)
				}
			}
			if now.Sub(lastAutoArchiveCheck) >= 10*time.Minute {
				lastAutoArchiveCheck = now
				s.AutoArchiveStaleHistory(ctx, now)
			}
			if didaConfigured && didaSec > 0 && now.Sub(lastDidaSync) >= time.Duration(didaSec)*time.Second {
				lastDidaSync = now
				go s.SyncSourceByID(ctx, "dida365")
			}
			if yxConfigured && yxSec > 0 && now.Sub(lastYxSync) >= time.Duration(yxSec)*time.Second {
				lastYxSync = now
				go s.SyncSourceByID(ctx, "yunxiao")
			}
			// Check open Yunxiao task comments every 60s only when Yunxiao is actually configured.
			if yxConfigured && now.Sub(lastYxCommentSync) >= 60*time.Second {
				lastYxCommentSync = now
				go s.CheckYunxiaoComments(ctx)
			}
			if dtConfigured && dtFallbackMin > 0 && now.Sub(lastDtFallback) >= time.Duration(dtFallbackMin)*time.Minute {
				lastDtFallback = now
				go func() { _, _ = s.dtWorker.RunFallbackPoll(ctx, false) }()
			}
		}
	}
}

func (s *Scheduler) watchdogTick(ctx context.Context, now time.Time) {
	// Prune stale abortedRuns entries (>10m old) so the map stays O(active) forever.
	s.mu.Lock()
	for rid, ts := range s.abortedRuns {
		if now.Sub(ts) > 10*time.Minute {
			delete(s.abortedRuns, rid)
		}
	}
	s.mu.Unlock()

	tasks, err := listTasksByStatusesFast(ctx, s.store, domain.StatusRunning, domain.StatusNeedsMe)
	if err != nil {
		return
	}
	changed := false
	for _, t := range tasks {
		if s.isOwnedByOtherHost(t.OwnerHostID) {
			continue
		}
		switch t.Status {
		case domain.StatusRunning:
			// Zero-I/O while healthy: only write to SQLite when transitioning into stalled (§4.4 / C2)
			if !t.Stalled && t.LastOutputAt != nil && now.Sub(*t.LastOutputAt) >= s.StallThreshold {
				_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
					if cur.Status != domain.StatusRunning || cur.Stalled || s.isOwnedByOtherHost(cur.OwnerHostID) {
						return false, nil
					}
					cur.Stalled = true
					return true, nil
				})
				changed = true
			}
		case domain.StatusNeedsMe:
			// Check 30-minute auto-pause releasing concurrency slot & detaching/cleaning session handle (§4.5 / D4).
			// Atomically claim the transition in SQLite FIRST so a concurrent ReplyCheckpoint/SendSteer resume is never killed.
			if t.NeedsMeSince != nil && now.Sub(*t.NeedsMeSince) >= s.NeedsMeTimeout {
				paused := false
				isAutoTask := isAutomationTaskID(t.ID)
				var pausedStation domain.StationID
				var pausedRunID string
				var pausedSnap domain.Task
				_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
					if cur.Status != domain.StatusNeedsMe || cur.NeedsMeSince == nil || now.Sub(*cur.NeedsMeSince) < s.NeedsMeTimeout || s.isOwnedByOtherHost(cur.OwnerHostID) {
						return false, nil
					}
					freezeElapsed(cur, now)
					if isAutoTask {
						recordTerminalTransition(cur, domain.StatusFailed, now)
						cur.Phase = "超时已中止"
						cur.LastError = "自动化任务等待响应超过 30 分钟，已自动中止"
					} else {
						cur.Status = domain.StatusPaused
						cur.Phase = "超时已暂停"
					}
					paused = true
					pausedStation = cur.StationID
					pausedRunID = cur.ActiveRunID
					pausedSnap = *cur
					return true, nil
				})
				if !paused {
					continue
				}
				s.releaseTaskLease(ctx, t.ID)
				s.publishTaskRunProjection(ctx, pausedSnap, "", "")
				if pausedSnap.Status == domain.StatusPaused {
					s.maybeUploadWorkspaceDeltaAsync(pausedSnap)
				}
				s.mu.Lock()
				h := s.sessions[t.ID]
				scr := s.liveScreens[t.ID]
				if rid := s.activeRunID[t.ID]; rid != "" {
					s.abortedRuns[rid] = now
					delete(s.reattachRuns, rid)
				}
				delete(s.sessions, t.ID)
				delete(s.activeRunID, t.ID)
				delete(s.lastStepTouch, t.ID)
				if !s.termBurstActive[t.ID] {
					delete(s.liveScreens, t.ID)
				}
				s.resetSentScreenLocked(t.ID)
				s.mu.Unlock()
				if scr != "" {
					_ = s.store.SaveTaskScreen(ctx, t.ID, scr)
				}
				_ = s.store.IndexTaskScreenFTS(ctx, t.ID)
				keepDetached := h != nil && h.Detachable() && h.SessionID() != "" && (pausedStation == domain.StationOrca || pausedStation == domain.StationT3Code)
				if h != nil {
					// Keep Orca & T3 Code desktop sessions alive on auto-pause; abort direct CLI child processes while preserving sessionID on disk.
					if keepDetached {
						_ = h.Detach()
					} else {
						_ = h.Abort()
					}
				}
				if !keepDetached {
					s.closeManagedPTY(ctx, t.ID)
				}
				if isAutoTask {
					_, _ = s.store.AppendStep(ctx, domain.StepEvent{
						TaskID: t.ID, RunID: pausedRunID, Kind: "SYSTEM",
						Title: "自动化任务待响应超过 30 分钟未处理，已自动中止并释放并发槽位。",
					})
					s.onTaskTerminalForAutomation(ctx, t.ID, "failed", "", "自动化任务等待响应超过 30 分钟，已自动中止")
				} else {
					_, _ = s.store.AppendStep(ctx, domain.StepEvent{
						TaskID: t.ID, RunID: pausedRunID, Kind: "SYSTEM",
						Title: "待我处理超过 30 分钟未回复，已自动转入已暂停并释放并发槽位（可随时补答恢复）。",
					})
				}
				s.uploadTaskScreenAndStepsAsync(t.ID)
				changed = true
			}
		}
	}
	if changed {
		s.PromoteQueue(ctx)
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
}

// Snapshot returns the full state payload for the UI, masking plaintext secrets and using cached retentionDue.
// TaskDetail returns a single fully-hydrated task (including persisted steps,
// attachments, active checkpoint, and terminal screen even for archived tasks
// whose bulk Snapshot omits heavy history for startup performance).
func (s *Scheduler) TaskDetail(ctx context.Context, taskID string) (*domain.Task, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return nil, errors.New("任务 ID 不能为空")
	}
	t, err := s.store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, errors.New("任务不存在")
	}
	if cfg, cErr := s.store.LoadSettings(ctx); cErr == nil {
		tmp := []domain.Task{*t}
		sources.HealDingTalkTasksContext(tmp, cfg.DingTalkSelfAliases)
		*t = tmp[0]
	}
	s.mu.Lock()
	pScr := s.livePickerScreens[t.ID]
	lScr := s.liveScreens[t.ID]
	s.mu.Unlock()
	if pScr != "" {
		t.LiveScreen = pScr
	} else if lScr != "" {
		t.LiveScreen = agents.CleanOrcaStartupPreamble(lScr)
	} else {
		if strings.TrimSpace(t.ScreenBlobSHA256) != "" {
			if hydrated, ok := s.HydrateTaskScreenFromBlob(ctx, t.ID); ok && hydrated != "" {
				t.LiveScreen = hydrated
			}
		}
		if t.LiveScreen != "" {
			t.LiveScreen = agents.CleanOrcaStartupPreamble(t.LiveScreen)
		}
	}
	if strings.TrimSpace(t.StepsBlobSHA256) != "" && (len(t.Steps) == 0 || s.isOwnedByOtherHost(t.OwnerHostID) || s.hasHydratedStepsSHA(t.ID)) {
		if hydratedSteps, ok := s.HydrateTaskStepsFromBlob(ctx, t.ID); ok && len(hydratedSteps) > 0 {
			t.Steps = hydratedSteps
		}
	}
	return t, nil
}

func (s *Scheduler) Snapshot(ctx context.Context) (domain.Snapshot, error) {
	// Capture StateVersion BEFORE reading DB so any concurrent mutation that happens during
	// Snapshot bumps StateVersion higher and will never be skipped by UI deduplication.
	snapVer := s.stateVersion.Load()
	cacheGen := s.snapCacheGen.Load()
	storeSeq := s.store.MutationSeq()
	s.mu.Lock()
	focusedID := s.focusedTaskID
	liveScrSig := s.liveScreenSigLocked()
	privFn := s.privilegeNoticeFn
	crStatsFn := s.codeReviewStatsFn
	connStatusFn := s.connectStatusFn
	syncCoordSnap := s.syncCoord
	s.mu.Unlock()

	var crStats *domain.CodeReviewSummaryStats
	if crStatsFn != nil {
		crStats = crStatsFn(ctx)
	}
	crSig := codeReviewCountSig(crStats)
	if snapVer > 0 || storeSeq > 0 {
		s.snapCacheMu.Lock()
		cached := s.snapCache
		s.snapCacheMu.Unlock()
		if cached != nil &&
			cached.stateVersion == snapVer &&
			cached.storeSeq == storeSeq &&
			cached.cacheGen == cacheGen &&
			cached.focusedTaskID == focusedID &&
			cached.crSig == crSig &&
			cached.liveScrSig == liveScrSig &&
			(!cached.hasRunning || time.Since(cached.builtAt) < time.Second) {
			out := cached.snap
			// Shallow-clone Tasks slice so callers (e.g. optimistic remote patching) never mutate the cached backing array.
			out.Tasks = append([]domain.Task(nil), cached.snap.Tasks...)
			// Refresh live in-memory runtime metadata (zero task-table SQLite I/O) so Snapshot never serves stale status.
			out.Stations = s.StationsForSnapshot(out.Settings)
			s.mu.Lock()
			srcs := append([]domain.SourceStatus(nil), s.sourceStatus...)
			jobs := append([]domain.DingTalkJobHealth(nil), s.dingTalkJobs...)
			s.mu.Unlock()
			if srcs == nil {
				srcs = []domain.SourceStatus{}
			}
			if jobs == nil {
				jobs = []domain.DingTalkJobHealth{}
			}
			dwsSt := s.GetDWSStatusFast(out.Settings)
			dtRuntime := s.dtWorker.Status(out.Settings)
			dtIssues := evaluateDingTalkHealthIssues(out.Settings, dwsSt, dtRuntime, out.Stations)
			dtRuntime.Issues = dtIssues
			out.Sources = syncDingTalkSourceStatus(srcs, out.Settings, dwsSt, dtRuntime, dtIssues)
			out.DingTalkJobs = jobs
			out.DingTalkRuntime = dtRuntime
			out.DWSStatus = &dwsSt
			dtVoiceProf := s.GetDingTalkVoiceProfile(ctx)
			out.DingTalkVoiceProfile = &dtVoiceProf
			if privFn != nil {
				out.PrivilegeNotice = privFn()
			} else {
				out.PrivilegeNotice = nil
			}
			if connStatusFn != nil {
				out.ConnectStatus = connStatusFn(ctx)
			} else {
				out.ConnectStatus = nil
			}
			if syncCoordSnap != nil {
				out.SyncStatus = syncCoordSnap.Status(ctx)
			} else {
				out.SyncStatus = nil
			}
			out.YunxiaoUserID, out.YunxiaoUserName = s.CachedYunxiaoUser()
			out.InDND = IsInDND(out.Settings, time.Now())
			out.RetentionDue = int(s.retentionDue.Load())
			out.StartupRecovering = !s.desktopStartupReady.Load() && s.hasPendingDesktopRecovery(out.Tasks)
			out.CodeReviewStats = crStats
			out.SplitJobs = s.ListSplitJobSummaries()
			return out, nil
		}
	}

	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return domain.Snapshot{}, err
	}
	// Never leak plaintext secrets into UI snapshots (§4.9)
	cfg.HasDidaToken = strings.TrimSpace(cfg.DidaToken) != ""
	cfg.DidaToken = ""
	cfg.DidaRefreshToken = ""
	cfg.HasDidaMCPHeaders = strings.TrimSpace(cfg.DidaMCPHeaders) != ""
	cfg.DidaMCPHeaders = ""
	cfg.HasYunxiaoToken = strings.TrimSpace(cfg.YunxiaoToken) != ""
	cfg.YunxiaoToken = ""
	cfg.HasDingTalkToken = strings.TrimSpace(cfg.DingTalkToken) != ""
	cfg.DingTalkToken = ""
	cfg.HasDingTalkAppSecret = strings.TrimSpace(cfg.DingTalkAppSecret) != ""
	cfg.DingTalkAppSecret = ""
	cfg.HasPolishAPIKey = strings.TrimSpace(cfg.PolishAPIKey) != ""
	cfg.PolishAPIKey = ""
	cfg.HasCloudAIAPIKey = strings.TrimSpace(cfg.CloudAIAPIKey) != ""
	cfg.CloudAIAPIKey = ""
	if cfg.Sync != nil {
		sc := *cfg.Sync
		sc.HasWebDAVPassword = strings.TrimSpace(sc.WebDAVPassword) != ""
		sc.WebDAVPassword = ""
		cfg.Sync = &sc
	}
	effRole := cfg.EffectiveRoleProfile()
	cfg.RoleProfile = effRole
	effFeats := cfg.EffectiveFeatures()
	cfg.Features = &effFeats
	if len(cfg.StationOverrides) > 0 {
		maskedOv := make(map[domain.StationID]domain.StationOverride, len(cfg.StationOverrides))
		for k, v := range cfg.StationOverrides {
			v.HasAPIKey = strings.TrimSpace(v.APIKey) != ""
			v.APIKey = ""
			maskedOv[k] = v
		}
		cfg.StationOverrides = maskedOv
	}
	if len(cfg.CustomAgents) > 0 {
		maskedCA := make([]domain.CustomAgentConfig, len(cfg.CustomAgents))
		for i, ca := range cfg.CustomAgents {
			ca.HasAPIKey = strings.TrimSpace(ca.APIKey) != ""
			ca.APIKey = ""
			maskedCA[i] = ca
		}
		cfg.CustomAgents = maskedCA
	}
	if len(cfg.MCPServers) > 0 {
		maskedMCP := make([]domain.MCPServerConfig, len(cfg.MCPServers))
		for i, m := range cfg.MCPServers {
			m.HasEnv = len(m.Env) > 0
			m.Env = nil
			m.HasHeaders = len(m.Headers) > 0
			m.Headers = nil
			maskedMCP[i] = m
		}
		cfg.MCPServers = maskedMCP
	}

	tasks, err := listTasksForSnapshotFast(ctx, s.store, focusedID)
	if err == nil && len(tasks) > 0 {
		s.backfillActiveDeployTasks(ctx, tasks)
	}
	if err != nil {
		return domain.Snapshot{}, err
	}
	now := time.Now().UTC()
	used, attn := 0, 0
	hasRunning := false
	s.mu.Lock()
	// Preserve dockOnly & line-delta trackers across routine Snapshot() calls (frontend preserves _liveMainHash/_screenSeq
	// on matching screens and auto-recovers via getTaskScreen on mismatch; window restore clears explicitly via ClearSentScreenHashes).
	screenCopy := make(map[string]string, len(s.liveScreens))
	for k, v := range s.liveScreens {
		screenCopy[k] = v
	}
	pickerCopy := make(map[string]string, len(s.livePickerScreens))
	for k, v := range s.livePickerScreens {
		pickerCopy[k] = v
	}
	s.mu.Unlock()
	// Run legacy DingTalk context healing at most once per process (normally already done in Bootstrap)
	// and persist healed rows so routine Snapshot() calls do 0 O(M^2) context healing.
	s.dtContextHealOnce.Do(func() {
		if healedIdx := sources.HealDingTalkTasksContext(tasks, cfg.DingTalkSelfAliases); len(healedIdx) > 0 {
			for _, idx := range healedIdx {
				healed := tasks[idx]
				_, _ = s.store.UpdateTaskQuiet(ctx, healed.ID, func(cur *domain.Task) (bool, error) {
					cur.Fields = healed.Fields
					cur.Description = healed.Description
					cur.SourceMedia = healed.SourceMedia
					return true, nil
				})
			}
		}
	})
	// Keep Files intact on the 30 most recent unfocused done tasks so Kanban's 30-item done column
	// preserves immediate file badges while older done / archived / cancelled tasks carry FileCount only.
	type doneRank struct {
		idx int
		ts  time.Time
	}
	var unfocusedDone []doneRank
	for i := range tasks {
		if tasks[i].ID != focusedID && tasks[i].Status == domain.StatusDone {
			ts := tasks[i].UpdatedAt
			if tasks[i].CompletedAt != nil && !tasks[i].CompletedAt.IsZero() {
				ts = *tasks[i].CompletedAt
			}
			unfocusedDone = append(unfocusedDone, doneRank{idx: i, ts: ts})
		}
	}
	keepFilesDoneIdx := make(map[int]bool, 30)
	if len(unfocusedDone) <= 30 {
		for _, dr := range unfocusedDone {
			keepFilesDoneIdx[dr.idx] = true
		}
	} else {
		sort.SliceStable(unfocusedDone, func(a, b int) bool {
			return unfocusedDone[a].ts.After(unfocusedDone[b].ts)
		})
		for _, dr := range unfocusedDone[:30] {
			keepFilesDoneIdx[dr.idx] = true
		}
	}

	for i := range tasks {
		isTerminalUnfocused := tasks[i].ID != focusedID &&
			(tasks[i].Status == domain.StatusArchived || tasks[i].Status == domain.StatusDone || tasks[i].Status == domain.StatusCancelled)
		if isTerminalUnfocused {
			// Strip heavy body fields on unfocused terminal tasks (hydrated on demand via getTaskDetail);
			// preserves all sidebar/filter/kanban/release/split metadata while slashing Snapshot JSON size.
			tasks[i].FileCount = len(tasks[i].Files)
			if !keepFilesDoneIdx[i] {
				tasks[i].Files = nil
			}
			if tasks[i].Status != domain.StatusCancelled {
				tasks[i].ExtraNotes = ""
			}
			tasks[i].LiveScreen = ""
			tasks[i].Description = ""
			tasks[i].Summary = ""
			tasks[i].SourceMedia = nil
			tasks[i].Comments = nil
			tasks[i].Fields = nil
			tasks[i].SourceEvents = nil
			tasks[i].DismissedSourceSig = ""
			tasks[i].WritebackDraft = ""
			tasks[i].VerifyResult = ""
			tasks[i].Caveats = ""
			tasks[i].ArtifactRef = ""
			tasks[i].LatestProgress = ""
			tasks[i].LastError = ""
			tasks[i].WritebackError = ""
			tasks[i].WritebackKey = ""
			tasks[i].Baseline = nil
			tasks[i].HandoffContext = ""
			tasks[i].ReviewFindings = nil
			tasks[i].ReworkHistory = nil
			tasks[i].DevOps = nil
			tasks[i].QueuedMessages = nil
			tasks[i].ScheduledDispatch = nil
			tasks[i].DingTalkAnchor = ""
			tasks[i].OrcaResumeCmd = ""
			tasks[i].ScreenBlobSHA256 = ""
			tasks[i].StepsBlobSHA256 = ""
			tasks[i].DiffsBlobSHA256 = ""
			tasks[i].Steps = nil
			tasks[i].Attachments = nil
			if len(tasks[i].Subtasks) > 0 {
				compactSubs := make([]domain.BatchSubtask, len(tasks[i].Subtasks))
				for j, sub := range tasks[i].Subtasks {
					sub.Writeback = ""
					compactSubs[j] = sub
				}
				tasks[i].Subtasks = compactSubs
			}
			if tasks[i].Release != nil {
				r := tasks[i].Release
				isActivePipeline := r.DeployMode != "" &&
					tasks[i].Status != domain.StatusArchived &&
					r.Stage != domain.ReleaseStageReleasedProd
				if !isActivePipeline && (tasks[i].Status == domain.StatusArchived ||
					(tasks[i].Status == domain.StatusDone && r.Stage == domain.ReleaseStageReleasedProd)) {
					tasks[i].Release = &domain.ReleaseRecord{
						Stage:      r.Stage,
						Batch:      r.Batch,
						Blocked:    r.Blocked,
						DirectProd: r.DirectProd,
						DeployMode: r.DeployMode,
						ReleasedAt: r.ReleasedAt,
					}
				}
			}
			if len(tasks[i].SplitChildren) > 0 {
				compactChildren := make([]domain.SplitChildRecord, len(tasks[i].SplitChildren))
				for j, ch := range tasks[i].SplitChildren {
					compactChildren[j] = domain.SplitChildRecord{
						ID:              ch.ID,
						Title:           ch.Title,
						Role:            ch.Role,
						RoleLabel:       ch.RoleLabel,
						OwnerScope:      ch.OwnerScope,
						AssigneeName:    ch.AssigneeName,
						YunxiaoID:       ch.YunxiaoID,
						YunxiaoSerial:   ch.YunxiaoSerial,
						YunxiaoStatus:   ch.YunxiaoStatus,
						LocalTaskID:     ch.LocalTaskID,
						SyncError:       ch.SyncError,
						StatusUpdatedAt: ch.StatusUpdatedAt,
					}
				}
				tasks[i].SplitChildren = compactChildren
			}
		} else if pScr, ok := pickerCopy[tasks[i].ID]; ok && pScr != "" {
			// Preserve active TUI modals (/mcp, /model, /resume) across periodic Snapshot refreshes!
			tasks[i].LiveScreen = pScr
		} else if scr, ok := screenCopy[tasks[i].ID]; ok && scr != "" {
			tasks[i].LiveScreen = agents.CleanOrcaStartupPreamble(scr)
		} else if tasks[i].LiveScreen != "" {
			tasks[i].LiveScreen = agents.CleanOrcaStartupPreamble(tasks[i].LiveScreen)
		}
		if tasks[i].Status == domain.StatusRunning {
			hasRunning = true
			if tasks[i].StartedAt != nil {
				delta := int(now.Sub(*tasks[i].StartedAt).Seconds())
				if delta > 0 {
					tasks[i].ElapsedSec += delta
				}
			}
		}
		if tasks[i].Status.OccupiesSlot() {
			used++
		}
		if tasks[i].Status == domain.StatusNeedsMe || tasks[i].Status == domain.StatusReview {
			attn++
		}
	}
	s.activeCount.Store(int32(used))
	stations := s.StationsForSnapshot(cfg)
	s.mu.Lock()
	srcs := append([]domain.SourceStatus(nil), s.sourceStatus...)
	jobs := append([]domain.DingTalkJobHealth(nil), s.dingTalkJobs...)
	s.mu.Unlock()

	dwsSt := s.GetDWSStatusFast(cfg)
	if tasks == nil {
		tasks = []domain.Task{}
	}
	if stations == nil {
		stations = []domain.StationProbe{}
	}
	if srcs == nil {
		srcs = []domain.SourceStatus{}
	}
	if jobs == nil {
		jobs = []domain.DingTalkJobHealth{}
	}
	dtRuntime := s.dtWorker.Status(cfg)
	dtIssues := evaluateDingTalkHealthIssues(cfg, dwsSt, dtRuntime, stations)
	dtRuntime.Issues = dtIssues
	srcs = syncDingTalkSourceStatus(srcs, cfg, dwsSt, dtRuntime, dtIssues)

	var privNotice *domain.DesktopPrivilegeNotice
	if privFn != nil {
		privNotice = privFn()
	}
	var connStatus *domain.ConnectStatus
	if connStatusFn != nil {
		connStatus = connStatusFn(ctx)
	}

	yxUID, yxUName := "", ""
	if s.syncer != nil {
		yxUID, yxUName = s.syncer.CachedYunxiaoUser()
	}

	var syncStatus *domain.SyncStatus
	if syncCoordSnap != nil {
		syncStatus = syncCoordSnap.Status(ctx)
	}
	dtVoiceProf := s.GetDingTalkVoiceProfile(ctx)
	snap := domain.Snapshot{
		Tasks:                tasks,
		Stations:             stations,
		Sources:              srcs,
		DingTalkJobs:         jobs,
		DingTalkRuntime:      dtRuntime,
		DingTalkVoiceProfile: &dtVoiceProf,
		DWSStatus:            &dwsSt,
		PrivilegeNotice:      privNotice,
		Settings:             cfg,
		UsedSlots:            used,
		MaxSlots:             cfg.MaxConcurrency,
		AttentionCnt:         attn,
		InDND:                IsInDND(cfg, time.Now()),
		RetentionDue:         int(s.retentionDue.Load()),
		StartupRecovering:    !s.desktopStartupReady.Load() && s.hasPendingDesktopRecovery(tasks),
		YunxiaoUserID:        yxUID,
		YunxiaoUserName:      yxUName,
		CodeReviewStats:      crStats,
		ConnectStatus:        connStatus,
		SyncStatus:           syncStatus,
		SplitJobs:            s.ListSplitJobSummaries(),
		StateVersion:         snapVer,
	}
	if (snapVer > 0 || storeSeq > 0) && s.stateVersion.Load() == snapVer && s.store.MutationSeq() == storeSeq && s.snapCacheGen.Load() == cacheGen {
		cachedSnap := snap
		cachedSnap.Tasks = append([]domain.Task(nil), snap.Tasks...)
		s.snapCacheMu.Lock()
		s.snapCache = &snapshotCacheEntry{
			stateVersion:  snapVer,
			storeSeq:      storeSeq,
			cacheGen:      cacheGen,
			focusedTaskID: focusedID,
			crSig:         crSig,
			liveScrSig:    liveScrSig,
			hasRunning:    hasRunning,
			builtAt:       time.Now(),
			snap:          cachedSnap,
		}
		s.snapCacheMu.Unlock()
	}
	return snap, nil
}

// StationsForSnapshot returns the station list with built-in placeholders and CloudAIStation fallback
// matching Snapshot() semantics so mobile bootstrap and desktop snapshot stay identical.
func (s *Scheduler) StationsForSnapshot(cfg domain.AppSettings) []domain.StationProbe {
	if s == nil {
		return []domain.StationProbe{}
	}
	s.mu.Lock()
	stations := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()
	effFeats := cfg.EffectiveFeatures()
	hasBuiltIn := false
	for _, st := range stations {
		if !st.IsCustom {
			hasBuiltIn = true
			break
		}
	}
	if !hasBuiltIn && effFeats.CLIStations {
		placeholders := []domain.StationProbe{
			{ID: domain.StationClaude, Name: "Claude Code", ShowInDock: true, Reason: "正在探测本地工位…"},
			{ID: domain.StationCodex, Name: "Codex", ShowInDock: true, Reason: "正在探测本地工位…"},
			{ID: domain.StationCursor, Name: "Cursor", ShowInDock: true, Reason: "正在探测本地工位…"},
			{ID: domain.StationDeepSeekHarness, Name: "DeepSeek Harness", ShowInDock: true, Reason: "正在探测本地工位…"},
			{ID: domain.StationOrca, Name: "Orca", ShowInDock: true, Reason: "正在探测本地工位…"},
			{ID: domain.StationAgy, Name: "Antigravity CLI", ShowInDock: true, Reason: "正在探测本地工位…"},
			{ID: domain.StationT3Code, Name: "T3 Code", ShowInDock: true, Reason: "正在探测本地工位…"},
		}
		if len(stations) == 0 {
			stations = append(placeholders, probe.BuildCustomStationProbes(cfg.CustomAgents, cfg.StationOverrides, cfg.MCPServers)...)
		} else {
			stations = append(placeholders, stations...)
		}
	}
	if effFeats.CloudAIStation {
		hasCloud := false
		for _, st := range stations {
			if st.ID == domain.StationCloudAI {
				hasCloud = true
				break
			}
		}
		if !hasCloud {
			cp := probe.BuildCloudAIStationProbe(cfg)
			if !effFeats.CLIStations {
				stations = append([]domain.StationProbe{cp}, stations...)
			} else {
				stations = append(stations, cp)
			}
		}
	}
	if stations == nil {
		stations = []domain.StationProbe{}
	}
	return stations
}

// GetDWSStatusFast returns the cached DWS status immediately (even when TTL expired) and
// asynchronously triggers a single-flight background ProbeDWS refresh when stale.
func (s *Scheduler) GetDWSStatusFast(cfg domain.AppSettings) domain.DWSStatus {
	dwsSt, dwsFresh := sources.GetCachedDWSStatus(cfg)
	if !dwsFresh && s != nil && s.dwsProbeInFlight.CompareAndSwap(false, true) {
		cfgCopy := cfg
		go func() {
			defer s.dwsProbeInFlight.Store(false)
			pCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			sources.ProbeDWS(pCtx, cfgCopy)
			s.emit("state:changed", nil)
		}()
	}
	return dwsSt
}

func hasUsableDingTalkAIEngine(cfg domain.AppSettings, stations []domain.StationProbe) bool {
	if strings.TrimSpace(cfg.PolishBaseURL) != "" && (cfg.HasPolishAPIKey || strings.TrimSpace(cfg.PolishAPIKey) != "") {
		return true
	}
	if strings.TrimSpace(cfg.CloudAIBaseURL) != "" && (cfg.HasCloudAIAPIKey || strings.TrimSpace(cfg.CloudAIAPIKey) != "") {
		return true
	}
	for _, st := range stations {
		if st.Ready {
			return true
		}
	}
	return false
}

func evaluateDingTalkHealthIssues(cfg domain.AppSettings, dwsSt domain.DWSStatus, rt *domain.DingTalkRuntimeStatus, stations []domain.StationProbe) []domain.DingTalkHealthIssue {
	mode := strings.TrimSpace(cfg.DingTalkMode)
	if mode == "" {
		mode = "native_dws"
	}
	if mode != "native_dws" {
		return nil
	}
	var issues []domain.DingTalkHealthIssue
	if dwsSt.Path == "" {
		if strings.TrimSpace(cfg.DWSPath) != "" {
			issues = append(issues, domain.DingTalkHealthIssue{
				Code:        "dws_missing",
				Severity:    "error",
				Title:       "dws 路径无效",
				Detail:      "配置的 dws 可执行文件不存在，钉钉消息直收无法启动。",
				ActionTab:   "dingtalk",
				ActionFocus: "setDwsPath",
				ActionLabel: "检查 dws 路径",
			})
		} else {
			issues = append(issues, domain.DingTalkHealthIssue{
				Code:        "dws_missing",
				Severity:    "warn",
				Title:       "尚未安装 dws 组件",
				Detail:      "安装 dws 并扫码后即可自动接收钉钉消息并建待办。",
				ActionTab:   "dingtalk",
				ActionFocus: "btnInstallDWS",
				ActionLabel: "去一键安装 dws",
			})
		}
		return issues
	}
	if !dwsSt.Checking && !dwsSt.Ready && !dwsSt.TransientError {
		issues = append(issues, domain.DingTalkHealthIssue{
			Code:        "dws_auth",
			Severity:    "error",
			Title:       "钉钉尚未扫码授权",
			Detail:      "dws 已就绪但尚未登录钉钉账号（或令牌已过期），目前无法收消息与直发回复。",
			ActionTab:   "dingtalk",
			ActionFocus: "btnLoginDWS",
			ActionLabel: "去扫码授权钉钉",
		})
	}
	if !hasUsableDingTalkAIEngine(cfg, stations) {
		targetTab := "dingtalk"
		targetFocus := "setDtAgent"
		if !cfg.EffectiveFeatures().CLIStations {
			targetTab = "profile"
			targetFocus = "setCloudBase"
		}
		issues = append(issues, domain.DingTalkHealthIssue{
			Code:        "no_ai_engine",
			Severity:    "error",
			Title:       "缺少可用的 AI 研判引擎",
			Detail:      "未检测到可用的本机 AI 工位或云端大模型 API，收到钉钉消息后无法智能建待办。",
			ActionTab:   targetTab,
			ActionFocus: targetFocus,
			ActionLabel: "去配置 AI 助手",
		})
	}
	if dwsSt.Ready && rt != nil && strings.TrimSpace(rt.LastError) != "" {
		issues = append(issues, domain.DingTalkHealthIssue{
			Code:        "listener_error",
			Severity:    "error",
			Title:       "钉钉实时监听异常",
			Detail:      strings.TrimSpace(rt.LastError),
			ActionTab:   "dingtalk",
			ActionFocus: "btnSyncDtNow",
			ActionLabel: "查看异常并重试",
		})
	}
	effAliases := sources.EffectiveDingTalkSelfAliases(cfg, dwsSt)
	if dwsSt.Ready && len(effAliases) == 0 && strings.TrimSpace(cfg.DingTalkSelfOpenID) == "" {
		issues = append(issues, domain.DingTalkHealthIssue{
			Code:        "missing_self_alias",
			Severity:    "warn",
			Title:       "未设置本人称呼别名",
			Detail:      "未能识别你的钉钉姓名且未填别名，你的自回复可能被误建待办且无法自动闭环。",
			ActionTab:   "dingtalk",
			ActionFocus: "setDtSelfAliases",
			ActionLabel: "去设置本人别名",
		})
	}
	return issues
}

func syncDingTalkSourceStatus(srcs []domain.SourceStatus, cfg domain.AppSettings, dwsSt domain.DWSStatus, rt *domain.DingTalkRuntimeStatus, issues []domain.DingTalkHealthIssue) []domain.SourceStatus {
	mode := strings.TrimSpace(cfg.DingTalkMode)
	if mode == "" {
		mode = "native_dws"
	}
	if mode != "native_dws" {
		return srcs
	}
	out := make([]domain.SourceStatus, len(srcs))
	copy(out, srcs)
	for i := range out {
		if out[i].ID != "dingtalk_t3" {
			continue
		}
		var firstErr *domain.DingTalkHealthIssue
		var firstWarn *domain.DingTalkHealthIssue
		for idx := range issues {
			if issues[idx].Severity == "error" && firstErr == nil {
				firstErr = &issues[idx]
			} else if issues[idx].Severity == "warn" && firstWarn == nil {
				firstWarn = &issues[idx]
			}
		}
		if dwsSt.Path == "" && strings.TrimSpace(cfg.DWSPath) == "" {
			out[i].Ready = false
			out[i].Unconfigured = true
			out[i].Detail = "未接入（可选，如需直收钉钉消息可在「设置 → 钉钉」一键安装）"
			out[i].Reason = ""
		} else if firstErr != nil {
			out[i].Ready = false
			out[i].Unconfigured = false
			out[i].Reason = firstErr.Title + "：" + firstErr.Detail
			out[i].Detail = firstErr.Title
		} else if dwsSt.Checking {
			out[i].Ready = false
			out[i].Unconfigured = false
			out[i].Detail = "正在检测本机 dws 登录状态…"
			out[i].Reason = ""
		} else if firstWarn != nil {
			out[i].Ready = true
			out[i].Unconfigured = false
			out[i].Detail = "监听已运行（提示：" + firstWarn.Title + "）"
			out[i].Reason = firstWarn.Detail
		} else {
			out[i].Ready = true
			out[i].Unconfigured = false
			if rt != nil && rt.Running {
				out[i].Detail = "星舵内置 dws 实时监听运行中"
			} else {
				out[i].Detail = "星舵内置 dws 已就绪"
			}
			out[i].Reason = ""
		}
		break
	}
	return out
}

func (s *Scheduler) hasPendingDesktopRecovery(tasks []domain.Task) bool {
	if s.desktopReconciling.Load() {
		return true
	}
	for _, t := range tasks {
		if (t.StationID == domain.StationOrca || t.StationID == domain.StationT3Code) &&
			(t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusPaused) &&
			(t.Phase == "正在自动重连…" || t.Phase == "重启待续接") {
			return true
		}
	}
	return false
}

// Dispatch handles single-task OR multi-task (merge / split) preflight dispatch with serialization (§4.3 / B1-B3).
func (s *Scheduler) Dispatch(ctx context.Context, req domain.DispatchRequest) (*domain.Task, error) {
	s.dispatchMu.Lock()
	dispatchUnlocked := false
	unlockDispatch := func() {
		if !dispatchUnlocked {
			dispatchUnlocked = true
			s.dispatchMu.Unlock()
		}
	}
	defer unlockDispatch()
	if len(req.TaskIDs) == 0 {
		return nil, errors.New("未选择要派发的任务")
	}
	station, ok := s.stationProbe(req.StationID)
	if !ok {
		return nil, fmt.Errorf("未知工位：%s", req.StationID)
	}
	if !station.Ready {
		return nil, fmt.Errorf("工位 %s 未就绪（%s），禁止派发", station.Name, station.Reason)
	}

	// Deduplicate taskIds so ["t1", "t1"] can never self-merge or double-queue
	seenIDs := make(map[string]bool, len(req.TaskIDs))
	var uniqueIDs []string
	for _, rawID := range req.TaskIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seenIDs[id] {
			continue
		}
		seenIDs[id] = true
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		return nil, errors.New("未选择要派发的任务")
	}

	var targets []domain.Task
	for _, id := range uniqueIDs {
		t, err := s.store.GetTask(ctx, id)
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, fmt.Errorf("任务不存在：%s", id)
		}
		// Multi-host active-owner guard: block dispatching or merging a task owned & running on another host
		if s.isOwnedByOtherHost(t.OwnerHostID) && t.Status.OccupiesSlot() {
			return t, formatTaskLeaseHeldErr(t.Title, nil, t, nil)
		}
		// Single active execution instance per card guard (§4.3) + reject archived/done/review/merged subtasks
		if t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusQueued {
			return t, fmt.Errorf("任务「%s」当前已有活跃执行实例（%s），禁止重复派发", t.Title, t.Status)
		}
		if t.Status == domain.StatusArchived || t.ParentBatchID != "" {
			return t, fmt.Errorf("任务「%s」已归档或已合并进批处理任务，无法重复派发", t.Title)
		}
		if t.Status == domain.StatusDone || t.Status == domain.StatusReview {
			return t, fmt.Errorf("任务「%s」当前状态为「%s」，请通过验收退回或新建任务再派发", t.Title, t.Status)
		}
		if len(uniqueIDs) > 1 && req.Strategy != "split" && len(t.Subtasks) > 0 {
			return t, fmt.Errorf("任务「%s」本身已是批处理任务，不支持嵌套合并", t.Title)
		}
		targets = append(targets, *t)
	}

	cfg, _ := s.store.LoadSettings(ctx)
	ov := cfg.StationOverrides[station.ID]
	if req.PermissionMode == "" {
		if ov.DefaultMode != "" {
			req.PermissionMode = ov.DefaultMode
		} else if domain.IsCustomStationID(station.ID) {
			caID := domain.CustomAgentIDFromStation(station.ID)
			for _, ca := range cfg.CustomAgents {
				if ca.ID == caID && ca.DefaultMode != "" {
					req.PermissionMode = ca.DefaultMode
					break
				}
			}
		}
		if req.PermissionMode == "" {
			req.PermissionMode = domain.PermAutonomousLocal
		}
	}
	if strings.TrimSpace(req.Model) == "" {
		req.Model = strings.TrimSpace(ov.DefaultModel)
	}
	if strings.TrimSpace(req.Effort) == "" {
		req.Effort = strings.TrimSpace(ov.DefaultEffort)
	}
	if strings.TrimSpace(req.Sandbox) == "" {
		req.Sandbox = strings.TrimSpace(ov.DefaultSandbox)
	}
	subAgent := ""
	if station.ID == domain.StationOrca || station.ID == domain.StationT3Code {
		subAgent = strings.TrimSpace(req.SubAgent)
		if subAgent == "" {
			subAgent = strings.TrimSpace(ov.DefaultSubAgent)
		}
	}
	if station.ID == domain.StationCloudAI || !cfg.EffectiveFeatures().CodeWorkspace {
		req.IsCodeTask = false
		if strings.TrimSpace(req.RepoPath) == "" || req.RepoPath == "__noncode__" {
			req.RepoPath = ""
		}
	}
	if cid := strings.TrimSpace(req.RepoCanonicalID); cid != "" {
		rp := strings.TrimSpace(req.RepoPath)
		needResolve := rp == ""
		if !needResolve {
			if info, stErr := os.Stat(rp); stErr != nil || !info.IsDir() {
				needResolve = true
			}
		}
		if needResolve {
			if mapped := s.resolveLocalRepoByCanonicalIDWithSettings(ctx, cid, &cfg); mapped != "" {
				req.RepoPath = mapped
			}
		}
	}
	if req.IsCodeTask && strings.TrimSpace(req.RepoPath) == "" {
		if dw := strings.TrimSpace(cfg.DefaultWorkspace); dw != "" && dw != "__noncode__" {
			if info, stErr := os.Stat(dw); stErr == nil && info.IsDir() {
				req.RepoPath = dw
			}
		}
	}
	if req.IsCodeTask {
		rp := strings.TrimSpace(req.RepoPath)
		if rp == "" {
			return nil, errors.New("代码类任务必须选择有效的本地代码仓库")
		}
		if info, stErr := os.Stat(rp); stErr != nil || !info.IsDir() {
			return nil, fmt.Errorf("所选代码仓库路径不存在或不是目录：%s", rp)
		}
	}

	targetHostID := strings.TrimSpace(req.TargetHostID)
	if targetHostID == "" {
		targetHostID = s.syncSelfHostID()
	}

	// Single task OR split multi-task
	if len(targets) == 1 || req.Strategy == "split" {
		// Pre-acquire distributed task:<syncKey> leases before mutating local SQLite so double-dispatch is blocked immediately.
		type preAcquiredLease struct {
			taskID string
			tok    *domain.SyncLeaseToken
		}
		var preAcquired []preAcquiredLease
		releasePreAcquired := func(pa preAcquiredLease, releaseIfDisplaced bool) {
			var cancel context.CancelFunc
			var tokToRelease *domain.SyncLeaseToken
			s.mu.Lock()
			if s.taskLeases[pa.taskID] == pa.tok {
				cancel = s.taskLeaseCancels[pa.taskID]
				delete(s.taskLeaseCancels, pa.taskID)
				delete(s.taskLeases, pa.taskID)
				delete(s.syncTaskRunLastPub, pa.taskID)
				delete(s.syncTaskRunLastSig, pa.taskID)
				tokToRelease = pa.tok
			} else if releaseIfDisplaced {
				tokToRelease = pa.tok
			}
			activeCoord := s.syncCoord
			s.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			if tokToRelease != nil && activeCoord != nil && activeCoord.IsEnabled() {
				rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer rCancel()
				_ = activeCoord.ReleaseLease(rCtx, tokToRelease)
			}
		}
		if coord := s.activeSyncCoord(); coord != nil {
			depIDCheck := strings.TrimSpace(req.DependsOnTaskID)
			waitingDepGlobal := false
			if depIDCheck != "" {
				if depTask, dErr := s.store.GetTaskMeta(ctx, depIDCheck); dErr == nil && depTask != nil &&
					depTask.Status != domain.StatusReview && depTask.Status != domain.StatusDone {
					waitingDepGlobal = true
				}
			}
			for i := range targets {
				if waitingDepGlobal && depIDCheck != targets[i].ID {
					continue
				}
				syncKey := store.ComputeTaskSyncKey(targets[i])
				tok, won, lErr := coord.AcquireLease(ctx, "task:"+syncKey, "dispatch_"+targets[i].ID, 90*time.Second)
				if !won {
					for _, pa := range preAcquired {
						releasePreAcquired(pa, true)
					}
					return nil, formatTaskLeaseHeldErr(targets[i].Title, tok, &targets[i], lErr)
				}
				if tok != nil {
					preAcquired = append(preAcquired, preAcquiredLease{taskID: targets[i].ID, tok: tok})
					s.mu.Lock()
					s.taskLeases[targets[i].ID] = tok
					s.mu.Unlock()
				}
			}
		}
		var first *domain.Task
		committed := make(map[string]bool, len(targets))
		maxOrd := s.nextQueueOrder(ctx)
		for i := range targets {
			tid := targets[i].ID
			clearedSess := false
			var preDispSnap domain.Task
			updatedTask, uErr := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
				if cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusQueued {
					return false, fmt.Errorf("任务「%s」当前已有活跃执行实例（%s），禁止重复派发", cur.Title, cur.Status)
				}
				if cur.Status == domain.StatusArchived || cur.ParentBatchID != "" {
					return false, fmt.Errorf("任务「%s」已归档或已合并进批处理任务，无法重复派发", cur.Title)
				}
				if cur.Status == domain.StatusDone || cur.Status == domain.StatusReview {
					return false, fmt.Errorf("任务「%s」当前状态为「%s」，请通过验收退回或新建任务再派发", cur.Title, cur.Status)
				}
				preDispSnap = *cur
				// Clear stale SessionID, Orca recovery handles, ElapsedSec, and LiveScreen when starting a fresh session
				// (no resumable handle, switching stations, changing internal sub-agent, or re-dispatching from failed/cancelled).
				hadResumable := hasResumableHandle(cur, "")
				subAgentChanged := (station.ID == domain.StationOrca || station.ID == domain.StationT3Code) &&
					cur.StationID == station.ID &&
					strings.TrimSpace(cur.SubAgent) != "" && subAgent != "" &&
					!strings.EqualFold(strings.TrimSpace(cur.SubAgent), subAgent)
				if !hadResumable || cur.StationID != station.ID || subAgentChanged || cur.Status == domain.StatusFailed || cur.Status == domain.StatusCancelled {
					cur.SessionID = ""
					cur.OrcaPaneKey = ""
					cur.OrcaSessionID = ""
					cur.OrcaWorktreeID = ""
					cur.OrcaResumeCmd = ""
					cur.Detachable = false
					cur.LiveScreen = ""
					cur.ElapsedSec = 0
					clearedSess = true
				}
				cur.StationID = station.ID
				cur.StationName = station.Name
				cur.SubAgent = subAgent
				cur.RepoPath = req.RepoPath
				cur.RepoLabel = repoLabelOf(req.RepoPath, req.IsCodeTask)
				cur.IsCodeTask = req.IsCodeTask
				cur.PermissionMode = req.PermissionMode
				cur.Model = strings.TrimSpace(req.Model)
				cur.Effort = strings.TrimSpace(req.Effort)
				cur.Sandbox = strings.TrimSpace(req.Sandbox)
				nextExtra := strings.TrimSpace(req.ExtraNotes)
				if req.ReplaceExtraNotes {
					cur.ExtraNotes = nextExtra
				} else if nextExtra != "" && nextExtra != strings.TrimSpace(cur.ExtraNotes) {
					cur.ExtraNotes = mergeNotes(cur.ExtraNotes, nextExtra)
				}
				cur.AutoCrossReview = req.AutoCrossReview || cfg.AutoCrossReviewDefault
				cur.UseWorktree = req.UseWorktree
				if len(req.ReferenceTaskIDs) > 0 {
					var refLines []string
					for _, refID := range req.ReferenceTaskIDs {
						if rt, rErr := s.store.GetTaskMeta(ctx, strings.TrimSpace(refID)); rErr == nil && rt != nil {
							var fNames []string
							for j, fc := range rt.Files {
								if j >= 5 {
									break
								}
								fNames = append(fNames, fc.Path)
							}
							line := fmt.Sprintf("- 历史参考「%s」", rt.Title)
							if len(fNames) > 0 {
								line += fmt.Sprintf("（改动文件：%s）", strings.Join(fNames, ", "))
							}
							if sm := strings.TrimSpace(rt.Summary); sm != "" {
								line += "：" + sm
							}
							refLines = append(refLines, line)
						}
					}
					if len(refLines) > 0 {
						cur.ExtraNotes = mergeNotes(cur.ExtraNotes, "【相似历史交付参考】\n"+strings.Join(refLines, "\n"))
					}
				}
				depID := strings.TrimSpace(req.DependsOnTaskID)
				waitForDep := false
				if depID != "" && depID != cur.ID {
					if depTask, dErr := s.store.GetTaskMeta(ctx, depID); dErr == nil && depTask != nil &&
						depTask.Status != domain.StatusReview && depTask.Status != domain.StatusDone {
						waitForDep = true
					}
				}
				cur.DependsOnTaskID = depID
				cur.AutoDispatchOnDep = req.AutoDispatchOnDep || waitForDep
				if waitForDep {
					cur.Status = domain.StatusInbox
					cur.Phase = "等待前置任务完成"
				} else {
					cur.Status = domain.StatusQueued
					cur.ActiveRunID = ""
					cur.Phase = "排队中"
					cur.QueueOrder = maxOrd + i
					if targetHostID != "" {
						cur.TargetHostID = targetHostID
					}
				}
				markReleaseBlockedLocked(cur, "任务已重新派发执行")
				cur.ShelvedUntil = nil
				cur.ScheduledDispatchAt = nil
				cur.ScheduledDispatch = nil
				cur.LastError = ""
				cur.Stalled = false
				return true, nil
			})
			if uErr != nil || updatedTask == nil {
				retErr := uErr
				if retErr == nil {
					retErr = fmt.Errorf("任务不存在：%s", tid)
				}
				for _, pa := range preAcquired {
					if !committed[pa.taskID] {
						releasePreAcquired(pa, true)
					}
				}
				if len(committed) > 0 {
					unlockDispatch()
					s.PromoteQueue(ctx)
					cleanCtx := ctx
					var cleanCancel context.CancelFunc
					if cleanCtx == nil || cleanCtx.Err() != nil {
						cleanCtx, cleanCancel = context.WithTimeout(context.Background(), 5*time.Second)
						defer cleanCancel()
					}
					for _, pa := range preAcquired {
						if !committed[pa.taskID] {
							continue
						}
						if curMeta, mErr := s.store.GetTaskMeta(cleanCtx, pa.taskID); mErr == nil && (curMeta == nil || !curMeta.Status.OccupiesSlot()) {
							releasePreAcquired(pa, false)
						}
					}
					s.refreshTrayBadge(cleanCtx)
					s.emit("state:changed", nil)
				}
				return nil, retErr
			}
			committed[tid] = true
			s.resetAutoReopenBackoff(tid)
			s.clearReattachBackoff(tid)
			t := *updatedTask
			if clearedSess && (preDispSnap.SessionID != "" || preDispSnap.OrcaPaneKey != "" || preDispSnap.OrcaSessionID != "") {
				s.closeDesktopSessionForTask(ctx, preDispSnap)
			}
			s.mu.Lock()
			if !clearedSess && hasResumableHandle(&preDispSnap, "") {
				extra := strings.TrimSpace(req.ExtraNotes)
				if preDispSnap.Status == domain.StatusPaused {
					if extra != "" {
						s.pendingResumePrompt[t.ID] = mergeNotes(s.pendingResumePrompt[t.ID], extra)
					}
				} else if preDispSnap.Status == domain.StatusInbox {
					// Task returned to inbox (e.g. reassigned back or reopened) and user re-dispatched to the same station:
					// put the user's own follow-up instruction first and join with single newlines so it renders as one clean prompt.
					var parts []string
					if extra != "" {
						parts = append(parts, extra)
					}
					if msg := strings.TrimSpace(preDispSnap.SourceUpdateMsg); msg != "" {
						parts = append(parts, "【任务最新动态】"+msg)
					}
					if lp := strings.TrimSpace(preDispSnap.LatestProgress); lp != "" {
						parts = append(parts, "【最新进展】"+lp)
					}
					if len(parts) == 0 {
						parts = append(parts, "该任务已重新回到待办并续接当前会话，请结合原会话上下文与来源侧最新评论/状态继续处理。")
					} else if extra == "" {
						parts = append(parts, "请基于之前会话的上下文，结合上述最新动态及来源侧最新评论继续推进处理。")
					}
					s.pendingResumePrompt[t.ID] = mergeNotes(s.pendingResumePrompt[t.ID], strings.Join(parts, "\n"))
				}
			} else {
				delete(s.pendingResumePrompt, t.ID)
				delete(s.pendingSubtaskPrompt, t.ID)
			}
			if clearedSess {
				delete(s.liveScreens, t.ID)
			}
			delete(s.pendingReattachMeta, t.ID)
			s.mu.Unlock()
			if clearedSess {
				_ = s.store.SaveTaskScreen(ctx, t.ID, "")
			}
			_ = s.store.ResolveAllCheckpoints(ctx, t.ID, "重新派发自动清理")
			if nextExtra := strings.TrimSpace(req.ExtraNotes); nextExtra != "" && nextExtra != strings.TrimSpace(preDispSnap.ExtraNotes) {
				_, _ = s.store.AppendStep(ctx, domain.StepEvent{
					TaskID: t.ID, RunID: "preflight", Kind: "USER",
					Title: "派发补充说明：" + nextExtra,
				})
			}
			if i == 0 {
				cp := t
				first = &cp
			}
		}
		unlockDispatch()
		s.PromoteQueue(ctx)
		// If a pre-acquired task stayed StatusQueued (slots full or targeted to another host), release the pre-flight lease
		// so we do not hold a running lease while queued; startTaskRun will acquire a fresh lease upon promotion.
		cleanCtx := ctx
		var cleanCancel context.CancelFunc
		if cleanCtx == nil || cleanCtx.Err() != nil {
			cleanCtx, cleanCancel = context.WithTimeout(context.Background(), 5*time.Second)
			defer cleanCancel()
		}
		for _, pa := range preAcquired {
			if curMeta, mErr := s.store.GetTaskMeta(cleanCtx, pa.taskID); mErr == nil && (curMeta == nil || !curMeta.Status.OccupiesSlot()) {
				releasePreAcquired(pa, false)
			}
		}
		s.refreshTrayBadge(cleanCtx)
		s.emit("state:changed", nil)
		if first != nil {
			if refreshed, err := s.store.GetTask(ctx, first.ID); err == nil && refreshed != nil {
				return refreshed, nil
			}
		}
		return first, nil
	}

	// Multi-task merge into 1 unified batch mission occupying only 1 concurrency slot!
	// Active-lease guard: verify no subtask is owned/active on another host before merging.
	var subSyncKeys []string
	var subProbeLeases []*domain.SyncLeaseToken
	if coord := s.activeSyncCoord(); coord != nil {
		for _, t := range targets {
			if s.isOwnedByOtherHost(t.OwnerHostID) && t.Status.OccupiesSlot() {
				for _, pt := range subProbeLeases {
					_ = coord.ReleaseLease(ctx, pt)
				}
				return nil, formatTaskLeaseHeldErr(t.Title, nil, &t, nil)
			}
			sk := store.ComputeTaskSyncKey(t)
			subSyncKeys = append(subSyncKeys, sk)
			tok, won, lErr := coord.AcquireLease(ctx, "task:"+sk, "batch_merge_check", 30*time.Second)
			if !won {
				for _, pt := range subProbeLeases {
					_ = coord.ReleaseLease(ctx, pt)
				}
				return nil, formatTaskLeaseHeldErr(t.Title, tok, &t, lErr)
			}
			if tok != nil {
				subProbeLeases = append(subProbeLeases, tok)
			}
		}
		defer func() {
			for _, pt := range subProbeLeases {
				_ = coord.ReleaseLease(context.Background(), pt)
			}
		}()
	} else {
		for _, t := range targets {
			subSyncKeys = append(subSyncKeys, store.ComputeTaskSyncKey(t))
		}
	}
	batchID := "batch_" + uuid.NewString()[:8]
	subtasks := make([]domain.BatchSubtask, 0, len(targets))
	archivedSubs := make([]domain.Task, 0, len(targets))
	descParts := make([]string, 0, len(targets))
	for idx, t := range targets {
		subtasks = append(subtasks, domain.BatchSubtask{
			TaskID:    t.ID,
			Title:     t.Title,
			SourceLbl: t.SourceLabel,
		})
		descParts = append(descParts, formatBatchSubtaskSection(idx+1, t))
		t.ParentBatchID = batchID
		t.Status = domain.StatusArchived
		t.ShelvedUntil = nil
		t.ScheduledDispatchAt = nil
		t.ScheduledDispatch = nil
		archivedSubs = append(archivedSubs, t)
	}
	batchExtraNotes := strings.TrimSpace(req.ExtraNotes)
	if len(req.ReferenceTaskIDs) > 0 {
		var refLines []string
		for _, refID := range req.ReferenceTaskIDs {
			if rt, rErr := s.store.GetTaskMeta(ctx, strings.TrimSpace(refID)); rErr == nil && rt != nil {
				var fNames []string
				for j, fc := range rt.Files {
					if j >= 5 {
						break
					}
					fNames = append(fNames, fc.Path)
				}
				line := fmt.Sprintf("- 历史参考「%s」", rt.Title)
				if len(fNames) > 0 {
					line += fmt.Sprintf("（改动文件：%s）", strings.Join(fNames, ", "))
				}
				if sm := strings.TrimSpace(rt.Summary); sm != "" {
					line += "：" + sm
				}
				refLines = append(refLines, line)
			}
		}
		if len(refLines) > 0 {
			batchExtraNotes = mergeNotes(batchExtraNotes, "【相似历史交付参考】\n"+strings.Join(refLines, "\n"))
		}
	}
	batchDepID := strings.TrimSpace(req.DependsOnTaskID)
	batchWaitDep := false
	if batchDepID != "" {
		if depTask, dErr := s.store.GetTaskMeta(ctx, batchDepID); dErr == nil && depTask != nil &&
			depTask.Status != domain.StatusReview && depTask.Status != domain.StatusDone {
			batchWaitDep = true
		}
	}
	batchStatus := domain.StatusQueued
	batchPhase := "排队中"
	if batchWaitDep {
		batchStatus = domain.StatusInbox
		batchPhase = "等待前置任务完成"
	}
	batch := domain.Task{
		ID:                batchID,
		SyncKey:           store.DeterministicBatchSyncKey(subSyncKeys),
		Source:            domain.SourceLocal,
		ExternalID:        batchID,
		SourceLabel:       fmt.Sprintf("批量 %d 项", len(subtasks)),
		Title:             fmt.Sprintf("批处理：%s 等 %d 项", subtasks[0].Title, len(subtasks)),
		Description:       strings.Join(descParts, "\n\n"),
		Status:            batchStatus,
		TargetHostID:      targetHostID,
		QueueOrder:        s.nextQueueOrder(ctx),
		StationID:         station.ID,
		StationName:       station.Name,
		SubAgent:          subAgent,
		RepoPath:          req.RepoPath,
		RepoLabel:         repoLabelOf(req.RepoPath, req.IsCodeTask),
		IsCodeTask:        req.IsCodeTask,
		PermissionMode:    req.PermissionMode,
		Model:             strings.TrimSpace(req.Model),
		Effort:            strings.TrimSpace(req.Effort),
		Sandbox:           strings.TrimSpace(req.Sandbox),
		ExtraNotes:        batchExtraNotes,
		Phase:             batchPhase,
		Subtasks:          subtasks,
		WritebackStatus:   domain.WritebackNone,
		DependsOnTaskID:   batchDepID,
		AutoDispatchOnDep: req.AutoDispatchOnDep || batchWaitDep,
		AutoCrossReview:   req.AutoCrossReview || cfg.AutoCrossReviewDefault,
		UseWorktree:       req.UseWorktree,
	}
	// Carry over all subtasks' SourceMedia and confirmed LinkedContexts media (preserving LocalPath, RemoteCID, RemoteMsgID, and Source).
	for _, t := range targets {
		if len(t.SourceMedia) > 0 {
			batch.SourceMedia = sources.MergeSourceMedia(batch.SourceMedia, t.SourceMedia)
		}
		for _, lc := range t.LinkedContexts {
			if lc.State == "confirmed" && len(lc.Media) > 0 {
				batch.SourceMedia = sources.MergeSourceMedia(batch.SourceMedia, lc.Media)
			}
		}
	}
	if err := s.store.SaveBatchMerge(ctx, batch, archivedSubs); err != nil {
		return nil, err
	}
	// Carry over any pre-staged attachments from merged subtasks into the batch attachment directory
	for _, t := range targets {
		atts := t.Attachments
		if len(atts) == 0 {
			if listed, aErr := s.store.ListAttachments(ctx, t.ID); aErr == nil {
				atts = listed
			}
		}
		for _, att := range atts {
			if strings.TrimSpace(att.StoredPath) != "" || strings.TrimSpace(att.BlobSHA256) != "" {
				_, _, _ = s.workspace.CopyAttachment(ctx, batch.ID, att)
			}
		}
	}
	if batch.ExtraNotes != "" {
		_, _ = s.store.AppendStep(ctx, domain.StepEvent{
			TaskID: batch.ID, RunID: "preflight", Kind: "USER",
			Title: "派发补充说明：" + batch.ExtraNotes,
		})
	}
	unlockDispatch()
	s.PromoteQueue(ctx)
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return s.store.GetTask(ctx, batch.ID)
}

// PromoteQueue advances FIFO queued tasks whenever concurrency slots are available (§4.3 / B3).
// Uses non-blocking TryLock + double-checked promotePending coalescing so AbortTask/CloseTask never deadlock
// or hang the UI while a slow git worktree or runner.Start() is in flight.
func (s *Scheduler) PromoteQueue(ctx context.Context) {
	if s.quitting.Load() {
		return
	}
	s.promotePending.Store(true)
	for {
		if s.quitting.Load() {
			return
		}
		if !s.promoteMu.TryLock() {
			return
		}
		for s.promotePending.Swap(false) {
			if s.quitting.Load() {
				break
			}
			// Always use a fresh detached context so a short-lived caller RPC deadline never strands coalesced queued tasks!
			s.mu.Lock()
			base := s.bgCtx
			s.mu.Unlock()
			if base == nil {
				base = context.Background()
			}
			pCtx, pCancel := context.WithTimeout(base, 45*time.Second)
			s.promoteQueueLocked(pCtx)
			pCancel()
		}
		s.promoteMu.Unlock()
		if !s.promotePending.Load() {
			return
		}
	}
}

func (s *Scheduler) promoteQueueLocked(ctx context.Context) {
	if hasQ, supported, err := hasQueuedTasksFast(ctx, s.store); err == nil && supported && !hasQ {
		return
	}
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	tasks, err := listTasksByStatusesFast(ctx, s.store, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusQueued)
	if err != nil {
		return
	}
	used := 0
	var queued []domain.Task
	for _, t := range tasks {
		if t.Status.OccupiesSlot() {
			if !s.isOwnedByOtherHost(t.OwnerHostID) {
				used++
			}
		} else if t.Status == domain.StatusQueued {
			if s.isTargetedToOtherHost(t.TargetHostID) {
				continue
			}
			if strings.TrimSpace(t.TargetHostID) == "" && s.shouldDeferAutoExecForWork(ctx, "task:"+taskCanonicalSyncKey(t)) {
				continue
			}
			queued = append(queued, t)
		}
	}
	sort.Slice(queued, func(i, j int) bool {
		if queued[i].QueueOrder != queued[j].QueueOrder {
			return queued[i].QueueOrder < queued[j].QueueOrder
		}
		return queued[i].UpdatedAt.Before(queued[j].UpdatedAt)
	})
	for _, q := range queued {
		if used >= cfg.MaxConcurrency {
			break
		}
		full, err := s.store.GetTask(ctx, q.ID)
		if err != nil || full == nil || full.Status != domain.StatusQueued {
			continue
		}
		if s.isTargetedToOtherHost(full.TargetHostID) {
			continue
		}
		if strings.TrimSpace(full.TargetHostID) == "" && s.shouldDeferAutoExecForWork(ctx, "task:"+taskCanonicalSyncKey(*full)) {
			continue
		}
		started, err := s.startTaskRun(ctx, *full, cfg)
		if err != nil {
			if errors.Is(err, errRemoteLeaseHeld) {
				continue
			}
			errTitle := "启动失败：" + err.Error()
			dupStep := false
			if len(full.Steps) > 0 && strings.TrimSpace(full.Steps[len(full.Steps)-1].Title) == errTitle {
				dupStep = true
			}
			_, _ = s.store.UpdateTask(ctx, full.ID, func(cur *domain.Task) (bool, error) {
				if cur.Status != domain.StatusQueued && cur.Status != domain.StatusRunning {
					return false, nil
				}
				nowFail := time.Now().UTC()
				freezeElapsed(cur, nowFail)
				recordTerminalTransition(cur, domain.StatusFailed, nowFail)
				cur.LastError = err.Error()
				cur.Phase = "启动失败"
				return true, nil
			})
			if !dupStep {
				_, _ = s.store.AppendStep(ctx, domain.StepEvent{
					TaskID: full.ID, RunID: full.ActiveRunID, Kind: "SYSTEM", Title: errTitle,
				})
			}
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
			continue
		}
		if started {
			used++
		}
	}
}

func (s *Scheduler) startTaskRun(ctx context.Context, t domain.Task, cfg domain.AppSettings) (bool, error) {
	s.stopAdoptedWatcher(t.ID)
	station, ok := s.stationProbe(t.StationID)
	if !ok || !station.Ready {
		if fresh, fok := s.reprobeStationOnDemand(ctx, t.StationID, cfg); fok && fresh.Ready {
			station, ok = fresh, true
		}
	}
	if !ok || !station.Ready {
		return false, fmt.Errorf("工位 %s 当前不可用", t.StationID)
	}
	runner, ok := s.registry.Get(t.StationID)
	if !ok {
		return false, fmt.Errorf("未注册执行引擎：%s", t.StationID)
	}

	runID := "run_" + uuid.NewString()[:8]
	var taskLeaseTok *domain.SyncLeaseToken
	if coord := s.activeSyncCoord(); coord != nil {
		s.mu.Lock()
		existingTok := s.taskLeases[t.ID]
		s.mu.Unlock()
		if existingTok != nil {
			taskLeaseTok = existingTok
		} else {
			syncKey := store.ComputeTaskSyncKey(t)
			tok, won, lErr := coord.AcquireLease(ctx, "task:"+syncKey, runID, 90*time.Second)
			if !won {
				return false, formatTaskLeaseHeldErr(t.Title, tok, &t, lErr)
			}
			taskLeaseTok = tok
			if tok != nil {
				s.mu.Lock()
				s.taskLeases[t.ID] = tok
				s.mu.Unlock()
			}
		}
	}

	// For handed-off or cross-host tasks whose local RepoPath is empty (e.g. non-Git folder workspace
	// stripped during sync), resolve by RepoLabel against local settings.Repos or fall back to DefaultWorkspace.
	if t.StationID != domain.StationCloudAI {
		rp := strings.TrimSpace(t.RepoPath)
		needResolveLocalRepo := rp == ""
		if !needResolveLocalRepo && rp != "__noncode__" {
			if fi, stErr := os.Stat(rp); stErr != nil || !fi.IsDir() {
				needResolveLocalRepo = true
			}
		}
		if needResolveLocalRepo {
			var resolvedPath, resolvedLabel string
			cleanLbl := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(t.RepoLabel), " / worktree"))
			if cleanLbl != "" && cleanLbl != "独立非代码目录" {
				for _, r := range cfg.Repos {
					cand := strings.TrimSpace(r.Path)
					if cand == "" {
						continue
					}
					if strings.EqualFold(strings.TrimSpace(r.Name), cleanLbl) || strings.EqualFold(filepath.Base(filepath.Clean(cand)), cleanLbl) {
						if fi, stErr := os.Stat(cand); stErr == nil && fi.IsDir() {
							resolvedPath = cand
							resolvedLabel = strings.TrimSpace(r.Name)
							if resolvedLabel == "" {
								resolvedLabel = filepath.Base(filepath.Clean(cand))
							}
							break
						}
					}
				}
			}
			if resolvedPath == "" && (strings.TrimSpace(t.HandoffContext) != "" || rp != "") {
				if dw := strings.TrimSpace(cfg.DefaultWorkspace); dw != "" && dw != "__noncode__" {
					if fi, stErr := os.Stat(dw); stErr == nil && fi.IsDir() {
						resolvedPath = dw
						for _, r := range cfg.Repos {
							if strings.EqualFold(filepath.Clean(strings.TrimSpace(r.Path)), filepath.Clean(dw)) && strings.TrimSpace(r.Name) != "" {
								resolvedLabel = strings.TrimSpace(r.Name)
								break
							}
						}
						if resolvedLabel == "" {
							resolvedLabel = filepath.Base(filepath.Clean(dw))
						}
					}
				}
			}
			if resolvedPath != "" {
				t.RepoPath = resolvedPath
				if resolvedLabel != "" && (strings.TrimSpace(t.RepoLabel) == "" || strings.TrimSpace(t.RepoLabel) == "独立非代码目录") {
					t.RepoLabel = resolvedLabel
				}
			}
		}
	}

	// Non-Git directory guard: if t.RepoPath points to an existing local directory without .git
	// (e.g. a multi-repo parent workspace like D:\赢他科技 dispatched from mobile or cross-host),
	// disable worktree isolation cleanly and run directly inside that folder instead of failing.
	downgradedNonGit := false
	if rp := strings.TrimSpace(t.RepoPath); rp != "" && (t.IsCodeTask || t.UseWorktree) {
		if fi, stErr := os.Stat(rp); stErr == nil && fi.IsDir() {
			if _, gitErr := os.Stat(filepath.Join(rp, ".git")); gitErr != nil {
				t.IsCodeTask = false
				t.UseWorktree = false
				downgradedNonGit = true
			}
		}
	}

	// Desktop-managed stations (Orca, T3 Code) manage their own worktrees/projects directly unless UseWorktree is explicitly requested:
	createStarHelmWorktree := t.IsCodeTask && (t.UseWorktree || (t.StationID != domain.StationOrca && t.StationID != domain.StationT3Code))
	workDir, branch, err := s.workspace.PrepareWorkspace(ctx, t.ID, t.RepoPath, createStarHelmWorktree)
	if err != nil {
		s.releaseTaskLease(ctx, t.ID)
		return false, err
	}
	emptyMCP, _ := agents.EnsureEmptyMCPConfig(s.store.RootDir())
	agySettings, _ := agents.EnsureAgySettingsConfig(s.store.RootDir(), cfg.IsolationPolicy, t.PermissionMode)
	attachDir := s.workspace.AttachDir(t.ID)

	// Capture lightweight workspace git baseline BEFORE agent touches files (#14)
	var capturedBase *domain.WorkspaceBaseline
	if t.IsCodeTask && t.Baseline == nil && strings.TrimSpace(workDir) != "" {
		bCtx, bCancel := context.WithTimeout(ctx, 5*time.Second)
		if b, bErr := s.CaptureWorkspaceBaseline(bCtx, workDir); bErr == nil && b != nil {
			capturedBase = b
		}
		bCancel()
	}

	now := time.Now().UTC()
	selfHostID := s.syncSelfHostID()
	selfHostName := s.syncSelfHostName()
	var launched bool
	updated, uErr := s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusQueued {
			return false, nil
		}
		cur.Status = domain.StatusRunning
		cur.ActiveRunID = runID
		if selfHostID != "" {
			cur.OwnerHostID = selfHostID
			cur.OwnerHostName = selfHostName
		}
		if strings.TrimSpace(cur.SyncKey) == "" {
			cur.SyncKey = store.ComputeTaskSyncKey(*cur)
		}
		cur.WorkspacePath = workDir
		if strings.TrimSpace(t.RepoPath) != "" && strings.TrimSpace(cur.RepoPath) == "" {
			cur.RepoPath = t.RepoPath
		}
		if strings.TrimSpace(t.RepoLabel) != "" && (strings.TrimSpace(cur.RepoLabel) == "" || strings.TrimSpace(cur.RepoLabel) == "独立非代码目录") {
			cur.RepoLabel = t.RepoLabel
		}
		if downgradedNonGit {
			cur.IsCodeTask = false
			cur.UseWorktree = false
		}
		cur.BranchName = branch
		if capturedBase != nil && cur.Baseline == nil {
			cur.Baseline = capturedBase
		}
		cur.Detachable = station.SupportsDetach
		cur.Phase = "启动中"
		cur.Stalled = false
		cur.StartedAt = &now
		cur.LastOutputAt = &now
		cur.NeedsMeSince = nil
		launched = true
		return true, nil
	})
	if uErr != nil {
		s.releaseTaskLease(ctx, t.ID)
		return false, uErr
	}
	if !launched || updated == nil {
		// Task was withdrawn, closed, or cancelled while PrepareWorkspace was running.
		s.releaseTaskLease(ctx, t.ID)
		return false, nil
	}
	prevAtts, prevScr := t.Attachments, t.LiveScreen
	t = *updated
	if freshAtts, aErr := s.store.ListAttachments(ctx, t.ID); aErr == nil {
		t.Attachments = freshAtts
	} else {
		t.Attachments = prevAtts
	}
	if hasResumableHandle(&t, "") {
		if freshScr, sErr := s.store.GetTaskScreen(ctx, t.ID); sErr == nil && freshScr != "" {
			t.LiveScreen = freshScr
		} else {
			t.LiveScreen = prevScr
		}
	} else {
		// Fresh session with no resumable handle: never stitch a stale screen from a dead historical session!
		t.LiveScreen = ""
	}

	// Immediately notify UI & tray once StatusQueued -> StatusRunning is committed so slow media/worktree/runner
	// startup or coalesced PromoteQueue passes never leave the task visually stuck in StatusQueued!
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)

	// Register activeRunID BEFORE runner.Start so AbortTask/ResetTaskToInbox/CloseTask/PrepareQuit racing with startup
	// is detected immediately — never delete(s.abortedRuns, runID) because runID is a fresh UUID!
	var recentInputAt time.Time
	s.mu.Lock()
	if _, alreadyAborted := s.abortedRuns[runID]; alreadyAborted || s.quitting.Load() {
		s.mu.Unlock()
		s.releaseTaskLease(ctx, t.ID)
		return false, nil
	}
	s.activeRunID[t.ID] = runID
	if rm, ok := s.pendingReattachMeta[t.ID]; ok {
		s.reattachRuns[runID] = rm
		recentInputAt = rm.recentInputAt
		delete(s.pendingReattachMeta, t.ID)
	}
	delete(s.lastStepTouch, t.ID)
	if t.LiveScreen != "" && s.liveScreens[t.ID] == "" {
		s.liveScreens[t.ID] = t.LiveScreen
	} else if !hasResumableHandle(&t, "") {
		delete(s.liveScreens, t.ID)
	}
	s.mu.Unlock()

	// Mark queued attachments as delivered at launch (§4.6 / E2)
	for _, att := range t.Attachments {
		if !att.Delivered {
			att.Delivered = true
			_ = s.store.SaveAttachment(ctx, att)
		}
	}

	modelLbl := t.Model
	if modelLbl == "" {
		modelLbl = "默认"
	}
	effortLbl := t.Effort
	if effortLbl == "" {
		effortLbl = "默认"
	}
	initStepTitle := fmt.Sprintf("Init workspace (%s) · 模型=%s · 推理=%s · 模式=%s", workDir, modelLbl, effortLbl, t.PermissionMode)
	if t.StationID == domain.StationCloudAI {
		effModel := modelLbl
		if ca, ok := cfg.EffectiveCloudAgentConfig(); ok && effModel == "默认" && strings.TrimSpace(ca.Model) != "" {
			effModel = ca.Model
		}
		initStepTitle = fmt.Sprintf("已连接云端 AI 助手（模型：%s）", effModel)
	}
	if strings.TrimSpace(t.SessionID) == "" {
		_, _ = s.store.AppendStep(ctx, domain.StepEvent{
			TaskID: t.ID, RunID: runID, Kind: "TOOL",
			Title: initStepTitle,
		})
	}

	promptTask := t
	if promptTask.Source == domain.SourceDingTalkDida {
		if allTasks, lErr := s.store.ListTasksLight(ctx); lErr == nil {
			healedIdx := -1
			for i := range allTasks {
				if allTasks[i].ID == promptTask.ID {
					allTasks[i] = promptTask
					healedIdx = i
					break
				}
			}
			if healedIdx < 0 {
				healedIdx = len(allTasks)
				allTasks = append(allTasks, promptTask)
			}
			sources.HealDingTalkTasksContext(allTasks, cfg.DingTalkSelfAliases)
			promptTask = allTasks[healedIdx]
		}
	}
	// Materialize missing remote metadata/comments/SourceMedia (DingTalk / Yunxiao / Dida365 + batch subtasks + linked contexts)
	// and stage readable copies into AttachDir/source_media/ BEFORE appending subtasks and building the prompt.
	s.preparePromptTaskMedia(ctx, &promptTask, cfg)
	if hasHostSubtask(t.Subtasks, t.ID) {
		var extraParts []string
		for idx, ref := range t.Subtasks {
			if ref.IsHost || strings.TrimSpace(ref.TaskID) == t.ID {
				continue
			}
			if sub, gErr := s.store.GetTask(ctx, ref.TaskID); gErr == nil && sub != nil {
				extraParts = append(extraParts, formatBatchSubtaskSection(idx+1, *sub))
			}
		}
		if len(extraParts) > 0 {
			if strings.TrimSpace(promptTask.Description) != "" {
				promptTask.Description = strings.TrimSpace(promptTask.Description) + "\n\n---\n以下为追加合并的待办子任务：\n\n" + strings.Join(extraParts, "\n\n")
			} else {
				promptTask.Description = strings.Join(extraParts, "\n\n")
			}
		}
	} else if len(t.Subtasks) > 0 {
		// Classic merged batch: refresh Description on the prompt copy from freshly materialized subtasks
		// so any newly synced remote comments or confirmed linked contexts are guaranteed to be included.
		var freshParts []string
		for idx, ref := range t.Subtasks {
			if sub, gErr := s.store.GetTask(ctx, ref.TaskID); gErr == nil && sub != nil {
				freshParts = append(freshParts, formatBatchSubtaskSection(idx+1, *sub))
			}
		}
		if len(freshParts) == len(t.Subtasks) {
			promptTask.Description = strings.Join(freshParts, "\n\n")
		}
	}
	// Enrich with upstream dependency context and parent requirement / sibling split context when applicable.
	s.enrichPromptTaskRelations(ctx, &promptTask, cfg)
	// Track confirmed LinkedContexts that will be freshly fed by BuildUnifiedPrompt so we can stamp FedToAgentAt once started.
	var fedLinkedIDs map[string]bool
	if strings.TrimSpace(t.SessionID) == "" && len(promptTask.LinkedContexts) > 0 {
		for _, lc := range promptTask.LinkedContexts {
			if lc.State == "confirmed" && lc.FedToAgentAt == nil && strings.TrimSpace(lc.ID) != "" {
				if fedLinkedIDs == nil {
					fedLinkedIDs = make(map[string]bool)
				}
				fedLinkedIDs[lc.ID] = true
			}
		}
	}
	// Inject distilled project quality lessons (#4) and predecessor handoff context (#15) into prompt
	if lessons := s.MatchingLessonsForTask(ctx, promptTask); len(lessons) > 0 {
		var lLines []string
		for _, ls := range lessons {
			lLines = append(lLines, fmt.Sprintf("- [%s] %s", ls.Title, ls.Rule))
		}
		promptTask.ExtraNotes = mergeNotes(promptTask.ExtraNotes, "【历史返工防坑规范（请务必自检）】\n"+strings.Join(lLines, "\n"))
	}
	if hc := strings.TrimSpace(promptTask.HandoffContext); hc != "" && !strings.Contains(promptTask.ExtraNotes, hc) {
		promptTask.ExtraNotes = mergeNotes(promptTask.ExtraNotes, "【前置任务接力上下文】\n"+hc)
	}
	prompt := agents.BuildUnifiedPrompt(promptTask, promptTask.Subtasks, attachDir, cfg.IsolationPolicy)
	s.mu.Lock()
	resumePrompt := mergeNotes(s.pendingResumePrompt[t.ID], s.pendingSubtaskPrompt[t.ID])
	delete(s.pendingResumePrompt, t.ID)
	delete(s.pendingSubtaskPrompt, t.ID)
	s.mu.Unlock()
	var stationOv domain.StationOverride
	if ov, ok := cfg.StationOverrides[t.StationID]; ok {
		stationOv = ov
	}
	var customAgentCfg *domain.CustomAgentConfig
	var mountedMCPs []domain.MCPServerConfig
	if t.StationID == domain.StationCloudAI {
		if ca, ready := cfg.EffectiveCloudAgentConfig(); ready {
			cp := ca
			if m := strings.TrimSpace(t.Model); m != "" {
				cp.Model = m
			}
			customAgentCfg = &cp
		}
	} else if domain.IsCustomStationID(t.StationID) {
		caID := domain.CustomAgentIDFromStation(t.StationID)
		for i := range cfg.CustomAgents {
			if cfg.CustomAgents[i].ID == caID {
				cp := cfg.CustomAgents[i]
				customAgentCfg = &cp
				break
			}
		}
		if customAgentCfg != nil && len(customAgentCfg.MCPServerIDs) > 0 {
			want := make(map[string]bool, len(customAgentCfg.MCPServerIDs))
			for _, mid := range customAgentCfg.MCPServerIDs {
				want[mid] = true
			}
			for _, srv := range cfg.MCPServers {
				if srv.Enabled && want[srv.ID] {
					mountedMCPs = append(mountedMCPs, srv)
				}
			}
		}
	}
	var usedOrcaHandles map[string]bool
	if t.StationID == domain.StationOrca {
		usedOrcaHandles = s.collectOtherOrcaHandles(ctx, t.ID)
	}
	subAgentDefaultModel := ""
	if t.StationID == domain.StationT3Code && strings.TrimSpace(t.SubAgent) != "" {
		for _, sa := range station.SubAgents {
			if strings.EqualFold(strings.TrimSpace(sa.ID), strings.TrimSpace(t.SubAgent)) {
				if dm := strings.TrimSpace(sa.DefaultModel); dm != "" {
					subAgentDefaultModel = dm
				} else if len(sa.AvailableModels) > 0 {
					subAgentDefaultModel = strings.TrimSpace(sa.AvailableModels[0])
				}
				break
			}
		}
	}
	spec := agents.RunSpec{
		TaskID:               t.ID,
		TaskTitle:            t.Title,
		RunID:                runID,
		StationID:            t.StationID,
		ExecutablePath:       station.EffectivePath,
		CustomArgs:           stationOv.CustomArgs,
		RepoPath:             t.RepoPath,
		WorkDir:              workDir,
		AttachDir:            attachDir,
		Prompt:               prompt,
		ResumePrompt:         resumePrompt,
		ResumeSessionID:      t.SessionID,
		OrcaPaneKey:          t.OrcaPaneKey,
		OrcaSessionID:        t.OrcaSessionID,
		OrcaWorktreeID:         t.OrcaWorktreeID,
		OrcaResumeCmd:          t.OrcaResumeCmd,
		ExternalTranscriptPath: t.ExternalTranscriptPath,
		SubAgent:               t.SubAgent,
		SubAgentDefaultModel: subAgentDefaultModel,
		PermissionMode:       t.PermissionMode,
		Model:             t.Model,
		Effort:            t.Effort,
		Sandbox:           t.Sandbox,
		IsolationPolicy:   cfg.IsolationPolicy,
		EmptyMCPConfig:    emptyMCP,
		AgySettingsConfig: agySettings,
		StationOverride:   stationOv,
		CustomAgent:       customAgentCfg,
		MCPServers:        mountedMCPs,
		UsedHandles:       usedOrcaHandles,
		IsFocused: func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.isTaskFocusedLocked(t.ID)
		},
		RecentInputAt: recentInputAt,
	}

	// Warm PTY reuse: only reuse if alive, same station, EXACT same launch/permission/workdir fingerprint, AND a non-empty prompt to send!
	wantFP := ptyConfigFingerprint(spec)
	promptToSend := strings.TrimSpace(resumePrompt)
	if promptToSend == "" && t.SessionID == "" {
		promptToSend = strings.TrimSpace(prompt)
	}
	s.mu.Lock()
	warmPTY := s.livePTYs[t.ID]
	warmStation := s.livePTYStation[t.ID]
	warmFP := s.livePTYFingerprint[t.ID]
	s.mu.Unlock()
	canReuseWarmPTY := !(t.StationID == domain.StationCodex && runtime.GOOS == "windows" && strings.TrimSpace(t.SessionID) != "")
	if canReuseWarmPTY && warmPTY != nil && warmPTY.IsAlive() && warmStation == t.StationID && warmFP == wantFP && promptToSend != "" && agents.ShouldUseNativePTY(t.StationID, stationOv.LaunchMode) {
		warmPTY.SetRunID(runID)
		s.mu.Lock()
		_, wasAborted := s.abortedRuns[runID]
		stillSameRun := s.activeRunID[t.ID] == runID
		isQuitting := s.quitting.Load()
		if !wasAborted && !isQuitting && stillSameRun {
			s.sessions[t.ID] = warmPTY.(agents.SessionHandle)
			s.touchLivePTYOrderLocked(t.ID)
			s.mu.Unlock()
			if err := warmPTY.(agents.SessionHandle).SendInput(ctx, promptToSend); err == nil {
				s.markLinkedContextsFedOnLaunch(ctx, t.ID, fedLinkedIDs)
				s.startTaskLeaseRenewal(t.ID, runID, taskLeaseTok)
				s.publishTaskRunProjection(ctx, t, "", "")
				return true, nil
			}
			// SendInput failed (PTY died concurrently): detach s.sessions before closing & relaunching!
			s.mu.Lock()
			if s.sessions[t.ID] == warmPTY.(agents.SessionHandle) {
				delete(s.sessions, t.ID)
			}
			s.mu.Unlock()
			s.closeManagedPTY(ctx, t.ID)
		} else {
			s.mu.Unlock()
			return false, nil
		}
	} else if warmPTY != nil {
		s.closeManagedPTY(ctx, t.ID)
	}

	// Register session safely: guard against synchronous EventCompleted/EventFailed/EventPaused, startup Abort, AND PrepareQuit TOCTOU!
	var finishedEarly atomic.Bool
	handle, err := runner.Start(ctx, spec, func(ev agents.AgentEvent) {
		if ev.Kind == agents.EventCompleted || ev.Kind == agents.EventFailed || ev.Kind == agents.EventPaused {
			finishedEarly.Store(true)
		}
		evRunID := runID
		if ev.RunID != "" {
			evRunID = ev.RunID
		}
		s.handleAgentEvent(t.ID, evRunID, ev)
	})
	if err != nil {
		s.mu.Lock()
		if s.activeRunID[t.ID] == runID {
			delete(s.sessions, t.ID)
			delete(s.activeRunID, t.ID)
			if !s.termBurstActive[t.ID] {
				delete(s.liveScreens, t.ID)
			}
		}
		delete(s.abortedRuns, runID)
		delete(s.reattachRuns, runID)
		s.mu.Unlock()
		// Roll back StatusRunning -> StatusFailed immediately so concurrency slot is never leaked!
		failedSnap, _ := s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			if cur.ActiveRunID != runID || cur.Status != domain.StatusRunning {
				return false, nil
			}
			nowFail := time.Now().UTC()
			freezeElapsed(cur, nowFail)
			recordTerminalTransition(cur, domain.StatusFailed, nowFail)
			cur.LastError = err.Error()
			cur.Phase = "启动失败"
			return true, nil
		})
		s.releaseTaskLease(ctx, t.ID)
		if failedSnap != nil {
			s.publishTaskRunProjection(ctx, *failedSnap, "", "")
		}
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		return false, err
	}

	s.mu.Lock()
	_, wasAborted := s.abortedRuns[runID]
	stillSameRun := s.activeRunID[t.ID] == runID
	isQuitting := s.quitting.Load()
	keepDetach := s.quitKeepDetachable.Load()
	if !wasAborted && !isQuitting && stillSameRun && !finishedEarly.Load() {
		s.sessions[t.ID] = handle
		if ptyH, ok := handle.(agents.NativePTYHandle); ok {
			s.registerManagedPTYLocked(t.ID, t.StationID, wantFP, ptyH)
		}
		s.mu.Unlock()
		s.markLinkedContextsFedOnLaunch(ctx, t.ID, fedLinkedIDs)
		s.startTaskLeaseRenewal(t.ID, runID, taskLeaseTok)
		s.publishTaskRunProjection(ctx, t, "", "")
		return true, nil
	}
	if !wasAborted && !isQuitting && finishedEarly.Load() {
		if ptyH, ok := handle.(agents.NativePTYHandle); ok && ptyH.IsAlive() {
			s.registerManagedPTYLocked(t.ID, t.StationID, wantFP, ptyH)
		}
	}
	delete(s.reattachRuns, runID)
	s.mu.Unlock()
	if !wasAborted && !isQuitting && finishedEarly.Load() {
		s.markLinkedContextsFedOnLaunch(ctx, t.ID, fedLinkedIDs)
	}

	if handle != nil {
		if isQuitting && keepDetach && handle.Detachable() {
			_ = handle.Detach()
		} else if wasAborted || isQuitting || (!finishedEarly.Load() && !stillSameRun) {
			if ptyH, ok := handle.(agents.NativePTYHandle); ok {
				_ = ptyH.GracefulQuit()
			} else {
				_ = handle.Abort()
			}
		}
	}
	return false, nil
}

// UpdateTaskRunConfig updates model, reasoning effort, permission mode, and sandbox flags on a task
// (including while queued, running, paused, or waiting for user input). When ApplyNow is true on a
// resumable running session, the current turn restarts seamlessly with the new parameters on the same session ID.
func (s *Scheduler) UpdateTaskRunConfig(ctx context.Context, req domain.UpdateTaskRunConfigRequest) (*domain.Task, error) {
	if strings.TrimSpace(req.TaskID) == "" {
		return nil, errors.New("缺少任务 ID")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	updated, err := s.store.UpdateTask(ctx, req.TaskID, func(cur *domain.Task) (bool, error) {
		cur.Model = strings.TrimSpace(req.Model)
		cur.Effort = strings.TrimSpace(req.Effort)
		if req.PermissionMode != "" {
			cur.PermissionMode = req.PermissionMode
		}
		cur.Sandbox = strings.TrimSpace(req.Sandbox)
		return true, nil
	})
	if err != nil || updated == nil {
		return nil, errors.New("任务不存在")
	}

	agySettings, _ := agents.EnsureAgySettingsConfig(s.store.RootDir(), cfg.IsolationPolicy, updated.PermissionMode)
	s.mu.Lock()
	sess := s.sessions[updated.ID]
	s.mu.Unlock()
	if sess != nil {
		if updater, ok := sess.(agents.RunConfigUpdater); ok {
			updater.UpdateRunConfig(updated.Model, updated.Effort, updated.PermissionMode, updated.Sandbox, agySettings)
		}
	}

	mLbl := updated.Model
	if mLbl == "" {
		mLbl = "默认"
	}
	eLbl := updated.Effort
	if eLbl == "" {
		eLbl = "默认"
	}
	sbLbl := updated.Sandbox
	if sbLbl == "" {
		sbLbl = "跟随模式"
	}
	canHotRestart := req.ApplyNow && sess != nil &&
		(updated.StationID == domain.StationClaude || updated.StationID == domain.StationAgy ||
			updated.StationID == domain.StationCodex || updated.StationID == domain.StationCursor) &&
		updated.Status == domain.StatusRunning && updated.Detachable && strings.TrimSpace(updated.SessionID) != ""
	effectHint := "已写入（将在下一轮对话/续跑生效）"
	if updated.StationID == domain.StationOrca || updated.StationID == domain.StationT3Code {
		effectHint = "已记录（正在运行的桌面端会话也可直接在 Orca / T3 Code 界面切换模型）"
	} else if canHotRestart {
		effectHint = "已热切换并保留上下文重启当前轮次"
	}
	_, _ = s.store.AppendStep(ctx, domain.StepEvent{
		TaskID: updated.ID, RunID: updated.ActiveRunID, Kind: "SYSTEM",
		Title: fmt.Sprintf("执行参数更新：模型=%s · 推理=%s · 模式=%s · 沙箱=%s（%s）", mLbl, eLbl, updated.PermissionMode, sbLbl, effectHint),
	})

	if canHotRestart {
		frontOrd := s.frontQueueOrder(ctx)
		// Drain any queued steer prompts before aborting so hot-switch never loses follow-up instructions!
		var drainedPrompts []string
		s.mu.Lock()
		if dr, ok := s.sessions[updated.ID].(agents.PendingPromptDrainer); ok {
			drainedPrompts = dr.DrainPendingPrompts()
		}
		if subPrompt := strings.TrimSpace(s.pendingSubtaskPrompt[updated.ID]); subPrompt != "" {
			drainedPrompts = append(drainedPrompts, subPrompt)
			delete(s.pendingSubtaskPrompt, updated.ID)
		}
		s.mu.Unlock()
		// Abort without promoting yet so no other queued card steals this concurrency slot before we re-queue!
		s.abortActiveSessionWithPromote(ctx, updated.ID, false)
		hotNow := time.Now().UTC()
		var queuedOK bool
		_, _ = s.store.UpdateTask(ctx, updated.ID, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusRunning && cur.Status != domain.StatusNeedsMe {
				return false, nil
			}
			freezeElapsed(cur, hotNow)
			cur.Status = domain.StatusQueued
			cur.ActiveRunID = ""
			cur.Phase = "按新参数热切续跑"
			cur.NeedsMeSince = nil
			cur.QueueOrder = frontOrd
			cur.ExtraNotes = mergeNotes(cur.ExtraNotes, "（参数已热切换，请沿用上下文继续当前工作）")
			queuedOK = true
			return true, nil
		})
		if queuedOK {
			resumeMsg := "执行参数已热切换，请沿用当前上下文继续完成任务。"
			if len(drainedPrompts) > 0 {
				resumeMsg = mergeNotes(resumeMsg, strings.Join(drainedPrompts, "\n"))
			}
			s.mu.Lock()
			s.pendingResumePrompt[updated.ID] = mergeNotes(s.pendingResumePrompt[updated.ID], resumeMsg)
			s.mu.Unlock()
			s.PromoteQueue(ctx)
			if ref, err := s.store.GetTask(ctx, updated.ID); err == nil && ref != nil {
				updated = ref
			}
		} else {
			// Ensure freed concurrency slot is never leaked if status transitioned concurrently.
			s.PromoteQueue(ctx)
		}
	}
	s.emit("state:changed", nil)
	return updated, nil
}

func (s *Scheduler) handleAgentEvent(taskID, runID string, ev agents.AgentEvent) {
	if s.quitting.Load() {
		return
	}
	// Fast-path: live PTY byte chunks & user-initiated follow-up turns are delivered even while a
	// warm PTY is parked in StatusReview/StatusPaused (when activeRunID has been cleared after turn completion).
	if ev.Kind == agents.EventPtyChunk {
		// Unified SSOT terminal UI consumes `task:screen` across all agents; raw PTY byte chunks remain
		// in-process inside ptySession's RingBuffer & VTScreen with zero WebView2 base64 IPC overhead.
		return
	}
	if ev.Kind == agents.EventTurnActive {
		s.handlePTYTurnActive(context.Background(), taskID)
		return
	}
	// If a warm PTY emitted a stamped ev.RunID, it already carries the authoritative runID without
	// ever letting an old replaced PTY hijack a newer run!
	if ev.RunID != "" {
		runID = ev.RunID
	}

	if s.isRunAbortedOrQuitting(taskID, runID) {
		return
	}
	ctx := context.Background()
	now := time.Now().UTC()

	switch ev.Kind {
	case agents.EventSessionID:
		var updatedMeta bool
		_, _ = s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
			if t.ActiveRunID != runID || t.Status == domain.StatusDone || t.Status == domain.StatusCancelled || t.Status == domain.StatusArchived || t.Status == domain.StatusPaused || t.Status == domain.StatusQueued {
				return false, nil
			}
			if ev.SessionID != "" {
				t.SessionID = ev.SessionID
			}
			if ev.Reopened && ev.OrcaPaneKey == "" {
				t.OrcaPaneKey = ""
			} else if ev.OrcaPaneKey != "" {
				t.OrcaPaneKey = ev.OrcaPaneKey
			}
			if ev.Reopened && ev.OrcaSessionID == "" {
				t.OrcaSessionID = ""
			} else if ev.OrcaSessionID != "" {
				t.OrcaSessionID = ev.OrcaSessionID
			}
			if ev.OrcaWorktreeID != "" {
				t.OrcaWorktreeID = ev.OrcaWorktreeID
			}
			if ev.OrcaResumeCmd != "" {
				t.OrcaResumeCmd = ev.OrcaResumeCmd
			}
			if ev.WorkspacePath != "" {
				t.WorkspacePath = ev.WorkspacePath
			}
			if ev.BranchName != "" {
				t.BranchName = ev.BranchName
			}
			updatedMeta = true
			return true, nil
		})
		if updatedMeta {
			s.emit("state:changed", nil)
		}

	case agents.EventStep:
		if ev.Step != nil {
			nextPhase := inferPhase(ev.Step.Kind, ev.Step.Title)
			s.mu.Lock()
			// O(1) stale-run guard even inside the 1.5s DB-write throttle window!
			_, isAborted := s.abortedRuns[runID]
			if s.activeRunID[taskID] != runID || isAborted {
				s.mu.Unlock()
				return
			}
			if ev.Step.Kind == "OUT" && strings.TrimSpace(ev.Step.Title) != "" {
				if rm, ok := s.reattachRuns[runID]; ok {
					if strings.TrimSpace(ev.Step.Title) != strings.TrimSpace(rm.prevSummary) {
						rm.hadNewOutput = true
						s.reattachRuns[runID] = rm
						delete(s.reattachBackoffUntil, taskID)
						delete(s.reattachZeroStreak, taskID)
					}
				} else {
					delete(s.reattachBackoffUntil, taskID)
					delete(s.reattachZeroStreak, taskID)
				}
			}
			lastTouch := s.lastStepTouch[taskID]
			needMetaWrite := lastTouch.IsZero() || now.Sub(lastTouch) >= 10*time.Second
			if needMetaWrite {
				s.lastStepTouch[taskID] = now
			}
			s.mu.Unlock()

			allowStep := true
			var clearedStalled bool
			if needMetaWrite {
				updated, _ := s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
					if t.ActiveRunID != runID || t.Status == domain.StatusDone || t.Status == domain.StatusCancelled || t.Status == domain.StatusArchived || t.Status == domain.StatusPaused {
						return false, nil
					}
					if t.Stalled {
						clearedStalled = true
					}
					t.LastOutputAt = &now
					t.Stalled = false
					t.Phase = nextPhase
					return true, nil
				})
				allowStep = updated != nil && updated.ActiveRunID == runID &&
					updated.Status != domain.StatusCancelled && updated.Status != domain.StatusDone &&
					updated.Status != domain.StatusArchived && updated.Status != domain.StatusPaused
			}
			if allowStep {
				s.emit("task:step", ev.Step)
				_, _ = s.store.AppendStep(ctx, *ev.Step)
				s.tryIngestReleasePipelineMarkers(ctx, taskID, ev.Step.Title+"\n"+ev.Step.Raw)
				if needMetaWrite {
					s.maybePublishTaskRunHeartbeat(ctx, taskID, runID)
				}
				if clearedStalled {
					s.emit("state:changed", nil)
				}
			}
		}

	case agents.EventTermScreen:
		if ev.Screen != "" {
			isTermScreenValidLocked := func() bool {
				if _, aborted := s.abortedRuns[runID]; aborted {
					return false
				}
				curActive := s.activeRunID[taskID]
				if curActive == runID {
					return true
				}
				return curActive == "" && s.livePTYs[taskID] != nil && s.livePTYs[taskID].IsAlive()
			}
			s.mu.Lock()
			if !isTermScreenValidLocked() {
				s.mu.Unlock()
				return
			}
			prevScreen := s.liveScreens[taskID]
			prevRev := s.liveScreenRev[taskID]
			lastTouch := s.lastStepTouch[taskID]
			needMetaWrite := lastTouch.IsZero() || now.Sub(lastTouch) >= 10*time.Second
			if needMetaWrite {
				s.lastStepTouch[taskID] = now
			}
			s.mu.Unlock()

			// Perform potentially large O(N) screen merge OUTSIDE global s.mu so UI Snapshot/SendTerminalInput never block!
			emitScreen := ev.Screen
			isPicker := agents.IsOrcaTUIPickerScreen(ev.Screen)
			if isPicker {
				s.mu.Lock()
				if isTermScreenValidLocked() {
					s.livePickerScreens[taskID] = emitScreen
				}
				s.mu.Unlock()
			} else {
				if !ev.ReplaceScreen {
					if prevScreen == "" {
						prevScreen = s.loadLiveScreenBase(ctx, taskID)
					}
					if prevScreen != "" && prevScreen != ev.Screen {
						emitScreen = agents.MergeOrcaScreenHistory(prevScreen, ev.Screen)
					}
					emitScreen = agents.CleanOrcaStartupPreamble(emitScreen)
				}
				s.mu.Lock()
				if isTermScreenValidLocked() {
					// If LoadTerminalHistory or another writer updated s.liveScreens while we merged unlocked, re-merge once so we never clobber it!
					if !ev.ReplaceScreen && s.liveScreenRev[taskID] != prevRev && s.liveScreens[taskID] != "" {
						newestBase := s.liveScreens[taskID]
						s.mu.Unlock()
						emitScreen = agents.CleanOrcaStartupPreamble(agents.MergeOrcaScreenHistory(newestBase, ev.Screen))
						s.mu.Lock()
					}
					if isTermScreenValidLocked() {
						delete(s.livePickerScreens, taskID)
						s.liveScreens[taskID] = emitScreen
						s.liveScreenRev[taskID]++
					}
				}
				s.mu.Unlock()
			}

			// Emit unified SSOT terminal frame across ALL agents (Orca, Claude Code, Antigravity, Codex, Cursor, DeepSeek)
			// with focused 16ms / background 800ms pacing + <300B dockOnly ticks + ~200B line-boundary delta IPC!
			// Serialize per-task delta computation, seq/lastSentScreen update, and non-blocking emit under taskScreenEmitMu
			// so concurrent 25ms fast-lane and main Orca viewport poller NEVER emit out-of-order or stale-base deltas!
			emitMu := s.taskScreenEmitMu(taskID)
			emitMu.Lock()
			s.mu.Lock()
			focused := s.isTaskFocusedLocked(taskID)
			minInterval := 800 * time.Millisecond
			if focused {
				minInterval = 16 * time.Millisecond
			}
			canDockOnly := !isPicker && !ev.PrependScroll && ev.ReplaceScreen && ev.DockOnlySafe && ev.MainHash != "" && s.lastSentMainHash[taskID] == ev.MainHash
			shouldEmitScreen := ev.PrependScroll || isPicker || now.Sub(s.lastScreenEmit[taskID]) >= minInterval
			var prevSentStr string
			var prevSentNL int
			var baseSeq uint64
			var nextSeq uint64
			if shouldEmitScreen {
				s.lastScreenEmit[taskID] = now
				if tm := s.screenFlushTimers[taskID]; tm != nil {
					tm.Stop()
					delete(s.screenFlushTimers, taskID)
				}
				delete(s.pendingScreenEmit, taskID)
				if !canDockOnly {
					prevSentStr = s.lastSentScreen[taskID]
					prevSentNL = s.lastSentLineCount[taskID]
					baseSeq = s.lastSentSeq[taskID]
					nextSeq = baseSeq + 1
				}
			} else {
				// Schedule a trailing flush timer so burst-ending tokens/prompts are NEVER silently dropped!
				s.pendingScreenEmit[taskID] = pendingTermScreenEmit{
					screen:        emitScreen,
					mainHash:      ev.MainHash,
					dockScreen:    ev.DockScreen,
					summary:       ev.Summary,
					dockOnlySafe:  ev.DockOnlySafe,
					replaceScreen: ev.ReplaceScreen,
				}
				if s.screenFlushTimers[taskID] == nil {
					wait := minInterval - now.Sub(s.lastScreenEmit[taskID])
					if wait < 4*time.Millisecond {
						wait = 4 * time.Millisecond
					}
					tidCopy := taskID
					s.screenFlushTimers[taskID] = time.AfterFunc(wait, func() {
						s.flushPendingTermScreen(tidCopy)
					})
				}
			}
			s.mu.Unlock()
			if shouldEmitScreen {
				if canDockOnly {
					s.emit("task:screen", map[string]any{
						"taskId":     taskID,
						"dockOnly":   true,
						"mainHash":   ev.MainHash,
						"dockScreen": ev.DockScreen,
						"summary":    ev.Summary,
					})
				} else {
					var keepLines int
					var tailStr string
					var nextNL int
					var useDelta bool
					if !isPicker && !ev.PrependScroll && baseSeq > 0 && prevSentStr != "" {
						keepLines, tailStr, nextNL, useDelta = computeScreenLineDelta(prevSentStr, prevSentNL, emitScreen)
					} else {
						nextNL = strings.Count(emitScreen, "\n")
					}
					s.mu.Lock()
					s.lastSentSeq[taskID] = nextSeq
					s.lastSentScreen[taskID] = emitScreen
					s.lastSentLineCount[taskID] = nextNL
					if !isPicker && !ev.PrependScroll && ev.ReplaceScreen && ev.DockOnlySafe && ev.MainHash != "" {
						s.lastSentMainHash[taskID] = ev.MainHash
					} else {
						delete(s.lastSentMainHash, taskID)
					}
					s.mu.Unlock()
					if useDelta {
						payload := map[string]any{
							"taskId":    taskID,
							"delta":     true,
							"baseSeq":   baseSeq,
							"seq":       nextSeq,
							"keepLines": keepLines,
							"tail":      tailStr,
							"summary":   ev.Summary,
						}
						if ev.MainHash != "" && ev.DockOnlySafe && !isPicker {
							payload["mainHash"] = ev.MainHash
						}
						s.emit("task:screen", payload)
					} else {
						payload := map[string]any{
							"taskId":  taskID,
							"seq":     nextSeq,
							"screen":  emitScreen,
							"summary": ev.Summary,
							"prepend": ev.PrependScroll,
						}
						if ev.MainHash != "" && ev.DockOnlySafe && !isPicker {
							payload["mainHash"] = ev.MainHash
						}
						s.emit("task:screen", payload)
					}
				}
			}
			emitMu.Unlock()
			if needMetaWrite {
				s.mu.Lock()
				alreadyTouching := s.termTouchInFlight[taskID]
				if !alreadyTouching {
					s.termTouchInFlight[taskID] = true
				}
				screenToPersist := ""
				if !agents.IsOrcaTUIPickerScreen(ev.Screen) {
					screenToPersist = s.liveScreens[taskID]
				}
				s.mu.Unlock()
				if !alreadyTouching {
					touchAt := now
					go func() {
						defer func() {
							s.mu.Lock()
							delete(s.termTouchInFlight, taskID)
							s.mu.Unlock()
						}()
						var stateUpdated bool
						tCtx, tCancel := context.WithTimeout(context.Background(), 5*time.Second)
						_, _ = s.store.UpdateTask(tCtx, taskID, func(t *domain.Task) (bool, error) {
							if t.ActiveRunID != runID || t.Status == domain.StatusDone || t.Status == domain.StatusCancelled || t.Status == domain.StatusArchived || t.Status == domain.StatusPaused {
								return false, nil
							}
							if t.Stalled {
								stateUpdated = true
							}
							if t.Phase == "正在自动重连…" || t.Phase == "启动中" || t.Phase == "正在重连桌面端实时追踪" {
								t.Phase = "实时执行中"
								stateUpdated = true
							}
							t.LastOutputAt = &touchAt
							t.Stalled = false
							return true, nil
						})
						if screenToPersist != "" {
							_ = s.store.SaveTaskScreen(tCtx, taskID, screenToPersist)
							s.tryIngestReleasePipelineMarkers(tCtx, taskID, screenToPersist)
							s.maybeUploadTaskScreenPeriodic(taskID, screenToPersist)
						}
						tCancel()
						if stateUpdated {
							s.emit("state:changed", nil)
						}
					}()
				}
			}
		}

	case agents.EventHeartbeat:
		// Refresh LastOutputAt silently so long-thinking Orca/T3 turns never trigger false Stalled flags.
		s.mu.Lock()
		_, isAborted := s.abortedRuns[runID]
		if s.activeRunID[taskID] != runID || isAborted {
			s.mu.Unlock()
			return
		}
		lastTouch := s.lastStepTouch[taskID]
		needWrite := lastTouch.IsZero() || now.Sub(lastTouch) >= 15*time.Second
		if needWrite {
			s.lastStepTouch[taskID] = now
		}
		s.mu.Unlock()
		if needWrite {
			var clearedStalled bool
			_, _ = s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
				if t.ActiveRunID != runID || t.Status != domain.StatusRunning {
					return false, nil
				}
				if t.Stalled {
					clearedStalled = true
				}
				t.LastOutputAt = &now
				t.Stalled = false
				return true, nil
			})
			if clearedStalled {
				s.emit("state:changed", nil)
			}
			s.maybePublishTaskRunHeartbeat(ctx, taskID, runID)
		}

	case agents.EventCheckpointCleared:
		// Bidirectional sync: user answered/approved directly inside Orca or T3 Code Desktop!
		var resumed bool
		resumedTask, _ := s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
			if t.ActiveRunID != runID || t.Status != domain.StatusNeedsMe {
				return false, nil
			}
			t.Status = domain.StatusRunning
			t.Phase = "桌面端已确认，继续执行"
			t.NeedsMeSince = nil
			t.StartedAt = &now
			t.LastOutputAt = &now
			t.Stalled = false
			resumed = true
			return true, nil
		})
		if resumed {
			if resumedTask != nil {
				s.publishTaskRunProjection(ctx, *resumedTask, "", "")
			}
			s.mu.Lock()
			delete(s.lastCheckpointNotify, taskID)
			s.mu.Unlock()
			_ = s.store.ResolveAllCheckpoints(ctx, taskID, "已在桌面端处理")
			_, _ = s.store.AppendStep(ctx, domain.StepEvent{
				TaskID: taskID, RunID: runID, Kind: "SYSTEM", Title: "检测到已在桌面端完成确认/回复，自动恢复执行追踪。",
			})
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
		}

	case agents.EventCheckpoint:
		if ev.Checkpoint != nil {
			var title, stationName string
			var transitioned, alreadyWaitingSameID bool
			cpToSave := *ev.Checkpoint
			cpMulti := "0"
			if cpToSave.MultiSelect {
				cpMulti = "1"
			}
			cpSig := cpToSave.Kind + "|" + cpToSave.Title + "|" + cpToSave.Prompt + "|" + cpToSave.Context + "|" + cpToSave.Command + "|" + cpMulti + "|" + strings.Join(cpToSave.Options, "\x1f")
			if existingCP, _ := s.store.ActiveCheckpoint(ctx, taskID); existingCP != nil {
				exMulti := "0"
				if existingCP.MultiSelect {
					exMulti = "1"
				}
				existingSig := existingCP.Kind + "|" + existingCP.Title + "|" + existingCP.Prompt + "|" + existingCP.Context + "|" + existingCP.Command + "|" + exMulti + "|" + strings.Join(existingCP.Options, "\x1f")
				if existingCP.ID == cpToSave.ID || existingCP.RunID != runID || existingSig == cpSig {
					// Reuse existing unresolved checkpoint row across restart/reattach so FIFO never accumulates duplicates!
					cpToSave.ID = existingCP.ID
				}
				// Only suppress notifications & modal popup when the checkpoint content itself is unchanged!
				if existingSig == cpSig {
					alreadyWaitingSameID = true
				}
			}
			s.mu.Lock()
			prevNotify := s.lastCheckpointNotify[taskID]
			recentDupNotify := !alreadyWaitingSameID && prevNotify.sig == cpSig && !prevNotify.at.IsZero() && time.Since(prevNotify.at) < 60*time.Second
			s.mu.Unlock()
			cpTask, _ := s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
				if t.ActiveRunID != runID || t.Status == domain.StatusDone || t.Status == domain.StatusCancelled || t.Status == domain.StatusArchived || t.Status == domain.StatusPaused || t.Status == domain.StatusQueued {
					return false, nil
				}
				freezeElapsed(t, now)
				t.Status = domain.StatusNeedsMe
				t.Phase = "待我处理"
				if t.NeedsMeSince == nil {
					t.NeedsMeSince = &now
				}
				t.LastOutputAt = &now
				title = t.Title
				stationName = t.StationName
				transitioned = true
				return true, nil
			})
			if transitioned {
				_ = s.store.SaveCheckpoint(ctx, cpToSave)
				if cpTask != nil {
					s.publishTaskRunProjection(ctx, *cpTask, cpToSave.ID, cpToSave.Prompt)
					s.maybeUploadWorkspaceDeltaAsync(*cpTask)
					s.uploadTaskScreenAndStepsAsync(taskID)
				}
				isAutoTask := isAutomationTaskID(taskID)
				if !alreadyWaitingSameID {
					s.refreshTrayBadge(ctx)
					if !recentDupNotify && !isAutoTask {
						s.mu.Lock()
						s.lastCheckpointNotify[taskID] = checkpointNotifyRecord{sig: cpSig, at: time.Now()}
						s.mu.Unlock()
						s.notifyWithSound(ctx, fmt.Sprintf("星舵 · %s 需要你拍板", stationName), fmt.Sprintf("「%s」%s", title, cpToSave.Prompt), "attention")
					}
				}
				s.emit("state:changed", nil)
				if !alreadyWaitingSameID && !recentDupNotify && !isAutoTask {
					s.emit("checkpoint:created", domain.CheckpointCreatedPayload{
						TaskID:       taskID,
						CheckpointID: cpToSave.ID,
					})
					s.emit("checkpoint:new", map[string]any{
						"taskId":       taskID,
						"checkpointId": cpToSave.ID,
						"title":        title,
						"station":      stationName,
						"highRisk":     cpToSave.HighRisk,
						"kind":         cpToSave.Kind,
						"message":      cpToSave.Prompt,
					})
				}
			}
		}

	case agents.EventPaused:
		s.mu.Lock()
		finalScreen := s.liveScreens[taskID]
		pausedRM, wasPausedReattach := s.reattachRuns[runID]
		s.mu.Unlock()
		var transitioned bool
		phase := strings.TrimSpace(ev.Phase)
		if phase == "" {
			phase = "已暂停"
		}
		pausedTask, _ := s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
			// Allow both StatusRunning and StatusNeedsMe (keeping any unresolved checkpoint in task_checkpoints!)
			if t.ActiveRunID != runID || t.Status == domain.StatusDone || t.Status == domain.StatusCancelled || t.Status == domain.StatusArchived || t.Status == domain.StatusQueued {
				return false, nil
			}
			freezeElapsed(t, now)
			t.Status = domain.StatusPaused
			t.Phase = phase
			t.Stalled = false
			if finalScreen != "" {
				t.LiveScreen = finalScreen
			}
			transitioned = true
			return true, nil
		})
		s.mu.Lock()
		if s.activeRunID[taskID] == runID {
			delete(s.sessions, taskID)
			delete(s.activeRunID, taskID)
			delete(s.lastStepTouch, taskID)
			s.resetSentScreenLocked(taskID)
			delete(s.livePickerScreens, taskID)
			if !s.termBurstActive[taskID] {
				delete(s.liveScreens, taskID)
			}
		}
		delete(s.reattachRuns, runID)
		hasParkedPTY := s.livePTYs[taskID] != nil
		s.mu.Unlock()
		if wasPausedReattach && !pausedRM.hadNewOutput &&
			(pausedRM.fromPaused || phase == "已停止本轮，可继续" || phase == "外部会话已中断，可继续") {
			s.armZeroOutputReattachBackoff(taskID)
		}
		s.releaseTaskLease(ctx, taskID)
		if hasParkedPTY {
			go s.evictExcessParkedPTYs(context.Background())
		}
		if transitioned {
			if pausedTask != nil {
				s.publishTaskRunProjection(ctx, *pausedTask, "", "")
				s.maybeUploadWorkspaceDeltaAsync(*pausedTask)
				s.uploadTaskScreenAndStepsAsync(taskID)
			}
			if msg := strings.TrimSpace(ev.Summary); msg != "" {
				_, _ = s.store.AppendStep(ctx, domain.StepEvent{
					TaskID: taskID, RunID: runID, Kind: "SYSTEM", Title: msg,
				})
			}
			s.PromoteQueue(ctx)
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
		}

	case agents.EventCompleted:
		s.mu.Lock()
		finalScreen := s.liveScreens[taskID]
		rm := s.reattachRuns[runID]
		s.mu.Unlock()
		var title, stationName string
		var transitioned, needGitFiles, autoHandedOff, verifyHandoffAfterTurn bool
		var taskForGit domain.Task
		completedTask, _ := s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
			// NEVER overwrite done/cancelled/archived/paused/queued or active needs_me checkpoint! (§4.5 / D3)
			if t.ActiveRunID != runID || t.Status == domain.StatusDone || t.Status == domain.StatusCancelled || t.Status == domain.StatusArchived || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusPaused || t.Status == domain.StatusQueued {
				return false, nil
			}
			freezeElapsed(t, now)
			// Never clobber a real persisted Summary with generic boilerplate fallback text!
			if strings.TrimSpace(ev.Summary) != "" && (!isGenericCompletionSummary(ev.Summary) || strings.TrimSpace(t.Summary) == "") {
				t.Summary = ev.Summary
			}
			t.VerifyResult = ev.VerifyResult
			t.Caveats = ev.Caveats
			if finalScreen != "" {
				t.LiveScreen = finalScreen
			}
			if len(ev.Files) > 0 {
				t.Files = ev.Files
			} else if (t.IsCodeTask || t.Source == domain.SourceYunxiao) && (t.WorkspacePath != "" || t.RepoPath != "") {
				needGitFiles = true
				taskForGit = *t
			}
			if t.BranchName != "" {
				t.ArtifactRef = fmt.Sprintf("%s (%s)", t.WorkspacePath, t.BranchName)
			} else {
				t.ArtifactRef = t.WorkspacePath
			}
			sumForNote := t.Summary
			if sumForNote == "" {
				sumForNote = ev.Summary
			}
			t.WritebackDraft = buildAutoWritebackDraft(t.Source, len(t.Subtasks) > 0, now, sumForNote)
			if applyAutoHandoffOnTurnDoneLocked(t) {
				autoHandedOff = true
			} else {
				t.Status = domain.StatusReview
				t.Phase = "待验收"
				if t.Source == domain.SourceYunxiao && strings.TrimSpace(t.ExternalID) != "" && looksLikeAgentReassignedTask(sumForNote, finalScreen) {
					verifyHandoffAfterTurn = true
				}
			}
			title = t.Title
			stationName = t.StationName
			transitioned = true
			return true, nil
		})
		// Always persist the final screen snapshot to task_screens on turn completion so throttled
		// EventTermScreen ticks never leave multi-turn follow-up replies missing from persisted terminal views!
		if transitioned {
			if finalScreen != "" {
				_ = s.store.SaveTaskScreen(ctx, taskID, finalScreen)
			}
			_ = s.store.IndexTaskScreenFTS(ctx, taskID)
		}
		// Always clean up watcher state for this exited runID even if transitioned==false (prevents zombie dead watcher leak!)
		s.mu.Lock()
		if s.activeRunID[taskID] == runID {
			delete(s.sessions, taskID)
			delete(s.activeRunID, taskID)
			delete(s.lastStepTouch, taskID)
			s.resetSentScreenLocked(taskID)
			delete(s.livePickerScreens, taskID)
			if !s.termBurstActive[taskID] {
				delete(s.liveScreens, taskID)
			}
		}
		delete(s.reattachRuns, runID)
		hasParkedPTY := s.livePTYs[taskID] != nil
		s.mu.Unlock()
		s.releaseTaskLease(ctx, taskID)
		if hasParkedPTY {
			go s.evictExcessParkedPTYs(context.Background())
		}
		if transitioned {
			if completedTask != nil {
				s.publishTaskRunProjection(ctx, *completedTask, "", "")
				if completedTask.Status == domain.StatusReview {
					s.maybeUploadWorkspaceDeltaAsync(*completedTask)
				}
				s.uploadTaskScreenAndStepsAsync(taskID)
			}
			_ = s.store.ResolveAllCheckpoints(ctx, taskID, "本轮执行已完成")
			// Collect git diff/status OUTSIDE SQLite's write lock with a bounded timeout.
			if needGitFiles {
				gCtx, gCancel := context.WithTimeout(ctx, 10*time.Second)
				gitFiles := s.CollectTaskGitChanges(gCtx, &taskForGit)
				gCancel()
				if len(gitFiles) > 0 {
					_, _ = s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
						if t.ActiveRunID != runID {
							return false, nil
						}
						t.Files = gitFiles
						return true, nil
					})
				}
			}
			s.PromoteQueue(ctx)
			zeroOutputBounce := (rm.fromReview || rm.fromPaused) && !rm.hadNewOutput &&
				(strings.TrimSpace(ev.Summary) == strings.TrimSpace(rm.prevSummary) || isGenericCompletionSummary(ev.Summary))
			// Auto-drain the next user-queued follow-up message FIFO without flashing the task into StatusReview!
			s.mu.Lock()
			drainSuppressed := time.Now().Before(s.suppressAutoDrainUntil[taskID])
			if drainSuppressed {
				delete(s.suppressAutoDrainUntil, taskID)
			}
			delete(s.queueDrainFailCount, taskID)
			delete(s.queueDrainRetryAfter, taskID)
			s.mu.Unlock()
			if curMeta, mErr := s.store.GetTaskMeta(ctx, taskID); mErr == nil && curMeta != nil && curMeta.StationID == domain.StationOrca {
				agents.ClearOrcaRecentPromptSend(curMeta.SessionID)
			}
			drainedQueued := false
			if !drainSuppressed {
				drainedQueued = s.tryTriggerAutoDrainQueued(ctx, taskID, false)
			}
			if verifyHandoffAfterTurn && !autoHandedOff && !drainedQueued {
				go s.verifyYunxiaoHandoffAfterTurn(taskID)
			}
			if drainedQueued {
				s.clearReattachBackoff(taskID)
				s.refreshTrayBadge(ctx)
				s.emit("state:changed", nil)
			} else {
				isAutoTask := strings.HasPrefix(taskID, "auto_tsk_")
				if zeroOutputBounce {
					s.armZeroOutputReattachBackoff(taskID)
				} else {
					s.clearReattachBackoff(taskID)
					if !isAutoTask {
						s.notifyWithSound(ctx, fmt.Sprintf("星舵 · %s 已提交待验收", stationName), title, "completed")
					}
				}
				s.tryIngestReleasePipelineMarkers(ctx, taskID, ev.Summary+"\n"+finalScreen)
				s.reconcileReleasePipelineOnTaskIdle(ctx, taskID)
				s.refreshTrayBadge(ctx)
				s.emit("state:changed", nil)
				if !zeroOutputBounce {
					if !isAutoTask {
						s.emit("task:done", map[string]any{
							"taskId":  taskID,
							"title":   title,
							"station": stationName,
							"message": strings.TrimSpace(ev.Summary),
						})
					}
					s.onTaskTerminalForAutomation(ctx, taskID, "completed", ev.Summary, "")
					go s.TriggerDependentTasks(context.Background(), taskID)
					if finTask, gErr := s.store.GetTaskMeta(ctx, taskID); gErr == nil && finTask != nil && finTask.AutoCrossReview && finTask.IsCodeTask {
						go func(tid string) {
							rCtx, rCancel := context.WithTimeout(context.Background(), 45*time.Second)
							defer rCancel()
							_, _, _ = s.RunCrossReview(rCtx, tid, true)
						}(taskID)
					}
				}
			}
		}

	case agents.EventFailed:
		s.mu.Lock()
		finalScreen := s.liveScreens[taskID]
		s.mu.Unlock()
		var title, stationName string
		var transitioned bool
		failedTask, _ := s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
			if t.ActiveRunID != runID || t.Status == domain.StatusDone || t.Status == domain.StatusCancelled || t.Status == domain.StatusArchived || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusPaused || t.Status == domain.StatusQueued {
				return false, nil
			}
			freezeElapsed(t, now)
			recordTerminalTransition(t, domain.StatusFailed, now)
			t.Phase = "执行失败"
			t.LastError = ev.Error
			if finalScreen != "" {
				t.LiveScreen = finalScreen
			}
			reconcileReleasePipelineOnTaskIdleLocked(t, now)
			title = t.Title
			stationName = t.StationName
			transitioned = true
			return true, nil
		})
		// Always clean up watcher state for this exited runID even if transitioned==false (prevents zombie dead watcher leak!)
		s.mu.Lock()
		if s.activeRunID[taskID] == runID {
			delete(s.sessions, taskID)
			delete(s.activeRunID, taskID)
			delete(s.lastStepTouch, taskID)
			s.resetSentScreenLocked(taskID)
			delete(s.livePickerScreens, taskID)
			if !s.termBurstActive[taskID] {
				delete(s.liveScreens, taskID)
			}
		}
		delete(s.reattachRuns, runID)
		s.mu.Unlock()
		s.releaseTaskLease(ctx, taskID)
		s.closeManagedPTY(ctx, taskID)
		if transitioned {
			_ = s.store.IndexTaskScreenFTS(ctx, taskID)
			if failedTask != nil {
				s.publishTaskRunProjection(ctx, *failedTask, "", "")
				s.uploadTaskScreenAndStepsAsync(taskID)
			}
			_ = s.store.ResolveAllCheckpoints(ctx, taskID, "执行异常退出")
			_, _ = s.store.AppendStep(ctx, domain.StepEvent{
				TaskID: taskID, RunID: runID, Kind: "SYSTEM", Title: "异常退出：" + ev.Error,
			})
			s.PromoteQueue(ctx)
			isAutoTask := isAutomationTaskID(taskID)
			if !isAutoTask {
				s.notifyWithSound(ctx, "星舵 · 任务异常中断", fmt.Sprintf("「%s」%s", title, ev.Error), "attention")
			}
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
			if !isAutoTask {
				s.emit("task:failed", map[string]any{
					"taskId":  taskID,
					"title":   title,
					"station": stationName,
					"message": strings.TrimSpace(ev.Error),
				})
			}
			s.onTaskTerminalForAutomation(ctx, taskID, "failed", "", ev.Error)
		}
	}
}

// ReplyCheckpoint resolves the active checkpoint and resumes execution (or re-queues if paused) (§4.5 / D2).
func (s *Scheduler) ReplyCheckpoint(ctx context.Context, taskID, answer string) error {
	return s.replyCheckpointInternal(ctx, taskID, nil, answer, answer)
}

func (s *Scheduler) replyCheckpointInternal(ctx context.Context, taskID string, selectedOptions []string, extraText, answer string) error {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return errors.New("任务不存在")
	}
	if t.Status != domain.StatusNeedsMe && t.Status != domain.StatusPaused {
		return fmt.Errorf("任务当前状态（%s）无需处理卡点", t.Status)
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return errors.New("回复内容不能为空")
	}
	s.mu.Lock()
	h := s.sessions[taskID]
	s.mu.Unlock()

	sid := t.SessionID
	if sid == "" && h != nil {
		sid = h.SessionID()
	}
	// Validate station/session reply support BEFORE mutating checkpoint or appending USER step!
	if t.StationID == domain.StationOrca && strings.HasPrefix(sid, "orca_session_id:") {
		return errors.New("该 Orca Chat 会话暂不支持命令行直接回复，请直接在 Orca 中回复，星舵会自动同步")
	}

	now := time.Now().UTC()
	if t.ActiveCheckpoint != nil {
		cp := *t.ActiveCheckpoint
		cp.ResolvedAt = &now
		cp.Resolution = answer
		_ = s.store.SaveCheckpoint(ctx, cp)
	}
	s.mu.Lock()
	delete(s.lastCheckpointNotify, taskID)
	delete(s.pendingReattachMeta, taskID)
	s.mu.Unlock()
	s.clearReattachBackoff(taskID)
	_, _ = s.store.AppendStep(ctx, domain.StepEvent{
		TaskID: t.ID, RunID: t.ActiveRunID, Kind: "USER", Title: answer,
	})

	// Check FIFO queue: if another unresolved checkpoint remains for this task, buffer this answer and surface next checkpoint (§4.5)!
	if nextCP, _ := s.store.ActiveCheckpoint(ctx, taskID); nextCP != nil {
		s.mu.Lock()
		s.pendingResumePrompt[taskID] = mergeNotes(s.pendingResumePrompt[taskID], answer)
		s.mu.Unlock()
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusNeedsMe && cur.Status != domain.StatusPaused {
				return false, nil
			}
			if cur.NeedsMeSince != nil {
				if waitSec := int(now.Sub(*cur.NeedsMeSince).Seconds()); waitSec > 0 && waitSec < 86400 {
					cur.CheckpointWaitSec += waitSec
				}
			}
			cur.Status = domain.StatusNeedsMe
			cur.Phase = "待我处理（下一项）"
			cur.NeedsMeSince = &now
			cur.ExtraNotes = mergeNotes(cur.ExtraNotes, "人工回复："+answer)
			return true, nil
		})
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		return nil
	}

	// Prepend any buffered answers from earlier checkpoints in the same multi-checkpoint batch.
	// Keep pendingSubtaskPrompt separate from checkpoint permission/TUI reply parsing!
	s.mu.Lock()
	buffered := s.pendingResumePrompt[taskID]
	delete(s.pendingResumePrompt, taskID)
	deferredSubNotice := s.pendingSubtaskPrompt[taskID]
	delete(s.pendingSubtaskPrompt, taskID)
	s.mu.Unlock()
	deliverAnswer := mergeNotes(buffered, answer)

	// Paused task OR missing live session handle -> re-queue through PromoteQueue so MaxConcurrency is strictly respected!
	if t.Status == domain.StatusPaused || h == nil {
		if h == nil && (!t.Detachable || sid == "") {
			_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
				if cur.Status != domain.StatusNeedsMe && cur.Status != domain.StatusPaused {
					return false, nil
				}
				freezeElapsed(cur, now)
				recordTerminalTransition(cur, domain.StatusFailed, now)
				cur.Phase = "会话已断开"
				cur.LastError = "原智能体会话句柄已失效且不可续接，请重新派发"
				cur.NeedsMeSince = nil
				cur.ExtraNotes = mergeNotes(cur.ExtraNotes, "人工回复："+deliverAnswer)
				return true, nil
			})
			s.PromoteQueue(ctx)
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
			return errors.New("原会话已断开且不支持续接，已转为失败并释放槽位，可直接重新派发")
		}
		s.promoteMu.Lock()
		nextOrd := s.nextQueueOrder(ctx)
		resumePrompt := mergeNotes(deliverAnswer, deferredSubNotice)
		s.mu.Lock()
		prevPending, hadPrev := s.pendingResumePrompt[taskID]
		s.pendingResumePrompt[taskID] = mergeNotes(prevPending, resumePrompt)
		s.mu.Unlock()

		var queuedOK bool
		_, uErr := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusPaused && cur.Status != domain.StatusNeedsMe {
				return false, nil
			}
			cur.Status = domain.StatusQueued
			cur.ActiveRunID = ""
			cur.Phase = "排队恢复中"
			cur.NeedsMeSince = nil
			cur.QueueOrder = nextOrd
			cur.ExtraNotes = mergeNotes(cur.ExtraNotes, "人工回复："+deliverAnswer)
			queuedOK = true
			return true, nil
		})
		if uErr != nil || !queuedOK {
			queuedOK = false
			s.mu.Lock()
			if !hadPrev {
				delete(s.pendingResumePrompt, taskID)
			} else {
				s.pendingResumePrompt[taskID] = prevPending
			}
			s.mu.Unlock()
		}
		s.promoteMu.Unlock()
		if queuedOK {
			s.PromoteQueue(ctx)
		}
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		return nil
	}

	// Transition StatusNeedsMe -> StatusRunning BEFORE h.SendInput so fast EventCompleted/EventFailed
	// emitted immediately by SendInput/watchers are never dropped as stale NeedsMe events!
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusNeedsMe {
			return false, nil
		}
		cur.Status = domain.StatusRunning
		cur.Phase = "继续执行"
		cur.NeedsMeSince = nil
		cur.StartedAt = &now
		cur.LastOutputAt = &now
		return true, nil
	})
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)

	var sendErr error
	if sh, ok := h.(agents.StructuredCheckpointHandle); ok {
		sendErr = sh.ReplyCheckpointOptions(ctx, selectedOptions, extraText, deliverAnswer)
	} else {
		sendErr = h.SendInput(ctx, deliverAnswer)
	}
	if sendErr != nil {
		// Detach old watcher cleanly before re-queuing so zero duplicate watcher survives!
		s.mu.Lock()
		if rid := s.activeRunID[taskID]; rid != "" {
			s.abortedRuns[rid] = now
			delete(s.reattachRuns, rid)
		}
		delete(s.sessions, taskID)
		delete(s.activeRunID, taskID)
		delete(s.lastStepTouch, taskID)
		s.mu.Unlock()
		_ = h.Detach()
		if t.Detachable && sid != "" {
			s.promoteMu.Lock()
			nextOrd := s.nextQueueOrder(ctx)
			resumePrompt := mergeNotes(deliverAnswer, deferredSubNotice)
			s.mu.Lock()
			prevPending, hadPrev := s.pendingResumePrompt[taskID]
			s.pendingResumePrompt[taskID] = mergeNotes(prevPending, resumePrompt)
			s.mu.Unlock()

			var queuedOK bool
			_, uErr := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
				if cur.Status != domain.StatusNeedsMe && cur.Status != domain.StatusPaused && cur.Status != domain.StatusRunning {
					return false, nil
				}
				cur.Status = domain.StatusQueued
				cur.ActiveRunID = ""
				cur.Phase = "重连续接中"
				cur.NeedsMeSince = nil
				cur.QueueOrder = nextOrd
				cur.ExtraNotes = mergeNotes(cur.ExtraNotes, "人工回复："+deliverAnswer)
				queuedOK = true
				return true, nil
			})
			if uErr != nil || !queuedOK {
				queuedOK = false
				s.mu.Lock()
				if !hadPrev {
					delete(s.pendingResumePrompt, taskID)
				} else {
					s.pendingResumePrompt[taskID] = prevPending
				}
				s.mu.Unlock()
			}
			s.promoteMu.Unlock()
			if queuedOK {
				s.PromoteQueue(ctx)
			}
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
			return nil
		}
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusNeedsMe && cur.Status != domain.StatusPaused && cur.Status != domain.StatusRunning {
				return false, nil
			}
			freezeElapsed(cur, now)
			recordTerminalTransition(cur, domain.StatusFailed, now)
			cur.Phase = "恢复发送失败"
			cur.LastError = sendErr.Error()
			cur.NeedsMeSince = nil
			return true, nil
		})
		s.PromoteQueue(ctx)
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		return sendErr
	}

	// Flush any deferred dynamic subtask notice AFTER checkpoint approval/reply succeeds so permission parsers never see it.
	if strings.TrimSpace(deferredSubNotice) != "" {
		if subErr := h.SendInput(ctx, deferredSubNotice); subErr != nil {
			s.mu.Lock()
			s.pendingSubtaskPrompt[taskID] = mergeNotes(s.pendingSubtaskPrompt[taskID], deferredSubNotice)
			s.mu.Unlock()
		}
	}

	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return nil
}

// SendSteer sends live user guidance into a running, needs_me, or paused session (re-queuing recovered detachable sessions via PromoteQueue), or saves it as extra notes otherwise (§4.6).
func (s *Scheduler) SendSteer(ctx context.Context, taskID, text string) error {
	return s.SendSteerWithOpts(ctx, taskID, text, false)
}

// SendSteerWithOpts extends SendSteer with immediate preemption/steering when the runner supports ImmediateInputHandle.
func (s *Scheduler) SendSteerWithOpts(ctx context.Context, taskID, text string, immediate bool) error {
	t, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || t == nil {
		return errors.New("任务不存在")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	s.resetAutoReopenBackoff(taskID)
	s.clearReattachBackoff(taskID)
	s.clearAutoDrainGuard(taskID)
	s.mu.Lock()
	h := s.sessions[taskID]
	s.mu.Unlock()
	sid := t.SessionID
	if sid == "" && h != nil {
		sid = h.SessionID()
	}
	if (t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusPaused) &&
		t.StationID == domain.StationOrca && strings.HasPrefix(sid, "orca_session_id:") {
		return errors.New("该 Orca Chat 会话暂不支持实时追问，请直接在 Orca 中继续对话，回复会自动同步")
	}
	if t.StationID == domain.StationID("external") {
		return errors.New("该外部客户端会话暂不支持从星舵反向发送消息，请直接在原客户端继续对话")
	}
	if (t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe) && h == nil && strings.TrimSpace(t.ExternalTranscriptPath) != "" {
		return errors.New("外部终端会话仍在运行中；若需从星舵接管续聊，请待本轮空闲进入「待验收」后再发送，或直接在原终端输入")
	}
	if (t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe) && h == nil && (!t.Detachable || sid == "") {
		return errors.New("当前任务会话已不可续接，请重新派发")
	}

	now := time.Now().UTC()
	userStep := domain.StepEvent{
		TaskID:    t.ID,
		RunID:     t.ActiveRunID,
		Timestamp: now.Local().Format("15:04:05"),
		Kind:      "USER",
		Title:     text,
		CreatedAt: now,
	}
	if sid, aErr := s.store.AppendStep(ctx, userStep); aErr == nil && sid > 0 {
		userStep.ID = sid
	}
	s.emit("task:step", &userStep)
	if t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe {
		if h != nil {
			wasNeedsMe := t.Status == domain.StatusNeedsMe
			if wasNeedsMe {
				// Transition StatusNeedsMe -> StatusRunning BEFORE h.SendInput so fast terminal events are never dropped!
				s.mu.Lock()
				delete(s.lastCheckpointNotify, taskID)
				s.mu.Unlock()
				_ = s.store.ResolveAllCheckpoints(ctx, taskID, "已通过补充指令回复")
				_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
					if cur.Status != domain.StatusNeedsMe {
						return false, nil
					}
					cur.Status = domain.StatusRunning
					cur.Phase = "继续执行"
					cur.NeedsMeSince = nil
					cur.StartedAt = &now
					cur.LastOutputAt = &now
					return true, nil
				})
				s.refreshTrayBadge(ctx)
				s.emit("state:changed", nil)
			}
			var sendErr error
			if immediate {
				if imh, okImm := h.(agents.ImmediateInputHandle); okImm {
					sendErr = imh.SendInputImmediate(ctx, text)
				} else {
					sendErr = h.SendInput(ctx, text)
				}
			} else {
				sendErr = h.SendInput(ctx, text)
			}
			if sendErr != nil {
				if t.Detachable && sid != "" {
					// Cleanly retire old session watcher before re-queuing to prevent duplicate watchers!
					s.mu.Lock()
					if rid := s.activeRunID[taskID]; rid != "" {
						s.abortedRuns[rid] = now
						delete(s.reattachRuns, rid)
					}
					delete(s.sessions, taskID)
					delete(s.activeRunID, taskID)
					delete(s.lastStepTouch, taskID)
					s.mu.Unlock()
					_ = h.Detach()
					s.promoteMu.Lock()
					nextOrd := s.nextQueueOrder(ctx)
					s.mu.Lock()
					prevPending, hadPrev := s.pendingResumePrompt[taskID]
					s.pendingResumePrompt[taskID] = mergeNotes(prevPending, text)
					s.mu.Unlock()

					var queuedOK bool
					_, uErr := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
						if cur.Status != domain.StatusRunning && cur.Status != domain.StatusNeedsMe && cur.Status != domain.StatusPaused && cur.Status != domain.StatusReview {
							return false, nil
						}
						cur.ExtraNotes = mergeNotes(cur.ExtraNotes, text)
						cur.Status = domain.StatusQueued
						cur.ActiveRunID = ""
						cur.Phase = "排队续接中"
						cur.NeedsMeSince = nil
						cur.QueueOrder = nextOrd
						queuedOK = true
						return true, nil
					})
					if uErr != nil || !queuedOK {
						queuedOK = false
						s.mu.Lock()
						if !hadPrev {
							delete(s.pendingResumePrompt, taskID)
						} else {
							s.pendingResumePrompt[taskID] = prevPending
						}
						s.mu.Unlock()
					} else {
						s.mu.Lock()
						delete(s.pendingReattachMeta, taskID)
						s.mu.Unlock()
					}
					s.promoteMu.Unlock()
					if queuedOK {
						s.PromoteQueue(ctx)
					}
				} else {
					if wasNeedsMe {
						s.mu.Lock()
						if rid := s.activeRunID[taskID]; rid != "" {
							s.abortedRuns[rid] = now
							delete(s.reattachRuns, rid)
						}
						delete(s.sessions, taskID)
						delete(s.activeRunID, taskID)
						delete(s.lastStepTouch, taskID)
						s.mu.Unlock()
						_ = h.Abort()
						_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
							if cur.Status != domain.StatusRunning {
								return false, nil
							}
							freezeElapsed(cur, now)
							recordTerminalTransition(cur, domain.StatusFailed, now)
							cur.Phase = "发送指令失败"
							cur.LastError = sendErr.Error()
							return true, nil
						})
						s.PromoteQueue(ctx)
					}
					s.refreshTrayBadge(ctx)
					s.emit("state:changed", nil)
					return sendErr
				}
			} else if wasNeedsMe {
				s.mu.Lock()
				deferredSubNotice := s.pendingSubtaskPrompt[taskID]
				delete(s.pendingSubtaskPrompt, taskID)
				s.mu.Unlock()
				if strings.TrimSpace(deferredSubNotice) != "" {
					if subErr := h.SendInput(ctx, deferredSubNotice); subErr != nil {
						s.mu.Lock()
						s.pendingSubtaskPrompt[taskID] = mergeNotes(s.pendingSubtaskPrompt[taskID], deferredSubNotice)
						s.mu.Unlock()
					}
				}
				s.refreshTrayBadge(ctx)
			}
		} else if t.Detachable && sid != "" {
			s.promoteMu.Lock()
			nextOrd := s.nextQueueOrder(ctx)
			s.mu.Lock()
			prevPending, hadPrev := s.pendingResumePrompt[taskID]
			s.pendingResumePrompt[taskID] = mergeNotes(prevPending, text)
			s.mu.Unlock()

			var queuedOK bool
			_, uErr := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
				if cur.Status != domain.StatusRunning && cur.Status != domain.StatusNeedsMe && cur.Status != domain.StatusPaused && cur.Status != domain.StatusReview {
					return false, nil
				}
				cur.ExtraNotes = mergeNotes(cur.ExtraNotes, text)
				cur.Status = domain.StatusQueued
				cur.ActiveRunID = ""
				cur.Phase = "排队续接中"
				cur.NeedsMeSince = nil
				cur.QueueOrder = nextOrd
				queuedOK = true
				return true, nil
			})
			if uErr != nil || !queuedOK {
				queuedOK = false
				s.mu.Lock()
				if !hadPrev {
					delete(s.pendingResumePrompt, taskID)
				} else {
					s.pendingResumePrompt[taskID] = prevPending
				}
				s.mu.Unlock()
			} else {
				s.mu.Lock()
				delete(s.pendingReattachMeta, taskID)
				s.mu.Unlock()
			}
			s.promoteMu.Unlock()
			if queuedOK {
				s.PromoteQueue(ctx)
			}
		} else {
			return errors.New("当前任务暂无活跃会话句柄，无法实时发送指令")
		}
	} else if (t.Status == domain.StatusPaused || t.Status == domain.StatusReview || t.Status == domain.StatusShelved) &&
		t.StationID != "" && t.StationID != domain.StationID("external") &&
		!(t.StationID == domain.StationOrca && strings.HasPrefix(sid, "orca_session_id:")) &&
		((t.Detachable && hasResumableHandle(t, sid)) || s.hasLiveManagedPTY(taskID) || t.Status == domain.StatusReview || t.Status == domain.StatusPaused) {
		// Seamlessly resume restart-recovered, paused, shelved, or completed review sessions (including tasks handed off
		// from another host that don't yet have a local terminal handle) through PromoteQueue (§4.8 / G1).
		hasHandle := hasResumableHandle(t, sid) || s.hasLiveManagedPTY(taskID)
		s.promoteMu.Lock()
		nextOrd := s.nextQueueOrder(ctx)
		s.mu.Lock()
		prevPending, hadPrev := s.pendingResumePrompt[taskID]
		s.pendingResumePrompt[taskID] = mergeNotes(prevPending, text)
		s.mu.Unlock()

		var queuedOK bool
		_, uErr := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusPaused && cur.Status != domain.StatusReview && cur.Status != domain.StatusShelved {
				return false, nil
			}
			if !hasHandle && strings.TrimSpace(cur.HandoffContext) == "" {
				var hcParts []string
				if sum := strings.TrimSpace(cur.Summary); sum != "" {
					hcParts = append(hcParts, sum)
				}
				if lp := strings.TrimSpace(cur.LatestProgress); lp != "" && lp != strings.TrimSpace(cur.Summary) {
					hcParts = append(hcParts, lp)
				}
				if len(hcParts) > 0 {
					cur.HandoffContext = strings.Join(hcParts, "\n")
				}
			}
			cur.ExtraNotes = mergeNotes(cur.ExtraNotes, text)
			cur.Status = domain.StatusQueued
			cur.ShelvedFrom = ""
			cur.ShelvedAt = nil
			cur.ShelvedUntil = nil
			cur.ActiveRunID = ""
			cur.NeedsMeSince = nil
			if hasHandle {
				cur.Phase = "排队续接中"
			} else {
				cur.Phase = "本机续跑启动中"
			}
			cur.LastError = ""
			cur.Stalled = false
			cur.QueueOrder = nextOrd
			queuedOK = true
			return true, nil
		})
		if uErr != nil || !queuedOK {
			queuedOK = false
			s.mu.Lock()
			if !hadPrev {
				delete(s.pendingResumePrompt, taskID)
			} else {
				s.pendingResumePrompt[taskID] = prevPending
			}
			s.mu.Unlock()
		} else {
			if t.StationID == domain.StationCodex && runtime.GOOS == "windows" && strings.TrimSpace(sid) != "" {
				// Windows ConPTY crossterm/PasteBurst drops CJK stdin bursts on parked Codex TUIs;
				// retire the parked PTY so PromoteQueue resumes reliably via `codex resume <sid> --no-alt-screen ... <PROMPT>`.
				s.closeManagedPTY(ctx, taskID)
			}
			s.mu.Lock()
			delete(s.lastCheckpointNotify, taskID)
			delete(s.pendingReattachMeta, taskID)
			s.mu.Unlock()
			_ = s.store.ResolveAllCheckpoints(ctx, taskID, "已提交新指令并续接")
		}
		s.promoteMu.Unlock()
		if queuedOK {
			s.PromoteQueue(ctx)
		}
	} else {
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			cur.ExtraNotes = mergeNotes(cur.ExtraNotes, text)
			return true, nil
		})
		if t.Status == domain.StatusQueued && hasResumableHandle(t, sid) {
			s.mu.Lock()
			s.pendingResumePrompt[taskID] = mergeNotes(s.pendingResumePrompt[taskID], text)
			s.mu.Unlock()
		}
	}
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return nil
}

// EnqueueMessage appends a follow-up prompt (with optional attachments) into the task's persistent FIFO queue
// so it will be delivered automatically as soon as the current turn completes without interrupting active work.
func (s *Scheduler) EnqueueMessage(ctx context.Context, taskID, text string, attachments []domain.AttachmentInput) ([]domain.QueuedMessage, error) {
	taskID = strings.TrimSpace(taskID)
	text = strings.TrimSpace(text)
	if taskID == "" {
		return nil, errors.New("任务 ID 不能为空")
	}
	if text == "" && len(attachments) == 0 {
		return nil, errors.New("排队内容不能为空")
	}
	var attPaths []string
	for _, a := range attachments {
		saved, err := s.AttachBytes(ctx, taskID, a, false)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(saved.StoredPath) != "" {
			attPaths = append(attPaths, saved.StoredPath)
		}
	}
	if len(attPaths) > 0 {
		prefix := "附件文件路径（只读隔离目录）：\n" + strings.Join(attPaths, "\n")
		if text != "" {
			text = prefix + "\n\n" + text
		} else {
			text = prefix
		}
	}
	msg := domain.QueuedMessage{
		ID:        "qm_" + uuid.NewString()[:8],
		Text:      text,
		CreatedAt: time.Now().UTC(),
	}
	var out []domain.QueuedMessage
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled || cur.Status == domain.StatusArchived {
			return false, errors.New("已结束的任务无法加入待发队列")
		}
		cur.QueuedMessages = append(cur.QueuedMessages, msg)
		out = append([]domain.QueuedMessage(nil), cur.QueuedMessages...)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("任务不存在")
	}
	// If the task is already idle in StatusReview or StatusPaused (not restarting) with no active watcher
	// (e.g. turn just finished right as user clicked 排队, or user queued on an idle paused card),
	// immediately auto-drain the queued head instead of stranding it in the queue forever!
	s.mu.Lock()
	delete(s.queueDrainFailCount, taskID)
	delete(s.queueDrainRetryAfter, taskID)
	hasActiveSess := s.sessions[taskID] != nil || s.activeRunID[taskID] != ""
	drainSuppressed := time.Now().Before(s.suppressAutoDrainUntil[taskID])
	s.mu.Unlock()
	idleDrainable := updated.Status == domain.StatusReview || (updated.Status == domain.StatusPaused && updated.Phase != "重启待续接")
	if !hasActiveSess && !drainSuppressed && idleDrainable {
		if s.tryTriggerAutoDrainQueued(ctx, taskID, true) {
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
			if latestT, gErr := s.store.GetTaskMeta(ctx, taskID); gErr == nil && latestT != nil {
				return append([]domain.QueuedMessage(nil), latestT.QueuedMessages...), nil
			}
			return nil, nil
		}
	}
	s.emit("state:changed", nil)
	return out, nil
}

// RemoveQueuedMessage deletes one queued message by ID, or clears the entire queue when msgID is empty.
func (s *Scheduler) RemoveQueuedMessage(ctx context.Context, taskID, msgID string) ([]domain.QueuedMessage, error) {
	taskID = strings.TrimSpace(taskID)
	msgID = strings.TrimSpace(msgID)
	if taskID == "" {
		return nil, errors.New("任务 ID 不能为空")
	}
	var out []domain.QueuedMessage
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if len(cur.QueuedMessages) == 0 {
			return false, nil
		}
		if msgID == "" {
			cur.QueuedMessages = nil
			return true, nil
		}
		kept := make([]domain.QueuedMessage, 0, len(cur.QueuedMessages))
		removed := false
		for _, m := range cur.QueuedMessages {
			if m.ID == msgID {
				removed = true
				continue
			}
			kept = append(kept, m)
		}
		if !removed {
			out = append([]domain.QueuedMessage(nil), cur.QueuedMessages...)
			return false, nil
		}
		cur.QueuedMessages = kept
		out = append([]domain.QueuedMessage(nil), kept...)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("任务不存在")
	}
	s.emit("state:changed", nil)
	return out, nil
}

// UpdateQueuedMessage edits the text of one pending queued message in-place without changing its queue position.
func (s *Scheduler) UpdateQueuedMessage(ctx context.Context, taskID, msgID, newText string) ([]domain.QueuedMessage, error) {
	taskID = strings.TrimSpace(taskID)
	msgID = strings.TrimSpace(msgID)
	newText = strings.TrimSpace(newText)
	if taskID == "" {
		return nil, errors.New("任务 ID 不能为空")
	}
	if msgID == "" {
		return nil, errors.New("排队消息 ID 不能为空")
	}
	if newText == "" {
		return nil, errors.New("排队内容不能为空")
	}
	var out []domain.QueuedMessage
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		idx := -1
		for i, m := range cur.QueuedMessages {
			if m.ID == msgID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return false, errors.New("该排队消息已发送或已移除")
		}
		if cur.QueuedMessages[idx].Text == newText {
			out = append([]domain.QueuedMessage(nil), cur.QueuedMessages...)
			return false, nil
		}
		cur.QueuedMessages[idx].Text = newText
		out = append([]domain.QueuedMessage(nil), cur.QueuedMessages...)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("任务不存在")
	}
	s.emit("state:changed", nil)
	return out, nil
}

// ReorderQueuedMessages updates the FIFO order of a task's pending queued messages while safely preserving
// any concurrently appended items at the tail so no queued message is ever dropped.
func (s *Scheduler) ReorderQueuedMessages(ctx context.Context, taskID string, orderedIDs []string) ([]domain.QueuedMessage, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("任务 ID 不能为空")
	}
	var out []domain.QueuedMessage
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if len(cur.QueuedMessages) <= 1 {
			out = append([]domain.QueuedMessage(nil), cur.QueuedMessages...)
			return false, nil
		}
		byID := make(map[string]domain.QueuedMessage, len(cur.QueuedMessages))
		for _, m := range cur.QueuedMessages {
			byID[m.ID] = m
		}
		reordered := make([]domain.QueuedMessage, 0, len(cur.QueuedMessages))
		seen := make(map[string]bool, len(cur.QueuedMessages))
		for _, rawID := range orderedIDs {
			id := strings.TrimSpace(rawID)
			if id == "" || seen[id] {
				continue
			}
			if m, ok := byID[id]; ok {
				reordered = append(reordered, m)
				seen[id] = true
			}
		}
		for _, m := range cur.QueuedMessages {
			if !seen[m.ID] {
				reordered = append(reordered, m)
			}
		}
		changed := false
		for i := range cur.QueuedMessages {
			if cur.QueuedMessages[i].ID != reordered[i].ID {
				changed = true
				break
			}
		}
		out = append([]domain.QueuedMessage(nil), reordered...)
		if !changed {
			return false, nil
		}
		cur.QueuedMessages = reordered
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("任务不存在")
	}
	s.emit("state:changed", nil)
	return out, nil
}

// CancelCurrentTurn cancels the active generation turn after a prompt has already been sent to the agent,
// while preserving the live session/conversation context so the user can immediately send a corrected prompt.
// For interactive terminals (PTY / Orca Terminal), it sends Esc (\x1b). For headless/Cloud AI runners, it
// aborts only the active request handle and transitions the task to ready-for-follow-up with SessionID intact.
func (s *Scheduler) CancelCurrentTurn(ctx context.Context, taskID string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return "", errors.New("任务 ID 不能为空")
	}
	s.mu.Lock()
	h := s.sessions[taskID]
	if h == nil {
		if parked := s.livePTYs[taskID]; parked != nil && parked.IsAlive() {
			h = parked.(agents.SessionHandle)
		}
	}
	rid := s.activeRunID[taskID]
	s.mu.Unlock()

	// 1. Interactive terminal (native PTY or live Orca terminal): send Esc (\x1b) cleanly without killing the session!
	if _, ok := h.(agents.TerminalInteractiveHandle); ok {
		s.mu.Lock()
		s.suppressAutoDrainUntil[taskID] = time.Now().Add(6 * time.Second)
		s.mu.Unlock()
		if _, err := s.SendTerminalInput(ctx, taskID, "\x1b", false, false, true); err != nil {
			return "", err
		}
		return "esc", nil
	}

	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return "", errors.New("任务不存在")
	}
	if t.StationID == domain.StationOrca && !strings.HasPrefix(strings.TrimSpace(t.SessionID), "orca_session_id:") && strings.TrimSpace(t.SessionID) != "" {
		s.mu.Lock()
		s.suppressAutoDrainUntil[taskID] = time.Now().Add(6 * time.Second)
		s.mu.Unlock()
		if _, err := s.SendTerminalInput(ctx, taskID, "\x1b", false, false, true); err != nil {
			return "", err
		}
		return "esc", nil
	}

	// 2. Non-terminal / headless / Cloud AI runner: abort active turn handle only, keeping SessionID & workspace intact for follow-up.
	if h == nil {
		if t.Status == domain.StatusQueued {
			return "", errors.New("任务尚未开始执行，可直接撤回排队")
		}
		return "", errors.New("当前暂无正在执行的轮次")
	}
	now := time.Now().UTC()
	s.mu.Lock()
	if rid == "" {
		rid = t.ActiveRunID
	}
	if rid != "" {
		s.abortedRuns[rid] = now
		delete(s.reattachRuns, rid)
	}
	if s.sessions[taskID] == h {
		delete(s.sessions, taskID)
		delete(s.activeRunID, taskID)
		delete(s.lastStepTouch, taskID)
	}
	s.suppressAutoDrainUntil[taskID] = time.Now().Add(6 * time.Second)
	s.mu.Unlock()

	_ = h.Abort()
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusRunning && cur.Status != domain.StatusNeedsMe {
			return false, nil
		}
		freezeElapsed(cur, now)
		cur.Status = domain.StatusReview
		cur.ActiveRunID = ""
		cur.Phase = "已取消本轮"
		cur.NeedsMeSince = nil
		cur.Stalled = false
		return true, nil
	})
	ev := domain.StepEvent{
		TaskID: taskID, RunID: rid, Timestamp: time.Now().Local().Format("15:04:05"),
		Kind: "INFO", Title: "已取消本轮生成（保留会话上下文，可继续发送新指令）", CreatedAt: now,
	}
	_, _ = s.store.AppendStep(ctx, ev)
	s.emit("task:step", map[string]any{
		"taskId": taskID, "ts": ev.Timestamp, "kind": ev.Kind, "title": ev.Title,
	})
	s.PromoteQueue(ctx)
	s.uploadTaskScreenAndStepsAsync(taskID)
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return "soft_stop", nil
}

// SendQueuedMessageNow atomically pops one queued message and delivers it immediately (preempting the queue).
func (s *Scheduler) SendQueuedMessageNow(ctx context.Context, taskID, msgID string) error {
	taskID = strings.TrimSpace(taskID)
	msgID = strings.TrimSpace(msgID)
	if taskID == "" {
		return errors.New("任务 ID 不能为空")
	}
	var popped *domain.QueuedMessage
	var popIdx int
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if len(cur.QueuedMessages) == 0 {
			return false, errors.New("队列为空")
		}
		idx := 0
		if msgID != "" {
			idx = -1
			for i, m := range cur.QueuedMessages {
				if m.ID == msgID {
					idx = i
					break
				}
			}
			if idx < 0 {
				return false, errors.New("该排队消息已发送或已移除")
			}
		}
		msg := cur.QueuedMessages[idx]
		popped = &msg
		popIdx = idx
		kept := make([]domain.QueuedMessage, 0, len(cur.QueuedMessages)-1)
		kept = append(kept, cur.QueuedMessages[:idx]...)
		kept = append(kept, cur.QueuedMessages[idx+1:]...)
		cur.QueuedMessages = kept
		return true, nil
	})
	if err != nil {
		return err
	}
	if updated == nil || popped == nil {
		return errors.New("任务不存在")
	}
	s.clearAutoDrainGuard(taskID)
	if delErr := s.deliverQueuedMessageSync(ctx, taskID, popped.Text, true); delErr != nil {
		// Always use a fresh bounded context for rollback so an expired caller ctx never drops the user's message!
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = s.store.UpdateTask(rbCtx, taskID, func(cur *domain.Task) (bool, error) {
			ins := popIdx
			if ins < 0 || ins > len(cur.QueuedMessages) {
				ins = 0
			}
			restored := make([]domain.QueuedMessage, 0, len(cur.QueuedMessages)+1)
			restored = append(restored, cur.QueuedMessages[:ins]...)
			restored = append(restored, *popped)
			restored = append(restored, cur.QueuedMessages[ins:]...)
			cur.QueuedMessages = restored
			return true, nil
		})
		rbCancel()
		s.emit("state:changed", nil)
		return delErr
	}
	s.emit("state:changed", nil)
	return nil
}

func (s *Scheduler) deliverQueuedMessageSync(ctx context.Context, taskID, text string, immediate bool) error {
	s.mu.Lock()
	h := s.sessions[taskID]
	if h == nil {
		if parked := s.livePTYs[taskID]; parked != nil && parked.IsAlive() {
			h = parked.(agents.SessionHandle)
		}
	}
	s.mu.Unlock()
	if _, ok := h.(agents.TerminalInteractiveHandle); ok {
		_, err := s.SendTerminalInputWithOpts(ctx, taskID, text, true, false, false, immediate)
		return err
	}
	t, _ := s.store.GetTaskMeta(ctx, taskID)
	if t != nil && t.StationID == domain.StationOrca && !strings.HasPrefix(strings.TrimSpace(t.SessionID), "orca_session_id:") {
		// Always route Orca terminal tasks through SendTerminalInputWithOpts even when SessionID is temporarily empty,
		// so it can seamlessly reopen/rebind the closed Orca tab via OrcaResumeCmd / saved screen / orca search.
		_, err := s.SendTerminalInputWithOpts(ctx, taskID, text, true, false, false, immediate)
		return err
	}
	return s.SendSteerWithOpts(ctx, taskID, text, immediate)
}

func (s *Scheduler) clearAutoDrainGuard(taskID string) {
	s.mu.Lock()
	delete(s.suppressAutoDrainUntil, taskID)
	delete(s.queueDrainFailCount, taskID)
	delete(s.queueDrainRetryAfter, taskID)
	s.mu.Unlock()
}

// tryTriggerAutoDrainQueued serializes FIFO auto-drain per task so concurrent callers (EventCompleted,
// EnqueueMessage, desktop sync, and the background safety sweep) never double-pop QueuedMessages.
func (s *Scheduler) tryTriggerAutoDrainQueued(ctx context.Context, taskID string, allowPaused bool) bool {
	if s.quitting.Load() {
		return false
	}
	now := time.Now()
	s.mu.Lock()
	if s.queueDrainInFlight == nil {
		s.queueDrainInFlight = map[string]bool{}
	}
	if s.queueDrainInFlight[taskID] || s.sessions[taskID] != nil || s.activeRunID[taskID] != "" {
		s.mu.Unlock()
		return false
	}
	if now.Before(s.suppressAutoDrainUntil[taskID]) {
		s.mu.Unlock()
		return false
	}
	if until, ok := s.queueDrainRetryAfter[taskID]; ok && now.Before(until) {
		s.mu.Unlock()
		return false
	}
	if s.queueDrainFailCount[taskID] >= 3 {
		s.mu.Unlock()
		return false
	}
	s.queueDrainInFlight[taskID] = true
	s.mu.Unlock()

	nextMsg := s.popNextQueuedForAutoDrain(ctx, taskID, allowPaused)
	if nextMsg == nil {
		s.mu.Lock()
		delete(s.queueDrainInFlight, taskID)
		s.mu.Unlock()
		return false
	}
	go s.deliverQueuedMessageAsync(taskID, *nextMsg)
	return true
}

// drainIdleQueuedTasks is a lightweight safety sweep that drains any QueuedMessages stranded on an idle
// StatusReview task (e.g. after transient send hiccups, starhelm restart, or race with turn completion).
func (s *Scheduler) drainIdleQueuedTasks(ctx context.Context) {
	if s.quitting.Load() || ctx.Err() != nil {
		return
	}
	curSeq := s.store.MutationSeq()
	selfHost := s.syncSelfHostID()
	if curSeq > 0 {
		s.mu.Lock()
		skip := s.drainQueuedEmptySeq == curSeq && s.drainQueuedEmptyHost == selfHost
		s.mu.Unlock()
		if skip {
			return
		}
	}
	tasks, err := listTasksByStatusesFast(ctx, s.store, domain.StatusReview)
	if err != nil {
		return
	}
	anyDrained := false
	hasLocalReviewQueued := false
	for _, t := range tasks {
		if ctx.Err() != nil || s.quitting.Load() {
			break
		}
		if s.isTargetedToOtherHost(t.TargetHostID) || s.isOwnedByOtherHost(t.OwnerHostID) {
			continue
		}
		if t.Status != domain.StatusReview || t.Phase == "已取消本轮" || len(t.QueuedMessages) == 0 {
			continue
		}
		hasLocalReviewQueued = true
		if s.tryTriggerAutoDrainQueued(ctx, t.ID, false) {
			anyDrained = true
		}
	}
	s.mu.Lock()
	if !hasLocalReviewQueued && curSeq > 0 && s.store.MutationSeq() == curSeq {
		s.drainQueuedEmptySeq = curSeq
		s.drainQueuedEmptyHost = selfHost
	} else {
		s.drainQueuedEmptySeq = 0
	}
	s.mu.Unlock()
	if anyDrained {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
}

// popNextQueuedForAutoDrain atomically pops the FIFO head of QueuedMessages when a task just settled to StatusReview
// (or idle StatusPaused when allowPaused=true) and keeps the task visibly in StatusRunning ("正在自动发送排队消息…")
// so the sidebar never flickers into 待验收 between turns.
func (s *Scheduler) popNextQueuedForAutoDrain(ctx context.Context, taskID string, allowPaused bool) *domain.QueuedMessage {
	var nextQueued *domain.QueuedMessage
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		okStatus := cur.Status == domain.StatusReview || (allowPaused && cur.Status == domain.StatusPaused && cur.Phase != "重启待续接")
		if !okStatus || len(cur.QueuedMessages) == 0 {
			return false, nil
		}
		msg := cur.QueuedMessages[0]
		nextQueued = &msg
		cur.QueuedMessages = append([]domain.QueuedMessage(nil), cur.QueuedMessages[1:]...)
		cur.Status = domain.StatusRunning
		cur.Phase = "正在自动发送排队消息…"
		cur.NeedsMeSince = nil
		cur.Stalled = false
		return true, nil
	})
	return nextQueued
}

func (s *Scheduler) deliverQueuedMessageAsync(taskID string, msg domain.QueuedMessage) {
	defer func() {
		s.mu.Lock()
		delete(s.queueDrainInFlight, taskID)
		s.mu.Unlock()
	}()
	if s.quitting.Load() {
		return
	}
	// Brief settle window so the CLI prompt cleanly returns to idle before injecting the next queued turn.
	time.Sleep(220 * time.Millisecond)
	if s.quitting.Load() {
		return
	}
	dCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	err := s.deliverQueuedMessageSync(dCtx, taskID, msg.Text, false)
	if err != nil && !s.quitting.Load() && dCtx.Err() == nil && isRetryableQueueDrainErr(err) {
		// One brief automatic retry absorbs transient CLI repaint / ConPTY hiccups right after turn settlement.
		time.Sleep(800 * time.Millisecond)
		if !s.quitting.Load() {
			err = s.deliverQueuedMessageSync(dCtx, taskID, msg.Text, false)
		}
	}
	// Use a fresh bounded context for post-send rollback / tray refresh so a 40s send timeout never drops the message!
	finCtx, finCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer finCancel()
	if err != nil {
		// Re-prepend failed message so user input is preserved cleanly, and restore StatusReview if no watcher is running.
		s.mu.Lock()
		hasActiveW := s.sessions[taskID] != nil || s.activeRunID[taskID] != ""
		if s.queueDrainFailCount == nil {
			s.queueDrainFailCount = map[string]int{}
		}
		if s.queueDrainRetryAfter == nil {
			s.queueDrainRetryAfter = map[string]time.Time{}
		}
		s.queueDrainFailCount[taskID]++
		s.queueDrainRetryAfter[taskID] = time.Now().Add(15 * time.Second)
		s.mu.Unlock()
		_, _ = s.store.UpdateTask(finCtx, taskID, func(cur *domain.Task) (bool, error) {
			cur.QueuedMessages = append([]domain.QueuedMessage{msg}, cur.QueuedMessages...)
			if !hasActiveW && cur.Status == domain.StatusRunning {
				cur.Status = domain.StatusReview
				cur.Phase = "排队消息发送失败，待重试"
			}
			return true, nil
		})
	} else {
		s.mu.Lock()
		delete(s.queueDrainFailCount, taskID)
		delete(s.queueDrainRetryAfter, taskID)
		s.mu.Unlock()
	}
	s.refreshTrayBadge(finCtx)
	s.emit("state:changed", nil)
}

func isRetryableQueueDrainErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, perm := range []string{"任务不存在", "未就绪", "不支持", "已不可续接", "无法直接发送"} {
		if strings.Contains(msg, perm) {
			return false
		}
	}
	return true
}

// SyncSourceUpdateToAgent forwards a newly arrived source update to a running agent without resetting context (§4.2 / A3).
func (s *Scheduler) SyncSourceUpdateToAgent(ctx context.Context, taskID string) error {
	var msg string
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if prev := strings.TrimSpace(cur.SourceUpdateMsg); prev != "" {
			sources.AppendSourceNoticeEvent(cur, inferSourceNoticeKind(cur.SourceStatus, prev), cur.SourceStatus, cur.SourceAssignee, prev, true)
		}
		for i := range cur.SourceEvents {
			cur.SourceEvents[i].Dismissed = true
		}
		cur.SourceChanged = false
		cur.DismissedSourceSig = sources.SourceUpdateSignature(*cur)
		return true, nil
	})
	if err != nil {
		return err
	}
	if updated == nil {
		return errors.New("任务不存在")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	promptCopy := *updated
	s.preparePromptTaskMedia(ctx, &promptCopy, cfg)
	msg = formatSourceUpdateSteerMessage(promptCopy)
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		cur.SourceUpdateMsg = ""
		return true, nil
	})
	return s.SendSteer(ctx, taskID, msg)
}

// DismissSourceUpdate clears the active source-update banner while preserving the notice in SourceEvents
// so the user can inspect history and restore/handle it later, and records the dismissed source signature
// so future periodic syncs do not re-display the same stale update automatically.
func (s *Scheduler) DismissSourceUpdate(ctx context.Context, taskID string) error {
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if prev := strings.TrimSpace(cur.SourceUpdateMsg); prev != "" {
			sources.AppendSourceNoticeEvent(cur, inferSourceNoticeKind(cur.SourceStatus, prev), cur.SourceStatus, cur.SourceAssignee, prev, true)
		}
		for i := range cur.SourceEvents {
			cur.SourceEvents[i].Dismissed = true
		}
		cur.SourceChanged = false
		cur.SourceUpdateMsg = ""
		cur.DismissedSourceSig = sources.SourceUpdateSignature(*cur)
		return true, nil
	})
	if err != nil {
		return err
	}
	if updated == nil {
		return errors.New("任务不存在")
	}
	s.emit("state:changed", nil)
	return nil
}

// DismissSourceUpdates dismisses multiple tasks' active source-update banners in one batch,
// preserving every notice in SourceEvents for later inspection/restore and emitting one state refresh.
func (s *Scheduler) DismissSourceUpdates(ctx context.Context, taskIDs []string) (int, error) {
	seen := make(map[string]bool, len(taskIDs))
	dismissed := 0
	for _, rawID := range taskIDs {
		tid := strings.TrimSpace(rawID)
		if tid == "" || seen[tid] {
			continue
		}
		seen[tid] = true
		changed := false
		_, err := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
			if !cur.SourceChanged && strings.TrimSpace(cur.SourceUpdateMsg) == "" {
				return false, nil
			}
			if prev := strings.TrimSpace(cur.SourceUpdateMsg); prev != "" {
				sources.AppendSourceNoticeEvent(cur, inferSourceNoticeKind(cur.SourceStatus, prev), cur.SourceStatus, cur.SourceAssignee, prev, true)
			}
			for i := range cur.SourceEvents {
				cur.SourceEvents[i].Dismissed = true
			}
			cur.SourceChanged = false
			cur.SourceUpdateMsg = ""
			cur.DismissedSourceSig = sources.SourceUpdateSignature(*cur)
			changed = true
			return true, nil
		})
		if err == nil && changed {
			dismissed++
		}
	}
	if dismissed > 0 {
		s.emit("state:changed", nil)
	}
	return dismissed, nil
}

// RestoreSourceNotice brings a previously dismissed or historical source notice back to the active banner
// so the user can continue processing it.
func (s *Scheduler) RestoreSourceNotice(ctx context.Context, taskID, eventID string) error {
	var notFound bool
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if len(cur.SourceEvents) == 0 {
			notFound = true
			return false, nil
		}
		idx := -1
		targetID := strings.TrimSpace(eventID)
		if targetID == "" {
			idx = len(cur.SourceEvents) - 1
		} else {
			for i := range cur.SourceEvents {
				if cur.SourceEvents[i].ID == targetID {
					idx = i
					break
				}
			}
		}
		if idx < 0 {
			notFound = true
			return false, nil
		}
		ev := &cur.SourceEvents[idx]
		ev.Dismissed = false
		cur.SourceChanged = true
		cur.SourceUpdateMsg = ev.Message
		cur.DismissedSourceSig = ""
		return true, nil
	})
	if err != nil {
		return err
	}
	if updated == nil {
		return errors.New("任务不存在")
	}
	if notFound {
		return errors.New("未找到可恢复的通知记录")
	}
	s.emit("state:changed", nil)
	return nil
}

// SourceNoticeRef identifies a specific source notice event on a task (empty EventID matches all dismissed notices).
type SourceNoticeRef struct {
	TaskID  string `json:"taskId"`
	EventID string `json:"eventId"`
}

// DeleteSourceNotices permanently removes selected active source notices and/or dismissed source history events
// in one batch while preserving DismissedSourceSig so deleted active notices do not immediately resurrect on next poll.
func (s *Scheduler) DeleteSourceNotices(ctx context.Context, activeTaskIDs []string, dismissedItems []SourceNoticeRef) (int, error) {
	activeSet := make(map[string]bool, len(activeTaskIDs))
	for _, rawID := range activeTaskIDs {
		if tid := strings.TrimSpace(rawID); tid != "" {
			activeSet[tid] = true
		}
	}
	dismissedByTask := make(map[string]map[string]bool)
	dismissedAllForTask := make(map[string]bool)
	for _, ref := range dismissedItems {
		tid := strings.TrimSpace(ref.TaskID)
		if tid == "" {
			continue
		}
		eid := strings.TrimSpace(ref.EventID)
		if eid == "" {
			dismissedAllForTask[tid] = true
			continue
		}
		if dismissedByTask[tid] == nil {
			dismissedByTask[tid] = make(map[string]bool)
		}
		dismissedByTask[tid][eid] = true
	}

	taskIDs := make(map[string]bool, len(activeSet)+len(dismissedByTask)+len(dismissedAllForTask))
	for tid := range activeSet {
		taskIDs[tid] = true
	}
	for tid := range dismissedByTask {
		taskIDs[tid] = true
	}
	for tid := range dismissedAllForTask {
		taskIDs[tid] = true
	}

	deleted := 0
	for tid := range taskIDs {
		delActive := activeSet[tid]
		delAllDismissed := dismissedAllForTask[tid]
		delEventIDs := dismissedByTask[tid]
		var removedHere int
		_, err := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
			changed := false
			removedHere = 0
			if delActive && (cur.SourceChanged || strings.TrimSpace(cur.SourceUpdateMsg) != "") {
				cur.SourceChanged = false
				cur.SourceUpdateMsg = ""
				cur.DismissedSourceSig = sources.SourceUpdateSignature(*cur)
				changed = true
				removedHere++
			}
			if len(cur.SourceEvents) > 0 {
				kept := cur.SourceEvents[:0]
				for _, ev := range cur.SourceEvents {
					drop := false
					if delActive && !ev.Dismissed {
						drop = true
					}
					if !drop && ev.Dismissed && (delAllDismissed || (delEventIDs != nil && delEventIDs[ev.ID])) {
						drop = true
						removedHere++
					}
					if drop {
						changed = true
						continue
					}
					kept = append(kept, ev)
				}
				if changed {
					if len(kept) == 0 {
						cur.SourceEvents = nil
					} else {
						out := make([]domain.SourceNoticeEvent, len(kept))
						copy(out, kept)
						cur.SourceEvents = out
					}
				}
			}
			return changed, nil
		})
		if err == nil && removedHere > 0 {
			deleted += removedHere
		}
	}
	if deleted > 0 {
		s.emit("state:changed", nil)
	}
	return deleted, nil
}

func inferSourceNoticeKind(sourceStatus, msg string) string {
	switch {
	case strings.Contains(msg, "已删除") || sourceStatus == "已删除":
		return "deleted"
	case strings.Contains(msg, "已转派"):
		return "reassigned"
	case strings.Contains(msg, "已重新打开"):
		return "reopened"
	case strings.Contains(msg, "来源有新进展"):
		return "progress"
	case strings.Contains(msg, "标题/描述"):
		return "updated"
	case strings.Contains(msg, "筛选范围"):
		return "filtered"
	case sourceStatus == "closed_at_source" || strings.Contains(msg, "未完成清单已不包含"):
		return "closed_at_source"
	case strings.Contains(msg, "已变更为") || strings.Contains(msg, "已完成") || strings.Contains(msg, "已修复") || strings.Contains(msg, "已关闭"):
		return "completed"
	default:
		return "updated"
	}
}

// AttachFile copies a local file into the task's isolated read-only attachment directory and delivers it per §4.6 state rules.
func (s *Scheduler) AttachFile(ctx context.Context, taskID, srcPath string) (domain.Attachment, error) {
	return s.AttachFileWithMode(ctx, taskID, srcPath, true)
}

// AttachFileWithMode copies a local file into the task's isolated read-only attachment directory.
// When deliverNow is false, the file is staged quietly for the user's pending prompt without triggering an immediate turn.
func (s *Scheduler) AttachFileWithMode(ctx context.Context, taskID, srcPath string, deliverNow bool) (domain.Attachment, error) {
	t, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || t == nil {
		return domain.Attachment{}, errors.New("任务不存在")
	}
	att, err := s.workspace.AddAttachment(ctx, taskID, srcPath)
	if err != nil {
		return domain.Attachment{}, err
	}
	if !deliverNow {
		return att, nil
	}
	return s.deliverAttachment(ctx, t, att), nil
}

// AttachText stores a pasted text snippet or link as a read-only attachment inside the task's isolated attachment directory (§4.6).
func (s *Scheduler) AttachText(ctx context.Context, taskID, name, content string) (domain.Attachment, error) {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return domain.Attachment{}, errors.New("任务不存在")
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return domain.Attachment{}, errors.New("补充内容不能为空")
	}
	att, err := s.workspace.AddTextAttachment(ctx, taskID, name, content)
	if err != nil {
		return domain.Attachment{}, err
	}
	return s.deliverAttachment(ctx, t, att), nil
}

// AttachBytes decodes a base64 screenshot or dragged file payload and stores it into the task's isolated read-only attachment directory.
func (s *Scheduler) AttachBytes(ctx context.Context, taskID string, inp domain.AttachmentInput, deliverNow bool) (domain.Attachment, error) {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return domain.Attachment{}, errors.New("任务不存在")
	}
	rawData, err := decodeBase64Payload(inp.DataBase64)
	if err != nil {
		return domain.Attachment{}, fmt.Errorf("附件数据解码失败: %w", err)
	}
	att, err := s.workspace.AddBytesAttachment(ctx, taskID, inp.Name, inp.MimeType, rawData)
	if err != nil {
		return domain.Attachment{}, err
	}
	if deliverNow {
		return s.deliverAttachment(ctx, t, att), nil
	}
	s.emit("state:changed", nil)
	return att, nil
}

// RemoveAttachment removes a staged or attached file from a task and deletes its isolated copy on disk.
func (s *Scheduler) RemoveAttachment(ctx context.Context, taskID, attachmentID string) (domain.Attachment, error) {
	att, err := s.workspace.RemoveAttachment(ctx, taskID, attachmentID)
	if err != nil {
		return domain.Attachment{}, err
	}
	s.emit("state:changed", nil)
	return att, nil
}

// SendSteerWithAttachments bundles live user text + pasted screenshots/files into a single atomic supplement turn for the running agent.
func (s *Scheduler) SendSteerWithAttachments(ctx context.Context, taskID, text string, inputs []domain.AttachmentInput) ([]domain.Attachment, error) {
	return s.SendSteerWithAttachmentsOpts(ctx, taskID, text, inputs, false)
}

func (s *Scheduler) SendSteerWithAttachmentsOpts(ctx context.Context, taskID, text string, inputs []domain.AttachmentInput, immediate bool) ([]domain.Attachment, error) {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return nil, errors.New("任务不存在")
	}
	if len(inputs) > 20 {
		return nil, errors.New("单次最多附加 20 个文件")
	}
	// Pre-validate & decode ALL inputs before persisting any so partial failures never leak delivered attachments.
	type decodedItem struct {
		inp  domain.AttachmentInput
		data []byte
	}
	decoded := make([]decodedItem, 0, len(inputs))
	for _, inp := range inputs {
		rawData, dErr := decodeBase64Payload(inp.DataBase64)
		if dErr != nil {
			return nil, fmt.Errorf("附件 %s 解码失败: %w", inp.Name, dErr)
		}
		if len(rawData) == 0 {
			return nil, fmt.Errorf("附件 %s 内容为空", inp.Name)
		}
		decoded = append(decoded, decodedItem{inp: inp, data: rawData})
	}
	text = strings.TrimSpace(text)
	var saved []domain.Attachment
	var attLines []string
	for _, it := range decoded {
		att, aErr := s.workspace.AddBytesAttachment(ctx, taskID, it.inp.Name, it.inp.MimeType, it.data)
		if aErr != nil {
			return saved, aErr
		}
		saved = append(saved, att)
		attLines = append(attLines, fmt.Sprintf("[新增只读附件] %s -> %s（仅只读引用，禁止复制到代码目录）", att.Name, att.StoredPath))
	}
	var parts []string
	if text != "" {
		parts = append(parts, text)
	}
	parts = append(parts, attLines...)
	combined := strings.TrimSpace(strings.Join(parts, "\n"))
	if combined == "" {
		return saved, nil
	}
	if err := s.SendSteerWithOpts(ctx, taskID, combined, immediate); err != nil {
		return saved, err
	}
	// Mark attachments Delivered ONLY after SendSteer actually succeeded so failed sends never strand them.
	if t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe {
		for i := range saved {
			saved[i].Delivered = true
			_ = s.store.SaveAttachment(ctx, saved[i])
		}
	}
	return saved, nil
}

// ReplyCheckpointRich resolves an active checkpoint with selected options, free text, and newly attached screenshots/files in one step.
func (s *Scheduler) ReplyCheckpointRich(ctx context.Context, taskID string, options []string, answer string, inputs []domain.AttachmentInput) error {
	t, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || t == nil {
		return errors.New("任务不存在")
	}
	if t.Status != domain.StatusNeedsMe && t.Status != domain.StatusPaused {
		return fmt.Errorf("任务当前状态（%s）无需处理卡点", t.Status)
	}
	if len(inputs) > 20 {
		return errors.New("单次最多附加 20 个文件")
	}
	type decodedItem struct {
		inp  domain.AttachmentInput
		data []byte
	}
	decoded := make([]decodedItem, 0, len(inputs))
	for _, inp := range inputs {
		rawData, dErr := decodeBase64Payload(inp.DataBase64)
		if dErr != nil {
			return fmt.Errorf("附件 %s 解码失败: %w", inp.Name, dErr)
		}
		if len(rawData) == 0 {
			return fmt.Errorf("附件 %s 内容为空", inp.Name)
		}
		decoded = append(decoded, decodedItem{inp: inp, data: rawData})
	}
	var savedAtts []domain.Attachment
	var attLines []string
	for _, it := range decoded {
		att, aErr := s.workspace.AddBytesAttachment(ctx, taskID, it.inp.Name, it.inp.MimeType, it.data)
		if aErr != nil {
			return aErr
		}
		savedAtts = append(savedAtts, att)
		attLines = append(attLines, fmt.Sprintf("[补充只读附件] %s -> %s", att.Name, att.StoredPath))
	}

	var parts []string
	var cleanOpts []string
	for _, o := range options {
		if x := strings.TrimSpace(o); x != "" {
			cleanOpts = append(cleanOpts, x)
		}
	}
	if len(cleanOpts) > 0 {
		parts = append(parts, "已选决定："+strings.Join(cleanOpts, "；"))
	}
	if strings.TrimSpace(answer) != "" {
		parts = append(parts, strings.TrimSpace(answer))
	}
	if len(attLines) > 0 {
		parts = append(parts, strings.Join(attLines, "\n"))
	}
	combined := strings.TrimSpace(strings.Join(parts, "\n"))
	if combined == "" {
		return errors.New("请至少勾选一项、输入回复内容或附加文件")
	}
	extraForTUI := strings.TrimSpace(answer)
	if len(attLines) > 0 {
		if extraForTUI != "" {
			extraForTUI += "\n" + strings.Join(attLines, "\n")
		} else {
			extraForTUI = strings.Join(attLines, "\n")
		}
	}
	if err := s.replyCheckpointInternal(ctx, taskID, cleanOpts, extraForTUI, combined); err != nil {
		return err
	}
	for i := range savedAtts {
		savedAtts[i].Delivered = true
		_ = s.store.SaveAttachment(ctx, savedAtts[i])
	}
	return nil
}

func decodeBase64Payload(s string) ([]byte, error) {
	raw := strings.TrimSpace(s)
	if idx := strings.Index(raw, ","); idx >= 0 && strings.HasPrefix(raw[:idx], "data:") {
		raw = raw[idx+1:]
	}
	maxEncoded := base64.StdEncoding.EncodedLen(int(MaxAttachmentBytes)) + 4
	if len(raw) > maxEncoded {
		return nil, errors.New("附件数据超过 50MB 上限")
	}
	return base64.StdEncoding.DecodeString(raw)
}

func (s *Scheduler) deliverAttachment(ctx context.Context, t *domain.Task, att domain.Attachment) domain.Attachment {
	if t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe {
		if err := s.SendSteer(ctx, t.ID, fmt.Sprintf("[新增只读附件] %s -> %s（仅只读引用，禁止复制到代码目录）", att.Name, att.StoredPath)); err == nil {
			att.Delivered = true
			_ = s.store.SaveAttachment(ctx, att)
		}
	} else {
		_, _ = s.store.AppendStep(ctx, domain.StepEvent{
			TaskID: t.ID, RunID: "attach", Kind: "USER",
			Title: fmt.Sprintf("[附件已暂存] %s（将于启动或恢复时一并交付）", att.Name),
		})
		s.emit("state:changed", nil)
	}
	return att
}

// ReviewAccept accepts a review task, optionally performing idempotent writeback to Dida365 / Yunxiao
// (including every non-local subtask in a merged batch mission!) (§4.7 / F3-F4).
func (s *Scheduler) ReviewAccept(ctx context.Context, taskID string, writeback bool, editedNote string) (string, error) {
	return s.ReviewAcceptWithStatus(ctx, taskID, writeback, editedNote, "", "")
}

// ReviewAcceptWithStatus accepts a review task and optionally writes back with a chosen Yunxiao target workflow status.
func (s *Scheduler) ReviewAcceptWithStatus(ctx context.Context, taskID string, writeback bool, editedNote, targetStatusID, targetStatusName string) (string, error) {
	return s.ReviewAcceptWithSubtasks(ctx, taskID, writeback, editedNote, targetStatusID, targetStatusName, nil, false)
}

// ReviewAcceptWithSubtasks accepts a review task and applies the chosen completion selection to child subtasks of a batch mission.
func (s *Scheduler) ReviewAcceptWithSubtasks(ctx context.Context, taskID string, writeback bool, editedNote, targetStatusID, targetStatusName string, selectedSubtaskIDs []string, hasSelection bool) (string, error) {
	return s.ReviewAcceptWithSubtaskStatuses(ctx, taskID, writeback, editedNote, targetStatusID, targetStatusName, selectedSubtaskIDs, hasSelection, nil)
}

func (s *Scheduler) taskWritebackLock(taskID string) *sync.Mutex {
	var h uint32 = 2166136261
	for i := 0; i < len(taskID); i++ {
		h ^= uint32(taskID[i])
		h *= 16777619
	}
	return &s.writebackLocks[h%uint32(len(s.writebackLocks))]
}

// ReviewAcceptWithSubtaskStatuses accepts a review task with optional per-subtask target status overrides.
func (s *Scheduler) ReviewAcceptWithSubtaskStatuses(ctx context.Context, taskID string, writeback bool, editedNote, targetStatusID, targetStatusName string, selectedSubtaskIDs []string, hasSelection bool, subtaskStatuses []domain.SubtaskTargetStatus) (string, error) {
	wbMu := s.taskWritebackLock(taskID)
	wbMu.Lock()
	defer wbMu.Unlock()
	s.stopAdoptedWatcher(taskID)

	subtaskOverrides := subtaskStatusMap(subtaskStatuses)
	effStatusID := strings.TrimSpace(targetStatusID)
	effStatusName := strings.TrimSpace(targetStatusName)
	if ov, ok := subtaskOverrides[taskID]; ok && (ov.StatusID != "" || ov.StatusName != "") {
		effStatusID = strings.TrimSpace(ov.StatusID)
		effStatusName = strings.TrimSpace(ov.StatusName)
	}
	t, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusReview && !(writeback && (cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled) && cur.WritebackStatus != domain.WritebackSucceeded) {
			return false, fmt.Errorf("仅待验收任务支持验收（当前状态：%s）", cur.Status)
		}
		if len(cur.Subtasks) > 0 && hasSelection && hasHostSubtask(cur.Subtasks, cur.ID) && !selectionContainsID(selectedSubtaskIDs, cur.ID) {
			return false, errors.New("主任务承载当前会话，需随本次验收一并勾选；若暂不完结附加子项可取消勾选其他子项")
		}
		hostSt := domain.StatusDone
		hostPhase := "已完成"
		if effStatusID != "" || effStatusName != "" {
			if isCancelledSourceStatus(strings.ToLower(effStatusID), effStatusName) {
				hostSt = domain.StatusCancelled
				hostPhase = "已取消"
			}
			if !writeback {
				if effStatusName != "" {
					hostPhase = "已流转：" + effStatusName
					cur.SourceStatus = effStatusName
				}
				if effStatusID != "" {
					cur.SourceStatusID = effStatusID
				}
			}
		}
		nowDone := time.Now().UTC()
		recordTerminalTransition(cur, hostSt, nowDone)
		cur.Phase = hostPhase
		cur.Pinned = false
		if hostSt == domain.StatusDone && cur.Release != nil && cur.Release.Stage == domain.ReleaseStagePendingProd && cur.Release.Blocked {
			cur.Release.Blocked = false
			cur.Release.BlockedReason = ""
			cur.Release.UpdatedAt = nowDone
		}
		if strings.TrimSpace(editedNote) != "" {
			cur.WritebackDraft = strings.TrimSpace(editedNote)
		}
		return true, nil
	})
	if err != nil {
		return "", err
	}
	if t == nil {
		return "", errors.New("任务不存在")
	}

	// Refresh latest Git edits asynchronously in the background so ReviewAccept never blocks 5-6s on monorepo Git scans!
	if (t.IsCodeTask || t.Source == domain.SourceYunxiao) && (t.WorkspacePath != "" || t.RepoPath != "") {
		go s.refreshDoneTaskGitFilesAsync(taskID)
	}
	go s.notifySplitParentsOnChildDone(context.Background(), t.ID, t.ExternalID, t.SourceStatus)
	if t.Status == domain.StatusDone {
		go s.TriggerDependentTasks(withExplicitLocalDepTrigger(context.Background()), t.ID)
	}

	// Task has entered StatusDone: close the Orca / T3 Code agent session opened for this task.
	s.releaseTaskLease(ctx, t.ID)
	s.publishTaskRunProjection(ctx, *t, "", "")
	s.uploadTaskScreenAndStepsAsync(t.ID)
	s.closeDesktopSessionForTask(ctx, *t)

	// Merged batch mission: propagate resolved host status to selected subtasks locally & (when writeback=true) remotely,
	// returning any unchecked subtasks back to StatusInbox (§4.7).
	if len(t.Subtasks) > 0 {
		cfg, _ := s.store.LoadSettings(ctx)
		hints, errs := s.finalizeBatchSubtasks(ctx, cfg, *t, t.Status, writeback, false, t.WritebackDraft, targetStatusID, targetStatusName, selectedSubtaskIDs, hasSelection, subtaskStatusMap(subtaskStatuses))
		if len(errs) > 0 {
			s.refreshTrayBadge(ctx)
			s.emit("state:changed", nil)
			return "", errors.New(strings.Join(errs, "；"))
		}
		s.playSoundForEvent(ctx, "completed")
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		return strings.Join(hints, "；"), nil
	}

	if !writeback || t.Source == domain.SourceLocal {
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			cur.WritebackStatus = domain.WritebackNone
			cur.WritebackError = ""
			return true, nil
		})
		if !strings.HasPrefix(taskID, "auto_tsk_") {
			s.playSoundForEvent(ctx, "completed")
		}
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		return "", nil
	}

	cfg, _ := s.store.LoadSettings(ctx)
	if !s.syncer.WillSyncRemoteTask(cfg, *t) {
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			cur.WritebackStatus = domain.WritebackNone
			cur.WritebackError = ""
			return true, nil
		})
		s.playSoundForEvent(ctx, "completed")
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		if sources.IsPureNativeDingTalk(*t) {
			return "已标记完成（钉钉原生消息不关联滴答，可点击顶部「回复钉钉」通知对方）", nil
		}
		return "", nil
	}

	wbKey := t.WritebackKey
	if wbKey == "" {
		wbKey = taskCanonicalSyncKey(*t)
	}
	t.WritebackKey = wbKey
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		cur.WritebackStatus = domain.WritebackPending
		cur.WritebackKey = wbKey
		return true, nil
	})

	resID, resName, hint, wbErr := s.syncer.WritebackWithStatus(ctx, cfg, *t, t.WritebackDraft, effStatusID, effStatusName)
	if wbErr != nil {
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusDone && cur.Status != domain.StatusCancelled {
				return false, nil
			}
			cur.WritebackStatus = domain.WritebackFailed
			cur.WritebackError = wbErr.Error()
			return true, nil
		})
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		return "", wbErr
	}
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusDone && cur.Status != domain.StatusCancelled {
			return false, nil
		}
		cur.WritebackStatus = domain.WritebackSucceeded
		cur.WritebackError = ""
		if resID != "" {
			cur.SourceStatusID = resID
		} else if effStatusID != "" {
			cur.SourceStatusID = effStatusID
		}
		if resName != "" {
			cur.SourceStatus = resName
			cur.Phase = "已流转：" + resName
		} else if effStatusName != "" {
			cur.SourceStatus = effStatusName
			cur.Phase = "已流转：" + effStatusName
		}
		return true, nil
	})
	s.playSoundForEvent(ctx, "completed")
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return hint, nil
}

func (s *Scheduler) refreshDoneTaskGitFilesAsync(taskID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	cur, err := s.store.GetTask(ctx, taskID)
	if err != nil || cur == nil || s.isOwnedByOtherHost(cur.OwnerHostID) {
		return
	}
	fresh := s.CollectTaskGitChanges(ctx, cur)
	if len(fresh) == 0 {
		return
	}
	_, uErr := s.store.UpdateTask(ctx, taskID, func(t *domain.Task) (bool, error) {
		if len(t.Files) == len(fresh) && len(fresh) > 0 && t.Files[0].Path == fresh[0].Path {
			return false, nil
		}
		t.Files = fresh
		return true, nil
	})
	if uErr == nil {
		s.emit("state:changed", nil)
	}
}

// RetryWriteback retries a failed/pending writeback on a completed task (§4.7 / F4),
// preserving chosen final workflow status (never passing stale open status like "处理中")
// and avoiding re-closing previously unchecked batch subtasks.
func (s *Scheduler) RetryWriteback(ctx context.Context, taskID, editedNote string) (string, error) {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return "", errors.New("任务不存在")
	}
	targetSID, targetSName := "", ""
	stKey := strings.ToLower(strings.TrimSpace(t.SourceStatusID))
	if stKey == "" {
		stKey = strings.ToLower(strings.TrimSpace(t.SourceStatus))
	}
	if isDoneSourceStatus(stKey, t.SourceStatus) || isCancelledSourceStatus(stKey, t.SourceStatus) {
		targetSID = t.SourceStatusID
		targetSName = t.SourceStatus
	}
	if len(t.Subtasks) > 0 {
		var keepIDs []string
		for _, ref := range t.Subtasks {
			if ref.IsHost || strings.TrimSpace(ref.TaskID) == t.ID {
				keepIDs = append(keepIDs, ref.TaskID)
				continue
			}
			sub, sErr := s.store.GetTask(ctx, ref.TaskID)
			if sErr == nil && sub != nil && sub.ParentBatchID == t.ID {
				keepIDs = append(keepIDs, ref.TaskID)
			}
		}
		return s.ReviewAcceptWithSubtasks(ctx, taskID, true, editedNote, targetSID, targetSName, keepIDs, true)
	}
	return s.ReviewAcceptWithStatus(ctx, taskID, true, editedNote, targetSID, targetSName)
}

// ReviewRework sends a review/failed/cancelled task back into the queue with feedback (§4.7 / F2).
func (s *Scheduler) ReviewRework(ctx context.Context, taskID, feedback string, newStation domain.StationID) error {
	s.dispatchMu.Lock()
	dispatchUnlocked := false
	unlockDispatch := func() {
		if !dispatchUnlocked {
			dispatchUnlocked = true
			s.dispatchMu.Unlock()
		}
	}
	defer unlockDispatch()

	var targetStation *domain.StationProbe
	if newStation != "" {
		st, ok := s.stationProbe(newStation)
		if !ok || !st.Ready {
			return fmt.Errorf("目标工位 %s 未就绪", newStation)
		}
		targetStation = &st
	}
	fb := strings.TrimSpace(feedback)
	rp := fb
	if rp == "" {
		rp = "验收未通过，请结合当前工作区状态继续检查并完善本次任务。"
	}
	// Hold promoteMu (strictly inside dispatchMu -> promoteMu -> s.mu order) across pendingResumePrompt
	// update, StatusQueued commit, and pre-launch teardown so PromoteQueue never launches before state is ready.
	s.promoteMu.Lock()
	promoteUnlocked := false
	unlockPromote := func() {
		if !promoteUnlocked {
			promoteUnlocked = true
			s.promoteMu.Unlock()
		}
	}
	defer unlockPromote()

	nextOrd := s.nextQueueOrder(ctx)
	s.mu.Lock()
	prevPending, hadPrev := s.pendingResumePrompt[taskID]
	s.pendingResumePrompt[taskID] = mergeNotes(prevPending, rp)
	s.mu.Unlock()

	var (
		preReworkSnap domain.Task
		clearedSess   bool
	)
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusReview && cur.Status != domain.StatusFailed && cur.Status != domain.StatusCancelled && cur.Status != domain.StatusShelved {
			return false, fmt.Errorf("当前状态（%s）不支持退回重做", cur.Status)
		}
		preReworkSnap = *cur
		if targetStation != nil {
			cur.StationID = targetStation.ID
			cur.StationName = targetStation.Name
			cur.SessionID = "" // Switching station starts fresh session on same worktree
			cur.OrcaPaneKey = ""
			cur.OrcaSessionID = ""
			cur.OrcaWorktreeID = ""
			cur.OrcaResumeCmd = ""
			cur.Detachable = false
			clearedSess = true
		} else if strings.HasPrefix(cur.SessionID, "orca_session_id:") {
			// Orca Chat sessions cannot be resumed via CLI terminal; start a fresh trackable session on rework.
			cur.SessionID = ""
			cur.OrcaPaneKey = ""
			cur.OrcaSessionID = ""
			cur.OrcaWorktreeID = ""
			cur.OrcaResumeCmd = ""
			cur.Detachable = false
			clearedSess = true
		}
		cur.Status = domain.StatusQueued
		if selfID := s.syncSelfHostID(); selfID != "" {
			cur.TargetHostID = selfID
		}
		cur.ShelvedFrom = ""
		cur.ShelvedAt = nil
		cur.ShelvedUntil = nil
		cur.ActiveRunID = ""
		cur.Phase = "退回排队"
		cur.QueueOrder = nextOrd
		cur.LastError = ""
		cur.Stalled = false
		if preReworkSnap.Status == domain.StatusReview {
			cur.ReworkCount++
			reason := fb
			if reason == "" {
				reason = "验收退回重做"
			}
			prevSum := strings.TrimSpace(preReworkSnap.Summary)
			if r := []rune(prevSum); len(r) > 160 {
				prevSum = string(r[:160]) + "…"
			}
			cur.ReworkHistory = append(cur.ReworkHistory, domain.ReworkRecord{
				ID:           "rw_" + uuid.NewString()[:8],
				Reason:       reason,
				SourceStatus: "验收退回",
				PrevSummary:  prevSum,
				HappenedAt:   time.Now().UTC(),
			})
			if len(cur.ReworkHistory) > 20 {
				cur.ReworkHistory = cur.ReworkHistory[len(cur.ReworkHistory)-20:]
			}
		}
		if fb != "" {
			cur.ExtraNotes = mergeNotes(cur.ExtraNotes, "验收退回意见："+fb)
		}
		markReleaseBlockedLocked(cur, "任务已退回重做")
		return true, nil
	})
	if err != nil || updated == nil {
		s.mu.Lock()
		if !hadPrev {
			delete(s.pendingResumePrompt, taskID)
		} else {
			s.pendingResumePrompt[taskID] = prevPending
		}
		s.mu.Unlock()
		if err != nil {
			return err
		}
		return errors.New("任务不存在")
	}
	if clearedSess && (preReworkSnap.SessionID != "" || preReworkSnap.OrcaPaneKey != "" || preReworkSnap.OrcaSessionID != "") {
		s.closeDesktopSessionForTask(ctx, preReworkSnap)
	}
	_ = s.store.ResolveAllCheckpoints(ctx, taskID, "退回重做自动清理")
	if fb != "" {
		_, _ = s.store.AppendStep(ctx, domain.StepEvent{
			TaskID: updated.ID, RunID: "rework", Kind: "USER", Title: "验收退回重做：" + fb,
		})
	}
	s.resetAutoReopenBackoff(updated.ID)
	s.clearReattachBackoff(updated.ID)
	if hasResumableHandle(updated, updated.SessionID) {
		s.mu.Lock()
		delete(s.pendingReattachMeta, updated.ID)
		s.mu.Unlock()
	} else {
		s.mu.Lock()
		delete(s.pendingResumePrompt, updated.ID)
		delete(s.pendingSubtaskPrompt, updated.ID)
		delete(s.pendingReattachMeta, updated.ID)
		delete(s.liveScreens, updated.ID)
		s.mu.Unlock()
		_ = s.store.SaveTaskScreen(ctx, updated.ID, "")
	}
	unlockPromote()
	unlockDispatch()
	s.PromoteQueue(ctx)
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return nil
}

// AbortTask stops a running/needs_me/paused task cleanly, killing its process tree and preserving workspace (§4.8 / G2).
func (s *Scheduler) AbortTask(ctx context.Context, taskID string) error {
	s.stopAdoptedWatcher(taskID)
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return errors.New("任务不存在")
	}
	s.mu.Lock()
	h := s.sessions[taskID]
	scr := s.liveScreens[taskID]
	rid := s.activeRunID[taskID]
	if rid == "" {
		rid = t.ActiveRunID
	}
	if rid != "" {
		s.abortedRuns[rid] = time.Now()
		delete(s.reattachRuns, rid)
	}
	delete(s.sessions, taskID)
	delete(s.activeRunID, taskID)
	delete(s.lastStepTouch, taskID)
	delete(s.pendingResumePrompt, taskID)
	delete(s.pendingSubtaskPrompt, taskID)
	delete(s.livePickerScreens, taskID)
	s.pruneDesktopTaskMapsLocked(taskID)
	if s.termBurstActive[taskID] {
		s.termBurstHotUntil[taskID] = time.Time{}
		s.termBurstUntil[taskID] = time.Time{}
		s.termBurstGen[taskID]++
		if wakeCh := s.termBurstWake[taskID]; wakeCh != nil {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		}
	} else {
		delete(s.liveScreens, taskID)
	}
	s.mu.Unlock()
	if scr != "" {
		_ = s.store.SaveTaskScreen(ctx, taskID, scr)
	}
	_ = s.store.IndexTaskScreenFTS(ctx, taskID)

	// Persist StatusCancelled BEFORE h.Abort() so late runner events during abort shutdown never race.
	_ = s.store.ResolveAllCheckpoints(ctx, taskID, "任务已中止")
	cancelledSnap, _ := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status == domain.StatusDone || cur.Status == domain.StatusArchived || cur.Status == domain.StatusCancelled {
			return false, nil
		}
		nowCancel := time.Now().UTC()
		freezeElapsed(cur, nowCancel)
		recordTerminalTransition(cur, domain.StatusCancelled, nowCancel)
		cur.Phase = "已取消"
		cur.NeedsMeSince = nil
		cur.Stalled = false
		cur.ShelvedUntil = nil
		cur.ScheduledDispatchAt = nil
		cur.ScheduledDispatch = nil
		return true, nil
	})
	if h != nil {
		_ = h.Abort()
	}
	s.releaseTaskLease(ctx, taskID)
	if cancelledSnap != nil {
		s.publishTaskRunProjection(ctx, *cancelledSnap, "", "")
	}
	s.closeDesktopSessionForTask(ctx, *t)
	// Use post-StatusCancelled subtask snapshot so any subtask appended right before AbortTask is never orphaned.
	subtasksToCheck := t.Subtasks
	if cancelledSnap != nil {
		subtasksToCheck = cancelledSnap.Subtasks
	}
	// Restore unfinished merged subtasks back to inbox so user never loses original cards,
	// and prune restored subtasks from the cancelled batch (archiving classic empty batches, or demoting host-promoted tasks).
	restoredIDs := map[string]bool{}
	for _, st := range subtasksToCheck {
		if st.IsHost || strings.TrimSpace(st.TaskID) == t.ID {
			continue
		}
		if !st.Done {
			_, _ = s.store.UpdateTask(ctx, st.TaskID, func(sub *domain.Task) (bool, error) {
				if sub.ParentBatchID == t.ID && sub.Status == domain.StatusArchived {
					sub.Status = domain.StatusInbox
					sub.ParentBatchID = ""
					restoredIDs[st.TaskID] = true
					return true, nil
				}
				return false, nil
			})
		}
	}
	if len(restoredIDs) > 0 {
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			hadHost := hasHostSubtask(cur.Subtasks, cur.ID)
			remaining := make([]domain.BatchSubtask, 0, len(cur.Subtasks))
			for _, ref := range cur.Subtasks {
				if !restoredIDs[ref.TaskID] {
					remaining = append(remaining, ref)
				}
			}
			if hadHost {
				if len(remaining) <= 1 {
					cur.Subtasks = nil
				} else {
					cur.Subtasks = remaining
				}
				return true, nil
			}
			cur.Subtasks = remaining
			if len(cur.Subtasks) == 0 {
				cur.Status = domain.StatusArchived
				cur.Phase = "已中止并拆解回待派发"
				cur.ManuallyArchived = true
			}
			return true, nil
		})
	}
	abortMsg := "任务已人工中止，子进程已终止，工作目录与中间产物已保留。"
	if t.StationID == domain.StationT3Code {
		abortMsg = "星舵已停止追踪并释放槽位（T3 Code 暂不支持外部强停生成；若桌面端仍在输出，可在 T3 Code 桌面端内点击停止）。"
	}
	_, _ = s.store.AppendStep(ctx, domain.StepEvent{
		TaskID: t.ID, RunID: t.ActiveRunID, Kind: "SYSTEM",
		Title: abortMsg,
	})
	s.PromoteQueue(ctx)
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	s.onTaskTerminalForAutomation(ctx, taskID, "failed", "", "任务已手动中止")
	return nil
}

// ResetTaskToInbox returns a dispatched/review/running/failed/cancelled/done task cleanly back to StatusInbox,
// stopping any running process tree, closing its associated desktop session (Orca/T3Code/Claude/Agy),
// and clearing stale session/screen/step state so the next dispatch starts completely fresh.
func (s *Scheduler) ResetTaskToInbox(ctx context.Context, taskID string) error {
	s.stopAdoptedWatcher(taskID)
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return errors.New("任务不存在")
	}
	if t.Status == domain.StatusArchived {
		return errors.New("已归档任务请通过「恢复到待派发」取消归档")
	}
	detachedParentBatchID := strings.TrimSpace(t.ParentBatchID)
	if detachedParentBatchID != "" {
		if par, _ := s.store.GetTask(ctx, detachedParentBatchID); par != nil && isActiveBatchStatus(par.Status) {
			return errors.New("该子任务当前归属于进行中的批处理任务，请操作对应的批处理主卡片")
		}
	}
	taskSnap := *t

	// For batch tasks, keep only child subtasks still bound to this batch so detached/independent cards are never duplicated.
	hasHost := hasHostSubtask(taskSnap.Subtasks, taskSnap.ID)
	var boundSubIDs map[string]bool
	if len(taskSnap.Subtasks) > 0 {
		boundSubIDs = map[string]bool{}
		for _, st := range taskSnap.Subtasks {
			if st.IsHost || strings.TrimSpace(st.TaskID) == taskSnap.ID {
				continue
			}
			sub, sErr := s.store.GetTask(ctx, st.TaskID)
			if sErr == nil && sub != nil && sub.ParentBatchID == taskSnap.ID {
				boundSubIDs[st.TaskID] = true
			}
		}
		if !hasHost && len(boundSubIDs) == 0 {
			return errors.New("该批处理的子任务均已拆解或独立完成，请直接派发原待办")
		}
	}

	s.mu.Lock()
	h := s.sessions[taskID]
	rid := s.activeRunID[taskID]
	if rid == "" {
		rid = t.ActiveRunID
	}
	if rid != "" {
		s.abortedRuns[rid] = time.Now()
		delete(s.reattachRuns, rid)
	}
	delete(s.sessions, taskID)
	delete(s.activeRunID, taskID)
	delete(s.lastStepTouch, taskID)
	delete(s.pendingResumePrompt, taskID)
	delete(s.pendingSubtaskPrompt, taskID)
	s.pruneDesktopTaskMapsLocked(taskID)
	delete(s.liveScreens, taskID)
	delete(s.termSyncPending, taskID)
	delete(s.termSyncDirty, taskID)
	if s.termBurstActive[taskID] {
		s.termBurstHotUntil[taskID] = time.Time{}
		s.termBurstUntil[taskID] = time.Time{}
		s.termBurstGen[taskID]++
		if wakeCh := s.termBurstWake[taskID]; wakeCh != nil {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		}
	}
	s.mu.Unlock()
	s.releaseTaskLease(ctx, taskID)

	var (
		postTxHasHost  bool
		postTxSubtasks []domain.BatchSubtask
	)
	if taskSnap.Status == domain.StatusQueued {
		s.promoteMu.Lock()
	}
	_, err = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		postTxHasHost = hasHostSubtask(cur.Subtasks, cur.ID)
		postTxSubtasks = append([]domain.BatchSubtask(nil), cur.Subtasks...)
		cur.Status = domain.StatusInbox
		cur.OwnerHostID = ""
		cur.OwnerHostName = ""
		cur.TargetHostID = ""
		cur.ManuallyArchived = false
		cur.QueueOrder = 0
		cur.ActiveRunID = ""
		cur.SessionID = ""
		cur.OrcaPaneKey = ""
		cur.OrcaSessionID = ""
		cur.OrcaWorktreeID = ""
		cur.OrcaResumeCmd = ""
		cur.Detachable = false
		cur.WorkspacePath = ""
		cur.BranchName = ""
		cur.Phase = ""
		cur.ElapsedSec = 0
		cur.StartedAt = nil
		cur.Stalled = false
		cur.LastOutputAt = nil
		cur.NeedsMeSince = nil
		cur.CompletedAt = nil
		cur.Summary = ""
		cur.VerifyResult = ""
		cur.Caveats = ""
		cur.ArtifactRef = ""
		cur.LastError = ""
		cur.ParentBatchID = ""
		cur.WritebackStatus = domain.WritebackNone
		cur.WritebackError = ""
		cur.WritebackKey = ""
		cur.WritebackDraft = ""
		cur.SourceChanged = false
		cur.SourceUpdateMsg = ""
		if cur.Source == domain.SourceLocal {
			cur.SourceStatusID = "inbox"
			cur.SourceStatus = "待派发"
		} else if cur.SourceStatus == "closed_at_source" {
			cur.SourceStatus = ""
		}
		cur.Files = nil
		cur.LiveScreen = ""
		if postTxHasHost {
			cur.Subtasks = nil
		} else if boundSubIDs != nil {
			kept := cur.Subtasks[:0]
			for _, ref := range cur.Subtasks {
				if boundSubIDs[ref.TaskID] {
					ref.Done = false
					kept = append(kept, ref)
				}
			}
			cur.Subtasks = kept
		}
		markReleaseBlockedLocked(cur, "任务已重置回待派发")
		return true, nil
	})
	if taskSnap.Status == domain.StatusQueued {
		s.promoteMu.Unlock()
	}
	if err != nil {
		if h != nil {
			_ = h.Abort()
		}
		return err
	}

	_ = s.store.ResolveAllCheckpoints(ctx, taskID, "已退回待派发并重置会话")
	_ = s.store.SaveTaskScreen(ctx, taskID, "")
	_ = s.store.ClearTaskSteps(ctx, taskID)
	_ = s.store.DeleteWritebackKeysForTask(ctx, taskID)

	// For host-promoted tasks reset back to inbox, detach and restore ALL non-host children from the post-tx snapshot
	// so concurrently appended subtasks are never orphaned.
	// For classic completed batch tasks reset back to inbox, re-archive bound child subtasks and clear writeback ledger.
	if postTxHasHost && len(postTxSubtasks) > 0 {
		for _, ref := range postTxSubtasks {
			if ref.IsHost || strings.TrimSpace(ref.TaskID) == taskSnap.ID {
				continue
			}
			subID := strings.TrimSpace(ref.TaskID)
			_ = s.store.DeleteWritebackKeysForTask(ctx, subID)
			_, _ = s.store.UpdateTask(ctx, subID, func(sub *domain.Task) (bool, error) {
				if sub.ParentBatchID != taskSnap.ID {
					return false, nil
				}
				sub.Status = domain.StatusInbox
				sub.ParentBatchID = ""
				sub.CompletedAt = nil
				sub.Phase = ""
				sub.ManuallyArchived = false
				sub.WritebackStatus = domain.WritebackNone
				sub.WritebackError = ""
				sub.WritebackKey = ""
				return true, nil
			})
		}
	} else if boundSubIDs != nil {
		// Restore any child concurrently appended to a classic batch right before UpdateTask so it is never orphaned.
		for _, ref := range postTxSubtasks {
			subID := strings.TrimSpace(ref.TaskID)
			if subID == "" || boundSubIDs[subID] {
				continue
			}
			_ = s.store.DeleteWritebackKeysForTask(ctx, subID)
			_, _ = s.store.UpdateTask(ctx, subID, func(sub *domain.Task) (bool, error) {
				if sub.ParentBatchID != taskSnap.ID {
					return false, nil
				}
				sub.Status = domain.StatusInbox
				sub.ParentBatchID = ""
				sub.CompletedAt = nil
				sub.Phase = ""
				sub.ManuallyArchived = false
				sub.WritebackStatus = domain.WritebackNone
				sub.WritebackError = ""
				sub.WritebackKey = ""
				return true, nil
			})
		}
		if taskSnap.Status == domain.StatusDone || taskSnap.Status == domain.StatusCancelled {
			for subID := range boundSubIDs {
				_ = s.store.DeleteWritebackKeysForTask(ctx, subID)
				_, _ = s.store.UpdateTask(ctx, subID, func(sub *domain.Task) (bool, error) {
					if sub.ParentBatchID == taskSnap.ID && (sub.Status == domain.StatusDone || sub.Status == domain.StatusCancelled) {
						sub.Status = domain.StatusArchived
						sub.CompletedAt = nil
						sub.Phase = ""
						sub.WritebackStatus = domain.WritebackNone
						sub.WritebackError = ""
						sub.WritebackKey = ""
						return true, nil
					}
					return false, nil
				})
			}
		}
	}

	if h != nil {
		_ = h.Abort()
	}
	s.closeDesktopSessionForTask(ctx, taskSnap)
	s.PromoteQueue(ctx)
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return nil
}

// WithdrawQueued returns a queued card back to inbox (restoring subtasks if merged batch) (§4.4 / B3).
func (s *Scheduler) WithdrawQueued(ctx context.Context, taskID string) error {
	s.promoteMu.Lock()
	var preSnap domain.Task
	t, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusQueued {
			return false, errors.New("仅排队中的任务支持撤回到待派发")
		}
		preSnap = *cur
		if len(cur.Subtasks) > 0 && !hasHostSubtask(cur.Subtasks, cur.ID) {
			cur.Status = domain.StatusArchived
			cur.ManuallyArchived = true
			cur.Phase = "已拆解撤回"
			cur.QueueOrder = 0
		} else {
			cur.Status = domain.StatusInbox
			cur.Phase = ""
			cur.QueueOrder = 0
			if hasHostSubtask(cur.Subtasks, cur.ID) {
				cur.Subtasks = nil
			}
		}
		cur.ActiveRunID = ""
		cur.SessionID = ""
		cur.OrcaPaneKey = ""
		cur.OrcaSessionID = ""
		cur.OrcaWorktreeID = ""
		cur.OrcaResumeCmd = ""
		cur.Detachable = false
		return true, nil
	})
	s.promoteMu.Unlock()
	if s.promotePending.Load() {
		s.PromoteQueue(ctx)
	}
	if err != nil {
		return err
	}
	if t == nil {
		return errors.New("任务不存在")
	}
	s.resetAutoReopenBackoff(taskID)
	s.clearReattachBackoff(taskID)
	s.mu.Lock()
	delete(s.pendingResumePrompt, taskID)
	delete(s.pendingSubtaskPrompt, taskID)
	delete(s.pendingReattachMeta, taskID)
	delete(s.liveScreens, taskID)
	s.mu.Unlock()
	if preSnap.SessionID != "" || preSnap.OrcaPaneKey != "" || preSnap.OrcaSessionID != "" {
		s.closeDesktopSessionForTask(ctx, preSnap)
	}
	if len(preSnap.Subtasks) > 0 {
		for _, st := range preSnap.Subtasks {
			if st.IsHost || strings.TrimSpace(st.TaskID) == preSnap.ID {
				continue
			}
			_, _ = s.store.UpdateTask(ctx, st.TaskID, func(sub *domain.Task) (bool, error) {
				if sub.ParentBatchID == preSnap.ID {
					sub.Status = domain.StatusInbox
					sub.ParentBatchID = ""
					return true, nil
				}
				return false, nil
			})
		}
	}
	s.emit("state:changed", nil)
	return nil
}

// ReorderQueue updates the queue_order of queued tasks (§4.4).
func (s *Scheduler) ReorderQueue(ctx context.Context, orderedIDs []string) error {
	for i, id := range orderedIDs {
		order := i + 1
		_, _ = s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusQueued {
				return false, nil
			}
			cur.QueueOrder = order
			return true, nil
		})
	}
	s.emit("state:changed", nil)
	return nil
}

func (s *Scheduler) archiveTaskQuiet(ctx context.Context, taskID string) error {
	var prevStatus domain.TaskStatus
	var archivedSubtasks []domain.BatchSubtask
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status == domain.StatusDone && (cur.WritebackStatus == domain.WritebackPending || cur.WritebackStatus == domain.WritebackFailed) {
			return false, errors.New("仅当回写成功或无需回写时允许归档")
		}
		if cur.Status.OccupiesSlot() {
			return false, errors.New("执行中或待处理的任务需先中止后才能归档")
		}
		if cur.Status == domain.StatusQueued {
			return false, errors.New("排队中的任务需先撤回队列后才能归档")
		}
		prevStatus = cur.Status
		archivedSubtasks = append([]domain.BatchSubtask(nil), cur.Subtasks...)
		cur.Status = domain.StatusArchived
		handedOffName := fallbackStr(strings.TrimSpace(cur.HandedOffTo), sources.ExtractHandedOffName(cur.SourceUpdateMsg))
		if handedOffName != "" {
			// Archiving a reassigned task moves it into「已转交」without setting ManuallyArchived,
			// so if the colleague later reassigns it back to us, sync automatically restores it to inbox.
			cur.HandedOffTo = handedOffName
			if cur.HandedOffAt == nil {
				hAt := time.Now().UTC()
				cur.HandedOffAt = &hAt
			}
			cur.ManuallyArchived = false
			cur.Phase = "已转交给 " + handedOffName
		} else {
			cur.ManuallyArchived = true
			switch strings.TrimSpace(cur.Phase) {
			case "待验收", "执行中", "排队中", "待确认", "等待拍板", "已暂停", "需要确认":
				cur.Phase = ""
			}
		}
		cur.Pinned = false
		cur.ShelvedUntil = nil
		cur.ScheduledDispatchAt = nil
		cur.ScheduledDispatch = nil
		if len(cur.Subtasks) > 0 && prevStatus != domain.StatusDone && prevStatus != domain.StatusCancelled {
			if hasHostSubtask(cur.Subtasks, cur.ID) {
				// Host-promoted task is the user's real task: demote cleanly instead of marking "已归档并拆解"
				// so the user can always unarchive it later while its appended children return to Inbox.
				cur.Subtasks = nil
			} else {
				cur.Phase = "已归档并拆解"
			}
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	if updated == nil {
		return errors.New("任务不存在")
	}
	s.mu.Lock()
	delete(s.lastStepTouch, taskID)
	delete(s.pendingResumePrompt, taskID)
	delete(s.pendingSubtaskPrompt, taskID)
	s.pruneDesktopTaskMapsLocked(taskID)
	delete(s.liveScreens, taskID)
	if s.termBurstActive[taskID] {
		s.termBurstHotUntil[taskID] = time.Time{}
		s.termBurstUntil[taskID] = time.Time{}
		s.termBurstGen[taskID]++
		if wakeCh := s.termBurstWake[taskID]; wakeCh != nil {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		}
	} else {
		delete(s.termBurstHotUntil, taskID)
		delete(s.termBurstUntil, taskID)
		delete(s.termBurstWake, taskID)
		delete(s.termBurstGen, taskID)
		delete(s.termBurstSID, taskID)
		delete(s.termSendMu, taskID)
	}
	s.clearTaskBlobHydrationState(taskID)
	s.mu.Unlock()
	s.closeDesktopSessionForTask(ctx, *updated)
	// Batch subtask handling on archive:
	// - Finished batch (done/cancelled): archive its done/cancelled subtasks together.
	// - Unfinished batch (inbox/review/failed): restore its hidden subtasks back to inbox so open tasks are never orphaned!
	isFinishedBatch := prevStatus == domain.StatusDone || prevStatus == domain.StatusCancelled
	for _, st := range archivedSubtasks {
		if st.IsHost || strings.TrimSpace(st.TaskID) == updated.ID {
			continue
		}
		_, _ = s.store.UpdateTask(ctx, st.TaskID, func(sub *domain.Task) (bool, error) {
			if sub.ParentBatchID != updated.ID {
				return false, nil
			}
			if isFinishedBatch {
				if sub.Status == domain.StatusDone || sub.Status == domain.StatusCancelled {
					sub.Status = domain.StatusArchived
					sub.ManuallyArchived = true
					sub.Pinned = false
					return true, nil
				}
				return false, nil
			}
			if sub.Status == domain.StatusArchived {
				sub.Status = domain.StatusInbox
				sub.ParentBatchID = ""
				sub.ManuallyArchived = false
				return true, nil
			}
			return false, nil
		})
	}
	_ = s.store.SaveTaskScreen(ctx, taskID, "")
	return nil
}

// ShelveTask moves any non-terminal task into StatusShelved, closes its live Orca/desktop session
// to free tabs & concurrency slots, and preserves resume command, terminal history, and summary
// so the user can restore or follow up seamlessly at any time.
func (s *Scheduler) ShelveTask(ctx context.Context, taskID string) (*domain.Task, error) {
	return s.ShelveTaskUntil(ctx, taskID, nil)
}

// ShelveTasks moves one or more tasks into StatusShelved in a single batch.
func (s *Scheduler) ShelveTasks(ctx context.Context, taskIDs []string) (int, error) {
	return s.ShelveTasksUntil(ctx, taskIDs, nil)
}

// UnshelveTask restores a shelved task back to review (default if it previously ran or has output)
// or inbox (if it came from inbox/queued or caller explicitly requested "inbox").
func (s *Scheduler) UnshelveTask(ctx context.Context, taskID, targetStatus string) (*domain.Task, error) {
	taskID = strings.TrimSpace(taskID)
	want := strings.ToLower(strings.TrimSpace(targetStatus))
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusShelved {
			return false, errors.New("仅已搁置的任务可恢复")
		}
		var nextStatus domain.TaskStatus
		var nextPhase string
		switch want {
		case string(domain.StatusInbox):
			nextStatus = domain.StatusInbox
			nextPhase = "待派发"
		case string(domain.StatusReview):
			nextStatus = domain.StatusReview
			nextPhase = "待验收"
		default:
			hasPriorRun := cur.StationID != "" || cur.Summary != "" || cur.OrcaResumeCmd != "" || cur.OrcaSessionID != "" || cur.SessionID != ""
			if cur.ShelvedFrom == domain.StatusFailed {
				nextStatus = domain.StatusInbox
				nextPhase = "待派发"
			} else if (cur.ShelvedFrom == domain.StatusInbox || cur.ShelvedFrom == domain.StatusQueued) && !hasPriorRun {
				nextStatus = domain.StatusInbox
				nextPhase = "待派发"
			} else if hasPriorRun {
				nextStatus = domain.StatusReview
				nextPhase = "待验收"
			} else {
				nextStatus = domain.StatusInbox
				nextPhase = "待派发"
			}
		}
		cur.Status = nextStatus
		cur.Phase = nextPhase
		cur.ShelvedFrom = ""
		cur.ShelvedAt = nil
		cur.ShelvedUntil = nil
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("任务不存在")
	}
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return updated, nil
}

// hasResumableHandle reports whether task t carries a live session handle or preserved Orca recovery identity
// (OrcaResumeCmd / OrcaSessionID / OrcaPaneKey) that can seamlessly resume or reopen its original session.
func hasResumableHandle(t *domain.Task, sid string) bool {
	if t == nil {
		return false
	}
	sid = strings.TrimSpace(sid)
	if sid == "" {
		sid = strings.TrimSpace(t.SessionID)
	}
	if t.StationID == domain.StationOrca && strings.HasPrefix(sid, "orca_session_id:") {
		return false
	}
	if sid != "" {
		return true
	}
	if t.StationID == domain.StationOrca {
		return strings.TrimSpace(t.OrcaResumeCmd) != "" ||
			strings.TrimSpace(t.OrcaSessionID) != "" ||
			strings.TrimSpace(t.OrcaPaneKey) != ""
	}
	return false
}

// recordTerminalTransition records the prior non-terminal status and exact completion/error timestamp
// whenever a task enters done / failed / cancelled so history stays reverse-chronological and can be reopened cleanly.
func recordTerminalTransition(cur *domain.Task, nextStatus domain.TaskStatus, at time.Time) {
	if cur == nil {
		return
	}
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}
	switch cur.Status {
	case domain.StatusDone, domain.StatusFailed, domain.StatusCancelled, domain.StatusArchived, "":
		// Already terminal or unset: preserve any previously captured EndedFrom.
	default:
		cur.EndedFrom = cur.Status
	}
	cur.Status = nextStatus
	ts := at
	cur.EndedAt = &ts
	cur.ManuallyReopened = false
	cur.ScheduledDispatchAt = nil
	cur.ScheduledDispatch = nil
	cur.ShelvedUntil = nil
	cur.ActiveCheckpoint = nil
	cur.QueuedMessages = nil
	cur.Stalled = false
	cur.NeedsMeSince = nil
	if nextStatus == domain.StatusDone && cur.CompletedAt == nil {
		doneTS := at
		cur.CompletedAt = &doneTS
	}
}

// resolveReopenTarget chooses the safest actionable status to restore a done/failed/cancelled task into.
func resolveReopenTarget(cur *domain.Task, targetStatus string) (domain.TaskStatus, string) {
	want := strings.ToLower(strings.TrimSpace(targetStatus))
	switch want {
	case string(domain.StatusReview):
		return domain.StatusReview, "已恢复 · 待验收"
	case string(domain.StatusInbox):
		return domain.StatusInbox, "待派发"
	case string(domain.StatusShelved):
		return domain.StatusShelved, "已搁置"
	}
	hasPriorRun := cur.StationID != "" || cur.Summary != "" || cur.OrcaResumeCmd != "" ||
		cur.OrcaSessionID != "" || cur.SessionID != "" || len(cur.Files) > 0
	switch cur.EndedFrom {
	case domain.StatusReview, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused:
		return domain.StatusReview, "已恢复 · 待验收"
	case domain.StatusShelved:
		return domain.StatusShelved, "已搁置"
	case domain.StatusInbox, domain.StatusQueued:
		if hasPriorRun {
			return domain.StatusReview, "已恢复 · 待验收"
		}
		return domain.StatusInbox, "待派发"
	default:
		if hasPriorRun {
			return domain.StatusReview, "已恢复 · 待验收"
		}
		return domain.StatusInbox, "待派发"
	}
}

func isActiveBatchStatus(st domain.TaskStatus) bool {
	switch st {
	case domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview, domain.StatusShelved:
		return true
	default:
		return false
	}
}

// ReopenTask restores a done, failed, or cancelled task back to its previous actionable status
// (defaulting to StatusReview when prior work/session exists, or StatusInbox otherwise) while preserving
// session metadata, diffs, terminal history, and summary so the user can continue reviewing or reworking it.
func (s *Scheduler) ReopenTask(ctx context.Context, taskID, targetStatus string) (*domain.Task, error) {
	taskID = strings.TrimSpace(taskID)
	pre, err := s.store.GetTask(ctx, taskID)
	if err != nil || pre == nil {
		return nil, errors.New("任务不存在")
	}
	detachedParentBatchID := strings.TrimSpace(pre.ParentBatchID)
	if detachedParentBatchID != "" {
		if par, _ := s.store.GetTask(ctx, detachedParentBatchID); par != nil && isActiveBatchStatus(par.Status) {
			return nil, errors.New("该子任务当前归属于进行中的批处理任务，请操作对应的批处理主卡片")
		}
	}
	var (
		prevStatus   domain.TaskStatus
		chosenStatus domain.TaskStatus
	)
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		isSplitReviewBack := cur.Status == domain.StatusReview && len(cur.SplitChildren) > 0 && strings.EqualFold(strings.TrimSpace(targetStatus), string(domain.StatusInbox))
		if !isSplitReviewBack && cur.Status != domain.StatusDone && cur.Status != domain.StatusFailed && cur.Status != domain.StatusCancelled {
			return false, errors.New("仅已完成、失败或已取消的任务支持回到上一状态")
		}
		if cur.Phase == "已拆解撤回" || cur.Phase == "已中止并拆解回待派发" || cur.Phase == "已归档并拆解" {
			return false, errors.New("该批处理已拆解并恢复子任务，不支持恢复旧批次卡片（请直接派发原待办）")
		}
		prevStatus = cur.Status
		effTarget := targetStatus
		if detachedParentBatchID != "" && strings.TrimSpace(effTarget) == "" {
			// Single child detached from an already-finished batch lands cleanly in inbox so the user can re-dispatch it independently.
			effTarget = string(domain.StatusInbox)
		}
		nextStatus, nextPhase := resolveReopenTarget(cur, effTarget)
		if isSplitReviewBack {
			nextStatus = domain.StatusInbox
			nextPhase = "拆分追踪中"
			cur.SplitReadyPrompted = true
		}
		chosenStatus = nextStatus
		cur.Status = nextStatus
		cur.Phase = nextPhase
		if detachedParentBatchID != "" {
			cur.ParentBatchID = ""
		}
		cur.CompletedAt = nil
		cur.EndedAt = nil
		cur.EndedFrom = ""
		cur.LastError = ""
		cur.Stalled = false
		cur.NeedsMeSince = nil
		cur.WritebackStatus = domain.WritebackNone
		cur.WritebackError = ""
		cur.WritebackKey = ""
		cur.ManuallyReopened = true
		if nextStatus == domain.StatusShelved {
			nowS := time.Now().UTC()
			cur.ShelvedAt = &nowS
			hasPriorRun := cur.StationID != "" || cur.Summary != "" || cur.OrcaResumeCmd != "" ||
				cur.OrcaSessionID != "" || cur.SessionID != "" || len(cur.Files) > 0
			if hasPriorRun {
				cur.ShelvedFrom = domain.StatusReview
			} else {
				cur.ShelvedFrom = domain.StatusInbox
			}
		} else {
			cur.ShelvedAt = nil
			cur.ShelvedUntil = nil
			cur.ShelvedFrom = ""
		}
		for i := range cur.Subtasks {
			cur.Subtasks[i].Done = false
		}
		if cur.Source == domain.SourceLocal {
			cur.SourceStatusID = "inbox"
			cur.SourceStatus = "待处理"
		}
		markReleaseBlockedLocked(cur, "任务已从已完成/异常恢复待继续处理")
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("任务不存在")
	}
	if prevStatus == domain.StatusDone || prevStatus == domain.StatusCancelled {
		// Clear stale writeback ledger so re-closing a reopened task writes back cleanly to Yunxiao/Dida.
		_ = s.store.DeleteWritebackKeysForTask(ctx, updated.ID)
	}
	if detachedParentBatchID != "" {
		// Clear stale writeback ledger so completing this independently reopened task again writes back cleanly.
		_ = s.store.DeleteWritebackKeysForTask(ctx, updated.ID)
		// If the old completed batch is still staged in pending_prod, flag it blocked so release stays honest.
		_, _ = s.store.UpdateTask(ctx, detachedParentBatchID, func(par *domain.Task) (bool, error) {
			changed := false
			for i := range par.Subtasks {
				if strings.TrimSpace(par.Subtasks[i].TaskID) == updated.ID && par.Subtasks[i].Done {
					par.Subtasks[i].Done = false
					changed = true
				}
			}
			if par.Release != nil && par.Release.Stage == domain.ReleaseStagePendingProd && !par.Release.Blocked {
				markReleaseBlockedLocked(par, fmt.Sprintf("子任务「%s」已单独恢复重做", updated.Title))
				changed = true
			}
			return changed, nil
		})
	}
	// Revert bound batch child subtasks back to archived (with cleared writeback ledger) so re-accepting writes back
	// and aborting/archiving this reopened batch restores child tasks cleanly to inbox instead of stranding them in done.
	if (prevStatus == domain.StatusDone || prevStatus == domain.StatusCancelled) && len(updated.Subtasks) > 0 {
		_ = s.store.DeleteWritebackKeysForTask(ctx, updated.ID)
		for _, st := range updated.Subtasks {
			if st.IsHost || strings.TrimSpace(st.TaskID) == updated.ID {
				continue
			}
			_ = s.store.DeleteWritebackKeysForTask(ctx, st.TaskID)
			_, _ = s.store.UpdateTask(ctx, st.TaskID, func(sub *domain.Task) (bool, error) {
				if sub.ParentBatchID != updated.ID {
					return false, nil
				}
				sub.Status = domain.StatusArchived
				sub.CompletedAt = nil
				sub.EndedAt = nil
				sub.EndedFrom = ""
				sub.WritebackStatus = domain.WritebackNone
				sub.WritebackError = ""
				sub.WritebackKey = ""
				return true, nil
			})
		}
	}
	s.resetAutoReopenBackoff(updated.ID)
	s.clearReattachBackoff(updated.ID)
	prevLbl := "已完成"
	if prevStatus == domain.StatusFailed {
		prevLbl = "异常失败"
	} else if prevStatus == domain.StatusCancelled {
		prevLbl = "已取消"
	}
	nextLbl := "待验收"
	if chosenStatus == domain.StatusInbox {
		nextLbl = "待派发"
	} else if chosenStatus == domain.StatusShelved {
		nextLbl = "搁置"
	}
	_, _ = s.store.AppendStep(ctx, domain.StepEvent{
		TaskID: updated.ID,
		RunID:  "reopen",
		Kind:   "SYSTEM",
		Title:  fmt.Sprintf("已从「%s」恢复至「%s」，保留上下文可继续处理。", prevLbl, nextLbl),
	})
	if prevStatus == domain.StatusDone || prevStatus == domain.StatusCancelled {
		go s.notifySplitParentsOnChildReopened(context.Background(), updated.ID, updated.ExternalID, updated.SourceStatus)
	}
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return updated, nil
}

// ArchiveTask archives a done/failed/cancelled task, enforcing writeback guard (§4.7).
func (s *Scheduler) ArchiveTask(ctx context.Context, taskID string) error {
	if err := s.archiveTaskQuiet(ctx, taskID); err != nil {
		return err
	}
	s.DismissSplitJob(taskID)
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return nil
}

// ArchiveAllHistory archives all eligible done/failed/cancelled tasks in one batch,
// skipping tasks whose remote writeback is still pending or failed.
func (s *Scheduler) ArchiveAllHistory(ctx context.Context) (int, error) {
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, t := range tasks {
		if t.Status != domain.StatusDone && t.Status != domain.StatusFailed && t.Status != domain.StatusCancelled {
			continue
		}
		if t.Status == domain.StatusDone && (t.WritebackStatus == domain.WritebackPending || t.WritebackStatus == domain.WritebackFailed) {
			continue
		}
		if isPendingProdRelease(t) || t.Starred {
			continue
		}
		if err := s.archiveTaskQuiet(ctx, t.ID); err == nil {
			s.DismissSplitJob(t.ID)
			count++
		}
	}
	if count > 0 {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	return count, nil
}

// deleteTaskCore atomically validates and deletes a single non-running, non-queued task from local storage,
// cleans up runtime caches/sessions/stored attachments, and rescues unfinished batch subtasks.
// Cross-task dependency & split-parent cleanup is performed once per call/batch by cleanupReferencesAfterDelete.
func (s *Scheduler) deleteTaskCore(ctx context.Context, taskID string) (*domain.Task, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("缺少任务 ID")
	}
	// Pre-check active parent batch membership before entering single-writer SQLite tx (reads use readDB).
	if pre, err := s.store.GetTask(ctx, taskID); err != nil {
		return nil, err
	} else if pre == nil {
		return nil, errors.New("任务不存在")
	} else if pb := strings.TrimSpace(pre.ParentBatchID); pb != "" {
		if parent, pErr := s.store.GetTask(ctx, pb); pErr == nil && parent != nil &&
			parent.Status != domain.StatusDone && parent.Status != domain.StatusCancelled && parent.Status != domain.StatusArchived {
			return nil, errors.New("该子任务归属于进行中的批处理任务，请先从批处理中移出后再删除")
		}
	}

	deleted, attPaths, err := s.store.DeleteTask(ctx, taskID, true, func(cur *domain.Task) error {
		if cur.Status.OccupiesSlot() {
			return errors.New("任务正在执行中，请先中止后再删除")
		}
		if cur.Status == domain.StatusQueued {
			return errors.New("任务正在排队中，请先撤回队列后再删除")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if deleted == nil {
		return nil, errors.New("任务不存在")
	}

	s.mu.Lock()
	delete(s.lastStepTouch, taskID)
	delete(s.pendingResumePrompt, taskID)
	delete(s.pendingSubtaskPrompt, taskID)
	s.pruneDesktopTaskMapsLocked(taskID)
	delete(s.liveScreens, taskID)
	if s.termBurstActive[taskID] {
		s.termBurstHotUntil[taskID] = time.Time{}
		s.termBurstUntil[taskID] = time.Time{}
		s.termBurstGen[taskID]++
		if wakeCh := s.termBurstWake[taskID]; wakeCh != nil {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		}
	} else {
		delete(s.termBurstHotUntil, taskID)
		delete(s.termBurstUntil, taskID)
		delete(s.termBurstWake, taskID)
		delete(s.termBurstGen, taskID)
		delete(s.termBurstSID, taskID)
		delete(s.termSendMu, taskID)
	}
	s.clearTaskBlobHydrationState(taskID)
	s.mu.Unlock()

	s.closeDesktopSessionForTask(ctx, *deleted)

	// Best-effort removal of locally staged attachment files belonging exclusively to this task.
	if rootDir := strings.TrimSpace(s.store.RootDir()); rootDir != "" && len(attPaths) > 0 {
		attRoot := filepath.Clean(filepath.Join(rootDir, "attachments")) + string(filepath.Separator)
		for _, ap := range attPaths {
			cleaned := filepath.Clean(strings.TrimSpace(ap))
			if strings.HasPrefix(strings.ToLower(cleaned), strings.ToLower(attRoot)) {
				_ = os.Remove(cleaned)
			}
		}
		taskAttDir := filepath.Clean(filepath.Join(rootDir, "attachments", taskID))
		if strings.HasPrefix(strings.ToLower(taskAttDir), strings.ToLower(attRoot)) {
			_ = os.RemoveAll(taskAttDir)
		}
	}

	// Rescue hidden subtasks of an unfinished batch parent so real user tasks are never orphaned,
	// and clear dangling ParentBatchID on any surviving children of a finished batch.
	isFinishedBatch := deleted.Status == domain.StatusDone || deleted.Status == domain.StatusCancelled
	for _, st := range deleted.Subtasks {
		if st.IsHost || strings.TrimSpace(st.TaskID) == "" || strings.TrimSpace(st.TaskID) == deleted.ID {
			continue
		}
		_, _ = s.store.UpdateTask(ctx, st.TaskID, func(sub *domain.Task) (bool, error) {
			if sub.ParentBatchID != deleted.ID {
				return false, nil
			}
			sub.ParentBatchID = ""
			if !isFinishedBatch && sub.Status == domain.StatusArchived {
				sub.Status = domain.StatusInbox
				sub.ManuallyArchived = false
			}
			return true, nil
		})
	}

	// If deleted task belonged to a finished/archived parent batch, prune its Subtasks entry.
	if pb := strings.TrimSpace(deleted.ParentBatchID); pb != "" {
		_, _ = s.store.UpdateTask(ctx, pb, func(parent *domain.Task) (bool, error) {
			if len(parent.Subtasks) == 0 {
				return false, nil
			}
			kept := make([]domain.BatchSubtask, 0, len(parent.Subtasks))
			changed := false
			for _, st := range parent.Subtasks {
				if strings.TrimSpace(st.TaskID) == deleted.ID {
					changed = true
					continue
				}
				kept = append(kept, st)
			}
			if !changed {
				return false, nil
			}
			parent.Subtasks = kept
			return true, nil
		})
	}

	return deleted, nil
}

// cleanupReferencesAfterDelete performs a single O(M) scan across remaining tasks to clear dependencies
// and detach split-parent child records pointing to any deleted task in the batch.
func (s *Scheduler) cleanupReferencesAfterDelete(ctx context.Context, deletedTasks []*domain.Task) {
	if len(deletedTasks) == 0 {
		return
	}
	deletedSet := make(map[string]struct{}, len(deletedTasks))
	hasDingTalk := false
	for _, dt := range deletedTasks {
		if dt == nil || dt.ID == "" {
			continue
		}
		deletedSet[dt.ID] = struct{}{}
		s.DismissSplitJob(dt.ID)
		if dt.Source == domain.SourceDingTalkDida || dt.DingTalkAnchor != "" {
			hasDingTalk = true
		}
	}
	if hasDingTalk && s.dtWorker != nil {
		s.dtWorker.invalidateCaches()
	}
	allTasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	reEvalParents := make([]string, 0)
	for _, other := range allTasks {
		if _, isDel := deletedSet[other.ID]; isDel {
			continue
		}
		_, needDepClear := deletedSet[strings.TrimSpace(other.DependsOnTaskID)]
		needSplitFix := false
		for _, ch := range other.SplitChildren {
			if _, hit := deletedSet[strings.TrimSpace(ch.LocalTaskID)]; hit {
				needSplitFix = true
				break
			}
		}
		needRelSrcFix := false
		if other.Release != nil && len(other.Release.SourceTaskIDs) > 0 {
			for _, sid := range other.Release.SourceTaskIDs {
				if _, hit := deletedSet[strings.TrimSpace(sid)]; hit {
					needRelSrcFix = true
					break
				}
			}
		}
		if !needDepClear && !needSplitFix && !needRelSrcFix {
			continue
		}
		reEval := false
		_, _ = s.store.UpdateTask(ctx, other.ID, func(cur *domain.Task) (bool, error) {
			changed := false
			if _, hit := deletedSet[strings.TrimSpace(cur.DependsOnTaskID)]; hit {
				cur.DependsOnTaskID = ""
				cur.AutoDispatchOnDep = false
				changed = true
			}
			if cur.Release != nil && len(cur.Release.SourceTaskIDs) > 0 {
				keptSrc := make([]string, 0, len(cur.Release.SourceTaskIDs))
				srcChanged := false
				for _, sid := range cur.Release.SourceTaskIDs {
					if _, hit := deletedSet[strings.TrimSpace(sid)]; hit {
						srcChanged = true
						continue
					}
					keptSrc = append(keptSrc, sid)
				}
				if srcChanged {
					cur.Release.SourceTaskIDs = keptSrc
					changed = true
				}
			}
			if len(cur.SplitChildren) > 0 {
				next := make([]domain.SplitChildRecord, 0, len(cur.SplitChildren))
				splitChanged := false
				for _, ch := range cur.SplitChildren {
					if _, hit := deletedSet[strings.TrimSpace(ch.LocalTaskID)]; hit {
						splitChanged = true
						changed = true
						reEval = true
						if strings.TrimSpace(ch.YunxiaoID) == "" {
							// Pure local split child: remove obsolete record entirely.
							continue
						}
						ch.LocalTaskID = ""
					}
					next = append(next, ch)
				}
				if splitChanged {
					cur.SplitChildren = next
					if len(next) == 0 && cur.SplitReadyPrompted {
						cur.SplitReadyPrompted = false
						if cur.Status == domain.StatusReview && !hasParentAgentWork(cur) {
							cur.Status = domain.StatusInbox
							cur.Phase = "待派发"
						}
					}
				}
			}
			return changed, nil
		})
		if reEval {
			reEvalParents = append(reEvalParents, other.ID)
		}
	}
	for _, pid := range reEvalParents {
		s.EvaluateSplitParentCompletion(ctx, pid)
	}
}

// DeleteTask permanently deletes a task from StarHelm local storage and records a sync tombstone for external tasks.
func (s *Scheduler) DeleteTask(ctx context.Context, taskID string) error {
	_, _, err := s.DeleteTaskWithOptions(ctx, taskID, false)
	return err
}

// DeleteTaskWithOptions deletes a task locally and, when syncRemote is true, best-effort deletes supported remote tasks (Dida365).
func (s *Scheduler) DeleteTaskWithOptions(ctx context.Context, taskID string, syncRemote bool) (bool, string, error) {
	deleted, err := s.deleteTaskCore(ctx, taskID)
	if err != nil {
		return false, "", err
	}
	s.cleanupReferencesAfterDelete(ctx, []*domain.Task{deleted})
	remoteSynced := false
	remoteWarn := ""
	if syncRemote && s.syncer != nil && deleted != nil {
		if cfg, cfgErr := s.store.LoadSettings(ctx); cfgErr == nil {
			if ok, rErr := s.syncer.DeleteRemoteTask(ctx, cfg, *deleted); rErr != nil {
				remoteWarn = rErr.Error()
			} else if ok {
				remoteSynced = true
			}
		}
	}
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return remoteSynced, remoteWarn, nil
}

// DeleteTasks deletes multiple tasks in one batch, returning how many succeeded and per-item failure reasons.
func (s *Scheduler) DeleteTasks(ctx context.Context, taskIDs []string) (int, []string, error) {
	deleted, _, errs, err := s.DeleteTasksWithOptions(ctx, taskIDs, false)
	return deleted, errs, err
}

// DeleteTasksWithOptions deletes multiple tasks in one batch, optionally syncing Dida365 remote deletions.
func (s *Scheduler) DeleteTasksWithOptions(ctx context.Context, taskIDs []string, syncRemote bool) (int, int, []string, error) {
	if len(taskIDs) == 0 {
		return 0, 0, nil, errors.New("未选择要删除的任务")
	}
	seen := make(map[string]struct{}, len(taskIDs))
	deletedTasks := make([]*domain.Task, 0, len(taskIDs))
	var errs []string
	for _, raw := range taskIDs {
		tid := strings.TrimSpace(raw)
		if tid == "" {
			continue
		}
		if _, dup := seen[tid]; dup {
			continue
		}
		seen[tid] = struct{}{}
		if dt, err := s.deleteTaskCore(ctx, tid); err != nil {
			errs = append(errs, err.Error())
		} else if dt != nil {
			deletedTasks = append(deletedTasks, dt)
		}
	}
	remoteSyncedCnt := 0
	if len(deletedTasks) > 0 {
		s.cleanupReferencesAfterDelete(ctx, deletedTasks)
		if syncRemote && s.syncer != nil {
			if cfg, cfgErr := s.store.LoadSettings(ctx); cfgErr == nil {
				for _, dt := range deletedTasks {
					if ok, rErr := s.syncer.DeleteRemoteTask(ctx, cfg, *dt); rErr != nil {
						errs = append(errs, fmt.Sprintf("%s: %v", dt.Title, rErr))
					} else if ok {
						remoteSyncedCnt++
					}
				}
			}
		}
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	if len(deletedTasks) == 0 && len(errs) > 0 {
		return 0, 0, errs, errors.New(errs[0])
	}
	return len(deletedTasks), remoteSyncedCnt, errs, nil
}

// UnarchiveTask restores an archived task back to inbox (default) or done.
func (s *Scheduler) UnarchiveTask(ctx context.Context, taskID, targetStatus string) error {
	pre, pErr := s.store.GetTask(ctx, taskID)
	if pErr != nil || pre == nil {
		return errors.New("任务不存在")
	}
	if strings.TrimSpace(pre.ParentBatchID) != "" {
		if parent, parErr := s.store.GetTask(ctx, pre.ParentBatchID); parErr == nil && parent != nil &&
			parent.Status != domain.StatusDone && parent.Status != domain.StatusCancelled && parent.Status != domain.StatusArchived {
			return errors.New("该子任务所属的批处理任务仍在进行中，请直接操作批处理主卡片")
		}
	}
	target := domain.StatusInbox
	phase := "待派发"
	if strings.EqualFold(strings.TrimSpace(targetStatus), string(domain.StatusDone)) {
		target = domain.StatusDone
		phase = "已完成"
	}
	var unarchivedHostSubs []domain.BatchSubtask
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusArchived {
			return false, errors.New("仅已归档的任务可取消归档")
		}
		if cur.Phase == "已拆解撤回" || cur.Phase == "已中止并拆解回待派发" || cur.Phase == "已归档并拆解" {
			return false, errors.New("该批处理已拆解并恢复子任务，不支持恢复旧批次卡片（请直接派发原待办）")
		}
		cur.Status = target
		cur.ManuallyArchived = false
		cur.Phase = phase
		if target == domain.StatusInbox {
			cur.HandedOffTo = ""
			cur.HandedOffToID = ""
			cur.HandedOffAt = nil
			if strings.Contains(cur.SourceUpdateMsg, "已转派") {
				cur.SourceChanged = false
				cur.SourceUpdateMsg = ""
			}
			cur.CompletedAt = nil
			cur.ParentBatchID = ""
			cur.ActiveRunID = ""
			cur.SessionID = ""
			cur.OrcaPaneKey = ""
			cur.OrcaSessionID = ""
			cur.OrcaWorktreeID = ""
			cur.OrcaResumeCmd = ""
			cur.Detachable = false
			cur.WorkspacePath = ""
			cur.BranchName = ""
			cur.Summary = ""
			cur.VerifyResult = ""
			cur.Caveats = ""
			cur.LastError = ""
			cur.Files = nil
			cur.LiveScreen = ""
			cur.ElapsedSec = 0
			cur.WritebackStatus = domain.WritebackNone
			cur.WritebackError = ""
			cur.WritebackKey = ""
			if hasHostSubtask(cur.Subtasks, cur.ID) {
				unarchivedHostSubs = append([]domain.BatchSubtask(nil), cur.Subtasks...)
				cur.Subtasks = nil
			} else {
				for i := range cur.Subtasks {
					cur.Subtasks[i].Done = false
				}
			}
			if cur.Source == domain.SourceLocal {
				cur.SourceStatusID = "inbox"
				cur.SourceStatus = "待派发"
			}
			markReleaseBlockedLocked(cur, "任务已从归档恢复待派发")
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	if updated == nil {
		return errors.New("任务不存在")
	}
	if target == domain.StatusInbox {
		_ = s.store.SaveTaskScreen(ctx, taskID, "")
		_ = s.store.DeleteWritebackKeysForTask(ctx, taskID)
		if len(unarchivedHostSubs) > 0 {
			for _, st := range unarchivedHostSubs {
				if st.IsHost || strings.TrimSpace(st.TaskID) == updated.ID {
					continue
				}
				_ = s.store.DeleteWritebackKeysForTask(ctx, st.TaskID)
				_, _ = s.store.UpdateTask(ctx, st.TaskID, func(sub *domain.Task) (bool, error) {
					if sub.ParentBatchID != updated.ID {
						return false, nil
					}
					sub.Status = domain.StatusInbox
					sub.ParentBatchID = ""
					sub.CompletedAt = nil
					sub.Phase = ""
					sub.ManuallyArchived = false
					sub.WritebackStatus = domain.WritebackNone
					sub.WritebackError = ""
					sub.WritebackKey = ""
					return true, nil
				})
			}
		} else {
			for _, st := range updated.Subtasks {
				if st.IsHost || strings.TrimSpace(st.TaskID) == updated.ID {
					continue
				}
				_ = s.store.DeleteWritebackKeysForTask(ctx, st.TaskID)
				_, _ = s.store.UpdateTask(ctx, st.TaskID, func(sub *domain.Task) (bool, error) {
					if sub.ParentBatchID != updated.ID {
						return false, nil
					}
					sub.Status = domain.StatusArchived
					sub.CompletedAt = nil
					sub.EndedAt = nil
					sub.EndedFrom = ""
					sub.WritebackStatus = domain.WritebackNone
					sub.WritebackError = ""
					sub.WritebackKey = ""
					return true, nil
				})
			}
		}
	}
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return nil
}

// AutoArchiveStaleHistory automatically archives finished/failed/cancelled tasks older than cfg.AutoArchiveDays.
func (s *Scheduler) AutoArchiveStaleHistory(ctx context.Context, now time.Time) int {
	if !s.tryAcquireSyncLease(ctx, "worker:auto_archive", 5*time.Minute) {
		return 0
	}
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil || cfg.AutoArchiveDays <= 0 {
		return 0
	}
	cutoff := now.Add(-time.Duration(cfg.AutoArchiveDays) * 24 * time.Hour)
	tasks, err := listStaleTerminalTasksFast(ctx, s.store, cutoff)
	if err != nil {
		return 0
	}
	archived := 0
	for _, t := range tasks {
		if t.Status != domain.StatusDone && t.Status != domain.StatusFailed && t.Status != domain.StatusCancelled {
			continue
		}
		if t.Status == domain.StatusDone && (t.WritebackStatus == domain.WritebackPending || t.WritebackStatus == domain.WritebackFailed) {
			continue
		}
		if isPendingProdRelease(t) || t.Starred {
			continue
		}
		refTime := t.UpdatedAt
		if t.CompletedAt != nil && !t.CompletedAt.IsZero() {
			refTime = *t.CompletedAt
		}
		if refTime.IsZero() || !refTime.Before(cutoff) {
			continue
		}
		if err := s.archiveTaskQuiet(ctx, t.ID); err == nil {
			archived++
		}
	}
	if archived > 0 {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	return archived
}

// SetTaskPinned toggles or sets the pinned state of a task so it stays at the top of its sidebar group.
func (s *Scheduler) SetTaskPinned(ctx context.Context, taskID string, pinned *bool) (bool, error) {
	var nextVal bool
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if pinned != nil {
			nextVal = *pinned
		} else {
			nextVal = !cur.Pinned
		}
		cur.Pinned = nextVal
		return true, nil
	})
	if err != nil {
		return false, err
	}
	if updated == nil {
		return false, errors.New("任务不存在")
	}
	s.emit("state:changed", nil)
	return nextVal, nil
}

// SetTaskStarred toggles or sets the starred/favorited state of any task (any status, including done/shelved/archived)
// so it is grouped exclusively under the sidebar's "收藏" section until unstarred.
func (s *Scheduler) SetTaskStarred(ctx context.Context, taskID string, starred *bool) (bool, error) {
	var nextVal bool
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if starred != nil {
			nextVal = *starred
		} else {
			nextVal = !cur.Starred
		}
		cur.Starred = nextVal
		return true, nil
	})
	if err != nil {
		return false, err
	}
	if updated == nil {
		return false, errors.New("任务不存在")
	}
	s.emit("state:changed", nil)
	return nextVal, nil
}

// BuildQuitPlan classifies active tasks into detachable vs non-detachable for the 3-way quit dialog (§5.1 / H2).
func (s *Scheduler) BuildQuitPlan(ctx context.Context) domain.QuitPlan {
	tasks, _ := s.store.ListTasksLight(ctx)
	var plan domain.QuitPlan
	for _, t := range tasks {
		if s.isOwnedByOtherHost(t.OwnerHostID) {
			continue
		}
		if !t.Status.OccupiesSlot() {
			continue
		}
		plan.ActiveCount++
		if t.Detachable && t.SessionID != "" {
			plan.DetachableTasks = append(plan.DetachableTasks, t)
		} else {
			plan.BlockingTasks = append(plan.BlockingTasks, t)
		}
	}
	return plan
}

// PrepareQuit executes the chosen quit policy:
//   - External desktop sessions (Orca / T3, Detachable==true): when keepDetachable=true, detach without closing them.
//   - StarHelm-managed local PTYs (NativePTYHandle): ALWAYS gracefully shut down the child process tree (saving SessionID
//     & final terminal screen) so zero zombie processes remain; when keepDetachable=true, active tasks pause as "重启待续接"
//     so they auto-resume on next launch.
func (s *Scheduler) PrepareQuit(ctx context.Context, keepDetachable bool) {
	if !s.quitting.CompareAndSwap(false, true) {
		return
	}
	s.quitKeepDetachable.Store(keepDetachable)
	s.dtWorker.Stop()
	now := time.Now()
	s.mu.Lock()
	allSessions := make(map[string]agents.SessionHandle, len(s.sessions))
	for k, v := range s.sessions {
		allSessions[k] = v
	}
	allManagedPTYs := make(map[string]agents.NativePTYHandle, len(s.livePTYs))
	for k, v := range s.livePTYs {
		allManagedPTYs[k] = v
	}
	allScreens := make(map[string]string, len(s.liveScreens))
	for k, v := range s.liveScreens {
		if v != "" {
			allScreens[k] = v
		}
	}
	if !keepDetachable {
		for _, rid := range s.activeRunID {
			if rid != "" {
				s.abortedRuns[rid] = now
			}
		}
	}
	s.sessions = map[string]agents.SessionHandle{}
	s.livePTYs = map[string]agents.NativePTYHandle{}
	s.livePTYStation = map[string]domain.StationID{}
	s.livePTYFingerprint = map[string]string{}
	s.livePTYOrder = nil
	s.activeRunID = map[string]string{}
	adoptedCancels := make([]context.CancelFunc, 0, len(s.adoptedWatchCancels))
	for _, ent := range s.adoptedWatchCancels {
		if ent.cancel != nil {
			adoptedCancels = append(adoptedCancels, ent.cancel)
		}
	}
	s.adoptedWatchCancels = map[string]adoptedWatchEntry{}
	s.mu.Unlock()
	for _, cancel := range adoptedCancels {
		cancel()
	}
	s.mu.Lock()
	s.lastStepTouch = map[string]time.Time{}
	s.pendingResumePrompt = map[string]string{}
	s.pendingSubtaskPrompt = map[string]string{}
	s.suppressAutoDrainUntil = map[string]time.Time{}
	s.mu.Unlock()

	for tid, ptyH := range allManagedPTYs {
		if plain := ptyH.PlainScreen(); plain != "" {
			allScreens[tid] = plain
		}
	}
	for tid, scr := range allScreens {
		_ = s.store.SaveTaskScreen(ctx, tid, scr)
		_ = s.store.IndexTaskScreenFTS(ctx, tid)
	}

	handled := map[string]bool{}
	ptyStopped := map[string]bool{}
	var abortWG sync.WaitGroup
	for taskID, h := range allSessions {
		handled[taskID] = true
		if keepDetachable && h.Detachable() && h.SessionID() != "" {
			// Orca / T3 external desktop sessions stay alive in background untouched!
			_ = h.Detach()
			continue
		}
		tid, handle := taskID, h
		ptyH, isManagedPTY := handle.(agents.NativePTYHandle)
		if isManagedPTY {
			ptyStopped[tid] = true
		}
		abortWG.Add(1)
		go func() {
			defer abortWG.Done()
			if isManagedPTY {
				_ = ptyH.GracefulQuit()
			} else {
				_ = handle.Abort()
			}
		}()
		cancelledAuto := false
		_, _ = s.store.UpdateTask(ctx, tid, func(t *domain.Task) (bool, error) {
			if !t.Status.OccupiesSlot() {
				return false, nil
			}
			freezeElapsed(t, time.Now().UTC())
			resumableSID := strings.TrimSpace(handle.SessionID())
			if resumableSID == "" {
				resumableSID = strings.TrimSpace(t.SessionID)
			}
			if keepDetachable && isManagedPTY && resumableSID != "" && !isAutomationTaskID(tid) {
				// Preserve SessionID & pause cleanly so user can --resume on next StarHelm launch!
				t.SessionID = resumableSID
				t.Status = domain.StatusPaused
				t.ActiveRunID = ""
				t.Phase = "重启待续接"
				t.Stalled = false
			} else {
				recordTerminalTransition(t, domain.StatusCancelled, time.Now().UTC())
				t.Phase = "退出时已安全中止"
				if isAutomationTaskID(tid) {
					cancelledAuto = true
				}
			}
			return true, nil
		})
		if cancelledAuto {
			if run, rErr := s.store.GetAutomationRunByTask(ctx, tid); rErr == nil && run != nil && strings.EqualFold(strings.TrimSpace(run.Status), "running") {
				fin := time.Now().UTC()
				run.Status = "failed"
				run.FinishedAt = &fin
				run.DurationSec = max(0, int(fin.Sub(run.StartedAt).Seconds()))
				run.Error = "退出时已安全中止"
				_ = s.store.SaveAutomationRun(ctx, *run)
				s.syncAutomationLastStatus(ctx, run.AutomationID)
			}
		}
	}
	// Also gracefully stop any parked (StatusReview / StatusPaused) StarHelm-managed PTY processes!
	for taskID, ptyH := range allManagedPTYs {
		if ptyStopped[taskID] || ptyH == nil {
			continue
		}
		h := ptyH
		abortWG.Add(1)
		go func() {
			defer abortWG.Done()
			_ = h.GracefulQuit()
		}()
	}
	// Wait for parallel stops with a 5s upper bound so app shutdown never hangs!
	abortDone := make(chan struct{})
	go func() {
		abortWG.Wait()
		close(abortDone)
	}()
	select {
	case <-abortDone:
	case <-time.After(5 * time.Second):
	}

	// Flush in-flight async remote writebacks (EditTask / PostponeTasks) with a bounded 3s wait
	// so rapid reboot/quit does not drop Dida365 / Yunxiao due-date updates in mid-flight.
	wbDone := make(chan struct{})
	go func() {
		s.remoteWBWG.Wait()
		close(wbDone)
	}()
	wbTimer := time.NewTimer(3 * time.Second)
	select {
	case <-wbDone:
	case <-ctx.Done():
	case <-wbTimer.C:
	}
	wbTimer.Stop()

	// Also clean up any persisted active tasks that had no in-memory session handle (e.g. recovered before quit)
	if !keepDetachable {
		if tasks, err := s.store.ListTasksLight(ctx); err == nil {
			for _, t := range tasks {
				if s.isOwnedByOtherHost(t.OwnerHostID) {
					continue
				}
				if handled[t.ID] || !t.Status.OccupiesSlot() {
					continue
				}
				_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
					nowC := time.Now().UTC()
					freezeElapsed(cur, nowC)
					recordTerminalTransition(cur, domain.StatusCancelled, nowC)
					cur.Phase = "退出时已安全中止"
					return true, nil
				})
			}
		}
	}
	s.activeCount.Store(0)
}

// settleInterruptedAutomationRunOnStartup synchronously settles an orphaned running AutomationRun
// in SQLite during startup recovery and syncs its parent AutomationRule.LastStatus.
func (s *Scheduler) settleInterruptedAutomationRunOnStartup(ctx context.Context, taskID, errMsg string) bool {
	if !isAutomationTaskID(taskID) || s.store == nil {
		return false
	}
	run, err := s.store.GetAutomationRunByTask(ctx, taskID)
	if err != nil || run == nil || !strings.EqualFold(strings.TrimSpace(run.Status), "running") {
		return false
	}
	nowF := time.Now().UTC()
	run.Status = "failed"
	run.FinishedAt = &nowF
	run.DurationSec = max(0, int(nowF.Sub(run.StartedAt).Seconds()))
	run.Error = errMsg
	if err := s.store.SaveAutomationRun(ctx, *run); err != nil {
		return false
	}
	s.syncAutomationLastStatus(ctx, run.AutomationID)
	return true
}

// RecoverOnStartup restores persisted active tasks (running + needs_me) cleanly after restart (§4.8 / G1).
// Safe to call synchronously before ctrl.Run (SQLite-only, <1ms) and idempotent when called again from Bootstrap.
func (s *Scheduler) RecoverOnStartup(ctx context.Context) {
	if !s.startupRecovered.CompareAndSwap(false, true) {
		return
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	changed := false
	automationChanged := false
	for _, t := range tasks {
		if s.isOwnedByOtherHost(t.OwnerHostID) {
			continue
		}
		if t.Status == domain.StatusDone && t.WritebackStatus == domain.WritebackPending {
			// Recover crash-interrupted writeback so user can immediately retry or archive instead of hitting a dead-end.
			_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
				if cur.Status == domain.StatusDone && cur.WritebackStatus == domain.WritebackPending {
					cur.WritebackStatus = domain.WritebackFailed
					cur.WritebackError = "上次写回未完成（程序已退出），请点击重试回写"
					return true, nil
				}
				return false, nil
			})
			changed = true
			continue
		}
		if t.Status != domain.StatusRunning && t.Status != domain.StatusNeedsMe {
			continue
		}
		s.mu.Lock()
		isLive := s.sessions[t.ID] != nil || s.activeRunID[t.ID] != ""
		s.mu.Unlock()
		if isLive {
			continue
		}
		if t.Detachable && (t.SessionID != "" || t.OrcaPaneKey != "" || t.OrcaSessionID != "") {
			// Desktop-managed sessions (Orca / T3 Code) stay visibly active while startup reconciliation
			// immediately reattaches live listeners during the boot splash — never flashing yellow "已暂停"!
			if t.StationID == domain.StationOrca || t.StationID == domain.StationT3Code {
				nowRec := time.Now().UTC()
				_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
					cur.Phase = "正在自动重连…"
					cur.Stalled = false
					cur.LastOutputAt = &nowRec
					return true, nil
				})
				changed = true
				continue
			}
			// Non-desktop CLI detachable sessions move to StatusPaused so replying/sending resumes via --resume,
			// EXCEPT unattended automation tasks (auto_tsk_*) which should fail cleanly instead of hanging forever.
			if isAutomationTaskID(t.ID) {
				const errMsg = "宿主重启后自动化会话已中断"
				_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
					nowF := time.Now().UTC()
					freezeElapsed(cur, nowF)
					recordTerminalTransition(cur, domain.StatusFailed, nowF)
					cur.Phase = "重启已中断"
					cur.LastError = errMsg
					return true, nil
				})
				_, _ = s.store.AppendStep(ctx, domain.StepEvent{
					TaskID: t.ID, RunID: t.ActiveRunID, Kind: "SYSTEM",
					Title: "宿主重启后自动化会话已中断，已自动标记为失败，不影响后续定时触发。",
				})
				if s.settleInterruptedAutomationRunOnStartup(ctx, t.ID, errMsg) {
					automationChanged = true
				}
				changed = true
				continue
			}
			_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
				freezeElapsed(cur, time.Now().UTC())
				cur.Status = domain.StatusPaused
				cur.Phase = "重启待续接"
				return true, nil
			})
			_, _ = s.store.AppendStep(ctx, domain.StepEvent{
				TaskID: t.ID, RunID: t.ActiveRunID, Kind: "SYSTEM",
				Title: fmt.Sprintf("重启已恢复会话记录（session=%s），提交回复或指令即可通过 --resume 无缝续接。", t.SessionID),
			})
			changed = true
			continue
		}
		const nonDetachableErr = "重启后会话不可续接"
		_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			nowF := time.Now().UTC()
			freezeElapsed(cur, nowF)
			recordTerminalTransition(cur, domain.StatusFailed, nowF)
			cur.Phase = "重启不可续接"
			cur.LastError = nonDetachableErr
			return true, nil
		})
		_, _ = s.store.AppendStep(ctx, domain.StepEvent{
			TaskID: t.ID, RunID: t.ActiveRunID, Kind: "SYSTEM",
			Title: "重启后会话不可续接，已标记为失败（保留工作目录，可重试或换工位重跑）。",
		})
		if s.settleInterruptedAutomationRunOnStartup(ctx, t.ID, nonDetachableErr) {
			automationChanged = true
		}
		changed = true
	}
	if changed {
		s.emit("state:changed", nil)
	}
	if automationChanged {
		s.emit("automation:changed", nil)
	}
}

// IsInDND reports whether localTime falls within the configured DND window (supports overnight ranges like 22:00-08:00) (§4.5 / D4).
func IsInDND(cfg domain.AppSettings, localTime time.Time) bool {
	if !cfg.DNDEnabled {
		return false
	}
	startMin, ok1 := parseHHMM(cfg.DNDStart)
	endMin, ok2 := parseHHMM(cfg.DNDEnd)
	if !ok1 || !ok2 {
		return false
	}
	cur := localTime.Hour()*60 + localTime.Minute()
	if startMin <= endMin {
		return cur >= startMin && cur < endMin
	}
	return cur >= startMin || cur < endMin
}

func parseHHMM(s string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func soundPresetForEvent(cfg domain.AppSettings, eventKind string) string {
	pick := func(v, def string) string {
		if strings.TrimSpace(v) != "" {
			return v
		}
		return def
	}
	switch eventKind {
	case "incoming":
		return pick(cfg.SoundIncoming, "duang")
	case "comment":
		if strings.EqualFold(strings.TrimSpace(cfg.SoundIncoming), "none") {
			return "none"
		}
		return "chime"
	case "completed":
		return pick(cfg.SoundCompleted, "success")
	case "attention":
		return pick(cfg.SoundAttention, "alert")
	default:
		return "chime"
	}
}

// RecordSoundAudit appends a bounded diagnostic entry whenever StarHelm actually emits a notification sound.
func (s *Scheduler) RecordSoundAudit(eventKind, preset, title, detail string) {
	s.recordSoundAudit(eventKind, preset, title, detail)
}

func (s *Scheduler) recordSoundAudit(eventKind, preset, title, detail string) {
	if s == nil || s.store == nil {
		return
	}
	root := strings.TrimSpace(s.store.RootDir())
	if root == "" {
		return
	}
	clean := func(v string, maxRunes int) string {
		v = strings.Join(strings.Fields(strings.TrimSpace(v)), " ")
		if r := []rune(v); len(r) > maxRunes {
			return string(r[:maxRunes]) + "…"
		}
		return v
	}
	line := fmt.Sprintf("%s | event=%s | preset=%s | title=%s | detail=%s\n",
		time.Now().Format("2006-01-02 15:04:05"),
		clean(eventKind, 24),
		clean(preset, 16),
		clean(title, 60),
		clean(detail, 100),
	)
	s.soundAuditMu.Lock()
	defer s.soundAuditMu.Unlock()
	logPath := filepath.Join(root, "sound-audit.log")
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > 32*1024 {
		if raw, rErr := os.ReadFile(logPath); rErr == nil && len(raw) > 16*1024 {
			tail := raw[len(raw)-16*1024:]
			if idx := bytes.IndexByte(tail, '\n'); idx >= 0 && idx+1 < len(tail) {
				tail = tail[idx+1:]
			}
			_ = os.WriteFile(logPath, tail, 0o600)
		}
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

func (s *Scheduler) playSoundForEvent(ctx context.Context, eventKind string) bool {
	if s.notifier == nil {
		return false
	}
	if eventKind == "incoming" {
		// Only defer incoming "duang" to WebView2 when the window is BOTH visible and actively focused
		// (so minimized, occluded, locked-screen, or tray-hidden windows play immediately and never go silent or delayed!).
		if fg, ok := s.notifier.(interface{ IsWindowActiveForeground() bool }); ok && fg.IsWindowActiveForeground() {
			return false
		}
		if _, hasFG := s.notifier.(interface{ IsWindowActiveForeground() bool }); !hasFG {
			if vis, ok := s.notifier.(interface{ IsWindowVisible() bool }); ok && vis.IsWindowVisible() {
				return false
			}
		}
	}
	cfg, _ := s.store.LoadSettings(ctx)
	if !cfg.SoundEnabled || cfg.SoundVolume <= 0 || IsInDND(cfg, time.Now()) {
		return false
	}
	preset := strings.ToLower(strings.TrimSpace(soundPresetForEvent(cfg, eventKind)))
	if preset == "" || preset == "none" {
		return false
	}
	s.notifier.PlaySound(preset, cfg.SoundVolume)
	s.recordSoundAudit(eventKind, preset, "playSoundForEvent", "")
	return true
}

// hasFreshIncomingTask reports whether at least one newly synced task was created or modified recently (<=2h)
// so historical catch-up or re-synced legacy items land silently without phantom incoming sounds,
// while older remote tickets freshly reassigned to the user still notify normally.
func hasFreshIncomingTask(tasks []domain.Task, now time.Time) bool {
	const freshWindow = 2 * time.Hour
	for _, t := range tasks {
		if !t.UpdatedAt.IsZero() && !t.UpdatedAt.Equal(t.CreatedAt) {
			if now.Sub(t.UpdatedAt) <= freshWindow {
				return true
			}
			continue
		}
		if !t.CreatedAt.IsZero() && now.Sub(t.CreatedAt) > freshWindow {
			continue
		}
		if raw := strings.TrimSpace(t.SourceCreatedAt); raw != "" {
			if ts, _, ok := ParseTaskDueTimeAt(raw, now); ok && now.Sub(ts) > freshWindow {
				continue
			}
		}
		return true
	}
	return false
}

// NotifyWithSound sends a desktop notification honoring SoundEnabled, SoundVolume, DND, and configured sound presets.
func (s *Scheduler) NotifyWithSound(ctx context.Context, title, body, eventKind string) {
	s.notifyWithSound(ctx, title, body, eventKind)
}

func (s *Scheduler) notifyWithSound(ctx context.Context, title, body, eventKind string) {
	if s.notifier == nil {
		return
	}
	cfg, _ := s.store.LoadSettings(ctx)
	if IsInDND(cfg, time.Now()) {
		return
	}
	preset := strings.ToLower(strings.TrimSpace(soundPresetForEvent(cfg, eventKind)))
	if !cfg.SoundEnabled || cfg.SoundVolume <= 0 || preset == "none" {
		s.notifier.Notify(title, body, true)
		return
	}
	if preset == "system" {
		s.notifier.Notify(title, body, false)
		s.recordSoundAudit(eventKind, preset, title, body)
		return
	}
	// Play our synthesized chime and silence the OS toast chime to prevent double-beeps.
	s.notifier.Notify(title, body, true)
	s.notifier.PlaySound(preset, cfg.SoundVolume)
	s.recordSoundAudit(eventKind, preset, title, body)
}

func (s *Scheduler) notifyIfAllowed(ctx context.Context, title, body string) {
	s.notifyWithSound(ctx, title, body, "attention")
}

func (s *Scheduler) refreshTrayBadge(ctx context.Context) {
	running, needsMe, review, err := s.store.CountTaskBadge(ctx)
	if err != nil {
		return
	}
	s.activeCount.Store(int32(running + needsMe))
	if s.notifier != nil {
		s.notifier.UpdateTray(running, needsMe, review)
	}
}

func isDidaMediaHost(rawURL, didaEndpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "dida365.com" || strings.HasSuffix(host, ".dida365.com") ||
		host == "ticktick.com" || strings.HasSuffix(host, ".ticktick.com") {
		return true
	}
	if ep, err := url.Parse(strings.TrimSpace(didaEndpoint)); err == nil && ep.Hostname() != "" {
		return strings.EqualFold(host, ep.Hostname())
	}
	return false
}

func (s *Scheduler) stationProbe(id domain.StationID) (domain.StationProbe, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.stations {
		if st.ID == id {
			return st, true
		}
	}
	return domain.StationProbe{}, false
}

func (s *Scheduler) nextQueueOrder(ctx context.Context) int {
	maxAll, _, _, err := s.store.QueueOrderBounds(ctx)
	if err != nil {
		return 1
	}
	return maxAll + 1
}

func (s *Scheduler) frontQueueOrder(ctx context.Context) int {
	_, minQueued, hasQueued, err := s.store.QueueOrderBounds(ctx)
	if err != nil || !hasQueued {
		return 0
	}
	return minQueued - 1
}

func freezeElapsed(t *domain.Task, now time.Time) {
	if t.StartedAt != nil {
		delta := int(now.Sub(*t.StartedAt).Seconds())
		if delta > 0 {
			t.ElapsedSec += delta
		}
		t.StartedAt = nil
	}
}

// CachedYunxiaoUser returns the cached Yunxiao user ID and display name without triggering network calls.
func (s *Scheduler) CachedYunxiaoUser() (string, string) {
	if s == nil || s.syncer == nil {
		return "", ""
	}
	return s.syncer.CachedYunxiaoUser()
}

// CurrentStateVersion returns the current monotonic state version for lean delta deduplication.
func (s *Scheduler) CurrentStateVersion() uint64 {
	return s.stateVersion.Load()
}

// EmitStateChanged bumps stateVersion and broadcasts a versioned state:changed event.
func (s *Scheduler) EmitStateChanged() {
	if s == nil {
		return
	}
	s.emit("state:changed", nil)
}

// BumpStateVersion advances stateVersion and invalidates Snapshot/Dashboard caches without emitting an event.
func (s *Scheduler) BumpStateVersion() uint64 {
	if s == nil {
		return 0
	}
	s.snapCacheGen.Add(1)
	s.nextScheduleUnix.Store(0)
	return s.stateVersion.Add(1)
}

// InvalidateSnapshotCache forces Snapshot and GetDashboardStats to rebuild on the next call.
func (s *Scheduler) InvalidateSnapshotCache() {
	if s == nil {
		return
	}
	s.snapCacheGen.Add(1)
}

func (s *Scheduler) emit(ev string, payload any) {
	if ev == "state:changed" {
		v := s.stateVersion.Add(1)
		s.nextScheduleUnix.Store(0)
		if payload == nil {
			payload = map[string]uint64{"v": v}
		}
	}
	if s.onChange != nil {
		s.onChange(ev, payload)
	}
	if ev == "state:changed" || ev == "tasks:incoming" {
		s.mu.Lock()
		widgetHintFn := s.onWidgetRefreshHint
		s.mu.Unlock()
		if widgetHintFn != nil {
			widgetHintFn(ev)
		}
	}
}

func repoLabelOf(repoPath string, isCode bool) string {
	rp := strings.TrimSpace(repoPath)
	if rp == "" {
		return "独立非代码目录"
	}
	if !isCode {
		return filepath.Base(filepath.Clean(rp))
	}
	return filepath.Base(filepath.Clean(rp)) + " / worktree"
}

func mergeNotes(existing, added string) string {
	existing = strings.TrimSpace(existing)
	added = strings.TrimSpace(added)
	if added == "" {
		return existing
	}
	if existing == "" {
		return added
	}
	return existing + "\n" + added
}

func inferPhase(kind, title string) string {
	l := strings.ToLower(title)
	switch {
	case kind == "CMD" && (strings.Contains(l, "test") || strings.Contains(l, "mvn") || strings.Contains(l, "go test")):
		return "验证中"
	case kind == "TOOL" && (strings.Contains(l, "edit") || strings.Contains(l, "write")):
		return "修改中"
	case kind == "TOOL":
		return "读取中"
	case kind == "THINK":
		return "分析中"
	default:
		return "执行中"
	}
}

func buildAutoWritebackDraft(_ domain.SourceKind, _ bool, _ time.Time, _ string) string {
	// Keep the comment/note box clean by default across all task sources (Yunxiao, Dida365, DingTalk-Dida,
	// local, and batch). Users can type freely or click "AI 生成评论" on demand without deleting robotic
	// "【完成】MM-DD HH:MM 依据：..." stubs; DidaAdapter.Writeback still formats compliant Dida comments on submit.
	return ""
}

func stripLeadingListMarker(ln string) string {
	ln = strings.TrimLeft(ln, "#> ")
	for _, pfx := range []string{"- ", "* ", "• ", "· "} {
		ln = strings.TrimPrefix(ln, pfx)
	}
	// Strip numbered list prefix like "1. ", "12. ", "1、" so firstSentence never truncates to "1".
	i := 0
	for i < len(ln) && ln[i] >= '0' && ln[i] <= '9' && i < 3 {
		i++
	}
	if i > 0 && i < len(ln) {
		rest := ln[i:]
		if strings.HasPrefix(rest, ". ") || strings.HasPrefix(rest, ") ") {
			ln = strings.TrimSpace(rest[2:])
		} else if strings.HasPrefix(rest, "、") {
			ln = strings.TrimSpace(strings.TrimPrefix(rest, "、"))
		}
	}
	return ln
}

func stripMarkdownForNote(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var chosen string
	for _, rawLn := range strings.Split(s, "\n") {
		ln := strings.TrimSpace(rawLn)
		if ln == "" || strings.HasPrefix(ln, "```") || strings.HasPrefix(ln, "|") {
			continue
		}
		if strings.Trim(ln, "-*_ ") == "" {
			continue
		}
		ln = stripLeadingListMarker(ln)
		ln = strings.ReplaceAll(ln, "**", "")
		ln = strings.ReplaceAll(ln, "__", "")
		ln = strings.ReplaceAll(ln, "`", "")
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		// Skip intro/lead-in lines ending with a colon (e.g. "已全部处理完毕并核验确认：") so we capture the real conclusion below.
		isLeadIn := strings.HasSuffix(ln, "：") || strings.HasSuffix(ln, ":")
		if chosen == "" {
			chosen = ln
		}
		if !isLeadIn && len([]rune(ln)) >= 10 {
			chosen = ln
			break
		}
	}
	return chosen
}

func firstSentence(s string) string {
	s = stripMarkdownForNote(s)
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, "。"); idx > 0 && idx < 180 {
		return s[:idx]
	}
	// Only split on ASCII ". " when not immediately after a short list index (e.g. "1. ")
	searchFrom := 0
	for searchFrom < len(s) {
		rel := strings.Index(s[searchFrom:], ". ")
		if rel < 0 {
			break
		}
		idx := searchFrom + rel
		if idx >= 180 {
			break
		}
		prefix := strings.TrimSpace(s[:idx])
		isPureDigits := len(prefix) > 0 && len(prefix) <= 3
		for _, ch := range prefix {
			if ch < '0' || ch > '9' {
				isPureDigits = false
				break
			}
		}
		if idx > 0 && !isPureDigits {
			return s[:idx]
		}
		searchFrom = idx + 2
	}
	r := []rune(s)
	if len(r) > 96 {
		return string(r[:96]) + "..."
	}
	return s
}

// applyAutoHandoffOnTurnDoneLocked transitions a task directly into 「已转交」 (StatusArchived + HandedOffTo)
// when an agent turn completes and the task was already confirmed reassigned to a colleague.
func applyAutoHandoffOnTurnDoneLocked(t *domain.Task) bool {
	if t == nil {
		return false
	}
	who := strings.TrimSpace(t.HandedOffTo)
	if who == "" {
		return false
	}
	t.Status = domain.StatusArchived
	t.ManuallyArchived = false
	t.Pinned = false
	t.ActiveCheckpoint = nil
	t.NeedsMeSince = nil
	t.Stalled = false
	t.ShelvedUntil = nil
	t.ShelvedFrom = ""
	t.Phase = "已转交给 " + who
	t.SourceChanged = false
	if t.HandedOffAt == nil {
		now := time.Now().UTC()
		t.HandedOffAt = &now
	}
	if strings.Contains(t.SourceUpdateMsg, "本轮结束后将自动移入已转交") {
		t.SourceUpdateMsg = strings.Replace(t.SourceUpdateMsg, "本轮结束后将自动移入已转交", "已自动移入已转交", 1)
	}
	return true
}

// looksLikeAgentReassignedTask checks whether the agent's latest reply or terminal tail
// indicates it updated/reassigned a Yunxiao work item so we can immediately verify via API.
func looksLikeAgentReassignedTask(summary, screen string) bool {
	tail := screen
	if len(tail) > 6000 {
		tail = tail[len(tail)-6000:]
	}
	combined := strings.ToLower(summary + "\n" + tail)
	if strings.TrimSpace(combined) == "" {
		return false
	}
	signals := []string{
		"yunxiao__update_work_item",
		"update_work_item",
		"已转派",
		"转派给",
		"转交给",
		"移交给",
		"专派给",
		"重新指派",
		"处理人已",
		"指派给",
	}
	for _, sig := range signals {
		if strings.Contains(combined, sig) {
			return true
		}
	}
	return false
}

// verifyYunxiaoHandoffAfterTurn runs a fast single-item Yunxiao inspection right after an agent
// finishes a turn mentioning reassignment, moving the task straight into 「已转交」 within ~0.5s
// without waiting for the next background sync tick.
func (s *Scheduler) verifyYunxiaoHandoffAfterTurn(taskID string) {
	if s == nil || s.syncer == nil || strings.TrimSpace(taskID) == "" || s.quitting.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	changed, _ := s.syncer.InspectSingleTask(ctx, cfg, taskID)
	if changed {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
}
