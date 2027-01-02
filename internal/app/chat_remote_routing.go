package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"starhelm/internal/connect"
	"starhelm/internal/domain"
	"starhelm/internal/scheduler"
)

type remoteChatActiveHint struct {
	HostID string
	At     time.Time
}

func (s *Service) setRemoteChatActiveHint(sessionID, hostID string) {
	sid := strings.TrimSpace(sessionID)
	hid := strings.TrimSpace(hostID)
	if sid == "" {
		return
	}
	s.remoteChatHintMu.Lock()
	if s.remoteChatActiveHints == nil {
		s.remoteChatActiveHints = make(map[string]remoteChatActiveHint)
	}
	if hid == "" {
		delete(s.remoteChatActiveHints, sid)
	} else {
		s.remoteChatActiveHints[sid] = remoteChatActiveHint{HostID: hid, At: time.Now()}
	}
	s.remoteChatHintMu.Unlock()
}

func (s *Service) getRemoteChatActiveHint(sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return ""
	}
	s.remoteChatHintMu.Lock()
	defer s.remoteChatHintMu.Unlock()
	if s.remoteChatActiveHints == nil {
		return ""
	}
	h, ok := s.remoteChatActiveHints[sid]
	if !ok {
		return ""
	}
	if time.Since(h.At) > 10*time.Minute {
		delete(s.remoteChatActiveHints, sid)
		return ""
	}
	return strings.TrimSpace(h.HostID)
}

// resolveChatRemoteTarget determines whether a chat RPC should be routed to a remote peer host.
// It always returns isRemote=false when handling an incoming peer RPC to prevent forwarding loops.
func (s *Service) resolveChatRemoteTarget(
	ctx context.Context,
	sessionID string,
	explicitTargetHostID string,
	preferActiveHost bool,
) (hostID string, hostName string, localSess *domain.ChatSession, isRemote bool) {
	if connect.IsIncomingPeerRPC(ctx) {
		return "", "", nil, false
	}
	sid := strings.TrimSpace(sessionID)
	if sid != "" && s.store != nil {
		if loaded, err := s.store.GetChatSession(ctx, sid); err == nil && loaded != nil {
			localSess = loaded
		}
	}
	rawTarget := strings.TrimSpace(explicitTargetHostID)
	if rawTarget == "" && preferActiveHost {
		if localSess != nil && strings.TrimSpace(localSess.ActiveHostID) != "" {
			rawTarget = strings.TrimSpace(localSess.ActiveHostID)
		} else if hint := s.getRemoteChatActiveHint(sid); hint != "" {
			rawTarget = hint
		}
	}
	if rawTarget == "" && localSess != nil && strings.TrimSpace(localSess.TargetHostID) != "" {
		rawTarget = strings.TrimSpace(localSess.TargetHostID)
	}
	if rawTarget == "" && !preferActiveHost {
		if localSess != nil && strings.TrimSpace(localSess.ActiveHostID) != "" {
			rawTarget = strings.TrimSpace(localSess.ActiveHostID)
		} else if hint := s.getRemoteChatActiveHint(sid); hint != "" {
			rawTarget = hint
		}
	}
	if rawTarget == "" {
		return "", "", localSess, false
	}
	resolvedID, resolvedName, isSelf := s.resolveTargetHostIdentity(ctx, rawTarget)
	if isSelf || strings.TrimSpace(resolvedID) == "" {
		return "", "", localSess, false
	}
	return strings.TrimSpace(resolvedID), fallbackNonEmpty(resolvedName, resolvedID), localSess, true
}

// prepareChatAttachmentsForPeer keeps small attachments inline for zero-latency delivery
// and offloads larger attachments (> 1.8 MiB total) via Sync Space encrypted blobs.
func (s *Service) prepareChatAttachmentsForPeer(ctx context.Context, atts []domain.AttachmentInput) ([]domain.AttachmentInput, error) {
	if len(atts) == 0 {
		return nil, nil
	}
	const maxInlineRawBytes = 1800 * 1024
	const maxBlobBytes = 15 * 1024 * 1024

	syncEng := s.currentSyncEngine()
	canUploadBlob := syncEng != nil && syncEng.IsEnabled()

	out := make([]domain.AttachmentInput, 0, len(atts))
	inlineUsed := 0
	for _, in := range atts {
		rawB64 := strings.TrimSpace(in.DataBase64)
		if rawB64 == "" && strings.TrimSpace(in.BlobSHA256) != "" {
			out = append(out, in)
			continue
		}
		b64Body := rawB64
		if idx := strings.Index(b64Body, ","); idx >= 0 && strings.HasPrefix(b64Body[:idx], "data:") {
			b64Body = b64Body[idx+1:]
		}
		if b64Body == "" {
			continue
		}
		approxBytes := len(b64Body) * 3 / 4
		if approxBytes > maxBlobBytes {
			return nil, fmt.Errorf("附件「%s」超过 15MB 上限，无法发送到远端主机", fallbackNonEmpty(in.Name, "未命名附件"))
		}
		if inlineUsed+approxBytes <= maxInlineRawBytes {
			inlineUsed += approxBytes
			out = append(out, in)
			continue
		}
		if !canUploadBlob {
			return nil, fmt.Errorf("附件「%s」较大，需开启多端同步后才能发送到远端主机", fallbackNonEmpty(in.Name, "未命名附件"))
		}
		data, err := base64.StdEncoding.DecodeString(b64Body)
		if err != nil || len(data) == 0 {
			continue
		}
		if len(data) > maxBlobBytes {
			return nil, fmt.Errorf("附件「%s」超过 15MB 上限", fallbackNonEmpty(in.Name, "未命名附件"))
		}
		sum := sha256.Sum256(data)
		sha := hex.EncodeToString(sum[:])
		upCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		uErr := syncEng.UploadBlob(upCtx, sha, data)
		cancel()
		if uErr != nil {
			return nil, fmt.Errorf("上传附件「%s」到同步空间失败：%w", fallbackNonEmpty(in.Name, "未命名附件"), uErr)
		}
		out = append(out, domain.AttachmentInput{
			Name:       in.Name,
			MimeType:   in.MimeType,
			BlobSHA256: sha,
		})
	}
	return out, nil
}

func normalizeRemoteChatSessionMap(localSess *domain.ChatSession, remoteHostID string, raw any, markRunning bool) map[string]any {
	mp, ok := raw.(map[string]any)
	if !ok || mp == nil {
		return nil
	}
	cp := make(map[string]any, len(mp)+4)
	for k, v := range mp {
		cp[k] = v
	}
	if localSess != nil && strings.TrimSpace(localSess.ID) != "" {
		cp["id"] = localSess.ID
		if strings.TrimSpace(localSess.SyncKey) != "" {
			cp["syncKey"] = localSess.SyncKey
		}
		cp["repoPath"] = localSess.RepoPath
		if strings.TrimSpace(localSess.RepoCanonicalID) != "" && strings.TrimSpace(fmt.Sprint(cp["repoCanonicalId"])) == "" {
			cp["repoCanonicalId"] = localSess.RepoCanonicalID
		}
	}
	if strings.TrimSpace(remoteHostID) != "" {
		cp["targetHostId"] = remoteHostID
	}
	if markRunning {
		cp["running"] = true
		cp["remoteRunning"] = true
		if strings.TrimSpace(remoteHostID) != "" {
			cp["activeHostId"] = remoteHostID
		}
	}
	return cp
}

func normalizeRemoteChatTurnResp(localSess *domain.ChatSession, remoteHostID string, data any, markRunning bool) any {
	mp, ok := data.(map[string]any)
	if !ok || mp == nil {
		return data
	}
	cp := make(map[string]any, len(mp)+2)
	for k, v := range mp {
		cp[k] = v
	}
	queued, _ := cp["queued"].(bool)
	if sessRaw, exists := cp["session"]; exists {
		if norm := normalizeRemoteChatSessionMap(localSess, remoteHostID, sessRaw, markRunning && !queued); norm != nil {
			cp["session"] = norm
		}
	}
	if umRaw, exists := cp["userMessage"]; exists {
		if umMap, ok := umRaw.(map[string]any); ok && umMap != nil && localSess != nil && strings.TrimSpace(localSess.ID) != "" {
			umCopy := make(map[string]any, len(umMap))
			for k, v := range umMap {
				umCopy[k] = v
			}
			umCopy["sessionId"] = localSess.ID
			cp["userMessage"] = umCopy
		}
	}
	cp["remoteHostId"] = remoteHostID
	return cp
}

// overlayRemoteChatSessionDetail merges live remote streaming progress & latest messages from the active remote host.
func (s *Service) overlayRemoteChatSessionDetail(ctx context.Context, det *domain.ChatSessionDetail) *domain.ChatSessionDetail {
	if connect.IsIncomingPeerRPC(ctx) || det == nil {
		return det
	}
	selfHost := s.currentSelfHostID(ctx)
	activeHost := strings.TrimSpace(det.ActiveHostID)
	if activeHost == "" {
		activeHost = s.getRemoteChatActiveHint(det.Session.ID)
	}
	if activeHost == "" || (selfHost != "" && strings.EqualFold(activeHost, selfHost)) {
		return det
	}
	resp, err := s.callRemoteOwnerAction(ctx, activeHost, "peer.getChatSession", map[string]any{
		"id":             det.Session.ID,
		"sessionSyncKey": strings.TrimSpace(det.Session.SyncKey),
	}, 4*time.Second)
	if err != nil || !resp.OK || resp.Data == nil {
		return det
	}
	rawBytes, mErr := json.Marshal(resp.Data)
	if mErr != nil {
		return det
	}
	var remoteDet domain.ChatSessionDetail
	if uErr := json.Unmarshal(rawBytes, &remoteDet); uErr != nil {
		return det
	}

	det.Running = remoteDet.Running
	det.RemoteRunning = remoteDet.Running
	det.Session.Running = remoteDet.Running
	det.Session.RemoteRunning = remoteDet.Running
	if remoteDet.Running {
		det.ActiveHostID = activeHost
		det.Session.ActiveHostID = activeHost
		det.StreamingText = remoteDet.StreamingText
		det.StreamingEngine = remoteDet.StreamingEngine
		det.StreamingActivity = remoteDet.StreamingActivity
	} else {
		s.setRemoteChatActiveHint(det.Session.ID, "")
		det.ActiveHostID = ""
		det.Session.ActiveHostID = ""
		det.StreamingText = ""
		det.StreamingEngine = ""
		det.StreamingActivity = ""
		// Pull synced ops immediately in background so local SQLite persists the finished turn right away.
		if eng := s.currentSyncEngine(); eng != nil && eng.IsEnabled() {
			go func() {
				pCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = eng.SyncNow(pCtx)
			}()
		}
	}

	// Merge messages when remote host has newer messages not yet ingested into local SQLite.
	if len(remoteDet.Messages) > 0 {
		localAttPathByKey := make(map[string]string)
		for _, lm := range det.Messages {
			for _, a := range lm.Attachments {
				if strings.TrimSpace(a.Path) != "" {
					if strings.TrimSpace(a.BlobSHA256) != "" {
						localAttPathByKey["sha:"+strings.ToLower(strings.TrimSpace(a.BlobSHA256))] = a.Path
					}
					if strings.TrimSpace(a.ID) != "" {
						localAttPathByKey["id:"+a.ID] = a.Path
					}
				}
			}
		}
		remoteHasNewer := len(remoteDet.Messages) > len(det.Messages)
		if !remoteHasNewer && len(remoteDet.Messages) == len(det.Messages) && len(det.Messages) > 0 {
			lastL := det.Messages[len(det.Messages)-1]
			lastR := remoteDet.Messages[len(remoteDet.Messages)-1]
			if lastR.ID != lastL.ID || len(lastR.Content) > len(lastL.Content) {
				remoteHasNewer = true
			}
		}
		if remoteHasNewer {
			mergedMsgs := make([]domain.ChatMessage, len(remoteDet.Messages))
			for i, rm := range remoteDet.Messages {
				rm.SessionID = det.Session.ID
				for j := range rm.Attachments {
					att := &rm.Attachments[j]
					att.Path = "" // never leak remote machine's filesystem path
					if sha := strings.ToLower(strings.TrimSpace(att.BlobSHA256)); sha != "" {
						if lp := localAttPathByKey["sha:"+sha]; lp != "" {
							att.Path = lp
						}
					}
					if att.Path == "" && strings.TrimSpace(att.ID) != "" {
						if lp := localAttPathByKey["id:"+att.ID]; lp != "" {
							att.Path = lp
						}
					}
				}
				mergedMsgs[i] = rm
			}
			det.Messages = mergedMsgs
		}
	}

	if remoteDet.Session.QueuedMessages != nil {
		det.Session.QueuedMessages = remoteDet.Session.QueuedMessages
	}
	if t := strings.TrimSpace(remoteDet.Session.Title); t != "" && t != "新对话" {
		det.Session.Title = t
	}
	if remoteDet.Session.MessageCount > det.Session.MessageCount {
		det.Session.MessageCount = remoteDet.Session.MessageCount
	}
	if strings.TrimSpace(remoteDet.Session.LastPreview) != "" {
		det.Session.LastPreview = remoteDet.Session.LastPreview
	}
	return det
}

func (s *Service) overlayRemoteChatSessionList(ctx context.Context, sessions []domain.ChatSession) []domain.ChatSession {
	if connect.IsIncomingPeerRPC(ctx) || len(sessions) == 0 {
		return sessions
	}
	selfHost := s.currentSelfHostID(ctx)
	for i := range sessions {
		if sessions[i].Running || strings.TrimSpace(sessions[i].ActiveHostID) != "" {
			continue
		}
		hintHost := s.getRemoteChatActiveHint(sessions[i].ID)
		if hintHost != "" && (selfHost == "" || !strings.EqualFold(hintHost, selfHost)) {
			sessions[i].ActiveHostID = hintHost
			sessions[i].Running = true
			sessions[i].RemoteRunning = true
		}
	}
	return sessions
}

func (s *Service) routeRemoteSendChatMessage(ctx context.Context, req domain.SendChatMessageRequest) (any, bool, error) {
	remoteHostID, hostName, localSess, isRemote := s.resolveChatRemoteTarget(ctx, req.SessionID, req.TargetHostID, false)
	pinned := isRemote
	if !isRemote && !connect.IsIncomingPeerRPC(ctx) && strings.TrimSpace(req.TargetHostID) == "" && s.currentConnectManager() != nil {
		// Unbound new chat sessions (without an existing local CLI session or active local run)
		// follow the space-wide Sync execution policy.
		canPolicyRoute := localSess == nil || (strings.TrimSpace(localSess.TargetHostID) == "" &&
			strings.TrimSpace(localSess.ActiveHostID) == "" &&
			strings.TrimSpace(localSess.NativeSessionID) == "" &&
			!localSess.Running)
		if canPolicyRoute {
			sessKey := strings.TrimSpace(req.SessionSyncKey)
			if sessKey == "" && localSess != nil {
				sessKey = strings.TrimSpace(localSess.SyncKey)
			}
			workKey := fmt.Sprintf("chat:%s:%d", fallbackNonEmpty(sessKey, fallbackNonEmpty(strings.TrimSpace(req.SessionID), "new")), s.manualAutoRunSeq.Add(1))
			if polID, polName, polRemote := s.resolvePolicyTargetForWorkKey(ctx, workKey); polRemote && polID != "" {
				remoteHostID = polID
				hostName = fallbackNonEmpty(polName, polID)
				isRemote = true
			}
		}
	}
	if !isRemote {
		return nil, false, nil
	}
	repoCID := s.resolveRepoCanonicalIDForPath(ctx, req.RepoCanonicalID, req.RepoPath)
	if repoCID == "" && localSess != nil {
		repoCID = strings.TrimSpace(localSess.RepoCanonicalID)
	}

	createdStub := false
	patchedTargetHost := false
	if localSess == nil {
		created, err := s.sched.CreateChatSessionWithOptions(ctx, scheduler.CreateChatSessionOptions{
			Title:               deriveRemoteStubChatTitle(req.Content, req.Attachments),
			RepoPath:            req.RepoPath,
			RepoCanonicalID:     repoCID,
			StationID:           req.StationID,
			SubAgent:            req.SubAgent,
			Model:               req.Model,
			Effort:              req.Effort,
			TargetHostID:        remoteHostID,
			IncludeWorkspaceCtx: req.IncludeWorkspaceCtx,
			SyncKey:             req.SessionSyncKey,
		})
		if err != nil {
			return nil, true, err
		}
		localSess = &created
		createdStub = true
	} else {
		needPatch := false
		patch := scheduler.ChatSessionPatch{ID: localSess.ID}
		if !strings.EqualFold(strings.TrimSpace(localSess.TargetHostID), remoteHostID) {
			th := remoteHostID
			patch.TargetHostID = &th
			needPatch = true
			patchedTargetHost = true
		}
		if repoCID != "" && !strings.EqualFold(strings.TrimSpace(localSess.RepoCanonicalID), repoCID) {
			cid := repoCID
			patch.RepoCanonicalID = &cid
			needPatch = true
		}
		if req.StationID != "" && req.StationID != localSess.StationID {
			st := req.StationID
			patch.StationID = &st
			needPatch = true
		}
		if req.IncludeWorkspaceCtx != nil && *req.IncludeWorkspaceCtx != localSess.IncludeWorkspaceCtx {
			inc := *req.IncludeWorkspaceCtx
			patch.IncludeWorkspaceCtx = &inc
			needPatch = true
		}
		if needPatch {
			if updated, uErr := s.sched.UpdateChatSession(ctx, patch); uErr == nil {
				localSess = &updated
			}
		}
	}

	preparedAtts, err := s.prepareChatAttachmentsForPeer(ctx, req.Attachments)
	if err != nil {
		if createdStub {
			_ = s.sched.DeleteChatSession(ctx, localSess.ID)
		}
		return nil, true, err
	}

	// Push local session/history ops directly to target peer BEFORE dispatching the turn.
	s.pushHotOpsToPeer(ctx, remoteHostID)

	incCtx := localSess.IncludeWorkspaceCtx
	if req.IncludeWorkspaceCtx != nil {
		incCtx = *req.IncludeWorkspaceCtx
	}
	payload := map[string]any{
		"sessionId":           localSess.ID,
		"sessionSyncKey":      strings.TrimSpace(localSess.SyncKey),
		"content":             req.Content,
		"attachments":         preparedAtts,
		"refs":                req.Refs,
		"stationId":           fallbackNonEmpty(string(req.StationID), string(localSess.StationID)),
		"subAgent":            fallbackNonEmpty(req.SubAgent, localSess.SubAgent),
		"model":               fallbackNonEmpty(req.Model, localSess.Model),
		"effort":              fallbackNonEmpty(req.Effort, localSess.Effort),
		"repoCanonicalId":     repoCID,
		"targetHostId":        remoteHostID,
		"includeWorkspaceCtx": incCtx,
		"queueMode":           strings.TrimSpace(req.QueueMode),
		"requestId":           strings.TrimSpace(req.RequestID),
	}
	resp, callErr := s.callRemoteOwnerAction(ctx, remoteHostID, "peer.sendChatMessage", payload, 25*time.Second)
	if callErr != nil {
		if createdStub {
			_ = s.sched.DeleteChatSession(ctx, localSess.ID)
		} else if !pinned && patchedTargetHost && localSess != nil {
			empty := ""
			_, _ = s.sched.UpdateChatSession(ctx, scheduler.ChatSessionPatch{ID: localSess.ID, TargetHostID: &empty})
		}
		if !pinned && (errors.Is(callErr, connect.ErrPeerTargetIsSelf) || isPeerUnreachable(callErr)) {
			return nil, false, nil
		}
		return nil, true, fmt.Errorf("在主机「%s」上发送对话失败：%w", hostName, callErr)
	}
	queued := false
	if mp, ok := resp.Data.(map[string]any); ok {
		queued, _ = mp["queued"].(bool)
	}
	if !queued {
		s.setRemoteChatActiveHint(localSess.ID, remoteHostID)
	}
	return normalizeRemoteChatTurnResp(localSess, remoteHostID, resp.Data, true), true, nil
}

func deriveRemoteStubChatTitle(text string, atts []domain.AttachmentInput) string {
	s := strings.TrimSpace(text)
	if s == "" {
		if len(atts) > 0 && strings.TrimSpace(atts[0].Name) != "" {
			return "图片/文件：" + strings.TrimSpace(atts[0].Name)
		}
		return "新对话"
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if idx := strings.IndexByte(s, '\n'); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.TrimLeft(s, "#*-• \t")
	runes := []rune(s)
	if len(runes) > 22 {
		return string(runes[:22])
	}
	if len(runes) == 0 {
		return "新对话"
	}
	return s
}

func (s *Service) routeRemoteChatTurnAction(
	ctx context.Context,
	sessionID string,
	peerAction string,
	extraPayload map[string]any,
	preferActiveHost bool,
	markRunning bool,
) (any, bool, error) {
	remoteHostID, hostName, localSess, isRemote := s.resolveChatRemoteTarget(ctx, sessionID, "", preferActiveHost)
	if !isRemote || localSess == nil {
		return nil, false, nil
	}
	s.pushHotOpsToPeer(ctx, remoteHostID)
	payload := map[string]any{
		"sessionId":      localSess.ID,
		"sessionSyncKey": strings.TrimSpace(localSess.SyncKey),
	}
	for k, v := range extraPayload {
		payload[k] = v
	}
	resp, err := s.callRemoteOwnerAction(ctx, remoteHostID, peerAction, payload, 25*time.Second)
	if err != nil {
		return nil, true, fmt.Errorf("在主机「%s」上执行对话操作失败：%w", hostName, err)
	}
	if markRunning {
		s.setRemoteChatActiveHint(localSess.ID, remoteHostID)
		return normalizeRemoteChatTurnResp(localSess, remoteHostID, resp.Data, true), true, nil
	}
	if norm := normalizeRemoteChatSessionMap(localSess, remoteHostID, resp.Data, false); norm != nil {
		return norm, true, nil
	}
	return resp.Data, true, nil
}
