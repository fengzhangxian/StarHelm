package connect

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

const maxMobileImageBytes = 2_500_000 // ~2MB image + base64 tolerance

// RPCDispatcher invokes StarHelm's desktop app.Service.Call for allowlisted mobile actions.
type RPCDispatcher func(ctx context.Context, action string, raw json.RawMessage) (any, error)

// SnapshotProvider returns the latest lightweight desktop snapshot for mobile adaptation.
type SnapshotProvider func(ctx context.Context) (domain.Snapshot, error)

// mobileAllowedActions defines the strict positive allowlist of RPC actions mobile clients may invoke.
// High-risk desktop-only actions (saveSettings, confirmQuit, relaunchElevated, installOrUpdateStation,
// deleteTasks, openFolder, etc.) are intentionally excluded and rejected with 403 forbidden_rpc.
var mobileAllowedActions = map[string]bool{
	"mobile.bootstrap":           true,
	"mobile.listTasks":           true,
	"mobile.getTaskDetail":       true,
	"mobile.getTaskScreen":       true,
	"mobile.createTask":          true,
	"mobile.attachImage":         true,
	"mobile.dispatchTask":        true,
	"mobile.replyCheckpoint":     true,
	"mobile.adviseCheckpoint":    true,
	"mobile.reviewAccept":        true,
	"mobile.reviewRework":        true,
	"mobile.sendSteer":           true,
	"mobile.enqueueMessage":      true,
	"mobile.cancelCurrentTurn":   true,
	"mobile.abortTask":           true,
	"mobile.withdrawQueued":      true,
	"mobile.closeTask":           true,
	"mobile.syncSources":         true,
	"mobile.listCodeReviews":      true,
	"mobile.getCodeReview":        true,
	"mobile.getCodeReviewFileDiff": true,
	"mobile.syncCodeReviews":      true,
	"mobile.triggerCodeReview":    true,
	"mobile.rerunCodeReview":      true,
	"mobile.stopCodeReview":       true,
	"mobile.saveCodeReviewDraft":  true,
	"mobile.submitCodeReview":     true,
	"mobile.dismissCodeReview":    true,
	"mobile.deleteCodeReview":     true,
	"mobile.addCodeReviewRule":    true,
	"mobile.listCodeupRepos":      true,
	"mobile.registerPush":        true,
	"mobile.previewLocalFile":      true,
	"mobile.previewLocalImage":     true,
	"mobile.previewInlineImage":    true,
	"mobile.previewSourceMedia":    true,
	"mobile.prepareTaskSplit":        true,
	"mobile.splitTaskProposal":       true,
	"mobile.applyTaskSplit":          true,
	"mobile.listSplitJobs":           true,
	"mobile.getSplitJob":             true,
	"mobile.startSplitJob":           true,
	"mobile.batchStartSplitJobs":     true,
	"mobile.cancelSplitJob":          true,
	"mobile.retrySplitJob":           true,
	"mobile.dismissSplitJob":         true,
	"mobile.clearFinishedSplitJobs":  true,
	"mobile.updateSplitJobDraft":     true,
	"mobile.applySplitJob":           true,
	"mobile.refreshSplitChildren":    true,
	"mobile.retrySplitChildYunxiao":  true,
	"mobile.removeSplitChild":        true,
	"mobile.saveSplitProjectRules":   true,
	"mobile.setTaskSplitReviewed":    true,
	"mobile.handoffTaskWithoutSplit": true,
	"mobile.clearSplitRoleAssignee":  true,
	"mobile.saveSplitRoles":            true,
	"mobile.saveSplitMemberProfiles":   true,
	"mobile.saveSplitMaxConcurrency":   true,
	"mobile.saveSplitAmbiguityPolicy":  true,
	"mobile.syncSplitClarification":    true,
	"mobile.listAutomations":          true,
	"mobile.listAutomationTemplates":  true,
	"mobile.saveAutomation":           true,
	"mobile.deleteAutomation":         true,
	"mobile.toggleAutomation":         true,
	"mobile.runAutomationNow":         true,
	"mobile.listAutomationRuns":       true,
	"mobile.deleteAutomationRun":      true,
	"mobile.clearAutomationRuns":      true,
	"mobile.testAutomationCallback":   true,
	"mobile.generateAutomationDraft":  true,
	"mobile.cancelAutomationDraft":    true,
	"mobile.listChatSessions":         true,
	"mobile.getChatSession":           true,
	"mobile.createChatSession":        true,
	"mobile.updateChatSession":        true,
	"mobile.deleteChatSession":        true,
	"mobile.sendChatMessage":           true,
	"mobile.stopChatTurn":              true,
	"mobile.regenerateChatMessage":     true,
	"mobile.editAndResendChatMessage":  true,
	"mobile.updateChatQueuedMessage":   true,
	"mobile.removeChatQueuedMessage":   true,
	"mobile.reorderChatQueuedMessages": true,
	"mobile.clearChatQueuedMessages":   true,
	"mobile.sendChatQueuedMessageNow":  true,
	"mobile.searchChatRefs":            true,
	"mobile.convertChatToTask":        true,
	"mobile.fetchTaskMeta":            true,
	"mobile.editTask":                 true,
	"mobile.postponeTasks":            true,
	"mobile.postponeOverdue":          true,
	"mobile.parseQuickCapture":        true,
	"mobile.togglePinTask":            true,
	"mobile.shelveTask":               true,
	"mobile.unshelveTask":             true,
	"mobile.archiveTask":              true,
	"mobile.reopenTask":               true,
	"mobile.addTaskComment":           true,
	"mobile.listReleaseCenter":        true,
	"mobile.updateReleaseStep":        true,
	"mobile.markTasksReleased":        true,
	"mobile.editTaskComment":          true,
	"mobile.deleteTaskComment":        true,
	"mobile.getDingTalkReplyContext":  true,
	"mobile.listDingTalkDirectory":    true,
	"mobile.listDingTalkGroupMembers": true,
	"mobile.searchDingTalkGroups":     true,
	"mobile.polishDingTalkReply":      true,
	"mobile.getDingTalkVoiceProfile":  true,
	"mobile.learnDingTalkVoice":       true,
	"mobile.sendDingTalkReply":        true,
	"mobile.testNotification":         true,
	"mobile.handoffTask":              true,
	"mobile.getSyncSpace":             true,
}

// desktopPeerExtraActions defines additional RPC actions permitted ONLY for authorized same-space
// desktop peers (role == "desktop_peer"). High-risk desktop actions (saveSettings, confirmQuit,
// relaunchElevated, installOrUpdateStation, deleteTasks, etc.) remain strictly forbidden for ALL roles.
var desktopPeerExtraActions = map[string]bool{
	"peer.pushHotOps":          true,
	"peer.handoffPrepare":      true,
	"peer.fetchWorkspaceDelta": true,
}

// IsMobileActionAllowed reports whether an action is inside the strict positive mobile RPC allowlist.
func IsMobileActionAllowed(action string) bool {
	return mobileAllowedActions[strings.TrimSpace(action)]
}

// IsPeerActionAllowed reports whether an action is allowed for a given Connect peer role
// ("mobile" vs "desktop_peer").
func IsPeerActionAllowed(role, action string) bool {
	act := strings.TrimSpace(action)
	if mobileAllowedActions[act] {
		return true
	}
	if normalizePeerRole(role) == PeerRoleDesktopPeer && desktopPeerExtraActions[act] {
		return true
	}
	return false
}

// MobileWidgetAttachment is a lightweight attachment/media descriptor for mobile lists & home screen widgets.
type MobileWidgetAttachment struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // image | file
	MimeType   string `json:"mimeType,omitempty"`
	Target     string `json:"target,omitempty"`
	PreviewURL string `json:"previewUrl,omitempty"`
	SizeBytes  int64  `json:"sizeBytes,omitempty"`
}

// MobileTaskSummary is a compact, low-bandwidth task projection for mobile list views.
type MobileTaskSummary struct {
	ID              string                   `json:"id"`
	SyncKey         string                   `json:"syncKey,omitempty"`
	OwnerHostID     string                   `json:"ownerHostId,omitempty"`
	OwnerHostName   string                   `json:"ownerHostName,omitempty"`
	TargetHostID    string                   `json:"targetHostId,omitempty"`
	Title           string                   `json:"title"`
	Description     string                   `json:"description,omitempty"`
	Attachments     []MobileWidgetAttachment `json:"attachments,omitempty"`
	Status          domain.TaskStatus `json:"status"`
	Source          domain.SourceKind `json:"source"`
	SourceLabel     string            `json:"sourceLabel,omitempty"`
	SourceStatus    string            `json:"sourceStatus,omitempty"`
	SourceAssignee  string            `json:"sourceAssignee,omitempty"`
	Tags            []string          `json:"tags,omitempty"`
	StartAt         string            `json:"startAt,omitempty"`
	DueAt           string            `json:"dueAt,omitempty"`
	Priority        int               `json:"priority"`
	Pinned          bool              `json:"pinned,omitempty"`
	RepoName        string            `json:"repoName,omitempty"`
	RepoPath        string            `json:"repoPath,omitempty"`
	StationID       domain.StationID  `json:"stationId,omitempty"`
	Model           string            `json:"model,omitempty"`
	LatestSummary   string            `json:"latestSummary,omitempty"`
	HasCheckpoint   bool              `json:"hasCheckpoint,omitempty"`
	CheckpointID    string            `json:"checkpointId,omitempty"`
	CheckpointTitle string            `json:"checkpointTitle,omitempty"`
	SplitCount        int               `json:"splitCount,omitempty"`
	SplitReviewed     bool              `json:"splitReviewed,omitempty"`
	IsSplitChild      bool              `json:"isSplitChild,omitempty"`
	ReleaseStage      string            `json:"releaseStage,omitempty"`
	ReleaseDeployMode string            `json:"releaseDeployMode,omitempty"`
	WaitingGateStepID string            `json:"waitingGateStepId,omitempty"`
	WaitingGateTitle  string            `json:"waitingGateTitle,omitempty"`
	UpdatedAt         time.Time         `json:"updatedAt"`
	CreatedAt       time.Time         `json:"createdAt"`
}

// MobileStationOption is a compact station descriptor for the mobile 1-tap Dispatch Bottom Sheet.
type MobileStationOption struct {
	ID              string                  `json:"id"`
	Name            string                  `json:"name"`
	Ready           bool                    `json:"ready"`
	DefaultModel    string                  `json:"defaultModel,omitempty"`
	AvailableModels []string                `json:"availableModels,omitempty"`
	SubAgents       []domain.SubAgentOption `json:"subAgents,omitempty"`
}

// MobileSyncPeerInfo describes one desktop host member inside a Sync Space for mobile multi-host routing.
type MobileSyncPeerInfo struct {
	HostID         string                        `json:"hostId"`
	HostName       string                        `json:"hostName"`
	HostPubKey     string                        `json:"hostPubKey,omitempty"`
	Online         bool                          `json:"online"`
	ConnectEnabled *bool                         `json:"connectEnabled,omitempty"`
	ActiveRuns     int                           `json:"activeRuns"`
	Routes         []connectproto.RouteCandidate `json:"routes,omitempty"`
	LastHeartbeat  time.Time                     `json:"lastHeartbeat,omitempty"`
}

// MobileSyncSpaceInfo describes the distributed Sync Space exposed to paired mobile clients.
type MobileSyncSpaceInfo struct {
	SpaceID     string               `json:"spaceId"`
	GroupEpoch  int                  `json:"groupEpoch"`
	MailboxKind string               `json:"mailboxKind"`
	RelayURL    string               `json:"relayUrl,omitempty"`
	Peers       []MobileSyncPeerInfo `json:"peers"`
}

// MobileBootstrapData gives the mobile app everything needed for fast cold-start rendering & dispatch defaults.
type MobileBootstrapData struct {
	HostID            string                         `json:"hostId"`
	HostName          string                         `json:"hostName"`
	CodeReviewEnabled bool                           `json:"codeReviewEnabled"`
	CodeReviewStats   *domain.CodeReviewSummaryStats `json:"codeReviewStats,omitempty"`
	DefaultWorkspace  string                         `json:"defaultWorkspace,omitempty"`
	Repos               []domain.RepoEntry             `json:"repos"`
	Stations            []MobileStationOption          `json:"stations"`
	SplitRoles          []domain.SplitRoleConfig       `json:"splitRoles,omitempty"`
	SplitMemberProfiles []domain.SplitMemberProfile    `json:"splitMemberProfiles"`
	SplitMaxConcurrency  int                            `json:"splitMaxConcurrency,omitempty"`
	SplitAmbiguityPolicy string                         `json:"splitAmbiguityPolicy,omitempty"`
	DingTalkWatchGroups []string                       `json:"dingTalkWatchGroups,omitempty"`
	YunxiaoUserID       string                         `json:"yunxiaoUserId,omitempty"`
	YunxiaoUserName     string                         `json:"yunxiaoUserName,omitempty"`
	DWSReady            bool                           `json:"dwsReady,omitempty"`
	DWSReason           string                         `json:"dwsReason,omitempty"`
	SyncSpace           *MobileSyncSpaceInfo           `json:"syncSpace,omitempty"`
	ServerTimeMs        int64                          `json:"serverTimeMs"`
}

func (m *Manager) executeMobileRPC(ctx context.Context, devicePubKey string, req connectproto.MobileRPCRequest) connectproto.MobileRPCResponse {
	return m.executePeerRPC(ctx, devicePubKey, PeerRoleMobile, req)
}

func (m *Manager) executePeerRPC(ctx context.Context, devicePubKey, role string, req connectproto.MobileRPCRequest) connectproto.MobileRPCResponse {
	action := strings.TrimSpace(req.Action)
	if !IsPeerActionAllowed(role, action) {
		errMsg := "该接口未向移动端开放：" + action
		if normalizePeerRole(role) == PeerRoleDesktopPeer {
			errMsg = "该接口未向桌面节点开放：" + action
		}
		return connectproto.MobileRPCResponse{
			OK:    false,
			Code:  "forbidden_rpc",
			Error: errMsg,
		}
	}

	// 5-minute write idempotency deduplication keyed by (devicePubKey, clientRequestId)
	if reqID := strings.TrimSpace(req.ClientRequestID); reqID != "" {
		if cached, hit := m.getIdempotentResp(devicePubKey, reqID); hit {
			return cached
		}
		resp := m.dispatchMobileAction(ctx, devicePubKey, action, req.Payload)
		if resp.OK {
			m.putIdempotentResp(devicePubKey, reqID, resp)
		}
		return resp
	}
	return m.dispatchMobileAction(ctx, devicePubKey, action, req.Payload)
}

func (m *Manager) dispatchMobileAction(ctx context.Context, devicePubKey, action string, raw json.RawMessage) connectproto.MobileRPCResponse {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}

	switch action {
	case "mobile.bootstrap":
		return m.handleMobileBootstrap(ctx)
	case "mobile.listTasks":
		return m.handleMobileListTasks(ctx)
	case "mobile.registerPush":
		return m.handleMobileRegisterPush(ctx, devicePubKey, raw)
	case "mobile.createTask":
		return m.handleMobileCreateTask(ctx, raw)
	case "mobile.dispatchTask":
		return m.handleMobileDispatchTask(ctx, raw)
	case "mobile.attachImage":
		return m.handleMobileAttachImage(ctx, raw)
	case "mobile.getTaskDetail", "mobile.getTaskScreen":
		desktopAct := "getTaskDetail"
		if action == "mobile.getTaskScreen" {
			desktopAct = "getTaskScreen"
		}
		return m.forwardDesktopRPC(ctx, desktopAct, raw, false)
	case "mobile.previewLocalFile", "mobile.previewLocalImage", "mobile.previewInlineImage", "mobile.previewSourceMedia":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		if desktopAct == "previewLocalImage" || desktopAct == "previewLocalFile" {
			var mp map[string]any
			if json.Unmarshal(raw, &mp) == nil && mp != nil {
				if _, hasMax := mp["maxBytes"]; !hasMax {
					mp["maxBytes"] = 2 * 1024 * 1024
				}
				if b, err := json.Marshal(mp); err == nil {
					raw = b
				}
			}
		}
		resp := m.forwardDesktopRPC(ctx, desktopAct, raw, false)
		// Guard against oversized >2.8MB dataUrl responses on previewInlineImage/previewSourceMedia (auto-retry thumb=true)
		if resp.OK && (desktopAct == "previewInlineImage" || desktopAct == "previewSourceMedia") {
			if encoded, err := json.Marshal(resp.Data); err == nil && len(encoded) > 2_800_000 {
				var mp map[string]any
				if json.Unmarshal(raw, &mp) == nil && mp != nil && mp["thumb"] != true {
					mp["thumb"] = true
					if b, err := json.Marshal(mp); err == nil {
						return m.forwardDesktopRPC(ctx, desktopAct, b, false)
					}
				}
			}
		}
		return resp
	case "mobile.listCodeReviews", "mobile.getCodeReview", "mobile.getCodeReviewFileDiff", "mobile.syncCodeReviews",
		"mobile.triggerCodeReview", "mobile.rerunCodeReview", "mobile.stopCodeReview", "mobile.saveCodeReviewDraft",
		"mobile.submitCodeReview", "mobile.dismissCodeReview", "mobile.deleteCodeReview",
		"mobile.addCodeReviewRule", "mobile.listCodeupRepos":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, raw, false)
	case "mobile.prepareTaskSplit", "mobile.splitTaskProposal", "mobile.adviseCheckpoint",
		"mobile.listSplitJobs", "mobile.getSplitJob", "mobile.startSplitJob", "mobile.batchStartSplitJobs",
		"mobile.cancelSplitJob", "mobile.retrySplitJob", "mobile.dismissSplitJob",
		"mobile.clearFinishedSplitJobs", "mobile.updateSplitJobDraft", "mobile.applySplitJob":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, raw, false)
	case "mobile.listAutomations", "mobile.listAutomationTemplates", "mobile.saveAutomation",
		"mobile.deleteAutomation", "mobile.toggleAutomation", "mobile.runAutomationNow",
		"mobile.listAutomationRuns", "mobile.deleteAutomationRun", "mobile.clearAutomationRuns",
		"mobile.testAutomationCallback", "mobile.generateAutomationDraft", "mobile.cancelAutomationDraft",
		"mobile.listChatSessions", "mobile.getChatSession", "mobile.createChatSession",
		"mobile.updateChatSession", "mobile.deleteChatSession",
		"mobile.stopChatTurn", "mobile.regenerateChatMessage", "mobile.editAndResendChatMessage",
		"mobile.updateChatQueuedMessage", "mobile.removeChatQueuedMessage", "mobile.reorderChatQueuedMessages",
		"mobile.clearChatQueuedMessages", "mobile.sendChatQueuedMessageNow",
		"mobile.searchChatRefs", "mobile.convertChatToTask":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, raw, false)
	case "mobile.sendChatMessage":
		return m.handleMobileSendChatMessage(ctx, raw)
	case "mobile.fetchTaskMeta", "mobile.parseQuickCapture",
		"mobile.getDingTalkReplyContext", "mobile.listDingTalkDirectory",
		"mobile.listDingTalkGroupMembers", "mobile.searchDingTalkGroups",
		"mobile.polishDingTalkReply", "mobile.getDingTalkVoiceProfile", "mobile.learnDingTalkVoice":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, raw, false)
	case "mobile.sendDingTalkReply":
		return m.handleMobileSendDingTalkReply(ctx, raw)
	case "mobile.testNotification":
		return m.forwardDesktopRPC(ctx, "testConnectNotification", raw, false)
	case "mobile.getSyncSpace":
		return m.handleMobileGetSyncSpace(ctx)
	case "mobile.handoffTask":
		return m.handleMobileHandoffTask(ctx, raw)
	case "peer.pushHotOps":
		return m.handlePeerPushHotOps(ctx, raw)
	case "peer.handoffPrepare":
		return m.handlePeerHandoffPrepare(ctx, raw)
	case "peer.fetchWorkspaceDelta":
		return m.handlePeerFetchWorkspaceDelta(ctx, raw)
	}

	// Slim mutation forwarding: executes desktop RPC and strips bulky desktop Snapshot/Settings before replying!
	desktopMutationMap := map[string]string{
		"mobile.replyCheckpoint":        "replyCheckpoint",
		"mobile.reviewAccept":           "reviewAccept",
		"mobile.reviewRework":           "reviewRework",
		"mobile.sendSteer":              "sendSteer",
		"mobile.enqueueMessage":         "enqueueTaskMessage",
		"mobile.cancelCurrentTurn":      "cancelCurrentTurn",
		"mobile.abortTask":              "abortTask",
		"mobile.withdrawQueued":         "withdrawQueued",
		"mobile.closeTask":              "closeTask",
		"mobile.syncSources":            "syncSources",
		"mobile.applyTaskSplit":         "applyTaskSplit",
		"mobile.refreshSplitChildren":   "refreshSplitChildren",
		"mobile.retrySplitChildYunxiao": "retrySplitChildYunxiao",
		"mobile.removeSplitChild":       "removeSplitChild",
		"mobile.saveSplitProjectRules":  "saveSplitProjectRules",
		"mobile.setTaskSplitReviewed":    "setTaskSplitReviewed",
		"mobile.handoffTaskWithoutSplit": "handoffTaskWithoutSplit",
		"mobile.clearSplitRoleAssignee":  "clearSplitRoleAssignee",
		"mobile.saveSplitRoles":           "saveSplitRoles",
		"mobile.saveSplitMemberProfiles":  "saveSplitMemberProfiles",
		"mobile.saveSplitMaxConcurrency":  "saveSplitMaxConcurrency",
		"mobile.saveSplitAmbiguityPolicy": "saveSplitAmbiguityPolicy",
		"mobile.syncSplitClarification":   "syncSplitClarification",
		"mobile.editTask":                "editTask",
		"mobile.postponeTasks":          "postponeTasks",
		"mobile.postponeOverdue":        "postponeOverdueTasks",
		"mobile.togglePinTask":          "togglePinTask",
		"mobile.shelveTask":             "shelveTask",
		"mobile.unshelveTask":           "unshelveTask",
		"mobile.archiveTask":            "archiveTask",
		"mobile.reopenTask":             "reopenTask",
		"mobile.addTaskComment":         "addTaskComment",
		"mobile.editTaskComment":        "editTaskComment",
		"mobile.deleteTaskComment":      "deleteTaskComment",
		"mobile.listReleaseCenter":      "listReleaseCenter",
		"mobile.updateReleaseStep":      "updateReleaseStep",
		"mobile.markTasksReleased":      "markTasksReleased",
	}
	target, ok := desktopMutationMap[action]
	if !ok {
		return connectproto.MobileRPCResponse{OK: false, Code: "forbidden_rpc", Error: "未授权操作"}
	}
	return m.forwardDesktopRPC(ctx, target, raw, true)
}

func (m *Manager) handleMobileCreateTask(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	if m.rpcFn == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "桌面端 RPC 服务未就绪"}
	}
	var p struct {
		Title       string                   `json:"title"`
		Description string                   `json:"description"`
		StartAt     string                   `json:"startAt"`
		Due         string                   `json:"due"`
		Priority    int                      `json:"priority"`
		RepoPath    string                   `json:"repoPath"`
		Attachments []domain.AttachmentInput `json:"attachments"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	for _, att := range p.Attachments {
		if len(att.DataBase64) > maxMobileImageBytes*4/3+1024 {
			return connectproto.MobileRPCResponse{OK: false, Code: "payload_too_large", Error: "图片超过 2MB 限制"}
		}
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(att.MimeType)), "image/") {
			return connectproto.MobileRPCResponse{OK: false, Code: "invalid_mime", Error: "移动端仅支持上传图片附件"}
		}
	}
	var beforeIDs map[string]bool
	if m.snapFn != nil {
		if snap0, err := m.snapFn(ctx); err == nil {
			beforeIDs = make(map[string]bool, len(snap0.Tasks))
			for _, tk := range snap0.Tasks {
				beforeIDs[tk.ID] = true
			}
		}
	}
	res, err := m.rpcFn(ctx, "createLocalTask", raw)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	// Extract the newly created task ID cleanly without shipping desktop Settings/full Snapshot to mobile!
	createdID := ""
	var createdTask *MobileTaskSummary
	if snap, ok := res.(domain.Snapshot); ok {
		var latestTime time.Time
		for _, tk := range snap.Tasks {
			if beforeIDs != nil && !beforeIDs[tk.ID] {
				if createdID == "" || tk.CreatedAt.After(latestTime) {
					createdID = tk.ID
					latestTime = tk.CreatedAt
					s := projectMobileTaskSummary(tk)
					createdTask = &s
				}
			}
		}
	} else if mp, ok := res.(map[string]any); ok {
		if id, ok := mp["id"].(string); ok {
			createdID = id
		}
	}
	return connectproto.MobileRPCResponse{
		OK: true,
		Data: map[string]any{
			"ok":   true,
			"id":   createdID,
			"task": createdTask,
		},
	}
}

func (m *Manager) handleMobileDispatchTask(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	if m.rpcFn == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "桌面端 RPC 服务未就绪"}
	}
	// Accept both canonical DispatchRequest (`taskIds`, `stationId`) and compact mobile shorthand (`taskId`, `station`).
	var p struct {
		TaskID       string           `json:"taskId"`
		TaskIDs      []string         `json:"taskIds"`
		Station      string           `json:"station"`
		StationID    domain.StationID `json:"stationId"`
		Strategy     string           `json:"strategy"`
		SubAgent     string           `json:"subAgent"`
		Model        string           `json:"model"`
		Effort       string           `json:"effort"`
		RepoPath     string           `json:"repoPath"`
		UseWorktree  bool             `json:"useWorktree"`
		ExtraNotes   string           `json:"extraNotes"`
		TargetHostID string           `json:"targetHostId"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	ids := p.TaskIDs
	if len(ids) == 0 && strings.TrimSpace(p.TaskID) != "" {
		ids = []string{strings.TrimSpace(p.TaskID)}
	}
	stID := p.StationID
	if stID == "" && strings.TrimSpace(p.Station) != "" {
		stID = domain.StationID(strings.TrimSpace(p.Station))
	}
	if len(ids) == 0 || stID == "" {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: "缺少 taskIds 或 stationId"}
	}
	strategy := strings.TrimSpace(p.Strategy)
	if strategy == "" {
		strategy = "single"
	}
	dispatchReq := domain.DispatchRequest{
		TaskIDs:      ids,
		StationID:    stID,
		Strategy:     strategy,
		RepoPath:     strings.TrimSpace(p.RepoPath),
		IsCodeTask:   strings.TrimSpace(p.RepoPath) != "" && strings.TrimSpace(p.RepoPath) != "__noncode__",
		SubAgent:     strings.TrimSpace(p.SubAgent),
		Model:        strings.TrimSpace(p.Model),
		Effort:       strings.TrimSpace(p.Effort),
		UseWorktree:  p.UseWorktree,
		ExtraNotes:   strings.TrimSpace(p.ExtraNotes),
		TargetHostID: strings.TrimSpace(p.TargetHostID),
	}
	reqBytes, _ := json.Marshal(dispatchReq)
	res, err := m.rpcFn(ctx, "dispatch", reqBytes)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	out := map[string]any{"ok": true}
	if mp, ok := res.(map[string]any); ok {
		if tk, ok := mp["task"]; ok {
			out["task"] = tk
		}
	}
	return connectproto.MobileRPCResponse{OK: true, Data: out}
}

func (m *Manager) handleMobileSendDingTalkReply(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	var req domain.DingTalkReplyRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	// Never mutate desktop PC clipboard or pop open PC DingTalk from a mobile caller.
	req.NoDesktopFallback = true
	encoded, err := json.Marshal(req)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	return m.forwardDesktopRPC(ctx, "sendDingTalkReply", encoded, false)
}

func (m *Manager) handleMobileAttachImage(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	var p struct {
		TaskID   string `json:"taskId"`
		Name     string `json:"name"`
		MimeType string `json:"mimeType"`
		DataB64  string `json:"dataBase64"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	if len(p.DataB64) > maxMobileImageBytes*4/3+1024 {
		return connectproto.MobileRPCResponse{OK: false, Code: "payload_too_large", Error: "图片超过 2MB 限制"}
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.MimeType)), "image/") {
		return connectproto.MobileRPCResponse{OK: false, Code: "invalid_mime", Error: "移动端仅支持上传图片附件"}
	}
	return m.forwardDesktopRPC(ctx, "attachBytes", raw, true)
}

func (m *Manager) handleMobileSendChatMessage(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	var p domain.SendChatMessageRequest
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	if len(p.Attachments) > 4 {
		return connectproto.MobileRPCResponse{OK: false, Code: "payload_too_large", Error: "移动端单条消息最多附带 4 张图片"}
	}
	for _, att := range p.Attachments {
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(att.MimeType)), "image/") {
			return connectproto.MobileRPCResponse{OK: false, Code: "invalid_mime", Error: "移动端仅支持上传图片附件"}
		}
		if len(att.DataBase64) > maxMobileImageBytes*4/3+1024 {
			return connectproto.MobileRPCResponse{OK: false, Code: "payload_too_large", Error: "单张图片超过 2MB 限制"}
		}
	}
	return m.forwardDesktopRPC(ctx, "sendChatMessage", raw, false)
}

func (m *Manager) forwardDesktopRPC(ctx context.Context, desktopAction string, raw json.RawMessage, stripSnapshot bool) connectproto.MobileRPCResponse {
	if m.rpcFn == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "桌面端 RPC 服务未就绪"}
	}
	data, err := m.rpcFn(ctx, desktopAction, raw)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	if stripSnapshot {
		data = stripDesktopSnapshotFromResult(data)
	}
	return connectproto.MobileRPCResponse{OK: true, Data: data}
}

// stripDesktopSnapshotFromResult guarantees mobile responses NEVER leak full desktop AppSettings/Snapshot blobs.
func stripDesktopSnapshotFromResult(data any) any {
	if data == nil {
		return map[string]any{"ok": true}
	}
	if _, isSnap := data.(domain.Snapshot); isSnap {
		return map[string]any{"ok": true}
	}
	if _, isSnapPtr := data.(*domain.Snapshot); isSnapPtr {
		return map[string]any{"ok": true}
	}
	if mp, ok := data.(map[string]any); ok {
		clean := make(map[string]any, len(mp)+1)
		clean["ok"] = true
		for k, v := range mp {
			if k == "snapshot" || k == "settings" {
				continue
			}
			clean[k] = v
		}
		return clean
	}
	return map[string]any{"ok": true}
}

func projectMobileTaskSummary(t domain.Task) MobileTaskSummary {
	repoName := strings.TrimSpace(t.RepoLabel)
	if repoName == "" && strings.TrimSpace(t.RepoPath) != "" {
		repoName = filepath.Base(filepath.Clean(t.RepoPath))
	}
	var cpID, cpTitle string
	if t.ActiveCheckpoint != nil && t.ActiveCheckpoint.ResolvedAt == nil {
		cpID = t.ActiveCheckpoint.ID
		cpTitle = t.ActiveCheckpoint.Title
	}
	latest := strings.TrimSpace(t.Summary)
	if latest == "" {
		latest = strings.TrimSpace(t.LatestProgress)
	}
	if latest == "" {
		latest = strings.TrimSpace(t.LastError)
	}
	if latest == "" && cpTitle != "" {
		latest = cpTitle
	}
	if len([]rune(latest)) > 240 {
		latest = string([]rune(latest)[:240]) + "…"
	}
	desc := strings.TrimSpace(t.Description)
	if len([]rune(desc)) > 1500 {
		desc = string([]rune(desc)[:1500]) + "…"
	}
	var widgetAtts []MobileWidgetAttachment
	for _, a := range t.Attachments {
		if len(widgetAtts) >= 10 {
			break
		}
		target := strings.TrimSpace(a.StoredPath)
		kind := "file"
		lowerName := strings.ToLower(a.Name + " " + target)
		if strings.HasPrefix(strings.ToLower(a.MimeType), "image/") ||
			strings.HasSuffix(lowerName, ".png") || strings.HasSuffix(lowerName, ".jpg") ||
			strings.HasSuffix(lowerName, ".jpeg") || strings.HasSuffix(lowerName, ".webp") ||
			strings.HasSuffix(lowerName, ".gif") {
			kind = "image"
		}
		widgetAtts = append(widgetAtts, MobileWidgetAttachment{
			ID:        a.ID,
			Name:      a.Name,
			Kind:      kind,
			MimeType:  a.MimeType,
			Target:    target,
			SizeBytes: a.SizeBytes,
		})
	}
	for _, sm := range t.SourceMedia {
		if len(widgetAtts) >= 10 {
			break
		}
		kind := strings.TrimSpace(sm.Kind)
		if kind == "" {
			if strings.HasPrefix(strings.ToLower(sm.MimeType), "image/") {
				kind = "image"
			} else {
				kind = "file"
			}
		}
		target := strings.TrimSpace(sm.LocalPath)
		if target == "" {
			if strings.TrimSpace(sm.RemoteURL) != "" {
				target = strings.TrimSpace(sm.RemoteURL)
			} else if strings.TrimSpace(sm.ID) != "" {
				target = "source-media:" + strings.TrimSpace(sm.ID)
			}
		}
		previewURL := strings.TrimSpace(sm.PreviewURL)
		if previewURL == "" && strings.HasPrefix(strings.ToLower(sm.RemoteURL), "http") && kind == "image" {
			previewURL = strings.TrimSpace(sm.RemoteURL)
		}
		// Keep summary payload lean: skip huge inline base64 previews over 180KB
		if len(previewURL) > 180000 {
			previewURL = ""
		}
		widgetAtts = append(widgetAtts, MobileWidgetAttachment{
			ID:         sm.ID,
			Name:       sm.Name,
			Kind:       kind,
			MimeType:   sm.MimeType,
			Target:     target,
			PreviewURL: previewURL,
			SizeBytes:  sm.SizeBytes,
		})
	}
	return MobileTaskSummary{
		ID:              t.ID,
		SyncKey:         strings.TrimSpace(t.SyncKey),
		OwnerHostID:     strings.TrimSpace(t.OwnerHostID),
		OwnerHostName:   strings.TrimSpace(t.OwnerHostName),
		TargetHostID:    strings.TrimSpace(t.TargetHostID),
		Title:           t.Title,
		Description:     desc,
		Attachments:     widgetAtts,
		Status:          t.Status,
		Source:          t.Source,
		SourceLabel:     t.SourceLabel,
		SourceStatus:    strings.TrimSpace(t.SourceStatus),
		SourceAssignee:  strings.TrimSpace(t.SourceAssignee),
		Tags:            append([]string(nil), t.Tags...),
		StartAt:         strings.TrimSpace(t.StartAt),
		DueAt:           strings.TrimSpace(t.DueAt),
		Priority:        t.Priority,
		Pinned:          t.Pinned,
		RepoName:        repoName,
		RepoPath:        t.RepoPath,
		StationID:       t.StationID,
		Model:           t.Model,
		LatestSummary:   latest,
		HasCheckpoint:   cpID != "",
		CheckpointID:    cpID,
		CheckpointTitle: cpTitle,
		SplitCount:      len(t.SplitChildren),
		SplitReviewed:   t.SplitReviewed,
		ReleaseStage: func() string {
			if t.Release != nil {
				return string(t.Release.Stage)
			}
			return ""
		}(),
		ReleaseDeployMode: func() string {
			if t.Release != nil {
				return strings.TrimSpace(t.Release.DeployMode)
			}
			return ""
		}(),
		WaitingGateStepID: func() string {
			if t.Release != nil {
				for _, st := range t.Release.PipelineSteps {
					if st.Status == "waiting_gate" {
						return st.ID
					}
				}
			}
			return ""
		}(),
		WaitingGateTitle: func() string {
			if t.Release != nil {
				for _, st := range t.Release.PipelineSteps {
					if st.Status == "waiting_gate" {
						return st.Title
					}
				}
			}
			return ""
		}(),
		UpdatedAt:       t.UpdatedAt,
		CreatedAt:       t.CreatedAt,
	}
}

func (m *Manager) handleMobileBootstrap(ctx context.Context) connectproto.MobileRPCResponse {
	if m.snapFn == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "桌面快照服务未就绪"}
	}
	snap, err := m.snapFn(ctx)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	stations := make([]MobileStationOption, 0, len(snap.Stations))
	for _, st := range snap.Stations {
		if !st.Ready {
			continue
		}
		defModel := ""
		if ov, ok := snap.Settings.StationOverrides[st.ID]; ok {
			defModel = ov.DefaultModel
		}
		stations = append(stations, MobileStationOption{
			ID:              string(st.ID),
			Name:            st.Name,
			Ready:           st.Ready,
			DefaultModel:    defModel,
			AvailableModels: st.AvailableModels,
			SubAgents:       st.SubAgents,
		})
	}
	m.mu.RLock()
	hostID := m.hostID
	hostName := m.hostName
	m.mu.RUnlock()

	dwsReady := false
	dwsReason := ""
	if snap.DWSStatus != nil {
		dwsReady = snap.DWSStatus.Ready
		dwsReason = snap.DWSStatus.Reason
	}

	return connectproto.MobileRPCResponse{
		OK: true,
		Data: MobileBootstrapData{
			HostID:              hostID,
			HostName:            hostName,
			CodeReviewEnabled:   snap.Settings.EffectiveFeatures().CodeReview,
			CodeReviewStats:     snap.CodeReviewStats,
			DefaultWorkspace:    snap.Settings.DefaultWorkspace,
			Repos:               snap.Settings.Repos,
			Stations:            stations,
			SplitRoles:          snap.Settings.EffectiveSplitRoles(),
			SplitMemberProfiles: snap.Settings.EffectiveSplitMemberProfiles(),
			SplitMaxConcurrency:  snap.Settings.SplitMaxConcurrency,
			SplitAmbiguityPolicy: snap.Settings.SplitAmbiguityPolicy,
			DingTalkWatchGroups: snap.Settings.DingTalkWatchGroups,
			YunxiaoUserID:       snap.YunxiaoUserID,
			YunxiaoUserName:     snap.YunxiaoUserName,
			DWSReady:            dwsReady,
			DWSReason:           dwsReason,
			SyncSpace:           m.buildMobileSyncSpace(ctx),
			ServerTimeMs:        m.nowMs(),
		},
	}
}

func (m *Manager) handleMobileListTasks(ctx context.Context) connectproto.MobileRPCResponse {
	if m.snapFn == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "桌面快照服务未就绪"}
	}
	snap, err := m.snapFn(ctx)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	splitChildLocalIDs := make(map[string]bool)
	splitChildYxIDs := make(map[string]bool)
	for _, t := range snap.Tasks {
		for _, ch := range t.SplitChildren {
			if id := strings.TrimSpace(ch.LocalTaskID); id != "" {
				splitChildLocalIDs[id] = true
			}
			if yxID := strings.TrimSpace(ch.YunxiaoID); yxID != "" {
				splitChildYxIDs[yxID] = true
			}
		}
	}
	items := make([]MobileTaskSummary, 0, len(snap.Tasks))
	for _, t := range snap.Tasks {
		if t.ManuallyArchived {
			continue
		}
		sm := projectMobileTaskSummary(t)
		if sm.SyncKey == "" && m.store != nil {
			if sk, sErr := m.store.ResolveSyncKeyByTaskID(ctx, t.ID); sErr == nil {
				sm.SyncKey = strings.TrimSpace(sk)
			}
		}
		if splitChildLocalIDs[t.ID] || (t.ExternalID != "" && splitChildYxIDs[t.ExternalID]) {
			sm.IsSplitChild = true
		} else {
			for _, f := range t.Fields {
				if (f.Key == "父需求" || f.Key == "拆分自") && strings.TrimSpace(f.Value) != "" {
					sm.IsSplitChild = true
					break
				}
			}
		}
		items = append(items, sm)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		}
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	return connectproto.MobileRPCResponse{
		OK: true,
		Data: map[string]any{
			"tasks":           items,
			"codeReviewStats": snap.CodeReviewStats,
			"serverTimeMs":    m.nowMs(),
		},
	}
}

func (m *Manager) handleMobileRegisterPush(ctx context.Context, devicePubKey string, raw json.RawMessage) connectproto.MobileRPCResponse {
	var p connectproto.PushRegisterRequest
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	dev, err := m.store.GetPairedMobileDeviceByPubKey(ctx, devicePubKey)
	if err != nil || dev == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unauthorized", Error: "设备未授权"}
	}
	dev.PushToken = strings.TrimSpace(p.PushToken)
	if strings.TrimSpace(p.Platform) != "" {
		dev.Platform = strings.TrimSpace(p.Platform)
	}
	dev.PushChannel = strings.TrimSpace(p.PushChannel)
	dev.NotifyCheckpoint = p.NotifyCheckpoint
	dev.NotifyDone = p.NotifyDone
	dev.NotifyCodeReview = p.NotifyCodeReview
	dev.DNDStart = strings.TrimSpace(p.DNDStart)
	dev.DNDEnd = strings.TrimSpace(p.DNDEnd)
	if err := m.store.UpsertPairedMobileDevice(ctx, *dev); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "store_error", Error: err.Error()}
	}
	return connectproto.MobileRPCResponse{OK: true, Data: map[string]any{"ok": true}}
}

var ErrForbiddenMobileAction = errors.New("forbidden mobile rpc action")

func (m *Manager) buildMobileSyncSpace(ctx context.Context) *MobileSyncSpaceInfo {
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return nil
	}
	st := coord.Status(ctx)
	if st == nil || !st.Enabled {
		return nil
	}

	m.mu.RLock()
	selfHostID := strings.TrimSpace(m.hostID)
	selfHostName := strings.TrimSpace(m.hostName)
	var selfPubB64 string
	if len(m.hostPub) > 0 {
		selfPubB64 = connectproto.EncodeB64(m.hostPub)
	}
	relayURL := strings.TrimSpace(m.relayURL)
	m.mu.RUnlock()

	if selfHostID == "" {
		selfHostID = strings.TrimSpace(coord.SelfHostID())
	}
	if selfHostName == "" {
		selfHostName = strings.TrimSpace(coord.SelfHostName())
	}
	if m.store != nil {
		if cfg, err := m.store.LoadSettings(ctx); err == nil {
			sc := cfg.EffectiveSyncConfig()
			cc := cfg.EffectiveConnectConfig()
			if strings.TrimSpace(sc.RelayURL) != "" {
				relayURL = strings.TrimSpace(sc.RelayURL)
			} else if strings.TrimSpace(cc.RelayURL) != "" {
				relayURL = strings.TrimSpace(cc.RelayURL)
			}
		}
	}

	peerMap := make(map[string]*MobileSyncPeerInfo, len(st.Members)+len(st.Peers)+1)
	for _, mem := range st.Members {
		if mem.Role != "" && !strings.EqualFold(strings.TrimSpace(mem.Role), domain.SyncRoleDesktopAdmin) {
			continue
		}
		hid := strings.TrimSpace(mem.HostID)
		if hid == "" {
			continue
		}
		peerMap[hid] = &MobileSyncPeerInfo{
			HostID:     hid,
			HostName:   fallbackName(mem.HostName, hid),
			HostPubKey: strings.TrimSpace(mem.PubKey),
		}
	}
	for _, p := range st.Peers {
		hid := strings.TrimSpace(p.HostID)
		if hid == "" {
			continue
		}
		ent, ok := peerMap[hid]
		if !ok {
			ent = &MobileSyncPeerInfo{HostID: hid}
			peerMap[hid] = ent
		}
		if strings.TrimSpace(p.HostName) != "" {
			ent.HostName = strings.TrimSpace(p.HostName)
		}
		ent.Online = p.Online
		ent.ConnectEnabled = p.ConnectEnabled
		ent.ActiveRuns = p.ActiveRuns
		if len(p.ConnectRoutes) > 0 {
			ent.Routes = routeURLsToCandidates(p.ConnectRoutes)
		}
		ent.LastHeartbeat = p.LastHeartbeat
	}

	if selfHostID != "" {
		ent, ok := peerMap[selfHostID]
		if !ok {
			ent = &MobileSyncPeerInfo{HostID: selfHostID}
			peerMap[selfHostID] = ent
		}
		if ent.HostName == "" {
			ent.HostName = fallbackName(selfHostName, selfHostID)
		}
		if ent.HostPubKey == "" {
			ent.HostPubKey = selfPubB64
		}
		ent.Online = true
		selfConnOn := true
		ent.ConnectEnabled = &selfConnOn
		if ent.LastHeartbeat.IsZero() {
			ent.LastHeartbeat = m.nowFn().UTC()
		}
		if len(ent.Routes) == 0 {
			ent.Routes = m.LocalRouteCandidates()
		}
	}

	peers := make([]MobileSyncPeerInfo, 0, len(peerMap))
	for _, ent := range peerMap {
		connectAllowed := ent.ConnectEnabled == nil || *ent.ConnectEnabled
		if relayURL != "" && ent.HostID != "" && connectAllowed {
			hasRelay := false
			for _, rt := range ent.Routes {
				if rt.Kind == connectproto.RouteRelay {
					hasRelay = true
					break
				}
			}
			if !hasRelay {
				ent.Routes = append(ent.Routes, connectproto.RouteCandidate{
					Kind:     connectproto.RouteRelay,
					BaseURL:  strings.TrimRight(relayURL, "/") + "/h/" + ent.HostID,
					Priority: 3,
				})
			}
		}
		peers = append(peers, *ent)
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].HostID < peers[j].HostID })

	return &MobileSyncSpaceInfo{
		SpaceID:     strings.TrimSpace(st.SpaceID),
		GroupEpoch:  st.GroupEpoch,
		MailboxKind: strings.TrimSpace(st.MailboxKind),
		RelayURL:    relayURL,
		Peers:       peers,
	}
}

func (m *Manager) handleMobileGetSyncSpace(ctx context.Context) connectproto.MobileRPCResponse {
	info := m.buildMobileSyncSpace(ctx)
	return connectproto.MobileRPCResponse{
		OK: true,
		Data: map[string]any{
			"enabled":      info != nil,
			"syncSpace":    info,
			"serverTimeMs": m.nowMs(),
		},
	}
}

func (m *Manager) resolveTaskIDFromPayload(ctx context.Context, taskID, syncKey string) string {
	taskID = strings.TrimSpace(taskID)
	syncKey = strings.TrimSpace(syncKey)
	if taskID != "" {
		if m.store == nil {
			return taskID
		}
		if t, err := m.store.GetTask(ctx, taskID); err == nil && t != nil {
			return taskID
		}
	}
	if syncKey != "" && m.store != nil {
		if id, err := m.store.ResolveTaskIDBySyncKey(ctx, syncKey); err == nil && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	}
	return taskID
}

func (m *Manager) handleMobileHandoffTask(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "多端同步未启用"}
	}
	var p struct {
		TaskID  string `json:"taskId"`
		SyncKey string `json:"syncKey"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	taskID := m.resolveTaskIDFromPayload(ctx, p.TaskID, p.SyncKey)
	if taskID == "" {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: "缺少 taskId 或 syncKey"}
	}
	worktreePath, handoffContext, err := coord.HandoffTaskToLocal(ctx, taskID)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	return connectproto.MobileRPCResponse{
		OK: true,
		Data: map[string]any{
			"ok":             true,
			"taskId":         taskID,
			"worktreePath":   worktreePath,
			"handoffContext": handoffContext,
			"ownerHostId":    coord.SelfHostID(),
			"ownerHostName":  coord.SelfHostName(),
		},
	}
}

func (m *Manager) handlePeerPushHotOps(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "多端同步未启用"}
	}
	var ops []domain.SyncOp
	var wrapped struct {
		Ops []domain.SyncOp `json:"ops"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Ops != nil {
		ops = wrapped.Ops
	} else if err2 := json.Unmarshal(raw, &ops); err2 != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err2.Error()}
	}
	applied, err := coord.IngestHotOps(ctx, ops)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	return connectproto.MobileRPCResponse{
		OK: true,
		Data: map[string]any{
			"ok":       true,
			"applied":  applied,
			"received": len(ops),
		},
	}
}

func (m *Manager) resolveLocalTaskRepoDir(ctx context.Context, task *domain.Task) string {
	if task == nil {
		return ""
	}
	if m.store != nil {
		if rt, err := m.store.GetTaskLocalRuntime(ctx, task.ID); err == nil && rt != nil {
			if strings.TrimSpace(rt.WorkspacePath) != "" {
				return strings.TrimSpace(rt.WorkspacePath)
			}
			if strings.TrimSpace(rt.RepoPath) != "" {
				return strings.TrimSpace(rt.RepoPath)
			}
		}
	}
	if strings.TrimSpace(task.WorkspacePath) != "" {
		return strings.TrimSpace(task.WorkspacePath)
	}
	return strings.TrimSpace(task.RepoPath)
}

func (m *Manager) handlePeerHandoffPrepare(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "多端同步未启用"}
	}
	var p struct {
		TaskID  string `json:"taskId"`
		SyncKey string `json:"syncKey"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	taskID := m.resolveTaskIDFromPayload(ctx, p.TaskID, p.SyncKey)
	if taskID == "" {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: "缺少 taskId 或 syncKey"}
	}
	if m.store == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "存储未就绪"}
	}
	task, err := m.store.GetTaskMeta(ctx, taskID)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	if task == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "not_found", Error: "任务不存在"}
	}

	// Best-effort pause if the task is actively running on this host.
	if (task.Status == domain.StatusRunning || task.Status == domain.StatusNeedsMe) && m.rpcFn != nil {
		pauseReq, _ := json.Marshal(map[string]any{"taskId": taskID})
		_, _ = m.rpcFn(ctx, "cancelCurrentTurn", pauseReq)
	}

	syncKey := strings.TrimSpace(task.SyncKey)
	if syncKey == "" {
		if sk, sErr := m.store.ResolveSyncKeyByTaskID(ctx, taskID); sErr == nil {
			syncKey = strings.TrimSpace(sk)
		}
	}

	var blobSHA, baseCommit, canonicalRepoID string
	repoDir := m.resolveLocalTaskRepoDir(ctx, task)
	if repoDir != "" {
		blobSHA, baseCommit, canonicalRepoID, err = coord.UploadWorkspaceDelta(ctx, repoDir)
		if err != nil {
			return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
		}
	}

	handoffCtx := strings.TrimSpace(task.HandoffContext)
	if handoffCtx == "" {
		parts := make([]string, 0, 3)
		if s := strings.TrimSpace(task.Summary); s != "" {
			parts = append(parts, s)
		}
		if s := strings.TrimSpace(task.LatestProgress); s != "" && s != strings.TrimSpace(task.Summary) {
			parts = append(parts, s)
		}
		if s := strings.TrimSpace(task.Phase); s != "" {
			parts = append(parts, "阶段："+s)
		}
		handoffCtx = strings.Join(parts, "\n")
	}

	if syncKey != "" && (blobSHA != "" || handoffCtx != "") {
		runID := strings.TrimSpace(task.ActiveRunID)
		if runID == "" {
			runID = "handoff_" + taskID
		}
		_ = coord.PublishTaskRun(ctx, domain.TaskRunProjection{
			RunID:           runID,
			SyncKey:         syncKey,
			OwnerHostID:     coord.SelfHostID(),
			OwnerHostName:   coord.SelfHostName(),
			Status:          domain.StatusPaused,
			Phase:           task.Phase,
			StationID:       task.StationID,
			RepoCanonicalID: canonicalRepoID,
			RepoName:        task.RepoLabel,
			BranchName:      task.BranchName,
			BaseCommitSHA:   baseCommit,
			DeltaBlobSHA256: blobSHA,
			HandoffContext:  handoffCtx,
			HeartbeatAt:     m.nowFn().UTC(),
			UpdatedAt:       m.nowFn().UTC(),
		})
	}

	return connectproto.MobileRPCResponse{
		OK: true,
		Data: map[string]any{
			"ok":              true,
			"taskId":          taskID,
			"syncKey":         syncKey,
			"blobSHA256":      blobSHA,
			"baseCommitSHA":   baseCommit,
			"repoCanonicalId": canonicalRepoID,
			"handoffContext":  handoffCtx,
		},
	}
}

func (m *Manager) handlePeerFetchWorkspaceDelta(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "多端同步未启用"}
	}
	var p struct {
		TaskID  string `json:"taskId"`
		SyncKey string `json:"syncKey"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	taskID := m.resolveTaskIDFromPayload(ctx, p.TaskID, p.SyncKey)
	if taskID == "" {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: "缺少 taskId 或 syncKey"}
	}
	if m.store == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "存储未就绪"}
	}
	task, err := m.store.GetTaskMeta(ctx, taskID)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	if task == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "not_found", Error: "任务不存在"}
	}
	syncKey := strings.TrimSpace(task.SyncKey)
	if syncKey == "" {
		if sk, sErr := m.store.ResolveSyncKeyByTaskID(ctx, taskID); sErr == nil {
			syncKey = strings.TrimSpace(sk)
		}
	}

	if repoDir := m.resolveLocalTaskRepoDir(ctx, task); repoDir != "" {
		blobSHA, baseCommit, canonicalRepoID, upErr := coord.UploadWorkspaceDelta(ctx, repoDir)
		if upErr != nil {
			return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: upErr.Error()}
		}
		return connectproto.MobileRPCResponse{
			OK: true,
			Data: map[string]any{
				"ok":              true,
				"taskId":          taskID,
				"syncKey":         syncKey,
				"blobSHA256":      blobSHA,
				"baseCommitSHA":   baseCommit,
				"repoCanonicalId": canonicalRepoID,
				"handoffContext":  strings.TrimSpace(task.HandoffContext),
			},
		}
	}

	if syncKey != "" {
		if runs, rErr := m.store.ListTaskRunsBySyncKey(ctx, syncKey); rErr == nil {
			for _, r := range runs {
				if strings.TrimSpace(r.DeltaBlobSHA256) != "" {
					return connectproto.MobileRPCResponse{
						OK: true,
						Data: map[string]any{
							"ok":              true,
							"taskId":          taskID,
							"syncKey":         syncKey,
							"blobSHA256":      r.DeltaBlobSHA256,
							"baseCommitSHA":   r.BaseCommitSHA,
							"repoCanonicalId": r.RepoCanonicalID,
							"handoffContext":  r.HandoffContext,
						},
					}
				}
			}
		}
	}
	return connectproto.MobileRPCResponse{OK: false, Code: "not_found", Error: "当前主机无可用的工作区增量"}
}
