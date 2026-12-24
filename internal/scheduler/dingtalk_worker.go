package scheduler

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	"starhelm/internal/sysutil"
)

type dingTalkQueuedEvent struct {
	kind        string
	prio        int
	meta        sources.DingTalkEventMeta
	extraMsgIDs []string
}

// dingTalkWorker runs StarHelm's native DingTalk DWS real-time listener + periodic fallback + AI agent triage.
type dingTalkWorker struct {
	sched *Scheduler

	mu                 sync.Mutex
	runCtx             context.Context
	cancelRun          context.CancelFunc
	runSig             string
	runGen             uint64
	running            bool
	leaseWatcherActive bool
	streamWG           *sync.WaitGroup
	lastSyncAt     string
	lastError      string
	pollFailStreak int
	lastEngine     string
	handledCount   int
	createdCount   int
	logs           []domain.DingTalkIntakeLog

	cacheMu        sync.Mutex
	cfgCache       domain.AppSettings
	cfgCacheAt     time.Time
	activeCIDCache map[string]bool
	activeCIDAt    time.Time
	cidNames       map[string]string // cid -> resolved group/chat display name (capped at dtCIDCacheMaxEntries)
	cidNameOrder   []string
	cidTypes       map[string]string // cid -> "dm" | "group" (capped at dtCIDCacheMaxEntries)
	cidTypeOrder   []string

	seenMu        sync.Mutex
	seenMsgIDs    map[string]int  // msgID -> committed priority (ONLY marked AFTER processEventWithAgent succeeds!)
	seenOrder     []string        // FIFO ring order for bounded eviction
	inFlightMsg   map[string]bool // currently queued or being triaged (cleared on error/cancel/reconcile!)
	recentInbound map[string]time.Time

	batchMu           sync.Mutex
	pending           map[string][]dingTalkQueuedEvent // cid -> distinct queued events (never drops different MsgIDs!)
	cidTimers         map[string]*time.Timer           // per-CID debounce timers so one chat never blocks/cuts another
	cidFireAt         map[string]time.Time             // per-CID scheduled flush timestamps
	cidFirstAt        map[string]time.Time             // per-CID first arrival timestamp in current burst (caps sliding debounce)
	batchTimer        *time.Timer                      // compatibility mirror (nil when no per-CID timers active)
	batchFireAt       time.Time                        // earliest scheduled fireAt across active cidTimers
	cidLocks          [64]sync.Mutex                   // fixed FNV-32a striped locks (serialize triage per-CID, zero leak!)
	triageSem         chan struct{}                    // bounded concurrency across distinct CIDs (cap 3)
	persistMu               sync.Mutex                       // serialize KV read-modify-write for persisted processed msgIDs
	cachedProcessedPrios    map[string]int                   // in-memory decoded cache of dtProcessedMsgIDsKVKey
	cachedProcessedSeq      uint64                           // store MutationSeq() when cachedProcessedPrios was loaded
	cachedProcessedValid    bool                             // true once cachedProcessedPrios has been populated
	cachedProcessedDecodes  int                              // monotonic decode counter (observable in tests)
	pendingProcessedPrios   map[string]int                   // buffered processed msgIDs awaiting debounced KV flush
	pendingProcessedOrder   []string                         // arrival order for buffered processed msgIDs
	pendingProcessedDirty   bool
	pendingProcessedTimer   *time.Timer
	pendingProcessedFirstAt time.Time
	persistFlushDelay       time.Duration                    // defaults to 8s (overridable in tests)
	fallbackMu              sync.Mutex                       // serialize fallback poll runs across startup/periodic/wake/manual triggers
	lastCursorSyncAt        time.Time                        // last time fallback cursor KVs were persisted (throttles idle uploads)
	reconnectPollMu         sync.Mutex
	lastReconnectPoll       time.Time
	lastSelfHealRestart     time.Time
	bootAt                  time.Time // startup timestamp used to skip pre-boot messages when offline catch-up is disabled
	intakeLeaseMu            sync.Mutex
	intakeLeaseTok           *domain.SyncLeaseToken
	intakeYieldDelay         time.Duration
	intakeLeaseRenewInterval time.Duration // defaults to 20s (overridable in tests)
	knownRemoteIntakeUntil   time.Time     // cached expiry when a peer is known to hold worker:dingtalk_intake (skips 2s yield)
	reconcileDrainTimeout   time.Duration // defaults to 2500ms (overridable in tests)
	runStreamFn             func(ctx context.Context, kind string, args []string)
	fetchAtMeFn             func(ctx context.Context, cfg domain.AppSettings, days int) ([]sources.DingTalkEventMeta, error)
	fetchRecentConvsFn      func(ctx context.Context, cfg domain.AppSettings, since time.Time) ([]sources.DingTalkConversationSummary, error)
}

func newDingTalkWorker(s *Scheduler) *dingTalkWorker {
	return &dingTalkWorker{
		sched:         s,
		bootAt:        time.Now(),
		cidNames:      map[string]string{},
		cidTypes:      map[string]string{},
		seenMsgIDs:    map[string]int{},
		inFlightMsg:   map[string]bool{},
		recentInbound: map[string]time.Time{},
		pending:       map[string][]dingTalkQueuedEvent{},
		cidTimers:     map[string]*time.Timer{},
		cidFireAt:     map[string]time.Time{},
		triageSem:     make(chan struct{}, 3),
	}
}

func (w *dingTalkWorker) cidLockFor(key string) *sync.Mutex {
	return &w.cidLocks[fnv32aStripe(key)]
}

func (w *dingTalkWorker) lockCID(cid string) func() {
	key := strings.TrimSpace(cid)
	if key == "" {
		key = "_default"
	}
	mu := w.cidLockFor(key)
	mu.Lock()
	return mu.Unlock
}

func (w *dingTalkWorker) acquireTriageSlot(ctx context.Context) (func(), bool) {
	if w.triageSem == nil {
		return func() {}, true
	}
	select {
	case w.triageSem <- struct{}{}:
		return func() { <-w.triageSem }, true
	case <-ctx.Done():
		return func() {}, false
	}
}

func (w *dingTalkWorker) isInFlight(msgID string) bool {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return false
	}
	w.seenMu.Lock()
	defer w.seenMu.Unlock()
	return w.inFlightMsg[msgID]
}

func (w *dingTalkWorker) releaseInFlightEventLocked(ev dingTalkQueuedEvent) {
	if w.inFlightMsg == nil {
		return
	}
	if mid := strings.TrimSpace(ev.meta.MsgID); mid != "" {
		delete(w.inFlightMsg, mid)
	}
	for _, mid := range ev.extraMsgIDs {
		if mid = strings.TrimSpace(mid); mid != "" {
			delete(w.inFlightMsg, mid)
		}
	}
	for _, mid := range ev.meta.MergedMsgIDs {
		if mid = strings.TrimSpace(mid); mid != "" {
			delete(w.inFlightMsg, mid)
		}
	}
}

func (w *dingTalkWorker) shouldTriggerReconnectPoll() bool {
	w.reconnectPollMu.Lock()
	defer w.reconnectPollMu.Unlock()
	if time.Since(w.lastReconnectPoll) < 30*time.Second {
		return false
	}
	w.lastReconnectPoll = time.Now()
	return true
}

// maybeSelfHealStreams restarts silent/stalled dws WebSocket listeners when fallback polling rescues a fresh
// live-eligible message while listeners are supposedly running (debounced to at most once every 10 minutes).
func (w *dingTalkWorker) maybeSelfHealStreams() {
	w.mu.Lock()
	isRunning := w.running
	w.mu.Unlock()
	if !isRunning || w.sched == nil {
		return
	}
	w.sched.mu.Lock()
	parent := w.sched.bgCtx
	w.sched.mu.Unlock()
	if parent == nil || parent.Err() != nil {
		return
	}
	w.reconnectPollMu.Lock()
	if time.Since(w.lastSelfHealRestart) < 10*time.Minute {
		w.reconnectPollMu.Unlock()
		return
	}
	w.lastSelfHealRestart = time.Now()
	w.reconnectPollMu.Unlock()

	w.appendLog(domain.DingTalkIntakeLog{
		Time:    time.Now().Local().Format("15:04"),
		Channel: "系统",
		Sender:  "自愈",
		Action:  "skip",
		Summary: "兜底轮询捕获到实时遗漏消息，已自动重连钉钉监听流",
		Engine:  "自愈",
	})
	go w.RestartStreams(parent)
}

func dtMentionsSelf(text string, effAliases []string) bool {
	if len(effAliases) == 0 || !strings.Contains(text, "@") {
		return false
	}
	for _, m := range sources.ExtractDingTalkAtMentions(text) {
		lm := strings.ToLower(strings.TrimSpace(m))
		if lm == "" {
			continue
		}
		for _, alias := range effAliases {
			a := strings.ToLower(strings.TrimSpace(alias))
			if a != "" && strings.Contains(lm, a) {
				return true
			}
		}
	}
	return false
}

const dtCIDCacheMaxEntries = 512

func (w *dingTalkWorker) rememberCIDName(cid, name string) {
	cid = strings.TrimSpace(cid)
	name = normalizeDingTalkChannelName(name)
	if cid == "" || name == "" {
		return
	}
	w.cacheMu.Lock()
	if w.cidNames == nil {
		w.cidNames = map[string]string{}
	}
	if _, exists := w.cidNames[cid]; !exists {
		if len(w.cidNames) >= dtCIDCacheMaxEntries && len(w.cidNameOrder) > 0 {
			evict := w.cidNameOrder[0]
			w.cidNameOrder = w.cidNameOrder[1:]
			delete(w.cidNames, evict)
		}
		w.cidNameOrder = append(w.cidNameOrder, cid)
	}
	w.cidNames[cid] = name
	w.cacheMu.Unlock()
}

func (w *dingTalkWorker) lookupCIDName(cid string) string {
	cid = strings.TrimSpace(cid)
	if cid == "" {
		return ""
	}
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	return w.cidNames[cid]
}

func (w *dingTalkWorker) rememberCIDType(cid, convType string) {
	cid = strings.TrimSpace(cid)
	if cid == "" {
		return
	}
	norm := ""
	switch strings.ToLower(strings.TrimSpace(convType)) {
	case "direct", "dm", "p2p":
		norm = "dm"
	case "group":
		norm = "group"
	default:
		return
	}
	w.cacheMu.Lock()
	if w.cidTypes == nil {
		w.cidTypes = map[string]string{}
	}
	if _, exists := w.cidTypes[cid]; !exists {
		if len(w.cidTypes) >= dtCIDCacheMaxEntries && len(w.cidTypeOrder) > 0 {
			evict := w.cidTypeOrder[0]
			w.cidTypeOrder = w.cidTypeOrder[1:]
			delete(w.cidTypes, evict)
		}
		w.cidTypeOrder = append(w.cidTypeOrder, cid)
	}
	w.cidTypes[cid] = norm
	w.cacheMu.Unlock()
}

func (w *dingTalkWorker) lookupCIDType(cid string) string {
	cid = strings.TrimSpace(cid)
	if cid == "" {
		return ""
	}
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	return w.cidTypes[cid]
}

func dingTalkKindPriority(kind string) int {
	switch kind {
	case "at-me":
		return 3
	case "self-reply", "at-all":
		return 2
	case "direct":
		return 1
	default:
		return 0
	}
}

func (w *dingTalkWorker) Status(cfg domain.AppSettings) *domain.DingTalkRuntimeStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	mode := cfg.DingTalkMode
	if mode == "" {
		mode = "native_dws"
	}
	logsCopy := make([]domain.DingTalkIntakeLog, len(w.logs))
	copy(logsCopy, w.logs)
	dwsSt, _ := sources.GetCachedDWSStatus(cfg)
	effAliases := sources.EffectiveDingTalkSelfAliases(cfg, dwsSt)
	return &domain.DingTalkRuntimeStatus{
		Mode:                 mode,
		Running:              w.running,
		InActiveTime:         sources.IsDingTalkActiveTime(cfg, time.Now()),
		ScheduleText:         sources.FormatDingTalkScheduleSummary(cfg),
		AgentEngine:          w.lastEngine,
		LastSyncAt:           w.lastSyncAt,
		LastError:            w.lastError,
		HandledCount:         w.handledCount,
		CreatedCount:         w.createdCount,
		EffectiveSelfAliases: effAliases,
		Logs:                 logsCopy,
	}
}

func (w *dingTalkWorker) appendLog(entry domain.DingTalkIntakeLog) {
	w.mu.Lock()
	w.handledCount++
	if entry.Action == "create" {
		w.createdCount++
	}
	if entry.Engine != "" {
		w.lastEngine = entry.Engine
	}
	w.logs = append([]domain.DingTalkIntakeLog{entry}, w.logs...)
	if len(w.logs) > 12 {
		w.logs = w.logs[:12]
	}
	w.mu.Unlock()
}

func isLikelyTransientDingTalkErr(errMsg string) bool {
	low := strings.ToLower(strings.TrimSpace(errMsg))
	if low == "" {
		return false
	}
	for _, authTok := range []string{"unauthorized", "401", "forbidden", "403", "token", "login", "not logged", "未登录", "登录失效", "无权限", "未检测到本机 dws"} {
		if strings.Contains(low, authTok) {
			return false
		}
	}
	for _, tok := range []string{"exit status 1", "超时", "timeout", "timed out", "deadline exceeded", "connection reset", "eof", "temporarily unavailable", "broken pipe", "监听中断", "监听异常退出"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// recordRuntimeError debounces transient high-CPU / network dws hiccups during background polling
// so a single transient timeout never flashes a red "钉钉实时监听异常" popup while the stream is healthy.
// Auth/config errors and manual syncs surface immediately.
func (w *dingTalkWorker) recordRuntimeError(errMsg string, immediate bool) {
	errMsg = strings.TrimSpace(errMsg)
	if errMsg == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if immediate || !isLikelyTransientDingTalkErr(errMsg) {
		w.pollFailStreak = 0
		w.lastError = errMsg
		return
	}
	w.pollFailStreak++
	if w.pollFailStreak >= 3 {
		w.lastError = errMsg
	}
}

func (w *dingTalkWorker) clearRuntimeError() {
	w.mu.Lock()
	w.pollFailStreak = 0
	w.lastError = ""
	w.mu.Unlock()
}

func (w *dingTalkWorker) acquireOrRenewIntakeLease(ctx context.Context) bool {
	if w == nil || w.sched == nil {
		return true
	}
	coord := w.sched.activeSyncCoord()
	if coord == nil {
		return true
	}
	w.intakeLeaseMu.Lock()
	var renewOrig *domain.SyncLeaseToken
	var renewCopy domain.SyncLeaseToken
	if w.intakeLeaseTok != nil {
		if w.intakeLeaseTok.ExpiresAtMs > 0 && time.Until(time.UnixMilli(w.intakeLeaseTok.ExpiresAtMs)) > 45*time.Second {
			w.intakeLeaseMu.Unlock()
			return true
		}
		renewOrig = w.intakeLeaseTok
		renewCopy = *renewOrig
	}
	yieldDelay := w.intakeYieldDelay
	knownRemoteHolder := !w.knownRemoteIntakeUntil.IsZero() && time.Now().Before(w.knownRemoteIntakeUntil)
	w.intakeLeaseMu.Unlock()

	if renewOrig != nil {
		err := coord.RenewLease(ctx, &renewCopy, 120*time.Second)
		w.intakeLeaseMu.Lock()
		if err == nil {
			if w.intakeLeaseTok == renewOrig {
				updated := renewCopy
				w.intakeLeaseTok = &updated
				w.intakeLeaseMu.Unlock()
				return true
			}
			hasFresh := w.intakeLeaseTok != nil
			w.intakeLeaseMu.Unlock()
			if hasFresh {
				return true
			}
			if ctx.Err() != nil {
				return false
			}
		} else {
			if w.intakeLeaseTok == renewOrig {
				w.intakeLeaseTok = nil
			} else if w.intakeLeaseTok != nil {
				w.intakeLeaseMu.Unlock()
				return true
			}
			yieldDelay = w.intakeYieldDelay
			knownRemoteHolder = !w.knownRemoteIntakeUntil.IsZero() && time.Now().Before(w.knownRemoteIntakeUntil)
			w.intakeLeaseMu.Unlock()
		}
	}

	if !knownRemoteHolder {
		if checker, ok := any(coord).(interface{ IsLeaseHeldByOther(string) bool }); ok && checker.IsLeaseHeldByOther("worker:dingtalk_intake") {
			knownRemoteHolder = true
		}
	}

	// If sync is enabled and this host is not preferred for intake, yield briefly ONLY on genuine cold startup
	// when no remote holder is already known so standby PCs never stall 2s on every reconcile tick.
	shouldYield := !knownRemoteHolder
	if shouldYield && w.sched.store != nil {
		if cfg, err := w.sched.store.LoadSettings(ctx); err == nil && cfg.EffectiveSyncConfig().PreferIntakeHost {
			shouldYield = false
		}
	}
	if shouldYield {
		if yieldDelay <= 0 {
			yieldDelay = 2 * time.Second
		}
		timer := time.NewTimer(yieldDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}

	w.intakeLeaseMu.Lock()
	defer w.intakeLeaseMu.Unlock()
	if w.intakeLeaseTok != nil {
		return true
	}
	tok, won, err := coord.AcquireLease(ctx, "worker:dingtalk_intake", "dingtalk_worker", 120*time.Second)
	if !won || err != nil {
		if !won {
			now := time.Now()
			until := now.Add(45 * time.Second)
			if tok != nil && tok.ExpiresAtMs > 0 {
				if exp := time.UnixMilli(tok.ExpiresAtMs); exp.After(now) && exp.Before(until) {
					until = exp
				}
			}
			w.knownRemoteIntakeUntil = until
		}
		return false
	}
	w.knownRemoteIntakeUntil = time.Time{}
	w.intakeLeaseTok = tok
	return true
}

func (w *dingTalkWorker) releaseIntakeLease(ctx context.Context) {
	if w == nil || w.sched == nil {
		return
	}
	w.intakeLeaseMu.Lock()
	tok := w.intakeLeaseTok
	w.intakeLeaseTok = nil
	w.intakeLeaseMu.Unlock()
	if tok != nil {
		if coord := w.sched.activeSyncCoord(); coord != nil {
			rCtx, rCancel := context.WithTimeout(ctx, 5*time.Second)
			defer rCancel()
			_ = coord.ReleaseLease(rCtx, tok)
		}
	}
}

const defaultReconcileDrainTimeout = 2500 * time.Millisecond

func (w *dingTalkWorker) waitStreamWG(parentCtx context.Context, wg *sync.WaitGroup, timeout time.Duration) bool {
	if wg == nil {
		return true
	}
	if timeout <= 0 {
		timeout = defaultReconcileDrainTimeout
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-parentCtx.Done():
		return false
	case <-timer.C:
		return false
	}
}

// maybeStartLeaseWatcherLocked ensures the periodic intake lease renewal/loss watcher is running
// for the active stream generation whenever Sync Space is enabled. Caller must hold w.mu.
func (w *dingTalkWorker) maybeStartLeaseWatcherLocked() {
	if w == nil || w.sched == nil || w.sched.activeSyncCoord() == nil {
		return
	}
	if !w.running || w.runCtx == nil || w.cancelRun == nil || w.leaseWatcherActive {
		return
	}
	leaseCtx := w.runCtx
	stopFn := w.cancelRun
	interval := w.intakeLeaseRenewInterval
	if interval <= 0 {
		interval = 20 * time.Second
	}
	w.leaseWatcherActive = true
	go func() {
		defer func() {
			w.mu.Lock()
			if w.runCtx == leaseCtx {
				w.leaseWatcherActive = false
			}
			w.mu.Unlock()
		}()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-leaseCtx.Done():
				return
			case <-t.C:
				if !w.acquireOrRenewIntakeLease(leaseCtx) {
					stopFn()
					w.mu.Lock()
					if w.runCtx == leaseCtx {
						w.runCtx = nil
						w.cancelRun = nil
						w.runSig = ""
						w.running = false
						w.leaseWatcherActive = false
					}
					w.mu.Unlock()
					return
				}
			}
		}
	}()
}

// Reconcile starts or stops the native dws event listeners according to current settings.
func (w *dingTalkWorker) Reconcile(parentCtx context.Context, cfg domain.AppSettings) {
	wantNative := cfg.DingTalkMode == "" || cfg.DingTalkMode == "native_dws"
	w.mu.Lock()
	if !wantNative {
		w.runGen++
		if w.cancelRun != nil {
			w.cancelRun()
			w.cancelRun = nil
		}
		w.runCtx = nil
		w.runSig = ""
		w.running = false
		w.leaseWatcherActive = false
		w.lastError = ""
		w.mu.Unlock()
		w.clearBatchTimer()
		w.releaseIntakeLease(context.Background())
		return
	}
	bin := sources.FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		w.runGen++
		if w.cancelRun != nil {
			w.cancelRun()
			w.cancelRun = nil
		}
		w.runCtx = nil
		w.runSig = ""
		w.running = false
		w.leaseWatcherActive = false
		w.lastError = "未检测到本机 dws CLI（可在「设置 → 钉钉」一键下载安装）"
		w.mu.Unlock()
		w.clearBatchTimer()
		w.releaseIntakeLease(context.Background())
		return
	}
	// Do not spawn `dws event +listen-im` while dws is known unauthenticated: otherwise dws exits with
	// `token data not found` and leaves a stale listener error banner even after QR login succeeds!
	if dwsSt, fresh := sources.GetCachedDWSStatus(cfg); fresh && !dwsSt.Ready && dwsSt.NeedsAuth {
		w.runGen++
		if w.cancelRun != nil {
			w.cancelRun()
			w.cancelRun = nil
		}
		w.runCtx = nil
		w.runSig = ""
		w.running = false
		w.leaseWatcherActive = false
		w.lastError = ""
		w.mu.Unlock()
		w.clearBatchTimer()
		w.releaseIntakeLease(context.Background())
		return
	}
	w.mu.Unlock()

	// Multi-host single-leader intake lease: only the holder of worker:dingtalk_intake runs active streams.
	if !w.acquireOrRenewIntakeLease(parentCtx) {
		w.mu.Lock()
		w.runGen++
		if w.cancelRun != nil {
			w.cancelRun()
			w.cancelRun = nil
		}
		w.runCtx = nil
		w.runSig = ""
		w.running = false
		w.leaseWatcherActive = false
		w.lastError = ""
		w.mu.Unlock()
		w.clearBatchTimer()
		return
	}

	w.mu.Lock()
	sig := fmt.Sprintf("%s|%v|%v", bin, cfg.DingTalkWatchDirect, cfg.DingTalkWatchGroup)
	if w.running && w.cancelRun != nil && w.runSig == sig {
		w.maybeStartLeaseWatcherLocked()
		w.mu.Unlock()
		return
	}
	if parentCtx.Err() != nil {
		w.runGen++
		oldCancel := w.cancelRun
		w.cancelRun = nil
		w.runCtx = nil
		w.runSig = ""
		w.running = false
		w.leaseWatcherActive = false
		w.streamWG = nil
		w.mu.Unlock()
		if oldCancel != nil {
			oldCancel()
		}
		return
	}
	// Restart listeners cleanly when binary path or stream toggles change:
	// cancel the previous generation and wait (bounded) for its streamWG to drain before launching a replacement.
	w.runGen++
	myGen := w.runGen
	if w.cancelRun != nil || w.streamWG != nil {
		oldCancel := w.cancelRun
		oldWG := w.streamWG
		w.cancelRun = nil
		w.runCtx = nil
		w.runSig = ""
		w.running = false
		w.leaseWatcherActive = false
		w.streamWG = nil
		drainTimeout := w.reconcileDrainTimeout
		w.mu.Unlock()
		if oldCancel != nil {
			oldCancel()
		}
		if oldWG != nil {
			w.waitStreamWG(parentCtx, oldWG, drainTimeout)
		}
		w.mu.Lock()
		if parentCtx.Err() != nil || w.runGen != myGen || (w.running && w.cancelRun != nil && w.runSig == sig) {
			if w.running && w.cancelRun != nil && w.runSig == sig {
				w.maybeStartLeaseWatcherLocked()
			}
			w.mu.Unlock()
			return
		}
	}
	listeners := []struct {
		kind string
		args []string
	}{
		{"at-me", []string{"event", "+listen-im", "--kind", "at-me", "-f", "ndjson"}},
	}
	if cfg.DingTalkWatchDirect {
		listeners = append(listeners, struct {
			kind string
			args []string
		}{"direct", []string{"event", "+listen-im", "--kind", "all-direct", "-f", "ndjson"}})
	}
	if cfg.DingTalkWatchGroup {
		listeners = append(listeners, struct {
			kind string
			args []string
		}{"group", []string{"event", "+listen-im", "--kind", "all-group", "-f", "ndjson"}})
	}

	runCtx, cancel := context.WithCancel(parentCtx)
	wg := &sync.WaitGroup{}
	wg.Add(1)
	streamFn := w.runStreamFn
	w.runCtx = runCtx
	w.cancelRun = cancel
	w.runSig = sig
	w.running = true
	w.leaseWatcherActive = false
	w.streamWG = wg
	w.lastError = ""
	w.maybeStartLeaseWatcherLocked()
	w.mu.Unlock()
	w.clearBatchTimer()
	w.invalidateCaches()

	go func(wg *sync.WaitGroup) {
		defer wg.Done()
		for idx, l := range listeners {
			if runCtx.Err() != nil {
				return
			}
			wg.Add(1)
			go func(kind string, args []string) {
				defer wg.Done()
				if streamFn != nil {
					streamFn(runCtx, kind, args)
					return
				}
				w.runStream(runCtx, kind, args)
			}(l.kind, l.args)
			if idx == 0 {
				// Give the first listener enough time to initialize the shared dws `_bus` named pipe
				// before starting direct/group consumers so they never race on Windows pipe creation (exit status 5).
				select {
				case <-runCtx.Done():
					return
				case <-time.After(3500 * time.Millisecond):
				}
			} else {
				select {
				case <-runCtx.Done():
					return
				case <-time.After(1200 * time.Millisecond):
				}
			}
		}
	}(wg)
}

func (w *dingTalkWorker) clearBatchTimer() {
	w.batchMu.Lock()
	if w.batchTimer != nil {
		w.batchTimer.Stop()
		w.batchTimer = nil
	}
	for k, tm := range w.cidTimers {
		if tm != nil {
			tm.Stop()
		}
		delete(w.cidTimers, k)
	}
	w.cidFireAt = map[string]time.Time{}
	w.cidFirstAt = map[string]time.Time{}
	w.batchFireAt = time.Time{}
	dropped := w.pending
	w.pending = map[string][]dingTalkQueuedEvent{}
	w.batchMu.Unlock()

	// Release in-flight flags for any cleared pending events so fallback poll can pick them up cleanly
	if len(dropped) > 0 {
		w.seenMu.Lock()
		for _, list := range dropped {
			for _, ev := range list {
				w.releaseInFlightEventLocked(ev)
			}
		}
		w.seenMu.Unlock()
	}
}

func (w *dingTalkWorker) invalidateCaches() {
	w.cacheMu.Lock()
	w.cfgCacheAt = time.Time{}
	w.activeCIDAt = time.Time{}
	w.cacheMu.Unlock()
}

func (w *dingTalkWorker) getCachedSettings(ctx context.Context) domain.AppSettings {
	w.cacheMu.Lock()
	if !w.cfgCacheAt.IsZero() && time.Since(w.cfgCacheAt) < 5*time.Second {
		cfg := w.cfgCache
		w.cacheMu.Unlock()
		return cfg
	}
	w.cacheMu.Unlock()
	cfg, err := w.sched.store.LoadSettings(ctx)
	if err == nil {
		w.cacheMu.Lock()
		w.cfgCache = cfg
		w.cfgCacheAt = time.Now()
		w.cacheMu.Unlock()
	}
	return cfg
}

func (w *dingTalkWorker) getCachedActiveCIDs(ctx context.Context) map[string]bool {
	w.cacheMu.Lock()
	if !w.activeCIDAt.IsZero() && time.Since(w.activeCIDAt) < 8*time.Second {
		cp := make(map[string]bool, len(w.activeCIDCache))
		for k, v := range w.activeCIDCache {
			cp[k] = v
		}
		w.cacheMu.Unlock()
		return cp
	}
	w.cacheMu.Unlock()
	fresh := w.activeConversationCIDs(ctx)
	w.cacheMu.Lock()
	w.activeCIDCache = fresh
	w.activeCIDAt = time.Now()
	w.cacheMu.Unlock()
	return fresh
}

func (w *dingTalkWorker) Stop() {
	w.mu.Lock()
	w.runGen++
	if w.cancelRun != nil {
		w.cancelRun()
		w.cancelRun = nil
	}
	w.runCtx = nil
	w.runSig = ""
	w.running = false
	w.leaseWatcherActive = false
	wg := w.streamWG
	w.streamWG = nil
	w.mu.Unlock()
	w.clearBatchTimer()
	w.flushPersistedProcessedMsgIDs(context.Background())
	w.releaseIntakeLease(context.Background())
	if wg == nil {
		return
	}
	// Wait briefly (up to 3s) for dws.exe child processes to exit so upgrades never hit Windows file locks.
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

// RestartStreams forces a clean reconnect of all dws real-time listeners (used after OS sleep/wake).
func (w *dingTalkWorker) RestartStreams(parentCtx context.Context) {
	cfg, err := w.sched.store.LoadSettings(parentCtx)
	if err != nil {
		return
	}
	w.mu.Lock()
	w.runSig = ""
	w.mu.Unlock()
	w.Reconcile(parentCtx, cfg)
}

func isTransientDWSBusRace(errHint string) bool {
	low := strings.ToLower(strings.TrimSpace(errHint))
	if low == "" {
		return false
	}
	return strings.Contains(low, "discover bus") ||
		strings.Contains(low, "busctl") ||
		strings.Contains(low, "dialpipe") ||
		strings.Contains(low, "exit status 5")
}

func (w *dingTalkWorker) clearStreamErrorIfHealthy(kind string) {
	w.mu.Lock()
	changed := false
	if w.lastError != "" && (strings.Contains(w.lastError, "dws "+kind) || isTransientDWSBusRace(w.lastError)) {
		w.lastError = ""
		changed = true
	}
	w.mu.Unlock()
	if changed && w.sched != nil {
		w.sched.emit("state:changed", nil)
	}
}

func (w *dingTalkWorker) runStream(ctx context.Context, kind string, args []string) {
	backoff := 5 * time.Second
	busRaceStreak := 0
	for ctx.Err() == nil {
		cfg, _ := w.sched.store.LoadSettings(ctx)
		bin := sources.FindDWSBinary(cfg.DWSPath)
		if bin == "" {
			w.mu.Lock()
			w.lastError = "未检测到本机 dws CLI"
			w.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
				continue
			}
		}

		started := time.Now()
		cmdCtx, cmdCancel := context.WithCancel(ctx)
		// Launch dws inside StarHelmHeadless via StartHiddenProcess (which also binds a per-process
		// KILL_ON_JOB_CLOSE Job Object) so neither dws.exe nor its detached grandchild `dws.exe event _bus`
		// can ever flash a black console window or leak zombie listeners.
		proc, err := sysutil.StartHiddenProcess(cmdCtx, bin, args, "", nil)
		if err != nil {
			cmdCancel()
			w.mu.Lock()
			w.lastError = fmt.Sprintf("启动 dws %s 监听失败: %v", kind, err)
			w.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				continue
			}
		}
		// Keep stdin pipe open while the stream runs (matching dws-webhook-bridge.py) so dws never sees premature EOF.
		stdinPipe := proc.Stdin
		stdout := proc.Stdout
		stderrPipe := proc.Stderr

		// `dws event +listen-im -f ndjson` is silent on stderr once connected; if the listener stays alive
		// cleanly for 12s, automatically clear any stale startup/reconnect error for this stream.
		go func(aliveCtx context.Context, k string) {
			select {
			case <-aliveCtx.Done():
				return
			case <-time.After(12 * time.Second):
				w.clearStreamErrorIfHealthy(k)
			}
		}(cmdCtx, kind)

		var stderrMu sync.Mutex
		var lastStderrLine string
		stderrDone := make(chan struct{})
		if stderrPipe != nil {
			go func() {
				defer close(stderrDone)
				sc := bufio.NewScanner(stderrPipe)
				sc.Buffer(make([]byte, 0, 8*1024), 64*1024)
				for sc.Scan() {
					line := strings.TrimSpace(sc.Text())
					if line == "" {
						continue
					}
					low := strings.ToLower(line)
					if strings.Contains(low, "ready") || strings.Contains(low, "subscribed") || strings.Contains(low, "listening") {
						w.mu.Lock()
						if strings.Contains(w.lastError, kind) {
							w.lastError = ""
						}
						w.mu.Unlock()
						continue
					}
					stderrMu.Lock()
					lastStderrLine = line
					stderrMu.Unlock()
				}
			}()
		} else {
			close(stderrDone)
		}

		// Bounded NDJSON reader: skip oversized (>1MB) lines cleanly instead of aborting with bufio.ErrTooLong pipe deadlock.
		const maxEventBytes = 1024 * 1024
		br := bufio.NewReaderSize(stdout, 64*1024)
		var lineBuf strings.Builder
		oversized := false
		for {
			if ctx.Err() != nil {
				break
			}
			frag, isPrefix, rErr := br.ReadLine()
			if len(frag) > 0 && !oversized {
				if lineBuf.Len()+len(frag) > maxEventBytes {
					oversized = true
					lineBuf.Reset()
				} else {
					lineBuf.Write(frag)
				}
			}
			if !isPrefix {
				if oversized {
					w.mu.Lock()
					w.lastError = fmt.Sprintf("dws %s 收到超长事件(>1MB)，已触发补拉兜底", kind)
					w.mu.Unlock()
					go func() {
						pCtx, pCancel := context.WithTimeout(ctx, 45*time.Second)
						defer pCancel()
						_, _ = w.RunFallbackPoll(pCtx, false)
					}()
				} else if lineBuf.Len() > 0 {
					line := strings.TrimSpace(lineBuf.String())
					if strings.HasPrefix(line, "{") {
						var ev map[string]any
						if json.Unmarshal([]byte(line), &ev) == nil {
							w.handleRawEvent(ctx, kind, ev)
						}
					}
				}
				lineBuf.Reset()
				oversized = false
			}
			if rErr != nil {
				if rErr != io.EOF {
					break
				}
				break
			}
		}
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
		cmdCancel()
		waitErr := proc.Wait()
		<-stderrDone
		if ctx.Err() != nil {
			return
		}
		stderrMu.Lock()
		errHint := lastStderrLine
		stderrMu.Unlock()
		if time.Since(started) > time.Minute {
			busRaceStreak = 0
			w.mu.Lock()
			w.pollFailStreak = 0
			w.mu.Unlock()
		}
		isBusRace := isTransientDWSBusRace(errHint)
		if isBusRace {
			busRaceStreak++
		} else {
			busRaceStreak = 0
		}
		if isBusRace && busRaceStreak <= 2 {
			// Quietly retry transient Windows named-pipe startup race without flashing a sticky red error banner.
			backoff = 3 * time.Second
		} else if errHint != "" && time.Since(started) < time.Minute {
			w.recordRuntimeError(fmt.Sprintf("dws %s 监听中断: %s", kind, errHint), false)
		} else if waitErr != nil && time.Since(started) < 20*time.Second {
			w.recordRuntimeError(fmt.Sprintf("dws %s 监听异常退出: %v", kind, waitErr), false)
		}
		if !isBusRace {
			if time.Since(started) > time.Minute {
				backoff = 5 * time.Second
			} else if backoff < 60*time.Second {
				backoff *= 2
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		// After unexpected stream disconnect & reconnect delay, trigger a debounced background catch-up poll
		// (even for short-lived disconnects) with a generous timeout so gap messages are never lost.
		if w.shouldTriggerReconnectPoll() {
			go func() {
				pCtx, pCancel := context.WithTimeout(ctx, 3*time.Minute)
				defer pCancel()
				_, _ = w.RunFallbackPoll(pCtx, false)
			}()
		}
	}
}

func (w *dingTalkWorker) dedupMark(msgID, kind string) bool {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return false
	}
	prio := dingTalkKindPriority(kind)
	w.seenMu.Lock()
	defer w.seenMu.Unlock()
	if prev, ok := w.seenMsgIDs[msgID]; ok {
		if prev >= prio {
			return true
		}
		w.seenMsgIDs[msgID] = prio
		return false
	}
	// Bounded FIFO eviction (evict oldest 200 when reaching 1000) so recent msgIDs are never wiped in one cliff.
	if len(w.seenMsgIDs) >= 1000 && len(w.seenOrder) >= 200 {
		for _, oldID := range w.seenOrder[:200] {
			delete(w.seenMsgIDs, oldID)
		}
		w.seenOrder = append([]string(nil), w.seenOrder[200:]...)
	}
	w.seenMsgIDs[msgID] = prio
	w.seenOrder = append(w.seenOrder, msgID)
	return false
}

func (w *dingTalkWorker) markInbound(cid string) {
	if cid == "" {
		return
	}
	now := time.Now()
	w.seenMu.Lock()
	if len(w.recentInbound) > 64 {
		for k, ts := range w.recentInbound {
			if now.Sub(ts) > 15*time.Minute {
				delete(w.recentInbound, k)
			}
		}
	}
	w.recentInbound[cid] = now
	w.seenMu.Unlock()
}

func (w *dingTalkWorker) isRecentInbound(cid string) bool {
	if cid == "" {
		return false
	}
	w.seenMu.Lock()
	defer w.seenMu.Unlock()
	ts, ok := w.recentInbound[cid]
	if ok && time.Since(ts) >= 10*time.Minute {
		delete(w.recentInbound, cid)
		return false
	}
	return ok
}

func normalizeDingTalkChannelName(ch string) string {
	s := strings.TrimSpace(ch)
	for _, p := range []string{"钉钉 · ", "钉钉·", "钉钉 - ", "钉钉-"} {
		s = strings.TrimPrefix(s, p)
	}
	s = strings.TrimSpace(s)
	if s == "" || s == "单聊" || s == "钉钉" || s == "群聊" {
		return ""
	}
	return s
}

func (w *dingTalkWorker) activeConversationCIDs(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	tasks, err := w.sched.store.ListTasksLight(ctx)
	if err != nil {
		return out
	}
	for _, t := range tasks {
		if t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
			continue
		}
		for _, k := range sources.ExtractTaskIssueKeys(t) {
			out["issue:"+k] = true
		}
		for _, lc := range t.LinkedContexts {
			if lc.State == "confirmed" && lc.Kind == "dingtalk" {
				if cid := strings.TrimSpace(lc.CID); cid != "" {
					out[cid] = true
				}
				if name := normalizeDingTalkChannelName(lc.Channel); name != "" {
					out["name:"+name] = true
				}
			}
		}
		if t.Source != domain.SourceDingTalkDida {
			continue
		}
		cid := extractDingTalkCIDFromTask(t)
		name := normalizeDingTalkChannelName(t.SourceChannel)
		if cid != "" {
			out[cid] = true
			if name != "" {
				w.rememberCIDName(cid, name)
			}
		}
		if name != "" {
			out["name:"+name] = true
		}
	}
	return out
}

func extractDingTalkCIDFromTask(t domain.Task) string {
	for _, s := range []string{t.DingTalkAnchor, t.ExternalID, t.Description} {
		idx := strings.Index(s, "dingtalk:")
		if idx < 0 {
			continue
		}
		rest := s[idx+len("dingtalk:"):]
		parts := strings.SplitN(rest, ":", 2)
		if len(parts) >= 1 && strings.TrimSpace(parts[0]) != "" {
			return strings.TrimSpace(strings.Fields(parts[0])[0])
		}
	}
	return ""
}

func (w *dingTalkWorker) handleRawEvent(ctx context.Context, kind string, ev map[string]any) {
	if w.sched != nil && w.sched.activeSyncCoord() != nil && !w.acquireOrRenewIntakeLease(ctx) {
		return
	}
	w.clearStreamErrorIfHealthy(kind)
	cfg := w.getCachedSettings(ctx)
	dwsSt, _ := sources.GetCachedDWSStatus(cfg)
	effAliases := sources.EffectiveDingTalkSelfAliases(cfg, dwsSt)
	meta := sources.ExtractDingTalkEventMeta(ev, effAliases, cfg.DingTalkSelfOpenID)
	// Fast pre-filter before hitting SQLite / active-CID cache
	if meta.IsBot || (strings.TrimSpace(meta.Text) == "" && !meta.IsFileOrMedia) {
		return
	}
	// Resolve or remember ConvName BEFORE ShouldAcceptDingTalkEvent so name-based watch groups & active todos always match!
	if strings.TrimSpace(meta.ConvName) != "" {
		w.rememberCIDName(meta.CID, meta.ConvName)
	} else if cachedName := w.lookupCIDName(meta.CID); cachedName != "" {
		meta.ConvName = cachedName
	}
	if kind == "direct" || kind == "group" {
		w.rememberCIDType(meta.CID, kind)
	}
	// Passively learn user's authentic DingTalk phrasing from all self-authored messages (pre-filtered synchronously so noise never hits SQLite)
	if meta.IsSelf && !meta.IsBot && cfg.DingTalkVoiceLearnEnabled {
		if cleanedText, ok := sources.CleanDingTalkVoiceSampleText(meta.Text); ok {
			convType := "group"
			if kind == "direct" || w.lookupCIDType(meta.CID) == "dm" {
				convType = "dm"
			}
			sentAt := time.Now().UTC()
			if parsedTS, ok := sources.ParseDingTalkTime(meta.CreatedAt); ok {
				sentAt = parsedTS.UTC()
			}
			w.sched.EnqueueDingTalkVoiceSample(domain.DingTalkVoiceSample{
				ID:       strings.TrimSpace(meta.MsgID),
				Text:     cleanedText,
				ConvType: convType,
				ConvName: strings.TrimSpace(meta.ConvName),
				Source:   "stream",
				SentAt:   sentAt,
			})
		}
	}
	// Hot-backup for @me stream: if the group stream delivers a message explicitly @mentioning self,
	// promote it to "at-me" immediately instead of waiting for (or risking a drop on) the at-me stream.
	if kind == "group" && !meta.IsSelf && dtMentionsSelf(meta.Text, effAliases) {
		kind = "at-me"
	}
	var activeCIDs map[string]bool
	if kind == "group" || kind == "direct" || kind == "self-reply" || meta.IsSelf {
		activeCIDs = w.getCachedActiveCIDs(ctx)
	}
	effKind, ok := sources.ShouldAcceptDingTalkEvent(kind, meta, cfg, activeCIDs, w.isRecentInbound(meta.CID), time.Now())
	if !ok && !meta.IsBot && kind == "group" && len(activeCIDs) > 0 {
		// Admit group messages that explicitly mention an active task's work-item serial (e.g. WTFP-2041)
		// so Yunxiao/local tasks automatically receive relevant cross-group DingTalk updates.
		for _, ik := range sources.ExtractIssueKeys(meta.Text + "\n" + meta.QuotedText) {
			if activeCIDs["issue:"+ik] {
				effKind = "group"
				ok = true
				break
			}
		}
	}
	if !ok {
		return
	}
	if effKind == "at-me" || effKind == "direct" || effKind == "at-all" {
		w.markInbound(meta.CID)
	}
	// Check committed dedup (never commit until processEventWithAgent succeeds!)
	if w.isAlreadyCommitted(meta.MsgID, effKind) {
		return
	}

	key := meta.CID
	if key == "" {
		key = meta.MsgID
	}
	if key == "" {
		key = fmt.Sprintf("anon:%d", time.Now().UnixNano())
	}
	delay := computeDingTalkDebounceDelay(effKind, meta, cfg)
	w.enqueuePending(ctx, key, effKind, meta, delay)
}

const (
	dmMediaDebounceFloorSec = 20
	dmSlidingBurstMaxWait   = 45 * time.Second
)

func computeDingTalkDebounceDelay(effKind string, meta sources.DingTalkEventMeta, cfg domain.AppSettings) time.Duration {
	delaySec := cfg.DingTalkMsgDebounceSec
	if delaySec < 0 {
		delaySec = 8
	}
	if effKind == "at-me" || effKind == "self-reply" || effKind == "at-all" {
		delaySec = cfg.DingTalkAtMeDebounceSec
		if delaySec < 0 {
			delaySec = 3
		}
		return time.Duration(delaySec) * time.Second
	}
	// When a colleague sends a screenshot/file in a DM, they very often follow up with a 2nd screenshot
	// or explanatory text within 10-20s. Give a slightly longer quiet window so the whole thought coalesces.
	if effKind == "direct" && delaySec > 0 && meta.IsFileOrMedia && delaySec < dmMediaDebounceFloorSec {
		delaySec = dmMediaDebounceFloorSec
	}
	return time.Duration(delaySec) * time.Second
}

func (w *dingTalkWorker) isAlreadyCommitted(msgID, kind string) bool {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return false
	}
	prio := dingTalkKindPriority(kind)
	w.seenMu.Lock()
	defer w.seenMu.Unlock()
	if prev, ok := w.seenMsgIDs[msgID]; ok && prev >= prio {
		return true
	}
	return false
}

func (w *dingTalkWorker) enqueuePending(ctx context.Context, key, effKind string, meta sources.DingTalkEventMeta, delay time.Duration) {
	prio := dingTalkKindPriority(effKind)
	w.batchMu.Lock()
	defer w.batchMu.Unlock()

	list := w.pending[key]
	replaced := false
	if meta.MsgID != "" {
		for i := range list {
			if list[i].meta.MsgID == meta.MsgID {
				// Same message received on multiple streams (e.g. group + at-me): upgrade priority in-place
				if prio >= list[i].prio {
					list[i] = dingTalkQueuedEvent{kind: effKind, prio: prio, meta: meta}
				}
				replaced = true
				break
			}
		}
	}
	if !replaced {
		// Append distinct messages (cap 20 per CID) so rapid multi-message bursts & media+text are NEVER overwritten!
		// When full, evict the oldest lowest-priority item (never dropping a hoisted @me at list[0]) and clean its inFlightMsg.
		if len(list) >= 20 {
			evictIdx := 0
			for i := 1; i < len(list); i++ {
				if list[i].prio < list[evictIdx].prio {
					evictIdx = i
				}
			}
			evicted := list[evictIdx]
			list = append(list[:evictIdx], list[evictIdx+1:]...)
			w.seenMu.Lock()
			w.releaseInFlightEventLocked(evicted)
			w.seenMu.Unlock()
		}
		list = append(list, dingTalkQueuedEvent{kind: effKind, prio: prio, meta: meta})
	}
	// Keep highest-priority event first in list[0] while preserving chronological order within same priority
	bestIdx := 0
	for i := 1; i < len(list); i++ {
		if list[i].prio > list[bestIdx].prio {
			bestIdx = i
		}
	}
	if bestIdx > 0 {
		best := list[bestIdx]
		copy(list[1:bestIdx+1], list[0:bestIdx])
		list[0] = best
	}
	w.pending[key] = list

	if meta.MsgID != "" {
		w.seenMu.Lock()
		if w.inFlightMsg == nil {
			w.inFlightMsg = map[string]bool{}
		}
		w.inFlightMsg[meta.MsgID] = true
		w.seenMu.Unlock()
	}

	now := time.Now()
	fireAt := now.Add(delay)
	if w.cidTimers == nil {
		w.cidTimers = map[string]*time.Timer{}
	}
	if w.cidFireAt == nil {
		w.cidFireAt = map[string]time.Time{}
	}
	if w.cidFirstAt == nil {
		w.cidFirstAt = map[string]time.Time{}
	}
	existingTimer := w.cidTimers[key]
	existingFire := w.cidFireAt[key]
	if existingTimer == nil || !existingFire.After(now) {
		if existingTimer != nil {
			existingTimer.Stop()
		}
		w.cidFirstAt[key] = now
		w.cidFireAt[key] = fireAt
		runCtx := ctx
		cidKey := key
		var timer *time.Timer
		timer = time.AfterFunc(delay, func() {
			if runCtx.Err() != nil {
				w.clearPendingCIDAndInFlight(cidKey, timer)
				return
			}
			w.flushPendingCID(runCtx, cidKey, timer)
		})
		w.cidTimers[key] = timer
		w.batchTimer = timer
	} else if fireAt.Before(existingFire) {
		// Higher-priority event in this conversation needs an earlier debounce flush; pull its timer forward.
		w.cidFireAt[key] = fireAt
		existingTimer.Reset(delay)
	} else if !replaced && effKind == "direct" && len(list) > 0 && list[0].kind == "direct" {
		// Sliding debounce for multi-bubble DMs (e.g. screenshot -> 2nd screenshot -> explanation text),
		// capped at dmSlidingBurstMaxWait from the first message in the burst so it never starves.
		firstAt := w.cidFirstAt[key]
		if firstAt.IsZero() {
			firstAt = now
			w.cidFirstAt[key] = firstAt
		}
		maxFire := firstAt.Add(dmSlidingBurstMaxWait)
		nextFire := fireAt
		if nextFire.After(maxFire) {
			nextFire = maxFire
		}
		if nextFire.After(existingFire) {
			w.cidFireAt[key] = nextFire
			if rem := time.Until(nextFire); rem > 0 {
				existingTimer.Reset(rem)
			}
		}
	}
	w.recomputeEarliestFireLocked()
}

func (w *dingTalkWorker) recomputeEarliestFireLocked() {
	var earliest time.Time
	var anyTimer *time.Timer
	for k, t := range w.cidFireAt {
		if t.IsZero() {
			continue
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
			anyTimer = w.cidTimers[k]
		}
	}
	w.batchFireAt = earliest
	w.batchTimer = anyTimer
}

// coalesceDingTalkBurstEvents merges consecutive messages from the same sender in the same conversation
// (e.g. a peer splitting one topic into 3 short DM bubbles within 60s) into a single combined event
// so AI triage sees the complete thought in one call without bundling unrelated topics or inverting order.
func coalesceDingTalkBurstEvents(items []dingTalkQueuedEvent) []dingTalkQueuedEvent {
	if len(items) <= 1 {
		return items
	}
	// Sort chronologically by CreatedAt (preserving arrival order when timestamps are missing/equal)
	// so priority hoisting in enqueuePending never inverts message text order.
	ordered := append([]dingTalkQueuedEvent(nil), items...)
	sort.SliceStable(ordered, func(i, j int) bool {
		ti, oki := sources.ParseDingTalkTime(ordered[i].meta.CreatedAt)
		tj, okj := sources.ParseDingTalkTime(ordered[j].meta.CreatedAt)
		if oki && okj && !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return false
	})
	var out []dingTalkQueuedEvent
	for _, it := range ordered {
		merged := false
		if len(out) > 0 {
			prev := &out[len(out)-1]
			if it.meta.MsgID != "" && (it.meta.MsgID == prev.meta.MsgID || dtSliceHas(prev.extraMsgIDs, it.meta.MsgID)) {
				if it.prio > prev.prio {
					prev.prio = it.prio
					prev.kind = it.kind
				}
				continue
			}
			sameCID := prev.meta.CID != "" && prev.meta.CID == it.meta.CID
			sameSender := prev.meta.IsSelf == it.meta.IsSelf &&
				(strings.EqualFold(strings.TrimSpace(prev.meta.Sender), strings.TrimSpace(it.meta.Sender)) ||
					(prev.meta.SenderID != "" && prev.meta.SenderID == it.meta.SenderID))
			maxGap := 60 * time.Second
			if prev.kind == "direct" && it.kind == "direct" {
				maxGap = 90 * time.Second
			}
			withinWindow := true
			if t1, ok1 := sources.ParseDingTalkTime(prev.meta.CreatedAt); ok1 {
				if t2, ok2 := sources.ParseDingTalkTime(it.meta.CreatedAt); ok2 {
					diff := t2.Sub(t1)
					if diff < 0 {
						diff = -diff
					}
					withinWindow = diff <= maxGap
				}
			}
			// Never merge across conflicting quoted messages or distinct @mention targets (distinct tasks/topics).
			qPrev := strings.TrimSpace(prev.meta.QuotedText)
			qCur := strings.TrimSpace(it.meta.QuotedText)
			quoteConflict := qPrev != "" && qCur != "" && qPrev != qCur
			mentionConflict := false
			mPrev := sources.ExtractDingTalkAtMentions(prev.meta.Text)
			mCur := sources.ExtractDingTalkAtMentions(it.meta.Text)
			if len(mPrev) > 0 && len(mCur) > 0 && strings.Join(mPrev, ",") != strings.Join(mCur, ",") {
				mentionConflict = true
			}
			if sameCID && sameSender && withinWindow && !quoteConflict && !mentionConflict {
				// Preserve exact owning MsgID for every media ref across merged burst messages
				// before prev.meta.MsgID advances to the newest message in the burst.
				if prev.meta.MediaOwners == nil {
					prev.meta.MediaOwners = map[string]string{}
				}
				if prev.meta.MsgID != "" {
					for _, ref := range sources.ExtractDingTalkMediaRefs(prev.meta.Text) {
						if _, ok := prev.meta.MediaOwners[ref.ResourceID]; !ok {
							prev.meta.MediaOwners[ref.ResourceID] = prev.meta.MsgID
						}
					}
				}
				for rid, omid := range it.meta.MediaOwners {
					if omid != "" {
						if _, ok := prev.meta.MediaOwners[rid]; !ok {
							prev.meta.MediaOwners[rid] = omid
						}
					}
				}
				if it.meta.MsgID != "" {
					for _, ref := range sources.ExtractDingTalkMediaRefs(it.meta.Text) {
						if _, ok := prev.meta.MediaOwners[ref.ResourceID]; !ok {
							prev.meta.MediaOwners[ref.ResourceID] = it.meta.MsgID
						}
					}
				}
				if prev.meta.MsgID != "" && prev.meta.MsgID != it.meta.MsgID {
					prev.extraMsgIDs = append(prev.extraMsgIDs, prev.meta.MsgID)
					prev.meta.MergedMsgIDs = append(prev.meta.MergedMsgIDs, prev.meta.MsgID)
				}
				prev.extraMsgIDs = append(prev.extraMsgIDs, it.extraMsgIDs...)
				prev.meta.MergedMsgIDs = append(prev.meta.MergedMsgIDs, it.extraMsgIDs...)
				if it.meta.MsgID != "" {
					prev.meta.MsgID = it.meta.MsgID
				}
				if it.prio > prev.prio {
					prev.prio = it.prio
					prev.kind = it.kind
				}
				tPrev := strings.TrimSpace(prev.meta.Text)
				tCur := strings.TrimSpace(it.meta.Text)
				if tCur != "" && tCur != tPrev {
					if tPrev == "" {
						prev.meta.Text = tCur
					} else if !strings.Contains(tPrev, tCur) {
						prev.meta.Text = tPrev + "\n" + tCur
					}
				}
				prev.meta.IsFileOrMedia = prev.meta.IsFileOrMedia || it.meta.IsFileOrMedia
				prev.meta.IsForwarded = prev.meta.IsForwarded || it.meta.IsForwarded
				prev.meta.ForwardedCount += it.meta.ForwardedCount
				prev.meta.IsAtAll = prev.meta.IsAtAll || it.meta.IsAtAll
				prev.meta.IsReply = prev.meta.IsReply || it.meta.IsReply
				if strings.TrimSpace(prev.meta.QuotedText) == "" && strings.TrimSpace(it.meta.QuotedText) != "" {
					prev.meta.QuotedText = it.meta.QuotedText
				}
				if strings.TrimSpace(it.meta.CreatedAt) != "" {
					prev.meta.CreatedAt = it.meta.CreatedAt
				}
				merged = true
			}
		}
		if !merged {
			out = append(out, it)
		}
	}
	return out
}

func dtSliceHas(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func (w *dingTalkWorker) clearPendingCIDAndInFlight(key string, timer *time.Timer) {
	w.batchMu.Lock()
	rawList := w.pending[key]
	delete(w.pending, key)
	if timer == nil || w.cidTimers[key] == timer {
		delete(w.cidTimers, key)
		delete(w.cidFireAt, key)
		delete(w.cidFirstAt, key)
	}
	w.recomputeEarliestFireLocked()
	w.batchMu.Unlock()

	if len(rawList) > 0 {
		w.seenMu.Lock()
		for _, ev := range rawList {
			w.releaseInFlightEventLocked(ev)
		}
		w.seenMu.Unlock()
	}
}

func (w *dingTalkWorker) flushPendingCID(ctx context.Context, key string, timer *time.Timer) {
	if ctx.Err() != nil {
		w.clearPendingCIDAndInFlight(key, timer)
		return
	}
	w.batchMu.Lock()
	rawList := w.pending[key]
	delete(w.pending, key)
	if timer == nil || w.cidTimers[key] == timer {
		delete(w.cidTimers, key)
		delete(w.cidFireAt, key)
		delete(w.cidFirstAt, key)
	}
	w.recomputeEarliestFireLocked()
	w.batchMu.Unlock()

	if len(rawList) == 0 {
		return
	}
	// Filter out any already-committed or persisted message BEFORE burst coalescing so an old image/message
	// can never be re-bundled into a newer burst and duplicated.
	filtered := make([]dingTalkQueuedEvent, 0, len(rawList))
	for _, ev := range rawList {
		if ev.meta.MsgID != "" && (w.isAlreadyCommitted(ev.meta.MsgID, ev.kind) || w.alreadyProcessedForKind(ctx, ev.meta.CID, ev.meta.MsgID, ev.kind)) {
			w.seenMu.Lock()
			w.releaseInFlightEventLocked(ev)
			w.seenMu.Unlock()
			continue
		}
		filtered = append(filtered, ev)
	}
	items := coalesceDingTalkBurstEvents(filtered)

	defer func() {
		w.seenMu.Lock()
		for _, it := range items {
			w.releaseInFlightEventLocked(it)
		}
		w.seenMu.Unlock()
	}()

	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		w.processEventWithAgent(ctx, item.kind, item.meta, item.extraMsgIDs...)
	}
}

func (w *dingTalkWorker) flushPending(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	w.batchMu.Lock()
	keys := make([]string, 0, len(w.pending))
	for k := range w.pending {
		keys = append(keys, k)
	}
	w.batchMu.Unlock()
	for _, k := range keys {
		w.flushPendingCID(ctx, k, nil)
	}
}

const (
	dtFallbackCursorKVKey      = "dingtalk_fallback_cursor"
	dtFallbackCursorAtMeKVKey  = "dingtalk_fallback_cursor_atme"
	dtFallbackCursorConvKVKey  = "dingtalk_fallback_cursor_conv"
	dtProcessedMsgIDsKVKey     = "dingtalk_processed_msgids"
	dtFallbackCursorMinAdvance = 60 * time.Second
)

func (w *dingTalkWorker) computeFallbackSince(ctx context.Context, now time.Time, manual bool) time.Time {
	return w.computeFallbackSinceForKey(ctx, dtFallbackCursorKVKey, now, manual)
}

func (w *dingTalkWorker) computeFallbackSinceForKey(ctx context.Context, kvKey string, now time.Time, manual bool) time.Time {
	cfg, _ := w.sched.store.LoadSettings(ctx)
	hrs := cfg.DingTalkCatchupMaxHours
	if hrs < 1 {
		hrs = 24
	} else if hrs > 720 {
		hrs = 720
	}
	maxLookback := time.Duration(hrs) * time.Hour

	if manual {
		return now.Add(-maxLookback)
	}

	raw, _ := w.sched.store.GetKV(ctx, kvKey)
	if strings.TrimSpace(raw) == "" && kvKey != dtFallbackCursorKVKey {
		raw, _ = w.sched.store.GetKV(ctx, dtFallbackCursorKVKey)
	}
	parsed, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	hasCursor := parseErr == nil && !parsed.IsZero()

	// When user disabled offline catch-up ("软件未启动期间不补拉"), never pull messages from before app launch;
	// still keep a 5m overlap for transient disconnects that happen while StarHelm is running.
	if !cfg.DingTalkCatchupEnabled {
		bootFloor := w.bootAt.Add(-1 * time.Minute)
		if w.bootAt.IsZero() || bootFloor.After(now) {
			bootFloor = now.Add(-15 * time.Minute)
		}
		if hasCursor {
			since := parsed.Add(-5 * time.Minute)
			if since.Before(bootFloor) {
				since = bootFloor
			}
			if since.After(now) {
				since = now.Add(-5 * time.Minute)
			}
			return since
		}
		return bootFloor
	}

	if hasCursor {
		since := parsed.Add(-5 * time.Minute) // 5m overlap prevents boundary misses
		if minAllowed := now.Add(-maxLookback); since.Before(minAllowed) {
			since = minAllowed
		}
		if since.After(now) {
			since = now.Add(-15 * time.Minute)
		}
		return since
	}
	// First run without persisted cursor: look back up to 4 hours (capped by maxLookback)
	firstLookback := 4 * time.Hour
	if maxLookback < firstLookback {
		firstLookback = maxLookback
	}
	return now.Add(-firstLookback)
}

type dtPersistedProcessedState struct {
	Order []string       `json:"order"`
	Prios map[string]int `json:"prios"`
}

type dtLegacyProcessedWire struct {
	Order []string       `json:"order"`
	Prios map[string]int `json:"prios"`
}

// MarshalJSON encodes dtPersistedProcessedState in the backward-compatible
// {"order":[...],"prios":{...}} format so <= v0.1.241 peers in a mixed-version
// Sync Space never decode 0 processed msgIDs or re-ingest duplicate DingTalk tasks.
// UnmarshalJSON remains forward/backward compatible with both legacy and compact {"ids":[...],"p":[...]} formats.
func (s dtPersistedProcessedState) MarshalJSON() ([]byte, error) {
	order := s.Order
	if len(order) == 0 && len(s.Prios) > 0 {
		order = make([]string, 0, len(s.Prios))
		for id := range s.Prios {
			if id != "" {
				order = append(order, id)
			}
		}
		sort.Strings(order)
	}
	wire := dtLegacyProcessedWire{
		Order: make([]string, 0, len(order)),
		Prios: make(map[string]int, len(order)),
	}
	seen := make(map[string]struct{}, len(order))
	for _, id := range order {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		wire.Order = append(wire.Order, id)
		wire.Prios[id] = s.Prios[id]
	}
	if len(s.Prios) > len(seen) {
		extra := make([]string, 0, len(s.Prios)-len(seen))
		for id := range s.Prios {
			if id != "" {
				if _, ok := seen[id]; !ok {
					extra = append(extra, id)
				}
			}
		}
		sort.Strings(extra)
		for _, id := range extra {
			wire.Order = append(wire.Order, id)
			wire.Prios[id] = s.Prios[id]
		}
	}
	return json.Marshal(wire)
}

// UnmarshalJSON decodes compact {"ids":[...],"p":[...]}, legacy {"order":[...],"prios":{...}},
// and legacy []string formats into both Order and Prios.
func (s *dtPersistedProcessedState) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	s.Order = nil
	s.Prios = map[string]int{}
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var ids []string
		if err := json.Unmarshal(data, &ids); err != nil {
			return err
		}
		for _, id := range ids {
			if id == "" {
				continue
			}
			if _, exists := s.Prios[id]; !exists {
				s.Order = append(s.Order, id)
				s.Prios[id] = 2
			}
		}
		return nil
	}
	var raw struct {
		IDs   []string       `json:"ids"`
		P     []int          `json:"p"`
		Order []string       `json:"order"`
		Prios map[string]int `json:"prios"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for i, id := range raw.IDs {
		if id == "" {
			continue
		}
		p := 0
		if i < len(raw.P) {
			p = raw.P[i]
		}
		if prev, exists := s.Prios[id]; !exists {
			s.Order = append(s.Order, id)
			s.Prios[id] = p
		} else if p > prev {
			s.Prios[id] = p
		}
	}
	for _, id := range raw.Order {
		if id == "" {
			continue
		}
		if _, exists := s.Prios[id]; !exists {
			s.Order = append(s.Order, id)
			s.Prios[id] = 0
		}
	}
	if len(raw.Prios) > 0 {
		extra := make([]string, 0)
		for id, p := range raw.Prios {
			if id == "" {
				continue
			}
			if prev, exists := s.Prios[id]; !exists {
				extra = append(extra, id)
			} else if p > prev {
				s.Prios[id] = p
			}
		}
		sort.Strings(extra)
		for _, id := range extra {
			s.Order = append(s.Order, id)
			s.Prios[id] = raw.Prios[id]
		}
	}
	return nil
}

func (w *dingTalkWorker) ensurePersistedProcessedCacheLocked(ctx context.Context) {
	if w.sched == nil || w.sched.store == nil {
		if w.cachedProcessedPrios == nil {
			w.cachedProcessedPrios = map[string]int{}
		}
		w.cachedProcessedValid = true
		return
	}
	curSeq := w.sched.store.MutationSeq()
	if w.cachedProcessedValid && w.cachedProcessedSeq == curSeq {
		return
	}
	decoded := map[string]int{}
	raw, _ := w.sched.store.GetKV(ctx, dtProcessedMsgIDsKVKey)
	raw = strings.TrimSpace(raw)
	if raw != "" {
		var st dtPersistedProcessedState
		if json.Unmarshal([]byte(raw), &st) == nil {
			for id, p := range st.Prios {
				if id != "" {
					decoded[id] = p
				}
			}
		}
	}
	w.cachedProcessedPrios = decoded
	w.cachedProcessedSeq = curSeq
	w.cachedProcessedValid = true
	w.cachedProcessedDecodes++
}

func (w *dingTalkWorker) persistedProcessedPrio(ctx context.Context, msgID string) (int, bool) {
	if msgID == "" {
		return 0, false
	}
	w.persistMu.Lock()
	defer w.persistMu.Unlock()
	w.ensurePersistedProcessedCacheLocked(ctx)
	p, ok := w.cachedProcessedPrios[msgID]
	if pp, pok := w.pendingProcessedPrios[msgID]; pok && (!ok || pp > p) {
		p = pp
		ok = true
	}
	return p, ok
}

func (w *dingTalkWorker) loadPersistedProcessedMsgIDs(ctx context.Context) map[string]int {
	w.persistMu.Lock()
	defer w.persistMu.Unlock()
	return w.loadPersistedProcessedMsgIDsLocked(ctx)
}

func (w *dingTalkWorker) loadPersistedProcessedMsgIDsLocked(ctx context.Context) map[string]int {
	w.ensurePersistedProcessedCacheLocked(ctx)
	out := make(map[string]int, len(w.cachedProcessedPrios)+len(w.pendingProcessedPrios))
	for id, p := range w.cachedProcessedPrios {
		out[id] = p
	}
	for id, p := range w.pendingProcessedPrios {
		if id == "" {
			continue
		}
		if prev, ok := out[id]; !ok || p > prev {
			out[id] = p
		}
	}
	return out
}

func (w *dingTalkWorker) persistProcessedMsgIDs(ctx context.Context, kind string, msgIDs ...string) {
	prio := dingTalkKindPriority(kind)
	var clean []string
	for _, mid := range msgIDs {
		if s := strings.TrimSpace(mid); s != "" {
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		return
	}
	w.persistMu.Lock()
	defer w.persistMu.Unlock()

	if w.pendingProcessedPrios == nil {
		w.pendingProcessedPrios = map[string]int{}
	}
	changed := false
	for _, mid := range clean {
		if prev, exists := w.pendingProcessedPrios[mid]; exists {
			if prio > prev {
				w.pendingProcessedPrios[mid] = prio
				changed = true
			}
			continue
		}
		w.pendingProcessedOrder = append(w.pendingProcessedOrder, mid)
		w.pendingProcessedPrios[mid] = prio
		changed = true
	}
	if !changed {
		return
	}
	w.pendingProcessedDirty = true
	delay := w.persistFlushDelay
	if delay <= 0 {
		delay = 8 * time.Second
	}
	if w.pendingProcessedTimer == nil {
		w.pendingProcessedFirstAt = time.Now()
		w.pendingProcessedTimer = time.AfterFunc(delay, func() {
			w.flushPersistedProcessedMsgIDs(context.Background())
		})
	} else if time.Since(w.pendingProcessedFirstAt) < 30*time.Second {
		w.pendingProcessedTimer.Reset(delay)
	}
}

func (w *dingTalkWorker) flushPersistedProcessedMsgIDs(ctx context.Context) {
	w.persistMu.Lock()
	defer w.persistMu.Unlock()

	if w.pendingProcessedTimer != nil {
		w.pendingProcessedTimer.Stop()
		w.pendingProcessedTimer = nil
	}
	w.pendingProcessedFirstAt = time.Time{}
	if !w.pendingProcessedDirty || len(w.pendingProcessedPrios) == 0 {
		w.pendingProcessedDirty = false
		return
	}
	if w.sched == nil || w.sched.store == nil {
		w.pendingProcessedPrios = nil
		w.pendingProcessedOrder = nil
		w.pendingProcessedDirty = false
		return
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}

	raw, _ := w.sched.store.GetKV(ctx, dtProcessedMsgIDsKVKey)
	raw = strings.TrimSpace(raw)
	st := dtPersistedProcessedState{Prios: map[string]int{}}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &st)
		if st.Prios == nil {
			st.Prios = map[string]int{}
		}
	}

	changed := false
	for _, mid := range w.pendingProcessedOrder {
		prio := w.pendingProcessedPrios[mid]
		if prev, exists := st.Prios[mid]; exists {
			if prio > prev {
				st.Prios[mid] = prio
				changed = true
			}
			continue
		}
		st.Order = append(st.Order, mid)
		st.Prios[mid] = prio
		changed = true
	}
	if !changed {
		w.pendingProcessedPrios = nil
		w.pendingProcessedOrder = nil
		w.pendingProcessedDirty = false
		return
	}
	const maxPersisted = 1000
	if len(st.Order) > maxPersisted {
		evict := st.Order[:len(st.Order)-maxPersisted]
		st.Order = append([]string(nil), st.Order[len(st.Order)-maxPersisted:]...)
		for _, oldID := range evict {
			delete(st.Prios, oldID)
		}
	}
	if b, err := json.Marshal(st); err == nil {
		if err := w.sched.store.SetKV(ctx, dtProcessedMsgIDsKVKey, string(b)); err == nil {
			w.pendingProcessedPrios = nil
			w.pendingProcessedOrder = nil
			w.pendingProcessedDirty = false
			cached := make(map[string]int, len(st.Prios))
			for id, p := range st.Prios {
				if id != "" {
					cached[id] = p
				}
			}
			w.cachedProcessedPrios = cached
			w.cachedProcessedSeq = w.sched.store.MutationSeq()
			w.cachedProcessedValid = true
		}
	}
}

func (w *dingTalkWorker) persistProcessedMsgID(ctx context.Context, msgID string) {
	w.persistProcessedMsgIDs(ctx, "direct", msgID)
}

func extractAnchorMsgIDsInto(text string, dst map[string]bool) {
	if text == "" {
		return
	}
	for i := 0; i < len(text); i++ {
		if text[i] != ':' {
			continue
		}
		start := i + 1
		end := start
		for end < len(text) {
			ch := text[end]
			if ch == ' ' || ch == '\n' || ch == '\r' || ch == '\t' || ch == ')' || ch == ']' || ch == '"' || ch == '\'' {
				break
			}
			end++
		}
		if end > start {
			dst[text[start:end]] = true
		}
	}
}

func hasExactAnchorMsgID(text, msgID string) bool {
	if msgID == "" || text == "" {
		return false
	}
	needle := ":" + msgID
	idx := strings.Index(text, needle)
	for idx >= 0 {
		end := idx + len(needle)
		if end == len(text) {
			return true
		}
		next := text[end]
		if next == ' ' || next == '\n' || next == '\r' || next == '\t' || next == ')' || next == ']' || next == '"' || next == '\'' {
			return true
		}
		rest := text[end:]
		off := strings.Index(rest, needle)
		if off < 0 {
			break
		}
		idx = end + off
	}
	return false
}

func isMessageAtOrAfter(ts string, since time.Time) bool {
	if since.IsZero() {
		return true
	}
	parsed, ok := sources.ParseDingTalkTime(ts)
	if !ok {
		return true
	}
	return !parsed.Before(since)
}

// RunFallbackPoll checks recent @me messages, recent private DMs, configured watch groups, and active todo groups
// to catch anything missed during startup, OS sleep/wake, off-hours/weekend, or WebSocket disconnect.
func (w *dingTalkWorker) RunFallbackPoll(ctx context.Context, manual bool) (int, error) {
	w.fallbackMu.Lock()
	defer w.fallbackMu.Unlock()

	if !w.acquireOrRenewIntakeLease(ctx) {
		return 0, nil
	}

	cfg, _ := w.sched.store.LoadSettings(ctx)
	now := time.Now()
	inActive := sources.IsDingTalkActiveTime(cfg, now)
	if !manual && !inActive && !cfg.DingTalkAtMeAlways {
		return 0, nil
	}
	sinceAtMe := w.computeFallbackSinceForKey(ctx, dtFallbackCursorAtMeKVKey, now, manual)
	sinceConv := w.computeFallbackSinceForKey(ctx, dtFallbackCursorConvKVKey, now, manual)
	if w.lastCursorSyncAt.IsZero() {
		for _, k := range []string{dtFallbackCursorKVKey, dtFallbackCursorAtMeKVKey, dtFallbackCursorConvKVKey} {
			if raw, _ := w.sched.store.GetKV(ctx, k); strings.TrimSpace(raw) != "" {
				if parsed, pErr := time.Parse(time.RFC3339, strings.TrimSpace(raw)); pErr == nil && !parsed.IsZero() && !parsed.After(now) {
					if parsed.After(w.lastCursorSyncAt) {
						w.lastCursorSyncAt = parsed
					}
				}
			}
		}
	}
	defer w.flushPersistedProcessedMsgIDs(ctx)

	atMeDays := int(math.Ceil(now.Sub(sinceAtMe).Hours() / 24.0))
	if atMeDays < 1 {
		atMeDays = 1
	} else if atMeDays > 30 {
		atMeDays = 30
	}

	fetchAtMe := w.fetchAtMeFn
	if fetchAtMe == nil {
		fetchAtMe = sources.FetchDingTalkAtMeRecent
	}
	msgs, err := fetchAtMe(ctx, cfg, atMeDays)
	w.mu.Lock()
	w.lastSyncAt = now.Local().Format("15:04:05")
	w.mu.Unlock()
	if err != nil {
		w.recordRuntimeError(err.Error(), manual)
		return 0, err
	}
	w.clearRuntimeError()

	// Build a single in-memory snapshot of DingTalk tasks + persisted processed msgIDs + O(1) knownMsgIDs index
	allTasks, _ := w.sched.store.ListTasksLight(ctx)
	persistedIDs := w.loadPersistedProcessedMsgIDs(ctx)
	activeCIDs := map[string]bool{}
	knownMsgIDs := make(map[string]bool, len(allTasks)*4)
	for _, t := range allTasks {
		if t.Source == domain.SourceDingTalkDida {
			extractAnchorMsgIDsInto(t.DingTalkAnchor, knownMsgIDs)
			extractAnchorMsgIDsInto(t.ExternalID, knownMsgIDs)
			extractAnchorMsgIDsInto(t.Description, knownMsgIDs)
			for _, c := range t.Comments {
				if c.SourceMsgID != "" {
					knownMsgIDs[c.SourceMsgID] = true
				}
			}
			for _, sm := range t.SourceMedia {
				if sm.RemoteMsgID != "" {
					knownMsgIDs[sm.RemoteMsgID] = true
				}
			}
		}
		if t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
			continue
		}
		for _, k := range sources.ExtractTaskIssueKeys(t) {
			activeCIDs["issue:"+k] = true
		}
		for _, lc := range t.LinkedContexts {
			if lc.State == "confirmed" && lc.Kind == "dingtalk" {
				if cid := strings.TrimSpace(lc.CID); cid != "" {
					activeCIDs[cid] = true
				}
				if name := normalizeDingTalkChannelName(lc.Channel); name != "" {
					activeCIDs["name:"+name] = true
				}
			}
		}
		if t.Source != domain.SourceDingTalkDida {
			continue
		}
		if cid := extractDingTalkCIDFromTask(t); cid != "" {
			activeCIDs[cid] = true
		}
		if name := normalizeDingTalkChannelName(t.SourceChannel); name != "" {
			activeCIDs["name:"+name] = true
		}
	}
	isAlreadyInSnapshot := func(msgID, kind string) bool {
		if msgID == "" {
			return false
		}
		if w.isInFlight(msgID) {
			return true
		}
		prio := dingTalkKindPriority(kind)
		if prevPrio, ok := persistedIDs[msgID]; ok && prevPrio >= prio {
			return true
		}
		return knownMsgIDs[msgID]
	}

	created := 0
	handledCount := 0
	rescuedFreshLive := false
	isFreshLiveRescue := func(ts string) bool {
		parsed, ok := sources.ParseDingTalkTime(ts)
		if !ok {
			return false
		}
		age := now.Sub(parsed)
		return age > 35*time.Second && age < 10*time.Minute
	}
	dwsSt, _ := sources.GetCachedDWSStatus(cfg)
	effAliases := sources.EffectiveDingTalkSelfAliases(cfg, dwsSt)

	// Channel 2A: @me messages since atMe watermark (oldest -> newest)
	atMeRetryNeeded := false
	for i := len(msgs) - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			break
		}
		m := msgs[i]
		if m.IsBot {
			continue
		}
		if !isMessageAtOrAfter(m.CreatedAt, sinceAtMe) {
			continue
		}
		if !manual {
			if _, ok := sources.ShouldAcceptDingTalkEventWithOptions("at-me", m, cfg, activeCIDs, false, now, false); !ok {
				continue
			}
		}
		if m.MsgID != "" && (isAlreadyInSnapshot(m.MsgID, "at-me") || w.isAlreadyCommitted(m.MsgID, "at-me")) {
			continue
		}
		handledCount++
		createdNow, retryLater := w.processEventWithAgentOutcome(ctx, "at-me", m, nil)
		if createdNow {
			created++
			if !manual && isFreshLiveRescue(m.CreatedAt) {
				rescuedFreshLive = true
			}
		}
		if retryLater {
			atMeRetryNeeded = true
		}
	}
	// Record whether 2A finished cleanly; cursor KVs are coalesced once at poll end to prevent idle upload storms.
	canAdvanceAtMe := ctx.Err() == nil && !atMeRetryNeeded
	canAdvanceConv := false

	// Channels 2B & 2C: ONLY run when manual or inside active hours; fetch conversations in parallel and
	// advance conv cursor ONLY when every active-conversation fetch succeeded without cancellation!
	if ctx.Err() == nil && (manual || inActive) && (cfg.DingTalkWatchDirect || cfg.DingTalkWatchGroup) {
		convFetchErr := false
		fetchRecentConvs := w.fetchRecentConvsFn
		if fetchRecentConvs == nil {
			fetchRecentConvs = sources.FetchDingTalkRecentConversations
		}
		recentConvs, cErr := fetchRecentConvs(ctx, cfg, sinceConv)
		if cErr != nil {
			convFetchErr = true
			w.recordRuntimeError(cErr.Error(), manual)
		} else {
			w.clearRuntimeError()
			for _, c := range recentConvs {
				w.rememberCIDName(c.CID, c.Name)
				if c.CID != "" && c.Type != "" {
					w.rememberCIDType(c.CID, c.Type)
				}
			}
		}

		msgLimit := 15
		if now.Sub(sinceConv) > 24*time.Hour {
			msgLimit = 50
		} else if now.Sub(sinceConv) > 30*time.Minute {
			msgLimit = 30
		}

		type convPollTarget struct {
			baseKind      string
			cid           string
			convName      string
			nameOnlyWatch bool
		}
		var targets []convPollTarget

		// Channel 2B: Recent private DMs
		if cfg.DingTalkWatchDirect && len(recentConvs) > 0 {
			checkedDMs := 0
			for _, conv := range recentConvs {
				if conv.Type != "direct" || checkedDMs >= 30 {
					continue
				}
				probeMeta := sources.DingTalkEventMeta{CID: conv.CID, ConvName: conv.Name, Sender: conv.Name, Text: "probe"}
				if _, ok := sources.ShouldAcceptDingTalkEventWithOptions("direct", probeMeta, cfg, activeCIDs, false, now, manual); !ok {
					continue
				}
				checkedDMs++
				targets = append(targets, convPollTarget{baseKind: "direct", cid: conv.CID, convName: conv.Name})
			}
		}

		// Channel 2C: Configured watch groups + active DingTalk todo groups + recent non-ignored groups (for @所有人 catch-up)
		if cfg.DingTalkWatchGroup {
			checkedGroupCIDs := map[string]bool{}
			checkedGroupNames := map[string]bool{}
			for _, gName := range cfg.DingTalkWatchGroups {
				gName = strings.TrimSpace(gName)
				if gName == "" || checkedGroupNames[gName] {
					continue
				}
				checkedGroupNames[gName] = true
				matchedCID := ""
				for _, rc := range recentConvs {
					if rc.Type == "group" && strings.EqualFold(strings.TrimSpace(rc.Name), gName) && rc.CID != "" {
						matchedCID = rc.CID
						checkedGroupCIDs[rc.CID] = true
						break
					}
				}
				targets = append(targets, convPollTarget{
					baseKind:      "group",
					cid:           matchedCID,
					convName:      gName,
					nameOnlyWatch: matchedCID == "",
				})
			}
			checkedActiveGroups := 0
			for _, conv := range recentConvs {
				if conv.Type != "group" || checkedActiveGroups >= 25 {
					continue
				}
				if checkedGroupCIDs[conv.CID] || (conv.Name != "" && checkedGroupNames[conv.Name]) {
					continue
				}
				if !activeCIDs[conv.CID] && !(conv.Name != "" && activeCIDs["name:"+conv.Name]) {
					continue
				}
				checkedGroupCIDs[conv.CID] = true
				if conv.Name != "" {
					checkedGroupNames[conv.Name] = true
				}
				checkedActiveGroups++
				targets = append(targets, convPollTarget{baseKind: "group", cid: conv.CID, convName: conv.Name})
			}
			checkedOtherGroups := 0
			for _, conv := range recentConvs {
				if conv.Type != "group" || checkedOtherGroups >= 12 {
					continue
				}
				if checkedGroupCIDs[conv.CID] || (conv.Name != "" && checkedGroupNames[conv.Name]) {
					continue
				}
				probeMeta := sources.DingTalkEventMeta{CID: conv.CID, ConvName: conv.Name, Sender: conv.Name, Text: "@所有人", IsAtAll: true}
				if _, ok := sources.ShouldAcceptDingTalkEventWithOptions("group", probeMeta, cfg, activeCIDs, false, now, manual); !ok {
					continue
				}
				checkedGroupCIDs[conv.CID] = true
				if conv.Name != "" {
					checkedGroupNames[conv.Name] = true
				}
				checkedOtherGroups++
				targets = append(targets, convPollTarget{baseKind: "group", cid: conv.CID, convName: conv.Name})
			}
		}

		// Fetch messages for all target conversations concurrently (bounded 4-worker pool) to slash poll latency.
		type convFetchResult struct {
			target convPollTarget
			msgs   []sources.DingTalkEventMeta
			err    error
		}
		results := make([]convFetchResult, len(targets))
		if len(targets) > 0 {
			sem := make(chan struct{}, 4)
			var wg sync.WaitGroup
			for idx, tg := range targets {
				idx, tg := idx, tg
				wg.Add(1)
				go func() {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-ctx.Done():
						results[idx] = convFetchResult{target: tg, err: ctx.Err()}
						return
					}
					cm, mErr := sources.FetchDingTalkContextMessagesErr(ctx, cfg, tg.cid, tg.convName, msgLimit, sinceConv)
					results[idx] = convFetchResult{target: tg, msgs: cm, err: mErr}
				}()
			}
			wg.Wait()
		}

		var createdMu sync.Mutex
		convRetryNeeded := false
		for _, res := range results {
			if ctx.Err() != nil {
				convFetchErr = true
				break
			}
			if res.err != nil {
				// Ignore a renamed/stale name-only watch group so it cannot freeze the global cursor forever,
				// but DO block cursor advancement when any real active CID fetch fails!
				if !res.target.nameOnlyWatch {
					convFetchErr = true
				}
				continue
			}
			var queued []dingTalkQueuedEvent
			for i := len(res.msgs) - 1; i >= 0; i-- {
				m := res.msgs[i]
				if m.CID == "" {
					m.CID = res.target.cid
				}
				if m.ConvName == "" {
					m.ConvName = res.target.convName
				}
				if !isMessageAtOrAfter(m.CreatedAt, sinceConv) {
					continue
				}
				if m.IsBot || m.MsgID == "" {
					continue
				}
				reqKind := res.target.baseKind
				if m.IsSelf {
					if !cfg.DingTalkWatchSelfReply {
						continue
					}
					// Keep "direct" when polling a DM so ShouldAcceptDingTalkEventWithOptions recognizes Strategy A
					// self-review cues ("好，我看下") in DMs before promoting effKind to "self-reply".
					if reqKind != "direct" {
						reqKind = "self-reply"
					}
				} else if reqKind == "group" && dtMentionsSelf(m.Text, effAliases) {
					// Promote @self mentions inside polled groups to at-me so Channel 2C serves as a true hot-backup for 2A.
					reqKind = "at-me"
				}
				effKind, ok := sources.ShouldAcceptDingTalkEventWithOptions(reqKind, m, cfg, activeCIDs, false, now, manual)
				if !ok && !m.IsBot && reqKind == "group" && len(activeCIDs) > 0 {
					for _, ik := range sources.ExtractIssueKeys(m.Text + "\n" + m.QuotedText) {
						if activeCIDs["issue:"+ik] {
							effKind = "group"
							ok = true
							break
						}
					}
				}
				if !ok {
					continue
				}
				if isAlreadyInSnapshot(m.MsgID, effKind) || w.isAlreadyCommitted(m.MsgID, effKind) {
					continue
				}
				queued = append(queued, dingTalkQueuedEvent{kind: effKind, prio: dingTalkKindPriority(effKind), meta: m})
			}
			for _, ev := range coalesceDingTalkBurstEvents(queued) {
				if ctx.Err() != nil {
					convFetchErr = true
					break
				}
				// Reuse already-fetched conversation messages directly (sliced to <= ev.meta.CreatedAt inside worker).
				handledCount++
				createdNow, retryLater := w.processEventWithAgentOutcome(ctx, ev.kind, ev.meta, res.msgs, ev.extraMsgIDs...)
				if createdNow {
					createdMu.Lock()
					created++
					createdMu.Unlock()
					if !manual && (ev.kind == "at-me" || ev.kind == "direct" || ev.kind == "at-all") && isFreshLiveRescue(ev.meta.CreatedAt) {
						rescuedFreshLive = true
					}
				}
				if retryLater {
					convRetryNeeded = true
				}
			}
		}

		// Record whether 2B/2C finished cleanly without cancellation or degraded timeout skips.
		canAdvanceConv = ctx.Err() == nil && !convFetchErr && !convRetryNeeded
	}

	// Flush debounced processed msgIDs and coalesce all 3 cursor KV writes at poll end ONLY when
	// messages were actually handled or >=30m elapsed since the last cursor sync, and the cursor
	// timestamp actually advanced by at least 60s.
	w.flushPersistedProcessedMsgIDs(ctx)
	if (canAdvanceAtMe || canAdvanceConv) && (handledCount > 0 || w.lastCursorSyncAt.IsZero() || now.Sub(w.lastCursorSyncAt) >= 30*time.Minute) {
		cursorTS := now.Format(time.RFC3339)
		wroteAny := false
		if canAdvanceAtMe {
			if w.writeFallbackCursorThrottled(ctx, dtFallbackCursorAtMeKVKey, now, cursorTS) {
				wroteAny = true
			}
		}
		if canAdvanceConv {
			if w.writeFallbackCursorThrottled(ctx, dtFallbackCursorConvKVKey, now, cursorTS) {
				wroteAny = true
			}
			if w.writeFallbackCursorThrottled(ctx, dtFallbackCursorKVKey, now, cursorTS) {
				wroteAny = true
			}
		}
		if wroteAny {
			w.lastCursorSyncAt = now
		}
	}

	// Self-heal silent WebSocket stalls: if periodic fallback rescued a fresh live-eligible message while streams
	// are supposedly running, restart dws streams cleanly (debounced 10m).
	if !manual && rescuedFreshLive {
		w.maybeSelfHealStreams()
	}

	if created > 0 || manual {
		w.sched.emit("state:changed", nil)
	}
	return created, nil
}

// writeFallbackCursorThrottled persists a DingTalk fallback cursor KV only when the cursor
// timestamp has advanced by at least dtFallbackCursorMinAdvance (60s) from the stored value.
func (w *dingTalkWorker) writeFallbackCursorThrottled(ctx context.Context, kvKey string, now time.Time, cursorTS string) bool {
	if w == nil || w.sched == nil || w.sched.store == nil {
		return false
	}
	if prevRaw, err := w.sched.store.GetKV(ctx, kvKey); err == nil {
		prevTrim := strings.TrimSpace(prevRaw)
		if prevTrim == cursorTS {
			return false
		}
		if prevTS, pErr := time.Parse(time.RFC3339, prevTrim); pErr == nil && !prevTS.IsZero() {
			if now.Sub(prevTS) < dtFallbackCursorMinAdvance {
				return false
			}
		}
	}
	return w.sched.store.SetKV(ctx, kvKey, cursorTS) == nil
}

func isWithinRecentHours(ts string, hours int) bool {
	parsed, ok := sources.ParseDingTalkTime(ts)
	if !ok {
		return true
	}
	return time.Since(parsed) <= time.Duration(hours)*time.Hour
}

func (w *dingTalkWorker) alreadyProcessed(ctx context.Context, cid, msgID string) bool {
	return w.alreadyProcessedForKind(ctx, cid, msgID, "direct")
}

func (w *dingTalkWorker) alreadyProcessedForKind(ctx context.Context, cid, msgID, kind string) bool {
	if msgID == "" {
		return false
	}
	prio := dingTalkKindPriority(kind)
	if prevPrio, ok := w.persistedProcessedPrio(ctx, msgID); ok && prevPrio >= prio {
		return true
	}
	extID := fmt.Sprintf("dingtalk:%s:%s", cid, msgID)
	if t, _ := w.sched.store.FindByExternalID(ctx, domain.SourceDingTalkDida, extID); t != nil {
		return true
	}
	tasks, err := w.sched.store.ListTasksLight(ctx)
	if err != nil {
		return false
	}
	for _, t := range tasks {
		if t.Source != domain.SourceDingTalkDida {
			continue
		}
		if hasExactAnchorMsgID(t.DingTalkAnchor, msgID) || hasExactAnchorMsgID(t.ExternalID, msgID) || hasExactAnchorMsgID(t.Description, msgID) {
			return true
		}
		for _, c := range t.Comments {
			if c.SourceMsgID != "" && c.SourceMsgID == msgID {
				return true
			}
		}
		for _, sm := range t.SourceMedia {
			if sm.RemoteMsgID != "" && sm.RemoteMsgID == msgID {
				return true
			}
		}
	}
	return false
}

func (w *dingTalkWorker) openTasksForCID(ctx context.Context, cid, convName string) []domain.Task {
	open, _ := w.tasksForCID(ctx, cid, convName)
	return open
}

func (w *dingTalkWorker) tasksForCID(ctx context.Context, cid, convName string) (open []domain.Task, recentClosed []domain.Task) {
	tasks, err := w.sched.store.ListTasksLight(ctx)
	if err != nil {
		return nil, nil
	}
	normConv := normalizeDingTalkChannelName(convName)
	recentCutoff := time.Now().Add(-6 * time.Hour)
	for _, t := range tasks {
		if t.Source != domain.SourceDingTalkDida {
			continue
		}
		tCID := extractDingTalkCIDFromTask(t)
		matched := false
		if cid != "" && tCID != "" {
			matched = tCID == cid
		} else if normConv != "" && normalizeDingTalkChannelName(t.SourceChannel) == normConv {
			matched = true
		}
		if !matched {
			continue
		}
		if t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
			refTime := t.UpdatedAt
			if t.CompletedAt != nil && !t.CompletedAt.IsZero() {
				refTime = *t.CompletedAt
			}
			if !refTime.IsZero() && refTime.After(recentCutoff) && len(recentClosed) < 5 {
				recentClosed = append(recentClosed, t)
			}
			continue
		}
		open = append(open, t)
	}
	return open, recentClosed
}

func resolveValidTargetTask(rawID string, existing []domain.Task) (string, bool) {
	targetID := strings.TrimSpace(rawID)
	if targetID == "" {
		return "", false
	}
	for _, et := range existing {
		if et.ID == targetID {
			return targetID, true
		}
	}
	return "", false
}

func buildPendingMediaStubs(items []dingTalkMediaDownloadItem) []domain.SourceMedia {
	if len(items) == 0 {
		return nil
	}
	out := make([]domain.SourceMedia, 0, len(items))
	seenCanon := map[string]bool{}
	for _, it := range items {
		canon := sources.CanonicalDingTalkMediaKey(it.Ref.ResourceID)
		if canon != "" && seenCanon[canon] {
			continue
		}
		if canon != "" {
			seenCanon[canon] = true
		}
		isImg := it.Ref.Kind == "image"
		kind := "file"
		remoteURL := "dingtalk-file://" + it.Ref.IDType + ":" + it.Ref.ResourceID
		if isImg {
			kind = "image"
			if it.Ref.IDType == "fileId" {
				remoteURL = "dingtalk-media://fileId:" + it.Ref.ResourceID
			} else {
				remoteURL = "dingtalk-media://" + it.Ref.ResourceID
			}
		}
		name := strings.TrimSpace(it.Ref.Label)
		if name == "" || name == "图片消息" || name == "视频消息" || name == "文件消息" || name == "语音消息" {
			name = "dingtalk-" + it.Ref.Kind
		}
		out = append(out, domain.SourceMedia{
			ID:          sources.StableMediaID("dt_m", dtFirstNonEmpty(canon, it.Ref.ResourceID)),
			Name:        name,
			Kind:        kind,
			Source:      "dingtalk",
			RemoteID:    it.Ref.ResourceID,
			RemoteURL:   remoteURL,
			RemoteCID:   it.CID,
			RemoteMsgID: it.MsgID,
			Inline:      isImg,
		})
	}
	return out
}

func resolveMediaOwnerMsgID(resID string, meta sources.DingTalkEventMeta, ctxMsgs []sources.DingTalkEventMeta) string {
	resID = strings.TrimSpace(resID)
	if resID != "" {
		if om := strings.TrimSpace(meta.MediaOwners[resID]); om != "" {
			return om
		}
		for _, cm := range ctxMsgs {
			if om := strings.TrimSpace(cm.MediaOwners[resID]); om != "" {
				return om
			}
			if cm.MsgID != "" && strings.Contains(cm.Text, resID) {
				return cm.MsgID
			}
		}
	}
	return meta.MsgID
}

func (w *dingTalkWorker) processEventWithAgent(ctx context.Context, kind string, meta sources.DingTalkEventMeta, extraMsgIDs ...string) bool {
	created, _ := w.processEventWithAgentOutcome(ctx, kind, meta, nil, extraMsgIDs...)
	return created
}

func (w *dingTalkWorker) processEventWithAgentCtx(ctx context.Context, kind string, meta sources.DingTalkEventMeta, prefetchedCtx []sources.DingTalkEventMeta, extraMsgIDs ...string) bool {
	created, _ := w.processEventWithAgentOutcome(ctx, kind, meta, prefetchedCtx, extraMsgIDs...)
	return created
}

// sliceContextUpToEvent returns only context messages at or before meta.CreatedAt (+5s tolerance for burst ties),
// preventing future messages in a multi-message fallback batch from leaking into earlier messages' triage prompts.
func sliceContextUpToEvent(msgs []sources.DingTalkEventMeta, meta sources.DingTalkEventMeta) []sources.DingTalkEventMeta {
	if len(msgs) == 0 {
		return nil
	}
	metaTS, hasMetaTS := sources.ParseDingTalkTime(meta.CreatedAt)
	if !hasMetaTS {
		return append([]sources.DingTalkEventMeta(nil), msgs...)
	}
	cutoff := metaTS.Add(5 * time.Second)
	out := make([]sources.DingTalkEventMeta, 0, len(msgs))
	for _, cm := range msgs {
		if cm.MsgID != "" && (cm.MsgID == meta.MsgID || dtSliceHas(meta.MergedMsgIDs, cm.MsgID)) {
			out = append(out, cm)
			continue
		}
		if cmTS, ok := sources.ParseDingTalkTime(cm.CreatedAt); ok && cmTS.After(cutoff) {
			continue
		}
		out = append(out, cm)
	}
	return out
}

func mergeDedupContextMsgs(primary, fetched []sources.DingTalkEventMeta) []sources.DingTalkEventMeta {
	if len(fetched) == 0 {
		return primary
	}
	seen := map[string]bool{}
	out := make([]sources.DingTalkEventMeta, 0, len(primary)+len(fetched))
	add := func(m sources.DingTalkEventMeta) {
		k := strings.TrimSpace(m.MsgID)
		if k != "" {
			if seen[k] {
				return
			}
			seen[k] = true
		}
		out = append(out, m)
	}
	for _, m := range primary {
		add(m)
	}
	for _, m := range fetched {
		add(m)
	}
	return out
}

func (w *dingTalkWorker) processEventWithAgentOutcome(ctx context.Context, kind string, meta sources.DingTalkEventMeta, prefetchedCtx []sources.DingTalkEventMeta, extraMsgIDs ...string) (created bool, retryNeeded bool) {
	// Serialize per-CID (avoid race within the same conversation) while allowing up to 3 distinct
	// conversations to triage concurrently so live @me / DM messages aren't blocked by other chats.
	unlockCID := w.lockCID(dtFirstNonEmpty(meta.CID, meta.ConvName, meta.MsgID))
	defer unlockCID()
	releaseSlot, ok := w.acquireTriageSlot(ctx)
	if !ok {
		return false, true
	}
	defer releaseSlot()

	// Only skip early when meta.MsgID AND every coalesced extraMsgID are already processed at >= this priority.
	if meta.MsgID != "" && w.alreadyProcessedForKind(ctx, meta.CID, meta.MsgID, kind) {
		allExtrasDone := true
		for _, mid := range extraMsgIDs {
			if mid = strings.TrimSpace(mid); mid != "" && !w.alreadyProcessedForKind(ctx, meta.CID, mid, kind) {
				allExtrasDone = false
				break
			}
		}
		if allExtrasDone {
			w.dedupMark(meta.MsgID, kind)
			for _, mid := range extraMsgIDs {
				w.dedupMark(mid, kind)
			}
			return false, false
		}
	}

	cfg, _ := w.sched.store.LoadSettings(ctx)
	w.sched.mu.Lock()
	stations := append([]domain.StationProbe(nil), w.sched.stations...)
	w.sched.mu.Unlock()

	for _, mid := range extraMsgIDs {
		if mid = strings.TrimSpace(mid); mid != "" {
			dup := false
			for _, ex := range meta.MergedMsgIDs {
				if ex == mid {
					dup = true
					break
				}
			}
			if !dup {
				meta.MergedMsgIDs = append(meta.MergedMsgIDs, mid)
			}
		}
	}

	// Slice prefetchedCtx to <= meta.CreatedAt so future messages never leak into earlier turns,
	// and backfill full 12-message history when prefetchedCtx has fewer than 4 preceding messages.
	ctxMsgs := sliceContextUpToEvent(prefetchedCtx, meta)
	precedingCount := 0
	for _, cm := range ctxMsgs {
		if cm.MsgID != "" && (cm.MsgID == meta.MsgID || dtSliceHas(meta.MergedMsgIDs, cm.MsgID)) {
			continue
		}
		precedingCount++
	}
	if precedingCount < 4 {
		fetched := sources.FetchDingTalkContextMessages(ctx, cfg, meta.CID, meta.ConvName, 12)
		ctxMsgs = sliceContextUpToEvent(mergeDedupContextMsgs(ctxMsgs, fetched), meta)
	}
	existing, recentClosed := w.tasksForCID(ctx, meta.CID, meta.ConvName)
	// Resolve missing conversation name from context messages, CID cache, or existing tasks sharing the same CID
	if strings.TrimSpace(meta.ConvName) != "" {
		w.rememberCIDName(meta.CID, meta.ConvName)
	}
	if strings.TrimSpace(meta.ConvName) == "" {
		if cachedName := w.lookupCIDName(meta.CID); cachedName != "" {
			meta.ConvName = cachedName
		}
	}
	if strings.TrimSpace(meta.ConvName) == "" {
		for _, cm := range ctxMsgs {
			if n := strings.TrimSpace(cm.ConvName); n != "" {
				meta.ConvName = n
				w.rememberCIDName(meta.CID, n)
				break
			}
		}
	}
	if strings.TrimSpace(meta.ConvName) == "" && meta.CID != "" {
		for _, et := range existing {
			if n := normalizeDingTalkChannelName(et.SourceChannel); n != "" {
				meta.ConvName = n
				w.rememberCIDName(meta.CID, n)
				break
			}
		}
	}

	if strings.TrimSpace(meta.ConvName) == "" && meta.IsSelf {
		for i := len(ctxMsgs) - 1; i >= 0; i-- {
			if !ctxMsgs[i].IsSelf && !ctxMsgs[i].IsBot && strings.TrimSpace(ctxMsgs[i].Sender) != "" {
				meta.ConvName = strings.TrimSpace(ctxMsgs[i].Sender)
				w.rememberCIDName(meta.CID, meta.ConvName)
				break
			}
		}
	}

	commitDone := func() {
		allIDs := make([]string, 0, 1+len(extraMsgIDs))
		if meta.MsgID != "" {
			w.dedupMark(meta.MsgID, kind)
			allIDs = append(allIDs, meta.MsgID)
		}
		for _, mid := range extraMsgIDs {
			if strings.TrimSpace(mid) != "" {
				w.dedupMark(mid, kind)
				allIDs = append(allIDs, mid)
			}
		}
		w.persistProcessedMsgIDs(ctx, kind, allIDs...)
	}

	// Strategy A & B zero-LLM gates: when a self-reply entered triage with no existing open task in this
	// conversation, require grounded peer context before invoking the AI engine:
	// - Strategy A ("好，我看下"): peer document/link/file/forwarded share within 6h
	// - Strategy B ("我给你改吧" / "我来处理"): substantive peer request/issue within 15m
	if kind == "self-reply" && len(existing) == 0 {
		isTakeover := sources.IsSelfActionTakeoverCue(meta.Text)
		isReview := sources.IsSelfReviewCue(meta.Text)
		if isTakeover || isReview {
			okTakeover := false
			if isTakeover {
				okTakeover, _ = sources.HasRecentPeerActionRequest(meta, ctxMsgs, 15*time.Minute)
			}
			okReview := false
			if !okTakeover && isReview {
				okReview, _ = sources.HasRecentPeerReviewableShare(meta, ctxMsgs, 6*time.Hour)
			}
			if !okTakeover && !okReview {
				commitDone()
				return false, false
			}
		}
	}

	// Cross-source & cross-conversation correlation: link relevant DingTalk messages into active
	// Yunxiao/local/other-conv tasks (high-confidence issue-key auto-link, semantic match -> suggestion card).
	msgTimePre, hasMsgTimePre := sources.ParseDingTalkTime(meta.CreatedAt)
	if hasMsgTimePre && msgTimePre.After(time.Now().Add(2*time.Minute)) {
		hasMsgTimePre = false
	}
	corrEventTime := time.Now()
	if hasMsgTimePre {
		corrEventTime = msgTimePre
	}
	if absorbedByIssueKey := w.correlateDingTalkEventToOtherTasks(ctx, cfg, meta, ctxMsgs, corrEventTime, len(existing) == 0); absorbedByIssueKey {
		commitDone()
		return false, false
	}

	dwsSt, _ := sources.GetCachedDWSStatus(cfg)
	effAliases := sources.EffectiveDingTalkSelfAliases(cfg, dwsSt)
	triageImages, cleanupTriageImages := w.downloadTriageImages(ctx, cfg, kind, meta, ctxMsgs)
	defer cleanupTriageImages()
	dec, engine, triageErr := sources.TriageDingTalkWithAgent(ctx, cfg, stations, sources.DingTalkTriageInput{
		EventKind:         kind,
		Meta:              meta,
		ContextMsgs:       ctxMsgs,
		ExistingTasks:     existing,
		RecentClosedTasks: recentClosed,
		SelfAliases:       effAliases,
		CurrentTimeStr:    time.Now().Local().Format("2006-01-02 15:04 (Mon)"),
		ImagePaths:        triageImages,
	})
	usedFallback := engine == "内置规则兜底" && triageErr != nil

	nowStr := time.Now().Local().Format("15:04")
	ch := meta.ConvName
	if ch == "" {
		ch = "单聊"
	}
	sender := meta.Sender
	if sender == "" {
		sender = "同事"
	}

	// Same-topic auto-merge guard (#17): only override an explicit AI "create" decision when an active task
	// in the same conversation has an overwhelming match (exact quote/anchor, shared issue key, or >=0.78 similarity),
	// preventing group-chat and DM black-hole hijacking of distinct new tasks.
	if dec.Action == "create" && len(existing) > 0 {
		if matched, score := sources.FindMatchingActiveTaskForDingTalk(existing, meta); matched != nil {
			if score >= 0.78 {
				dec.Action = "progress"
				dec.TargetTaskID = matched.ID
				if strings.TrimSpace(dec.ProgressNote) == "" {
					note := strings.TrimSpace(dec.TodoSummary)
					if note == "" {
						note = strings.TrimSpace(meta.Text)
					}
					if note != "" && !strings.HasPrefix(note, "【进展】") {
						note = "【进展】" + note
					}
					dec.ProgressNote = note
				}
			}
		}
	}

	// Resolve the message's true original timestamp so offline/shutdown catch-up preserves original creation time,
	// original due date, and comment timestamps instead of stamping everything with "now".
	msgTime, hasMsgTime := sources.ParseDingTalkTime(meta.CreatedAt)
	if hasMsgTime && msgTime.After(time.Now().Add(2*time.Minute)) {
		hasMsgTime = false
	}
	eventTime := time.Now()
	if hasMsgTime {
		eventTime = msgTime
	}
	isHistoricalCatchup := hasMsgTime && time.Since(msgTime) > 2*time.Hour

	// If AI emitted a "【完成】" progress note but left action as "progress", promote it to "complete"
	// so the todo actually closes instead of lingering in Inbox with a 【完成】 comment.
	if dec.Action == "progress" {
		pnTrim := strings.TrimSpace(dec.ProgressNote)
		if strings.HasPrefix(pnTrim, "【完成】") || strings.HasPrefix(pnTrim, "[完成]") {
			dec.Action = "complete"
		}
	}

	// Post-triage relevance verification for BOTH "progress" and "complete": never allow unrelated topics/alerts
	// or hallucinated target IDs in the same chat to pollute or close an existing todo. Rescue actionable @me / DM / @all
	// messages into a clean new todo instead of silently dropping them!
	if dec.Action == "progress" || dec.Action == "complete" {
		cleanForRescue := strings.TrimSpace(sources.StripDingTalkMediaTokens(sources.CleanDingTalkTextLinks(meta.Text), nil))
		canRescue := kind == "at-me" ||
			(kind == "direct" && sources.IsActionableDMFallback(cleanForRescue, meta.IsFileOrMedia)) ||
			(kind == "at-all" && sources.IsActionableAtAllFallback(cleanForRescue))
		rescueToCreate := func() {
			dec.Action = "create"
			dec.TargetTaskID = ""
			if strings.TrimSpace(dec.Title) == "" {
				cand := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(dec.ProgressNote, "【进展】"), "【完成】"))
				if cand == "" {
					cand = cleanForRescue
				}
				if cand == "" && meta.IsFileOrMedia {
					cand = "查看钉钉附件或图片消息"
				}
				if cand != "" {
					dec.Title = "处理：" + cand
					if runes := []rune(dec.Title); len(runes) > 28 {
						dec.Title = string(runes[:28])
					}
				}
			}
			if strings.TrimSpace(dec.TodoSummary) == "" && cleanForRescue != "" {
				r := []rune(cleanForRescue)
				if len(r) > 60 {
					dec.TodoSummary = string(r[:60])
				} else {
					dec.TodoSummary = cleanForRescue
				}
			}
		}

		tid, validTarget := resolveValidTargetTask(dec.TargetTaskID, existing)
		if !validTarget {
			if canRescue {
				rescueToCreate()
			} else {
				dec.Action = "skip"
				dec.TargetTaskID = ""
				dec.Reason = "未匹配到明确目标待办，已跳过"
			}
		} else {
			var targetObj domain.Task
			for _, et := range existing {
				if et.ID == tid {
					targetObj = et
					break
				}
			}
			cidType := w.lookupCIDType(meta.CID)
			isDM := kind == "dm" || kind == "direct" || kind == "p2p" ||
				cidType == "direct" || cidType == "dm" || cidType == "p2p" ||
				strings.EqualFold(strings.TrimSpace(targetObj.DingTalkConvType), "dm") ||
				strings.TrimSpace(targetObj.SourceChannel) == "单聊" ||
				(strings.TrimSpace(targetObj.SourceChannel) != "" && strings.TrimSpace(targetObj.SourceChannel) == strings.TrimSpace(targetObj.SourceRequester))
			relevant, _ := sources.IsDingTalkProgressRelevant(targetObj, meta, isDM)
			if !relevant && !usedFallback && !sources.HasConflictingDingTalkIssueKey(targetObj, meta) {
				// Answers & closure replies naturally use different vocabulary from the original question
				// (e.g. "可以发版了" / "让运营定" / technical root-cause answer). Trust AI's contextual match for:
				// (1) explicit complete decisions from self or in a DM,
				// (2) explicit complete decisions in a group when clear closure wording is present,
				// (3) self-replies in a 1-on-1 DM updating an active task.
				if dec.Action == "complete" && (meta.IsSelf || isDM || sources.HasDingTalkClosureCue(meta.Text)) {
					relevant = true
				} else if dec.Action == "progress" && meta.IsSelf && isDM {
					relevant = true
				}
			}
			if !relevant {
				if canRescue {
					rescueToCreate()
				} else {
					dec.Action = "skip"
					dec.TargetTaskID = ""
					dec.Reason = fmt.Sprintf("内容与待办「%s」主题无关，已拦截串单", targetObj.Title)
				}
			}
		}
	}

	switch dec.Action {
	case "create":
		extID := fmt.Sprintf("dingtalk:%s:%s", meta.CID, meta.MsgID)
		if meta.MsgID == "" {
			extID = fmt.Sprintf("dingtalk:%s:%d", meta.CID, eventTime.Unix())
		}
		title := strings.TrimSpace(dec.Title)
		if title == "" {
			title = "钉钉待办：" + meta.Sender
		}
		cat := strings.TrimSpace(dec.Category)
		if cat == "" {
			cat = "任务"
		}
		selectedCtx := sources.ResolveSelectedContextMsgs(meta, dec, ctxMsgs, existing, recentClosed, effAliases)
		body := sources.FormatDingTalkTaskBodyWithContext(meta, dec, selectedCtx)
		parsedInit := sources.ParseDingTalkFromDida(cat, title, body, []string{"钉钉待办"}, nil)
		dueStr := sources.NormalizeDingTalkDueAt(dec.Due, eventTime)

		// Post-triage cross-device re-check: while our AI triage was running (~10-25s), another StarHelm
		// device may have already created the Dida365 task and our 15s Dida sync may have imported it into SQLite.
		// Re-check local SQLite right before saving so we never create a second duplicate row!
		if meta.MsgID != "" && w.alreadyProcessedForKind(ctx, meta.CID, meta.MsgID, kind) {
			commitDone()
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
				Summary: fmt.Sprintf("跨设备去重：已存在同锚点待办，跳过重复创建「%s」", title), Engine: engine,
			})
			return false, false
		}
		probeTask := domain.Task{
			Source:          domain.SourceDingTalkDida,
			ExternalID:      extID,
			DingTalkAnchor:  extID,
			SourceRequester: sender,
			SourceChannel:   ch,
			SourceCreatedAt: eventTime.Local().Format("01-02 15:04"),
			Title:           title,
			Description:     body,
			CreatedAt:       eventTime.UTC(),
		}
		if deleted, _ := w.sched.store.IsExternalTaskDeleted(ctx, domain.SourceDingTalkDida, extID); deleted {
			commitDone()
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
				Summary: fmt.Sprintf("跨设备防复活：该待办已被删除，跳过重建「%s」", title), Engine: engine,
			})
			return false, false
		}
		if tb, _ := w.sched.store.IsSyncTombstoned(ctx, "task", store.ComputeTaskSyncKey(probeTask)); tb {
			commitDone()
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
				Summary: fmt.Sprintf("跨设备防复活：该待办存在删除墓碑，跳过重建「%s」", title), Engine: engine,
			})
			return false, false
		}
		freshOpen, freshRecentClosed := w.tasksForCID(ctx, meta.CID, meta.ConvName)
		freshCandidates := make([]domain.Task, 0, len(freshOpen)+len(freshRecentClosed))
		freshCandidates = append(freshCandidates, freshOpen...)
		freshCandidates = append(freshCandidates, freshRecentClosed...)
		if dupExisting, dupReason := sources.FindCrossDeviceDingTalkMatch(probeTask, freshCandidates); dupExisting != nil {
			commitDone()
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
				Summary: fmt.Sprintf("跨设备去重(%s)：复用已有待办「%s」", dupReason, dupExisting.Title), Engine: engine,
			})
			return false, false
		}

		// Collect ALL media/file/video items from trigger message AND ONLY the selected relevant context messages (canonical-key deduped!)
		var createMediaItems []dingTalkMediaDownloadItem
		seenRes := map[string]bool{}
		for _, ref := range sources.ExtractDingTalkMediaRefs(meta.Text) {
			ck := dtFirstNonEmpty(sources.CanonicalDingTalkMediaKey(ref.ResourceID), ref.ResourceID)
			if !seenRes[ck] {
				seenRes[ck] = true
				createMediaItems = append(createMediaItems, dingTalkMediaDownloadItem{Ref: ref, CID: meta.CID, MsgID: resolveMediaOwnerMsgID(ref.ResourceID, meta, ctxMsgs)})
			}
		}
		for _, cm := range selectedCtx {
			for _, ref := range sources.ExtractDingTalkMediaRefs(cm.Text) {
				ck := dtFirstNonEmpty(sources.CanonicalDingTalkMediaKey(ref.ResourceID), ref.ResourceID)
				if !seenRes[ck] {
					seenRes[ck] = true
					ownerMID := strings.TrimSpace(cm.MediaOwners[ref.ResourceID])
					if ownerMID == "" {
						ownerMID = cm.MsgID
					}
					createMediaItems = append(createMediaItems, dingTalkMediaDownloadItem{Ref: ref, CID: dtFirstNonEmpty(cm.CID, meta.CID), MsgID: ownerMID})
				}
			}
		}

		taskRequester := sender
		taskSenderID := strings.TrimSpace(meta.SenderID)
		if kind == "self-reply" && meta.IsSelf {
			for _, cm := range selectedCtx {
				if !cm.IsSelf && !cm.IsBot && strings.TrimSpace(cm.Sender) != "" {
					taskRequester = strings.TrimSpace(cm.Sender)
					if strings.TrimSpace(cm.SenderID) != "" {
						taskSenderID = strings.TrimSpace(cm.SenderID)
					}
					if ch == "" || ch == "单聊" {
						ch = taskRequester
					}
					break
				}
			}
		}
		convType := w.lookupCIDType(meta.CID)
		if convType == "" {
			convType = "group"
			if kind == "dm" || kind == "direct" || kind == "p2p" || ch == "单聊" || strings.EqualFold(ch, taskRequester) {
				convType = "dm"
			}
		}
		task := domain.Task{
			ID:               "dt_" + uuid.NewString()[:8],
			Source:           domain.SourceDingTalkDida,
			ExternalID:       extID,
			DingTalkAnchor:   extID,
			DingTalkConvType: convType,
			DingTalkSenderID: taskSenderID,
			SourceLabel:      "钉钉 · " + cat,
			SourceProject:    cat,
			SourceRequester:  taskRequester,
			SourceChannel:    ch,
			SourceCreatedAt:  eventTime.Local().Format("01-02 15:04"),
			SourceCategory:   cat,
			SourceStatusID:   "undone",
			SourceStatus:     "未完成",
			Title:            title,
			Description:      body,
			Fields:           parsedInit.Fields,
			SourceMedia:      buildPendingMediaStubs(createMediaItems),
			Tags:             []string{"钉钉待办"},
			DueAt:            dueStr,
			Priority:         dec.Priority,
			Status:           domain.StatusInbox,
			Phase:            "钉钉待办",
			CreatedAt:        eventTime.UTC(),
		}
		if err := w.sched.store.SaveTask(ctx, task); err != nil {
			w.mu.Lock()
			w.lastError = "保存钉钉待办失败: " + err.Error()
			w.mu.Unlock()
			return false, true
		}
		commitDone()
		if meta.IsFileOrMedia || len(createMediaItems) > 0 {
			w.prefetchDingTalkMediaAsync(cfg, task, createMediaItems)
		}
		w.invalidateCaches()
		w.appendLog(domain.DingTalkIntakeLog{
			Time: nowStr, Channel: ch, Sender: sender, Action: "create",
			Summary: fmt.Sprintf("已建待办「%s」", title), Engine: engine,
		})
		w.sched.refreshTrayBadge(ctx)
		w.sched.emit("state:changed", nil)
		// Quiet historical catch-up: messages older than 2h (e.g. after PC shutdown) land silently without
		// firing a sound/popup storm, while keeping their true original timestamp and due date.
		if !isHistoricalCatchup {
			played := w.sched.playSoundForEvent(ctx, "incoming")
			w.sched.emit("tasks:incoming", domain.IncomingTasksPayload{
				Tasks:       []domain.Task{task},
				TimeoutSec:  cfg.IncomingToastSec,
				SoundPlayed: played,
			})
		}
		// Mirror to Dida365 asynchronously so incoming DingTalk tasks appear in StarHelm within milliseconds
		// instead of blocking 10-20s on remote Dida365 MCP creation.
		if cfg.EffectiveFeatures().Dida365 && cfg.DingTalkSyncToDida && strings.TrimSpace(cfg.DidaToken) != "" {
			taskCopy := task
			cfgCopy := cfg
			go func() {
				rCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if created, err := w.sched.syncer.CreateRemoteTask(rCtx, cfgCopy, "dida365", taskCopy); err == nil && created.ExternalID != "" {
					mergeIntoPeer := func(peerID string) {
						localLatest, _ := w.sched.store.GetTask(rCtx, taskCopy.ID)
						_, _ = w.sched.store.UpdateTask(rCtx, peerID, func(cur *domain.Task) (bool, error) {
							changed := false
							src := taskCopy
							if localLatest != nil {
								src = *localLatest
							}
							if cur.DingTalkConvType == "" && src.DingTalkConvType != "" {
								cur.DingTalkConvType = src.DingTalkConvType
								changed = true
							}
							if cur.DingTalkSenderID == "" && src.DingTalkSenderID != "" {
								cur.DingTalkSenderID = src.DingTalkSenderID
								changed = true
							}
							if cur.DingTalkAnchor == "" && src.DingTalkAnchor != "" {
								cur.DingTalkAnchor = src.DingTalkAnchor
								changed = true
							}
							if len(src.SourceMedia) > 0 {
								merged := sources.MergeSourceMedia(cur.SourceMedia, src.SourceMedia)
								cur.SourceMedia = merged
								changed = true
							}
							return changed, nil
						})
						_, _, _ = w.sched.store.DeleteTask(rCtx, taskCopy.ID, false, func(cur *domain.Task) error {
							if cur.Status != domain.StatusInbox || len(cur.SplitChildren) > 0 || cur.ActiveCheckpoint != nil || len(cur.Steps) > 0 || strings.TrimSpace(cur.SessionID) != "" {
								return fmt.Errorf("local task became active")
							}
							return nil
						})
						w.sched.refreshTrayBadge(rCtx)
						w.sched.emit("state:changed", nil)
					}
					// If Dida365 sync already imported a peer-created row with this exact ExternalID while our async mirror ran,
					// merge our richer local DingTalk metadata into that row and drop the temporary duplicate local row.
					if peerRow, _ := w.sched.store.FindByExternalID(rCtx, domain.SourceDingTalkDida, created.ExternalID); peerRow != nil && peerRow.ID != taskCopy.ID {
						mergeIntoPeer(peerRow.ID)
						return
					}
					_, uErr := w.sched.store.UpdateTask(rCtx, taskCopy.ID, func(cur *domain.Task) (bool, error) {
						cur.ExternalID = created.ExternalID
						cur.SourceProjectID = created.SourceProjectID
						cur.SourceURL = created.SourceURL
						return true, nil
					})
					if uErr != nil && strings.Contains(uErr.Error(), "UNIQUE constraint failed") {
						if peerRow, _ := w.sched.store.FindByExternalID(rCtx, domain.SourceDingTalkDida, created.ExternalID); peerRow != nil && peerRow.ID != taskCopy.ID {
							mergeIntoPeer(peerRow.ID)
							return
						}
						if peerRow, _ := w.sched.store.FindByExternalID(rCtx, domain.SourceDida, created.ExternalID); peerRow != nil && peerRow.ID != taskCopy.ID {
							mergeIntoPeer(peerRow.ID)
							return
						}
					}
					w.sched.emit("state:changed", nil)
				} else if err != nil {
					w.appendLog(domain.DingTalkIntakeLog{
						Time: time.Now().Format("15:04:05"), Channel: ch, Sender: sender, Action: "sync_warn",
						Summary: fmt.Sprintf("滴答同步失败（已保留本地待办）：%v", err), Engine: engine,
					})
				}
			}()
		}
		return true, false

	case "progress":
		targetID, validTarget := resolveValidTargetTask(dec.TargetTaskID, existing)
		if !validTarget {
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
				Summary: "未匹配到明确目标待办，跳过进展更新", Engine: engine,
			})
			commitDone()
			return false, false
		}
		rawNote := strings.TrimSpace(dec.ProgressNote)
		if rawNote == "" {
			rawNote = "【进展】" + sources.CleanDingTalkTextLinks(meta.Text)
		}
		refs := sources.ExtractDingTalkMediaRefs(meta.Text)
		items := make([]dingTalkMediaDownloadItem, 0, len(refs))
		for _, ref := range refs {
			items = append(items, dingTalkMediaDownloadItem{Ref: ref, CID: meta.CID, MsgID: resolveMediaOwnerMsgID(ref.ResourceID, meta, ctxMsgs)})
		}
		stubs := buildPendingMediaStubs(items)

		var dupProgress bool
		var finalNote string
		updatedTask, uErr := w.sched.store.UpdateTask(ctx, targetID, func(cur *domain.Task) (bool, error) {
			existingMediaKeys := collectTaskMediaKeys(*cur)
			note := preserveDingTalkMediaAndLinksExcluding(rawNote, meta.Text, existingMediaKeys)
			finalNote = note
			dupProgress = isDuplicateProgressUpdateAt(cur.Comments, note, meta.MsgID, refs, existingMediaKeys, eventTime)
			if !dupProgress {
				cur.LatestProgress = note
				cur.Comments = append([]domain.TaskComment{{
					ID:          "dt_p_" + uuid.NewString()[:8],
					Author:      sender,
					Content:     note,
					CreatedAt:   eventTime.Local().Format("01-02 15:04"),
					CreatedAtMs: eventTime.UnixMilli(),
					Source:      "dingtalk_dida",
					SourceMsgID: strings.TrimSpace(meta.MsgID),
					IsMine:      meta.IsSelf,
				}}, cur.Comments...)
				if cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusPaused || cur.Status == domain.StatusReview || cur.Status == domain.StatusQueued {
					snippet := clipLinkedSnippet(strings.TrimPrefix(note, "【进展】"), 90)
					cur.SourceChanged = true
					cur.SourceUpdateMsg = fmt.Sprintf("钉钉有新进展（%s）：%s", sender, snippet)
					sources.AppendSourceNoticeEvent(cur, "linked_context", cur.SourceStatus, sender, cur.SourceUpdateMsg, false)
					sources.UpsertLinkedContext(cur, domain.LinkedContext{
						Kind:       "dingtalk",
						State:      "confirmed",
						MatchType:  "same_conv",
						Confidence: 0.92,
						Reason:     "同会话新进展",
						Title:      fmt.Sprintf("%s · %s", ch, sender),
						Summary:    snippet,
						Detail:     note,
						Author:     sender,
						Channel:    ch,
						SourceRef:  strings.TrimSpace(meta.CID) + ":" + strings.TrimSpace(meta.MsgID),
						CID:        strings.TrimSpace(meta.CID),
						MsgID:      strings.TrimSpace(meta.MsgID),
						Media:      stubs,
						OccurredAt: eventTime.Local().Format("01-02 15:04"),
						LinkedAt:   time.Now().UTC(),
						UpdatedAt:  time.Now().UTC(),
					})
				}
			}
			if len(stubs) > 0 {
				cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, stubs)
			}
			return !dupProgress || len(stubs) > 0, nil
		})
		if uErr != nil || updatedTask == nil {
			return false, uErr != nil
		}
		note := finalNote
		commitDone()
		// Sync progress comment to Dida365 asynchronously when mirrored so Dida & StarHelm stay consistent
		if !dupProgress && cfg.EffectiveFeatures().Dida365 && cfg.DingTalkSyncToDida && strings.TrimSpace(cfg.DidaToken) != "" && updatedTask.ExternalID != "" && !strings.HasPrefix(updatedTask.ExternalID, "dingtalk:") {
			taskCopy := *updatedTask
			noteCopy := note
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_, _ = w.sched.syncer.AddRemoteComment(bgCtx, cfg, taskCopy, noteCopy)
			}()
		}
		if len(items) > 0 {
			w.prefetchDingTalkMediaAsync(cfg, *updatedTask, items)
		}
		w.appendLog(domain.DingTalkIntakeLog{
			Time: nowStr, Channel: ch, Sender: sender, Action: "progress",
			Summary: note, Engine: engine,
		})
		w.sched.emit("state:changed", nil)
		return false, false

	case "complete":
		targetID, validTarget := resolveValidTargetTask(dec.TargetTaskID, existing)
		if !validTarget {
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
				Summary: "未匹配到明确目标待办，跳过自动完结", Engine: engine,
			})
			commitDone()
			return false, false
		}
		rawNote := strings.TrimSpace(dec.ProgressNote)
		if rawNote == "" {
			rawNote = "【完成】已在钉钉闭环"
		}
		refs := sources.ExtractDingTalkMediaRefs(meta.Text)
		items := make([]dingTalkMediaDownloadItem, 0, len(refs))
		for _, ref := range refs {
			items = append(items, dingTalkMediaDownloadItem{Ref: ref, CID: meta.CID, MsgID: resolveMediaOwnerMsgID(ref.ResourceID, meta, ctxMsgs)})
		}
		stubs := buildPendingMediaStubs(items)

		var closedDirectly bool
		var dupComplete bool
		var finalNote string
		updatedTask, uErr := w.sched.store.UpdateTask(ctx, targetID, func(cur *domain.Task) (bool, error) {
			existingMediaKeys := collectTaskMediaKeys(*cur)
			note := preserveDingTalkMediaAndLinksExcluding(rawNote, meta.Text, existingMediaKeys)
			finalNote = note
			dupComplete = isDuplicateProgressUpdateAt(cur.Comments, note, meta.MsgID, refs, existingMediaKeys, eventTime)
			if !dupComplete {
				cur.LatestProgress = note
				cur.Comments = append([]domain.TaskComment{{
					ID:          "dt_c_" + uuid.NewString()[:8],
					Author:      sender,
					Content:     note,
					CreatedAt:   eventTime.Local().Format("01-02 15:04"),
					CreatedAtMs: eventTime.UnixMilli(),
					Source:      "dingtalk_dida",
					SourceMsgID: strings.TrimSpace(meta.MsgID),
					IsMine:      meta.IsSelf,
				}}, cur.Comments...)
			}
			if len(stubs) > 0 {
				cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, stubs)
			}
			// Never clobber an active AI session (running / needs_me / paused / review); surface a gentle banner instead.
			if cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusPaused || cur.Status == domain.StatusReview {
				cur.SourceChanged = true
				cur.SourceUpdateMsg = "钉钉侧已回复闭环，请核对当前智能体进度后再决定是否验收"
				return true, nil
			}
			doneAt := time.Now().UTC()
			freezeElapsed(cur, doneAt)
			recordTerminalTransition(cur, domain.StatusDone, doneAt)
			cur.Phase = "钉钉已闭环"
			cur.SourceStatusID = "completed"
			cur.SourceStatus = "已完成"
			closedDirectly = true
			return true, nil
		})
		if uErr != nil || updatedTask == nil {
			return false, uErr != nil
		}
		note := finalNote
		if closedDirectly {
			_ = w.sched.store.ResolveAllCheckpoints(ctx, updatedTask.ID, "钉钉侧已闭环")
			w.sched.closeDesktopSessionForTask(ctx, *updatedTask)
		}
		commitDone()
		// Mirror closure / completion comment back to Dida365 so next sync won't revert SourceStatus to "未完成",
		// and surface any remote sync failure via WritebackStatus so the user can retry with 1 click!
		if cfg.EffectiveFeatures().Dida365 && strings.TrimSpace(cfg.DidaToken) != "" && updatedTask.ExternalID != "" && !sources.IsPureNativeDingTalk(*updatedTask) {
			taskCopy := *updatedTask
			noteCopy := note
			closeNow := closedDirectly
			skipDupRemoteCmt := dupComplete
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if closeNow {
					rID, rName, wbErr := w.sched.syncer.CloseRemoteTask(bgCtx, cfg, taskCopy, noteCopy, "completed", "已完成")
					_, _ = w.sched.store.UpdateTask(bgCtx, taskCopy.ID, func(cur *domain.Task) (bool, error) {
						if wbErr != nil {
							cur.WritebackStatus = domain.WritebackFailed
							cur.WritebackError = wbErr.Error()
							return true, nil
						}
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
					w.sched.refreshTrayBadge(bgCtx)
					w.sched.emit("state:changed", nil)
				} else if !skipDupRemoteCmt {
					_, _ = w.sched.syncer.AddRemoteComment(bgCtx, cfg, taskCopy, noteCopy)
				}
			}()
		}
		if len(items) > 0 {
			w.prefetchDingTalkMediaAsync(cfg, *updatedTask, items)
		}
		w.invalidateCaches()
		w.appendLog(domain.DingTalkIntakeLog{
			Time: nowStr, Channel: ch, Sender: sender, Action: "complete",
			Summary: note, Engine: engine,
		})
		if closedDirectly && !isHistoricalCatchup {
			w.sched.playSoundForEvent(ctx, "completed")
		}
		w.sched.refreshTrayBadge(ctx)
		w.sched.emit("state:changed", nil)
		return false, false

	default:
		// Never permanently poison a message when AI timed out / hit rate limit and degraded fallback skipped it!
		if !usedFallback {
			commitDone()
		}
		w.appendLog(domain.DingTalkIntakeLog{
			Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
			Summary: dec.Reason, Engine: engine,
		})
		return false, usedFallback
	}
}

func collectTaskMediaKeys(t domain.Task) map[string]bool {
	keys := map[string]bool{}
	addFromText := func(txt string) {
		for _, r := range sources.ExtractDingTalkMediaRefs(txt) {
			if ck := sources.CanonicalDingTalkMediaKey(r.ResourceID); ck != "" {
				keys[ck] = true
			}
		}
	}
	addFromText(t.Description)
	for _, c := range t.Comments {
		addFromText(c.Content)
	}
	for _, sm := range t.SourceMedia {
		if ck := sources.CanonicalDingTalkMediaKey(sm.RemoteID); ck != "" {
			keys[ck] = true
		}
	}
	return keys
}

func isDuplicateProgressUpdate(comments []domain.TaskComment, note, msgID string, refs []sources.DingTalkMediaRef, existingMediaKeys map[string]bool) bool {
	return isDuplicateProgressUpdateAt(comments, note, msgID, refs, existingMediaKeys, time.Now())
}

func isDuplicateProgressUpdateAt(comments []domain.TaskComment, note, msgID string, refs []sources.DingTalkMediaRef, existingMediaKeys map[string]bool, eventTime time.Time) bool {
	if msgID = strings.TrimSpace(msgID); msgID != "" {
		for _, c := range comments {
			if c.SourceMsgID != "" && c.SourceMsgID == msgID {
				return true
			}
		}
	}
	if hasDuplicateCommentContent(comments, note) {
		return true
	}

	// Compute whether note introduces any genuinely new media keys (not already in existingMediaKeys) or URLs.
	noteRefs := sources.ExtractDingTalkMediaRefs(note)
	allNoteKeys := map[string]bool{}
	hasNewMedia := false
	for _, r := range noteRefs {
		if ck := sources.CanonicalDingTalkMediaKey(r.ResourceID); ck != "" {
			allNoteKeys[ck] = true
			if !existingMediaKeys[ck] {
				hasNewMedia = true
			}
		}
	}
	for _, r := range refs {
		if ck := sources.CanonicalDingTalkMediaKey(r.ResourceID); ck != "" && !existingMediaKeys[ck] {
			hasNewMedia = true
		}
	}

	// Strip ALL media tokens cleanly from note to check actual substantive text left behind.
	strippedNote := sources.StripDingTalkMediaTokens(sources.CleanDingTalkTextLinks(note), allNoteKeys)
	strippedNote = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strippedNote, "【进展】"), "【完成】"))
	noteURLs := dtHTTPURLRe.FindAllString(strippedNote, -1)

	// If stripping already-known media left zero substantive text and zero new URLs/media, suppress noise duplicate!
	if strippedNote == "" && !hasNewMedia && len(noteURLs) == 0 {
		return true
	}

	// If this progress update carries media refs that ALL already exist in the task AND adds very little text,
	// guard against re-appending a near-duplicate LLM rephrase of the same screenshot/context.
	if len(refs) > 0 && len(existingMediaKeys) > 0 && !hasNewMedia {
		refKeys := map[string]bool{}
		for _, r := range refs {
			if ck := sources.CanonicalDingTalkMediaKey(r.ResourceID); ck != "" {
				refKeys[ck] = true
			}
		}
		for _, c := range comments {
			for _, cr := range sources.ExtractDingTalkMediaRefs(c.Content) {
				if refKeys[sources.CanonicalDingTalkMediaKey(cr.ResourceID)] {
					if len([]rune(strippedNote)) <= 16 {
						return true
					}
				}
			}
		}
	}

	// Recent-window semantic dedup: if an LLM rephrases the same multi-turn exchange within <=15 minutes without
	// adding any new media or new URL, suppress the redundant near-duplicate progress comment.
	if !hasNewMedia && len(comments) > 0 {
		if eventTime.IsZero() {
			eventTime = time.Now()
		}
		evMs := eventTime.UnixMilli()
		checked := 0
		for _, c := range comments {
			if checked >= 5 {
				break
			}
			if c.CreatedAtMs > 0 {
				diffMs := evMs - c.CreatedAtMs
				if diffMs < 0 {
					diffMs = -diffMs
				}
				if diffMs > int64(15*time.Minute/time.Millisecond) {
					continue
				}
			} else if checked >= 2 {
				continue
			}
			checked++
			// If note introduces a new URL not present in c.Content, keep it.
			hasNewURL := false
			for _, u := range noteURLs {
				if !strings.Contains(c.Content, u) {
					hasNewURL = true
					break
				}
			}
			if hasNewURL {
				continue
			}
			if sources.DingTalkNoteSimilarity(c.Content, note) >= 0.58 {
				return true
			}
		}
	}
	return false
}

type dingTalkMediaDownloadItem struct {
	Ref   sources.DingTalkMediaRef
	CID   string
	MsgID string
}

var dtHTTPURLRe = regexp.MustCompile(`https?://[^\s\)\]>\"']+`)

// preserveDingTalkMediaAndLinks ensures that LLM-summarized progress/completion notes never lose
// embedded DingTalk image/video/file/audio tokens (`[图片消息](mediaId=...)`, `[文件] ... fileId: ...`)
// or actionable links (Figma / Alidocs / unwrapped dingtalk:// URLs) from the original message.
func preserveDingTalkMediaAndLinks(note, rawText string) string {
	return preserveDingTalkMediaAndLinksExcluding(note, rawText, nil)
}

func preserveDingTalkMediaAndLinksExcluding(note, rawText string, existingMediaKeys map[string]bool) string {
	// First strip any duplicate or already-existing media tokens (including LLM-copied context screenshots!)
	// directly out of `note`, then preserve only genuinely NEW media/URLs from `rawText`.
	note = strings.TrimSpace(sources.StripDingTalkMediaTokens(sources.CleanDingTalkTextLinks(note), existingMediaKeys))
	cleanedRaw := sources.CleanDingTalkTextLinks(rawText)
	if cleanedRaw == "" && strings.TrimSpace(rawText) == "" {
		return note
	}
	noteMediaKeys := map[string]bool{}
	for _, nr := range sources.ExtractDingTalkMediaRefs(note) {
		if ck := sources.CanonicalDingTalkMediaKey(nr.ResourceID); ck != "" {
			noteMediaKeys[ck] = true
		}
	}
	var extras []string
	for _, ref := range sources.ExtractDingTalkMediaRefs(rawText) {
		ck := sources.CanonicalDingTalkMediaKey(ref.ResourceID)
		if strings.Contains(note, ref.ResourceID) || (ck != "" && (noteMediaKeys[ck] || existingMediaKeys[ck])) {
			continue
		}
		if ck != "" {
			noteMediaKeys[ck] = true
		}
		lbl := strings.TrimSpace(ref.Label)
		if lbl == "" {
			switch ref.Kind {
			case "image":
				lbl = "图片消息"
			case "video":
				lbl = "视频消息"
			case "audio":
				lbl = "语音消息"
			default:
				lbl = "文件消息"
			}
		}
		extras = append(extras, fmt.Sprintf("[%s](%s=%s)", lbl, ref.IDType, ref.ResourceID))
	}
	seenURL := map[string]bool{}
	for _, rawURL := range dtHTTPURLRe.FindAllString(cleanedRaw, -1) {
		u := strings.TrimRight(rawURL, ".,;。，；")
		low := strings.ToLower(u)
		if strings.Contains(low, "img.alicdn.com/imgextra/") && (strings.Contains(low, "-96-96.") || strings.Contains(low, "-48-48.") || strings.Contains(low, "-64-64.")) {
			continue
		}
		if parsed, err := url.Parse(u); err == nil && parsed.Scheme == "" {
			continue
		}
		if u == "" || seenURL[u] || strings.Contains(note, u) {
			continue
		}
		seenURL[u] = true
		extras = append(extras, u)
	}
	if len(extras) == 0 {
		return note
	}
	if note == "" {
		return strings.Join(extras, "\n")
	}
	return note + "\n" + strings.Join(extras, "\n")
}

func (w *dingTalkWorker) prefetchDingTalkMediaAsync(cfg domain.AppSettings, task domain.Task, items []dingTalkMediaDownloadItem) {
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		mediaDir := w.sched.workspace.SourceMediaDir(task.ID)
		var downloaded []domain.SourceMedia
		for _, it := range items {
			lp, fn, sz, mt, dErr := sources.DownloadDingTalkMediaResourceWithMsg(bgCtx, cfg, task, it.Ref.ResourceID, it.Ref.IDType, it.CID, it.MsgID, mediaDir)
			if dErr != nil || lp == "" {
				continue
			}
			isImg := sources.IsImageMedia(fn, mt) || it.Ref.Kind == "image"
			kind := "file"
			remoteURL := "dingtalk-file://" + it.Ref.IDType + ":" + it.Ref.ResourceID
			if isImg {
				kind = "image"
				if it.Ref.IDType == "fileId" {
					remoteURL = "dingtalk-media://fileId:" + it.Ref.ResourceID
				} else {
					remoteURL = "dingtalk-media://" + it.Ref.ResourceID
				}
			}
			downloaded = append(downloaded, domain.SourceMedia{
				ID:          sources.StableMediaID("dt_m", dtFirstNonEmpty(sources.CanonicalDingTalkMediaKey(it.Ref.ResourceID), it.Ref.ResourceID)),
				Name:        fn,
				Kind:        kind,
				MimeType:    mt,
				SizeBytes:   sz,
				Source:      "dingtalk",
				RemoteID:    it.Ref.ResourceID,
				RemoteURL:   remoteURL,
				RemoteCID:   it.CID,
				RemoteMsgID: it.MsgID,
				LocalPath:   lp,
				Inline:      isImg,
			})
		}
		if len(downloaded) == 0 {
			if dtMedia, mErr := sources.FetchDingTalkTaskMedia(bgCtx, cfg, task, mediaDir, true); mErr == nil && len(dtMedia) > 0 {
				downloaded = dtMedia
			}
		}
		if len(downloaded) == 0 {
			return
		}
		updatedTask, _ := w.sched.store.UpdateTask(bgCtx, task.ID, func(cur *domain.Task) (bool, error) {
			cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, downloaded)
			return true, nil
		})
		if w.sched.getBlobUploadFn() != nil {
			mediaToUpload := downloaded
			if updatedTask != nil {
				mediaToUpload = updatedTask.SourceMedia
			}
			for _, sm := range mediaToUpload {
				if strings.TrimSpace(sm.LocalPath) != "" && strings.TrimSpace(sm.BlobSHA256) == "" {
					w.sched.uploadSourceMediaBlobAsync(task.ID, sm)
				}
			}
		}
		w.sched.emit("state:changed", nil)
	}()
}

func (w *dingTalkWorker) downloadTriageImages(ctx context.Context, cfg domain.AppSettings, kind string, meta sources.DingTalkEventMeta, ctxMsgs []sources.DingTalkEventMeta) ([]string, func()) {
	noop := func() {}
	if meta.IsSelf || (kind != "direct" && kind != "at-me") {
		return nil, noop
	}
	items := collectTriageImageCandidates(meta, ctxMsgs, 2)
	if len(items) == 0 {
		return nil, noop
	}
	tmpDir, err := os.MkdirTemp("", "starhelm-dt-triage-*")
	if err != nil {
		return nil, noop
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	dlCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var paths []string
	for _, it := range items {
		if dlCtx.Err() != nil {
			break
		}
		lp, fn, sz, mt, dErr := sources.DownloadDingTalkMediaResourceWithMsg(dlCtx, cfg, domain.Task{}, it.Ref.ResourceID, it.Ref.IDType, it.CID, it.MsgID, tmpDir)
		if dErr != nil || lp == "" || sz <= 0 || sz > 10*1024*1024 {
			continue
		}
		if !sources.IsImageMedia(fn, mt) {
			continue
		}
		paths = append(paths, lp)
	}
	if len(paths) == 0 {
		cleanup()
		return nil, noop
	}
	return paths, cleanup
}

func collectTriageImageCandidates(meta sources.DingTalkEventMeta, ctxMsgs []sources.DingTalkEventMeta, maxImages int) []dingTalkMediaDownloadItem {
	if maxImages <= 0 {
		return nil
	}
	var out []dingTalkMediaDownloadItem
	seen := map[string]bool{}
	addFrom := func(text, cid, fallbackMsgID string, owners map[string]string) {
		for _, ref := range sources.ExtractDingTalkMediaRefs(text) {
			if len(out) >= maxImages {
				return
			}
			if ref.Kind != "image" {
				continue
			}
			ck := dtFirstNonEmpty(sources.CanonicalDingTalkMediaKey(ref.ResourceID), ref.ResourceID)
			if ck == "" || seen[ck] {
				continue
			}
			seen[ck] = true
			mid := ""
			if owners != nil {
				mid = strings.TrimSpace(owners[ref.ResourceID])
			}
			if mid == "" {
				mid = resolveMediaOwnerMsgID(ref.ResourceID, meta, ctxMsgs)
			}
			if mid == "" {
				mid = strings.TrimSpace(fallbackMsgID)
			}
			out = append(out, dingTalkMediaDownloadItem{
				Ref:   ref,
				CID:   dtFirstNonEmpty(cid, meta.CID),
				MsgID: mid,
			})
		}
	}

	// 1. Trigger message images first
	addFrom(meta.Text, meta.CID, meta.MsgID, meta.MediaOwners)
	if len(out) >= maxImages || len(ctxMsgs) == 0 {
		return out
	}

	// 2. Recent same-sender context images within 3 minutes before trigger (e.g. peer sent screenshot, then typed explanation)
	trigTime, hasTrigTime := sources.ParseDingTalkTime(meta.CreatedAt)
	for i := len(ctxMsgs) - 1; i >= 0 && len(out) < maxImages; i-- {
		cm := ctxMsgs[i]
		if cm.IsSelf != meta.IsSelf {
			continue
		}
		sameSender := (meta.SenderID != "" && cm.SenderID != "" && cm.SenderID == meta.SenderID) ||
			(meta.Sender != "" && strings.EqualFold(strings.TrimSpace(cm.Sender), strings.TrimSpace(meta.Sender)))
		if !sameSender {
			continue
		}
		if hasTrigTime {
			if ct, ok := sources.ParseDingTalkTime(cm.CreatedAt); ok {
				diff := trigTime.Sub(ct)
				if diff < -5*time.Second || diff > 3*time.Minute {
					continue
				}
			}
		}
		addFrom(cm.Text, dtFirstNonEmpty(cm.CID, meta.CID), cm.MsgID, cm.MediaOwners)
	}
	return out
}

func dtFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
