package connect

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

// PeerIncomingTaskBrief is a lightweight task summary attached to relayed tasks:incoming alerts.
type PeerIncomingTaskBrief struct {
	TaskID      string `json:"taskId,omitempty"`
	SyncKey     string `json:"syncKey,omitempty"`
	Title       string `json:"title,omitempty"`
	Source      string `json:"source,omitempty"`
	SourceLabel string `json:"srcLbl,omitempty"`
}

// PeerMobileAlertRequest is sent over desktop_peer E2EE RPC (`peer.relayMobileAlert`) so an alert
// triggered on Desktop A reaches mobile devices connected to Desktop B (or falls back to exactly
// one online peer for offline push when Desktop A has Connect off or no push token).
type PeerMobileAlertRequest struct {
	AlertID              string                  `json:"alertId"`
	Event                string                  `json:"event"` // checkpoint:new | task:done | task:failed | tasks:incoming | codereview:changed
	OriginHostID         string                  `json:"originHostId"`
	OriginHostName       string                  `json:"originHostName"`
	TargetType           string                  `json:"targetType"` // task | codereview
	TargetID             string                  `json:"targetId,omitempty"`
	SyncKey              string                  `json:"syncKey,omitempty"`
	SpaceID              string                  `json:"spaceId,omitempty"`
	Title                string                  `json:"title,omitempty"`
	Message              string                  `json:"message,omitempty"`
	Station              string                  `json:"station,omitempty"`
	HighRisk             bool                    `json:"highRisk,omitempty"`
	Tasks                []PeerIncomingTaskBrief `json:"tasks,omitempty"`
	RelayOfflinePushOnly bool                    `json:"relayOfflinePushOnly,omitempty"`
}

// PeerMobilePushRecord carries a mobile client's push registration & notification preferences
// synchronized across same-space desktop peers (`peer.syncMobilePush` / `peer.listMobilePush`).
type PeerMobilePushRecord struct {
	ID               string    `json:"id"`
	DevicePubKey     string    `json:"devicePubKey"`
	Fingerprint      string    `json:"fingerprint"`
	Name             string    `json:"name"`
	Platform         string    `json:"platform"`
	SpaceID          string    `json:"spaceId"`
	HostID           string    `json:"hostId,omitempty"`
	PushToken        string    `json:"pushToken"`
	PushChannel      string    `json:"pushChannel"`
	NotifyCheckpoint bool      `json:"notifyCheckpoint"`
	NotifyDone       bool      `json:"notifyDone"`
	NotifyCodeReview bool      `json:"notifyCodeReview"`
	DNDStart         string    `json:"dndStart,omitempty"`
	DNDEnd           string    `json:"dndEnd,omitempty"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

const (
	relayAlertDedupWindow = 60 * time.Second
	mobilePushPullMinGap  = 5 * time.Minute
)

func (m *Manager) markAlertSeen(alertID string, isOfflinePush bool) bool {
	aid := strings.TrimSpace(alertID)
	if aid == "" {
		return false
	}
	now := time.Now()
	if m.nowFn != nil {
		now = m.nowFn()
	}
	m.peerAlertMu.Lock()
	defer m.peerAlertMu.Unlock()
	var bucket map[string]time.Time
	if isOfflinePush {
		if m.recentRelayPushes == nil {
			m.recentRelayPushes = make(map[string]time.Time)
		}
		bucket = m.recentRelayPushes
	} else {
		if m.recentRelayAlerts == nil {
			m.recentRelayAlerts = make(map[string]time.Time)
		}
		bucket = m.recentRelayAlerts
	}
	if prev, ok := bucket[aid]; ok && now.Sub(prev) < relayAlertDedupWindow {
		return true // already seen within dedup window
	}
	if len(bucket) > 256 {
		for k, ts := range bucket {
			if now.Sub(ts) >= relayAlertDedupWindow {
				delete(bucket, k)
			}
		}
	}
	bucket[aid] = now
	return false
}

func (m *Manager) countActiveMobileWSSessions() int {
	m.mu.RLock()
	if !m.running {
		m.mu.RUnlock()
		return 0
	}
	sessions := make([]*mobileSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.RUnlock()

	count := 0
	for _, s := range sessions {
		if normalizePeerRole(s.role) != PeerRoleMobile {
			continue
		}
		s.mu.Lock()
		active := s.connected && s.wsSendCh != nil
		s.mu.Unlock()
		if active {
			count++
		}
	}
	return count
}

func (m *Manager) loadLocalPushableMobiles(ctx context.Context) (int, *domain.AppSettings, []domain.PairedMobileDevice) {
	if m == nil || m.store == nil {
		return 0, nil, nil
	}
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return 0, nil, nil
	}
	cc := cfg.EffectiveConnectConfig()
	if !cc.Enabled {
		return 0, &cfg, nil
	}
	devices, err := m.store.ListPairedPeersByRole(ctx, PeerRoleMobile)
	if err != nil || len(devices) == 0 {
		return 0, &cfg, devices
	}
	hasWebhook := strings.TrimSpace(cc.WebhookPushURL) != "" && m.webhook != nil
	count := 0
	for _, dev := range devices {
		if normalizePeerRole(dev.Role) != PeerRoleMobile {
			continue
		}
		if strings.TrimSpace(dev.PushToken) != "" || hasWebhook {
			count++
		}
	}
	return count, &cfg, devices
}

func (m *Manager) countLocalPushableMobiles(ctx context.Context) int {
	count, _, _ := m.loadLocalPushableMobiles(ctx)
	return count
}

func (m *Manager) selfHostName(ctx context.Context) string {
	if coord := m.getSyncCoordinator(); coord != nil {
		if n := strings.TrimSpace(coord.SelfHostName()); n != "" {
			return n
		}
	}
	m.mu.RLock()
	n := strings.TrimSpace(m.hostName)
	m.mu.RUnlock()
	if n != "" {
		return n
	}
	if m.store != nil {
		if cfg, err := m.store.LoadSettings(ctx); err == nil {
			if hn := strings.TrimSpace(cfg.EffectiveConnectConfig().HostName); hn != "" {
				return hn
			}
		}
	}
	return m.SelfHostID(ctx)
}

func incomingSourceLeaseName(src domain.SourceKind) string {
	switch src {
	case domain.SourceDingTalkDida:
		return "worker:dingtalk_intake"
	case domain.SourceDida:
		return "worker:dida365_poll"
	case domain.SourceYunxiao:
		return "worker:yunxiao_poll"
	default:
		return "worker:dingtalk_intake"
	}
}

func (m *Manager) checkSingleSourceAlertOwnership(ctx context.Context, eventType, targetID, syncKey string, taskMeta *domain.Task) bool {
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return true
	}
	selfHostID := strings.TrimSpace(coord.SelfHostID())
	switch eventType {
	case "checkpoint", "task_done", "task_failed":
		ownerHostID := ""
		if taskMeta != nil {
			ownerHostID = strings.TrimSpace(taskMeta.OwnerHostID)
		}
		if ownerHostID == "" && syncKey != "" && m.store != nil {
			if activeRun, rErr := m.store.GetLatestActiveRun(ctx, syncKey, 90*time.Second); rErr == nil && activeRun != nil {
				ownerHostID = strings.TrimSpace(activeRun.OwnerHostID)
			}
		}
		if ownerHostID != "" && selfHostID != "" && !strings.EqualFold(ownerHostID, selfHostID) {
			return false
		}
	case "task_incoming":
		if taskMeta != nil && taskMeta.Source == domain.SourceLocal {
			localCreator := strings.TrimSpace(taskMeta.OwnerHostID) == "" || strings.EqualFold(strings.TrimSpace(taskMeta.OwnerHostID), selfHostID)
			if !localCreator {
				return false
			}
		} else {
			leaseName := "worker:dingtalk_intake"
			if taskMeta != nil && taskMeta.Source != "" {
				leaseName = incomingSourceLeaseName(taskMeta.Source)
			}
			if !coord.IsLeaseHeldBySelf(leaseName) {
				return false
			}
		}
	}
	return true
}

func mapAlertEventToPushType(ev string) string {
	switch strings.TrimSpace(ev) {
	case "checkpoint:new":
		return "checkpoint"
	case "task:done":
		return "task_done"
	case "task:failed":
		return "task_failed"
	case "tasks:incoming":
		return "task_incoming"
	case "codereview:changed":
		return "code_review"
	default:
		return ""
	}
}

func formatRelayedAlertPush(req PeerMobileAlertRequest) (string, string) {
	eventType := mapAlertEventToPushType(req.Event)
	if eventType == "task_incoming" && len(req.Tasks) > 0 {
		firstTitle := strings.TrimSpace(req.Tasks[0].Title)
		if firstTitle == "" {
			firstTitle = strings.TrimSpace(req.Title)
		}
		if len(req.Tasks) == 1 {
			src := strings.TrimSpace(req.Tasks[0].SourceLabel)
			if src == "" {
				src = "新待办"
			}
			return "星舵 · 收到新待办", fmt.Sprintf("[%s] %s", src, firstTitle)
		}
		return fmt.Sprintf("星舵 · 收到 %d 条新待办", len(req.Tasks)), fmt.Sprintf("%s 等 %d 条任务", firstTitle, len(req.Tasks))
	}
	return FormatScenarioPush(eventType, req.Title, req.Message, req.Station, req.HighRisk)
}

func (m *Manager) newAlertID() string {
	if tok, err := connectproto.RandomToken(10); err == nil && tok != "" {
		return "alrt_" + tok
	}
	return fmt.Sprintf("alrt_%d", m.nowMs())
}

// NotifyMobileEvent is the unified entry point for desktop events in main.go:
// - Non-alert events are broadcast locally to mobile WS sessions as before.
// - Alert events (`checkpoint:new`, `task:done`, `task:failed`, `tasks:incoming`) enforce single-source
//   ownership, broadcast once to local mobile WS sessions with alertId/syncKey/spaceId/originHost*,
//   relay to online same-space desktop peers even if local Connect is OFF, and fall back to at most
//   one online peer for offline push if local Connect is OFF or has no PushToken and no mobile WS is connected.
func (m *Manager) NotifyMobileEvent(ctx context.Context, ev string, payload any) {
	if m == nil {
		return
	}
	pushEventType := mapAlertEventToPushType(ev)
	if pushEventType == "" || ev == "codereview:changed" {
		m.BroadcastDesktopEvent(ev, payload)
		return
	}

	var req PeerMobileAlertRequest
	req.AlertID = m.newAlertID()
	req.Event = ev
	req.TargetType = "task"
	req.OriginHostID = m.SelfHostID(ctx)
	req.OriginHostName = m.selfHostName(ctx)
	if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
		req.SpaceID = strings.TrimSpace(coord.SpaceID())
	}

	var taskMeta *domain.Task
	var pushTitle, pushBody string

	switch ev {
	case "checkpoint:new", "task:done", "task:failed":
		mp, ok := payload.(map[string]any)
		if !ok {
			m.BroadcastDesktopEvent(ev, payload)
			return
		}
		tid, _ := mp["taskId"].(string)
		title, _ := mp["title"].(string)
		msg, _ := mp["message"].(string)
		station, _ := mp["station"].(string)
		highRisk, _ := mp["highRisk"].(bool)
		req.TargetID = strings.TrimSpace(tid)
		req.Title = title
		req.Message = msg
		req.Station = station
		req.HighRisk = highRisk
		if req.TargetID != "" && m.store != nil {
			if tk, err := m.store.GetTaskMeta(ctx, req.TargetID); err == nil && tk != nil {
				taskMeta = tk
				req.SyncKey = strings.TrimSpace(tk.SyncKey)
			}
			if req.SyncKey == "" {
				if sk, err := m.store.ResolveSyncKeyByTaskID(ctx, req.TargetID); err == nil {
					req.SyncKey = strings.TrimSpace(sk)
				}
			}
		}
		if !m.checkSingleSourceAlertOwnership(ctx, pushEventType, req.TargetID, req.SyncKey, taskMeta) {
			return
		}
		pushTitle, pushBody = FormatScenarioPush(pushEventType, title, msg, station, highRisk)

		enriched := make(map[string]any, len(mp)+5)
		for k, v := range mp {
			enriched[k] = v
		}
		enriched["alertId"] = req.AlertID
		enriched["originHostId"] = req.OriginHostID
		enriched["originHostName"] = req.OriginHostName
		if req.SyncKey != "" {
			enriched["syncKey"] = req.SyncKey
		}
		if req.SpaceID != "" {
			enriched["spaceId"] = req.SpaceID
		}
		m.markAlertSeen(req.AlertID, false)
		m.BroadcastDesktopEvent(ev, enriched)

	case "tasks:incoming":
		inc, ok := payload.(domain.IncomingTasksPayload)
		if !ok || len(inc.Tasks) == 0 {
			m.BroadcastDesktopEvent(ev, payload)
			return
		}
		first := inc.Tasks[0]
		req.TargetID = strings.TrimSpace(first.ID)
		req.SyncKey = strings.TrimSpace(first.SyncKey)
		if req.SyncKey == "" && req.TargetID != "" && m.store != nil {
			if sk, err := m.store.ResolveSyncKeyByTaskID(ctx, req.TargetID); err == nil {
				req.SyncKey = strings.TrimSpace(sk)
			}
		}
		taskMeta = &first
		if !m.checkSingleSourceAlertOwnership(ctx, pushEventType, req.TargetID, req.SyncKey, taskMeta) {
			return
		}
		briefs := make([]PeerIncomingTaskBrief, 0, len(inc.Tasks))
		for _, tk := range inc.Tasks {
			sk := strings.TrimSpace(tk.SyncKey)
			if sk == "" && tk.ID != "" && m.store != nil {
				if resolved, err := m.store.ResolveSyncKeyByTaskID(ctx, tk.ID); err == nil {
					sk = strings.TrimSpace(resolved)
				}
			}
			briefs = append(briefs, PeerIncomingTaskBrief{
				TaskID:      strings.TrimSpace(tk.ID),
				SyncKey:     sk,
				Title:       tk.Title,
				Source:      string(tk.Source),
				SourceLabel: tk.SourceLabel,
			})
		}
		req.Tasks = briefs
		tid, pTitle, pBody := FormatIncomingTasksPush(inc.Tasks)
		if tid != "" {
			req.TargetID = tid
		}
		req.Title = pTitle
		req.Message = pBody
		pushTitle, pushBody = pTitle, pBody

		m.markAlertSeen(req.AlertID, false)
		m.BroadcastDesktopEvent(ev, map[string]any{
			"alertId":        req.AlertID,
			"originHostId":   req.OriginHostID,
			"originHostName": req.OriginHostName,
			"syncKey":        req.SyncKey,
			"spaceId":        req.SpaceID,
			"tasks":          inc.Tasks,
			"timeoutSec":     inc.TimeoutSec,
			"soundPlayed":    inc.SoundPlayed,
		})
	}

	localWSDelivered := m.countActiveMobileWSSessions() > 0
	reqCopy := req
	taskMetaCopy := taskMeta
	m.spawnPushAsync(func() {
		m.relayMobileAlertAndDispatchPush(context.Background(), reqCopy, pushEventType, pushTitle, pushBody, localWSDelivered, taskMetaCopy)
	})
}

// NotifyCodeReviewAlert sends a code review notification to connected mobile WS sessions,
// relays it across same-space online desktop peers, and dispatches an offline push locally
// or via a single online peer fallback.
func (m *Manager) NotifyCodeReviewAlert(ctx context.Context, title, body string) {
	if m == nil {
		return
	}
	req := PeerMobileAlertRequest{
		AlertID:        m.newAlertID(),
		Event:          "codereview:changed",
		OriginHostID:   m.SelfHostID(ctx),
		OriginHostName: m.selfHostName(ctx),
		TargetType:     "codereview",
		Title:          title,
		Message:        body,
	}
	if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
		req.SpaceID = strings.TrimSpace(coord.SpaceID())
	}
	pTitle, pBody := FormatScenarioPush("code_review", title, body, "", false)

	m.markAlertSeen(req.AlertID, false)
	m.BroadcastDesktopEvent("codereview:changed", map[string]any{
		"alertId":        req.AlertID,
		"originHostId":   req.OriginHostID,
		"originHostName": req.OriginHostName,
		"spaceId":        req.SpaceID,
		"title":          title,
		"message":        body,
	})
	localWSDelivered := m.countActiveMobileWSSessions() > 0
	m.relayMobileAlertAndDispatchPush(ctx, req, "code_review", pTitle, pBody, localWSDelivered, nil)
}

func (m *Manager) relayMobileAlertAndDispatchPush(
	ctx context.Context,
	req PeerMobileAlertRequest,
	pushEventType, pushTitle, pushBody string,
	localWSDelivered bool,
	preloadedTaskMeta *domain.Task,
) {
	// 1. Relay real-time WS alert to all online same-space desktop peers (works even if local Connect is OFF!).
	type peerRelayOutcome struct {
		target          PeerTarget
		wsCount         int
		mobilePushCount int
	}
	var outcomes []peerRelayOutcome
	if targets := m.listOnlineDesktopPeerTargets(ctx); len(targets) > 0 {
		if client := m.getOrCreatePeerClient(ctx); client != nil {
			var mu sync.Mutex
			var wg sync.WaitGroup
			for _, tgt := range targets {
				wg.Add(1)
				go func(target PeerTarget) {
					defer wg.Done()
					pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
					defer cancel()
					resp, status, err := client.CallRPC(pCtx, target, "peer.relayMobileAlert", req, "relay-"+req.AlertID)
					if err != nil || !resp.OK || status != http.StatusOK {
						return
					}
					var wsCnt, pushCnt int
					if mp, ok := resp.Data.(map[string]any); ok {
						if v, ok := mp["deliveredWsCount"].(float64); ok {
							wsCnt = int(v)
						}
						if v, ok := mp["mobilePushCount"].(float64); ok {
							pushCnt = int(v)
						}
					}
					mu.Lock()
					outcomes = append(outcomes, peerRelayOutcome{
						target:          target,
						wsCount:         wsCnt,
						mobilePushCount: pushCnt,
					})
					mu.Unlock()
				}(tgt)
			}
			wg.Wait()
		}
	}

	anyWSDelivered := localWSDelivered
	var fallbackPeer *PeerTarget
	for i := range outcomes {
		if outcomes[i].wsCount > 0 {
			anyWSDelivered = true
		}
		if outcomes[i].mobilePushCount > 0 && (fallbackPeer == nil || outcomes[i].target.HostID < fallbackPeer.HostID) {
			tCopy := outcomes[i].target
			fallbackPeer = &tCopy
		}
	}

	// 2. Local offline push when local Connect is enabled and has pushable mobiles.
	if pushTitle != "" {
		if pushCount, loadedCfg, loadedDevices := m.loadLocalPushableMobiles(ctx); pushCount > 0 {
			sent := m.dispatchPushEventInternal(ctx, pushDispatchParams{
				EventType:         pushEventType,
				TargetType:        req.TargetType,
				TargetID:          req.TargetID,
				SyncKey:           req.SyncKey,
				SpaceID:           req.SpaceID,
				OriginHostID:      req.OriginHostID,
				OriginHostName:    req.OriginHostName,
				RawTitle:          pushTitle,
				RawBody:           pushBody,
				AlertID:           req.AlertID,
				PreloadedSettings: loadedCfg,
				PreloadedDevices:  loadedDevices,
				PreloadedTaskMeta: preloadedTaskMeta,
			})
			if sent > 0 {
				return
			}
		}
	}

	// 3. Fallback offline push: when local Connect is OFF or has no PushToken AND no online peer
	// delivered to an active mobile WS session, pick AT MOST ONE online peer with mobilePushCount > 0.
	if !anyWSDelivered && fallbackPeer != nil && pushTitle != "" {
		if client := m.getOrCreatePeerClient(ctx); client != nil {
			pushReq := req
			pushReq.RelayOfflinePushOnly = true
			pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_, _, _ = client.CallRPC(pCtx, *fallbackPeer, "peer.relayMobileAlert", pushReq, "relay-push-"+req.AlertID)
		}
	}
}

func (m *Manager) handlePeerRelayMobileAlert(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	var req PeerMobileAlertRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	if strings.TrimSpace(req.Event) == "" {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: "缺少 event"}
	}
	if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
		localSpace := strings.TrimSpace(coord.SpaceID())
		if localSpace != "" && strings.TrimSpace(req.SpaceID) != "" && !strings.EqualFold(localSpace, strings.TrimSpace(req.SpaceID)) {
			return connectproto.MobileRPCResponse{OK: false, Code: "forbidden_space", Error: "同步空间不匹配"}
		}
	}

	localTaskID := strings.TrimSpace(req.TargetID)
	if req.TargetType == "task" && strings.TrimSpace(req.SyncKey) != "" {
		if resolved := m.resolveTaskIDFromPayload(ctx, localTaskID, req.SyncKey); resolved != "" {
			localTaskID = resolved
		}
	}
	pushCount, loadedCfg, loadedDevices := m.loadLocalPushableMobiles(ctx)

	if req.RelayOfflinePushOnly {
		if m.markAlertSeen(req.AlertID, true) {
			return connectproto.MobileRPCResponse{
				OK: true,
				Data: map[string]any{
					"ok":              true,
					"pushed":          false,
					"deduped":         true,
					"mobilePushCount": pushCount,
				},
			}
		}
		pushEventType := mapAlertEventToPushType(req.Event)
		if pushEventType == "" {
			return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: "不支持的通知事件：" + req.Event}
		}
		pTitle, pBody := formatRelayedAlertPush(req)
		sent := m.dispatchPushEventInternal(ctx, pushDispatchParams{
			EventType:         pushEventType,
			TargetType:        req.TargetType,
			TargetID:          localTaskID,
			SyncKey:           req.SyncKey,
			SpaceID:           req.SpaceID,
			OriginHostID:      req.OriginHostID,
			OriginHostName:    req.OriginHostName,
			RawTitle:          pTitle,
			RawBody:           pBody,
			AlertID:           req.AlertID,
			SkipOwnerCheck:    true,
			PreloadedSettings: loadedCfg,
			PreloadedDevices:  loadedDevices,
		})
		return connectproto.MobileRPCResponse{
			OK: true,
			Data: map[string]any{
				"ok":              true,
				"pushed":          sent > 0,
				"sentCount":       sent,
				"mobilePushCount": pushCount,
			},
		}
	}

	// Normal WS relay mode: NEVER re-relay to other peers (natural loop prevention).
	wsCount := m.countActiveMobileWSSessions()
	deduped := m.markAlertSeen(req.AlertID, false)
	if !deduped {
		wsPayload := map[string]any{
			"alertId":        req.AlertID,
			"originHostId":   req.OriginHostID,
			"originHostName": req.OriginHostName,
			"targetType":     req.TargetType,
			"taskId":         localTaskID,
			"syncKey":        req.SyncKey,
			"spaceId":        req.SpaceID,
			"title":          req.Title,
			"message":        req.Message,
			"station":        req.Station,
			"highRisk":       req.HighRisk,
			"relayed":        true,
		}
		if len(req.Tasks) > 0 {
			resolvedBriefs := make([]PeerIncomingTaskBrief, len(req.Tasks))
			for i, b := range req.Tasks {
				resolvedBriefs[i] = b
				if strings.TrimSpace(b.SyncKey) != "" {
					if lid := m.resolveTaskIDFromPayload(ctx, b.TaskID, b.SyncKey); lid != "" {
						resolvedBriefs[i].TaskID = lid
					}
				}
			}
			wsPayload["tasks"] = resolvedBriefs
		}
		m.BroadcastDesktopEvent(req.Event, wsPayload)
	}
	return connectproto.MobileRPCResponse{
		OK: true,
		Data: map[string]any{
			"ok":               true,
			"deduped":          deduped,
			"deliveredWsCount": wsCount,
			"mobilePushCount":  pushCount,
		},
	}
}

func (m *Manager) buildPushRecord(ctx context.Context, dev domain.PairedMobileDevice) PeerMobilePushRecord {
	spaceID := strings.TrimSpace(dev.SpaceID)
	if spaceID == "" {
		if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
			spaceID = strings.TrimSpace(coord.SpaceID())
		}
	}
	updatedAt := time.Now().UTC()
	if m.nowFn != nil {
		updatedAt = m.nowFn().UTC()
	}
	if dev.LastSeenAt != nil && !dev.LastSeenAt.IsZero() {
		updatedAt = dev.LastSeenAt.UTC()
	}
	return PeerMobilePushRecord{
		ID:               dev.ID,
		DevicePubKey:     strings.TrimSpace(dev.DevicePubKey),
		Fingerprint:      strings.TrimSpace(dev.Fingerprint),
		Name:             strings.TrimSpace(dev.Name),
		Platform:         strings.TrimSpace(dev.Platform),
		SpaceID:          spaceID,
		HostID:           m.SelfHostID(ctx),
		PushToken:        strings.TrimSpace(dev.PushToken),
		PushChannel:      strings.TrimSpace(dev.PushChannel),
		NotifyCheckpoint: dev.NotifyCheckpoint,
		NotifyDone:       dev.NotifyDone,
		NotifyCodeReview: dev.NotifyCodeReview,
		DNDStart:         strings.TrimSpace(dev.DNDStart),
		DNDEnd:           strings.TrimSpace(dev.DNDEnd),
		UpdatedAt:        updatedAt,
	}
}

// BroadcastMobilePushToPeers asynchronously pushes a mobile device's PushToken and notification
// preferences to all online same-space desktop peers right after mobile.registerPush succeeds.
func (m *Manager) BroadcastMobilePushToPeers(ctx context.Context, dev domain.PairedMobileDevice) {
	if m == nil || m.store == nil || strings.TrimSpace(dev.DevicePubKey) == "" {
		return
	}
	targets := m.listOnlineDesktopPeerTargets(ctx)
	if len(targets) == 0 {
		return
	}
	client := m.getOrCreatePeerClient(ctx)
	if client == nil {
		return
	}
	rec := m.buildPushRecord(ctx, dev)
	var wg sync.WaitGroup
	for _, tgt := range targets {
		wg.Add(1)
		go func(target PeerTarget) {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			_, _, _ = client.CallRPC(pCtx, target, "peer.syncMobilePush", rec, "")
		}(tgt)
	}
	wg.Wait()
}

var errUnauthorizedMobilePush = errors.New("mobile device is not locally paired or an active sync space mobile_client member")

func (m *Manager) findVerifiedSyncSpaceMobileMember(ctx context.Context, pub, recSpaceID string) (*domain.SyncGroupMember, string, bool) {
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return nil, "", false
	}
	localSpace := strings.TrimSpace(coord.SpaceID())
	if localSpace == "" {
		return nil, "", false
	}
	recSpace := strings.TrimSpace(recSpaceID)
	if recSpace == "" || !strings.EqualFold(localSpace, recSpace) {
		return nil, "", false
	}
	st := coord.Status(ctx)
	if st == nil || !st.Enabled {
		return nil, "", false
	}
	if stSpace := strings.TrimSpace(st.SpaceID); stSpace != "" && !strings.EqualFold(stSpace, localSpace) {
		return nil, "", false
	}
	for i := range st.Members {
		mem := st.Members[i]
		if !strings.EqualFold(strings.TrimSpace(mem.Role), domain.SyncRoleMobileClient) {
			continue
		}
		if strings.TrimSpace(mem.PubKey) == pub {
			cp := mem
			return &cp, localSpace, true
		}
	}
	return nil, "", false
}

func (m *Manager) upsertSyncedMobilePush(ctx context.Context, rec PeerMobilePushRecord) error {
	if m == nil || m.store == nil {
		return nil
	}
	pub := strings.TrimSpace(rec.DevicePubKey)
	if pub == "" {
		return nil
	}
	existing, _ := m.store.GetPairedMobileDeviceByPubKey(ctx, pub)
	if existing != nil && normalizePeerRole(existing.Role) == PeerRoleDesktopPeer {
		return nil // Never overwrite a desktop_peer entry with mobile push data.
	}
	now := time.Now().UTC()
	if m.nowFn != nil {
		now = m.nowFn().UTC()
	}
	var dev domain.PairedMobileDevice
	if existing != nil {
		recSpace := strings.TrimSpace(rec.SpaceID)
		if strings.TrimSpace(existing.SpaceID) != "" && recSpace != "" && !strings.EqualFold(strings.TrimSpace(existing.SpaceID), recSpace) {
			return errUnauthorizedMobilePush
		}
		dev = *existing
	} else {
		mem, verifiedSpace, ok := m.findVerifiedSyncSpaceMobileMember(ctx, pub, rec.SpaceID)
		if !ok || mem == nil {
			return errUnauthorizedMobilePush
		}
		mobID := ""
		memHostID := strings.TrimSpace(mem.HostID)
		if memHostID != "" {
			if strings.HasPrefix(memHostID, "mob_") {
				mobID = memHostID
			} else {
				mobID = "mob_" + memHostID
			}
		} else {
			mobID = "mob_" + connectproto.DeriveHostID([]byte(pub))
		}
		fp := strings.TrimSpace(rec.Fingerprint)
		if pubBytes, err := connectproto.DecodeB64(pub); err == nil && len(pubBytes) > 0 {
			fp = connectproto.PubKeyFingerprint(ed25519.PublicKey(pubBytes))
		}
		pairedAt := mem.AddedAt
		if pairedAt.IsZero() {
			pairedAt = now
		}
		dev = domain.PairedMobileDevice{
			ID:           mobID,
			DevicePubKey: pub,
			Fingerprint:  fp,
			Name:         fallbackName(mem.HostName, fallbackName(rec.Name, "Mobile")),
			Platform:     fallbackName(rec.Platform, "mobile"),
			Role:         PeerRoleMobile,
			SpaceID:      verifiedSpace,
			HostID:       memHostID,
			AccountID:    strings.TrimSpace(mem.AccountID),
			PairedAt:     pairedAt,
		}
	}
	if existing != nil && existing.LastSeenAt != nil && !rec.UpdatedAt.IsZero() && rec.UpdatedAt.Before(*existing.LastSeenAt) {
		if strings.TrimSpace(existing.PushToken) != "" {
			return nil
		}
		changed := false
		if strings.TrimSpace(rec.PushToken) != "" {
			dev.PushToken = strings.TrimSpace(rec.PushToken)
			changed = true
		}
		if strings.TrimSpace(rec.PushChannel) != "" && strings.TrimSpace(dev.PushChannel) != strings.TrimSpace(rec.PushChannel) {
			dev.PushChannel = strings.TrimSpace(rec.PushChannel)
			changed = true
		}
		if !changed {
			return nil
		}
		return m.store.UpsertPairedPeer(ctx, dev)
	}
	if strings.TrimSpace(rec.Platform) != "" {
		dev.Platform = strings.TrimSpace(rec.Platform)
	}
	if strings.TrimSpace(rec.PushToken) != "" {
		dev.PushToken = strings.TrimSpace(rec.PushToken)
	}
	if strings.TrimSpace(rec.PushChannel) != "" {
		dev.PushChannel = strings.TrimSpace(rec.PushChannel)
	}
	dev.NotifyCheckpoint = rec.NotifyCheckpoint
	dev.NotifyDone = rec.NotifyDone
	dev.NotifyCodeReview = rec.NotifyCodeReview
	dev.DNDStart = strings.TrimSpace(rec.DNDStart)
	dev.DNDEnd = strings.TrimSpace(rec.DNDEnd)
	if !rec.UpdatedAt.IsZero() && (dev.LastSeenAt == nil || rec.UpdatedAt.After(*dev.LastSeenAt)) {
		ts := rec.UpdatedAt
		dev.LastSeenAt = &ts
	}
	return m.store.UpsertPairedPeer(ctx, dev)
}

func (m *Manager) handlePeerSyncMobilePush(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	if m.store == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "存储未就绪"}
	}
	var rec PeerMobilePushRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	if strings.TrimSpace(rec.DevicePubKey) == "" {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: "缺少 devicePubKey"}
	}
	if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
		localSpace := strings.TrimSpace(coord.SpaceID())
		if localSpace != "" && strings.TrimSpace(rec.SpaceID) != "" && !strings.EqualFold(localSpace, strings.TrimSpace(rec.SpaceID)) {
			return connectproto.MobileRPCResponse{OK: false, Code: "forbidden_space", Error: "同步空间不匹配"}
		}
		if strings.TrimSpace(rec.SpaceID) == "" {
			rec.SpaceID = localSpace
		}
	}
	if err := m.upsertSyncedMobilePush(ctx, rec); err != nil {
		if errors.Is(err, errUnauthorizedMobilePush) {
			return connectproto.MobileRPCResponse{OK: false, Code: "forbidden_device", Error: err.Error()}
		}
		return connectproto.MobileRPCResponse{OK: false, Code: "store_error", Error: err.Error()}
	}
	return connectproto.MobileRPCResponse{OK: true, Data: map[string]any{"ok": true}}
}

func (m *Manager) handlePeerListMobilePush(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	if m.store == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "存储未就绪"}
	}
	var req struct {
		SpaceID string `json:"spaceId"`
	}
	_ = json.Unmarshal(raw, &req)
	localSpace := ""
	if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
		localSpace = strings.TrimSpace(coord.SpaceID())
	}
	if localSpace != "" && strings.TrimSpace(req.SpaceID) != "" && !strings.EqualFold(localSpace, strings.TrimSpace(req.SpaceID)) {
		return connectproto.MobileRPCResponse{OK: false, Code: "forbidden_space", Error: "同步空间不匹配"}
	}

	devices, err := m.store.ListPairedPeersByRole(ctx, PeerRoleMobile)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "store_error", Error: err.Error()}
	}
	out := make([]PeerMobilePushRecord, 0, len(devices))
	for _, dev := range devices {
		if normalizePeerRole(dev.Role) != PeerRoleMobile {
			continue
		}
		if localSpace != "" && strings.TrimSpace(dev.SpaceID) != "" && !strings.EqualFold(strings.TrimSpace(dev.SpaceID), localSpace) {
			continue
		}
		if strings.TrimSpace(dev.PushToken) == "" {
			continue
		}
		out = append(out, m.buildPushRecord(ctx, dev))
	}
	return connectproto.MobileRPCResponse{
		OK: true,
		Data: map[string]any{
			"ok":      true,
			"devices": out,
		},
	}
}

// PullMissingMobilePushFromPeers fetches missing mobile PushTokens & preferences from online
// same-space desktop peers (rate-limited to at most once every 5 minutes).
func (m *Manager) PullMissingMobilePushFromPeers(ctx context.Context) int {
	if m == nil || m.store == nil {
		return 0
	}
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return 0
	}
	spaceID := strings.TrimSpace(coord.SpaceID())
	if spaceID == "" {
		return 0
	}

	// Only pull when local store has at least one mobile device missing PushToken.
	devices, err := m.store.ListPairedPeersByRole(ctx, PeerRoleMobile)
	if err != nil || len(devices) == 0 {
		return 0
	}
	missingPubs := make(map[string]bool)
	for _, dev := range devices {
		if strings.TrimSpace(dev.PushToken) == "" {
			if pub := strings.TrimSpace(dev.DevicePubKey); pub != "" {
				missingPubs[pub] = true
			}
		}
	}
	if len(missingPubs) == 0 {
		return 0
	}

	targets := m.listOnlineDesktopPeerTargets(ctx)
	if len(targets) == 0 {
		return 0
	}
	client := m.getOrCreatePeerClient(ctx)
	if client == nil {
		return 0
	}

	now := time.Now()
	if m.nowFn != nil {
		now = m.nowFn()
	}
	m.peerAlertMu.Lock()
	if !m.lastPushPullAt.IsZero() && now.Sub(m.lastPushPullAt) < mobilePushPullMinGap {
		m.peerAlertMu.Unlock()
		return 0
	}
	m.peerAlertMu.Unlock()

	merged := 0
	anyRPCSucceeded := false
	for _, tgt := range targets {
		pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		resp, status, callErr := client.CallRPC(pCtx, tgt, "peer.listMobilePush", map[string]any{"spaceId": spaceID}, "")
		cancel()
		if callErr != nil || !resp.OK || status != http.StatusOK {
			continue
		}
		anyRPCSucceeded = true
		mp, ok := resp.Data.(map[string]any)
		if !ok {
			continue
		}
		rawDevs, err := json.Marshal(mp["devices"])
		if err != nil {
			continue
		}
		var recs []PeerMobilePushRecord
		if json.Unmarshal(rawDevs, &recs) != nil {
			continue
		}
		for _, rec := range recs {
			if strings.TrimSpace(rec.PushToken) == "" {
				continue
			}
			pub := strings.TrimSpace(rec.DevicePubKey)
			if !missingPubs[pub] {
				continue
			}
			if m.upsertSyncedMobilePush(ctx, rec) == nil {
				delete(missingPubs, pub)
				merged++
			}
		}
		if len(missingPubs) == 0 {
			break
		}
	}
	if anyRPCSucceeded {
		m.peerAlertMu.Lock()
		if m.lastPushPullAt.IsZero() || now.After(m.lastPushPullAt) {
			m.lastPushPullAt = now
		}
		m.peerAlertMu.Unlock()
	}
	return merged
}
