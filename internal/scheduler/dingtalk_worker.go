package scheduler

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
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

	mu           sync.Mutex
	runCtx       context.Context
	cancelRun    context.CancelFunc
	runSig       string
	running      bool
	streamWG     *sync.WaitGroup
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
	cidNames       map[string]string // cid -> resolved group/chat display name
	cidTypes       map[string]string // cid -> "dm" | "group"

	seenMu        sync.Mutex
	seenMsgIDs    map[string]int  // msgID -> committed priority (ONLY marked AFTER processEventWithAgent succeeds!)
	seenOrder     []string        // FIFO ring order for bounded eviction
	inFlightMsg   map[string]bool // currently queued or being triaged (cleared on error/cancel/reconcile!)
	recentInbound map[string]time.Time

	batchMu        sync.Mutex
	pending        map[string][]dingTalkQueuedEvent // cid -> distinct queued events (never drops different MsgIDs!)
	batchTimer     *time.Timer
	batchFireAt    time.Time
	triageMu       sync.Mutex // serialize agent triage calls so we don't spawn overlapping LLM CLIs
	fallbackMu     sync.Mutex // serialize fallback poll runs across startup/periodic/wake/manual triggers
}

func newDingTalkWorker(s *Scheduler) *dingTalkWorker {
	return &dingTalkWorker{
		sched:         s,
		cidNames:      map[string]string{},
		cidTypes:      map[string]string{},
		seenMsgIDs:    map[string]int{},
		inFlightMsg:   map[string]bool{},
		recentInbound: map[string]time.Time{},
		pending:       map[string][]dingTalkQueuedEvent{},
	}
}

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
	// Do not spawn `dws event +listen-im` while dws is known unauthenticated: otherwise dws exits with
	// `token data not found` and leaves a stale listener error banner even after QR login succeeds!
	if dwsSt, fresh := sources.GetCachedDWSStatus(cfg); fresh && !dwsSt.Ready && dwsSt.NeedsAuth {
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
	w.batchFireAt = time.Time{}
	dropped := w.pending
	w.pending = map[string][]dingTalkQueuedEvent{}
	w.batchMu.Unlock()

	// Release in-flight flags for any cleared pending events so fallback poll can pick them up cleanly
	if len(dropped) > 0 {
		w.seenMu.Lock()
		for _, list := range dropped {
			for _, ev := range list {
				if ev.meta.MsgID != "" {
					delete(w.inFlightMsg, ev.meta.MsgID)
				}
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
		waitErr := cmd.Wait()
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
		// After unexpected stream disconnect & reconnect delay, trigger a background catch-up poll so gap messages aren't missed.
		if time.Since(started) >= 15*time.Second {
			go func() {
				pCtx, pCancel := context.WithTimeout(ctx, 45*time.Second)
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
	var activeCIDs map[string]bool
	if kind == "group" || kind == "self-reply" || meta.IsSelf {
		activeCIDs = w.getCachedActiveCIDs(ctx)
	}
	effKind, ok := sources.ShouldAcceptDingTalkEvent(kind, meta, cfg, activeCIDs, w.isRecentInbound(meta.CID), time.Now())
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
	delaySec := cfg.DingTalkMsgDebounceSec
	if delaySec <= 0 {
		delaySec = 30
	}
	if effKind == "at-me" || effKind == "self-reply" || effKind == "at-all" {
		delaySec = cfg.DingTalkAtMeDebounceSec
		if delaySec <= 0 {
			delaySec = 10
		}
	}
	delay := time.Duration(delaySec) * time.Second
	w.enqueuePending(ctx, key, effKind, meta, delay)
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
		if len(list) >= 20 {
			list = list[len(list)-19:]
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

// coalesceDingTalkBurstEvents merges consecutive messages from the same sender in the same conversation
// (e.g. a peer splitting one topic into 3 short DM bubbles within seconds/minutes) into a single combined event
// so AI triage sees the complete thought in one call and never creates fragmented duplicate todos.
func coalesceDingTalkBurstEvents(items []dingTalkQueuedEvent) []dingTalkQueuedEvent {
	if len(items) <= 1 {
		return items
	}
	var out []dingTalkQueuedEvent
	for _, it := range items {
		merged := false
		if len(out) > 0 {
			prev := &out[len(out)-1]
			sameCID := prev.meta.CID != "" && prev.meta.CID == it.meta.CID
			sameSender := prev.meta.IsSelf == it.meta.IsSelf &&
				(strings.EqualFold(strings.TrimSpace(prev.meta.Sender), strings.TrimSpace(it.meta.Sender)) ||
					(prev.meta.SenderID != "" && prev.meta.SenderID == it.meta.SenderID))
			withinWindow := true
			if t1, ok1 := sources.ParseDingTalkTime(prev.meta.CreatedAt); ok1 {
				if t2, ok2 := sources.ParseDingTalkTime(it.meta.CreatedAt); ok2 {
					diff := t2.Sub(t1)
					if diff < 0 {
						diff = -diff
					}
					withinWindow = diff <= 3*time.Minute
				}
			}
			if sameCID && sameSender && withinWindow {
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

func (w *dingTalkWorker) flushPending(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	w.batchMu.Lock()
	var items []dingTalkQueuedEvent
	for _, list := range w.pending {
		items = append(items, coalesceDingTalkBurstEvents(list)...)
	}
	w.pending = map[string][]dingTalkQueuedEvent{}
	w.batchTimer = nil
	w.batchFireAt = time.Time{}
	w.batchMu.Unlock()

	defer func() {
		w.seenMu.Lock()
		for _, it := range items {
			if it.meta.MsgID != "" {
				delete(w.inFlightMsg, it.meta.MsgID)
			}
			for _, mid := range it.extraMsgIDs {
				delete(w.inFlightMsg, mid)
			}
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

const (
	dtFallbackCursorKVKey     = "dingtalk_fallback_cursor"
	dtFallbackCursorAtMeKVKey = "dingtalk_fallback_cursor_atme"
	dtFallbackCursorConvKVKey = "dingtalk_fallback_cursor_conv"
	dtProcessedMsgIDsKVKey    = "dingtalk_processed_msgids"
)

func (w *dingTalkWorker) computeFallbackSince(ctx context.Context, now time.Time, manual bool) time.Time {
	return w.computeFallbackSinceForKey(ctx, dtFallbackCursorKVKey, now, manual)
}

func (w *dingTalkWorker) computeFallbackSinceForKey(ctx context.Context, kvKey string, now time.Time, manual bool) time.Time {
	if manual {
		return now.Add(-24 * time.Hour)
	}
	raw, _ := w.sched.store.GetKV(ctx, kvKey)
	if strings.TrimSpace(raw) == "" && kvKey != dtFallbackCursorKVKey {
		raw, _ = w.sched.store.GetKV(ctx, dtFallbackCursorKVKey)
	}
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil && !parsed.IsZero() {
		since := parsed.Add(-5 * time.Minute) // 5m overlap prevents boundary misses
		// Allow up to 72h lookback so overnight + full weekend gaps are never dropped on Monday morning!
		if minAllowed := now.Add(-72 * time.Hour); since.Before(minAllowed) {
			since = minAllowed
		}
		if since.After(now) {
			since = now.Add(-15 * time.Minute)
		}
		return since
	}
	// First run without persisted cursor: look back 4 hours so today's missed messages are caught
	return now.Add(-4 * time.Hour)
}

func (w *dingTalkWorker) loadPersistedProcessedMsgIDs(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	raw, _ := w.sched.store.GetKV(ctx, dtProcessedMsgIDsKVKey)
	if strings.TrimSpace(raw) == "" {
		return out
	}
	var ids []string
	if json.Unmarshal([]byte(raw), &ids) == nil {
		for _, id := range ids {
			if id != "" {
				out[id] = true
			}
		}
	}
	return out
}

func (w *dingTalkWorker) persistProcessedMsgID(ctx context.Context, msgID string) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return
	}
	raw, _ := w.sched.store.GetKV(ctx, dtProcessedMsgIDsKVKey)
	var ids []string
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &ids)
	}
	for _, existing := range ids {
		if existing == msgID {
			return
		}
	}
	ids = append(ids, msgID)
	if len(ids) > 500 {
		ids = ids[len(ids)-500:]
	}
	if b, err := json.Marshal(ids); err == nil {
		_ = w.sched.store.SetKV(ctx, dtProcessedMsgIDsKVKey, string(b))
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

	cfg, _ := w.sched.store.LoadSettings(ctx)
	now := time.Now()
	inActive := sources.IsDingTalkActiveTime(cfg, now)
	if !manual && !inActive && !cfg.DingTalkAtMeAlways {
		return 0, nil
	}
	sinceAtMe := w.computeFallbackSinceForKey(ctx, dtFallbackCursorAtMeKVKey, now, manual)
	sinceConv := w.computeFallbackSinceForKey(ctx, dtFallbackCursorConvKVKey, now, manual)

	atMeDays := int(math.Ceil(now.Sub(sinceAtMe).Hours() / 24.0))
	if atMeDays < 1 {
		atMeDays = 1
	} else if atMeDays > 3 {
		atMeDays = 3
	}

	msgs, err := sources.FetchDingTalkAtMeRecent(ctx, cfg, atMeDays)
	w.mu.Lock()
	w.lastSyncAt = now.Local().Format("15:04:05")
	w.mu.Unlock()
	if err != nil {
		w.recordRuntimeError(err.Error(), manual)
		return 0, err
	}
	w.clearRuntimeError()

	// Build a single in-memory snapshot of DingTalk tasks + persisted processed msgIDs
	allTasks, _ := w.sched.store.ListTasksLight(ctx)
	persistedIDs := w.loadPersistedProcessedMsgIDs(ctx)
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
		if persistedIDs[msgID] {
			return true
		}
		for _, t := range dtTasks {
			if hasExactAnchorMsgID(t.DingTalkAnchor, msgID) || hasExactAnchorMsgID(t.ExternalID, msgID) || hasExactAnchorMsgID(t.Description, msgID) {
				return true
			}
		}
		return false
	}

	created := 0

	// Channel 2A: @me messages since atMe watermark (oldest -> newest)
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if !isMessageAtOrAfter(m.CreatedAt, sinceAtMe) {
			continue
		}
		if !manual {
			if _, ok := sources.ShouldAcceptDingTalkEventWithOptions("at-me", m, cfg, activeCIDs, false, now, false); !ok {
				continue
			}
		}
		if m.MsgID != "" && (isAlreadyInSnapshot(m.MsgID) || w.isAlreadyCommitted(m.MsgID, "at-me")) {
			continue
		}
		if w.processEventWithAgent(ctx, "at-me", m) {
			created++
		}
	}
	// Advance @me cursor independently after 2A succeeds
	_ = w.sched.store.SetKV(ctx, dtFallbackCursorAtMeKVKey, now.Format(time.RFC3339))

	// Channels 2B & 2C: ONLY run when manual or inside active hours; advance conv cursor ONLY if all fetches succeed!
	if (manual || inActive) && (cfg.DingTalkWatchDirect || cfg.DingTalkWatchGroup) {
		convFetchErr := false
		recentConvs, cErr := sources.FetchDingTalkRecentConversations(ctx, cfg, sinceConv)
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

		convSucceeded := 0
		processConvMessages := func(baseKind, cid, convName string) {
			convMsgs, mErr := sources.FetchDingTalkContextMessagesErr(ctx, cfg, cid, convName, 15, sinceConv)
			if mErr != nil {
				convFetchErr = true
				return
			}
			convSucceeded++
			// Collect oldest -> newest, then coalesce consecutive same-sender burst messages into one triage turn!
			var queued []dingTalkQueuedEvent
			for i := len(convMsgs) - 1; i >= 0; i-- {
				m := convMsgs[i]
				if m.CID == "" {
					m.CID = cid
				}
				if m.ConvName == "" {
					m.ConvName = convName
				}
				if !isMessageAtOrAfter(m.CreatedAt, sinceConv) {
					continue
				}
				if m.IsBot || m.MsgID == "" {
					continue
				}
				reqKind := baseKind
				if m.IsSelf {
					if !cfg.DingTalkWatchSelfReply {
						continue
					}
					reqKind = "self-reply"
				}
				effKind, ok := sources.ShouldAcceptDingTalkEventWithOptions(reqKind, m, cfg, activeCIDs, false, now, manual)
				if !ok {
					continue
				}
				if isAlreadyInSnapshot(m.MsgID) || w.isAlreadyCommitted(m.MsgID, effKind) {
					continue
				}
				queued = append(queued, dingTalkQueuedEvent{kind: effKind, prio: dingTalkKindPriority(effKind), meta: m})
			}
			for _, ev := range coalesceDingTalkBurstEvents(queued) {
				if w.processEventWithAgent(ctx, ev.kind, ev.meta, ev.extraMsgIDs...) {
					created++
				}
			}
		}

		// Channel 2B: Recent private DMs
		if cfg.DingTalkWatchDirect && len(recentConvs) > 0 {
			checkedDMs := 0
			for _, conv := range recentConvs {
				if conv.Type != "direct" || checkedDMs >= 20 {
					continue
				}
				probeMeta := sources.DingTalkEventMeta{CID: conv.CID, ConvName: conv.Name, Sender: conv.Name, Text: "probe"}
				if _, ok := sources.ShouldAcceptDingTalkEventWithOptions("direct", probeMeta, cfg, activeCIDs, false, now, manual); !ok {
					continue
				}
				checkedDMs++
				processConvMessages("direct", conv.CID, conv.Name)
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
				// Reuse known CID from recentConvs when available to avoid slow --group name lookups.
				matchedCID := ""
				for _, rc := range recentConvs {
					if rc.Type == "group" && strings.EqualFold(strings.TrimSpace(rc.Name), gName) && rc.CID != "" {
						matchedCID = rc.CID
						checkedGroupCIDs[rc.CID] = true
						break
					}
				}
				processConvMessages("group", matchedCID, gName)
			}
			checkedActiveGroups := 0
			for _, conv := range recentConvs {
				if conv.Type != "group" || checkedActiveGroups >= 15 {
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
				processConvMessages("group", conv.CID, conv.Name)
			}
			// Also scan recent non-ignored normal groups so @所有人 messages during sleep/disconnect are never missed
			// (ShouldAcceptDingTalkEventWithOptions only lets through `m.IsAtAll` for non-watched/non-active groups).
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
				processConvMessages("group", conv.CID, conv.Name)
			}
		}

		// Advance cursor unless EVERY attempted conversation failed (prevents one renamed/stale watch group
		// from freezing the cursor into a permanent 72-hour, 47-subprocess storm).
		if !convFetchErr || convSucceeded > 0 {
			_ = w.sched.store.SetKV(ctx, dtFallbackCursorConvKVKey, now.Format(time.RFC3339))
			_ = w.sched.store.SetKV(ctx, dtFallbackCursorKVKey, now.Format(time.RFC3339))
		}
	}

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
	if w.loadPersistedProcessedMsgIDs(ctx)[msgID] {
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
		if t.Source == domain.SourceDingTalkDida && (hasExactAnchorMsgID(t.DingTalkAnchor, msgID) || hasExactAnchorMsgID(t.ExternalID, msgID) || hasExactAnchorMsgID(t.Description, msgID)) {
			return true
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
	if targetID != "" {
		for _, et := range existing {
			if et.ID == targetID {
				return targetID, true
			}
		}
		return "", false
	}
	if len(existing) == 1 {
		return existing[0].ID, true
	}
	return "", false
}

func buildPendingMediaStubs(items []dingTalkMediaDownloadItem) []domain.SourceMedia {
	if len(items) == 0 {
		return nil
	}
	out := make([]domain.SourceMedia, 0, len(items))
	for _, it := range items {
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
			ID:          "dt_p_" + uuid.NewString()[:8],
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
	w.triageMu.Lock()
	defer w.triageMu.Unlock()

	if meta.MsgID != "" && kind != "self-reply" && w.alreadyProcessed(ctx, meta.CID, meta.MsgID) {
		w.dedupMark(meta.MsgID, kind)
		for _, mid := range extraMsgIDs {
			w.dedupMark(mid, kind)
		}
		return false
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

	ctxMsgs := sources.FetchDingTalkContextMessages(ctx, cfg, meta.CID, meta.ConvName, 12)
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

	dwsSt, _ := sources.GetCachedDWSStatus(cfg)
	effAliases := sources.EffectiveDingTalkSelfAliases(cfg, dwsSt)
	dec, engine, _ := sources.TriageDingTalkWithAgent(ctx, cfg, stations, sources.DingTalkTriageInput{
		EventKind:         kind,
		Meta:              meta,
		ContextMsgs:       ctxMsgs,
		ExistingTasks:     existing,
		RecentClosedTasks: recentClosed,
		SelfAliases:       effAliases,
		CurrentTimeStr:    time.Now().Local().Format("2006-01-02 15:04 (Mon)"),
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

	commitDone := func() {
		if meta.MsgID != "" {
			w.dedupMark(meta.MsgID, kind)
			w.persistProcessedMsgID(ctx, meta.MsgID)
		}
		for _, mid := range extraMsgIDs {
			if strings.TrimSpace(mid) != "" {
				w.dedupMark(mid, kind)
				w.persistProcessedMsgID(ctx, mid)
			}
		}
	}

	// Same-topic auto-merge guard (#17): only override an explicit AI "create" decision when an active task
	// in the same conversation has an overwhelming match (exact quote/anchor, shared issue key, or very high topic similarity),
	// preventing group-chat black-hole hijacking of unrelated @me tasks.
	if dec.Action == "create" && len(existing) > 0 {
		if matched, score := sources.FindMatchingActiveTaskForDingTalk(existing, meta); matched != nil {
			minOverrideScore := 0.72
			if kind == "dm" || kind == "direct" || kind == "p2p" || strings.EqualFold(strings.TrimSpace(matched.DingTalkConvType), "dm") {
				minOverrideScore = 0.55
			}
			if score >= minOverrideScore {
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
		selectedCtx := sources.ResolveSelectedContextMsgs(meta, dec, ctxMsgs, existing, recentClosed, effAliases)
		body := sources.FormatDingTalkTaskBodyWithContext(meta, dec, selectedCtx)
		parsedInit := sources.ParseDingTalkFromDida(cat, title, body, []string{"钉钉待办"}, nil)
		dueStr := sources.NormalizeDingTalkDue(dec.Due)

		// Collect ALL media/file/video items from trigger message AND ONLY the selected relevant context messages!
		var createMediaItems []dingTalkMediaDownloadItem
		seenRes := map[string]bool{}
		for _, ref := range sources.ExtractDingTalkMediaRefs(meta.Text) {
			if !seenRes[ref.ResourceID] {
				seenRes[ref.ResourceID] = true
				createMediaItems = append(createMediaItems, dingTalkMediaDownloadItem{Ref: ref, CID: meta.CID, MsgID: resolveMediaOwnerMsgID(ref.ResourceID, meta, ctxMsgs)})
			}
		}
		for _, cm := range selectedCtx {
			for _, ref := range sources.ExtractDingTalkMediaRefs(cm.Text) {
				if !seenRes[ref.ResourceID] {
					seenRes[ref.ResourceID] = true
					ownerMID := strings.TrimSpace(cm.MediaOwners[ref.ResourceID])
					if ownerMID == "" {
						ownerMID = cm.MsgID
					}
					createMediaItems = append(createMediaItems, dingTalkMediaDownloadItem{Ref: ref, CID: dtFirstNonEmpty(cm.CID, meta.CID), MsgID: ownerMID})
				}
			}
		}

		convType := w.lookupCIDType(meta.CID)
		if convType == "" {
			convType = "group"
			if kind == "dm" || kind == "direct" || kind == "p2p" || ch == "单聊" || strings.EqualFold(ch, sender) {
				convType = "dm"
			}
		}
		task := domain.Task{
			ID:               "dt_" + uuid.NewString()[:8],
			Source:           domain.SourceDingTalkDida,
			ExternalID:       extID,
			DingTalkAnchor:   extID,
			DingTalkConvType: convType,
			DingTalkSenderID: strings.TrimSpace(meta.SenderID),
			SourceLabel:      "钉钉 · " + cat,
			SourceProject:    cat,
			SourceRequester:  sender,
			SourceChannel:    ch,
			SourceCreatedAt: time.Now().Local().Format("01-02 15:04"),
			SourceCategory:  cat,
			SourceStatusID:  "undone",
			SourceStatus:    "未完成",
			Title:           title,
			Description:     body,
			Fields:          parsedInit.Fields,
			SourceMedia:     buildPendingMediaStubs(createMediaItems),
			Tags:            []string{"钉钉待办"},
			DueAt:           dueStr,
			Priority:        dec.Priority,
			Status:          domain.StatusInbox,
			Phase:           "钉钉待办",
		}
		if err := w.sched.store.SaveTask(ctx, task); err != nil {
			w.mu.Lock()
			w.lastError = "保存钉钉待办失败: " + err.Error()
			w.mu.Unlock()
			return false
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
		played := w.sched.playSoundForEvent(ctx, "incoming")
		w.sched.refreshTrayBadge(ctx)
		w.sched.emit("state:changed", nil)
		w.sched.emit("tasks:incoming", domain.IncomingTasksPayload{
			Tasks:       []domain.Task{task},
			TimeoutSec:  cfg.IncomingToastSec,
			SoundPlayed: played,
		})
		// Mirror to Dida365 asynchronously so incoming DingTalk tasks appear in StarHelm within milliseconds
		// instead of blocking 10-20s on remote Dida365 MCP creation.
		if cfg.DingTalkSyncToDida && strings.TrimSpace(cfg.DidaToken) != "" {
			taskCopy := task
			cfgCopy := cfg
			go func() {
				rCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if created, err := w.sched.syncer.CreateRemoteTask(rCtx, cfgCopy, "dida365", taskCopy); err == nil && created.ExternalID != "" {
					_, _ = w.sched.store.UpdateTask(rCtx, taskCopy.ID, func(cur *domain.Task) (bool, error) {
						cur.ExternalID = created.ExternalID
						cur.SourceProjectID = created.SourceProjectID
						cur.SourceURL = created.SourceURL
						return true, nil
					})
					w.sched.emit("state:changed", nil)
				} else if err != nil {
					w.appendLog(domain.DingTalkIntakeLog{
						Time: time.Now().Format("15:04:05"), Channel: ch, Sender: sender, Action: "sync_warn",
						Summary: fmt.Sprintf("滴答同步失败（已保留本地待办）：%v", err), Engine: engine,
					})
				}
			}()
		}
		return true

	case "progress":
		targetID, validTarget := resolveValidTargetTask(dec.TargetTaskID, existing)
		if !validTarget {
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
				Summary: "未匹配到唯一目标待办，跳过进展更新", Engine: engine,
			})
			commitDone()
			return false
		}
		note := strings.TrimSpace(dec.ProgressNote)
		if note == "" {
			note = "【进展】" + sources.CleanDingTalkTextLinks(meta.Text)
		}
		note = preserveDingTalkMediaAndLinks(note, meta.Text)
		refs := sources.ExtractDingTalkMediaRefs(meta.Text)
		items := make([]dingTalkMediaDownloadItem, 0, len(refs))
		for _, ref := range refs {
			items = append(items, dingTalkMediaDownloadItem{Ref: ref, CID: meta.CID, MsgID: resolveMediaOwnerMsgID(ref.ResourceID, meta, ctxMsgs)})
		}
		stubs := buildPendingMediaStubs(items)

		var dupProgress bool
		updatedTask, uErr := w.sched.store.UpdateTask(ctx, targetID, func(cur *domain.Task) (bool, error) {
			nowC := time.Now()
			cur.LatestProgress = note
			dupProgress = hasDuplicateCommentContent(cur.Comments, note)
			if !dupProgress {
				cur.Comments = append([]domain.TaskComment{{
					ID:          "dt_p_" + uuid.NewString()[:8],
					Author:      sender,
					Content:     note,
					CreatedAt:   nowC.Local().Format("01-02 15:04"),
					CreatedAtMs: nowC.UnixMilli(),
					Source:      "dingtalk_dida",
					IsMine:      meta.IsSelf,
				}}, cur.Comments...)
			}
			if len(stubs) > 0 {
				cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, stubs)
			}
			return true, nil
		})
		if uErr != nil || updatedTask == nil {
			return false
		}
		commitDone()
		// Sync progress comment to Dida365 asynchronously when mirrored so Dida & StarHelm stay consistent
		if !dupProgress && cfg.DingTalkSyncToDida && strings.TrimSpace(cfg.DidaToken) != "" && updatedTask.ExternalID != "" && !strings.HasPrefix(updatedTask.ExternalID, "dingtalk:") {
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
		return false

	case "complete":
		targetID, validTarget := resolveValidTargetTask(dec.TargetTaskID, existing)
		if !validTarget {
			w.appendLog(domain.DingTalkIntakeLog{
				Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
				Summary: "未匹配到唯一目标待办，跳过自动完结", Engine: engine,
			})
			commitDone()
			return false
		}
		note := strings.TrimSpace(dec.ProgressNote)
		if note == "" {
			note = "【完成】已在钉钉闭环"
		}
		note = preserveDingTalkMediaAndLinks(note, meta.Text)
		refs := sources.ExtractDingTalkMediaRefs(meta.Text)
		items := make([]dingTalkMediaDownloadItem, 0, len(refs))
		for _, ref := range refs {
			items = append(items, dingTalkMediaDownloadItem{Ref: ref, CID: meta.CID, MsgID: resolveMediaOwnerMsgID(ref.ResourceID, meta, ctxMsgs)})
		}
		stubs := buildPendingMediaStubs(items)

		var closedDirectly bool
		var dupComplete bool
		updatedTask, uErr := w.sched.store.UpdateTask(ctx, targetID, func(cur *domain.Task) (bool, error) {
			nowC := time.Now()
			cur.LatestProgress = note
			dupComplete = hasDuplicateCommentContent(cur.Comments, note)
			if !dupComplete {
				cur.Comments = append([]domain.TaskComment{{
					ID:          "dt_c_" + uuid.NewString()[:8],
					Author:      sender,
					Content:     note,
					CreatedAt:   nowC.Local().Format("01-02 15:04"),
					CreatedAtMs: nowC.UnixMilli(),
					Source:      "dingtalk_dida",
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
			return false
		}
		if closedDirectly {
			_ = w.sched.store.ResolveAllCheckpoints(ctx, updatedTask.ID, "钉钉侧已闭环")
			w.sched.closeDesktopSessionForTask(ctx, *updatedTask)
		}
		commitDone()
		// Mirror closure / completion comment back to Dida365 so next sync won't revert SourceStatus to "未完成",
		// and surface any remote sync failure via WritebackStatus so the user can retry with 1 click!
		if strings.TrimSpace(cfg.DidaToken) != "" && updatedTask.ExternalID != "" && !sources.IsPureNativeDingTalk(*updatedTask) {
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
		if closedDirectly {
			w.sched.playSoundForEvent(ctx, "completed")
		}
		w.sched.refreshTrayBadge(ctx)
		w.sched.emit("state:changed", nil)
		return false

	default:
		commitDone()
		w.appendLog(domain.DingTalkIntakeLog{
			Time: nowStr, Channel: ch, Sender: sender, Action: "skip",
			Summary: dec.Reason, Engine: engine,
		})
		return false
	}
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
	note = strings.TrimSpace(note)
	cleanedRaw := sources.CleanDingTalkTextLinks(rawText)
	if cleanedRaw == "" && strings.TrimSpace(rawText) == "" {
		return note
	}
	var extras []string
	for _, ref := range sources.ExtractDingTalkMediaRefs(rawText) {
		if strings.Contains(note, ref.ResourceID) {
			continue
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
				ID:          "dt_m_" + uuid.NewString()[:8],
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
		_, _ = w.sched.store.UpdateTask(bgCtx, task.ID, func(cur *domain.Task) (bool, error) {
			cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, downloaded)
			return true, nil
		})
		w.sched.emit("state:changed", nil)
	}()
}

func dtFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
