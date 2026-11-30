package scheduler

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/sysutil"
)

type dingTalkQueuedEvent struct {
	kind string
	prio int
	meta sources.DingTalkEventMeta
}

// dingTalkWorker runs StarHelm's native DingTalk DWS real-time listener + periodic fallback + AI agent triage.
type dingTalkWorker struct {
	sched *Scheduler

	mu           sync.Mutex
	runCtx       context.Context
	cancelRun    context.CancelFunc
	runSig       string
	running      bool
	streamWG     *sync.WaitGroup
	lastSyncAt   string
	lastError    string
	lastEngine   string
	handledCount int
	createdCount int
	logs         []domain.DingTalkIntakeLog

	cacheMu        sync.Mutex
	cfgCache       domain.AppSettings
	cfgCacheAt     time.Time
	activeCIDCache map[string]bool
	activeCIDAt    time.Time

	seenMu        sync.Mutex
	seenMsgIDs    map[string]int // msgID -> priority
	seenOrder     []string       // FIFO ring order for bounded eviction
	recentInbound map[string]time.Time

	batchMu        sync.Mutex
	pending        map[string]dingTalkQueuedEvent // cid -> latest/highest-priority event
	batchTimer     *time.Timer
	batchFireAt    time.Time
	triageMu       sync.Mutex // serialize agent triage calls so we don't spawn overlapping LLM CLIs
	fallbackMu     sync.Mutex // serialize fallback poll runs across startup/periodic/wake/manual triggers
}

func newDingTalkWorker(s *Scheduler) *dingTalkWorker {
	return &dingTalkWorker{
		sched:         s,
		seenMsgIDs:    map[string]int{},
		recentInbound: map[string]time.Time{},
		pending:       map[string]dingTalkQueuedEvent{},
	}
}

func dingTalkKindPriority(kind string) int {
	switch kind {
	case "at-me":
		return 3
	case "self-reply":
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
	return &domain.DingTalkRuntimeStatus{
		Mode:         mode,
		Running:      w.running,
		InActiveTime: sources.IsDingTalkActiveTime(cfg, time.Now()),
		ScheduleText: sources.FormatDingTalkScheduleSummary(cfg),
		AgentEngine:  w.lastEngine,
		LastSyncAt:   w.lastSyncAt,
		LastError:    w.lastError,
		HandledCount: w.handledCount,
		CreatedCount: w.createdCount,
		Logs:         logsCopy,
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

// Reconcile starts or stops the native dws event listeners according to current settings.
func (w *dingTalkWorker) Reconcile(parentCtx context.Context, cfg domain.AppSettings) {
	wantNative := cfg.DingTalkMode == "" || cfg.DingTalkMode == "native_dws"
	w.mu.Lock()
	if !wantNative {
		if w.cancelRun != nil {
			w.cancelRun()
			w.cancelRun = nil
		}
		w.runCtx = nil
		w.runSig = ""
		w.running = false
		w.lastError = ""
		w.mu.Unlock()
		w.clearBatchTimer()
		return
	}
	bin := sources.FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		if w.cancelRun != nil {
			w.cancelRun()
			w.cancelRun = nil
		}
		w.runCtx = nil
		w.runSig = ""
		w.running = false
		w.lastError = "未检测到本机 dws CLI（可在「设置 → 钉钉」一键下载安装）"
		w.mu.Unlock()
		w.clearBatchTimer()
		return
	}
	sig := fmt.Sprintf("%s|%v|%v", bin, cfg.DingTalkWatchDirect, cfg.DingTalkWatchGroup)
	if w.running && w.cancelRun != nil && w.runSig == sig {
		w.mu.Unlock()
		return
	}
	// Restart listeners cleanly when binary path or stream toggles change.
	if w.cancelRun != nil {
		w.cancelRun()
		w.cancelRun = nil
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
	w.runCtx = runCtx
	w.cancelRun = cancel
	w.runSig = sig
	w.running = true
	w.streamWG = wg
	w.lastError = ""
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
				w.runStream(runCtx, kind, args)
			}(l.kind, l.args)
			if idx == 0 {
				select {
				case <-runCtx.Done():
					return
				case <-time.After(2 * time.Second):
				}
			} else {
				select {
				case <-runCtx.Done():
					return
				case <-time.After(700 * time.Millisecond):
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
	w.batchFireAt = time.Time{}
	w.pending = map[string]dingTalkQueuedEvent{}
	w.batchMu.Unlock()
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
	if w.cancelRun != nil {
		w.cancelRun()
		w.cancelRun = nil
	}
	w.runCtx = nil
	w.runSig = ""
	w.running = false
	wg := w.streamWG
	w.streamWG = nil
	w.mu.Unlock()
	w.clearBatchTimer()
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

func (w *dingTalkWorker) runStream(ctx context.Context, kind string, args []string) {
	backoff := 5 * time.Second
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
		cmd := exec.CommandContext(cmdCtx, bin, args...)
		sysutil.ConfigureCmdLifecycle(cmd)
		// Keep stdin pipe open while the stream runs (matching dws-webhook-bridge.py) so dws never sees premature EOF.
		stdinPipe, _ := cmd.StdinPipe()
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			if stdinPipe != nil {
				_ = stdinPipe.Close()
			}
			cmdCancel()
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				continue
			}
		}
		stderrPipe, _ := cmd.StderrPipe()
		if err := cmd.Start(); err != nil {
			if stdinPipe != nil {
				_ = stdinPipe.Close()
			}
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
		// Bind dws.exe (and its descendant `dws.exe event _bus`) to a Windows Job Object with KILL_ON_JOB_CLOSE
		// so no zombie listeners ever leak if StarHelm crashes or is force-stopped.
		_ = sysutil.AttachKillOnExit(cmd)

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
				if !oversized && lineBuf.Len() > 0 {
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
		waitErr := cmd.Wait()
		<-stderrDone
		if ctx.Err() != nil {
			return
		}
		stderrMu.Lock()
		errHint := lastStderrLine
		stderrMu.Unlock()
		if errHint != "" && time.Since(started) < time.Minute {
			w.mu.Lock()
			w.lastError = fmt.Sprintf("dws %s 监听中断: %s", kind, errHint)
			w.mu.Unlock()
		} else if waitErr != nil && time.Since(started) < 20*time.Second {
			w.mu.Lock()
			w.lastError = fmt.Sprintf("dws %s 监听异常退出: %v", kind, waitErr)
			w.mu.Unlock()
		}
		if time.Since(started) > time.Minute {
			backoff = 5 * time.Second
		} else if backoff < 60*time.Second {
			backoff *= 2
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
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
		if t.Source != domain.SourceDingTalkDida {
			continue
		}
		if t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
			continue
		}
		if cid := extractDingTalkCIDFromTask(t); cid != "" {
			out[cid] = true
		}
		if name := normalizeDingTalkChannelName(t.SourceChannel); name != "" {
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
	cfg := w.getCachedSettings(ctx)
	meta := sources.ExtractDingTalkEventMeta(ev, cfg.DingTalkSelfAliases, cfg.DingTalkSelfOpenID)
	// Fast pre-filter before hitting SQLite / active-CID cache
	if meta.IsBot || (strings.TrimSpace(meta.Text) == "" && !meta.IsFileOrMedia) {
		return
	}
	var activeCIDs map[string]bool
	if kind == "group" || kind == "self-reply" || meta.IsSelf {
		activeCIDs = w.getCachedActiveCIDs(ctx)
	}
	effKind, ok := sources.ShouldAcceptDingTalkEvent(kind, meta, cfg, activeCIDs, w.isRecentInbound(meta.CID), time.Now())
	if !ok {
		return
	}
	if effKind == "at-me" || effKind == "direct" {
		w.markInbound(meta.CID)
	}
	if w.dedupMark(meta.MsgID, effKind) {
		return
	}

	key := meta.CID
	if key == "" {
		key = meta.MsgID
	}
	delaySec := cfg.DingTalkMsgDebounceSec
	if delaySec <= 0 {
		delaySec = 30
	}
	if effKind == "at-me" || effKind == "self-reply" {
		delaySec = cfg.DingTalkAtMeDebounceSec
		if delaySec <= 0 {
			delaySec = 10
		}
	}
	delay := time.Duration(delaySec) * time.Second
	w.enqueuePending(ctx, key, effKind, meta, delay)
}

func (w *dingTalkWorker) enqueuePending(ctx context.Context, key, effKind string, meta sources.DingTalkEventMeta, delay time.Duration) {
	prio := dingTalkKindPriority(effKind)
	w.batchMu.Lock()
	defer w.batchMu.Unlock()

	if prev, exists := w.pending[key]; !exists || prio >= prev.prio {
		w.pending[key] = dingTalkQueuedEvent{kind: effKind, prio: prio, meta: meta}
	}

	now := time.Now()
	fireAt := now.Add(delay)
	if w.batchTimer == nil || !w.batchFireAt.After(now) {
		if w.batchTimer != nil {
			w.batchTimer.Stop()
		}
		w.batchFireAt = fireAt
		runCtx := ctx
		var timer *time.Timer
		timer = time.AfterFunc(delay, func() {
			if runCtx.Err() != nil {
				w.batchMu.Lock()
				if w.batchTimer == timer {
					w.batchTimer = nil
					w.batchFireAt = time.Time{}
				}
				w.batchMu.Unlock()
				return
			}
			w.flushPending(runCtx)
		})
		w.batchTimer = timer
	} else if fireAt.Before(w.batchFireAt) {
		// Higher-priority event needs an earlier debounce flush; pull the timer forward.
		w.batchFireAt = fireAt
		w.batchTimer.Reset(delay)
	}
}

func (w *dingTalkWorker) flushPending(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	w.batchMu.Lock()
	items := make([]dingTalkQueuedEvent, 0, len(w.pending))
	for _, v := range w.pending {
		items = append(items, v)
	}
	w.pending = map[string]dingTalkQueuedEvent{}
	w.batchTimer = nil
	w.batchFireAt = time.Time{}
	w.batchMu.Unlock()

	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		w.processEventWithAgent(ctx, item.kind, item.meta)
	}
}

const dtFallbackCursorKVKey = "dingtalk_fallback_cursor"

func (w *dingTalkWorker) computeFallbackSince(ctx context.Context, now time.Time, manual bool) time.Time {
	if manual {
		return now.Add(-24 * time.Hour)
	}
	raw, _ := w.sched.store.GetKV(ctx, dtFallbackCursorKVKey)
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil && !parsed.IsZero() {
		since := parsed.Add(-5 * time.Minute) // 5m overlap prevents boundary misses
		if minAllowed := now.Add(-24 * time.Hour); since.Before(minAllowed) {
			since = minAllowed
		}
		if since.After(now) {
			since = now.Add(-15 * time.Minute)
		}
		return since
	}
	// First run without persisted cursor: look back 4 hours so today's missed messages are caught
	// without dredging up yesterday's resolved conversations.
	return now.Add(-4 * time.Hour)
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
// to catch anything missed during startup, OS sleep/wake, or WebSocket disconnect.
func (w *dingTalkWorker) RunFallbackPoll(ctx context.Context, manual bool) (int, error) {
	w.fallbackMu.Lock()
	defer w.fallbackMu.Unlock()

	cfg, _ := w.sched.store.LoadSettings(ctx)
	now := time.Now()
	inActive := sources.IsDingTalkActiveTime(cfg, now)
	if !manual && !inActive && !cfg.DingTalkAtMeAlways {
		return 0, nil
	}
	since := w.computeFallbackSince(ctx, now, manual)

	msgs, err := sources.FetchDingTalkAtMeRecent(ctx, cfg, 1)
	w.mu.Lock()
	w.lastSyncAt = now.Local().Format("15:04:05")
	if err != nil {
		w.lastError = err.Error()
		w.mu.Unlock()
		return 0, err
	}
	w.lastError = ""
	w.mu.Unlock()

	// Build a single in-memory snapshot of DingTalk tasks for this poll pass to eliminate O(M*N) SQLite scans.
	allTasks, _ := w.sched.store.ListTasksLight(ctx)
	activeCIDs := map[string]bool{}
	var dtTasks []domain.Task
	for _, t := range allTasks {
		if t.Source != domain.SourceDingTalkDida {
			continue
		}
		dtTasks = append(dtTasks, t)
		if t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
			continue
		}
		if cid := extractDingTalkCIDFromTask(t); cid != "" {
			activeCIDs[cid] = true
		}
		if name := normalizeDingTalkChannelName(t.SourceChannel); name != "" {
			activeCIDs["name:"+name] = true
		}
	}
	isAlreadyInSnapshot := func(msgID string) bool {
		if msgID == "" {
			return false
		}
		for _, t := range dtTasks {
			if strings.Contains(t.DingTalkAnchor, msgID) || strings.Contains(t.ExternalID, msgID) || strings.Contains(t.Description, msgID) {
				return true
			}
		}
		return false
	}

	created := 0

	// Channel 2A: @me messages since watermark
	for _, m := range msgs {
		if !isMessageAtOrAfter(m.CreatedAt, since) {
			continue
		}
		if !manual {
			if _, ok := sources.ShouldAcceptDingTalkEvent("at-me", m, cfg, activeCIDs, false, now); !ok {
				continue
			}
		}
		if m.MsgID != "" && isAlreadyInSnapshot(m.MsgID) {
			continue
		}
		if w.dedupMark(m.MsgID, "at-me") {
			continue
		}
		if w.processEventWithAgent(ctx, "at-me", m) {
			created++
		}
	}

	// Fetch recently active conversations (direct + group) once for Channels 2B & 2C
	var recentConvs []sources.DingTalkConversationSummary
	if (manual || inActive) && (cfg.DingTalkWatchDirect || cfg.DingTalkWatchGroup) {
		if convs, cErr := sources.FetchDingTalkRecentConversations(ctx, cfg, since); cErr == nil {
			recentConvs = convs
		}
	}

	// Channel 2B: Recent private DMs (matching T3 Code's periodic DM catch-up)
	if (manual || inActive) && cfg.DingTalkWatchDirect && len(recentConvs) > 0 {
		checkedDMs := 0
		for _, conv := range recentConvs {
			if conv.Type != "direct" || checkedDMs >= 8 {
				continue
			}
			// Fast pre-check ignored bot/assistant DMs (e.g. 云效助手, 日历助手) before fetching messages
			probeMeta := sources.DingTalkEventMeta{CID: conv.CID, ConvName: conv.Name, Sender: conv.Name, Text: "probe"}
			if _, ok := sources.ShouldAcceptDingTalkEvent("direct", probeMeta, cfg, activeCIDs, false, now); !ok {
				continue
			}
			checkedDMs++
			dmMsgs := sources.FetchDingTalkContextMessages(ctx, cfg, conv.CID, conv.Name, 5)
			for _, m := range dmMsgs {
				if m.CID == "" {
					m.CID = conv.CID
				}
				if m.ConvName == "" {
					m.ConvName = conv.Name
				}
				if !isMessageAtOrAfter(m.CreatedAt, since) {
					continue
				}
				if m.IsBot || m.IsSelf || m.MsgID == "" {
					continue
				}
				if _, ok := sources.ShouldAcceptDingTalkEvent("direct", m, cfg, activeCIDs, false, now); !ok {
					continue
				}
				if isAlreadyInSnapshot(m.MsgID) || w.dedupMark(m.MsgID, "direct") {
					continue
				}
				if w.processEventWithAgent(ctx, "direct", m) {
					created++
				}
				// Inspect only the newest qualifying trigger per DM (Triage already reads 8 surrounding context messages)
				break
			}
		}
	}

	// Channel 2C: Configured watch groups + active DingTalk todo groups
	if (manual || inActive) && cfg.DingTalkWatchGroup {
		checkedGroupCIDs := map[string]bool{}
		checkedGroupNames := map[string]bool{}
		inspectGroup := func(cid, gName string) {
			gMsgs := sources.FetchDingTalkContextMessages(ctx, cfg, cid, gName, 5)
			for _, m := range gMsgs {
				if m.CID == "" {
					m.CID = cid
				}
				if m.ConvName == "" {
					m.ConvName = gName
				}
				if !isMessageAtOrAfter(m.CreatedAt, since) {
					continue
				}
				if m.IsBot || m.IsSelf || m.MsgID == "" {
					continue
				}
				if _, ok := sources.ShouldAcceptDingTalkEvent("group", m, cfg, activeCIDs, false, now); !ok {
					continue
				}
				if isAlreadyInSnapshot(m.MsgID) || w.dedupMark(m.MsgID, "group") {
					continue
				}
				if w.processEventWithAgent(ctx, "group", m) {
					created++
				}
				break
			}
		}
		for _, gName := range cfg.DingTalkWatchGroups {
			gName = strings.TrimSpace(gName)
			if gName == "" || checkedGroupNames[gName] {
				continue
			}
			checkedGroupNames[gName] = true
			inspectGroup("", gName)
		}
		checkedActiveGroups := 0
		for _, conv := range recentConvs {
			if conv.Type != "group" || checkedActiveGroups >= 6 {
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
			inspectGroup(conv.CID, conv.Name)
		}
	}

	_ = w.sched.store.SetKV(ctx, dtFallbackCursorKVKey, now.Format(time.RFC3339))
	if created > 0 || manual {
		w.sched.emit("state:changed", nil)
	}
	return created, nil
}

func isWithinRecentHours(ts string, hours int) bool {
	parsed, ok := sources.ParseDingTalkTime(ts)
	if !ok {
		return true
	}
	return time.Since(parsed) <= time.Duration(hours)*time.Hour
}

func (w *dingTalkWorker) alreadyProcessed(ctx context.Context, cid, msgID string) bool {
	if msgID == "" {
		return false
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
		if t.Source == domain.SourceDingTalkDida && (strings.Contains(t.DingTalkAnchor, msgID) || strings.Contains(t.ExternalID, msgID) || strings.Contains(t.Description, msgID)) {
			return true
		}
	}
	return false
}

func (w *dingTalkWorker) openTasksForCID(ctx context.Context, cid, convName string) []domain.Task {
	tasks, err := w.sched.store.ListTasksLight(ctx)
	if err != nil {
		return nil
	}
	var out []domain.Task
	for _, t := range tasks {
		if t.Source != domain.SourceDingTalkDida {
			continue
		}
		if t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
			continue
		}
		tCID := extractDingTalkCIDFromTask(t)
		if (cid != "" && tCID == cid) || (convName != "" && strings.Contains(t.SourceChannel, convName)) {
			out = append(out, t)
		}
	}
	return out
}

func (w *dingTalkWorker) processEventWithAgent(ctx context.Context, kind string, meta sources.DingTalkEventMeta) bool {
	w.triageMu.Lock()
	defer w.triageMu.Unlock()

	if meta.MsgID != "" && kind != "self-reply" && w.alreadyProcessed(ctx, meta.CID, meta.MsgID) {
		return false
	}

	cfg, _ := w.sched.store.LoadSettings(ctx)
	w.sched.mu.Lock()
	stations := append([]domain.StationProbe(nil), w.sched.stations...)
	w.sched.mu.Unlock()

	ctxMsgs := sources.FetchDingTalkContextMessages(ctx, cfg, meta.CID, meta.ConvName, 8)
	existing := w.openTasksForCID(ctx, meta.CID, meta.ConvName)
	// Resolve missing conversation name from context messages or existing tasks sharing the same CID
	if strings.TrimSpace(meta.ConvName) == "" {
		for _, cm := range ctxMsgs {
			if n := strings.TrimSpace(cm.ConvName); n != "" {
				meta.ConvName = n
				break
			}
		}
	}
	if strings.TrimSpace(meta.ConvName) == "" && meta.CID != "" {
		for _, et := range existing {
			if n := normalizeDingTalkChannelName(et.SourceChannel); n != "" {
				meta.ConvName = n
				break
			}
		}
	}

	dec, engine, _ := sources.TriageDingTalkWithAgent(ctx, cfg, stations, sources.DingTalkTriageInput{
		EventKind:      kind,
		Meta:           meta,
		ContextMsgs:    ctxMsgs,
		ExistingTasks:  existing,
		SelfAliases:    cfg.DingTalkSelfAliases,
		CurrentTimeStr: time.Now().Local().Format("2006-01-02 15:04 (Mon)"),
	})

	nowStr := time.Now().Local().Format("15:04")
	ch := meta.ConvName
	if ch == "" {
		ch = "单聊"
	}
	sender := meta.Sender
	if sender == "" {
		sender = "同事"
	}

	switch dec.Action {
	case "create":
		extID := fmt.Sprintf("dingtalk:%s:%s", meta.CID, meta.MsgID)
		if meta.MsgID == "" {
			extID = fmt.Sprintf("dingtalk:%s:%d", meta.CID, time.Now().Unix())
		}
		title := strings.TrimSpace(dec.Title)
		if title == "" {
			title = "钉钉待办：" + meta.Sender
		}
		cat := strings.TrimSpace(dec.Category)
		if cat == "" {
			cat = "任务"
		}
		body := sources.FormatDingTalkTaskBody(meta, dec)
		dueStr := strings.TrimSpace(dec.Due)
		if dueStr == "" || dueStr == "今日" || dueStr == "今天" {
			dueStr = time.Now().Local().Format("2006-01-02") + " 23:59"
		}
		task := domain.Task{
			ID:              "dt_" + uuid.NewString()[:8],
			Source:          domain.SourceDingTalkDida,
			ExternalID:      extID,
			DingTalkAnchor:  extID,
			SourceLabel:     "钉钉 · " + cat,
			SourceProject:   cat,
			SourceRequester: sender,
			SourceChannel:   "钉钉 · " + ch,
			SourceCreatedAt: time.Now().Local().Format("今日 15:04"),
			SourceCategory:  cat,
			SourceStatusID:  "undone",
			SourceStatus:    "未完成",
			Title:           title,
			Description:     body,
			Tags:            []string{"钉钉待办"},
			DueAt:           dueStr,
			Priority:        dec.Priority,
			Status:          domain.StatusInbox,
			Phase:           "钉钉待办",
		}
		if cfg.DingTalkSyncToDida && strings.TrimSpace(cfg.DidaToken) != "" {
			if created, err := w.sched.syncer.CreateRemoteTask(ctx, cfg, "dida365", task); err == nil && created.ExternalID != "" {
				task.ExternalID = created.ExternalID
				task.SourceProjectID = created.SourceProjectID
			}
		}
		if err := w.sched.store.SaveTask(ctx, task); err != nil {
			w.mu.Lock()
			w.lastError = "保存钉钉待办失败: " + err.Error()
			w.mu.Unlock()
			return false
		}
		// Immediately extract real image/video/file attachments to local disk in background when DingTalk message contains media
		if meta.IsFileOrMedia || len(sources.ExtractDingTalkMediaRefs(body)) > 0 {
			savedTask := task
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
				defer cancel()
				dtMedia, mErr := sources.FetchDingTalkTaskMedia(bgCtx, cfg, savedTask, w.sched.workspace.SourceMediaDir(savedTask.ID), true)
				if mErr != nil || len(dtMedia) == 0 {
					return
				}
				_, _ = w.sched.store.UpdateTask(bgCtx, savedTask.ID, func(cur *domain.Task) (bool, error) {
					cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, dtMedia)
					return true, nil
				})
				w.sched.emit("state:changed", nil)
			}()
		}
		w.invalidateCaches()
		w.appendLog(domain.DingTalkIntakeLog{
			Time: nowStr, Channel: ch, Sender: sender, Action: "create",
			Summary: fmt.Sprintf("已建待办「%s」", title), Engine: engine,
		})
		played := w.sched.playSoundForEvent(ctx, "incoming")
		w.sched.refreshTrayBadge(ctx)
		w.sched.emit("state:changed", nil)
		w.sched.emit("tasks:incoming", domain.IncomingTasksPayload{
			Tasks:       []domain.Task{task},
			TimeoutSec:  cfg.IncomingToastSec,
			SoundPlayed: played,
		})
		return true

	case "progress":
		targetID := strings.TrimSpace(dec.TargetTaskID)
		if targetID == "" && len(existing) > 0 {
			targetID = existing[0].ID
		}
		note := strings.TrimSpace(dec.ProgressNote)
		if note == "" {
			note = "【进展】" + meta.Text
		}
		if targetID != "" {
			_, _ = w.sched.store.UpdateTask(ctx, targetID, func(cur *domain.Task) (bool, error) {
				nowC := time.Now()
				cur.LatestProgress = note
				cur.Comments = append([]domain.TaskComment{{
					ID:          "dt_p_" + uuid.NewString()[:8],
					Author:      sender,
					Content:     note,
					CreatedAt:   nowC.Local().Format("01-02 15:04"),
					CreatedAtMs: nowC.UnixMilli(),
					Source:      "dingtalk_dida",
					IsMine:      meta.IsSelf,
				}}, cur.Comments...)
				return true, nil
			})
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "progress",
				Summary: note, Engine: engine,
			})
			w.sched.emit("state:changed", nil)
		}
		return false

	case "complete":
		targetID := strings.TrimSpace(dec.TargetTaskID)
		if targetID == "" && len(existing) > 0 {
			targetID = existing[0].ID
		}
		note := strings.TrimSpace(dec.ProgressNote)
		if note == "" {
			note = "【完成】已在钉钉闭环"
		}
		if targetID != "" {
			var closedDirectly bool
			_, _ = w.sched.store.UpdateTask(ctx, targetID, func(cur *domain.Task) (bool, error) {
				nowC := time.Now()
				cur.LatestProgress = note
				cur.Comments = append([]domain.TaskComment{{
					ID:          "dt_c_" + uuid.NewString()[:8],
					Author:      sender,
					Content:     note,
					CreatedAt:   nowC.Local().Format("01-02 15:04"),
					CreatedAtMs: nowC.UnixMilli(),
					Source:      "dingtalk_dida",
					IsMine:      meta.IsSelf,
				}}, cur.Comments...)
				// Never clobber an active AI session (running / needs_me / review); surface a gentle banner instead.
				if cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusReview {
					cur.SourceChanged = true
					cur.SourceUpdateMsg = "钉钉侧已回复闭环，请核对当前智能体进度后再决定是否验收"
					return true, nil
				}
				cur.Status = domain.StatusDone
				cur.Phase = "钉钉已闭环"
				cur.SourceStatusID = "completed"
				cur.SourceStatus = "已完成"
				doneAt := time.Now().UTC()
				freezeElapsed(cur, doneAt)
				if cur.CompletedAt == nil {
					cur.CompletedAt = &doneAt
				}
				closedDirectly = true
				return true, nil
			})
			w.invalidateCaches()
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "complete",
				Summary: note, Engine: engine,
			})
			if closedDirectly {
				w.sched.playSoundForEvent(ctx, "completed")
			}
			w.sched.refreshTrayBadge(ctx)
			w.sched.emit("state:changed", nil)
		}
		return false

	default:
		w.appendLog(domain.DingTalkIntakeLog{
			Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
			Summary: dec.Reason, Engine: engine,
		})
		return false
	}
}
