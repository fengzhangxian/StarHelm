package store

import (
	"context"
	"encoding/json"
	"strings"

	"starhelm/internal/domain"
)

// =========================================================================
// Code Reviews Cache (code_review_items)
// =========================================================================

type crMRKey struct {
	RepoKey string
	LocalID string
}

type codeReviewCacheState struct {
	loaded  bool
	ordered []domain.CodeReviewItem
	byID    map[string]int
	byMR    map[crMRKey]int
	total   int
	pending int
	passed  int
	issues  int
	running int
	queued  int
}

func (s *Store) invalidateCodeReviewsCache() {
	if s == nil {
		return
	}
	s.crCacheMu.Lock()
	s.crCacheGen.Add(1)
	s.crCache = codeReviewCacheState{}
	s.crCacheMu.Unlock()
}

func cloneCodeReviewItem(item domain.CodeReviewItem) domain.CodeReviewItem {
	if item.Files != nil {
		cp := make([]domain.CodeReviewDiffFileStat, len(item.Files))
		copy(cp, item.Files)
		item.Files = cp
	}
	item.RiskFlags = cloneStringSlice(item.RiskFlags)
	item.StartedAt = cloneTimePtr(item.StartedAt)
	if item.Findings != nil {
		cp := make([]domain.CodeReviewFinding, len(item.Findings))
		copy(cp, item.Findings)
		item.Findings = cp
	}
	item.DraftCommentIDs = cloneStringSlice(item.DraftCommentIDs)
	if item.History != nil {
		cp := make([]domain.CodeReviewRoundRecord, len(item.History))
		for i := range item.History {
			h := item.History[i]
			if h.Findings != nil {
				fcp := make([]domain.CodeReviewFinding, len(h.Findings))
				copy(fcp, h.Findings)
				h.Findings = fcp
			}
			cp[i] = h
		}
		item.History = cp
	}
	item.MRUpdatedAt = cloneTimePtr(item.MRUpdatedAt)
	item.LastSyncedAt = cloneTimePtr(item.LastSyncedAt)
	item.LastReviewedAt = cloneTimePtr(item.LastReviewedAt)
	item.SubmittedAt = cloneTimePtr(item.SubmittedAt)
	return item
}

func (s *Store) withCodeReviewCache(ctx context.Context, fn func(st *codeReviewCacheState)) error {
	s.crCacheMu.RLock()
	if s.crCache.loaded {
		fn(&s.crCache)
		s.crCacheMu.RUnlock()
		return nil
	}
	s.crCacheMu.RUnlock()

	st, err := s.loadCodeReviewCache(ctx)
	if err != nil {
		return err
	}
	fn(&st)
	return nil
}

func (s *Store) loadCodeReviewCache(ctx context.Context) (codeReviewCacheState, error) {
	gen := s.crCacheGen.Load()
	rows, err := s.rdb().QueryContext(ctx, `
SELECT repo_key, local_id, status, payload_json
FROM code_review_items
ORDER BY updated_at DESC, id ASC`)
	if err != nil {
		return codeReviewCacheState{}, err
	}
	defer rows.Close()

	st := codeReviewCacheState{
		loaded:  true,
		ordered: make([]domain.CodeReviewItem, 0, 32),
		byID:    make(map[string]int, 32),
		byMR:    make(map[crMRKey]int, 32),
	}
	for rows.Next() {
		var repoKey, localID, statusStr, raw string
		if err := rows.Scan(&repoKey, &localID, &statusStr, &raw); err != nil {
			continue
		}
		st.total++
		switch domain.CodeReviewStatus(statusStr) {
		case domain.CRStatusQueued:
			st.queued++
		case domain.CRStatusReviewing:
			st.running++
		case domain.CRStatusAwaitingConfirm, domain.CRStatusDraftSaved, domain.CRStatusFailed:
			st.pending++
		case domain.CRStatusPassed:
			st.passed++
		case domain.CRStatusCommented, domain.CRStatusRejected:
			st.issues++
		}
		var item domain.CodeReviewItem
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			continue
		}
		idx := len(st.ordered)
		st.ordered = append(st.ordered, item)
		if item.ID != "" {
			st.byID[item.ID] = idx
		}
		if repoKey != "" && localID != "" {
			st.byMR[crMRKey{RepoKey: repoKey, LocalID: localID}] = idx
		}
	}
	if err := rows.Err(); err != nil {
		return codeReviewCacheState{}, err
	}

	s.crCacheMu.Lock()
	if !s.crCache.loaded && s.crCacheGen.Load() == gen {
		s.crCache = st
	}
	s.crCacheMu.Unlock()
	return st, nil
}

// =========================================================================
// Automations Cache (automations)
// =========================================================================

type automationCacheState struct {
	loaded    bool
	ordered   []domain.AutomationRule
	byID      map[string]int
	bySyncKey map[string]string
}

func (s *Store) invalidateAutomationsCache() {
	if s == nil {
		return
	}
	s.autoCacheMu.Lock()
	s.autoCacheGen.Add(1)
	s.autoCache = automationCacheState{}
	s.autoCacheMu.Unlock()
}

func cloneAutomationRule(r domain.AutomationRule) domain.AutomationRule {
	r.Trigger.Weekdays = cloneIntSlice(r.Trigger.Weekdays)
	if r.Callbacks != nil {
		cp := make([]domain.AutomationCallback, len(r.Callbacks))
		for i := range r.Callbacks {
			cb := r.Callbacks[i]
			cb.Headers = cloneStringMap(cb.Headers)
			cp[i] = cb
		}
		r.Callbacks = cp
	}
	r.LastRunAt = cloneTimePtr(r.LastRunAt)
	r.NextRunAt = cloneTimePtr(r.NextRunAt)
	return r
}

func (s *Store) withAutomationCache(ctx context.Context, fn func(st *automationCacheState)) error {
	s.autoCacheMu.RLock()
	if s.autoCache.loaded {
		fn(&s.autoCache)
		s.autoCacheMu.RUnlock()
		return nil
	}
	s.autoCacheMu.RUnlock()

	st, err := s.loadAutomationCache(ctx)
	if err != nil {
		return err
	}
	fn(&st)
	return nil
}

func (s *Store) loadAutomationCache(ctx context.Context) (automationCacheState, error) {
	gen := s.autoCacheGen.Load()
	rows, err := s.rdb().QueryContext(ctx, `SELECT id, sync_key, payload_json FROM automations ORDER BY created_at DESC`)
	if err != nil {
		return automationCacheState{}, err
	}
	defer rows.Close()

	st := automationCacheState{
		loaded:    true,
		ordered:   make([]domain.AutomationRule, 0, 16),
		byID:      make(map[string]int, 16),
		bySyncKey: make(map[string]string, 16),
	}
	for rows.Next() {
		var rowID, colSK, raw string
		if err := rows.Scan(&rowID, &colSK, &raw); err != nil {
			continue
		}
		if colSK != "" && rowID != "" {
			if _, exists := st.bySyncKey[colSK]; !exists {
				st.bySyncKey[colSK] = rowID
			}
		}
		var r domain.AutomationRule
		if json.Unmarshal([]byte(raw), &r) == nil && r.ID != "" {
			if r.SyncKey == "" && colSK != "" {
				r.SyncKey = colSK
			}
			idx := len(st.ordered)
			st.ordered = append(st.ordered, r)
			st.byID[r.ID] = idx
			if r.SyncKey != "" {
				if _, exists := st.bySyncKey[r.SyncKey]; !exists {
					st.bySyncKey[r.SyncKey] = r.ID
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return automationCacheState{}, err
	}

	s.autoCacheMu.Lock()
	if !s.autoCache.loaded && s.autoCacheGen.Load() == gen {
		s.autoCache = st
	}
	s.autoCacheMu.Unlock()
	return st, nil
}

// =========================================================================
// Chat Sessions Cache (chat_sessions)
// =========================================================================

type chatSessionCacheState struct {
	loaded    bool
	ordered   []domain.ChatSession
	byID      map[string]int
	bySyncKey map[string]string
}

func (s *Store) invalidateChatSessionsCache() {
	if s == nil {
		return
	}
	s.chatCacheMu.Lock()
	s.chatCacheGen.Add(1)
	s.chatCache = chatSessionCacheState{}
	s.chatCacheMu.Unlock()
}

func cloneChatSession(sess domain.ChatSession) domain.ChatSession {
	sess.Running = false
	if sess.QueuedMessages != nil {
		cp := make([]domain.ChatQueuedMessage, len(sess.QueuedMessages))
		for i := range sess.QueuedMessages {
			qm := sess.QueuedMessages[i]
			if qm.Attachments != nil {
				acp := make([]domain.ChatAttachment, len(qm.Attachments))
				copy(acp, qm.Attachments)
				qm.Attachments = acp
			}
			if qm.Refs != nil {
				rcp := make([]domain.ChatReference, len(qm.Refs))
				copy(rcp, qm.Refs)
				qm.Refs = rcp
			}
			cp[i] = qm
		}
		sess.QueuedMessages = cp
	}
	return sess
}

func (s *Store) withChatSessionCache(ctx context.Context, fn func(st *chatSessionCacheState)) error {
	s.chatCacheMu.RLock()
	if s.chatCache.loaded {
		fn(&s.chatCache)
		s.chatCacheMu.RUnlock()
		return nil
	}
	s.chatCacheMu.RUnlock()

	st, err := s.loadChatSessionCache(ctx)
	if err != nil {
		return err
	}
	fn(&st)
	return nil
}

func (s *Store) loadChatSessionCache(ctx context.Context) (chatSessionCacheState, error) {
	gen := s.chatCacheGen.Load()
	rows, err := s.rdb().QueryContext(ctx, `SELECT id, sync_key, payload_json FROM chat_sessions ORDER BY pinned DESC, updated_at DESC`)
	if err != nil {
		return chatSessionCacheState{}, err
	}
	defer rows.Close()

	st := chatSessionCacheState{
		loaded:    true,
		ordered:   make([]domain.ChatSession, 0, 16),
		byID:      make(map[string]int, 16),
		bySyncKey: make(map[string]string, 16),
	}
	for rows.Next() {
		var rowID, colSK, raw string
		if err := rows.Scan(&rowID, &colSK, &raw); err != nil {
			continue
		}
		if colSK != "" && rowID != "" {
			if _, exists := st.bySyncKey[colSK]; !exists {
				st.bySyncKey[colSK] = rowID
			}
		}
		var sess domain.ChatSession
		if json.Unmarshal([]byte(raw), &sess) == nil && sess.ID != "" {
			sess.Running = false
			if sess.SyncKey == "" && colSK != "" {
				sess.SyncKey = colSK
			}
			idx := len(st.ordered)
			st.ordered = append(st.ordered, sess)
			st.byID[sess.ID] = idx
			if sess.SyncKey != "" {
				if _, exists := st.bySyncKey[sess.SyncKey]; !exists {
					st.bySyncKey[sess.SyncKey] = sess.ID
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return chatSessionCacheState{}, err
	}

	s.chatCacheMu.Lock()
	if !s.chatCache.loaded && s.chatCacheGen.Load() == gen {
		s.chatCache = st
	}
	s.chatCacheMu.Unlock()
	return st, nil
}

// =========================================================================
// Paired Connect Devices Cache (connect_paired_devices)
// =========================================================================

type pairedDeviceCacheState struct {
	loaded   bool
	ordered  []domain.PairedMobileDevice
	byPubKey map[string]int
}

func (s *Store) invalidatePairedDevicesCache() {
	if s == nil {
		return
	}
	s.peerCacheMu.Lock()
	s.peerCacheGen.Add(1)
	s.peerCache = pairedDeviceCacheState{}
	s.peerCacheMu.Unlock()
}

func clonePairedMobileDevice(d domain.PairedMobileDevice) domain.PairedMobileDevice {
	d.LastSeenAt = cloneTimePtr(d.LastSeenAt)
	return d
}

func (s *Store) withPairedDevicesCache(ctx context.Context, fn func(st *pairedDeviceCacheState)) error {
	s.peerCacheMu.RLock()
	if s.peerCache.loaded {
		fn(&s.peerCache)
		s.peerCacheMu.RUnlock()
		return nil
	}
	s.peerCacheMu.RUnlock()

	st, err := s.loadPairedDevicesCache(ctx)
	if err != nil {
		return err
	}
	fn(&st)
	return nil
}

func (s *Store) loadPairedDevicesCache(ctx context.Context) (pairedDeviceCacheState, error) {
	gen := s.peerCacheGen.Load()
	rows, err := s.rdb().QueryContext(ctx, `
SELECT device_pub_key, payload_json
FROM connect_paired_devices
ORDER BY updated_at DESC`)
	if err != nil {
		return pairedDeviceCacheState{}, err
	}
	defer rows.Close()

	st := pairedDeviceCacheState{
		loaded:   true,
		ordered:  make([]domain.PairedMobileDevice, 0, 8),
		byPubKey: make(map[string]int, 8),
	}
	for rows.Next() {
		var pubKey, raw string
		if err := rows.Scan(&pubKey, &raw); err != nil {
			continue
		}
		var dev domain.PairedMobileDevice
		if err := json.Unmarshal([]byte(raw), &dev); err != nil {
			continue
		}
		idx := len(st.ordered)
		st.ordered = append(st.ordered, dev)
		if pk := strings.TrimSpace(pubKey); pk != "" {
			st.byPubKey[pk] = idx
		}
	}
	if err := rows.Err(); err != nil {
		return pairedDeviceCacheState{}, err
	}

	s.peerCacheMu.Lock()
	if !s.peerCache.loaded && s.peerCacheGen.Load() == gen {
		s.peerCache = st
	}
	s.peerCacheMu.Unlock()
	return st, nil
}
