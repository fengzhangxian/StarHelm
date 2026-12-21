package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	synclib "starhelm/internal/sync"
	"starhelm/internal/sync/mailbox"
)

const (
	defaultChatLeaseTTL           = 120 * time.Second
	defaultChatLeaseRenewInterval = 45 * time.Second
)

var (
	chatLeaseTTLOverride           atomic.Int64
	chatLeaseRenewIntervalOverride atomic.Int64
)

func chatSyncLeaseTimings() (ttl, renewInterval time.Duration) {
	ttl = defaultChatLeaseTTL
	if ns := chatLeaseTTLOverride.Load(); ns > 0 {
		ttl = time.Duration(ns)
	}
	renewInterval = defaultChatLeaseRenewInterval
	if ns := chatLeaseRenewIntervalOverride.Load(); ns > 0 {
		renewInterval = time.Duration(ns)
	}
	return ttl, renewInterval
}

func isChatLeaseLostError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mailbox.ErrPreconditionFailed) || errors.Is(err, mailbox.ErrNotFound) {
		return true
	}
	var held *synclib.LeaseHeldError
	return errors.As(err, &held)
}

type chatLeaseHandle struct {
	mu        sync.Mutex
	tok       domain.SyncLeaseToken
	onLost    func()
	lost      bool
	stopRenew context.CancelFunc
	doneCh    chan struct{}
	sched     *Scheduler
	stopOnce  sync.Once
	relOnce   sync.Once
}

func (h *chatLeaseHandle) setOnLeaseLost(fn func()) {
	if h == nil {
		return
	}
	h.mu.Lock()
	alreadyLost := h.lost
	h.onLost = fn
	h.mu.Unlock()
	if alreadyLost && fn != nil {
		fn()
	}
}

func (h *chatLeaseHandle) isLost() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	lost := h.lost
	h.mu.Unlock()
	return lost
}

func (h *chatLeaseHandle) stopRenewOnly() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() {
		if h.stopRenew != nil {
			h.stopRenew()
		}
		if h.doneCh != nil {
			select {
			case <-h.doneCh:
			case <-time.After(2 * time.Second):
			}
		}
	})
}

func (h *chatLeaseHandle) releaseOnce() {
	if h == nil {
		return
	}
	h.relOnce.Do(func() {
		h.stopRenewOnly()
		h.mu.Lock()
		lost := h.lost
		tokSnap := h.tok
		h.mu.Unlock()
		if lost || h.sched == nil {
			return
		}
		if c := h.sched.activeSyncCoord(); c != nil {
			rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer rCancel()
			_ = c.ReleaseLease(rCtx, &tokSnap)
		}
	})
}

// acquireRenewableChatSyncLease acquires a distributed chat session lease and starts a lightweight
// renewal ticker goroutine that keeps the lease alive across long turns and queued drain chains.
// On terminal lease loss (ErrPreconditionFailed / ErrNotFound / *LeaseHeldError), it invokes onLeaseLost.
func (s *Scheduler) acquireRenewableChatSyncLease(ctx context.Context, syncKey string, onLeaseLost func()) (*chatLeaseHandle, func(), bool) {
	coord := s.activeSyncCoord()
	if coord == nil {
		return nil, func() {}, true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ttl, renewInterval := chatSyncLeaseTimings()
	logicalName := "chat:" + syncKey
	aCtx, aCancel := context.WithTimeout(ctx, 5*time.Second)
	tok, won, err := coord.AcquireLease(aCtx, logicalName, logicalName, ttl)
	aCancel()
	if !won || err != nil {
		return nil, nil, false
	}
	if tok == nil {
		return nil, func() {}, true
	}

	baseCtx := s.bgCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	renewCtx, stopRenew := context.WithCancel(baseCtx)
	doneCh := make(chan struct{})
	h := &chatLeaseHandle{
		tok:       *tok,
		onLost:    onLeaseLost,
		stopRenew: stopRenew,
		doneCh:    doneCh,
		sched:     s,
	}

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(renewInterval)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C:
				c := s.activeSyncCoord()
				if c == nil || s.quitting.Load() {
					return
				}
				h.mu.Lock()
				tokCopy := h.tok
				h.mu.Unlock()

				tCtx, tCancel := context.WithTimeout(renewCtx, 8*time.Second)
				rErr := c.RenewLease(tCtx, &tokCopy, ttl)
				tCancel()
				if rErr != nil {
					if renewCtx.Err() != nil {
						return
					}
					if isChatLeaseLostError(rErr) {
						h.mu.Lock()
						h.lost = true
						cb := h.onLost
						h.mu.Unlock()
						if cb != nil {
							cb()
						}
						return
					}
					continue
				}
				h.mu.Lock()
				h.tok = tokCopy
				h.mu.Unlock()
			}
		}
	}()

	return h, h.releaseOnce, true
}

type chatRunState struct {
	mu           sync.Mutex
	requestID    string
	cancel       context.CancelFunc
	releaseLease func()
	leaseHandle  *chatLeaseHandle
	partial      string
	engine       string
	activity     string
	startedAt    time.Time
}

func (r *chatRunState) takeLeaseRelease() func() {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	fn := r.releaseLease
	r.releaseLease = nil
	r.mu.Unlock()
	return fn
}

func (r *chatRunState) takeLeaseHandle() *chatLeaseHandle {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	h := r.leaseHandle
	r.leaseHandle = nil
	r.mu.Unlock()
	return h
}

func (r *chatRunState) stopLeaseRenewOnly() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.releaseLease = nil
	h := r.leaseHandle
	r.leaseHandle = nil
	r.mu.Unlock()
	if h != nil {
		h.stopRenewOnly()
	}
}

func (r *chatRunState) wasLeaseLost() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	h := r.leaseHandle
	r.mu.Unlock()
	return h != nil && h.isLost()
}

func (r *chatRunState) releaseLeaseOnce() {
	if r == nil {
		return
	}
	r.mu.Lock()
	fn := r.releaseLease
	r.releaseLease = nil
	h := r.leaseHandle
	r.leaseHandle = nil
	r.mu.Unlock()
	if fn != nil {
		fn()
	} else if h != nil {
		h.releaseOnce()
	}
}

func (r *chatRunState) setPartial(text, engine, activity string, updateActivity bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if text != "" {
		r.partial = text
	}
	if engine != "" {
		r.engine = engine
	}
	if updateActivity {
		r.activity = activity
	}
	r.mu.Unlock()
}

func (r *chatRunState) snapshot() (string, string) {
	if r == nil {
		return "", ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.partial, r.engine
}

func (r *chatRunState) snapshotWithActivity() (string, string, string) {
	if r == nil {
		return "", "", ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.partial, r.engine, r.activity
}

// ListChatSessions lists all saved freeform AI chat sessions ordered by pinned + recent activity.
func (s *Scheduler) ListChatSessions(ctx context.Context) ([]domain.ChatSession, error) {
	sessions, err := s.store.ListChatSessions(ctx)
	if err != nil {
		return nil, err
	}
	for i := range sessions {
		s.resolveChatSessionRepo(ctx, &sessions[i])
		localRunning := false
		if _, ok := s.chatActive.Load(sessions[i].ID); ok {
			localRunning = true
		}
		activeHost := strings.TrimSpace(sessions[i].ActiveHostID)
		remoteRunning := !localRunning && activeHost != "" && s.isOwnedByOtherHost(activeHost)
		sessions[i].Running = localRunning || remoteRunning
		sessions[i].RemoteRunning = remoteRunning
	}
	return sessions, nil
}

// GetChatSession loads a chat session along with its message history and active running status.
func (s *Scheduler) GetChatSession(ctx context.Context, sessionID string) (*domain.ChatSessionDetail, error) {
	sess, err := s.store.GetChatSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, errors.New("会话不存在")
	}
	s.resolveChatSessionRepo(ctx, sess)
	for i := range sess.QueuedMessages {
		if len(sess.QueuedMessages[i].Attachments) > 0 {
			sess.QueuedMessages[i].Attachments = s.hydrateChatAttachmentList(ctx, sess.ID, sess.QueuedMessages[i].Attachments)
		}
	}
	msgs, err := s.store.ListChatMessages(ctx, sess.ID, 200)
	if err != nil {
		return nil, err
	}
	for i := range msgs {
		if len(msgs[i].Attachments) > 0 {
			msgs[i].Attachments = s.hydrateChatAttachmentList(ctx, sess.ID, msgs[i].Attachments)
		}
	}
	localRunning := false
	streaming := ""
	streamingEng := ""
	streamingAct := ""
	if v, ok := s.chatActive.Load(sess.ID); ok {
		localRunning = true
		if st, ok2 := v.(*chatRunState); ok2 {
			streaming, streamingEng, streamingAct = st.snapshotWithActivity()
		}
	}
	activeHostID := strings.TrimSpace(sess.ActiveHostID)
	if localRunning && activeHostID == "" {
		activeHostID = s.syncSelfHostID()
	}
	remoteRunning := !localRunning && activeHostID != "" && s.isOwnedByOtherHost(activeHostID)
	running := localRunning || remoteRunning
	sess.Running = running
	sess.RemoteRunning = remoteRunning
	return &domain.ChatSessionDetail{
		Session:           *sess,
		Messages:          msgs,
		Running:           running,
		RemoteRunning:     remoteRunning,
		ActiveHostID:      activeHostID,
		StreamingText:     streaming,
		StreamingEngine:   streamingEng,
		StreamingActivity: streamingAct,
	}, nil
}

func (s *Scheduler) resolveChatSessionRepo(ctx context.Context, sess *domain.ChatSession) {
	if s == nil || sess == nil {
		return
	}
	cid := strings.TrimSpace(sess.RepoCanonicalID)
	if cid == "" {
		return
	}
	rp := strings.TrimSpace(sess.RepoPath)
	needMap := rp == ""
	if !needMap {
		if info, err := os.Stat(rp); err != nil || !info.IsDir() {
			needMap = true
		}
	}
	if needMap {
		if mapped := s.resolveLocalRepoByCanonicalID(ctx, cid); mapped != "" {
			sess.RepoPath = mapped
		}
	}
}

func (s *Scheduler) ensureChatAttachmentLocal(ctx context.Context, sessionID string, att domain.ChatAttachment) (domain.ChatAttachment, bool) {
	if p := strings.TrimSpace(att.Path); p != "" {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return att, false
		}
	}
	sha := strings.ToLower(strings.TrimSpace(att.BlobSHA256))
	if sha == "" || s == nil || s.store == nil {
		return att, false
	}
	dir := filepath.Join(s.store.RootDir(), "chat-attachments", sanitizeChatToken(sessionID))
	safeName := sanitizeChatFilename(att.Name)
	if safeName == "" {
		safeName = "attachment.bin"
	}
	prefix := sanitizeChatToken(att.ID)
	if prefix == "" || prefix == "default" {
		if len(sha) >= 8 {
			prefix = "catt_" + sha[:8]
		} else {
			prefix = "catt"
		}
	}
	destPath := filepath.Join(dir, prefix+"_"+safeName)
	if info, err := os.Stat(destPath); err == nil && info.Mode().IsRegular() {
		if b, rErr := os.ReadFile(destPath); rErr == nil {
			sum := sha256.Sum256(b)
			if hex.EncodeToString(sum[:]) == sha {
				att.Path = destPath
				if att.Size <= 0 {
					att.Size = int64(len(b))
				}
				return att, true
			}
		}
	}
	downloadFn := s.getBlobDownloadFn()
	if downloadFn == nil {
		return att, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	plain, err := downloadFn(dCtx, sha)
	if err != nil || len(plain) == 0 {
		return att, false
	}
	sum := sha256.Sum256(plain)
	if hex.EncodeToString(sum[:]) != sha {
		return att, false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return att, false
	}
	tmpFile, err := os.CreateTemp(dir, ".chatblob-*.tmp")
	if err != nil {
		return att, false
	}
	tmpPath := tmpFile.Name()
	_, wErr := tmpFile.Write(plain)
	cErr := tmpFile.Close()
	if wErr != nil || cErr != nil {
		_ = os.Remove(tmpPath)
		return att, false
	}
	_ = os.Chmod(tmpPath, 0o600)
	if rErr := os.Rename(tmpPath, destPath); rErr != nil {
		_ = os.Remove(destPath)
		if rErr2 := os.Rename(tmpPath, destPath); rErr2 != nil {
			_ = os.Remove(tmpPath)
			return att, false
		}
	}
	att.Path = destPath
	if att.Size <= 0 {
		att.Size = int64(len(plain))
	}
	return att, true
}

func (s *Scheduler) hydrateChatAttachmentList(ctx context.Context, sessionID string, atts []domain.ChatAttachment) []domain.ChatAttachment {
	if len(atts) == 0 {
		return atts
	}
	out := make([]domain.ChatAttachment, len(atts))
	for i, a := range atts {
		hydrated, _ := s.ensureChatAttachmentLocal(ctx, sessionID, a)
		out[i] = hydrated
	}
	return out
}

type chatSessionLockEntry struct {
	mu   sync.Mutex
	refs int
}

type chatSessionLockHandle struct {
	s         *Scheduler
	sessionID string
	ent       *chatSessionLockEntry
}

func (h *chatSessionLockHandle) Lock() {
	h.ent.mu.Lock()
}

func (h *chatSessionLockHandle) Unlock() {
	h.ent.mu.Unlock()
	h.s.chatLockMu.Lock()
	h.ent.refs--
	if h.ent.refs == 0 && h.s.chatLockEntries[h.sessionID] == h.ent {
		delete(h.s.chatLockEntries, h.sessionID)
	}
	h.s.chatLockMu.Unlock()
}

func (s *Scheduler) chatSessionLock(sessionID string) *chatSessionLockHandle {
	s.chatLockMu.Lock()
	if s.chatLockEntries == nil {
		s.chatLockEntries = make(map[string]*chatSessionLockEntry)
	}
	ent, ok := s.chatLockEntries[sessionID]
	if !ok {
		ent = &chatSessionLockEntry{}
		s.chatLockEntries[sessionID] = ent
	}
	ent.refs++
	s.chatLockMu.Unlock()
	return &chatSessionLockHandle{s: s, sessionID: sessionID, ent: ent}
}

func resolveAllowedChatRepoPath(cand string, cfg domain.AppSettings) string {
	s := strings.TrimSpace(cand)
	if s == "" {
		return ""
	}
	clean := filepath.Clean(s)
	for _, r := range cfg.Repos {
		rp := strings.TrimSpace(r.Path)
		if rp != "" && strings.EqualFold(filepath.Clean(rp), clean) {
			return rp
		}
	}
	if dw := strings.TrimSpace(cfg.DefaultWorkspace); dw != "" && strings.EqualFold(filepath.Clean(dw), clean) {
		return dw
	}
	return ""
}

// CreateChatSessionOptions configures optional cross-host fields when creating a new ChatSession.
type CreateChatSessionOptions struct {
	Title               string
	RepoPath            string
	RepoCanonicalID     string
	StationID           domain.StationID
	SubAgent            string
	Model               string
	Effort              string
	TargetHostID        string
	IncludeWorkspaceCtx *bool
	SyncKey             string
}

// CreateChatSession creates a fresh non-task-driven AI conversation session.
func (s *Scheduler) CreateChatSession(ctx context.Context, title string, repoPath string, stationID domain.StationID, includeWorkspaceCtx *bool) (domain.ChatSession, error) {
	return s.CreateChatSessionWithOptions(ctx, CreateChatSessionOptions{
		Title:               title,
		RepoPath:            repoPath,
		StationID:           stationID,
		IncludeWorkspaceCtx: includeWorkspaceCtx,
	})
}

// CreateChatSessionWithOptions creates a fresh ChatSession supporting cross-host targetHostId & repoCanonicalId.
func (s *Scheduler) CreateChatSessionWithOptions(ctx context.Context, opts CreateChatSessionOptions) (domain.ChatSession, error) {
	now := time.Now().UTC()
	cfg, _ := s.store.LoadSettings(ctx)
	inc := true
	if opts.IncludeWorkspaceCtx != nil {
		inc = *opts.IncludeWorkspaceCtx
	}
	t := strings.TrimSpace(opts.Title)
	if t == "" {
		t = "新对话"
	}
	resolvedRepo := resolveAllowedChatRepoPath(opts.RepoPath, cfg)
	repoCID := strings.TrimSpace(opts.RepoCanonicalID)
	if repoCID == "" && resolvedRepo != "" {
		repoCID = s.detectRepoCanonicalID(ctx, resolvedRepo)
	}
	sess := domain.ChatSession{
		ID:                  "chat_" + uuid.NewString()[:8],
		SyncKey:             strings.TrimSpace(opts.SyncKey),
		Title:               t,
		StationID:           opts.StationID,
		SubAgent:            strings.TrimSpace(opts.SubAgent),
		Model:               strings.TrimSpace(opts.Model),
		Effort:              strings.TrimSpace(opts.Effort),
		RepoPath:            resolvedRepo,
		RepoCanonicalID:     repoCID,
		TargetHostID:        strings.TrimSpace(opts.TargetHostID),
		IncludeWorkspaceCtx: inc,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	s.resolveChatSessionRepo(ctx, &sess)
	if sess.SyncKey == "" {
		sess.SyncKey = store.ComputeChatSessionSyncKey(sess)
	}
	if err := s.store.SaveChatSession(ctx, sess); err != nil {
		return domain.ChatSession{}, err
	}
	s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "created"})
	return sess, nil
}

// ChatSessionPatch updates editable metadata & context capsules on an existing ChatSession.
type ChatSessionPatch struct {
	ID                  string            `json:"id"`
	Title               *string           `json:"title,omitempty"`
	Pinned              *bool             `json:"pinned,omitempty"`
	StationID           *domain.StationID `json:"stationId,omitempty"`
	SubAgent            *string           `json:"subAgent,omitempty"`
	Model               *string           `json:"model,omitempty"`
	Effort              *string           `json:"effort,omitempty"`
	RepoPath            *string           `json:"repoPath,omitempty"`
	RepoCanonicalID     *string           `json:"repoCanonicalId,omitempty"`
	TargetHostID        *string           `json:"targetHostId,omitempty"`
	IncludeWorkspaceCtx *bool             `json:"includeWorkspaceCtx,omitempty"`
}

func (s *Scheduler) UpdateChatSession(ctx context.Context, patch ChatSessionPatch) (domain.ChatSession, error) {
	sid := strings.TrimSpace(patch.ID)
	if sid == "" {
		return domain.ChatSession{}, errors.New("会话 ID 不能为空")
	}
	mu := s.chatSessionLock(sid)
	mu.Lock()
	defer mu.Unlock()

	sess, err := s.store.GetChatSession(ctx, sid)
	if err != nil {
		return domain.ChatSession{}, err
	}
	if sess == nil {
		return domain.ChatSession{}, errors.New("会话不存在")
	}
	if patch.Title != nil {
		if t := strings.TrimSpace(*patch.Title); t != "" {
			sess.Title = truncateRunes(t, 60)
			sess.TitleCustomized = true
		}
	}
	if patch.Pinned != nil {
		sess.Pinned = *patch.Pinned
	}
	if patch.StationID != nil {
		nextSt := domain.StationID(strings.TrimSpace(string(*patch.StationID)))
		if nextSt != sess.StationID {
			sess.NativeSessionID = ""
			sess.NativeEngine = ""
		}
		sess.StationID = nextSt
	}
	if patch.SubAgent != nil {
		nextSub := strings.TrimSpace(*patch.SubAgent)
		if nextSub != sess.SubAgent {
			sess.NativeSessionID = ""
			sess.NativeEngine = ""
		}
		sess.SubAgent = nextSub
	}
	if patch.Model != nil {
		nextModel := strings.TrimSpace(*patch.Model)
		if nextModel != sess.Model {
			sess.NativeSessionID = ""
			sess.NativeEngine = ""
		}
		sess.Model = nextModel
	}
	if patch.Effort != nil {
		sess.Effort = strings.TrimSpace(*patch.Effort)
	}
	if patch.RepoPath != nil {
		cfg, _ := s.store.LoadSettings(ctx)
		nextRepo := resolveAllowedChatRepoPath(*patch.RepoPath, cfg)
		if nextRepo != sess.RepoPath {
			sess.NativeSessionID = ""
			sess.NativeEngine = ""
		}
		sess.RepoPath = nextRepo
		if patch.RepoCanonicalID == nil {
			if sess.RepoPath != "" {
				sess.RepoCanonicalID = s.detectRepoCanonicalID(ctx, sess.RepoPath)
			} else {
				sess.RepoCanonicalID = ""
			}
		}
	}
	if patch.RepoCanonicalID != nil {
		nextCID := strings.TrimSpace(*patch.RepoCanonicalID)
		if !strings.EqualFold(nextCID, strings.TrimSpace(sess.RepoCanonicalID)) {
			sess.NativeSessionID = ""
			sess.NativeEngine = ""
		}
		sess.RepoCanonicalID = nextCID
		if patch.RepoPath == nil {
			if nextCID == "" {
				sess.RepoPath = ""
			} else {
				sess.RepoPath = s.resolveLocalRepoByCanonicalID(ctx, nextCID)
			}
		}
	}
	if patch.TargetHostID != nil {
		nextHost := strings.TrimSpace(*patch.TargetHostID)
		if !strings.EqualFold(nextHost, strings.TrimSpace(sess.TargetHostID)) {
			sess.NativeSessionID = ""
			sess.NativeEngine = ""
		}
		sess.TargetHostID = nextHost
	}
	if patch.IncludeWorkspaceCtx != nil {
		sess.IncludeWorkspaceCtx = *patch.IncludeWorkspaceCtx
	}
	sess.UpdatedAt = time.Now().UTC()
	if err := s.store.SaveChatSession(ctx, *sess); err != nil {
		return domain.ChatSession{}, err
	}
	if _, ok := s.chatActive.Load(sess.ID); ok {
		sess.Running = true
	}
	s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "updated"})
	return *sess, nil
}

// DeleteChatSession stops any active generation, removes the session & its messages, and cleans up disk attachments.
func (s *Scheduler) DeleteChatSession(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return errors.New("会话 ID 不能为空")
	}
	mu := s.chatSessionLock(sessionID)
	mu.Lock()
	defer mu.Unlock()

	if s.stopChatTurnLocked(sessionID) {
		s.emit("chat:changed", map[string]any{"sessionId": sessionID, "kind": "stopped"})
	}
	if err := s.store.DeleteChatSession(ctx, sessionID); err != nil {
		return err
	}
	attDir := filepath.Join(s.store.RootDir(), "chat-attachments", sanitizeChatToken(sessionID))
	_ = os.RemoveAll(attDir)
	s.emit("chat:changed", map[string]any{"sessionId": sessionID, "kind": "deleted"})
	return nil
}

// stopChatTurnLocked cancels an in-flight AI reply while the caller holds chatSessionLock(sessionID).
func (s *Scheduler) stopChatTurnLocked(sessionID string) bool {
	if v, ok := s.chatActive.LoadAndDelete(sessionID); ok {
		if st, ok2 := v.(*chatRunState); ok2 && st != nil && st.cancel != nil {
			st.cancel()
		}
		return true
	}
	return false
}

// StopChatTurn cancels an in-flight AI reply for sessionID immediately.
func (s *Scheduler) StopChatTurn(sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false
	}
	mu := s.chatSessionLock(sessionID)
	mu.Lock()
	stopped := s.stopChatTurnLocked(sessionID)
	mu.Unlock()
	if stopped {
		s.emit("chat:changed", map[string]any{"sessionId": sessionID, "kind": "stopped"})
	}
	return stopped
}

// SendChatMessage persists the user's message immediately and launches the AI reply asynchronously,
// broadcasting `chat:changed` events to both Desktop and Mobile so both stay live-synced.
func (s *Scheduler) SendChatMessage(ctx context.Context, req domain.SendChatMessageRequest) (map[string]any, error) {
	text := strings.TrimSpace(req.Content)
	if text == "" && len(req.Attachments) == 0 {
		return nil, errors.New("请输入对话内容或附带图片/文件")
	}
	cfg, _ := s.store.LoadSettings(ctx)

	sid := strings.TrimSpace(req.SessionID)
	reqSyncKey := strings.TrimSpace(req.SessionSyncKey)
	if sid == "" && reqSyncKey != "" {
		if resolved, rErr := s.store.ResolveChatSessionIDBySyncKey(ctx, reqSyncKey); rErr == nil && strings.TrimSpace(resolved) != "" {
			sid = strings.TrimSpace(resolved)
		}
	}
	if sid == "" {
		sid = "chat_" + uuid.NewString()[:8]
	}
	mu := s.chatSessionLock(sid)
	mu.Lock()

	var sess *domain.ChatSession
	var err error
	if strings.TrimSpace(req.SessionID) != "" || reqSyncKey != "" {
		sess, err = s.store.GetChatSession(ctx, sid)
		if err != nil {
			mu.Unlock()
			return nil, err
		}
	}
	now := time.Now().UTC()
	if sess == nil {
		inc := true
		if req.IncludeWorkspaceCtx != nil {
			inc = *req.IncludeWorkspaceCtx
		}
		resolvedRepo := resolveAllowedChatRepoPath(req.RepoPath, cfg)
		repoCID := strings.TrimSpace(req.RepoCanonicalID)
		if repoCID == "" && resolvedRepo != "" {
			repoCID = s.detectRepoCanonicalID(ctx, resolvedRepo)
		}
		created := domain.ChatSession{
			ID:                  sid,
			SyncKey:             reqSyncKey,
			Title:               deriveChatSessionTitle(text, req.Attachments),
			StationID:           req.StationID,
			SubAgent:            strings.TrimSpace(req.SubAgent),
			Model:               strings.TrimSpace(req.Model),
			Effort:              strings.TrimSpace(req.Effort),
			RepoPath:            resolvedRepo,
			RepoCanonicalID:     repoCID,
			TargetHostID:        strings.TrimSpace(req.TargetHostID),
			IncludeWorkspaceCtx: inc,
			CreatedAt:           now,
			UpdatedAt:           now,
		}
		if created.SyncKey == "" {
			created.SyncKey = store.ComputeChatSessionSyncKey(created)
		}
		sess = &created
	} else {
		if strings.TrimSpace(sess.SyncKey) == "" {
			if reqSyncKey != "" {
				sess.SyncKey = reqSyncKey
			} else {
				sess.SyncKey = store.ComputeChatSessionSyncKey(*sess)
			}
		}
		if req.StationID != "" {
			sess.StationID = req.StationID
		}
		if req.SubAgent != "" {
			sess.SubAgent = strings.TrimSpace(req.SubAgent)
		}
		if req.Model != "" {
			sess.Model = strings.TrimSpace(req.Model)
		}
		if req.Effort != "" {
			sess.Effort = strings.TrimSpace(req.Effort)
		}
		if req.RepoPath != "" {
			sess.RepoPath = resolveAllowedChatRepoPath(req.RepoPath, cfg)
			if sess.RepoPath != "" && strings.TrimSpace(req.RepoCanonicalID) == "" {
				sess.RepoCanonicalID = s.detectRepoCanonicalID(ctx, sess.RepoPath)
			}
		}
		if cid := strings.TrimSpace(req.RepoCanonicalID); cid != "" {
			if !strings.EqualFold(cid, strings.TrimSpace(sess.RepoCanonicalID)) {
				sess.RepoPath = ""
				sess.NativeSessionID = ""
				sess.NativeEngine = ""
			}
			sess.RepoCanonicalID = cid
		}
		if th := strings.TrimSpace(req.TargetHostID); th != "" {
			sess.TargetHostID = th
		}
		if req.IncludeWorkspaceCtx != nil {
			sess.IncludeWorkspaceCtx = *req.IncludeWorkspaceCtx
		}
		if sess.Title == "" || sess.Title == "新对话" {
			sess.Title = deriveChatSessionTitle(text, req.Attachments)
		}
	}
	s.resolveChatSessionRepo(ctx, sess)

	_, isCurrentlyRunning := s.chatActive.Load(sess.ID)
	wantQueue := strings.EqualFold(strings.TrimSpace(req.QueueMode), "queue")
	willQueueOnly := wantQueue && isCurrentlyRunning

	var leaseHandle *chatLeaseHandle
	var releaseLease func()
	if !willQueueOnly {
		var won bool
		leaseHandle, releaseLease, won = s.acquireRenewableChatSyncLease(ctx, sess.SyncKey, nil)
		if !won {
			mu.Unlock()
			return nil, errors.New("另一台设备正在该会话中回复，请稍候再试")
		}
	}
	abortLease := func() {
		if isCurrentlyRunning {
			if leaseHandle != nil {
				leaseHandle.stopRenewOnly()
				leaseHandle = nil
			}
			releaseLease = nil
		} else if releaseLease != nil {
			releaseLease()
			releaseLease = nil
			leaseHandle = nil
		}
	}

	savedAtts := s.saveChatAttachments(sess.ID, req.Attachments)
	cleanupSavedAtts := func() {
		for _, a := range savedAtts {
			if a.Path != "" {
				_ = os.Remove(a.Path)
			}
		}
	}
	if text == "" && len(savedAtts) == 0 {
		abortLease()
		mu.Unlock()
		return nil, errors.New("附件解析失败或超过大小限制，请重新选择")
	}

	if willQueueOnly {
		qm := domain.ChatQueuedMessage{
			ID:          "cqm_" + uuid.NewString()[:8],
			Content:     text,
			Attachments: savedAtts,
			Refs:        req.Refs,
			CreatedAt:   now,
		}
		sess.QueuedMessages = append(sess.QueuedMessages, qm)
		sess.UpdatedAt = now
		if err := s.store.SaveChatSession(ctx, *sess); err != nil {
			cleanupSavedAtts()
			mu.Unlock()
			return nil, err
		}
		sessCopy := *sess
		sessCopy.Running = isCurrentlyRunning
		mu.Unlock()
		s.emit("chat:changed", map[string]any{
			"sessionId": sess.ID,
			"kind":      "queued",
		})
		return map[string]any{
			"session":       sessCopy,
			"queued":        true,
			"queuedMessage": qm,
		}, nil
	}

	var userMsg domain.ChatMessage
	drainIdleQueue := !isCurrentlyRunning && wantQueue && len(sess.QueuedMessages) > 0
	var nextQueue []domain.ChatQueuedMessage
	if drainIdleQueue {
		newQueued := domain.ChatQueuedMessage{
			ID:          "cqm_" + uuid.NewString()[:8],
			Content:     text,
			Attachments: savedAtts,
			Refs:        req.Refs,
			CreatedAt:   now,
		}
		popped := sess.QueuedMessages[0]
		nextQueue = make([]domain.ChatQueuedMessage, 0, len(sess.QueuedMessages))
		nextQueue = append(nextQueue, sess.QueuedMessages[1:]...)
		nextQueue = append(nextQueue, newQueued)
		execAtts := s.hydrateChatAttachmentList(ctx, sess.ID, popped.Attachments)
		userMsg = domain.ChatMessage{
			ID:          "cmsg_" + uuid.NewString()[:8],
			SessionID:   sess.ID,
			Role:        "user",
			Content:     popped.Content,
			Attachments: execAtts,
			Refs:        popped.Refs,
			CreatedAt:   now,
		}
	} else {
		userMsg = domain.ChatMessage{
			ID:          "cmsg_" + uuid.NewString()[:8],
			SessionID:   sess.ID,
			Role:        "user",
			Content:     text,
			Attachments: savedAtts,
			Refs:        req.Refs,
			CreatedAt:   now,
		}
	}
	if err := s.store.SaveChatMessage(ctx, userMsg); err != nil {
		cleanupSavedAtts()
		abortLease()
		mu.Unlock()
		return nil, err
	}

	if drainIdleQueue {
		sess.QueuedMessages = nextQueue
	}
	if selfID := s.syncSelfHostID(); selfID != "" {
		sess.ActiveHostID = selfID
	}
	sess.MessageCount++
	sess.LastPreview = truncateChatPreview(userMsg.Content, userMsg.Attachments)
	sess.UpdatedAt = now
	if err := s.store.SaveChatSession(ctx, *sess); err != nil {
		cleanupSavedAtts()
		abortLease()
		mu.Unlock()
		return nil, err
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	if leaseHandle != nil {
		leaseHandle.setOnLeaseLost(runCancel)
	}
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" {
		reqID = "chatreq_" + uuid.NewString()[:8]
	}
	runState := &chatRunState{
		requestID:    reqID,
		cancel:       runCancel,
		releaseLease: releaseLease,
		leaseHandle:  leaseHandle,
		startedAt:    time.Now(),
	}
	// Atomic Swap guarantees a concurrent send cancels the previous turn cleanly with zero double-run race.
	if prev, loaded := s.chatActive.Swap(sess.ID, runState); loaded {
		if st, ok2 := prev.(*chatRunState); ok2 && st != nil {
			// Stop previous turn's lease renewal without releasing the distributed lease now owned by runState.
			st.stopLeaseRenewOnly()
			if st.cancel != nil {
				st.cancel()
			}
		}
	}
	sessCopy := *sess
	sessCopy.Running = true
	mu.Unlock()

	// Emit slim signal (desktop & mobile fetch fresh state; avoids 256KB WS frame overflow on large payloads).
	s.emit("chat:changed", map[string]any{
		"sessionId": sess.ID,
		"kind":      "user_message",
	})

	go s.executeChatTurn(runCtx, runState, sessCopy, userMsg)

	return map[string]any{
		"session":     sessCopy,
		"userMessage": userMsg,
		"requestId":   reqID,
	}, nil
}

// UpdateChatQueuedMessage edits the text of a queued chat message in place.
func (s *Scheduler) UpdateChatQueuedMessage(ctx context.Context, sessionID, queuedID, newContent string) (domain.ChatSession, error) {
	sid := strings.TrimSpace(sessionID)
	qid := strings.TrimSpace(queuedID)
	text := strings.TrimSpace(newContent)
	if sid == "" || qid == "" {
		return domain.ChatSession{}, errors.New("会话 ID 和排队消息 ID 不能为空")
	}
	if text == "" {
		return domain.ChatSession{}, errors.New("排队内容不能为空")
	}
	mu := s.chatSessionLock(sid)
	mu.Lock()
	defer mu.Unlock()

	sess, err := s.store.GetChatSession(ctx, sid)
	if err != nil || sess == nil {
		return domain.ChatSession{}, errors.New("会话不存在")
	}
	found := false
	for i := range sess.QueuedMessages {
		if sess.QueuedMessages[i].ID == qid {
			sess.QueuedMessages[i].Content = text
			found = true
			break
		}
	}
	if !found {
		return domain.ChatSession{}, errors.New("未找到该排队消息")
	}
	sess.UpdatedAt = time.Now().UTC()
	if err := s.store.SaveChatSession(ctx, *sess); err != nil {
		return domain.ChatSession{}, err
	}
	if _, ok := s.chatActive.Load(sess.ID); ok {
		sess.Running = true
	}
	s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "queue_updated"})
	return *sess, nil
}

// RemoveChatQueuedMessage deletes one queued message from a chat session.
func (s *Scheduler) RemoveChatQueuedMessage(ctx context.Context, sessionID, queuedID string) (domain.ChatSession, error) {
	sid := strings.TrimSpace(sessionID)
	qid := strings.TrimSpace(queuedID)
	if sid == "" || qid == "" {
		return domain.ChatSession{}, errors.New("会话 ID 和排队消息 ID 不能为空")
	}
	mu := s.chatSessionLock(sid)
	mu.Lock()
	defer mu.Unlock()

	sess, err := s.store.GetChatSession(ctx, sid)
	if err != nil || sess == nil {
		return domain.ChatSession{}, errors.New("会话不存在")
	}
	next := make([]domain.ChatQueuedMessage, 0, len(sess.QueuedMessages))
	var removedAtts []domain.ChatAttachment
	for _, m := range sess.QueuedMessages {
		if m.ID == qid {
			removedAtts = m.Attachments
			continue
		}
		next = append(next, m)
	}
	sess.QueuedMessages = next
	sess.UpdatedAt = time.Now().UTC()
	if err := s.store.SaveChatSession(ctx, *sess); err != nil {
		return domain.ChatSession{}, err
	}
	for _, a := range removedAtts {
		if a.Path != "" {
			_ = os.Remove(a.Path)
		}
	}
	if _, ok := s.chatActive.Load(sess.ID); ok {
		sess.Running = true
	}
	s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "queue_updated"})
	return *sess, nil
}

// ReorderChatQueuedMessages reorders pending queued messages according to orderedIDs.
func (s *Scheduler) ReorderChatQueuedMessages(ctx context.Context, sessionID string, orderedIDs []string) (domain.ChatSession, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return domain.ChatSession{}, errors.New("会话 ID 不能为空")
	}
	mu := s.chatSessionLock(sid)
	mu.Lock()
	defer mu.Unlock()

	sess, err := s.store.GetChatSession(ctx, sid)
	if err != nil || sess == nil {
		return domain.ChatSession{}, errors.New("会话不存在")
	}
	if len(sess.QueuedMessages) < 2 {
		if _, ok := s.chatActive.Load(sess.ID); ok {
			sess.Running = true
		}
		return *sess, nil
	}
	byID := make(map[string]domain.ChatQueuedMessage, len(sess.QueuedMessages))
	for _, m := range sess.QueuedMessages {
		byID[m.ID] = m
	}
	seen := map[string]bool{}
	reordered := make([]domain.ChatQueuedMessage, 0, len(sess.QueuedMessages))
	for _, id := range orderedIDs {
		if m, ok := byID[id]; ok && !seen[id] {
			seen[id] = true
			reordered = append(reordered, m)
		}
	}
	for _, m := range sess.QueuedMessages {
		if !seen[m.ID] {
			reordered = append(reordered, m)
		}
	}
	sess.QueuedMessages = reordered
	sess.UpdatedAt = time.Now().UTC()
	if err := s.store.SaveChatSession(ctx, *sess); err != nil {
		return domain.ChatSession{}, err
	}
	if _, ok := s.chatActive.Load(sess.ID); ok {
		sess.Running = true
	}
	s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "queue_updated"})
	return *sess, nil
}

// ClearChatQueuedMessages clears all queued messages on a chat session.
func (s *Scheduler) ClearChatQueuedMessages(ctx context.Context, sessionID string) (domain.ChatSession, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return domain.ChatSession{}, errors.New("会话 ID 不能为空")
	}
	mu := s.chatSessionLock(sid)
	mu.Lock()
	defer mu.Unlock()

	sess, err := s.store.GetChatSession(ctx, sid)
	if err != nil || sess == nil {
		return domain.ChatSession{}, errors.New("会话不存在")
	}
	old := sess.QueuedMessages
	sess.QueuedMessages = nil
	sess.UpdatedAt = time.Now().UTC()
	if err := s.store.SaveChatSession(ctx, *sess); err != nil {
		return domain.ChatSession{}, err
	}
	for _, m := range old {
		for _, a := range m.Attachments {
			if a.Path != "" {
				_ = os.Remove(a.Path)
			}
		}
	}
	if _, ok := s.chatActive.Load(sess.ID); ok {
		sess.Running = true
	}
	s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "queue_updated"})
	return *sess, nil
}

// SendChatQueuedMessageNow pops a specific queued message (cancelling any active turn) and dispatches it immediately.
func (s *Scheduler) SendChatQueuedMessageNow(ctx context.Context, sessionID, queuedID string) (map[string]any, error) {
	sid := strings.TrimSpace(sessionID)
	qid := strings.TrimSpace(queuedID)
	if sid == "" || qid == "" {
		return nil, errors.New("会话 ID 和排队消息 ID 不能为空")
	}
	mu := s.chatSessionLock(sid)
	mu.Lock()

	sess, err := s.store.GetChatSession(ctx, sid)
	if err != nil || sess == nil {
		mu.Unlock()
		return nil, errors.New("会话不存在")
	}
	var picked *domain.ChatQueuedMessage
	next := make([]domain.ChatQueuedMessage, 0, len(sess.QueuedMessages))
	for i := range sess.QueuedMessages {
		if sess.QueuedMessages[i].ID == qid {
			cp := sess.QueuedMessages[i]
			picked = &cp
			continue
		}
		next = append(next, sess.QueuedMessages[i])
	}
	if picked == nil {
		mu.Unlock()
		return nil, errors.New("未找到该排队消息")
	}
	if strings.TrimSpace(sess.SyncKey) == "" {
		sess.SyncKey = store.ComputeChatSessionSyncKey(*sess)
	}
	s.resolveChatSessionRepo(ctx, sess)
	_, wasRunning := s.chatActive.Load(sess.ID)
	leaseHandle, releaseLease, won := s.acquireRenewableChatSyncLease(ctx, sess.SyncKey, nil)
	if !won {
		mu.Unlock()
		return nil, errors.New("另一台设备正在该会话中回复，请稍候再试")
	}
	abortLease := func() {
		if wasRunning {
			if leaseHandle != nil {
				leaseHandle.stopRenewOnly()
				leaseHandle = nil
			}
			releaseLease = nil
		} else if releaseLease != nil {
			releaseLease()
			releaseLease = nil
			leaseHandle = nil
		}
	}

	now := time.Now().UTC()
	hydratedAtts := s.hydrateChatAttachmentList(ctx, sess.ID, picked.Attachments)
	userMsg := domain.ChatMessage{
		ID:          "cmsg_" + uuid.NewString()[:8],
		SessionID:   sess.ID,
		Role:        "user",
		Content:     picked.Content,
		Attachments: hydratedAtts,
		Refs:        picked.Refs,
		CreatedAt:   now,
	}
	if err := s.store.SaveChatMessage(ctx, userMsg); err != nil {
		abortLease()
		mu.Unlock()
		return nil, err
	}
	if selfID := s.syncSelfHostID(); selfID != "" {
		sess.ActiveHostID = selfID
	}
	sess.QueuedMessages = next
	sess.MessageCount++
	sess.LastPreview = truncateChatPreview(userMsg.Content, userMsg.Attachments)
	sess.UpdatedAt = now
	if err := s.store.SaveChatSession(ctx, *sess); err != nil {
		abortLease()
		mu.Unlock()
		return nil, err
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	if leaseHandle != nil {
		leaseHandle.setOnLeaseLost(runCancel)
	}
	reqID := "chatreq_" + uuid.NewString()[:8]
	runState := &chatRunState{
		requestID:    reqID,
		cancel:       runCancel,
		releaseLease: releaseLease,
		leaseHandle:  leaseHandle,
		startedAt:    time.Now(),
	}
	if prev, loaded := s.chatActive.Swap(sess.ID, runState); loaded {
		if st, ok2 := prev.(*chatRunState); ok2 && st != nil {
			st.stopLeaseRenewOnly()
			if st.cancel != nil {
				st.cancel()
			}
		}
	}
	sessCopy := *sess
	sessCopy.Running = true
	mu.Unlock()

	s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "queue_dispatched"})
	go s.executeChatTurn(runCtx, runState, sessCopy, userMsg)
	return map[string]any{
		"session":     sessCopy,
		"userMessage": userMsg,
		"requestId":   reqID,
	}, nil
}

// RegenerateChatMessage removes the target assistant message (and any subsequent turns) and re-runs the preceding user turn.
func (s *Scheduler) RegenerateChatMessage(ctx context.Context, sessionID, messageID string) (map[string]any, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, errors.New("会话 ID 不能为空")
	}
	mu := s.chatSessionLock(sid)
	mu.Lock()

	sess, err := s.store.GetChatSession(ctx, sid)
	if err != nil || sess == nil {
		mu.Unlock()
		return nil, errors.New("会话不存在")
	}
	msgs, err := s.store.ListChatMessages(ctx, sid, 200)
	if err != nil || len(msgs) == 0 {
		mu.Unlock()
		return nil, errors.New("当前会话没有可重新生成的消息")
	}

	targetIdx := -1
	if mid := strings.TrimSpace(messageID); mid != "" {
		for i := range msgs {
			if msgs[i].ID == mid {
				targetIdx = i
				break
			}
		}
	} else {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "assistant" {
				targetIdx = i
				break
			}
		}
	}
	if targetIdx < 0 {
		mu.Unlock()
		return nil, errors.New("未找到要重新生成的回复")
	}

	userIdx := -1
	for i := targetIdx - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			userIdx = i
			break
		}
	}
	if userIdx < 0 {
		mu.Unlock()
		return nil, errors.New("未找到对应的提问消息")
	}
	if strings.TrimSpace(sess.SyncKey) == "" {
		sess.SyncKey = store.ComputeChatSessionSyncKey(*sess)
	}
	s.resolveChatSessionRepo(ctx, sess)
	_, wasRunning := s.chatActive.Load(sess.ID)
	leaseHandle, releaseLease, won := s.acquireRenewableChatSyncLease(ctx, sess.SyncKey, nil)
	if !won {
		mu.Unlock()
		return nil, errors.New("另一台设备正在该会话中回复，请稍候再试")
	}
	abortLease := func() {
		if wasRunning {
			if leaseHandle != nil {
				leaseHandle.stopRenewOnly()
				leaseHandle = nil
			}
			releaseLease = nil
		} else if releaseLease != nil {
			releaseLease()
			releaseLease = nil
			leaseHandle = nil
		}
	}

	var delIDs []string
	var delAttPaths []string
	for i := userIdx + 1; i < len(msgs); i++ {
		delIDs = append(delIDs, msgs[i].ID)
		for _, a := range msgs[i].Attachments {
			if a.Path != "" {
				delAttPaths = append(delAttPaths, a.Path)
			}
		}
	}
	if err := s.store.DeleteChatMessagesByIDs(ctx, sid, delIDs); err != nil {
		abortLease()
		mu.Unlock()
		return nil, err
	}
	for _, p := range delAttPaths {
		_ = os.Remove(p)
	}

	userMsg := msgs[userIdx]
	if len(userMsg.Attachments) > 0 {
		userMsg.Attachments = s.hydrateChatAttachmentList(ctx, sess.ID, userMsg.Attachments)
	}
	if selfID := s.syncSelfHostID(); selfID != "" {
		sess.ActiveHostID = selfID
	}
	nextCount := sess.MessageCount - len(delIDs)
	if nextCount < userIdx+1 {
		nextCount = userIdx + 1
	}
	sess.MessageCount = nextCount
	sess.NativeSessionID = ""
	sess.NativeEngine = ""
	sess.LastPreview = truncateChatPreview(userMsg.Content, userMsg.Attachments)
	sess.UpdatedAt = time.Now().UTC()
	if err := s.store.SaveChatSession(ctx, *sess); err != nil {
		abortLease()
		mu.Unlock()
		return nil, err
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	if leaseHandle != nil {
		leaseHandle.setOnLeaseLost(runCancel)
	}
	reqID := "chatreq_" + uuid.NewString()[:8]
	runState := &chatRunState{
		requestID:    reqID,
		cancel:       runCancel,
		releaseLease: releaseLease,
		leaseHandle:  leaseHandle,
		startedAt:    time.Now(),
	}
	if prev, loaded := s.chatActive.Swap(sess.ID, runState); loaded {
		if st, ok2 := prev.(*chatRunState); ok2 && st != nil {
			st.stopLeaseRenewOnly()
			if st.cancel != nil {
				st.cancel()
			}
		}
	}
	sessCopy := *sess
	sessCopy.Running = true
	mu.Unlock()

	s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "regenerate"})
	go s.executeChatTurn(runCtx, runState, sessCopy, userMsg)

	return map[string]any{
		"session":     sessCopy,
		"userMessage": userMsg,
		"requestId":   reqID,
	}, nil
}

// EditAndResendChatMessage updates a user message, truncates all subsequent turns, and launches a fresh AI reply.
func (s *Scheduler) EditAndResendChatMessage(ctx context.Context, sessionID, messageID, newContent string) (map[string]any, error) {
	sid := strings.TrimSpace(sessionID)
	mid := strings.TrimSpace(messageID)
	text := strings.TrimSpace(newContent)
	if sid == "" || mid == "" {
		return nil, errors.New("会话 ID 和消息 ID 不能为空")
	}
	if text == "" {
		return nil, errors.New("修改后的内容不能为空")
	}

	mu := s.chatSessionLock(sid)
	mu.Lock()

	sess, err := s.store.GetChatSession(ctx, sid)
	if err != nil || sess == nil {
		mu.Unlock()
		return nil, errors.New("会话不存在")
	}
	msgs, err := s.store.ListChatMessages(ctx, sid, 200)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	targetIdx := -1
	for i := range msgs {
		if msgs[i].ID == mid && msgs[i].Role == "user" {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		mu.Unlock()
		return nil, errors.New("未找到要编辑的提问消息")
	}
	if strings.TrimSpace(sess.SyncKey) == "" {
		sess.SyncKey = store.ComputeChatSessionSyncKey(*sess)
	}
	s.resolveChatSessionRepo(ctx, sess)
	_, wasRunning := s.chatActive.Load(sess.ID)
	leaseHandle, releaseLease, won := s.acquireRenewableChatSyncLease(ctx, sess.SyncKey, nil)
	if !won {
		mu.Unlock()
		return nil, errors.New("另一台设备正在该会话中回复，请稍候再试")
	}
	abortLease := func() {
		if wasRunning {
			if leaseHandle != nil {
				leaseHandle.stopRenewOnly()
				leaseHandle = nil
			}
			releaseLease = nil
		} else if releaseLease != nil {
			releaseLease()
			releaseLease = nil
			leaseHandle = nil
		}
	}

	var delIDs []string
	var delAttPaths []string
	for i := targetIdx + 1; i < len(msgs); i++ {
		delIDs = append(delIDs, msgs[i].ID)
		for _, a := range msgs[i].Attachments {
			if a.Path != "" {
				delAttPaths = append(delAttPaths, a.Path)
			}
		}
	}
	if len(delIDs) > 0 {
		if err := s.store.DeleteChatMessagesByIDs(ctx, sid, delIDs); err != nil {
			abortLease()
			mu.Unlock()
			return nil, err
		}
		for _, p := range delAttPaths {
			_ = os.Remove(p)
		}
	}

	userMsg := msgs[targetIdx]
	if len(userMsg.Attachments) > 0 {
		userMsg.Attachments = s.hydrateChatAttachmentList(ctx, sess.ID, userMsg.Attachments)
	}
	userMsg.Content = text
	if err := s.store.SaveChatMessage(ctx, userMsg); err != nil {
		abortLease()
		mu.Unlock()
		return nil, err
	}
	if selfID := s.syncSelfHostID(); selfID != "" {
		sess.ActiveHostID = selfID
	}
	nextCount := sess.MessageCount - len(delIDs)
	if nextCount < targetIdx+1 {
		nextCount = targetIdx + 1
	}
	sess.MessageCount = nextCount
	sess.NativeSessionID = ""
	sess.NativeEngine = ""
	sess.LastPreview = truncateChatPreview(userMsg.Content, userMsg.Attachments)
	sess.UpdatedAt = time.Now().UTC()
	if err := s.store.SaveChatSession(ctx, *sess); err != nil {
		abortLease()
		mu.Unlock()
		return nil, err
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	if leaseHandle != nil {
		leaseHandle.setOnLeaseLost(runCancel)
	}
	reqID := "chatreq_" + uuid.NewString()[:8]
	runState := &chatRunState{
		requestID:    reqID,
		cancel:       runCancel,
		releaseLease: releaseLease,
		leaseHandle:  leaseHandle,
		startedAt:    time.Now(),
	}
	if prev, loaded := s.chatActive.Swap(sess.ID, runState); loaded {
		if st, ok2 := prev.(*chatRunState); ok2 && st != nil {
			st.stopLeaseRenewOnly()
			if st.cancel != nil {
				st.cancel()
			}
		}
	}
	sessCopy := *sess
	sessCopy.Running = true
	mu.Unlock()

	s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "edited"})
	go s.executeChatTurn(runCtx, runState, sessCopy, userMsg)

	return map[string]any{
		"session":     sessCopy,
		"userMessage": userMsg,
		"requestId":   reqID,
	}, nil
}

func (s *Scheduler) executeChatTurn(ctx context.Context, runState *chatRunState, sess domain.ChatSession, userMsg domain.ChatMessage) {
	defer func() {
		mu := s.chatSessionLock(sess.ID)
		mu.Lock()
		defer mu.Unlock()
		s.chatActive.CompareAndDelete(sess.ID, runState)
		if runState.cancel != nil {
			runState.cancel()
		}
		if _, hasNewer := s.chatActive.Load(sess.ID); !hasNewer {
			runState.releaseLeaseOnce()
		} else {
			runState.stopLeaseRenewOnly()
		}
	}()

	s.resolveChatSessionRepo(ctx, &sess)
	startedAt := runState.startedAt
	if startedAt.IsZero() {
		startedAt = time.Now()
	}

	cfg, _ := s.store.LoadSettings(ctx)
	stations := s.intelSnapshotStations()
	history, _ := s.store.ListChatMessages(ctx, sess.ID, 60)

	preferred := strings.TrimSpace(string(sess.StationID))
	strictEngine := preferred != "" && !strings.EqualFold(preferred, "auto")
	hasSlash := hasChatSlashSkill(userMsg.Content)
	if preferred == "" {
		preferred = pickAutoChatEngine(cfg, stations, sess.RepoPath != "" || hasSlash, len(userMsg.Attachments) > 0)
	}

	resumeID := strings.TrimSpace(sess.NativeSessionID)
	resumeEngine := strings.TrimSpace(sess.NativeEngine)
	canNativeResume := resumeID != "" && resumeEngine != "" && strings.EqualFold(resumeEngine, preferred)

	sysPrompt := buildChatSystemPrompt(sess)
	fullUserPrompt, imagePaths, extraDirs := s.buildChatTurnPromptMode(ctx, sess, history, userMsg, false)
	activeUserPrompt := fullUserPrompt
	if canNativeResume {
		activeUserPrompt, imagePaths, extraDirs = s.buildChatTurnPromptMode(ctx, sess, history, userMsg, true)
	}

	workDir := strings.TrimSpace(sess.RepoPath)
	if workDir == "" && len(extraDirs) > 0 {
		workDir = extraDirs[0]
	}
	if workDir == "" {
		if defWs := strings.TrimSpace(cfg.DefaultWorkspace); defWs != "" && defWs != "__noncode__" {
			if fi, err := os.Stat(defWs); err == nil && fi.IsDir() {
				workDir = defWs
			}
		}
	}

	var emitMu sync.Mutex
	var lastStreamEmit time.Time
	var emittedFirstText bool
	emitStream := func(partial, engine, activity string, updateActivity, force bool) {
		if ctx.Err() != nil {
			return
		}
		runState.setPartial(partial, engine, activity, updateActivity)
		curPartial, curEng, curAct := runState.snapshotWithActivity()
		emitMu.Lock()
		now := time.Now()
		isFirstText := partial != "" && !emittedFirstText
		if !force && !isFirstText && now.Sub(lastStreamEmit) < 60*time.Millisecond {
			emitMu.Unlock()
			return
		}
		if partial != "" {
			emittedFirstText = true
		}
		lastStreamEmit = now
		emitMu.Unlock()
		wireText := truncateUTF8Bytes(curPartial, 256*1024)
		s.emit("chat:stream", map[string]any{
			"sessionId": sess.ID,
			"text":      wireText,
			"engine":    curEng,
			"activity":  curAct,
		})
	}

	var capturedMu sync.Mutex
	capturedNativeID := ""
	capturedNativeEng := ""
	makeOpts := func(promptText, rID, rEng string) sources.HelperAIOptions {
		sp := sysPrompt
		if rID != "" {
			sp = ""
		}
		return sources.HelperAIOptions{
			PreferredEngine:       preferred,
			SubAgent:              sess.SubAgent,
			StrictEngine:          strictEngine,
			ExecMode:              agents.HeadlessModePersistent,
			Model:                 sess.Model,
			Effort:                sess.Effort,
			SystemPrompt:          sp,
			UserPrompt:            promptText,
			Temperature:           0.35,
			NoTimeout:             true,
			BackgroundBudget:      false,
			WorkDir:               workDir,
			AllowReadOnlyTools:    true,
			AllowFullCapabilities: true,
			EnableSlashCommands:   true,
			ResumeSessionID:       rID,
			ResumeEngine:          rEng,
			AddDirs:               extraDirs,
			ImagePaths:            imagePaths,
			OnStatus: func(eng string) {
				emitStream("", eng, "", true, true)
			},
			OnActivity: func(act, eng string) {
				emitStream("", eng, act, true, true)
			},
			OnChunk: func(partial, eng string) {
				emitStream(partial, eng, "", true, false)
			},
			OnSessionID: func(nid, engKey string) {
				capturedMu.Lock()
				if strings.TrimSpace(nid) != "" {
					capturedNativeID = strings.TrimSpace(nid)
					capturedNativeEng = strings.TrimSpace(engKey)
				}
				capturedMu.Unlock()
			},
		}
	}

	var reply, engine string
	var aiErr error
	if canNativeResume {
		reply, engine, aiErr = sources.RunUnifiedHelperAI(ctx, cfg, stations, makeOpts(activeUserPrompt, resumeID, resumeEngine))
		if aiErr != nil && ctx.Err() == nil {
			capturedMu.Lock()
			capturedNativeID = ""
			capturedNativeEng = ""
			capturedMu.Unlock()
			reply, engine, aiErr = sources.RunUnifiedHelperAI(ctx, cfg, stations, makeOpts(fullUserPrompt, "", ""))
		}
	} else {
		reply, engine, aiErr = sources.RunUnifiedHelperAI(ctx, cfg, stations, makeOpts(fullUserPrompt, "", ""))
	}
	elapsedMs := time.Since(startedAt).Milliseconds()

	if ctx.Err() != nil {
		// If user clicked Stop after partial tokens already streamed, preserve the partial reply cleanly.
		// If canceled due to distributed lease loss, skip saving partial content so two hosts never interleave replies.
		leaseLost := runState.wasLeaseLost()
		partial, partialEng := runState.snapshot()
		partial = strings.TrimSpace(partial)
		selfHostID := s.syncSelfHostID()
		persistCtx, persistCancel := context.WithTimeout(context.Background(), 5*time.Second)
		mu := s.chatSessionLock(sess.ID)
		mu.Lock()
		if cur, ok := s.chatActive.Load(sess.ID); !ok || cur == runState {
			if freshSess, err := s.store.GetChatSession(persistCtx, sess.ID); err == nil && freshSess != nil {
				dirtySess := false
				if selfHostID != "" && strings.EqualFold(strings.TrimSpace(freshSess.ActiveHostID), selfHostID) {
					freshSess.ActiveHostID = ""
					dirtySess = true
				}
				if partial != "" && !leaseLost {
					now := time.Now().UTC()
					stoppedMsg := domain.ChatMessage{
						ID:         "cmsg_" + uuid.NewString()[:8],
						SessionID:  sess.ID,
						Role:       "assistant",
						Content:    partial,
						Engine:     partialEng,
						DurationMs: elapsedMs,
						Stopped:    true,
						CreatedAt:  now,
					}
					if err := s.store.SaveChatMessage(persistCtx, stoppedMsg); err == nil {
						freshSess.MessageCount++
						freshSess.LastPreview = truncateChatPreview(partial, nil)
						freshSess.UpdatedAt = now
						dirtySess = true
					}
				}
				if dirtySess {
					_, _ = s.store.UpdateChatSessionIfExists(persistCtx, *freshSess)
				}
			}
		}
		s.chatActive.CompareAndDelete(sess.ID, runState)
		mu.Unlock()
		persistCancel()
		if liveSess, _ := s.store.GetChatSession(context.Background(), sess.ID); liveSess != nil {
			s.emit("chat:changed", map[string]any{"sessionId": sess.ID, "kind": "stopped"})
		}
		return
	}

	persistCtx, persistCancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer persistCancel()

	mu := s.chatSessionLock(sess.ID)
	mu.Lock()
	// Re-check cancellation & active turn ownership inside per-session lock to prevent ghost resurrection or stop races.
	if ctx.Err() != nil {
		mu.Unlock()
		return
	}
	if cur, ok := s.chatActive.Load(sess.ID); ok && cur != runState {
		mu.Unlock()
		return
	}
	freshSess, err := s.store.GetChatSession(persistCtx, sess.ID)
	if err != nil || freshSess == nil {
		mu.Unlock()
		return
	}

	now := time.Now().UTC()
	var assistantMsg domain.ChatMessage
	if aiErr != nil || strings.TrimSpace(reply) == "" {
		errTxt := "未能获取 AI 回复"
		if aiErr != nil {
			errTxt = aiErr.Error()
		}
		assistantMsg = domain.ChatMessage{
			ID:         "cmsg_" + uuid.NewString()[:8],
			SessionID:  sess.ID,
			Role:       "assistant",
			Content:    "",
			Engine:     engine,
			DurationMs: elapsedMs,
			Error:      errTxt,
			CreatedAt:  now,
		}
	} else {
		assistantMsg = domain.ChatMessage{
			ID:         "cmsg_" + uuid.NewString()[:8],
			SessionID:  sess.ID,
			Role:       "assistant",
			Content:    strings.TrimSpace(reply),
			Engine:     engine,
			DurationMs: elapsedMs,
			CreatedAt:  now,
		}
	}

	if err := s.store.SaveChatMessage(persistCtx, assistantMsg); err != nil {
		s.chatActive.CompareAndDelete(sess.ID, runState)
		mu.Unlock()
		return
	}
	freshSess.MessageCount++
	shouldAutoTitle := false
	initialTitleSnapshot := ""
	if assistantMsg.Content != "" {
		freshSess.LastPreview = truncateChatPreview(assistantMsg.Content, nil)
		capturedMu.Lock()
		nid, neng := capturedNativeID, capturedNativeEng
		capturedMu.Unlock()
		if nid != "" && neng != "" {
			freshSess.NativeSessionID = nid
			freshSess.NativeEngine = neng
		}
		if !freshSess.TitleCustomized && freshSess.MessageCount <= 2 {
			uLen := len([]rune(strings.TrimSpace(userMsg.Content)))
			if uLen > 14 || uLen == 0 || freshSess.Title == "新对话" || strings.HasPrefix(freshSess.Title, "图片/文件：") || strings.HasSuffix(freshSess.Title, "…") || strings.HasSuffix(freshSess.Title, "...") {
				shouldAutoTitle = true
				initialTitleSnapshot = freshSess.Title
			}
		}
	}
	freshSess.UpdatedAt = now

	// Auto-drain the next queued message sequentially when this turn finishes cleanly!
	var nextRunCtx context.Context
	var nextRunState *chatRunState
	var nextSessCopy domain.ChatSession
	var nextUserMsg domain.ChatMessage
	selfHostID := s.syncSelfHostID()
	if len(freshSess.QueuedMessages) > 0 {
		qm := freshSess.QueuedMessages[0]
		freshSess.QueuedMessages = freshSess.QueuedMessages[1:]
		nextNow := time.Now().UTC()
		if !nextNow.After(now) {
			nextNow = now.Add(time.Millisecond)
		}
		nextUserMsg = domain.ChatMessage{
			ID:          "cmsg_" + uuid.NewString()[:8],
			SessionID:   sess.ID,
			Role:        "user",
			Content:     qm.Content,
			Attachments: s.hydrateChatAttachmentList(persistCtx, sess.ID, qm.Attachments),
			Refs:        qm.Refs,
			CreatedAt:   nextNow,
		}
		if err := s.store.SaveChatMessage(persistCtx, nextUserMsg); err == nil {
			freshSess.MessageCount++
			freshSess.LastPreview = truncateChatPreview(nextUserMsg.Content, nextUserMsg.Attachments)
			freshSess.UpdatedAt = nextNow
			if selfHostID != "" {
				freshSess.ActiveHostID = selfHostID
			}
			var nextCancel context.CancelFunc
			nextRunCtx, nextCancel = context.WithCancel(context.Background())
			leaseH := runState.takeLeaseHandle()
			if leaseH != nil {
				leaseH.setOnLeaseLost(nextCancel)
			}
			nextRunState = &chatRunState{
				requestID:    "chatreq_" + uuid.NewString()[:8],
				cancel:       nextCancel,
				releaseLease: runState.takeLeaseRelease(),
				leaseHandle:  leaseH,
				startedAt:    time.Now(),
			}
			s.chatActive.Store(sess.ID, nextRunState)
			nextSessCopy = *freshSess
			nextSessCopy.Running = true
		} else {
			// Restore queued message on save failure
			freshSess.QueuedMessages = append([]domain.ChatQueuedMessage{qm}, freshSess.QueuedMessages...)
			if selfHostID != "" && strings.EqualFold(strings.TrimSpace(freshSess.ActiveHostID), selfHostID) {
				freshSess.ActiveHostID = ""
			}
			s.chatActive.CompareAndDelete(sess.ID, runState)
		}
	} else {
		if selfHostID != "" && strings.EqualFold(strings.TrimSpace(freshSess.ActiveHostID), selfHostID) {
			freshSess.ActiveHostID = ""
		}
		s.chatActive.CompareAndDelete(sess.ID, runState)
	}

	updated, updErr := s.store.UpdateChatSessionIfExists(persistCtx, *freshSess)
	if (updErr != nil || !updated) && nextRunState != nil {
		s.chatActive.CompareAndDelete(sess.ID, nextRunState)
		nextRunState.cancel()
		nextRunState.releaseLeaseOnce()
		nextRunState = nil
	}
	mu.Unlock()

	if updErr != nil || !updated {
		return
	}
	s.emit("chat:changed", map[string]any{
		"sessionId": sess.ID,
		"kind":      "assistant_message",
	})
	if shouldAutoTitle {
		go s.generateChatSessionTitleAsync(sess.ID, initialTitleSnapshot, userMsg.Content, assistantMsg.Content)
	}
	if nextRunState != nil {
		go s.executeChatTurn(nextRunCtx, nextRunState, nextSessCopy, nextUserMsg)
	}
}

func cleanGeneratedChatTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	for _, prefix := range []string{"标题：", "标题:", "会话标题：", "会话标题:", "Title:", "Title："} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimSpace(strings.TrimPrefix(s, prefix))
		}
	}
	s = strings.TrimRight(s, "。！？!?.,;；: ")
	s = strings.Trim(s, "\"'“”‘’《》【】「」『』`#* ")
	s = strings.TrimRight(s, "。！？!?.,;；: ")
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) < 2 {
		return ""
	}
	if len(runes) > 28 {
		s = string(runes[:28])
	}
	return strings.TrimSpace(s)
}

func (s *Scheduler) generateChatSessionTitleAsync(sessionID, expectedTitle, userText, assistantText string) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	stations := s.intelSnapshotStations()
	sysPrompt := "你是标题提炼助手。请根据用户提问与助手回复，提炼一个简洁、准确、自然的中文会话标题（6～16字）。只输出标题本身，不要加引号、书名号、序号、标点或任何解释。"
	var ub strings.Builder
	if u := strings.TrimSpace(userText); u != "" {
		ub.WriteString("用户提问：\n")
		ub.WriteString(truncateRunes(u, 600))
		ub.WriteString("\n\n")
	}
	if a := strings.TrimSpace(assistantText); a != "" {
		ub.WriteString("助手回复摘要：\n")
		ub.WriteString(truncateRunes(a, 800))
	}
	if strings.TrimSpace(ub.String()) == "" {
		return
	}
	rawTitle, _, err := sources.RunUnifiedHelperAI(ctx, cfg, stations, sources.HelperAIOptions{
		ExecMode:           agents.HeadlessModeEphemeral,
		SystemPrompt:       sysPrompt,
		UserPrompt:         ub.String(),
		Temperature:        0.2,
		Timeout:            22 * time.Second,
		MaxCandidates:      2,
		BackgroundBudget:   false,
		AllowReadOnlyTools: false,
		Effort:             "low",
	})
	if err != nil {
		return
	}
	title := cleanGeneratedChatTitle(rawTitle)
	if title == "" {
		return
	}

	mu := s.chatSessionLock(sessionID)
	mu.Lock()
	defer mu.Unlock()
	sess, err := s.store.GetChatSession(ctx, sessionID)
	if err != nil || sess == nil || sess.TitleCustomized {
		return
	}
	if expectedTitle != "" && sess.Title != expectedTitle && sess.Title != "新对话" {
		return
	}
	sess.Title = title
	if _, err := s.store.UpdateChatSessionIfExists(ctx, *sess); err != nil {
		return
	}
	s.emit("chat:changed", map[string]any{
		"sessionId": sessionID,
		"kind":      "title_updated",
	})
}

// GenerateChatSessionTitle explicitly asks an AI engine to summarize a concise session title from existing messages.
func (s *Scheduler) GenerateChatSessionTitle(ctx context.Context, sessionID string) (domain.ChatSession, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return domain.ChatSession{}, errors.New("会话 ID 不能为空")
	}
	sess, err := s.store.GetChatSession(ctx, sid)
	if err != nil {
		return domain.ChatSession{}, err
	}
	if sess == nil {
		return domain.ChatSession{}, errors.New("会话不存在")
	}
	msgs, err := s.store.ListChatMessages(ctx, sid, 8)
	if err != nil {
		return domain.ChatSession{}, err
	}
	var ub strings.Builder
	for _, m := range msgs {
		txt := strings.TrimSpace(m.Content)
		if txt == "" {
			continue
		}
		if m.Role == "user" {
			ub.WriteString("用户：\n")
			ub.WriteString(truncateRunes(txt, 500))
			ub.WriteString("\n\n")
		} else if m.Role == "assistant" {
			ub.WriteString("助手：\n")
			ub.WriteString(truncateRunes(txt, 600))
			ub.WriteString("\n\n")
		}
		if ub.Len() >= 2200 {
			break
		}
	}
	if strings.TrimSpace(ub.String()) == "" {
		return domain.ChatSession{}, errors.New("当前对话暂无可用于生成标题的内容")
	}
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return domain.ChatSession{}, err
	}
	stations := s.intelSnapshotStations()
	tCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	rawTitle, _, err := sources.RunUnifiedHelperAI(tCtx, cfg, stations, sources.HelperAIOptions{
		ExecMode:           agents.HeadlessModeEphemeral,
		SystemPrompt:       "你是标题提炼助手。请根据对话内容提炼一个简洁、准确、自然的中文会话标题（6～16字）。只输出标题本身，不要加引号、书名号、序号、标点或任何解释。",
		UserPrompt:         ub.String(),
		Temperature:        0.2,
		Timeout:            22 * time.Second,
		MaxCandidates:      2,
		BackgroundBudget:   false,
		AllowReadOnlyTools: false,
		Effort:             "low",
	})
	if err != nil {
		return domain.ChatSession{}, err
	}
	title := cleanGeneratedChatTitle(rawTitle)
	if title == "" {
		return domain.ChatSession{}, errors.New("未能提炼出有效标题")
	}

	mu := s.chatSessionLock(sid)
	mu.Lock()
	defer mu.Unlock()
	fresh, err := s.store.GetChatSession(ctx, sid)
	if err != nil {
		return domain.ChatSession{}, err
	}
	if fresh == nil {
		return domain.ChatSession{}, errors.New("会话不存在")
	}
	fresh.Title = title
	fresh.TitleCustomized = false
	if _, err := s.store.UpdateChatSessionIfExists(ctx, *fresh); err != nil {
		return domain.ChatSession{}, err
	}
	s.emit("chat:changed", map[string]any{
		"sessionId": sid,
		"kind":      "title_updated",
	})
	return *fresh, nil
}

func pickAutoChatEngine(cfg domain.AppSettings, stations []domain.StationProbe, hasRepo, hasImages bool) string {
	ready := map[domain.StationID]bool{}
	for _, st := range stations {
		if st.Ready {
			ready[st.ID] = true
		}
	}
	// Chat unlocks full local agent & MCP capabilities (Yunxiao, DingTalk, DBX, code search, files, skills),
	// so prefer a ready full-capability local CLI station first before falling back to text-only Cloud AI.
	for _, pref := range []domain.StationID{domain.StationAgy, domain.StationClaude, domain.StationCodex, domain.StationCursor} {
		if ready[pref] {
			return string(pref)
		}
	}
	if _, ok := cfg.EffectiveCloudAgentConfig(); ok {
		return string(domain.StationCloudAI)
	}
	if p := intelPreferredEngine(cfg); p != "" {
		return p
	}
	return ""
}

func buildChatSystemPrompt(sess domain.ChatSession) string {
	var b strings.Builder
	b.WriteString("你是星舵（StarHelm）内置的工作助手，具备完整的工具与 MCP 调用能力（可按需调用本机已配置的云效、钉钉、星舵、数据库、代码检索、文件读写、网页搜索与命令执行等全部能力来核实信息或完成用户交代的事项）。\n")
	b.WriteString("交流要求：\n")
	b.WriteString("1. 用自然、简洁、清晰、专业的日常中文直接回答问题，结论先行，不用套话或生造词。\n")
	b.WriteString("2. 需要历史单据、人员分工、代码现状或线上数据时，主动调用可用工具/MCP 查证，以真实数据为依据，不要凭空猜测；只把实际完成并核实过的动作表述为已完成。\n")
	b.WriteString("3. 适当使用简洁的 Markdown（标题、列表、表格、代码块）帮助快速阅读；若某事项适合纳入长期跟踪或定时巡检，也可提示一键「转为任务」或「转为自动化」。\n")
	if strings.TrimSpace(sess.RepoPath) != "" {
		b.WriteString(fmt.Sprintf("4. 当前会话已关联本地仓库：%s。可结合该仓库开展代码检索、分析或按用户要求处理相关改动。\n", sess.RepoPath))
	}
	return b.String()
}

func (s *Scheduler) buildChatTurnPrompt(ctx context.Context, sess domain.ChatSession, history []domain.ChatMessage, curUserMsg domain.ChatMessage) (string, []string, []string) {
	return s.buildChatTurnPromptMode(ctx, sess, history, curUserMsg, false)
}

func (s *Scheduler) buildChatTurnPromptMode(ctx context.Context, sess domain.ChatSession, history []domain.ChatMessage, curUserMsg domain.ChatMessage, nativeResumed bool) (string, []string, []string) {
	var b strings.Builder
	wNames := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	now := time.Now().Local()
	b.WriteString(fmt.Sprintf("当前本地时间：%s %s\n", now.Format("2006-01-02 15:04"), wNames[int(now.Weekday())]))

	if sess.IncludeWorkspaceCtx {
		if summary := s.buildChatWorkspaceSummary(ctx); summary != "" {
			b.WriteString("\n## 星舵当前工作概览（实时快照）\n")
			b.WriteString(summary)
			b.WriteString("\n")
		}
	}

	seenRef := map[string]bool{}
	var allRefs []domain.ChatReference
	addRef := func(r domain.ChatReference) {
		if len(allRefs) >= 12 {
			return
		}
		key := r.Kind + ":" + r.ID
		if r.ID != "" && !seenRef[key] {
			seenRef[key] = true
			allRefs = append(allRefs, r)
		}
	}
	for _, r := range curUserMsg.Refs {
		addRef(r)
	}
	if !nativeResumed {
		refStart := len(history) - 6
		if refStart < 0 {
			refStart = 0
		}
		for i := len(history) - 1; i >= refStart; i-- {
			for _, r := range history[i].Refs {
				addRef(r)
			}
		}
	}
	if len(allRefs) > 0 {
		if refBlock := s.buildChatRefsContext(ctx, allRefs); refBlock != "" {
			b.WriteString("\n## 用户引用的任务 / 代码评审详情\n")
			b.WriteString(refBlock)
			b.WriteString("\n")
		}
	}

	if !nativeResumed {
		var prior []domain.ChatMessage
		for _, m := range history {
			if m.ID == curUserMsg.ID {
				continue
			}
			if strings.TrimSpace(m.Content) == "" && len(m.Attachments) == 0 {
				continue
			}
			prior = append(prior, m)
		}
		if len(prior) > 40 {
			prior = prior[len(prior)-40:]
		}
		if len(prior) > 0 {
			budget := 60000
			var chosen []string
			for i := len(prior) - 1; i >= 0; i-- {
				m := prior[i]
				roleLbl := "用户"
				if m.Role == "assistant" {
					roleLbl = "助手"
				}
				txt := truncateRunes(strings.TrimSpace(m.Content), 12000)
				entry := fmt.Sprintf("[%s]: %s\n", roleLbl, txt)
				rLen := len([]rune(entry))
				if budget-rLen < 0 && len(chosen) > 0 {
					break
				}
				budget -= rLen
				chosen = append(chosen, entry)
			}
			if len(chosen) > 0 {
				b.WriteString("\n## 历史对话\n")
				for i := len(chosen) - 1; i >= 0; i-- {
					b.WriteString(chosen[i])
				}
			}
		}
	}

	if len(curUserMsg.Attachments) > 0 {
		curUserMsg.Attachments = s.hydrateChatAttachmentList(ctx, sess.ID, curUserMsg.Attachments)
	}
	var imagePaths []string
	var extraDirs []string
	dirSeen := map[string]bool{}
	addAtts := func(atts []domain.ChatAttachment) {
		for _, a := range atts {
			if strings.TrimSpace(a.Path) == "" {
				continue
			}
			if a.IsImage {
				imagePaths = append(imagePaths, a.Path)
			}
			d := filepath.Dir(a.Path)
			if d != "" && !dirSeen[d] {
				dirSeen[d] = true
				extraDirs = append(extraDirs, d)
			}
		}
	}
	addAtts(curUserMsg.Attachments)

	b.WriteString("\n## 当前用户提问\n")
	if strings.TrimSpace(curUserMsg.Content) != "" {
		b.WriteString(curUserMsg.Content)
	} else {
		b.WriteString("请结合我发送的附件/截图进行分析并回复。")
	}
	if len(curUserMsg.Attachments) > 0 {
		b.WriteString("\n\n附件文件：\n")
		for _, a := range curUserMsg.Attachments {
			b.WriteString(fmt.Sprintf("- %s (%s)\n", a.Name, a.Path))
		}
	}
	return b.String(), imagePaths, extraDirs
}

func (s *Scheduler) buildChatWorkspaceSummary(ctx context.Context) string {
	var b strings.Builder
	tasks, _ := s.store.ListTasksLight(ctx)
	now := time.Now().Local()
	todayStr := now.Format("2006-01-02")

	var activeTasks, dueSoon, pendingProd []domain.Task
	counts := map[domain.TaskStatus]int{}
	for _, t := range tasks {
		if t.ManuallyArchived || t.Status == domain.StatusArchived {
			continue
		}
		if strings.HasPrefix(t.ID, "auto_tsk_") {
			continue
		}
		counts[t.Status]++
		if t.Release != nil && t.Release.Stage == domain.ReleaseStagePendingProd {
			pendingProd = append(pendingProd, t)
		}
		switch t.Status {
		case domain.StatusRunning, domain.StatusQueued, domain.StatusNeedsMe, domain.StatusReview, domain.StatusInbox:
			activeTasks = append(activeTasks, t)
			if due := strings.TrimSpace(t.DueAt); due != "" && due <= todayStr+" 23:59" {
				dueSoon = append(dueSoon, t)
			}
		}
	}
	sort.Slice(activeTasks, func(i, j int) bool {
		if activeTasks[i].Pinned != activeTasks[j].Pinned {
			return activeTasks[i].Pinned
		}
		if activeTasks[i].Priority != activeTasks[j].Priority {
			return activeTasks[i].Priority < activeTasks[j].Priority
		}
		return activeTasks[i].UpdatedAt.After(activeTasks[j].UpdatedAt)
	})

	b.WriteString(fmt.Sprintf("- 任务统计：待派发 %d｜执行/排队 %d｜待确认 %d｜待验收 %d｜搁置 %d｜今日及逾期 %d｜待发版 %d\n",
		counts[domain.StatusInbox],
		counts[domain.StatusRunning]+counts[domain.StatusQueued],
		counts[domain.StatusNeedsMe],
		counts[domain.StatusReview],
		counts[domain.StatusShelved],
		len(dueSoon),
		len(pendingProd),
	))

	if len(activeTasks) > 0 {
		limit := len(activeTasks)
		if limit > 60 {
			limit = 60
		}
		b.WriteString("- 重点活跃任务：\n")
		for _, t := range activeTasks[:limit] {
			ext := ""
			if t.ExternalID != "" {
				ext = "[" + t.ExternalID + "] "
			}
			dueTag := ""
			if strings.TrimSpace(t.DueAt) != "" {
				dueTag = " 截止:" + t.DueAt
			}
			proj := ""
			if strings.TrimSpace(t.SourceProject) != "" {
				proj = " 项目:" + t.SourceProject
			}
			b.WriteString(fmt.Sprintf("  * %s%s（状态:%s 优先级:P%d%s%s）\n", ext, t.Title, t.Status, t.Priority, proj, dueTag))
		}
	}

	if reviews, err := s.store.ListCodeReviews(ctx, 40); err == nil && len(reviews) > 0 {
		var openCR []domain.CodeReviewItem
		for _, cr := range reviews {
			if cr.Status != domain.CRStatusPassed && cr.Status != domain.CRStatusClosed {
				openCR = append(openCR, cr)
			}
		}
		if len(openCR) > 0 {
			limit := len(openCR)
			if limit > 30 {
				limit = 30
			}
			b.WriteString(fmt.Sprintf("- 待处理代码评审（共 %d 个）：\n", len(openCR)))
			for _, cr := range openCR[:limit] {
				b.WriteString(fmt.Sprintf("  * %s #%s %s（提交人:%s 状态:%s）\n", cr.RepoName, cr.LocalID, cr.Title, cr.AuthorName, cr.Status))
			}
		}
	}

	if autos, err := s.store.ListAutomations(ctx); err == nil && len(autos) > 0 {
		enabled := 0
		for _, a := range autos {
			if a.Enabled {
				enabled++
			}
		}
		b.WriteString(fmt.Sprintf("- 自动化规则：共 %d 条（已启用 %d 条）\n", len(autos), enabled))
	}
	return strings.TrimSpace(b.String())
}

func (s *Scheduler) buildChatRefsContext(ctx context.Context, refs []domain.ChatReference) string {
	var b strings.Builder
	for _, r := range refs {
		switch r.Kind {
		case "task":
			t, err := s.store.GetTask(ctx, r.ID)
			if err != nil || t == nil {
				continue
			}
			b.WriteString(fmt.Sprintf("### 任务：%s (%s)\n", t.Title, firstNonEmpty(t.ExternalID, t.ID)))
			b.WriteString(fmt.Sprintf("- 状态：%s｜优先级：P%d｜来源：%s｜项目：%s｜截止：%s｜提出人：%s\n",
				t.Status, t.Priority, t.Source, t.SourceProject, t.DueAt, t.SourceRequester))
			if desc := strings.TrimSpace(t.Description); desc != "" {
				b.WriteString("- 描述：\n" + truncateRunes(desc, 4000) + "\n")
			}
			if prog := strings.TrimSpace(t.Summary); prog != "" {
				b.WriteString("- 最新结论：\n" + truncateRunes(prog, 2400) + "\n")
			}
			if len(t.Comments) > 0 {
				start := 0
				if len(t.Comments) > 8 {
					start = len(t.Comments) - 8
				}
				b.WriteString("- 最近评论：\n")
				for _, c := range t.Comments[start:] {
					body := truncateRunes(strings.TrimSpace(c.Content), 800)
					b.WriteString(fmt.Sprintf("  - %s: %s\n", c.Author, body))
				}
			}
		case "codereview":
			cr, err := s.store.GetCodeReview(ctx, r.ID)
			if err != nil || cr == nil {
				continue
			}
			b.WriteString(fmt.Sprintf("### 代码评审：%s #%s %s\n", cr.RepoName, cr.LocalID, cr.Title))
			b.WriteString(fmt.Sprintf("- 提交人：%s｜分支：%s -> %s｜状态：%s\n", cr.AuthorName, cr.SourceBranch, cr.TargetBranch, cr.Status))
			if sum := strings.TrimSpace(cr.Summary); sum != "" {
				b.WriteString("- AI 评审意见：\n" + truncateRunes(sum, 4000) + "\n")
			}
			if len(cr.Findings) > 0 {
				b.WriteString("- 检出问题：\n")
				maxF := len(cr.Findings)
				if maxF > 25 {
					maxF = 25
				}
				for _, iss := range cr.Findings[:maxF] {
					b.WriteString(fmt.Sprintf("  - [%s] %s:%d %s\n", iss.Severity, iss.FilePath, iss.Line, iss.Title))
				}
			}
			if diff := strings.TrimSpace(cr.DiffPreview); diff != "" {
				b.WriteString("- Diff 片段：\n```diff\n" + truncateRunes(diff, 6000) + "\n```\n")
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func isReadableTicketKey(extID string) bool {
	s := strings.TrimSpace(extID)
	if len(s) < 3 || len(s) > 18 {
		return false
	}
	dash := strings.IndexByte(s, '-')
	if dash < 2 || dash >= len(s)-1 {
		return false
	}
	for i := 0; i < dash; i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	for i := dash + 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func chatTaskStatusCN(st domain.TaskStatus) string {
	switch st {
	case domain.StatusInbox:
		return "待派发"
	case domain.StatusQueued:
		return "排队中"
	case domain.StatusRunning:
		return "执行中"
	case domain.StatusNeedsMe:
		return "待确认"
	case domain.StatusReview:
		return "待验收"
	case domain.StatusShelved:
		return "已搁置"
	case domain.StatusDone:
		return "已完成"
	case domain.StatusFailed:
		return "执行异常"
	case domain.StatusCancelled:
		return "已取消"
	default:
		return string(st)
	}
}

func chatCRStatusCN(st domain.CodeReviewStatus) string {
	switch st {
	case domain.CRStatusQueued:
		return "排队中"
	case domain.CRStatusReviewing:
		return "评审中"
	case domain.CRStatusAwaitingConfirm:
		return "待确认"
	case domain.CRStatusDraftSaved:
		return "草稿已存"
	case domain.CRStatusPassed:
		return "已通过"
	case domain.CRStatusCommented:
		return "已评论"
	case domain.CRStatusRejected:
		return "已打回"
	case domain.CRStatusManualTaken:
		return "已人工处理"
	case domain.CRStatusSkipped:
		return "已跳过"
	case domain.CRStatusClosed:
		return "已关闭"
	case domain.CRStatusFailed:
		return "评审异常"
	default:
		return string(st)
	}
}

func chatSourceCN(src domain.SourceKind) string {
	switch src {
	case domain.SourceYunxiao:
		return "云效"
	case domain.SourceDingTalkDida:
		return "钉钉"
	case domain.SourceDida:
		return "滴答"
	case domain.SourceLocal:
		return "本地"
	default:
		return ""
	}
}

// SearchChatRefs provides fast @ autocomplete candidates across StarHelm tasks and code reviews.
func (s *Scheduler) SearchChatRefs(ctx context.Context, query string, limit int) []domain.ChatReference {
	if limit <= 0 || limit > 40 {
		limit = 16
	}
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]domain.ChatReference, 0, limit)

	// 1. Search tasks (active first, then recent)
	tasks, _ := s.store.ListTasksLight(ctx)
	sort.Slice(tasks, func(i, j int) bool {
		aAct := tasks[i].Status != domain.StatusDone && tasks[i].Status != domain.StatusArchived && tasks[i].Status != domain.StatusCancelled
		bAct := tasks[j].Status != domain.StatusDone && tasks[j].Status != domain.StatusArchived && tasks[j].Status != domain.StatusCancelled
		if aAct != bAct {
			return aAct
		}
		return tasks[i].UpdatedAt.After(tasks[j].UpdatedAt)
	})
	taskLimit := limit - 4
	if taskLimit < 6 {
		taskLimit = limit
	}
	for _, t := range tasks {
		if len(out) >= taskLimit {
			break
		}
		if t.ManuallyArchived || strings.HasPrefix(t.ID, "auto_tsk_") {
			continue
		}
		hay := strings.ToLower(t.Title + " " + t.ExternalID + " " + t.SourceProject + " " + t.SourceRequester)
		if q != "" && !strings.Contains(hay, q) {
			continue
		}
		lbl := strings.TrimSpace(t.Title)
		if isReadableTicketKey(t.ExternalID) && !strings.Contains(lbl, t.ExternalID) {
			lbl = t.ExternalID + " " + lbl
		}
		proj := strings.TrimSpace(t.SourceProject)
		if proj == "" || proj == "任务" {
			proj = chatSourceCN(t.Source)
		}
		out = append(out, domain.ChatReference{
			Kind:  "task",
			ID:    t.ID,
			Label: truncateRunes(lbl, 46),
			Sub:   strings.TrimSpace(strings.Join(nonEmptyStrings(proj, chatTaskStatusCN(t.Status)), " · ")),
		})
	}

	// 2. Search code reviews
	if reviews, err := s.store.ListCodeReviews(ctx, 50); err == nil {
		for _, cr := range reviews {
			if len(out) >= limit {
				break
			}
			hay := strings.ToLower(cr.RepoName + " #" + cr.LocalID + " " + cr.Title + " " + cr.AuthorName + " " + cr.SourceBranch)
			if q != "" && !strings.Contains(hay, q) {
				continue
			}
			lbl := fmt.Sprintf("%s #%s %s", cr.RepoName, cr.LocalID, cr.Title)
			out = append(out, domain.ChatReference{
				Kind:  "codereview",
				ID:    cr.ID,
				Label: truncateRunes(lbl, 46),
				Sub:   strings.TrimSpace(strings.Join(nonEmptyStrings(cr.AuthorName, chatCRStatusCN(cr.Status)), " · ")),
			})
		}
	}
	return out
}

// ConvertChatToTask turns an assistant reply (with its preceding user question) into a clean local task draft
// and optionally creates it directly in the user's StarHelm Inbox.
func (s *Scheduler) ConvertChatToTask(ctx context.Context, sessionID, messageID string, createTask bool) (map[string]any, error) {
	sess, err := s.store.GetChatSession(ctx, sessionID)
	if err != nil || sess == nil {
		return nil, errors.New("会话不存在")
	}
	s.resolveChatSessionRepo(ctx, sess)
	msgs, err := s.store.ListChatMessages(ctx, sessionID, 200)
	if err != nil {
		return nil, err
	}
	var target *domain.ChatMessage
	var prevUser *domain.ChatMessage
	for i := range msgs {
		if msgs[i].ID == messageID {
			target = &msgs[i]
			for j := i - 1; j >= 0; j-- {
				if msgs[j].Role == "user" {
					prevUser = &msgs[j]
					break
				}
			}
			break
		}
	}
	if target == nil && len(msgs) > 0 {
		target = &msgs[len(msgs)-1]
	}
	if target == nil || strings.TrimSpace(target.Content) == "" {
		return nil, errors.New("未找到可转换的对话内容")
	}

	title := sess.Title
	if title == "" || title == "新对话" {
		if prevUser != nil && strings.TrimSpace(prevUser.Content) != "" {
			title = deriveChatSessionTitle(prevUser.Content, nil)
		} else {
			title = deriveChatSessionTitle(target.Content, nil)
		}
	}
	// If the assistant reply starts with a Markdown heading, prefer that clean heading as the task title.
	for _, ln := range strings.Split(target.Content, "\n") {
		trim := strings.TrimSpace(ln)
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "#") {
			hd := strings.TrimSpace(strings.TrimLeft(trim, "#"))
			if len([]rune(hd)) >= 4 && len([]rune(hd)) <= 40 {
				title = hd
			}
		}
		break
	}

	var desc strings.Builder
	if prevUser != nil && strings.TrimSpace(prevUser.Content) != "" {
		desc.WriteString("## 背景与需求\n")
		desc.WriteString(strings.TrimSpace(prevUser.Content))
		desc.WriteString("\n\n")
	}
	desc.WriteString("## 讨论方案与结论\n")
	desc.WriteString(strings.TrimSpace(target.Content))

	draft := domain.ChatToTaskDraft{
		Title:       title,
		Description: desc.String(),
		RepoPath:    sess.RepoPath,
		IsCodeTask:  strings.TrimSpace(sess.RepoPath) != "",
	}
	res := map[string]any{"draft": draft}
	if createTask {
		created, err := s.CreateTask(ctx, "local", draft.Title, draft.Description, "", "", 3, draft.IsCodeTask)
		if err != nil {
			return nil, err
		}
		if created != nil && strings.TrimSpace(draft.RepoPath) != "" {
			created.RepoPath = draft.RepoPath
			created.IsCodeTask = true
			_ = s.store.SaveTask(ctx, *created)
			s.emit("state:changed", nil)
		}
		res["task"] = created
	}
	return res, nil
}

func (s *Scheduler) saveChatAttachments(sessionID string, inputs []domain.AttachmentInput) []domain.ChatAttachment {
	if len(inputs) == 0 {
		return nil
	}
	const maxAttCount = 8
	const maxAttBytes = 15 * 1024 * 1024
	const maxB64Chars = maxAttBytes*4/3 + 128

	dir := filepath.Join(s.store.RootDir(), "chat-attachments", sanitizeChatToken(sessionID))
	_ = os.MkdirAll(dir, 0o755)
	var out []domain.ChatAttachment
	for _, in := range inputs {
		if len(out) >= maxAttCount {
			break
		}
		rawB64 := strings.TrimSpace(in.DataBase64)
		if rawB64 == "" && strings.TrimSpace(in.BlobSHA256) != "" {
			name := sanitizeChatFilename(in.Name)
			if name == "" {
				name = "attachment.bin"
			}
			mimeLow := strings.ToLower(strings.TrimSpace(in.MimeType))
			extLow := strings.ToLower(filepath.Ext(name))
			isImg := strings.HasPrefix(mimeLow, "image/") || extLow == ".png" || extLow == ".jpg" || extLow == ".jpeg" || extLow == ".gif" || extLow == ".webp"
			cand := domain.ChatAttachment{
				ID:         "catt_" + uuid.NewString()[:8],
				Name:       name,
				MimeType:   in.MimeType,
				IsImage:    isImg,
				BlobSHA256: strings.ToLower(strings.TrimSpace(in.BlobSHA256)),
			}
			hydrated, _ := s.ensureChatAttachmentLocal(context.Background(), sessionID, cand)
			if hydrated.Path != "" || hydrated.BlobSHA256 != "" {
				out = append(out, hydrated)
			}
			continue
		}
		if idx := strings.Index(rawB64, ","); idx >= 0 && strings.HasPrefix(rawB64[:idx], "data:") {
			rawB64 = rawB64[idx+1:]
		}
		// Reject oversized base64 BEFORE decoding to prevent memory DoS.
		if len(rawB64) == 0 || len(rawB64) > maxB64Chars {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil || len(data) == 0 || len(data) > maxAttBytes {
			continue
		}
		name := sanitizeChatFilename(in.Name)
		if name == "" {
			name = "attachment.bin"
		}
		id := "catt_" + uuid.NewString()[:8]
		dst := filepath.Join(dir, id+"_"+name)
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			continue
		}
		mimeLow := strings.ToLower(strings.TrimSpace(in.MimeType))
		extLow := strings.ToLower(filepath.Ext(name))
		isImg := strings.HasPrefix(mimeLow, "image/") || extLow == ".png" || extLow == ".jpg" || extLow == ".jpeg" || extLow == ".gif" || extLow == ".webp"
		sum := sha256.Sum256(data)
		blobSHA := hex.EncodeToString(sum[:])
		if uploadFn := s.getBlobUploadFn(); uploadFn != nil {
			payload := append([]byte(nil), data...)
			go func(sha string, plain []byte) {
				uCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				_ = uploadFn(uCtx, sha, plain)
			}(blobSHA, payload)
		}
		out = append(out, domain.ChatAttachment{
			ID:         id,
			Name:       name,
			MimeType:   in.MimeType,
			Path:       dst,
			Size:       int64(len(data)),
			IsImage:    isImg,
			BlobSHA256: blobSHA,
		})
	}
	return out
}

func deriveChatSessionTitle(text string, atts []domain.AttachmentInput) string {
	s := strings.TrimSpace(text)
	if s == "" {
		if len(atts) > 0 && strings.TrimSpace(atts[0].Name) != "" {
			return "图片/文件：" + truncateRunes(strings.TrimSpace(atts[0].Name), 18)
		}
		return "新对话"
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if idx := strings.IndexByte(s, '\n'); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.TrimLeft(s, "#*-• \t")
	return truncateRunes(s, 22)
}

func truncateChatPreview(text string, atts []domain.ChatAttachment) string {
	s := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(text, "\r", " "), "\n", " "))
	if s == "" && len(atts) > 0 {
		return fmt.Sprintf("[附件] %s", atts[0].Name)
	}
	return truncateRunes(s, 60)
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "…"
}

// truncateUTF8Bytes slices s to at most maxBytes bytes without splitting a multi-byte UTF-8 rune.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func sanitizeChatToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

func sanitizeChatFilename(s string) string {
	base := filepath.Base(strings.TrimSpace(s))
	base = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return '_'
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		default:
			return r
		}
	}, base)
	base = strings.TrimSpace(base)
	if runes := []rune(base); len(runes) > 96 {
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		if sr := []rune(stem); len(sr) > 80 {
			stem = string(sr[:80])
		}
		base = stem + ext
	}
	return base
}

func hasChatSlashSkill(content string) bool {
	for _, tok := range strings.Fields(content) {
		if len(tok) >= 2 && tok[0] == '/' && !strings.HasPrefix(tok, "//") && !strings.Contains(tok[1:], "/") {
			return true
		}
	}
	return false
}

func nonEmptyStrings(items ...string) []string {
	var out []string
	for _, it := range items {
		if t := strings.TrimSpace(it); t != "" {
			out = append(out, t)
		}
	}
	return out
}
