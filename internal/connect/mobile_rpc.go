package connect

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/holidays"
)

const maxMobileImageBytes = 2_500_000 // ~2MB image + base64 tolerance

type incomingPeerRPCKey struct{}
type incomingConnectRPCKey struct{}

// WithIncomingPeerRPC marks ctx as originating from an incoming same-space desktop peer RPC
// so downstream Service.Call handlers execute locally and never bounce back across hosts.
func WithIncomingPeerRPC(ctx context.Context) context.Context {
	return context.WithValue(ctx, incomingPeerRPCKey{}, true)
}

// IsIncomingPeerRPC reports whether ctx originated from an incoming same-space desktop peer RPC.
func IsIncomingPeerRPC(ctx context.Context) bool {
	v, _ := ctx.Value(incomingPeerRPCKey{}).(bool)
	return v
}

// WithIncomingConnectRPC marks ctx as originating from any Connect RPC (mobile or desktop peer)
// so read-only screen queries do not mutate Desktop WebView's delta streaming cursor.
func WithIncomingConnectRPC(ctx context.Context) context.Context {
	return context.WithValue(ctx, incomingConnectRPCKey{}, true)
}

// IsIncomingConnectRPC reports whether ctx originated from an incoming Connect RPC.
func IsIncomingConnectRPC(ctx context.Context) bool {
	v, _ := ctx.Value(incomingConnectRPCKey{}).(bool)
	return v
}

// RPCDispatcher invokes StarHelm's desktop app.Service.Call for allowlisted mobile actions.
type RPCDispatcher func(ctx context.Context, action string, raw json.RawMessage) (any, error)

// SnapshotProvider returns the latest lightweight desktop snapshot for mobile adaptation.
type SnapshotProvider func(ctx context.Context) (domain.Snapshot, error)

// BootstrapMeta holds lightweight desktop metadata needed by mobile.bootstrap and
// mobile.listTasks without hydrating full task snapshots.
type BootstrapMeta struct {
	Settings        domain.AppSettings
	HasSettings     bool
	Stations        []domain.StationProbe
	CodeReviewStats *domain.CodeReviewSummaryStats
	YunxiaoUserID   string
	YunxiaoUserName string
	DWSStatus       *domain.DWSStatus
}

// BootstrapMetaProvider returns lightweight metadata without invoking full Snapshot().
type BootstrapMetaProvider func(ctx context.Context) (BootstrapMeta, error)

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
	"mobile.sendTerminalInput":   true,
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
	"mobile.linkCodeReviewTask":   true,
	"mobile.generateCodeReviewBrief": true,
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
	"mobile.refreshSplitChildren":         true,
	"mobile.syncSplitChildrenFromYunxiao": true,
	"mobile.retrySplitChildYunxiao":       true,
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
	"mobile.toggleStarTask":           true,
	"mobile.searchLinkableContexts":   true,
	"mobile.linkContextToTask":        true,
	"mobile.resolveLinkedContext":     true,
	"mobile.getLinkedContextDetail":   true,
	"mobile.feedLinkedContextToAgent": true,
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
	"mobile.renameSyncMember":         true,
	"mobile.setSyncPreferredExecHost": true,
	"setSyncPreferredExecHost":        true,
	"mobile.setSyncExecPolicy":        true,
	"setSyncExecPolicy":               true,
}

// desktopPeerExtraActions defines additional RPC actions permitted ONLY for authorized same-space
// desktop peers (role == "desktop_peer"). High-risk desktop actions (saveSettings, confirmQuit,
// relaunchElevated, installOrUpdateStation, deleteTasks, etc.) remain strictly forbidden for ALL roles.
var desktopPeerExtraActions = map[string]bool{
	"peer.pushHotOps":              true,
	"peer.handoffPrepare":          true,
	"peer.fetchWorkspaceDelta":     true,
	"peer.relayMobileAlert":        true,
	"peer.syncMobilePush":          true,
	"peer.listMobilePush":          true,
	"peer.getTaskFileDiff":         true,
	"peer.refreshTaskGitChanges":   true,
	"peer.previewAgentRollback":    true,
	"peer.rollbackAgentChanges":    true,
	"peer.runCrossReview":          true,
	"peer.sendLineReviewFeedback":  true,
	"peer.getTaskDevOpsStatus":     true,
	"peer.stageTaskRelease":        true,
	"peer.generateReviewChecklist": true,
	"peer.previewSourceMedia":      true,
	"peer.runAutomationNow":        true,
	"peer.stopCodeReview":          true,
	"peer.sendQueuedMessageNow":    true,
	"peer.removeQueuedMessage":     true,
	"peer.updateQueuedMessage":     true,
	"peer.reorderQueuedMessages":   true,
	"peer.attachBytes":             true,
	"peer.updateTaskRunConfig":     true,
	"peer.appendSubtasks":          true,
	"peer.removeSubtask":           true,
	"peer.previewLocalFile":        true,
	"peer.previewLocalImage":       true,
	"peer.previewInlineImage":      true,
	"peer.getTaskScreen":           true,
	"peer.runReleaseAutoRegression":  true,
	"peer.createReleaseDeployTask":   true,
	"peer.resumeReleaseDeploy":       true,
	"peer.createReleaseRollback":     true,
	"peer.getChatSession":            true,
	"peer.sendChatMessage":           true,
	"peer.stopChatTurn":              true,
	"peer.regenerateChatMessage":     true,
	"peer.editAndResendChatMessage":  true,
	"peer.generateChatTitle":         true,
	"peer.updateChatQueuedMessage":   true,
	"peer.removeChatQueuedMessage":   true,
	"peer.reorderChatQueuedMessages": true,
	"peer.clearChatQueuedMessages":   true,
	"peer.sendChatQueuedMessageNow":  true,
	"peer.syncDesktopSession":        true,
	"peer.triggerSelfUpdate":       true,
	"peer.getSelfUpdateStatus":     true,
	"peer.syncSourceUpdate":        true,
	"peer.removeAttachment":        true,
	"peer.loadTerminalHistory":     true,
	"peer.resetTaskToInbox":        true,
	"peer.shelveTask":              true,
	"peer.compactSnapshot":         true,
}

// IsMobileActionAllowed reports whether an action is inside the strict positive mobile RPC allowlist.
func IsMobileActionAllowed(action string) bool {
	return mobileAllowedActions[strings.TrimSpace(action)]
}

// IsPeerActionAllowed reports whether an action is allowed for a given Connect peer role
// ("mobile" vs "desktop_peer"). All "peer.*" actions are strictly restricted to desktop_peer.
func IsPeerActionAllowed(role, action string) bool {
	act := strings.TrimSpace(action)
	if strings.HasPrefix(act, "peer.") {
		return normalizePeerRole(role) == PeerRoleDesktopPeer && desktopPeerExtraActions[act]
	}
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
	Starred         bool              `json:"starred,omitempty"`
	LinkedCount     int               `json:"linkedCount,omitempty"`
	PendingLinked   int               `json:"pendingLinkedCount,omitempty"`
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
	HandedOffTo       string            `json:"handedOffTo,omitempty"`
	HandedOffAt       *time.Time        `json:"handedOffAt,omitempty"`
	ParentBatchID     string            `json:"parentBatchId,omitempty"`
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
	Online               bool                          `json:"online"`
	ConnectEnabled       *bool                         `json:"connectEnabled,omitempty"`
	MobileConnectEnabled *bool                         `json:"mobileConnectEnabled,omitempty"`
	ActiveRuns           int                           `json:"activeRuns"`
	MaxConcurrency int                           `json:"maxConcurrency,omitempty"`
	ReadyStations  []domain.SyncPeerStation      `json:"readyStations,omitempty"`
	RepoEntries    []domain.SyncPeerRepo         `json:"repoEntries,omitempty"`
	Routes         []connectproto.RouteCandidate `json:"routes,omitempty"`
	LastHeartbeat  time.Time                     `json:"lastHeartbeat,omitempty"`
}

// MobileSyncSpaceInfo describes the distributed Sync Space exposed to paired mobile clients.
type MobileSyncSpaceInfo struct {
	SpaceID                 string                   `json:"spaceId"`
	GroupEpoch              int                      `json:"groupEpoch"`
	MailboxKind             string                   `json:"mailboxKind"`
	RelayURL                string                   `json:"relayUrl,omitempty"`
	PreferredExecHostID     string                   `json:"preferredExecHostId,omitempty"`
	PreferredExecHostOnline bool                     `json:"preferredExecHostOnline,omitempty"`
	ExecMode                string                   `json:"execMode,omitempty"`
	ExecHostOrder           []string                 `json:"execHostOrder,omitempty"`
	ActiveExecHostID        string                   `json:"activeExecHostId,omitempty"`
	Peers                   []MobileSyncPeerInfo     `json:"peers"`
	Members                 []domain.SyncGroupMember `json:"members,omitempty"`
	MemberAliases           map[string]string        `json:"memberAliases,omitempty"`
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
	CalendarHolidays    map[string]string              `json:"calendarHolidays,omitempty"`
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

	ctx = WithIncomingConnectRPC(ctx)
	if normalizePeerRole(role) == PeerRoleDesktopPeer {
		ctx = WithIncomingPeerRPC(ctx)
	}

	// 5-minute write idempotency deduplication keyed by (devicePubKey, action, clientRequestId)
	if reqID := strings.TrimSpace(req.ClientRequestID); reqID != "" {
		if cached, hit := m.getIdempotentResp(devicePubKey, action, reqID); hit {
			return cached
		}
		payload := req.Payload
		if action == "mobile.createTask" {
			payload = injectCreateTaskSyncKeyFromReqID(payload, reqID)
		}
		resp := m.dispatchMobileAction(ctx, devicePubKey, action, payload)
		if resp.OK {
			m.putIdempotentResp(devicePubKey, action, reqID, resp)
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
	case "mobile.getTaskDetail", "mobile.getTaskScreen", "peer.getTaskScreen":
		desktopAct := "getTaskDetail"
		if action == "mobile.getTaskScreen" || action == "peer.getTaskScreen" {
			desktopAct = "getTaskScreen"
		}
		return m.forwardDesktopRPC(ctx, desktopAct, m.rewritePayloadTaskIDBySyncKey(ctx, raw), false)
	case "mobile.sendTerminalInput":
		return m.forwardDesktopRPC(ctx, "sendTerminalInput", m.rewritePayloadTaskIDBySyncKey(ctx, raw), false)
	case "mobile.previewLocalFile", "mobile.previewLocalImage", "mobile.previewInlineImage", "mobile.previewSourceMedia",
		"peer.previewLocalFile", "peer.previewLocalImage", "peer.previewInlineImage", "peer.previewSourceMedia":
		desktopAct := strings.TrimPrefix(strings.TrimPrefix(action, "mobile."), "peer.")
		raw = m.rewritePayloadTaskIDBySyncKey(ctx, raw)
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
			if isPreviewPayloadOversized(resp.Data, 2_800_000) {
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
		"mobile.linkCodeReviewTask", "mobile.generateCodeReviewBrief",
		"mobile.submitCodeReview", "mobile.dismissCodeReview", "mobile.deleteCodeReview",
		"mobile.addCodeReviewRule", "mobile.listCodeupRepos":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		resp := m.forwardDesktopRPC(ctx, desktopAct, raw, false)
		if resp.OK && desktopAct != "getCodeReview" && desktopAct != "getCodeReviewFileDiff" && isMobileLeanListRequest(raw) {
			resp.Data = projectLeanCodeReviewListResult(resp.Data)
		}
		return resp
	case "mobile.prepareTaskSplit", "mobile.splitTaskProposal", "mobile.adviseCheckpoint",
		"mobile.listSplitJobs", "mobile.getSplitJob", "mobile.startSplitJob", "mobile.batchStartSplitJobs",
		"mobile.cancelSplitJob", "mobile.retrySplitJob", "mobile.dismissSplitJob",
		"mobile.clearFinishedSplitJobs", "mobile.updateSplitJobDraft", "mobile.applySplitJob":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, m.rewritePayloadTaskIDBySyncKey(ctx, raw), false)
	case "mobile.saveAutomation", "mobile.deleteAutomation", "mobile.toggleAutomation",
		"mobile.runAutomationNow", "mobile.listAutomationRuns", "mobile.clearAutomationRuns":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, m.rewritePayloadAutomationIDBySyncKey(ctx, raw), false)
	case "mobile.listAutomations", "mobile.listAutomationTemplates",
		"mobile.deleteAutomationRun",
		"mobile.testAutomationCallback", "mobile.generateAutomationDraft", "mobile.cancelAutomationDraft",
		"mobile.listChatSessions", "mobile.createChatSession", "mobile.searchChatRefs":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, raw, false)
	case "mobile.getChatSession", "mobile.updateChatSession", "mobile.deleteChatSession",
		"mobile.stopChatTurn", "mobile.regenerateChatMessage", "mobile.editAndResendChatMessage",
		"mobile.updateChatQueuedMessage", "mobile.removeChatQueuedMessage", "mobile.reorderChatQueuedMessages",
		"mobile.clearChatQueuedMessages", "mobile.sendChatQueuedMessageNow", "mobile.convertChatToTask":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, m.rewritePayloadChatSessionIDBySyncKey(ctx, raw), false)
	case "mobile.sendChatMessage":
		return m.handleMobileSendChatMessage(ctx, raw)
	case "mobile.fetchTaskMeta", "mobile.getDingTalkReplyContext", "mobile.polishDingTalkReply":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, m.rewritePayloadTaskIDBySyncKey(ctx, raw), false)
	case "mobile.parseQuickCapture",
		"mobile.listDingTalkDirectory",
		"mobile.listDingTalkGroupMembers", "mobile.searchDingTalkGroups",
		"mobile.getDingTalkVoiceProfile", "mobile.learnDingTalkVoice":
		desktopAct := strings.TrimPrefix(action, "mobile.")
		return m.forwardDesktopRPC(ctx, desktopAct, raw, false)
	case "mobile.sendDingTalkReply":
		return m.handleMobileSendDingTalkReply(ctx, raw)
	case "mobile.testNotification":
		return m.forwardDesktopRPC(ctx, "testConnectNotification", raw, false)
	case "mobile.getSyncSpace":
		return m.handleMobileGetSyncSpace(ctx)
	case "mobile.renameSyncMember":
		return m.handleMobileRenameSyncMember(ctx, raw)
	case "mobile.setSyncPreferredExecHost", "setSyncPreferredExecHost":
		return m.handleMobileSetSyncPreferredExecHost(ctx, raw)
	case "mobile.setSyncExecPolicy", "setSyncExecPolicy":
		return m.handleMobileSetSyncExecPolicy(ctx, raw)
	case "mobile.handoffTask":
		return m.handleMobileHandoffTask(ctx, raw)
	case "peer.pushHotOps":
		return m.handlePeerPushHotOps(ctx, raw)
	case "peer.handoffPrepare":
		return m.handlePeerHandoffPrepare(ctx, raw)
	case "peer.fetchWorkspaceDelta":
		return m.handlePeerFetchWorkspaceDelta(ctx, raw)
	case "peer.relayMobileAlert":
		return m.handlePeerRelayMobileAlert(ctx, raw)
	case "peer.syncMobilePush":
		return m.handlePeerSyncMobilePush(ctx, raw)
	case "peer.listMobilePush":
		return m.handlePeerListMobilePush(ctx, raw)
	case "peer.getTaskFileDiff", "peer.previewAgentRollback", "peer.generateReviewChecklist",
		"peer.stopCodeReview", "peer.loadTerminalHistory":
		desktopAct := strings.TrimPrefix(action, "peer.")
		return m.forwardDesktopRPC(ctx, desktopAct, m.rewritePayloadTaskIDBySyncKey(ctx, raw), false)
	case "peer.refreshTaskGitChanges", "peer.rollbackAgentChanges", "peer.runCrossReview",
		"peer.sendLineReviewFeedback", "peer.getTaskDevOpsStatus", "peer.stageTaskRelease",
		"peer.sendQueuedMessageNow", "peer.removeQueuedMessage", "peer.updateQueuedMessage",
		"peer.reorderQueuedMessages", "peer.attachBytes", "peer.removeAttachment",
		"peer.updateTaskRunConfig", "peer.appendSubtasks", "peer.removeSubtask",
		"peer.runReleaseAutoRegression", "peer.createReleaseDeployTask", "peer.resumeReleaseDeploy", "peer.createReleaseRollback", "peer.syncDesktopSession",
		"peer.syncSourceUpdate", "peer.resetTaskToInbox", "peer.shelveTask":
		desktopAct := strings.TrimPrefix(action, "peer.")
		return m.forwardDesktopRPC(ctx, desktopAct, m.rewritePayloadTaskIDBySyncKey(ctx, raw), true)
	case "peer.getChatSession", "peer.sendChatMessage", "peer.stopChatTurn",
		"peer.regenerateChatMessage", "peer.editAndResendChatMessage", "peer.generateChatTitle",
		"peer.updateChatQueuedMessage", "peer.removeChatQueuedMessage",
		"peer.reorderChatQueuedMessages", "peer.clearChatQueuedMessages",
		"peer.sendChatQueuedMessageNow":
		desktopAct := strings.TrimPrefix(action, "peer.")
		return m.forwardDesktopRPC(ctx, desktopAct, m.rewritePayloadChatSessionIDBySyncKey(ctx, raw), false)
	case "peer.triggerSelfUpdate":
		return m.forwardDesktopRPC(ctx, "peerTriggerSelfUpdate", raw, false)
	case "peer.getSelfUpdateStatus":
		return m.forwardDesktopRPC(ctx, "peerGetSelfUpdateStatus", raw, false)
	case "peer.runAutomationNow":
		return m.forwardDesktopRPC(ctx, "runAutomationNow", m.rewritePayloadAutomationIDBySyncKey(ctx, raw), false)
	case "peer.compactSnapshot":
		return m.handlePeerCompactSnapshot(ctx, raw)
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
		"mobile.refreshSplitChildren":         "refreshSplitChildren",
		"mobile.syncSplitChildrenFromYunxiao": "syncSplitChildrenFromYunxiao",
		"mobile.retrySplitChildYunxiao":       "retrySplitChildYunxiao",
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
		"mobile.toggleStarTask":         "toggleStarTask",
		"mobile.searchLinkableContexts": "searchLinkableContexts",
		"mobile.linkContextToTask":      "linkContextToTask",
		"mobile.resolveLinkedContext":   "resolveLinkedContext",
		"mobile.getLinkedContextDetail": "getLinkedContextDetail",
		"mobile.feedLinkedContextToAgent": "feedLinkedContextToAgent",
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
	return m.forwardDesktopRPC(ctx, target, m.rewritePayloadTaskIDBySyncKey(ctx, raw), true)
}

// isPreviewPayloadOversized avoids double json.Marshal on multi-MB base64 dataUrl preview responses
// by inspecting string payload lengths directly when the response is a map.
func isPreviewPayloadOversized(data any, maxBytes int) bool {
	if data == nil {
		return false
	}
	switch v := data.(type) {
	case map[string]any:
		totalStrings := 0
		hasDataURL := false
		for k, val := range v {
			if s, ok := val.(string); ok {
				if k == "dataUrl" {
					hasDataURL = true
				}
				totalStrings += len(s)
				if totalStrings > maxBytes {
					return true
				}
			}
		}
		if hasDataURL && totalStrings <= maxBytes-16384 {
			return false
		}
	case map[string]string:
		totalStrings := 0
		for _, s := range v {
			totalStrings += len(s)
			if totalStrings > maxBytes {
				return true
			}
		}
		if totalStrings <= maxBytes-16384 {
			return false
		}
	}
	encoded, err := json.Marshal(data)
	return err == nil && len(encoded) > maxBytes
}

func injectCreateTaskSyncKeyFromReqID(raw json.RawMessage, reqID string) json.RawMessage {
	reqID = strings.TrimSpace(reqID)
	if reqID == "" {
		return raw
	}
	var mp map[string]any
	if len(raw) == 0 {
		mp = map[string]any{}
	} else if err := json.Unmarshal(raw, &mp); err != nil || mp == nil {
		return raw
	}
	if cur, _ := mp["syncKey"].(string); strings.TrimSpace(cur) != "" {
		return raw
	}
	mp["syncKey"] = "local:mob_" + reqID
	if encoded, err := json.Marshal(mp); err == nil {
		return encoded
	}
	return raw
}

func (m *Manager) handleMobileCreateTask(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	if m.rpcFn == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "桌面端 RPC 服务未就绪"}
	}
	var p struct {
		Title           string                   `json:"title"`
		Description     string                   `json:"description"`
		StartAt         string                   `json:"startAt"`
		Due             string                   `json:"due"`
		Priority        int                      `json:"priority"`
		RepoPath        string                   `json:"repoPath"`
		SyncKey         string                   `json:"syncKey"`
		ClientRequestID string                   `json:"clientRequestId"`
		Attachments     []domain.AttachmentInput `json:"attachments"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	syncKey := strings.TrimSpace(p.SyncKey)
	if syncKey == "" && strings.TrimSpace(p.ClientRequestID) != "" {
		syncKey = "local:mob_" + strings.TrimSpace(p.ClientRequestID)
		raw = injectCreateTaskSyncKeyFromReqID(raw, p.ClientRequestID)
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
	if syncKey == "" {
		if m.store != nil {
			if lightTasks, lErr := m.store.ListTasksLight(ctx); lErr == nil {
				beforeIDs = make(map[string]bool, len(lightTasks))
				for _, tk := range lightTasks {
					beforeIDs[tk.ID] = true
				}
			}
		} else if m.snapFn != nil {
			if snap0, err := m.snapFn(ctx); err == nil {
				beforeIDs = make(map[string]bool, len(snap0.Tasks))
				for _, tk := range snap0.Tasks {
					beforeIDs[tk.ID] = true
				}
			}
		}
	}
	res, err := m.rpcFn(ctx, "createLocalTask", raw)
	if err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
	}
	// Extract the newly created (or idempotently matched) task ID cleanly without shipping desktop Settings/full Snapshot to mobile!
	createdID := ""
	var createdTask *MobileTaskSummary
	if syncKey != "" && m.store != nil {
		if resolvedID, rErr := m.store.ResolveTaskIDBySyncKey(ctx, syncKey); rErr == nil && strings.TrimSpace(resolvedID) != "" {
			createdID = strings.TrimSpace(resolvedID)
			if tk, gErr := m.store.GetTask(ctx, createdID); gErr == nil && tk != nil {
				s := projectMobileTaskSummary(*tk)
				createdTask = &s
			}
		}
	}
	if createdID == "" {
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
			if id, ok := mp["id"].(string); ok && strings.TrimSpace(id) != "" {
				createdID = strings.TrimSpace(id)
			} else if id, ok := mp["taskId"].(string); ok && strings.TrimSpace(id) != "" {
				createdID = strings.TrimSpace(id)
			}
		}
	}
	return connectproto.MobileRPCResponse{
		OK: true,
		Data: map[string]any{
			"ok":      true,
			"id":      createdID,
			"syncKey": syncKey,
			"task":    createdTask,
		},
	}
}

func (m *Manager) handleMobileDispatchTask(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	if m.rpcFn == nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "桌面端 RPC 服务未就绪"}
	}
	// Accept both canonical DispatchRequest (`taskIds`, `stationId`) and compact mobile/peer shorthand (`taskId`, `syncKey`, `station`).
	var p struct {
		TaskID            string                `json:"taskId"`
		TaskIDs           []string              `json:"taskIds"`
		SyncKey           string                `json:"syncKey"`
		SyncKeys          []string              `json:"syncKeys"`
		Station           string                `json:"station"`
		StationID         domain.StationID      `json:"stationId"`
		Strategy          string                `json:"strategy"`
		SubAgent          string                `json:"subAgent"`
		Model             string                `json:"model"`
		Effort            string                `json:"effort"`
		Mode              domain.PermissionMode `json:"mode"`
		Sandbox           string                `json:"sandbox"`
		RepoPath          string                `json:"repoPath"`
		RepoCanonicalID   string                `json:"repoCanonicalId"`
		IsCodeTask        *bool                 `json:"isCodeTask"`
		UseWorktree       bool                  `json:"useWorktree"`
		ExtraNotes        string                `json:"extraNotes"`
		ReplaceExtraNotes bool                  `json:"replaceExtraNotes"`
		AttachmentIDs     []string              `json:"attachmentIds"`
		DependsOnTaskID   string                `json:"dependsOnTaskId"`
		DependsOnSyncKey  string                `json:"dependsOnSyncKey"`
		AutoDispatchOnDep bool                  `json:"autoDispatchOnDep"`
		AutoCrossReview   bool                  `json:"autoCrossReview"`
		ReferenceTaskIDs  []string              `json:"referenceTaskIds"`
		ReferenceSyncKeys []string              `json:"referenceSyncKeys"`
		TargetHostID      string                `json:"targetHostId"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	ids := append([]string(nil), p.TaskIDs...)
	if len(ids) == 0 && strings.TrimSpace(p.TaskID) != "" {
		ids = []string{strings.TrimSpace(p.TaskID)}
	}
	if len(ids) == 0 && len(p.SyncKeys) > 0 {
		for _, sk := range p.SyncKeys {
			if resolved := m.resolveTaskIDFromPayload(ctx, "", sk); resolved != "" {
				ids = append(ids, resolved)
			}
		}
	} else if len(ids) == 0 && strings.TrimSpace(p.SyncKey) != "" {
		if resolved := m.resolveTaskIDFromPayload(ctx, "", p.SyncKey); resolved != "" {
			ids = []string{resolved}
		}
	} else if len(ids) > 0 {
		for i, id := range ids {
			sk := ""
			if i < len(p.SyncKeys) {
				sk = p.SyncKeys[i]
			} else if len(ids) == 1 {
				sk = p.SyncKey
			}
			if resolved := m.resolveTaskIDFromPayload(ctx, id, sk); resolved != "" {
				ids[i] = resolved
			}
		}
	}
	stID := p.StationID
	if stID == "" && strings.TrimSpace(p.Station) != "" {
		stID = domain.StationID(strings.TrimSpace(p.Station))
	}
	if stID == "" && len(ids) == 1 && m.store != nil {
		if tk, err := m.store.GetTaskMeta(ctx, ids[0]); err == nil && tk != nil && tk.StationID != "" {
			stID = tk.StationID
		}
	}
	if len(ids) == 0 || stID == "" {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: "缺少 taskIds 或 stationId"}
	}
	strategy := strings.TrimSpace(p.Strategy)
	if strategy == "" {
		strategy = "single"
	}
	cleanRepoPath := strings.TrimSpace(p.RepoPath)
	isCodeTask := (cleanRepoPath != "" && cleanRepoPath != "__noncode__") || strings.TrimSpace(p.RepoCanonicalID) != ""
	if p.IsCodeTask != nil {
		isCodeTask = *p.IsCodeTask
	}
	useWorktree := p.UseWorktree
	// When dispatching directly to an existing non-Git local folder (e.g. multi-repo root D:\赢他科技),
	// automatically disable git worktree isolation so mobile/remote dispatches run smoothly in-place
	// instead of failing with "所选路径不是有效的 Git 仓库".
	if cleanRepoPath != "" && cleanRepoPath != "__noncode__" && strings.TrimSpace(p.RepoCanonicalID) == "" {
		if fi, stErr := os.Stat(cleanRepoPath); stErr == nil && fi.IsDir() {
			if _, gitErr := os.Stat(filepath.Join(cleanRepoPath, ".git")); gitErr != nil {
				isCodeTask = false
				useWorktree = false
			}
		}
	}
	resolvedDepID := strings.TrimSpace(p.DependsOnTaskID)
	if resolvedDepID != "" || strings.TrimSpace(p.DependsOnSyncKey) != "" {
		resolvedDepID = m.resolveTaskIDFromPayload(ctx, resolvedDepID, p.DependsOnSyncKey)
	}
	var resolvedRefIDs []string
	if len(p.ReferenceTaskIDs) > 0 || len(p.ReferenceSyncKeys) > 0 {
		maxLen := len(p.ReferenceTaskIDs)
		if len(p.ReferenceSyncKeys) > maxLen {
			maxLen = len(p.ReferenceSyncKeys)
		}
		for i := 0; i < maxLen; i++ {
			rid := ""
			if i < len(p.ReferenceTaskIDs) {
				rid = p.ReferenceTaskIDs[i]
			}
			rsk := ""
			if i < len(p.ReferenceSyncKeys) {
				rsk = p.ReferenceSyncKeys[i]
			}
			if res := m.resolveTaskIDFromPayload(ctx, rid, rsk); res != "" {
				resolvedRefIDs = append(resolvedRefIDs, res)
			}
		}
	}
	dispatchReq := domain.DispatchRequest{
		TaskIDs:           ids,
		StationID:         stID,
		Strategy:          strategy,
		RepoPath:          cleanRepoPath,
		RepoCanonicalID:   strings.TrimSpace(p.RepoCanonicalID),
		IsCodeTask:        isCodeTask,
		PermissionMode:    p.Mode,
		SubAgent:          strings.TrimSpace(p.SubAgent),
		Model:             strings.TrimSpace(p.Model),
		Effort:            strings.TrimSpace(p.Effort),
		Sandbox:           strings.TrimSpace(p.Sandbox),
		UseWorktree:       useWorktree,
		ExtraNotes:        strings.TrimSpace(p.ExtraNotes),
		ReplaceExtraNotes: p.ReplaceExtraNotes,
		AttachmentIDs:     p.AttachmentIDs,
		DependsOnTaskID:   resolvedDepID,
		AutoDispatchOnDep: p.AutoDispatchOnDep,
		AutoCrossReview:   p.AutoCrossReview,
		ReferenceTaskIDs:  resolvedRefIDs,
		TargetHostID:      strings.TrimSpace(p.TargetHostID),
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
	raw = m.rewritePayloadTaskIDBySyncKey(ctx, raw)
	var req domain.DingTalkReplyRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	if len(req.Attachments) > 5 {
		return connectproto.MobileRPCResponse{OK: false, Code: "invalid_attachment", Error: "移动端钉钉回复最多附带 5 个图片附件"}
	}
	for _, att := range req.Attachments {
		if strings.TrimSpace(att.Path) != "" {
			return connectproto.MobileRPCResponse{OK: false, Code: "invalid_attachment", Error: "移动端钉钉回复不允许指定桌面端本地文件路径"}
		}
		if strings.TrimSpace(att.DataBase64) == "" {
			return connectproto.MobileRPCResponse{OK: false, Code: "invalid_attachment", Error: "移动端钉钉回复附件缺少图片内容"}
		}
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(att.MimeType)), "image/") {
			return connectproto.MobileRPCResponse{OK: false, Code: "invalid_mime", Error: "移动端钉钉回复仅支持上传图片附件"}
		}
		if len(att.DataBase64) > maxMobileImageBytes*4/3+1024 {
			return connectproto.MobileRPCResponse{OK: false, Code: "payload_too_large", Error: "单张图片超过 2MB 限制"}
		}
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
	raw = m.rewritePayloadTaskIDBySyncKey(ctx, raw)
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
	raw = m.rewritePayloadChatSessionIDBySyncKey(ctx, raw)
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

// isMobileLeanListRequest checks whether the mobile client explicitly opted into
// lean list projection (e.g. `{"lean": true}`), keeping older mobile clients 100% compatible.
func isMobileLeanListRequest(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var p struct {
		Lean bool `json:"lean"`
	}
	return json.Unmarshal(raw, &p) == nil && p.Lean
}

// projectLeanCodeReviewListResult strips heavy detail-only fields (Files, History, Description,
// ChangeBrief, DiffPreview, and verbose finding bodies) from the `items` slice in list responses,
// shrinking ~2MB payloads to ~80KB for fast pure-JS mobile E2EE decryption while leaving any
// single `item` detail object untouched.
func projectLeanCodeReviewListResult(data any) any {
	mp, ok := data.(map[string]any)
	if !ok || mp == nil {
		return data
	}
	rawItems, hasItems := mp["items"]
	if !hasItems || rawItems == nil {
		return data
	}
	items, ok := rawItems.([]domain.CodeReviewItem)
	if !ok || len(items) == 0 {
		return data
	}
	lean := make([]domain.CodeReviewItem, len(items))
	for i, it := range items {
		it.DiffPreview = ""
		it.Files = nil
		it.History = nil
		it.Description = ""
		it.ChangeBrief = ""
		if len([]rune(it.Summary)) > 280 {
			it.Summary = string([]rune(it.Summary)[:280]) + "…"
		}
		if len(it.Findings) > 0 {
			slimFindings := make([]domain.CodeReviewFinding, len(it.Findings))
			for j, f := range it.Findings {
				slimFindings[j] = domain.CodeReviewFinding{
					ID:        f.ID,
					Severity:  f.Severity,
					Included:  f.Included,
					Published: f.Published,
					IsDraft:   f.IsDraft,
				}
			}
			it.Findings = slimFindings
		}
		lean[i] = it
	}
	out := make(map[string]any, len(mp))
	for k, v := range mp {
		out[k] = v
	}
	out["items"] = lean
	return out
}

func isAuthGatedPreviewURL(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return false
	}
	return strings.Contains(low, "devops.aliyun.com") ||
		strings.Contains(low, "fileidentifier=") ||
		strings.Contains(low, "dida365.com") ||
		strings.Contains(low, "ticktick.com") ||
		strings.Contains(low, "dingtalk.com")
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
	// Terminal history tasks (done/cancelled/failed/archived) never display description or
	// attachments in mobile list or home widgets; mobile opens full details via getTaskDetail.
	// Skipping them shrinks ~500-task list payloads by ~65-75% for fast pure-JS E2EE decrypt.
	isTerminal := t.Status == domain.StatusDone ||
		t.Status == domain.StatusCancelled ||
		t.Status == domain.StatusFailed ||
		t.Status == domain.StatusArchived
	var desc string
	var widgetAtts []MobileWidgetAttachment
	if !isTerminal {
		desc = strings.TrimSpace(t.Description)
		if len([]rune(desc)) > 1500 {
			desc = string([]rune(desc)[:1500]) + "…"
		}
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
			if previewURL == "" && strings.HasPrefix(strings.ToLower(sm.RemoteURL), "http") && kind == "image" && !isAuthGatedPreviewURL(sm.RemoteURL) {
				previewURL = strings.TrimSpace(sm.RemoteURL)
			}
			// Keep list summary payload lean: omit large inline data: base64 previews (>16KB);
			// mobile fetches full media on demand via mobile.previewSourceMedia.
			if strings.HasPrefix(strings.ToLower(previewURL), "data:") && len(previewURL) > 16*1024 {
				previewURL = ""
			} else if len(previewURL) > 180000 {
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
	}
	handedOffTo := strings.TrimSpace(t.HandedOffTo)
	if handedOffTo == "" && strings.Contains(t.SourceUpdateMsg, "已转派给「") {
		if idx := strings.Index(t.SourceUpdateMsg, "已转派给「"); idx >= 0 {
			rest := t.SourceUpdateMsg[idx+len("已转派给「"):]
			if end := strings.Index(rest, "」"); end > 0 {
				handedOffTo = strings.TrimSpace(rest[:end])
			}
		}
	}
	linkedCnt := 0
	pendingLinkedCnt := 0
	for _, lc := range t.LinkedContexts {
		switch lc.State {
		case "confirmed":
			linkedCnt++
		case "suggested":
			pendingLinkedCnt++
		}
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
		Starred:         t.Starred,
		LinkedCount:     linkedCnt,
		PendingLinked:   pendingLinkedCnt,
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
		HandedOffTo:     handedOffTo,
		HandedOffAt:     t.HandedOffAt,
		ParentBatchID:   strings.TrimSpace(t.ParentBatchID),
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
	m.mu.RLock()
	metaFn := m.bootstrapMetaFn
	hostID := m.hostID
	hostName := m.hostName
	m.mu.RUnlock()

	var (
		settings        domain.AppSettings
		rawStations     []domain.StationProbe
		codeReviewStats *domain.CodeReviewSummaryStats
		yunxiaoUserID   string
		yunxiaoUserName string
		dwsStatus       *domain.DWSStatus
	)
	if metaFn != nil {
		meta, err := metaFn(ctx)
		if err != nil {
			return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
		}
		if meta.HasSettings {
			settings = meta.Settings
		} else if m.store != nil {
			loaded, sErr := m.store.LoadSettings(ctx)
			if sErr != nil {
				return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: sErr.Error()}
			}
			settings = loaded
		}
		rawStations = meta.Stations
		codeReviewStats = meta.CodeReviewStats
		yunxiaoUserID = meta.YunxiaoUserID
		yunxiaoUserName = meta.YunxiaoUserName
		dwsStatus = meta.DWSStatus
	} else {
		if m.snapFn == nil {
			return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "桌面快照服务未就绪"}
		}
		snap, err := m.snapFn(ctx)
		if err != nil {
			return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
		}
		settings = snap.Settings
		rawStations = snap.Stations
		codeReviewStats = snap.CodeReviewStats
		yunxiaoUserID = snap.YunxiaoUserID
		yunxiaoUserName = snap.YunxiaoUserName
		dwsStatus = snap.DWSStatus
	}

	stations := make([]MobileStationOption, 0, len(rawStations))
	selfPeerStations := make([]domain.SyncPeerStation, 0, len(rawStations))
	for _, st := range rawStations {
		defModel := ""
		if ov, ok := settings.StationOverrides[st.ID]; ok {
			defModel = ov.DefaultModel
		}
		var subAgentIDs []string
		for _, sa := range st.SubAgents {
			if id := strings.TrimSpace(sa.ID); id != "" {
				subAgentIDs = append(subAgentIDs, id)
			}
		}
		selfPeerStations = append(selfPeerStations, domain.SyncPeerStation{
			ID:           st.ID,
			Name:         st.Name,
			Ready:        st.Ready,
			DefaultModel: strings.TrimSpace(defModel),
			SubAgents:    subAgentIDs,
		})
		if !st.Ready {
			continue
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

	dwsReady := false
	dwsReason := ""
	if dwsStatus != nil {
		dwsReady = dwsStatus.Ready
		dwsReason = dwsStatus.Reason
	}

	calHolidays := m.cachedCalendarHolidays(ctx)

	syncSpace := m.buildMobileSyncSpaceWithSelfStations(ctx, selfPeerStations)
	if syncSpace != nil && len(syncSpace.MemberAliases) > 0 {
		for k, v := range syncSpace.MemberAliases {
			if strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(hostID)) && strings.TrimSpace(v) != "" {
				hostName = strings.TrimSpace(v)
				break
			}
		}
	}

	return connectproto.MobileRPCResponse{
		OK: true,
		Data: MobileBootstrapData{
			HostID:               hostID,
			HostName:             hostName,
			CodeReviewEnabled:    settings.EffectiveFeatures().CodeReview,
			CodeReviewStats:      codeReviewStats,
			DefaultWorkspace:     settings.DefaultWorkspace,
			Repos:                settings.Repos,
			Stations:             stations,
			SplitRoles:           settings.EffectiveSplitRoles(),
			SplitMemberProfiles:  settings.EffectiveSplitMemberProfiles(),
			SplitMaxConcurrency:  settings.SplitMaxConcurrency,
			SplitAmbiguityPolicy: settings.SplitAmbiguityPolicy,
			DingTalkWatchGroups:  settings.DingTalkWatchGroups,
			YunxiaoUserID:        yunxiaoUserID,
			YunxiaoUserName:      yunxiaoUserName,
			DWSReady:             dwsReady,
			DWSReason:            dwsReason,
			SyncSpace:            syncSpace,
			CalendarHolidays:     calHolidays,
			ServerTimeMs:         m.nowMs(),
		},
	}
}

func (m *Manager) cachedCalendarHolidays(ctx context.Context) map[string]string {
	if m.store != nil {
		if rawHol, hErr := m.store.GetKV(ctx, holidays.KVKey); hErr == nil && strings.TrimSpace(rawHol) != "" {
			m.holidaysCacheMu.RLock()
			if m.holidaysRawKV == rawHol && len(m.holidaysParsed) > 0 {
				cached := m.holidaysParsed
				m.holidaysCacheMu.RUnlock()
				return cached
			}
			m.holidaysCacheMu.RUnlock()

			doc := holidays.ParseCacheDocument(rawHol)
			parsed := holidays.EffectiveDays(&doc)
			if len(parsed) > 0 {
				m.holidaysCacheMu.Lock()
				m.holidaysRawKV = rawHol
				m.holidaysParsed = parsed
				m.holidaysCacheMu.Unlock()
				return parsed
			}
		}
	}
	return holidays.BuiltinStatutoryDays()
}

func (m *Manager) handleMobileListTasks(ctx context.Context) connectproto.MobileRPCResponse {
	type mobileTaskLister interface {
		ListTasksForMobile(ctx context.Context) ([]domain.Task, error)
	}
	m.mu.RLock()
	metaFn := m.bootstrapMetaFn
	m.mu.RUnlock()

	var (
		tasks           []domain.Task
		codeReviewStats *domain.CodeReviewSummaryStats
		err             error
	)
	if lister, ok := any(m.store).(mobileTaskLister); ok && m.store != nil && (metaFn != nil || m.snapFn == nil) {
		tasks, err = lister.ListTasksForMobile(ctx)
		if err != nil {
			return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
		}
		if metaFn != nil {
			if meta, mErr := metaFn(ctx); mErr == nil {
				codeReviewStats = meta.CodeReviewStats
			}
		}
	} else {
		if m.snapFn == nil {
			return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "桌面快照服务未就绪"}
		}
		snap, sErr := m.snapFn(ctx)
		if sErr != nil {
			return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: sErr.Error()}
		}
		tasks = snap.Tasks
		codeReviewStats = snap.CodeReviewStats
	}

	splitChildLocalIDs := make(map[string]bool)
	splitChildYxIDs := make(map[string]bool)
	for _, t := range tasks {
		for _, ch := range t.SplitChildren {
			if id := strings.TrimSpace(ch.LocalTaskID); id != "" {
				splitChildLocalIDs[id] = true
			}
			if yxID := strings.TrimSpace(ch.YunxiaoID); yxID != "" {
				splitChildYxIDs[yxID] = true
			}
		}
	}
	items := make([]MobileTaskSummary, 0, len(tasks))
	for _, t := range tasks {
		if t.ManuallyArchived && !t.Starred {
			continue
		}
		sm := projectMobileTaskSummary(t)
		if t.Status == domain.StatusArchived && !t.Starred && (sm.HandedOffTo == "" || sm.ParentBatchID != "") {
			continue
		}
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
			"codeReviewStats": codeReviewStats,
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
	dev.Role = PeerRoleMobile
	if strings.TrimSpace(dev.SpaceID) == "" {
		if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
			dev.SpaceID = strings.TrimSpace(coord.SpaceID())
		}
	}
	if err := m.store.UpsertPairedMobileDevice(ctx, *dev); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "store_error", Error: err.Error()}
	}
	savedDev := *dev
	go m.BroadcastMobilePushToPeers(context.Background(), savedDev)
	return connectproto.MobileRPCResponse{OK: true, Data: map[string]any{"ok": true}}
}

var ErrForbiddenMobileAction = errors.New("forbidden mobile rpc action")

func (m *Manager) buildMobileSyncSpace(ctx context.Context) *MobileSyncSpaceInfo {
	return m.buildMobileSyncSpaceWithSelfStations(ctx, nil)
}

func (m *Manager) buildMobileSyncSpaceWithSelfStations(ctx context.Context, selfStations []domain.SyncPeerStation) *MobileSyncSpaceInfo {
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
	fallbackSelfHostName := strings.TrimSpace(m.hostName)
	var selfPubB64 string
	if len(m.hostPub) > 0 {
		selfPubB64 = connectproto.EncodeB64(m.hostPub)
	}
	relayURL := strings.TrimSpace(m.relayURL)
	metaFn := m.bootstrapMetaFn
	m.mu.RUnlock()

	if selfHostID == "" {
		selfHostID = strings.TrimSpace(coord.SelfHostID())
	}
	selfHostName := strings.TrimSpace(st.HostName)
	if selfHostName == "" {
		selfHostName = strings.TrimSpace(coord.SelfHostName())
	}
	if selfHostName == "" {
		selfHostName = fallbackSelfHostName
	}
	var loadedCfg domain.AppSettings
	hasCfg := false
	if m.store != nil {
		if cfg, err := m.store.LoadSettings(ctx); err == nil {
			loadedCfg = cfg
			hasCfg = true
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
			HostName:   fallbackName(mem.CustomName, fallbackName(mem.HostName, hid)),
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
		ent.MobileConnectEnabled = p.MobileConnectEnabled
		ent.ActiveRuns = p.ActiveRuns
		ent.MaxConcurrency = p.MaxConcurrency
		if len(p.ReadyStations) > 0 {
			ent.ReadyStations = append([]domain.SyncPeerStation(nil), p.ReadyStations...)
		}
		if len(p.RepoEntries) > 0 {
			ent.RepoEntries = append([]domain.SyncPeerRepo(nil), p.RepoEntries...)
		}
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
		if strings.TrimSpace(selfHostName) != "" {
			ent.HostName = strings.TrimSpace(selfHostName)
		} else if ent.HostName == "" {
			ent.HostName = fallbackName(selfHostName, selfHostID)
		}
		if ent.HostPubKey == "" {
			ent.HostPubKey = selfPubB64
		}
		ent.Online = true
		selfConnOn := true
		ent.ConnectEnabled = &selfConnOn
		ent.MobileConnectEnabled = &selfConnOn
		if ent.MaxConcurrency <= 0 {
			if hasCfg && loadedCfg.MaxConcurrency > 0 {
				ent.MaxConcurrency = loadedCfg.MaxConcurrency
			} else {
				ent.MaxConcurrency = 4
			}
		}
		if len(ent.ReadyStations) == 0 {
			if len(selfStations) > 0 {
				ent.ReadyStations = append([]domain.SyncPeerStation(nil), selfStations...)
			} else if metaFn != nil {
				if meta, err := metaFn(ctx); err == nil && len(meta.Stations) > 0 {
					cfgRef := loadedCfg
					if meta.HasSettings {
						cfgRef = meta.Settings
					}
					stList := make([]domain.SyncPeerStation, 0, len(meta.Stations))
					for _, sp := range meta.Stations {
						defModel := ""
						if ov, ok := cfgRef.StationOverrides[sp.ID]; ok {
							defModel = strings.TrimSpace(ov.DefaultModel)
						}
						var saIDs []string
						for _, sa := range sp.SubAgents {
							if id := strings.TrimSpace(sa.ID); id != "" {
								saIDs = append(saIDs, id)
							}
						}
						stList = append(stList, domain.SyncPeerStation{
							ID:           sp.ID,
							Name:         sp.Name,
							Ready:        sp.Ready,
							DefaultModel: defModel,
							SubAgents:    saIDs,
						})
					}
					ent.ReadyStations = stList
				}
			}
		}
		if len(ent.RepoEntries) == 0 && m.store != nil {
			if mps, err := m.store.ListLocalRepoMappings(ctx); err == nil && len(mps) > 0 {
				entries := make([]domain.SyncPeerRepo, 0, len(mps))
				for _, mp := range mps {
					cid := strings.TrimSpace(mp.RepoCanonicalID)
					name := strings.TrimSpace(mp.RepoName)
					if cid != "" || name != "" {
						entries = append(entries, domain.SyncPeerRepo{
							CanonicalID: cid,
							Name:        name,
						})
					}
				}
				ent.RepoEntries = entries
			}
		}
		if ent.LastHeartbeat.IsZero() {
			ent.LastHeartbeat = m.nowFn().UTC()
		}
		if len(ent.Routes) == 0 {
			ent.Routes = m.LocalRouteCandidates()
		}
	}

	peers := make([]MobileSyncPeerInfo, 0, len(peerMap))
	for _, ent := range peerMap {
		connectAllowed := (ent.MobileConnectEnabled == nil || *ent.MobileConnectEnabled) &&
			(ent.ConnectEnabled == nil || *ent.ConnectEnabled)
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

	var aliasesCopy map[string]string
	if len(st.MemberAliases) > 0 {
		aliasesCopy = make(map[string]string, len(st.MemberAliases))
		for k, v := range st.MemberAliases {
			aliasesCopy[k] = v
		}
	}
	var membersCopy []domain.SyncGroupMember
	if len(st.Members) > 0 {
		membersCopy = append([]domain.SyncGroupMember(nil), st.Members...)
	}

	var execHostOrderCopy []string
	if len(st.ExecHostOrder) > 0 {
		execHostOrderCopy = append([]string(nil), st.ExecHostOrder...)
	}

	return &MobileSyncSpaceInfo{
		SpaceID:                 strings.TrimSpace(st.SpaceID),
		GroupEpoch:              st.GroupEpoch,
		MailboxKind:             strings.TrimSpace(st.MailboxKind),
		RelayURL:                relayURL,
		PreferredExecHostID:     strings.TrimSpace(st.PreferredExecHostID),
		PreferredExecHostOnline: st.PreferredExecHostOnline,
		ExecMode:                strings.TrimSpace(st.ExecMode),
		ExecHostOrder:           execHostOrderCopy,
		ActiveExecHostID:        strings.TrimSpace(st.ActiveExecHostID),
		Peers:                   peers,
		Members:                 membersCopy,
		MemberAliases:           aliasesCopy,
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

func (m *Manager) handleMobileRenameSyncMember(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	resp := m.forwardDesktopRPC(ctx, "renameSyncMember", raw, true)
	if !resp.OK {
		return resp
	}
	mp, ok := resp.Data.(map[string]any)
	if !ok || mp == nil {
		mp = map[string]any{"ok": true}
	} else {
		cp := make(map[string]any, len(mp)+2)
		for k, v := range mp {
			if k == "snapshot" {
				continue
			}
			cp[k] = v
		}
		mp = cp
	}
	delete(mp, "snapshot")
	mp["ok"] = true
	mp["syncSpace"] = m.buildMobileSyncSpace(ctx)
	resp.Data = mp
	return resp
}

type preferredHostSetter interface {
	SetPreferredExecHost(ctx context.Context, targetHostID string) (*domain.SyncStatus, error)
}

func (m *Manager) handleMobileSetSyncPreferredExecHost(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	var p struct {
		HostID string `json:"hostId"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return connectproto.MobileRPCResponse{
				OK:    false,
				Code:  "bad_request",
				Error: "无效的参数格式：" + err.Error(),
			}
		}
	}
	if coord := m.getSyncCoordinator(); coord != nil {
		if setter, ok := coord.(preferredHostSetter); ok {
			st, err := setter.SetPreferredExecHost(ctx, p.HostID)
			if err != nil {
				return connectproto.MobileRPCResponse{
					OK:    false,
					Code:  "rpc_error",
					Error: err.Error(),
				}
			}
			if m.store != nil {
				go func() {
					pushCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
					defer cancel()
					if pending, pErr := m.store.ListPendingSyncOps(pushCtx, 100); pErr == nil && len(pending) > 0 {
						m.PushHotOpsToPeers(pushCtx, pending)
					}
				}()
			}
			if m.emitFn != nil {
				m.emitFn("state:changed", nil)
			}
			syncSpace := m.buildMobileSyncSpace(ctx)
			prefID := ""
			prefOnline := false
			if st != nil {
				prefID = strings.TrimSpace(st.PreferredExecHostID)
				prefOnline = st.PreferredExecHostOnline
			} else if syncSpace != nil {
				prefID = strings.TrimSpace(syncSpace.PreferredExecHostID)
				prefOnline = syncSpace.PreferredExecHostOnline
			}
			return connectproto.MobileRPCResponse{
				OK: true,
				Data: map[string]any{
					"ok":                      true,
					"status":                  st,
					"preferredExecHostId":     prefID,
					"preferredExecHostOnline": prefOnline,
					"syncSpace":               syncSpace,
				},
			}
		}
	}
	if m.rpcFn != nil {
		resp := m.forwardDesktopRPC(ctx, "setSyncPreferredExecHost", raw, true)
		if !resp.OK {
			return resp
		}
		mp, ok := resp.Data.(map[string]any)
		if !ok || mp == nil {
			mp = map[string]any{"ok": true}
		} else {
			cp := make(map[string]any, len(mp)+4)
			for k, v := range mp {
				if k == "snapshot" {
					continue
				}
				cp[k] = v
			}
			mp = cp
		}
		delete(mp, "snapshot")
		syncSpace := m.buildMobileSyncSpace(ctx)
		prefID := ""
		prefOnline := false
		if syncSpace != nil {
			prefID = strings.TrimSpace(syncSpace.PreferredExecHostID)
			prefOnline = syncSpace.PreferredExecHostOnline
		}
		mp["ok"] = true
		mp["preferredExecHostId"] = prefID
		mp["preferredExecHostOnline"] = prefOnline
		mp["syncSpace"] = syncSpace
		resp.Data = mp
		return resp
	}
	return connectproto.MobileRPCResponse{
		OK:    false,
		Code:  "sync_disabled",
		Error: "当前主机未启用多机同步或暂不支持设置首选执行主机",
	}
}

type execPolicySetter interface {
	SetExecPolicy(ctx context.Context, mode string, hostOrder []string) (*domain.SyncStatus, error)
}

func (m *Manager) handleMobileSetSyncExecPolicy(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	var p struct {
		Mode      string   `json:"mode"`
		HostOrder []string `json:"hostOrder"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return connectproto.MobileRPCResponse{
				OK:    false,
				Code:  "bad_request",
				Error: "无效的参数格式：" + err.Error(),
			}
		}
	}
	if coord := m.getSyncCoordinator(); coord != nil {
		if setter, ok := coord.(execPolicySetter); ok {
			st, err := setter.SetExecPolicy(ctx, p.Mode, p.HostOrder)
			if err != nil {
				return connectproto.MobileRPCResponse{
					OK:    false,
					Code:  "rpc_error",
					Error: err.Error(),
				}
			}
			if m.store != nil {
				go func() {
					pushCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
					defer cancel()
					if pending, pErr := m.store.ListPendingSyncOps(pushCtx, 100); pErr == nil && len(pending) > 0 {
						m.PushHotOpsToPeers(pushCtx, pending)
					}
				}()
			}
			if m.emitFn != nil {
				m.emitFn("state:changed", nil)
			}
			syncSpace := m.buildMobileSyncSpace(ctx)
			prefID := ""
			prefOnline := false
			execMode := ""
			var execHostOrder []string
			activeExecHostID := ""
			if st != nil {
				prefID = strings.TrimSpace(st.PreferredExecHostID)
				prefOnline = st.PreferredExecHostOnline
				execMode = strings.TrimSpace(st.ExecMode)
				if len(st.ExecHostOrder) > 0 {
					execHostOrder = append([]string(nil), st.ExecHostOrder...)
				}
				activeExecHostID = strings.TrimSpace(st.ActiveExecHostID)
			} else if syncSpace != nil {
				prefID = strings.TrimSpace(syncSpace.PreferredExecHostID)
				prefOnline = syncSpace.PreferredExecHostOnline
				execMode = strings.TrimSpace(syncSpace.ExecMode)
				if len(syncSpace.ExecHostOrder) > 0 {
					execHostOrder = append([]string(nil), syncSpace.ExecHostOrder...)
				}
				activeExecHostID = strings.TrimSpace(syncSpace.ActiveExecHostID)
			}
			return connectproto.MobileRPCResponse{
				OK: true,
				Data: map[string]any{
					"ok":                      true,
					"status":                  st,
					"execMode":                execMode,
					"execHostOrder":           execHostOrder,
					"activeExecHostId":        activeExecHostID,
					"preferredExecHostId":     prefID,
					"preferredExecHostOnline": prefOnline,
					"syncSpace":               syncSpace,
				},
			}
		}
	}
	if m.rpcFn != nil {
		resp := m.forwardDesktopRPC(ctx, "setSyncExecPolicy", raw, true)
		if !resp.OK {
			return resp
		}
		mp, ok := resp.Data.(map[string]any)
		if !ok || mp == nil {
			mp = map[string]any{"ok": true}
		} else {
			cp := make(map[string]any, len(mp)+8)
			for k, v := range mp {
				if k == "snapshot" {
					continue
				}
				cp[k] = v
			}
			mp = cp
		}
		delete(mp, "snapshot")
		syncSpace := m.buildMobileSyncSpace(ctx)
		prefID := ""
		prefOnline := false
		execMode := ""
		var execHostOrder []string
		activeExecHostID := ""
		if st, ok := mp["status"].(*domain.SyncStatus); ok && st != nil {
			prefID = strings.TrimSpace(st.PreferredExecHostID)
			prefOnline = st.PreferredExecHostOnline
			execMode = strings.TrimSpace(st.ExecMode)
			if len(st.ExecHostOrder) > 0 {
				execHostOrder = append([]string(nil), st.ExecHostOrder...)
			}
			activeExecHostID = strings.TrimSpace(st.ActiveExecHostID)
		}
		if syncSpace != nil {
			if prefID == "" {
				prefID = strings.TrimSpace(syncSpace.PreferredExecHostID)
				prefOnline = syncSpace.PreferredExecHostOnline
			}
			if execMode == "" {
				execMode = strings.TrimSpace(syncSpace.ExecMode)
			}
			if len(execHostOrder) == 0 && len(syncSpace.ExecHostOrder) > 0 {
				execHostOrder = append([]string(nil), syncSpace.ExecHostOrder...)
			}
			if activeExecHostID == "" {
				activeExecHostID = strings.TrimSpace(syncSpace.ActiveExecHostID)
			}
		}
		mp["ok"] = true
		mp["execMode"] = execMode
		mp["execHostOrder"] = execHostOrder
		mp["activeExecHostId"] = activeExecHostID
		mp["preferredExecHostId"] = prefID
		mp["preferredExecHostOnline"] = prefOnline
		mp["syncSpace"] = syncSpace
		resp.Data = mp
		return resp
	}
	return connectproto.MobileRPCResponse{
		OK:    false,
		Code:  "sync_disabled",
		Error: "当前主机未启用多机同步或暂不支持设置同步执行策略",
	}
}

func (m *Manager) resolveTaskIDFromPayload(ctx context.Context, taskID, syncKey string) string {
	taskID = strings.TrimSpace(taskID)
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" || m.store == nil {
		return taskID
	}
	var localSK string
	if taskID != "" {
		if sk, err := m.store.ResolveSyncKeyByTaskID(ctx, taskID); err == nil {
			localSK = strings.TrimSpace(sk)
			if localSK != "" && strings.EqualFold(localSK, syncKey) {
				return taskID
			}
		}
	}
	if id, err := m.store.ResolveTaskIDBySyncKey(ctx, syncKey); err == nil && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	if taskID != "" && localSK != "" && !strings.EqualFold(localSK, syncKey) {
		// Reject ID collision when the local task explicitly belongs to a different syncKey.
		return ""
	}
	return taskID
}

// rewritePayloadTaskIDBySyncKey resolves cross-host payload task IDs (taskId, deployTaskId,
// subtaskId, subtaskIds, subtaskStatuses, markSourceReleasedIds, addTaskIds) to the local host's
// task IDs via accompanying syncKey fields, rejecting colliding IDs that belong to a different syncKey.
func (m *Manager) rewritePayloadTaskIDBySyncKey(ctx context.Context, raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || m.store == nil {
		return raw
	}
	var mp map[string]any
	if err := json.Unmarshal(raw, &mp); err != nil || mp == nil {
		return raw
	}
	changed := false
	rewriteSingle := func(idField, skField string) {
		tid, _ := mp[idField].(string)
		sk, _ := mp[skField].(string)
		if sk == "" && idField == "deployTaskId" {
			sk, _ = mp["syncKey"].(string)
		}
		if strings.TrimSpace(sk) == "" && strings.TrimSpace(tid) == "" {
			return
		}
		resolved := m.resolveTaskIDFromPayload(ctx, tid, sk)
		if resolved != strings.TrimSpace(tid) {
			mp[idField] = resolved
			changed = true
		}
	}
	rewriteStringSlice := func(idsField, sksField string) {
		rawIDs, ok := mp[idsField].([]any)
		if !ok || len(rawIDs) == 0 {
			return
		}
		rawSKs, _ := mp[sksField].([]any)
		if len(rawSKs) == 0 {
			return
		}
		out := make([]any, len(rawIDs))
		sliceChanged := false
		for i, item := range rawIDs {
			tid, _ := item.(string)
			sk := ""
			if i < len(rawSKs) {
				sk, _ = rawSKs[i].(string)
			}
			resolved := m.resolveTaskIDFromPayload(ctx, tid, sk)
			if resolved != strings.TrimSpace(tid) {
				out[i] = resolved
				sliceChanged = true
			} else {
				out[i] = item
			}
		}
		if sliceChanged {
			mp[idsField] = out
			changed = true
		}
	}

	rewriteSingle("taskId", "syncKey")
	rewriteSingle("deployTaskId", "deployTaskSyncKey")
	rewriteSingle("fromVerifyTaskId", "fromVerifyTaskSyncKey")
	rewriteSingle("subtaskId", "subtaskSyncKey")
	rewriteStringSlice("taskIds", "taskSyncKeys")
	rewriteStringSlice("mergedTaskIds", "mergedTaskSyncKeys")
	rewriteStringSlice("subtaskIds", "subtaskSyncKeys")
	rewriteStringSlice("markSourceReleasedIds", "markSourceReleasedSyncKeys")
	rewriteStringSlice("addTaskIds", "addTaskSyncKeys")

	if rawStatuses, ok := mp["subtaskStatuses"].([]any); ok && len(rawStatuses) > 0 {
		rawSKs, _ := mp["subtaskStatusSyncKeys"].([]any)
		for i, item := range rawStatuses {
			stMap, ok := item.(map[string]any)
			if !ok || stMap == nil {
				continue
			}
			tid, _ := stMap["taskId"].(string)
			sk, _ := stMap["syncKey"].(string)
			if sk == "" && i < len(rawSKs) {
				sk, _ = rawSKs[i].(string)
			}
			if strings.TrimSpace(sk) == "" {
				continue
			}
			resolved := m.resolveTaskIDFromPayload(ctx, tid, sk)
			if resolved != strings.TrimSpace(tid) {
				stMap["taskId"] = resolved
				changed = true
			}
		}
	}

	if !changed {
		return raw
	}
	encoded, err := json.Marshal(mp)
	if err != nil {
		return raw
	}
	return encoded
}

func (m *Manager) resolveChatSessionIDFromPayload(ctx context.Context, sessionID, syncKey string) string {
	sessionID = strings.TrimSpace(sessionID)
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" || m.store == nil {
		return sessionID
	}
	type chatSessionSyncKeyResolver interface {
		ResolveChatSessionIDBySyncKey(ctx context.Context, syncKey string) (string, error)
	}
	if resolver, ok := any(m.store).(chatSessionSyncKeyResolver); ok {
		if id, err := resolver.ResolveChatSessionIDBySyncKey(ctx, syncKey); err == nil && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	}
	if sessions, err := m.store.ListChatSessions(ctx); err == nil {
		for _, cs := range sessions {
			if strings.EqualFold(strings.TrimSpace(cs.SyncKey), syncKey) && strings.TrimSpace(cs.ID) != "" {
				return strings.TrimSpace(cs.ID)
			}
		}
	}
	if sessionID != "" {
		if cs, err := m.store.GetChatSession(ctx, sessionID); err == nil && cs != nil {
			if strings.TrimSpace(cs.SyncKey) != "" && !strings.EqualFold(strings.TrimSpace(cs.SyncKey), syncKey) {
				// Reject ID collision when the local chat session belongs to a different syncKey.
				return ""
			}
			return sessionID
		}
	}
	return sessionID
}

// rewritePayloadChatSessionIDBySyncKey resolves a cross-host chat id / sessionId to this host's local
// ChatSession ID via sessionSyncKey/syncKey when present, clearing colliding foreign IDs that belong
// to an unrelated local chat session.
func (m *Manager) rewritePayloadChatSessionIDBySyncKey(ctx context.Context, raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || m.store == nil {
		return raw
	}
	var mp map[string]any
	if err := json.Unmarshal(raw, &mp); err != nil || mp == nil {
		return raw
	}
	sk, _ := mp["sessionSyncKey"].(string)
	if strings.TrimSpace(sk) == "" {
		sk, _ = mp["syncKey"].(string)
	}
	sk = strings.TrimSpace(sk)
	if sk == "" {
		return raw
	}
	changed := false
	_, hasID := mp["id"]
	_, hasSessionID := mp["sessionId"]
	if hasID {
		rawID, _ := mp["id"].(string)
		resolved := m.resolveChatSessionIDFromPayload(ctx, rawID, sk)
		if resolved != rawID {
			mp["id"] = resolved
			changed = true
		}
	}
	if hasSessionID {
		rawSID, _ := mp["sessionId"].(string)
		resolved := m.resolveChatSessionIDFromPayload(ctx, rawSID, sk)
		if resolved != rawSID {
			mp["sessionId"] = resolved
			changed = true
		}
	}
	if !hasID && !hasSessionID {
		if resolved := m.resolveChatSessionIDFromPayload(ctx, "", sk); resolved != "" {
			mp["sessionId"] = resolved
			changed = true
		}
	}
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(mp)
	if err != nil {
		return raw
	}
	return encoded
}

func (m *Manager) resolveAutomationIDFromPayload(ctx context.Context, ruleID, syncKey string) string {
	ruleID = strings.TrimSpace(ruleID)
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" || m.store == nil {
		return ruleID
	}
	type automationSyncKeyResolver interface {
		ResolveAutomationIDBySyncKey(ctx context.Context, syncKey string) (string, error)
	}
	if resolver, ok := any(m.store).(automationSyncKeyResolver); ok {
		if id, err := resolver.ResolveAutomationIDBySyncKey(ctx, syncKey); err == nil && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	} else if rules, err := m.store.ListAutomations(ctx); err == nil {
		for _, r := range rules {
			if strings.EqualFold(strings.TrimSpace(r.SyncKey), syncKey) && strings.TrimSpace(r.ID) != "" {
				return strings.TrimSpace(r.ID)
			}
		}
	}
	if ruleID != "" {
		if r, err := m.store.GetAutomation(ctx, ruleID); err == nil && r != nil {
			if strings.TrimSpace(r.SyncKey) != "" && !strings.EqualFold(strings.TrimSpace(r.SyncKey), syncKey) {
				// Reject ID collision when the local automation rule explicitly belongs to a different syncKey.
				return ""
			}
			return ruleID
		}
	}
	return ruleID
}

// rewritePayloadAutomationIDBySyncKey resolves a cross-host automation payload's id / automationId
// to the local host's automation rule ID via syncKey when present, rejecting colliding IDs that
// belong to a different syncKey.
func (m *Manager) rewritePayloadAutomationIDBySyncKey(ctx context.Context, raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || m.store == nil {
		return raw
	}
	var mp map[string]any
	if err := json.Unmarshal(raw, &mp); err != nil || mp == nil {
		return raw
	}
	syncKey, _ := mp["syncKey"].(string)
	if strings.TrimSpace(syncKey) == "" {
		syncKey, _ = mp["automationSyncKey"].(string)
	}
	changed := false
	if _, hasID := mp["id"]; hasID || (strings.TrimSpace(syncKey) != "" && mp["automationId"] == nil) {
		ruleID, _ := mp["id"].(string)
		if strings.TrimSpace(syncKey) != "" || strings.TrimSpace(ruleID) != "" {
			resolved := m.resolveAutomationIDFromPayload(ctx, ruleID, syncKey)
			if resolved != strings.TrimSpace(ruleID) {
				mp["id"] = resolved
				changed = true
			}
		}
	}
	if _, hasAutoID := mp["automationId"]; hasAutoID {
		autoID, _ := mp["automationId"].(string)
		if strings.TrimSpace(syncKey) != "" || strings.TrimSpace(autoID) != "" {
			resolved := m.resolveAutomationIDFromPayload(ctx, autoID, syncKey)
			if resolved != strings.TrimSpace(autoID) {
				mp["automationId"] = resolved
				changed = true
			}
		}
	}
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(mp)
	if err != nil {
		return raw
	}
	return encoded
}

func (m *Manager) handleMobileHandoffTask(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "多端同步未启用"}
	}
	rewritten := m.rewritePayloadTaskIDBySyncKey(ctx, raw)
	var p struct {
		TaskID  string `json:"taskId"`
		SyncKey string `json:"syncKey"`
	}
	if err := json.Unmarshal(rewritten, &p); err != nil {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: err.Error()}
	}
	taskID := m.resolveTaskIDFromPayload(ctx, p.TaskID, p.SyncKey)
	if taskID == "" {
		return connectproto.MobileRPCResponse{OK: false, Code: "bad_request", Error: "缺少 taskId 或 syncKey"}
	}
	// Route through desktop RPC handoffTaskToLocal so mobile handoffs also execute bestEffortPeerHandoffPrepare.
	if m.rpcFn != nil {
		resp := m.forwardDesktopRPC(ctx, "handoffTaskToLocal", rewritten, false)
		if !resp.OK {
			return resp
		}
		out := map[string]any{
			"ok":            true,
			"taskId":        taskID,
			"ownerHostId":   coord.SelfHostID(),
			"ownerHostName": coord.SelfHostName(),
		}
		if mp, ok := resp.Data.(map[string]any); ok {
			for k, v := range mp {
				if k == "status" {
					continue
				}
				out[k] = v
			}
		}
		resp.Data = out
		return resp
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

func (m *Manager) handlePeerCompactSnapshot(ctx context.Context, raw json.RawMessage) connectproto.MobileRPCResponse {
	coord := m.getSyncCoordinator()
	if coord != nil {
		if !coord.IsEnabled() {
			return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "多端同步未启用"}
		}
		type compactSnapshotEngine interface {
			CompactSnapshotOnly(ctx context.Context) (map[string]any, error)
		}
		if eng, ok := any(coord).(compactSnapshotEngine); ok {
			data, err := eng.CompactSnapshotOnly(ctx)
			if err != nil {
				return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
			}
			return connectproto.MobileRPCResponse{OK: true, Data: data}
		}
	}
	if m.rpcFn != nil {
		return m.forwardDesktopRPC(ctx, "peerCompactSnapshot", raw, false)
	}
	return connectproto.MobileRPCResponse{OK: false, Code: "unavailable", Error: "多端同步未启用"}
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

	syncKey := strings.TrimSpace(task.SyncKey)
	if syncKey == "" {
		if sk, sErr := m.store.ResolveSyncKeyByTaskID(ctx, taskID); sErr == nil {
			syncKey = strings.TrimSpace(sk)
		}
	}

	// Best-effort pause/withdraw if the task is active or queued on this host, then wait (bounded 4s)
	// for the local run to stop and release task:<syncKey> lease before snapshotting workspace delta.
	wasActive := task.Status == domain.StatusRunning || task.Status == domain.StatusNeedsMe || task.Status == domain.StatusQueued ||
		(syncKey != "" && coord.IsLeaseHeldBySelf("task:"+syncKey))
	if task.Status == domain.StatusQueued && m.rpcFn != nil {
		wdReq, _ := json.Marshal(map[string]any{"taskId": taskID})
		_, _ = m.rpcFn(ctx, "withdrawQueued", wdReq)
	} else if (task.Status == domain.StatusRunning || task.Status == domain.StatusNeedsMe) && m.rpcFn != nil {
		pauseReq, _ := json.Marshal(map[string]any{"taskId": taskID})
		_, _ = m.rpcFn(ctx, "cancelCurrentTurn", pauseReq)
	}
	if wasActive {
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			leaseHeld := syncKey != "" && coord.IsLeaseHeldBySelf("task:"+syncKey)
			curTask, _ := m.store.GetTaskMeta(ctx, taskID)
			stillRunning := curTask != nil && (curTask.Status == domain.StatusRunning || curTask.Status == domain.StatusNeedsMe || curTask.Status == domain.StatusQueued)
			if !leaseHeld && !stillRunning {
				if curTask != nil {
					task = curTask
				}
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
			if ctx.Err() != nil {
				break
			}
		}
		if curTask, gErr := m.store.GetTaskMeta(ctx, taskID); gErr == nil && curTask != nil {
			task = curTask
		}
		if syncKey != "" && coord.IsLeaseHeldBySelf("task:"+syncKey) {
			_ = coord.ReleaseLease(ctx, &domain.SyncLeaseToken{LogicalName: "task:" + syncKey})
		}
	}

	var blobSHA, baseCommit, canonicalRepoID string
	nonGitWorkspace := false
	repoDir := m.resolveLocalTaskRepoDir(ctx, task)
	if repoDir != "" {
		blobSHA, baseCommit, canonicalRepoID, err = coord.UploadWorkspaceDelta(ctx, repoDir)
		if err != nil {
			if isNonGitWorkspaceErr(err) {
				// Independent non-code directory (no .git): skip Git delta upload and proceed with
				// handoff context + task run + blob flush so cross-host handoff succeeds cleanly.
				nonGitWorkspace = true
				blobSHA, baseCommit, canonicalRepoID = "", "", ""
			} else {
				return connectproto.MobileRPCResponse{OK: false, Code: "rpc_error", Error: err.Error()}
			}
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

	repoName := strings.TrimSpace(task.RepoLabel)
	if (repoName == "" || repoName == "独立非代码目录") && repoDir != "" {
		cleanDir := filepath.Clean(repoDir)
		parentBase := filepath.Base(filepath.Dir(cleanDir))
		if !strings.EqualFold(filepath.Base(cleanDir), "workspace") || !strings.EqualFold(filepath.Base(filepath.Dir(filepath.Dir(cleanDir))), "tasks") {
			if base := strings.TrimSpace(filepath.Base(cleanDir)); base != "" && base != "." && base != string(filepath.Separator) && !strings.EqualFold(parentBase, "tasks") {
				repoName = base
			}
		}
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
			RepoName:        repoName,
			BranchName:      task.BranchName,
			BaseCommitSHA:   baseCommit,
			DeltaBlobSHA256: blobSHA,
			HandoffContext:  handoffCtx,
			HeartbeatAt:     m.nowFn().UTC(),
			UpdatedAt:       m.nowFn().UTC(),
		})
	}

	m.mu.RLock()
	flushBlobs := m.flushTaskBlobsFn
	m.mu.RUnlock()
	if flushBlobs != nil {
		// Bound non-critical blob flush to remaining RPC budget (max 2s, leaving 500ms response headroom)
		// so a completed workspace delta upload never times out waiting on screen/step blobs.
		flushBudget := 2 * time.Second
		if dl, ok := ctx.Deadline(); ok {
			rem := time.Until(dl) - 500*time.Millisecond
			if rem < flushBudget {
				flushBudget = rem
			}
		}
		if flushBudget > 200*time.Millisecond {
			flushCtx, flushCancel := context.WithTimeout(ctx, flushBudget)
			flushBlobs(flushCtx, taskID)
			flushCancel()
		}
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
			"nonGitWorkspace": nonGitWorkspace,
		},
	}
}

func isNonGitWorkspaceErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "not a git repository")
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
