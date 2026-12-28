package scheduler

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
)

const maxParkedLivePTYs = 8

// PTYAttachInfo returns the current live PTY replay snapshot and dimensions for xterm.js hydration.
type PTYAttachInfo struct {
	Supported   bool   `json:"supported"`
	Active      bool   `json:"active"`
	Live        bool   `json:"live"`
	StationID   string `json:"stationId"`
	LaunchMode  string `json:"launchMode"`
	Cols        int    `json:"cols"`
	Rows        int    `json:"rows"`
	Seq         uint64 `json:"seq"`
	SnapshotB64 string `json:"snapshotB64,omitempty"`
	PlainScreen string `json:"plainScreen,omitempty"`
}

func ptyConfigFingerprint(spec agents.RunSpec) string {
	return strings.Join([]string{
		string(spec.StationID),
		strings.TrimSpace(spec.WorkDir),
		strings.TrimSpace(spec.Model),
		strings.TrimSpace(spec.Effort),
		string(spec.PermissionMode),
		strings.ToLower(strings.TrimSpace(spec.Sandbox)),
		string(spec.IsolationPolicy),
		strings.ToLower(strings.TrimSpace(spec.StationOverride.LaunchMode)),
		strings.TrimSpace(spec.CustomArgs),
	}, "|")
}

func (s *Scheduler) registerManagedPTYLocked(taskID string, station domain.StationID, fingerprint string, ptyHandle agents.NativePTYHandle) {
	if s.livePTYs == nil {
		s.livePTYs = map[string]agents.NativePTYHandle{}
	}
	if s.livePTYStation == nil {
		s.livePTYStation = map[string]domain.StationID{}
	}
	if s.livePTYFingerprint == nil {
		s.livePTYFingerprint = map[string]string{}
	}
	s.livePTYs[taskID] = ptyHandle
	s.livePTYStation[taskID] = station
	s.livePTYFingerprint[taskID] = fingerprint
	s.touchLivePTYOrderLocked(taskID)
}

func (s *Scheduler) touchLivePTYOrderLocked(taskID string) {
	next := make([]string, 0, len(s.livePTYOrder)+1)
	for _, id := range s.livePTYOrder {
		if id != taskID {
			next = append(next, id)
		}
	}
	s.livePTYOrder = append(next, taskID)
}

func (s *Scheduler) evictExcessParkedPTYs(ctx context.Context) {
	var toClose []struct {
		id string
		h  agents.NativePTYHandle
	}
	s.mu.Lock()
	// First prune dead handles so they NEVER force eviction of healthy live parked PTYs!
	idleLiveIDs := make([]string, 0, len(s.livePTYOrder))
	for _, id := range s.livePTYOrder {
		h, ok := s.livePTYs[id]
		if !ok || h == nil {
			continue
		}
		if _, running := s.sessions[id]; running {
			continue
		}
		if !h.IsAlive() {
			delete(s.livePTYs, id)
			delete(s.livePTYStation, id)
			delete(s.livePTYFingerprint, id)
			continue
		}
		idleLiveIDs = append(idleLiveIDs, id)
	}
	for len(idleLiveIDs) > maxParkedLivePTYs {
		victim := idleLiveIDs[0]
		idleLiveIDs = idleLiveIDs[1:]
		if h := s.livePTYs[victim]; h != nil {
			toClose = append(toClose, struct {
				id string
				h  agents.NativePTYHandle
			}{id: victim, h: h})
			delete(s.livePTYs, victim)
			delete(s.livePTYStation, victim)
			delete(s.livePTYFingerprint, victim)
			if s.sessions[victim] == nil && !s.termBurstActive[victim] {
				delete(s.livePickerScreens, victim)
				delete(s.liveScreens, victim)
				s.resetSentScreenLocked(victim)
				delete(s.lastStepTouch, victim)
				delete(s.lastScreenEmit, victim)
			}
		}
	}
	keep := make([]string, 0, len(s.livePTYOrder))
	for _, id := range s.livePTYOrder {
		if _, ok := s.livePTYs[id]; ok {
			keep = append(keep, id)
		}
	}
	s.livePTYOrder = keep
	s.mu.Unlock()

	for _, item := range toClose {
		if plain := item.h.PlainScreen(); plain != "" {
			_ = s.store.SaveTaskScreen(ctx, item.id, plain)
		}
		_ = item.h.GracefulQuit()
	}
}

func (s *Scheduler) hasLiveManagedPTY(taskID string) bool {
	s.mu.Lock()
	h := s.livePTYs[taskID]
	s.mu.Unlock()
	return h != nil && h.IsAlive()
}

// closeManagedPTY gracefully shuts down any StarHelm-owned live PTY (active or parked) for taskID.
func (s *Scheduler) closeManagedPTY(ctx context.Context, taskID string) {
	h := s.detachManagedPTY(taskID)
	if h == nil {
		return
	}
	if plain := h.PlainScreen(); plain != "" {
		_ = s.store.SaveTaskScreen(ctx, taskID, plain)
	}
	_ = h.GracefulQuit()
}

// closeManagedPTYAsync detaches any StarHelm-owned live PTY immediately and performs screen flush
// and GracefulQuit (up to 1.5s) in the background so ReviewAccept / CloseTask / EditTask return instantly.
func (s *Scheduler) closeManagedPTYAsync(taskID string) {
	h := s.detachManagedPTY(taskID)
	if h == nil {
		return
	}
	go func() {
		if plain := h.PlainScreen(); plain != "" {
			sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.store.SaveTaskScreen(sCtx, taskID, plain)
			cancel()
		}
		_ = h.GracefulQuit()
	}()
}

func (s *Scheduler) detachManagedPTY(taskID string) agents.NativePTYHandle {
	s.mu.Lock()
	h := s.livePTYs[taskID]
	delete(s.livePTYs, taskID)
	delete(s.livePTYStation, taskID)
	delete(s.livePTYFingerprint, taskID)
	if s.sessions[taskID] == nil && !s.termBurstActive[taskID] {
		delete(s.livePickerScreens, taskID)
		delete(s.liveScreens, taskID)
		s.resetSentScreenLocked(taskID)
		delete(s.lastStepTouch, taskID)
		delete(s.lastScreenEmit, taskID)
	}
	if len(s.livePTYOrder) > 0 {
		keep := make([]string, 0, len(s.livePTYOrder))
		for _, id := range s.livePTYOrder {
			if id != taskID {
				keep = append(keep, id)
			}
		}
		s.livePTYOrder = keep
	}
	s.mu.Unlock()
	return h
}

// AttachPTY returns the current native PTY buffer snapshot and metadata so xterm.js can hydrate
// instantaneously with zero missed characters when switching cards or restoring the window.
func (s *Scheduler) AttachPTY(ctx context.Context, taskID string) (PTYAttachInfo, error) {
	t, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || t == nil {
		return PTYAttachInfo{}, errors.New("任务不存在")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	ov := cfg.StationOverrides[t.StationID]
	supported := agents.ShouldUseNativePTY(t.StationID, ov.LaunchMode)
	launchMode := strings.ToLower(strings.TrimSpace(ov.LaunchMode))
	if launchMode == "" && supported {
		launchMode = "pty"
	}

	s.mu.Lock()
	h := s.livePTYs[taskID]
	alive := h != nil && h.IsAlive()
	if alive {
		s.touchLivePTYOrderLocked(taskID)
	}
	_, isActive := s.sessions[taskID]
	s.mu.Unlock()

	info := PTYAttachInfo{
		Supported:  supported,
		Active:     isActive,
		Live:       alive,
		StationID:  string(t.StationID),
		LaunchMode: launchMode,
		Cols:       120,
		Rows:       36,
	}
	if alive {
		rawBytes, seq, cols, rows := h.ReplaySnapshot()
		info.Cols = cols
		info.Rows = rows
		info.Seq = seq
		if len(rawBytes) > 0 {
			info.SnapshotB64 = base64.StdEncoding.EncodeToString(rawBytes)
		}
		return info, nil
	}
	liveScr, _ := s.store.GetTaskScreen(ctx, taskID)
	if liveScr != "" && !isCorruptedLegacyVTScreen(liveScr) {
		info.PlainScreen = liveScr
	} else {
		if full, fErr := s.store.GetTask(ctx, taskID); fErr == nil && full != nil {
			if fallback := buildDormantScreenFallback(full); fallback != "" {
				info.PlainScreen = fallback
			}
		}
		if info.PlainScreen == "" && liveScr != "" {
			info.PlainScreen = liveScr
		}
	}
	return info, nil
}

// isCorruptedLegacyVTScreen detects pre-fix VTScreen snapshots damaged by CJK single-width column drift
// (characterized by multiple rows with giant >=50-space gaps shifting box-drawing borders or prose to the right edge).
func isCorruptedLegacyVTScreen(screen string) bool {
	if strings.TrimSpace(screen) == "" {
		return false
	}
	bigGap := strings.Repeat(" ", 50)
	suspicious := 0
	for _, ln := range strings.Split(screen, "\n") {
		idx := strings.Index(ln, bigGap)
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(ln[idx:])
		if rest == "" {
			continue
		}
		// Ignore normal right-aligned status/powerline bars or centered badges
		if strings.HasPrefix(rest, "\ue0b6") || strings.HasPrefix(rest, "[ ⧉") {
			continue
		}
		suspicious++
		if suspicious >= 3 {
			return true
		}
	}
	return false
}

// buildDormantScreenFallback synthesizes a clean, readable terminal recap from structured Steps / Summary
// when a dormant native PTY session has no valid live screen snapshot yet (or had a legacy corrupted snapshot).
func buildDormantScreenFallback(t *domain.Task) string {
	if t == nil {
		return ""
	}
	var sections []string
	var recent []domain.StepEvent
	for i := len(t.Steps) - 1; i >= 0 && len(recent) < 4; i-- {
		st := t.Steps[i]
		title := strings.TrimSpace(st.Title)
		if title == "" {
			continue
		}
		if st.Kind == "OUT" || st.Kind == "USER" {
			recent = append(recent, st)
		}
	}
	for i := len(recent) - 1; i >= 0; i-- {
		st := recent[i]
		body := strings.TrimSpace(st.Title)
		if st.Kind == "OUT" {
			raw := strings.TrimSpace(st.Raw)
			if raw != "" && !strings.HasPrefix(raw, "{") && !strings.HasPrefix(raw, "[") && len(raw) > len(body) {
				body = raw
			}
		}
		if st.Kind == "USER" {
			sections = append(sections, "\x1b[36m❯ \x1b[0m"+body)
		} else {
			sections = append(sections, body)
		}
	}
	if len(sections) == 0 && strings.TrimSpace(t.Summary) != "" {
		sections = append(sections, strings.TrimSpace(t.Summary))
	}
	if len(sections) == 0 {
		return ""
	}
	sections = append(sections, "\x1b[90m────────────────────────────────────────────────────────\x1b[0m\n\x1b[90m终端已休眠 · 在下方发送消息将自动 --resume 唤醒原生交互终端\x1b[0m")
	return strings.Join(sections, "\n\n")
}

// WritePTYInput forwards raw keyboard bytes (UTF-8, ANSI arrows, Shift+Tab, Ctrl+C, Bracketed Paste)
// directly into a live StarHelm-managed PTY process.
func (s *Scheduler) WritePTYInput(ctx context.Context, taskID, data string, isBase64 bool) error {
	var raw []byte
	if isBase64 {
		b, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return err
		}
		raw = b
	} else {
		raw = []byte(data)
	}
	if len(raw) == 0 {
		return nil
	}

	s.mu.Lock()
	h := s.livePTYs[taskID]
	if h == nil {
		if cur, ok := s.sessions[taskID].(agents.NativePTYHandle); ok {
			h = cur
		}
	}
	if h != nil {
		s.touchLivePTYOrderLocked(taskID)
	}
	s.mu.Unlock()

	if h == nil || !h.IsAlive() {
		return errors.New("当前终端会话未在运行（可发送追问或点击继续自动恢复）")
	}
	if err := h.WriteRaw(raw); err != nil {
		return err
	}
	// If typing directly in a parked live PTY just submitted a prompt (arming turnActive),
	// synchronously promote StatusReview/Paused -> StatusRunning BEFORE returning RPC so the UI
	// moves the task into the active list immediately without waiting for async ctrlEvCh!
	if tc, ok := h.(agents.TurnActiveChecker); ok && tc.IsTurnActive() {
		s.mu.Lock()
		_, isActive := s.sessions[taskID]
		s.mu.Unlock()
		if !isActive {
			s.handlePTYTurnActive(ctx, taskID)
		}
	}
	return nil
}

// ResizePTY updates the ConPTY / Unix PTY window dimensions to match xterm.js FitAddon dimensions.
func (s *Scheduler) ResizePTY(_ context.Context, taskID string, cols, rows int) error {
	s.mu.Lock()
	h := s.livePTYs[taskID]
	if h == nil {
		if cur, ok := s.sessions[taskID].(agents.NativePTYHandle); ok {
			h = cur
		}
	}
	s.mu.Unlock()
	if h == nil || !h.IsAlive() {
		return nil
	}
	return h.Resize(cols, rows)
}

// handlePTYTurnActive re-activates task tracking when a user types a follow-up directly into
// a parked live PTY terminal (e.g. while the task was sitting in StatusReview or StatusPaused).
func (s *Scheduler) handlePTYTurnActive(ctx context.Context, taskID string) {
	if s.quitting.Load() {
		return
	}
	s.mu.Lock()
	h := s.livePTYs[taskID]
	if h == nil || !h.IsAlive() {
		s.mu.Unlock()
		return
	}
	if _, alreadyActive := s.sessions[taskID]; alreadyActive {
		s.mu.Unlock()
		return
	}
	newRunID := "run_" + uuid.NewString()[:8]
	// Stamp newRunID onto the PTY BEFORE publishing s.activeRunID so early Turn-2 events aren't dropped with stale runID!
	h.SetRunID(newRunID)
	s.sessions[taskID] = h.(agents.SessionHandle)
	s.activeRunID[taskID] = newRunID
	s.mu.Unlock()

	now := time.Now().UTC()
	var moved bool
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusReview && cur.Status != domain.StatusPaused {
			return false, nil
		}
		if cur.StartedAt == nil {
			cur.StartedAt = &now
		}
		cur.Status = domain.StatusRunning
		cur.ActiveRunID = newRunID
		cur.Phase = "终端交互执行中"
		cur.LastError = ""
		cur.Stalled = false
		cur.NeedsMeSince = nil
		cur.LastOutputAt = &now
		moved = true
		return true, nil
	})
	if !moved {
		s.mu.Lock()
		if s.activeRunID[taskID] == newRunID {
			delete(s.sessions, taskID)
			delete(s.activeRunID, taskID)
		}
		s.mu.Unlock()
		return
	}
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
}
