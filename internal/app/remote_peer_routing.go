package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"starhelm/internal/buildinfo"
	"starhelm/internal/connect"
	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	synceng "starhelm/internal/sync"
	"starhelm/internal/updater"
)

// remoteTaskOwner describes a remote same-space desktop peer that owns/executes a task.
type remoteTaskOwner struct {
	TaskID      string
	SyncKey     string
	OwnerHostID string
	OwnerName   string
	Task        *domain.Task
}

func (s *Service) currentConnectManager() *connect.Manager {
	s.codeReviewMu.Lock()
	mgr := s.connect
	s.codeReviewMu.Unlock()
	return mgr
}

func (s *Service) currentSelfHostID(ctx context.Context) string {
	s.codeReviewMu.Lock()
	syncEng := s.syncEngine
	connMgr := s.connect
	s.codeReviewMu.Unlock()
	if syncEng != nil {
		if hid := strings.TrimSpace(syncEng.SelfHostID()); hid != "" {
			return hid
		}
	}
	if connMgr != nil {
		if hid := strings.TrimSpace(connMgr.SelfHostID(ctx)); hid != "" {
			return hid
		}
	}
	return ""
}

func (s *Service) resolveTaskSyncKey(ctx context.Context, taskID string, task *domain.Task) string {
	if task != nil && strings.TrimSpace(task.SyncKey) != "" {
		return strings.TrimSpace(task.SyncKey)
	}
	if s.store != nil && strings.TrimSpace(taskID) != "" {
		if sk, err := s.store.ResolveSyncKeyByTaskID(ctx, strings.TrimSpace(taskID)); err == nil && strings.TrimSpace(sk) != "" {
			return strings.TrimSpace(sk)
		}
	}
	return ""
}

// resolveRemoteTaskOwner checks whether taskID is currently owned/executed by a different desktop host
// in the Sync Space. Returns (nil, false) for local tasks, unowned tasks, incoming peer RPCs (to prevent
// forwarding loops), or when Connect peer transport is not configured.
func (s *Service) resolveRemoteTaskOwner(ctx context.Context, taskID string) (*remoteTaskOwner, bool) {
	if connect.IsIncomingPeerRPC(ctx) {
		return nil, false
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil || s.store == nil {
		return nil, false
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, false
	}
	task, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || task == nil {
		return nil, false
	}
	ownerHostID := strings.TrimSpace(task.OwnerHostID)
	if ownerHostID == "" {
		return nil, false
	}
	selfHostID := s.currentSelfHostID(ctx)
	if selfHostID == "" || strings.EqualFold(ownerHostID, selfHostID) {
		return nil, false
	}
	ownerName := strings.TrimSpace(task.OwnerHostName)
	if ownerName == "" {
		ownerName = strings.TrimSpace(connMgr.PeerHostName(ctx, ownerHostID))
	}
	if ownerName == "" {
		ownerName = ownerHostID
	}
	return &remoteTaskOwner{
		TaskID:      taskID,
		SyncKey:     s.resolveTaskSyncKey(ctx, taskID, task),
		OwnerHostID: ownerHostID,
		OwnerName:   ownerName,
		Task:        task,
	}, true
}

// callRemoteOwnerAction forwards an RPC action to the remote owner host over E2EE Connect PeerClient
// with a unique clientRequestID so transient PeerClient session-refresh retries remain strictly idempotent.
func (s *Service) callRemoteOwnerAction(
	ctx context.Context,
	targetHostID string,
	action string,
	payload map[string]any,
	timeout time.Duration,
) (connectproto.MobileRPCResponse, error) {
	connMgr := s.currentConnectManager()
	if connMgr == nil {
		return connectproto.MobileRPCResponse{}, &connect.PeerUnreachableError{
			HostID:   targetHostID,
			HostName: targetHostID,
			Reason:   "no_identity",
		}
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	rCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	clientReqID := ""
	if tok, err := connectproto.RandomToken(12); err == nil && tok != "" {
		clientReqID = "peer-" + tok
	} else {
		clientReqID = fmt.Sprintf("peer-%d", time.Now().UnixNano())
	}
	resp, err := connMgr.CallPeerAction(rCtx, targetHostID, action, payload, clientReqID)
	if err != nil {
		return connectproto.MobileRPCResponse{}, err
	}
	if !resp.OK {
		msg := strings.TrimSpace(resp.Error)
		if msg == "" {
			msg = fmt.Sprintf("远端主机执行 %s 失败（%s）", action, strings.TrimSpace(resp.Code))
		}
		return resp, errors.New(msg)
	}
	return resp, nil
}

// normalizeRemoteTaskForLocalUI rewrites a remote host's returned task object so its id matches
// the local host's taskId and never leaks the remote host's local absolute workspacePath/repoPath into local UI state.
func (s *Service) normalizeRemoteTaskForLocalUI(ctx context.Context, localTaskID string, rawTask any) any {
	localTaskID = strings.TrimSpace(localTaskID)
	if rawTask == nil || localTaskID == "" {
		return rawTask
	}
	var localMeta *domain.Task
	if s.store != nil {
		if tk, err := s.store.GetTaskMeta(ctx, localTaskID); err == nil && tk != nil {
			localMeta = tk
		}
	}
	switch v := rawTask.(type) {
	case map[string]any:
		cp := make(map[string]any, len(v))
		for k, val := range v {
			cp[k] = val
		}
		cp["id"] = localTaskID
		if localMeta != nil {
			if strings.TrimSpace(localMeta.WorkspacePath) != "" {
				cp["workspacePath"] = localMeta.WorkspacePath
			} else {
				delete(cp, "workspacePath")
			}
			if strings.TrimSpace(localMeta.RepoPath) != "" {
				cp["repoPath"] = localMeta.RepoPath
			} else {
				delete(cp, "repoPath")
			}
		} else {
			delete(cp, "workspacePath")
			delete(cp, "repoPath")
		}
		return cp
	case *domain.Task:
		if v == nil {
			return nil
		}
		cp := *v
		cp.ID = localTaskID
		if localMeta != nil {
			cp.WorkspacePath = localMeta.WorkspacePath
			cp.RepoPath = localMeta.RepoPath
		} else {
			cp.WorkspacePath = ""
			cp.RepoPath = ""
		}
		return &cp
	case domain.Task:
		v.ID = localTaskID
		if localMeta != nil {
			v.WorkspacePath = localMeta.WorkspacePath
			v.RepoPath = localMeta.RepoPath
		} else {
			v.WorkspacePath = ""
			v.RepoPath = ""
		}
		return v
	default:
		return rawTask
	}
}

// getRemoteTaskScreen fetches live terminal output from the remote owner host, falling back cleanly
// to the local persisted screen snapshot with remoteReachable=false when the owner host is offline.
func (s *Service) getRemoteTaskScreen(ctx context.Context, remote *remoteTaskOwner) map[string]any {
	rCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	connMgr := s.currentConnectManager()
	payload := map[string]any{
		"taskId": remote.TaskID,
	}
	if remote.SyncKey != "" {
		payload["syncKey"] = remote.SyncKey
	}

	resp, err := connMgr.CallPeerAction(rCtx, remote.OwnerHostID, "mobile.getTaskScreen", payload, "")
	if err == nil && resp.OK {
		screen := ""
		dockScreen := ""
		var seq uint64
		live := false
		if mp, ok := resp.Data.(map[string]any); ok {
			if sv, ok := mp["screen"].(string); ok {
				screen = sv
			}
			if dv, ok := mp["dockScreen"].(string); ok {
				dockScreen = dv
			}
			if fv, ok := mp["seq"].(float64); ok && fv > 0 {
				seq = uint64(fv)
			}
			if lv, ok := mp["live"].(bool); ok {
				live = lv
			}
		}
		if !live && remote.Task != nil && (remote.Task.Status == domain.StatusRunning || remote.Task.Status == domain.StatusNeedsMe) {
			live = true
		}
		return map[string]any{
			"taskId":          remote.TaskID,
			"screen":          screen,
			"dockScreen":      dockScreen,
			"seq":             seq,
			"live":            live,
			"remoteHostId":    remote.OwnerHostID,
			"remoteHostName":  remote.OwnerName,
			"remoteReachable": true,
			"remoteError":     "",
		}
	}

	// Owner host offline or unreachable: cleanly fall back to local persisted snapshot.
	scr, seq := s.sched.GetLiveOrStoredScreenWithSeq(ctx, remote.TaskID)
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	} else if !resp.OK {
		errMsg = strings.TrimSpace(resp.Error)
		if errMsg == "" {
			errMsg = fmt.Sprintf("执行机「%s」暂时无法返回实时画面", remote.OwnerName)
		}
	}
	return map[string]any{
		"taskId":          remote.TaskID,
		"screen":          scr,
		"dockScreen":      "",
		"seq":             seq,
		"live":            false,
		"remoteHostId":    remote.OwnerHostID,
		"remoteHostName":  remote.OwnerName,
		"remoteReachable": false,
		"remoteError":     errMsg,
	}
}

// resolveRemoteDispatchTarget determines whether a dispatch request should be forwarded in-place
// to a remote owner host (or explicit targetHostId), returning target info and per-task syncKeys.
// Mixed-ownership batches (local + remote or multiple distinct remote owners) return an explicit
// Chinese error instead of silently falling back to local execution.
func (s *Service) resolveRemoteDispatchTarget(ctx context.Context, req domain.DispatchRequest, forceLocal bool) (hostID, hostName string, syncKeys []string, ok bool, err error) {
	if forceLocal || connect.IsIncomingPeerRPC(ctx) || len(req.TaskIDs) == 0 {
		return "", "", nil, false, nil
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil || s.store == nil {
		return "", "", nil, false, nil
	}
	selfHostID := s.currentSelfHostID(ctx)
	if selfHostID == "" {
		return "", "", nil, false, nil
	}
	explicitTarget := strings.TrimSpace(req.TargetHostID)
	if explicitTarget != "" && strings.EqualFold(explicitTarget, selfHostID) {
		return "", "", nil, false, nil
	}

	syncKeys = make([]string, len(req.TaskIDs))
	remoteOwners := make(map[string]string) // lower(hostId) -> canonical hostId
	remoteNames := make(map[string]string)  // lower(hostId) -> ownerHostName
	hasLocalOrUnowned := false
	commonOwner := ""
	commonName := ""

	for i, tid := range req.TaskIDs {
		tid = strings.TrimSpace(tid)
		if tid == "" {
			hasLocalOrUnowned = true
			continue
		}
		tk, gErr := s.store.GetTaskMeta(ctx, tid)
		if gErr != nil || tk == nil {
			hasLocalOrUnowned = true
			continue
		}
		syncKeys[i] = s.resolveTaskSyncKey(ctx, tid, tk)
		owner := strings.TrimSpace(tk.OwnerHostID)
		if owner == "" || strings.EqualFold(owner, selfHostID) {
			hasLocalOrUnowned = true
			continue
		}
		lk := strings.ToLower(owner)
		if _, exists := remoteOwners[lk]; !exists {
			remoteOwners[lk] = owner
			if strings.TrimSpace(tk.OwnerHostName) != "" {
				remoteNames[lk] = strings.TrimSpace(tk.OwnerHostName)
			}
		}
	}

	if len(remoteOwners) == 1 {
		for lk, canon := range remoteOwners {
			commonOwner = canon
			commonName = remoteNames[lk]
		}
	}

	if explicitTarget == "" {
		if len(remoteOwners) > 1 || (len(remoteOwners) == 1 && hasLocalOrUnowned) {
			return "", "", nil, false, errors.New("批量派发包含归属不同主机的任务，无法作为单批次混派；请先点击「接管到本机」统一归属，或按归属主机分开派发。")
		}
		if len(remoteOwners) == 0 {
			return "", "", nil, false, nil
		}
		target := commonOwner
		name := commonName
		if name == "" {
			name = strings.TrimSpace(connMgr.PeerHostName(ctx, target))
		}
		if name == "" {
			name = target
		}
		return target, name, syncKeys, true, nil
	}

	// Explicit remote targetHostId: verify it does not conflict with a different existing remote owner.
	for _, canon := range remoteOwners {
		if !strings.EqualFold(canon, explicitTarget) {
			return "", "", nil, false, fmt.Errorf("所选任务包含归属其他主机（%s）的任务，与目标主机冲突；请先点击「接管到本机」或按主机分开派发。", canon)
		}
	}
	name := ""
	if commonOwner != "" && strings.EqualFold(explicitTarget, commonOwner) {
		name = commonName
	}
	if name == "" {
		name = strings.TrimSpace(connMgr.PeerHostName(ctx, explicitTarget))
	}
	if name == "" {
		name = explicitTarget
	}
	return explicitTarget, name, syncKeys, true, nil
}

func (s *Service) buildRemoteDispatchPayload(ctx context.Context, req domain.DispatchRequest, targetHostID string, syncKeys []string) map[string]any {
	payload := map[string]any{
		"taskIds":           req.TaskIDs,
		"syncKeys":          syncKeys,
		"stationId":         req.StationID,
		"strategy":          req.Strategy,
		"isCodeTask":        req.IsCodeTask,
		"mode":              req.PermissionMode,
		"model":             req.Model,
		"effort":            req.Effort,
		"sandbox":           req.Sandbox,
		"subAgent":          req.SubAgent,
		"extraNotes":        req.ExtraNotes,
		"replaceExtraNotes": req.ReplaceExtraNotes,
		"attachmentIds":     req.AttachmentIDs,
		"autoDispatchOnDep": req.AutoDispatchOnDep,
		"autoCrossReview":   req.AutoCrossReview,
		"useWorktree":       req.UseWorktree,
		"targetHostId":      targetHostID,
	}
	// Never overwrite the remote host's repository path with this host's local absolute filesystem path;
	// only pass the sentinel "__noncode__" when explicitly dispatching as a non-code task.
	if strings.TrimSpace(req.RepoPath) == "__noncode__" {
		payload["repoPath"] = "__noncode__"
	}
	if depID := strings.TrimSpace(req.DependsOnTaskID); depID != "" {
		payload["dependsOnTaskId"] = depID
		if depSK := s.resolveTaskSyncKey(ctx, depID, nil); depSK != "" {
			payload["dependsOnSyncKey"] = depSK
		}
	}
	if len(req.ReferenceTaskIDs) > 0 {
		payload["referenceTaskIds"] = req.ReferenceTaskIDs
		refSKs := make([]string, len(req.ReferenceTaskIDs))
		hasAnyRefSK := false
		for i, rid := range req.ReferenceTaskIDs {
			if rsk := s.resolveTaskSyncKey(ctx, rid, nil); rsk != "" {
				refSKs[i] = rsk
				hasAnyRefSK = true
			}
		}
		if hasAnyRefSK {
			payload["referenceSyncKeys"] = refSKs
		}
	}
	if len(req.TaskIDs) == 1 {
		payload["taskId"] = req.TaskIDs[0]
		if len(syncKeys) == 1 && syncKeys[0] != "" {
			payload["syncKey"] = syncKeys[0]
		}
	}
	return payload
}

func isPeerUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var unreach *connect.PeerUnreachableError
	return errors.As(err, &unreach)
}

func normalizeRemoteTaskIDField(raw any, localTaskID string) any {
	localTaskID = strings.TrimSpace(localTaskID)
	if raw == nil || localTaskID == "" {
		return raw
	}
	if mp, ok := raw.(map[string]any); ok {
		cp := make(map[string]any, len(mp))
		for k, v := range mp {
			cp[k] = v
		}
		if _, has := cp["taskId"]; has {
			cp["taskId"] = localTaskID
		}
		return cp
	}
	return raw
}

// hydrateRemoteActiveCheckpoint fetches an active checkpoint from the remote owner host when a
// remote-owned needs_me task does not yet have ActiveCheckpoint hydrated locally. Offline/errors
// are silently ignored so getTaskDetail still returns the local detail cleanly.
func (s *Service) hydrateRemoteActiveCheckpoint(ctx context.Context, remote *remoteTaskOwner, tk *domain.Task) {
	if remote == nil || tk == nil || tk.ActiveCheckpoint != nil || tk.Status != domain.StatusNeedsMe {
		return
	}
	payload := map[string]any{
		"taskId":  remote.TaskID,
		"syncKey": remote.SyncKey,
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.getTaskDetail", payload, 6*time.Second)
	if err != nil || !resp.OK || resp.Data == nil {
		return
	}
	mp, ok := resp.Data.(map[string]any)
	if !ok {
		return
	}
	var rawCP any
	if taskObj, ok := mp["task"].(map[string]any); ok && taskObj != nil {
		rawCP = taskObj["activeCheckpoint"]
	}
	if rawCP == nil {
		rawCP = mp["activeCheckpoint"]
	}
	if rawCP == nil {
		return
	}
	encoded, err := json.Marshal(rawCP)
	if err != nil {
		return
	}
	var cp domain.Checkpoint
	if err := json.Unmarshal(encoded, &cp); err != nil {
		return
	}
	if strings.TrimSpace(cp.ID) == "" && strings.TrimSpace(cp.Title) == "" && strings.TrimSpace(cp.Prompt) == "" {
		return
	}
	cp.TaskID = tk.ID
	tk.ActiveCheckpoint = &cp
}

// bestEffortAbortRemoteActiveTask notifies a remote owner host to abort an active
// (running / needs_me / queued) agent run with a short 3s timeout before closing,
// shelving, archiving, or deleting the task locally. Failures never block the local operation.
// Returns true when a remote abort RPC was sent and succeeded.
func (s *Service) bestEffortAbortRemoteActiveTask(ctx context.Context, taskID string) bool {
	remote, ok := s.resolveRemoteTaskOwner(ctx, taskID)
	if !ok || remote == nil || remote.Task == nil {
		return false
	}
	switch remote.Task.Status {
	case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusQueued:
	default:
		return false
	}
	payload := map[string]any{
		"taskId":  remote.TaskID,
		"syncKey": remote.SyncKey,
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.abortTask", payload, 3*time.Second)
	return err == nil && resp.OK
}

// markRemoteAbortedLocally clears a stale local running/needs_me/queued status after the
// remote owner host confirmed mobile.abortTask, so local ArchiveTask / DeleteTaskWithOptions
// does not fail on a stale pre-sync status guard.
func (s *Service) markRemoteAbortedLocally(ctx context.Context, taskID string) {
	if s.store == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	_, _ = s.store.UpdateTask(ctx, strings.TrimSpace(taskID), func(cur *domain.Task) (bool, error) {
		switch cur.Status {
		case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusQueued:
			cur.Status = domain.StatusCancelled
			cur.UpdatedAt = time.Now().UTC()
			return true, nil
		default:
			return false, nil
		}
	})
}

func (s *Service) bestEffortAbortRemoteActiveTasks(ctx context.Context, taskIDs []string) []string {
	if len(taskIDs) == 0 || connect.IsIncomingPeerRPC(ctx) {
		return nil
	}
	seen := make(map[string]struct{}, len(taskIDs))
	uniq := make([]string, 0, len(taskIDs))
	for _, id := range taskIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return nil
	}
	if len(uniq) == 1 {
		if s.bestEffortAbortRemoteActiveTask(ctx, uniq[0]) {
			return []string{uniq[0]}
		}
		return nil
	}
	bCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		aborted []string
	)
	for _, id := range uniq {
		tid := id
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.bestEffortAbortRemoteActiveTask(bCtx, tid) {
				mu.Lock()
				aborted = append(aborted, tid)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return aborted
}

func (s *Service) handleRemoteRefreshTaskGitChanges(ctx context.Context, remote *remoteTaskOwner, forceRefresh, lean bool) (any, error) {
	payload := map[string]any{
		"taskId":       remote.TaskID,
		"syncKey":      remote.SyncKey,
		"forceRefresh": forceRefresh,
		"lean":         lean,
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.refreshTaskGitChanges", payload, 20*time.Second)
	if err != nil {
		return nil, err
	}
	var files any
	branch := ""
	var remoteTask any
	if mp, ok := resp.Data.(map[string]any); ok {
		files = mp["files"]
		if bv, ok := mp["branch"].(string); ok {
			branch = bv
		}
		remoteTask = mp["task"]
	}
	if lean {
		var tk any
		if remoteTask != nil {
			tk = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, remoteTask)
		} else if localTk, gErr := s.store.GetTask(ctx, remote.TaskID); gErr == nil && localTk != nil {
			tk = localTk
		}
		return map[string]any{
			"files":          files,
			"branch":         branch,
			"task":           tk,
			"stateVersion":   s.sched.CurrentStateVersion(),
			"remoteHostId":   remote.OwnerHostID,
			"remoteHostName": remote.OwnerName,
		}, nil
	}
	snap, _ := s.sched.Snapshot(ctx)
	return map[string]any{
		"files":          files,
		"branch":         branch,
		"snapshot":       snap,
		"remoteHostId":   remote.OwnerHostID,
		"remoteHostName": remote.OwnerName,
	}, nil
}

func (s *Service) handleRemoteTaskDevOpsStatus(ctx context.Context, remote *remoteTaskOwner, forceRefresh, filesOnly, lean bool) (any, bool, error) {
	payload := map[string]any{
		"taskId":       remote.TaskID,
		"syncKey":      remote.SyncKey,
		"forceRefresh": forceRefresh,
		"filesOnly":    filesOnly,
		"lean":         lean,
	}
	timeout := 25 * time.Second
	if filesOnly {
		timeout = 20 * time.Second
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.getTaskDevOpsStatus", payload, timeout)
	if err == nil {
		if filesOnly {
			var files any
			branch := ""
			var remoteTask any
			if mp, ok := resp.Data.(map[string]any); ok {
				files = mp["files"]
				if bv, ok := mp["branch"].(string); ok {
					branch = bv
				}
				remoteTask = mp["task"]
			}
			if lean {
				var tk any
				if remoteTask != nil {
					tk = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, remoteTask)
				} else if localTk, gErr := s.store.GetTask(ctx, remote.TaskID); gErr == nil && localTk != nil {
					tk = localTk
				}
				return map[string]any{
					"files":           files,
					"branch":          branch,
					"task":            tk,
					"stateVersion":    s.sched.CurrentStateVersion(),
					"remoteHostId":    remote.OwnerHostID,
					"remoteHostName":  remote.OwnerName,
					"remoteReachable": true,
				}, true, nil
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"files":           files,
				"branch":          branch,
				"snapshot":        snap,
				"remoteHostId":    remote.OwnerHostID,
				"remoteHostName":  remote.OwnerName,
				"remoteReachable": true,
			}, true, nil
		}

		var devOps any
		var remoteTask any
		if mp, ok := resp.Data.(map[string]any); ok {
			devOps = mp["devOps"]
			remoteTask = mp["task"]
		}
		if lean {
			var tk any
			if remoteTask != nil {
				tk = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, remoteTask)
			} else if localTk, gErr := s.store.GetTask(ctx, remote.TaskID); gErr == nil && localTk != nil {
				tk = localTk
			}
			return map[string]any{
				"devOps":          devOps,
				"task":            tk,
				"stateVersion":    s.sched.CurrentStateVersion(),
				"remoteHostId":    remote.OwnerHostID,
				"remoteHostName":  remote.OwnerName,
				"remoteReachable": true,
			}, true, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{
			"devOps":          devOps,
			"snapshot":        snap,
			"remoteHostId":    remote.OwnerHostID,
			"remoteHostName":  remote.OwnerName,
			"remoteReachable": true,
		}, true, nil
	}

	if !isPeerUnreachable(err) {
		return nil, true, err
	}

	// Owner host offline/unreachable: graceful degradation while strictly preserving synced Files.
	if filesOnly {
		var tk *domain.Task
		if s.store != nil {
			tk, _ = s.store.GetTask(ctx, remote.TaskID)
		}
		if tk == nil {
			tk = remote.Task
		}
		var files []domain.FileChange
		branch := ""
		if tk != nil {
			files = append([]domain.FileChange(nil), tk.Files...)
			branch = strings.TrimSpace(tk.BranchName)
		}
		if lean {
			return map[string]any{
				"files":           files,
				"branch":          branch,
				"task":            tk,
				"stateVersion":    s.sched.CurrentStateVersion(),
				"remoteHostId":    remote.OwnerHostID,
				"remoteHostName":  remote.OwnerName,
				"remoteReachable": false,
				"remoteError":     err.Error(),
			}, true, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{
			"files":           files,
			"branch":          branch,
			"snapshot":        snap,
			"remoteHostId":    remote.OwnerHostID,
			"remoteHostName":  remote.OwnerName,
			"remoteReachable": false,
			"remoteError":     err.Error(),
		}, true, nil
	}

	// FilesOnly == false: fall back to local Yunxiao MR/pipeline query, but preserve synced Files.
	var preservedFiles []domain.FileChange
	if s.store != nil {
		if existing, gErr := s.store.GetTask(ctx, remote.TaskID); gErr == nil && existing != nil && len(existing.Files) > 0 {
			preservedFiles = append([]domain.FileChange(nil), existing.Files...)
		}
	}
	st, dErr := s.sched.GetTaskDevOpsStatus(ctx, remote.TaskID, forceRefresh)
	if len(preservedFiles) > 0 && s.store != nil {
		_, _ = s.store.UpdateTask(ctx, remote.TaskID, func(cur *domain.Task) (bool, error) {
			if len(cur.Files) == len(preservedFiles) {
				same := true
				for i := range preservedFiles {
					if cur.Files[i] != preservedFiles[i] {
						same = false
						break
					}
				}
				if same {
					return false, nil
				}
			}
			cur.Files = append([]domain.FileChange(nil), preservedFiles...)
			return true, nil
		})
	}
	if dErr != nil {
		return nil, true, dErr
	}
	if lean {
		var tk *domain.Task
		if s.store != nil {
			tk, _ = s.store.GetTask(ctx, remote.TaskID)
		}
		return map[string]any{
			"devOps":          st,
			"task":            tk,
			"stateVersion":    s.sched.CurrentStateVersion(),
			"remoteHostId":    remote.OwnerHostID,
			"remoteHostName":  remote.OwnerName,
			"remoteReachable": false,
			"remoteError":     err.Error(),
		}, true, nil
	}
	snap, _ := s.sched.Snapshot(ctx)
	return map[string]any{
		"devOps":          st,
		"snapshot":        snap,
		"remoteHostId":    remote.OwnerHostID,
		"remoteHostName":  remote.OwnerName,
		"remoteReachable": false,
		"remoteError":     err.Error(),
	}, true, nil
}

// tryForwardRunAutomationNow forwards manual execution of an automation rule pinned to a remote
// host (rule.RunOnHostID) over peer.runAutomationNow. Returns handled=false when the rule should
// execute locally (unbound, bound to self, or already inside an incoming peer RPC).
func (s *Service) tryForwardRunAutomationNow(ctx context.Context, ruleID string) (any, bool, error) {
	if connect.IsIncomingPeerRPC(ctx) || s.store == nil || strings.TrimSpace(ruleID) == "" {
		return nil, false, nil
	}
	rule, err := s.store.GetAutomation(ctx, ruleID)
	if err != nil || rule == nil {
		return nil, false, nil
	}
	targetHostID := strings.TrimSpace(rule.RunOnHostID)
	if targetHostID == "" {
		return nil, false, nil
	}
	selfHostID := s.currentSelfHostID(ctx)
	if selfHostID != "" && strings.EqualFold(targetHostID, selfHostID) {
		return nil, false, nil
	}
	connMgr := s.currentConnectManager()
	hostName := targetHostID
	if connMgr != nil {
		if hn := strings.TrimSpace(connMgr.PeerHostName(ctx, targetHostID)); hn != "" {
			hostName = hn
		}
	}
	if connMgr == nil {
		return nil, true, fmt.Errorf("该规则绑定在「%s」执行，当前离线", hostName)
	}
	payload := map[string]any{
		"id": rule.ID,
	}
	if sk := strings.TrimSpace(rule.SyncKey); sk != "" {
		payload["syncKey"] = sk
	}
	resp, callErr := s.callRemoteOwnerAction(ctx, targetHostID, "peer.runAutomationNow", payload, 35*time.Second)
	if callErr != nil {
		if errors.Is(callErr, connect.ErrPeerTargetIsSelf) {
			return nil, false, nil
		}
		if isPeerUnreachable(callErr) {
			return nil, true, fmt.Errorf("该规则绑定在「%s」执行，当前离线", hostName)
		}
		return nil, true, callErr
	}
	return resp.Data, true, nil
}

func isRemoteTaskActiveOrDeliver(remote *remoteTaskOwner, deliverNow bool) bool {
	if remote == nil || remote.Task == nil {
		return false
	}
	if deliverNow {
		return true
	}
	switch remote.Task.Status {
	case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusQueued, domain.StatusPaused:
		return true
	default:
		return false
	}
}

func (s *Service) currentSyncEngine() *synceng.Engine {
	s.codeReviewMu.Lock()
	eng := s.syncEngine
	s.codeReviewMu.Unlock()
	return eng
}

func (s *Service) currentSyncStatus(ctx context.Context) *domain.SyncStatus {
	if s.syncStatusFn != nil {
		return s.syncStatusFn(ctx)
	}
	if eng := s.currentSyncEngine(); eng != nil {
		return eng.Status(ctx)
	}
	return nil
}

func (s *Service) forwardLocalFileToRemotePeer(ctx context.Context, remote *remoteTaskOwner, localPath string, deliverNow bool) (any, error) {
	fi, err := os.Stat(localPath)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, errors.New("不能附加目录")
	}
	const maxPeerAttachBytes = 20 << 20
	if fi.Size() > maxPeerAttachBytes {
		return nil, fmt.Errorf("文件「%s」超过跨机直传 20MB 上限，请先点击「接管到本机」或使用较小文件", filepath.Base(localPath))
	}
	data, err := os.ReadFile(localPath)
	if err != nil {
		return nil, err
	}
	ext := strings.ToLower(filepath.Ext(localPath))
	mt := mime.TypeByExtension(ext)
	if mt == "" {
		mt = "application/octet-stream"
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.attachBytes", map[string]any{
		"taskId":     remote.TaskID,
		"syncKey":    remote.SyncKey,
		"name":       filepath.Base(localPath),
		"mimeType":   mt,
		"dataBase64": base64.StdEncoding.EncodeToString(data),
		"deliverNow": deliverNow,
	}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if mp, ok := resp.Data.(map[string]any); ok {
		return mp["attachment"], nil
	}
	return resp.Data, nil
}

// bestEffortPeerHandoffPrepare coordinates with an online remote owner host via peer.handoffPrepare
// (short 6s timeout) so the owner pauses any active turn and uploads the freshest workspace delta
// right before this host executes HandoffTaskToLocal. Failures never block local handoff.
func (s *Service) bestEffortPeerHandoffPrepare(ctx context.Context, taskID string) {
	remote, ok := s.resolveRemoteTaskOwner(ctx, taskID)
	if !ok || remote == nil {
		return
	}
	// If sync status explicitly shows the owner peer offline, skip waiting on a dead connection.
	if syncEng := s.currentSyncEngine(); syncEng != nil {
		if st := syncEng.Status(ctx); st != nil && len(st.Peers) > 0 {
			for _, p := range st.Peers {
				if strings.EqualFold(strings.TrimSpace(p.HostID), remote.OwnerHostID) {
					if !p.Online || (p.ConnectEnabled != nil && !*p.ConnectEnabled) {
						return
					}
					break
				}
			}
		}
	}
	payload := map[string]any{
		"taskId":  remote.TaskID,
		"syncKey": remote.SyncKey,
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.handoffPrepare", payload, 6*time.Second)
	if err != nil || !resp.OK {
		return
	}
	// Persist the returned workspace delta projection locally under OriginRemoteSync so HandoffTaskToLocal
	// sees the fresh blob immediately without waiting for the next mailbox poll tick.
	mp, ok := resp.Data.(map[string]any)
	if !ok || s.store == nil {
		return
	}
	blobSHA, _ := mp["blobSHA256"].(string)
	baseCommit, _ := mp["baseCommitSHA"].(string)
	canonRepoID, _ := mp["repoCanonicalId"].(string)
	hCtx, _ := mp["handoffContext"].(string)
	syncKey, _ := mp["syncKey"].(string)
	if strings.TrimSpace(syncKey) == "" {
		syncKey = remote.SyncKey
	}
	if strings.TrimSpace(syncKey) == "" || (strings.TrimSpace(blobSHA) == "" && strings.TrimSpace(hCtx) == "") {
		return
	}
	now := time.Now().UTC()
	runID := ""
	if remote.Task != nil {
		runID = strings.TrimSpace(remote.Task.ActiveRunID)
	}
	if runID == "" {
		runID = "handoff_" + remote.TaskID
	}
	var stationID domain.StationID
	repoName := ""
	branchName := ""
	phase := ""
	if remote.Task != nil {
		stationID = remote.Task.StationID
		repoName = remote.Task.RepoLabel
		branchName = remote.Task.BranchName
		phase = remote.Task.Phase
	}
	rCtx := store.WithWriteOrigin(ctx, store.OriginRemoteSync)
	_ = s.store.UpsertTaskRun(rCtx, domain.TaskRunProjection{
		RunID:           runID,
		SyncKey:         strings.TrimSpace(syncKey),
		OwnerHostID:     remote.OwnerHostID,
		OwnerHostName:   remote.OwnerName,
		Status:          domain.StatusPaused,
		Phase:           phase,
		StationID:       stationID,
		RepoCanonicalID: strings.TrimSpace(canonRepoID),
		RepoName:        repoName,
		BranchName:      branchName,
		BaseCommitSHA:   strings.TrimSpace(baseCommit),
		DeltaBlobSHA256: strings.TrimSpace(blobSHA),
		HandoffContext:  strings.TrimSpace(hCtx),
		HeartbeatAt:     now,
		UpdatedAt:       now,
	})
}

// =========================================================================
// Multi-Host One-Click Update (Check + Peer Direct / Mailbox Fallback + Self)
// =========================================================================

type MultiHostPeerUpdateInfo struct {
	HostID              string     `json:"hostId"`
	HostName            string     `json:"hostName"`
	Role                string     `json:"role"`
	IsSelf              bool       `json:"isSelf"`
	Online              bool       `json:"online"`
	ConnectEnabled      bool       `json:"connectEnabled"`
	AppVersion           string     `json:"appVersion"`
	NeedsUpdate          bool       `json:"needsUpdate"`
	SupportsRemoteUpdate bool       `json:"supportsRemoteUpdate"`
	RemoteUpdateHint     string     `json:"remoteUpdateHint,omitempty"`
	ActiveRuns           int        `json:"activeRuns"`
	LastHeartbeat        *time.Time `json:"lastHeartbeat,omitempty"`
	UpdateState          string     `json:"updateState,omitempty"`
	UpdateProgress       int        `json:"updateProgress,omitempty"`
	UpdateTargetVersion  string     `json:"updateTargetVersion,omitempty"`
	UpdateError          string     `json:"updateError,omitempty"`
	UpdateUpdatedAt      *time.Time `json:"updateUpdatedAt,omitempty"`
}

type MultiHostUpdateCheckResult struct {
	CurrentVersion       string                    `json:"currentVersion"`
	LatestVersion        string                    `json:"latestVersion"`
	ReleaseName          string                    `json:"releaseName,omitempty"`
	ReleaseNotes         string                    `json:"releaseNotes,omitempty"`
	ReleaseURL           string                    `json:"releaseUrl,omitempty"`
	HasUpdate            bool                      `json:"hasUpdate"`
	CheckedAt            time.Time                 `json:"checkedAt"`
	HasAnyUpdate         bool                      `json:"hasAnyUpdate"`
	UpdatableCount       int                       `json:"updatableCount"`
	RemoteUpdatableCount int                       `json:"remoteUpdatableCount"`
	SelfNeedsUpdate      bool                      `json:"selfNeedsUpdate"`
	SyncEnabled          bool                      `json:"syncEnabled"`
	CheckWarning         string                    `json:"checkWarning,omitempty"`
	FromCache            bool                      `json:"fromCache,omitempty"`
	Peers                []MultiHostPeerUpdateInfo `json:"peers"`
}

type MultiHostPeerTriggerResult struct {
	HostID        string     `json:"hostId"`
	HostName      string     `json:"hostName"`
	Accepted      bool       `json:"accepted"`
	Busy          bool       `json:"busy,omitempty"`
	ActiveRuns    int        `json:"activeRuns,omitempty"`
	AlreadyLatest bool       `json:"alreadyLatest,omitempty"`
	Channel       string     `json:"channel,omitempty"` // local | connect | sync_mailbox | unsupported
	Status        string     `json:"status,omitempty"`  // downloading | busy | queued_mailbox | up_to_date | unsupported_version | failed
	TargetVersion string     `json:"targetVersion,omitempty"`
	RequestID     string     `json:"requestId,omitempty"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	Message       string     `json:"message,omitempty"`
	Error         string     `json:"error,omitempty"`
}

type MultiHostBatchUpdateResult struct {
	TargetVersion string                       `json:"targetVersion"`
	IncludeSelf   bool                         `json:"includeSelf"`
	AcceptedCount int                          `json:"acceptedCount"`
	BusyCount     int                          `json:"busyCount"`
	FailedCount   int                          `json:"failedCount"`
	MailboxCount  int                          `json:"mailboxCount"`
	Results       []MultiHostPeerTriggerResult `json:"results"`
}

const (
	minRemoteAutoUpdateVersion = "v0.1.223"
	updaterServiceCacheTTL     = 60 * time.Second
)

func peerSupportsRemoteAutoUpdate(appVersion string) (bool, string) {
	ver := strings.TrimSpace(appVersion)
	if ver != "" && updater.CompareVersions(ver, minRemoteAutoUpdateVersion) < 0 {
		return false, "当前版本暂不支持远程自动升级，请先在该电脑手动升级到 v0.1.223+"
	}
	return true, ""
}

func normalizeSemverTag(v string) string {
	s := strings.TrimSpace(v)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	return s
}

func (s *Service) rememberUpdaterCheck(res updater.CheckResult) {
	s.updCacheMu.Lock()
	s.lastUpdCheck = res
	s.lastUpdCheckAt = time.Now()
	s.updCacheMu.Unlock()
}

func (s *Service) lastKnownUpdaterCheck() (updater.CheckResult, bool) {
	s.updCacheMu.RLock()
	if !s.lastUpdCheckAt.IsZero() {
		res := s.lastUpdCheck
		s.updCacheMu.RUnlock()
		return res, true
	}
	s.updCacheMu.RUnlock()
	if s.upd != nil {
		return s.upd.LastCachedCheck()
	}
	return updater.CheckResult{}, false
}

func (s *Service) runUpdaterCheck(ctx context.Context) (updater.CheckResult, error) {
	return s.runUpdaterCheckCached(ctx, true)
}

func (s *Service) runUpdaterCheckCached(ctx context.Context, forceRefresh bool) (updater.CheckResult, error) {
	if s.updCheckFn != nil {
		if !forceRefresh {
			s.updCacheMu.RLock()
			if !s.lastUpdCheckAt.IsZero() && time.Since(s.lastUpdCheckAt) < updaterServiceCacheTTL {
				cached := s.lastUpdCheck
				s.updCacheMu.RUnlock()
				return cached, nil
			}
			s.updCacheMu.RUnlock()
		}
		res, err := s.updCheckFn(ctx)
		if err == nil {
			s.rememberUpdaterCheck(res)
		}
		return res, err
	}
	if s.upd == nil {
		return updater.CheckResult{}, errors.New("更新服务未初始化")
	}
	res, err := s.upd.CheckCached(ctx, forceRefresh)
	if err == nil {
		s.rememberUpdaterCheck(res)
	}
	return res, err
}

func fallbackCheckResultFromPeers(curVer string, st *domain.SyncStatus) updater.CheckResult {
	cur := normalizeSemverTag(curVer)
	best := cur
	consider := func(raw string) {
		v := normalizeSemverTag(raw)
		if v == "" {
			return
		}
		if best == "" || updater.CompareVersions(v, best) > 0 {
			best = v
		}
	}
	if st != nil {
		for _, p := range st.Peers {
			consider(p.AppVersion)
			consider(p.UpdateTargetVersion)
		}
	}
	return updater.CheckResult{
		CurrentVersion: cur,
		LatestVersion:  best,
		HasUpdate:      best != "" && cur != "" && updater.CompareVersions(best, cur) > 0,
	}
}

func (s *Service) runUpdaterDownloadAndInstall(ctx context.Context, onProgress func(updater.ProgressEvent)) (updater.ApplyResult, error) {
	if s.updDownloadInstallFn != nil {
		return s.updDownloadInstallFn(ctx, onProgress)
	}
	if s.upd == nil {
		return updater.ApplyResult{}, errors.New("更新服务未初始化")
	}
	return s.upd.DownloadAndInstall(ctx, onProgress)
}

func (s *Service) countLocalActiveRuns(ctx context.Context) int {
	if s.store == nil {
		return 0
	}
	tasks, err := listTasksByStatusesFast(ctx, s.store, domain.StatusRunning, domain.StatusNeedsMe)
	if err != nil {
		return 0
	}
	selfID := s.currentSelfHostID(ctx)
	count := 0
	for _, t := range tasks {
		if t.Status != domain.StatusRunning && t.Status != domain.StatusNeedsMe {
			continue
		}
		owner := strings.TrimSpace(t.OwnerHostID)
		if owner != "" && selfID != "" && !strings.EqualFold(owner, selfID) {
			continue
		}
		count++
	}
	return count
}

func (s *Service) reportSelfUpdateProgress(state, targetVersion, errMsg string, progress int) {
	now := time.Now().UTC()
	s.selfUpdMu.Lock()
	s.selfUpdState = state
	s.selfUpdProgress = progress
	if strings.TrimSpace(targetVersion) != "" {
		s.selfUpdTargetVer = strings.TrimSpace(targetVersion)
	}
	s.selfUpdError = strings.TrimSpace(errMsg)
	s.selfUpdUpdatedAt = now
	s.selfUpdMu.Unlock()

	if syncEng := s.currentSyncEngine(); syncEng != nil {
		syncEng.SetSelfUpdateProgress(state, strings.TrimSpace(targetVersion), strings.TrimSpace(errMsg), progress)
	}
}

func (s *Service) selfUpdateSnapshot() (inFlight bool, state string, progress int, targetVer, errMsg string, updatedAt time.Time) {
	s.selfUpdMu.Lock()
	defer s.selfUpdMu.Unlock()
	return s.selfUpdInFlight, s.selfUpdState, s.selfUpdProgress, s.selfUpdTargetVer, s.selfUpdError, s.selfUpdUpdatedAt
}

// GetSelfUpdateStatus returns this host's current self-update progress and version for peer queries.
func (s *Service) GetSelfUpdateStatus(ctx context.Context) map[string]any {
	inFlight, state, progress, targetVer, errMsg, updatedAt := s.selfUpdateSnapshot()
	if state == "" {
		state = "idle"
	}
	out := map[string]any{
		"hostId":              s.currentSelfHostID(ctx),
		"appVersion":          buildinfo.Version,
		"inFlight":            inFlight,
		"activeRuns":          s.countLocalActiveRuns(ctx),
		"updateState":         state,
		"updateProgress":      progress,
		"updateTargetVersion": targetVer,
		"updateError":         errMsg,
	}
	if !updatedAt.IsZero() {
		out["updateUpdatedAt"] = updatedAt
	}
	return out
}

func mapProgressStageToSyncState(stage string) string {
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case "downloading":
		return "downloading"
	case "verifying", "extracting", "installing", "done":
		return "installing"
	case "error":
		return "failed"
	default:
		return "downloading"
	}
}

// StartControlledSelfUpdate triggers an async, mutex-protected self-update on this host.
// When local active runs exist and !force, it declines cleanly with busy=true so the caller can decide.
func (s *Service) StartControlledSelfUpdate(ctx context.Context, targetVersion string, force bool, triggerSource string) map[string]any {
	targetVersion = strings.TrimSpace(targetVersion)
	activeRuns := s.countLocalActiveRuns(ctx)
	if activeRuns > 0 && !force {
		return map[string]any{
			"accepted":   false,
			"busy":       true,
			"activeRuns": activeRuns,
			"status":     "busy",
			"message":    fmt.Sprintf("本机有 %d 个运行中任务，为防中断未自动升级（可选择强制更新）", activeRuns),
		}
	}
	curVer := strings.TrimSpace(buildinfo.Version)
	if targetVersion != "" && !force && curVer != "" && updater.CompareVersions(curVer, targetVersion) >= 0 {
		return map[string]any{
			"accepted":       true,
			"alreadyLatest":  true,
			"status":         "up_to_date",
			"currentVersion": curVer,
			"targetVersion":  targetVersion,
			"message":        fmt.Sprintf("当前版本 v%s 已是最新", strings.TrimPrefix(curVer, "v")),
		}
	}

	s.selfUpdMu.Lock()
	if s.selfUpdInFlight {
		curState := s.selfUpdState
		curProg := s.selfUpdProgress
		curTarget := s.selfUpdTargetVer
		s.selfUpdMu.Unlock()
		return map[string]any{
			"accepted":          true,
			"alreadyInProgress": true,
			"status":            curState,
			"progress":          curProg,
			"targetVersion":     curTarget,
			"message":           "更新已在进行中",
		}
	}
	s.selfUpdInFlight = true
	s.selfUpdState = "downloading"
	s.selfUpdProgress = 5
	s.selfUpdTargetVer = targetVersion
	s.selfUpdError = ""
	s.selfUpdUpdatedAt = time.Now().UTC()
	s.selfUpdMu.Unlock()

	// Synchronously flush initial downloading state to profile.enc before spawning goroutine.
	if syncEng := s.currentSyncEngine(); syncEng != nil {
		syncEng.SetSelfUpdateProgress("downloading", targetVersion, "", 5)
	}
	if s.ctrl != nil {
		s.ctrl.PushEvent("update:progress", updater.ProgressEvent{
			Stage:   "downloading",
			Percent: 5,
			Message: "收到升级指令，正在连接 GitHub 下载更新...",
		})
	}

	go func() {
		defer func() {
			s.selfUpdMu.Lock()
			if s.selfUpdState != "restarting" {
				s.selfUpdInFlight = false
			}
			s.selfUpdMu.Unlock()
		}()

		uCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()

		res, err := s.runUpdaterDownloadAndInstall(uCtx, func(ev updater.ProgressEvent) {
			pct := ev.Percent
			if pct < 5 && ev.Stage == "downloading" {
				pct = 5
			}
			if pct > 99 && ev.Stage != "done" {
				pct = 99
			}
			s.reportSelfUpdateProgress(mapProgressStageToSyncState(ev.Stage), targetVersion, "", pct)
			if s.ctrl != nil {
				s.ctrl.PushEvent("update:progress", ev)
			}
		})
		if err != nil {
			s.selfUpdMu.Lock()
			s.selfUpdInFlight = false
			s.selfUpdMu.Unlock()
			s.reportSelfUpdateProgress("failed", targetVersion, err.Error(), 0)
			if s.ctrl != nil {
				s.ctrl.PushEvent("update:progress", updater.ProgressEvent{
					Stage:   "error",
					Percent: 0,
					Message: "更新失败：" + err.Error(),
				})
			}
			return
		}
		if res.NeedExit {
			s.reportSelfUpdateProgress("restarting", targetVersion, "", 100)
			if s.ctrl != nil {
				s.ctrl.PushEvent("update:progress", updater.ProgressEvent{
					Stage:   "done",
					Percent: 100,
					Message: "更新就绪，正在重启星舵...",
				})
			}
			// Give profile.enc 600ms to flush the "restarting" status to the sync mailbox before exiting.
			time.Sleep(600 * time.Millisecond)
			if s.updQuitFn != nil {
				s.updQuitFn()
				return
			}
			if s.sched != nil {
				s.sched.PrepareQuit(context.Background(), true)
			}
			if s.ctrl != nil {
				s.ctrl.ForceQuit()
			}
			return
		}
		s.selfUpdMu.Lock()
		s.selfUpdInFlight = false
		s.selfUpdMu.Unlock()
		s.reportSelfUpdateProgress("idle", targetVersion, "", 100)
	}()

	return map[string]any{
		"accepted":      true,
		"busy":          false,
		"status":        "downloading",
		"progress":      5,
		"targetVersion": targetVersion,
		"source":        triggerSource,
		"message":       "已启动下载并安装更新",
	}
}

// HandleRemoteUpdateCommand executes a remote update instruction delivered via the encrypted Sync Mailbox.
func (s *Service) HandleRemoteUpdateCommand(ctx context.Context, cmd domain.RemoteUpdateCommand) {
	if s == nil {
		return
	}
	now := time.Now().UTC()
	if !cmd.ExpiresAt.IsZero() && now.After(cmd.ExpiresAt.UTC()) {
		return
	}
	selfID := s.currentSelfHostID(ctx)
	targetID := strings.TrimSpace(cmd.TargetHostID)
	if selfID != "" && targetID != "" && !strings.EqualFold(targetID, selfID) {
		return
	}
	reqID := strings.TrimSpace(cmd.RequestID)
	if reqID != "" {
		s.selfUpdMu.Lock()
		if s.selfUpdSeenReqIDs == nil {
			s.selfUpdSeenReqIDs = make(map[string]time.Time)
		}
		for k, ts := range s.selfUpdSeenReqIDs {
			if now.Sub(ts) > 2*time.Hour {
				delete(s.selfUpdSeenReqIDs, k)
			}
		}
		if _, dup := s.selfUpdSeenReqIDs[reqID]; dup {
			s.selfUpdMu.Unlock()
			return
		}
		s.selfUpdSeenReqIDs[reqID] = now
		s.selfUpdMu.Unlock()
	}

	res := s.StartControlledSelfUpdate(ctx, cmd.TargetVersion, cmd.Force, "sync_mailbox")
	if busy, _ := res["busy"].(bool); busy {
		msg, _ := res["message"].(string)
		s.reportSelfUpdateProgress("busy", cmd.TargetVersion, msg, 0)
	}
}

func (s *Service) checkMultiHostUpdates(ctx context.Context, pollOnly, forceRefresh bool) (MultiHostUpdateCheckResult, error) {
	syncEng := s.currentSyncEngine()
	connMgr := s.currentConnectManager()
	if syncEng != nil && (pollOnly || forceRefresh) {
		pCtx, pCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		syncEng.RefreshPeerProfiles(pCtx)
		pCancel()
	}
	st := s.currentSyncStatus(ctx)

	var (
		chk          updater.CheckResult
		checkWarning string
		fromCache    bool
	)
	if pollOnly {
		if cached, ok := s.lastKnownUpdaterCheck(); ok {
			chk = cached
			fromCache = true
		} else {
			chk = fallbackCheckResultFromPeers(buildinfo.Version, st)
			fromCache = true
		}
	} else {
		cCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		var err error
		chk, err = s.runUpdaterCheckCached(cCtx, forceRefresh)
		if err != nil {
			if cached, ok := s.lastKnownUpdaterCheck(); ok {
				chk = cached
				fromCache = true
				checkWarning = err.Error()
			} else {
				fallback := fallbackCheckResultFromPeers(buildinfo.Version, st)
				if fallback.LatestVersion != "" || fallback.CurrentVersion != "" {
					chk = fallback
					fromCache = true
					checkWarning = err.Error()
				} else {
					return MultiHostUpdateCheckResult{}, err
				}
			}
		}
	}

	now := time.Now().UTC()
	curVer := strings.TrimSpace(chk.CurrentVersion)
	if curVer == "" {
		curVer = strings.TrimSpace(buildinfo.Version)
	}
	latestVer := strings.TrimSpace(chk.LatestVersion)

	selfHostID := s.currentSelfHostID(ctx)
	selfHostName := ""
	if st != nil {
		if strings.TrimSpace(st.HostID) != "" {
			selfHostID = strings.TrimSpace(st.HostID)
		}
		selfHostName = strings.TrimSpace(st.HostName)
	}
	if selfHostName == "" {
		if hn, hErr := os.Hostname(); hErr == nil {
			selfHostName = strings.TrimSpace(hn)
		}
	}
	if selfHostName == "" {
		selfHostName = "本机"
	}

	peerByID := make(map[string]domain.SyncPeerProfile)
	if st != nil {
		for _, p := range st.Peers {
			if hid := strings.TrimSpace(p.HostID); hid != "" {
				peerByID[strings.ToLower(hid)] = p
			}
		}
	}

	_, selfUpdState, selfUpdProg, selfUpdTarget, selfUpdErr, selfUpdAt := s.selfUpdateSnapshot()
	selfActiveRuns := s.countLocalActiveRuns(ctx)
	selfConnectEnabled := connMgr != nil && connMgr.IsEnabled()

	peers := make([]MultiHostPeerUpdateInfo, 0)
	seen := make(map[string]bool)

	addDesktopEntry := func(hostID, hostName string, isSelf bool, prof *domain.SyncPeerProfile) {
		lk := strings.ToLower(strings.TrimSpace(hostID))
		if lk != "" {
			if seen[lk] {
				return
			}
			seen[lk] = true
		}
		info := MultiHostPeerUpdateInfo{
			HostID:   strings.TrimSpace(hostID),
			HostName: strings.TrimSpace(hostName),
			Role:     domain.SyncRoleDesktopAdmin,
			IsSelf:   isSelf,
		}
		if info.HostName == "" {
			info.HostName = info.HostID
		}
		if isSelf {
			info.Online = true
			info.ConnectEnabled = selfConnectEnabled
			info.AppVersion = curVer
			info.SupportsRemoteUpdate = true
			info.ActiveRuns = selfActiveRuns
			info.UpdateState = selfUpdState
			info.UpdateProgress = selfUpdProg
			info.UpdateTargetVersion = selfUpdTarget
			info.UpdateError = selfUpdErr
			if !selfUpdAt.IsZero() {
				tCopy := selfUpdAt
				info.UpdateUpdatedAt = &tCopy
			}
			if latestVer != "" && curVer != "" {
				info.NeedsUpdate = updater.CompareVersions(curVer, latestVer) < 0
			} else {
				info.NeedsUpdate = chk.HasUpdate
			}
		} else if prof != nil {
			if strings.TrimSpace(prof.HostName) != "" {
				info.HostName = strings.TrimSpace(prof.HostName)
			}
			info.Online = prof.Online
			info.ConnectEnabled = prof.ConnectEnabled != nil && *prof.ConnectEnabled
			info.AppVersion = strings.TrimSpace(prof.AppVersion)
			info.SupportsRemoteUpdate, info.RemoteUpdateHint = peerSupportsRemoteAutoUpdate(info.AppVersion)
			info.ActiveRuns = prof.ActiveRuns
			if !prof.LastHeartbeat.IsZero() {
				tCopy := prof.LastHeartbeat
				info.LastHeartbeat = &tCopy
			}
			info.UpdateState = strings.TrimSpace(prof.UpdateState)
			info.UpdateProgress = prof.UpdateProgress
			info.UpdateTargetVersion = strings.TrimSpace(prof.UpdateTargetVersion)
			info.UpdateError = strings.TrimSpace(prof.UpdateError)
			if !prof.UpdateUpdatedAt.IsZero() {
				tCopy := prof.UpdateUpdatedAt
				info.UpdateUpdatedAt = &tCopy
			}
			if latestVer != "" && info.AppVersion != "" {
				info.NeedsUpdate = updater.CompareVersions(info.AppVersion, latestVer) < 0
			}
		} else {
			info.SupportsRemoteUpdate = true
		}
		peers = append(peers, info)
	}

	if st != nil && len(st.Members) > 0 {
		for _, m := range st.Members {
			if strings.TrimSpace(m.Role) != domain.SyncRoleDesktopAdmin {
				continue
			}
			isSelf := selfHostID != "" && strings.EqualFold(strings.TrimSpace(m.HostID), selfHostID)
			var profPtr *domain.SyncPeerProfile
			if p, ok := peerByID[strings.ToLower(strings.TrimSpace(m.HostID))]; ok {
				pCopy := p
				profPtr = &pCopy
			}
			addDesktopEntry(m.HostID, m.HostName, isSelf, profPtr)
		}
		// Include any desktop peers present in heartbeats even if members list lags briefly.
		for _, p := range st.Peers {
			if strings.TrimSpace(p.Role) != "" && strings.TrimSpace(p.Role) != domain.SyncRoleDesktopAdmin {
				continue
			}
			isSelf := selfHostID != "" && strings.EqualFold(strings.TrimSpace(p.HostID), selfHostID)
			pCopy := p
			addDesktopEntry(p.HostID, p.HostName, isSelf, &pCopy)
		}
	}
	// Always ensure self is included in the result list.
	if selfHostID == "" || !seen[strings.ToLower(selfHostID)] {
		addDesktopEntry(selfHostID, selfHostName, true, nil)
	}

	// Probe live download/install progress directly from online Connect peers via peer.getSelfUpdateStatus
	// so the progress bar tracks real-time download % (instead of waiting on periodic mailbox profile sync).
	if connMgr != nil && len(peers) > 1 {
		var wg sync.WaitGroup
		for i := range peers {
			p := &peers[i]
			if p.IsSelf || !p.Online || !p.ConnectEnabled || !p.SupportsRemoteUpdate || p.HostID == "" {
				continue
			}
			activeSt := strings.ToLower(strings.TrimSpace(p.UpdateState))
			shouldProbe := pollOnly || forceRefresh || p.NeedsUpdate ||
				activeSt == "downloading" || activeSt == "installing" || activeSt == "restarting"
			if !shouldProbe {
				continue
			}
			wg.Add(1)
			go func(idx int, hostID string) {
				defer wg.Done()
				qCtx, qCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
				defer qCancel()
				resp, callErr := connMgr.CallPeerAction(qCtx, hostID, "peer.getSelfUpdateStatus", nil, "")
				if callErr != nil || !resp.OK {
					return
				}
				mp, ok := resp.Data.(map[string]any)
				if !ok || mp == nil {
					return
				}
				target := &peers[idx]
				if av, ok := mp["appVersion"].(string); ok && strings.TrimSpace(av) != "" {
					target.AppVersion = strings.TrimSpace(av)
					target.SupportsRemoteUpdate, target.RemoteUpdateHint = peerSupportsRemoteAutoUpdate(target.AppVersion)
					if latestVer != "" {
						target.NeedsUpdate = updater.CompareVersions(target.AppVersion, latestVer) < 0
					}
				}
				if fv, ok := mp["activeRuns"].(float64); ok {
					target.ActiveRuns = int(fv)
				} else if iv, ok := mp["activeRuns"].(int); ok {
					target.ActiveRuns = iv
				}
				if us, ok := mp["updateState"].(string); ok && strings.TrimSpace(us) != "" {
					target.UpdateState = strings.TrimSpace(us)
				}
				if fv, ok := mp["updateProgress"].(float64); ok {
					target.UpdateProgress = int(fv)
				} else if iv, ok := mp["updateProgress"].(int); ok {
					target.UpdateProgress = iv
				}
				if tv, ok := mp["updateTargetVersion"].(string); ok && strings.TrimSpace(tv) != "" {
					target.UpdateTargetVersion = strings.TrimSpace(tv)
				}
				if ue, ok := mp["updateError"].(string); ok {
					target.UpdateError = strings.TrimSpace(ue)
				}
				if tsStr, ok := mp["updateUpdatedAt"].(string); ok && strings.TrimSpace(tsStr) != "" {
					if parsed, pErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(tsStr)); pErr == nil {
						target.UpdateUpdatedAt = &parsed
					}
				}
			}(i, p.HostID)
		}
		wg.Wait()
	}

	updatableCount := 0
	remoteUpdatableCount := 0
	selfNeedsUpdate := false
	for _, p := range peers {
		if p.NeedsUpdate {
			updatableCount++
			if p.IsSelf {
				selfNeedsUpdate = true
			} else {
				remoteUpdatableCount++
			}
		}
	}

	return MultiHostUpdateCheckResult{
		CurrentVersion:       curVer,
		LatestVersion:        latestVer,
		ReleaseName:          chk.ReleaseName,
		ReleaseNotes:         chk.ReleaseNotes,
		ReleaseURL:           chk.ReleaseURL,
		HasUpdate:            chk.HasUpdate,
		CheckedAt:            now,
		HasAnyUpdate:         updatableCount > 0 || chk.HasUpdate,
		UpdatableCount:       updatableCount,
		RemoteUpdatableCount: remoteUpdatableCount,
		SelfNeedsUpdate:      selfNeedsUpdate,
		SyncEnabled:          (syncEng != nil && syncEng.IsEnabled()) || (st != nil && st.Enabled),
		CheckWarning:         checkWarning,
		FromCache:            fromCache,
		Peers:                peers,
	}, nil
}

func (s *Service) resolvePeerDisplayName(ctx context.Context, hostID string) string {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return ""
	}
	if connMgr := s.currentConnectManager(); connMgr != nil {
		if hn := strings.TrimSpace(connMgr.PeerHostName(ctx, hostID)); hn != "" {
			return hn
		}
	}
	if st := s.currentSyncStatus(ctx); st != nil {
		for _, m := range st.Members {
			if strings.EqualFold(strings.TrimSpace(m.HostID), hostID) && strings.TrimSpace(m.HostName) != "" {
				return strings.TrimSpace(m.HostName)
			}
		}
		for _, p := range st.Peers {
			if strings.EqualFold(strings.TrimSpace(p.HostID), hostID) && strings.TrimSpace(p.HostName) != "" {
				return strings.TrimSpace(p.HostName)
			}
		}
	}
	return hostID
}

func (s *Service) triggerOneRemotePeerUpdate(ctx context.Context, targetHostID, targetVersion string, force bool) MultiHostPeerTriggerResult {
	targetHostID = strings.TrimSpace(targetHostID)
	targetVersion = strings.TrimSpace(targetVersion)
	selfHostID := s.currentSelfHostID(ctx)
	if targetHostID == "" || (selfHostID != "" && strings.EqualFold(targetHostID, selfHostID)) {
		hostName := s.resolvePeerDisplayName(ctx, selfHostID)
		if hostName == "" {
			hostName = "本机"
		}
		res := s.StartControlledSelfUpdate(ctx, targetVersion, force, "local")
		accepted, _ := res["accepted"].(bool)
		busy, _ := res["busy"].(bool)
		alreadyLatest, _ := res["alreadyLatest"].(bool)
		activeRuns, _ := res["activeRuns"].(int)
		statusStr, _ := res["status"].(string)
		msg, _ := res["message"].(string)
		return MultiHostPeerTriggerResult{
			HostID:        selfHostID,
			HostName:      hostName,
			Accepted:      accepted,
			Busy:          busy,
			ActiveRuns:    activeRuns,
			AlreadyLatest: alreadyLatest,
			Channel:       "local",
			Status:        statusStr,
			TargetVersion: targetVersion,
			Message:       msg,
		}
	}

	hostName := s.resolvePeerDisplayName(ctx, targetHostID)
	connMgr := s.currentConnectManager()
	syncEng := s.currentSyncEngine()

	// 0. Guard against old remote versions (< v0.1.223) that do not support remote auto-upgrade.
	if st := s.currentSyncStatus(ctx); st != nil {
		for _, p := range st.Peers {
			if strings.EqualFold(strings.TrimSpace(p.HostID), targetHostID) {
				if ok, hint := peerSupportsRemoteAutoUpdate(p.AppVersion); !ok {
					ver := normalizeSemverTag(p.AppVersion)
					return MultiHostPeerTriggerResult{
						HostID:        targetHostID,
						HostName:      hostName,
						Accepted:      false,
						Channel:       "unsupported",
						Status:        "unsupported_version",
						TargetVersion: targetVersion,
						Message:       fmt.Sprintf("「%s」当前版本 v%s：%s", hostName, ver, hint),
					}
				}
				break
			}
		}
	}

	// 1. Prefer low-latency E2EE Connect direct peer action when Connect is configured.
	var directErr error
	if connMgr != nil {
		reqID := ""
		if tok, rErr := connectproto.RandomToken(10); rErr == nil && tok != "" {
			reqID = "upd-" + tok
		} else {
			reqID = fmt.Sprintf("upd-%d", time.Now().UnixNano())
		}
		rCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		resp, callErr := connMgr.CallPeerAction(rCtx, targetHostID, "peer.triggerSelfUpdate", map[string]any{
			"targetVersion": targetVersion,
			"force":         force,
		}, reqID)
		cancel()
		if callErr == nil {
			if resp.OK {
				mp, _ := resp.Data.(map[string]any)
				accepted, _ := mp["accepted"].(bool)
				busy, _ := mp["busy"].(bool)
				alreadyLatest, _ := mp["alreadyLatest"].(bool)
				activeRuns := 0
				if fv, ok := mp["activeRuns"].(float64); ok {
					activeRuns = int(fv)
				} else if iv, ok := mp["activeRuns"].(int); ok {
					activeRuns = iv
				}
				statusStr, _ := mp["status"].(string)
				msg, _ := mp["message"].(string)
				if busy {
					if msg == "" {
						msg = fmt.Sprintf("「%s」当前有 %d 个运行中任务，可选择强制更新", hostName, activeRuns)
					}
					return MultiHostPeerTriggerResult{
						HostID:        targetHostID,
						HostName:      hostName,
						Accepted:      false,
						Busy:          true,
						ActiveRuns:    activeRuns,
						Channel:       "connect",
						Status:        "busy",
						TargetVersion: targetVersion,
						Message:       msg,
					}
				}
				if statusStr == "" {
					if alreadyLatest {
						statusStr = "up_to_date"
					} else {
						statusStr = "downloading"
					}
				}
				if msg == "" {
					if alreadyLatest {
						msg = "已是最新"
					} else {
						msg = "已通过直连下发升级指令，对方正在下载更新"
					}
				}
				return MultiHostPeerTriggerResult{
					HostID:        targetHostID,
					HostName:      hostName,
					Accepted:      accepted || alreadyLatest,
					AlreadyLatest: alreadyLatest,
					Channel:       "connect",
					Status:        statusStr,
					TargetVersion: targetVersion,
					Message:       msg,
				}
			}
			// Peer answered with an explicit application error (do not silently mask it as unreachable).
			errMsg := strings.TrimSpace(resp.Error)
			if errMsg == "" {
				errMsg = "远端主机拒绝了更新请求"
			}
			return MultiHostPeerTriggerResult{
				HostID:        targetHostID,
				HostName:      hostName,
				Accepted:      false,
				Channel:       "connect",
				Status:        "failed",
				TargetVersion: targetVersion,
				Error:         errMsg,
				Message:       errMsg,
			}
		}
		directErr = callErr
	}

	// 2. Fallback to encrypted Sync Mailbox command when peer Connect is disabled or unreachable.
	if syncEng != nil && syncEng.IsEnabled() {
		cmd, mErr := syncEng.SendRemoteUpdateCommand(ctx, targetHostID, targetVersion, force)
		if mErr == nil {
			exp := cmd.ExpiresAt
			return MultiHostPeerTriggerResult{
				HostID:        targetHostID,
				HostName:      hostName,
				Accepted:      true,
				Channel:       "sync_mailbox",
				Status:        "queued_mailbox",
				TargetVersion: cmd.TargetVersion,
				RequestID:     cmd.RequestID,
				ExpiresAt:     &exp,
				Message:       "对方未开直连，已通过加密同步信箱下发更新指令，将在下次同步自动升级",
			}
		}
		return MultiHostPeerTriggerResult{
			HostID:        targetHostID,
			HostName:      hostName,
			Accepted:      false,
			Channel:       "sync_mailbox",
			Status:        "failed",
			TargetVersion: targetVersion,
			Error:         mErr.Error(),
			Message:       "信箱下发更新指令失败：" + mErr.Error(),
		}
	}

	errText := "远端主机不可达且未开启多端同步空间"
	if directErr != nil {
		errText = directErr.Error()
	}
	return MultiHostPeerTriggerResult{
		HostID:        targetHostID,
		HostName:      hostName,
		Accepted:      false,
		Channel:       "connect",
		Status:        "failed",
		TargetVersion: targetVersion,
		Error:         errText,
		Message:       errText,
	}
}

func (s *Service) triggerMultiHostUpdate(ctx context.Context, hostIDs []string, includeSelf bool, targetVersion string, force bool) (MultiHostBatchUpdateResult, error) {
	targetVersion = strings.TrimSpace(targetVersion)
	selfHostID := s.currentSelfHostID(ctx)

	remoteIDs := make([]string, 0, len(hostIDs))
	seen := make(map[string]bool)
	for _, rawID := range hostIDs {
		hid := strings.TrimSpace(rawID)
		if hid == "" {
			continue
		}
		if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
			includeSelf = true
			continue
		}
		lk := strings.ToLower(hid)
		if seen[lk] {
			continue
		}
		seen[lk] = true
		remoteIDs = append(remoteIDs, hid)
	}

	// When no explicit hostIds were supplied, auto-select all updatable remote desktop peers from Sync Space.
	if len(hostIDs) == 0 {
		if st := s.currentSyncStatus(ctx); st != nil {
			peerByID := make(map[string]domain.SyncPeerProfile, len(st.Peers))
			for _, p := range st.Peers {
				if hid := strings.TrimSpace(p.HostID); hid != "" {
					peerByID[strings.ToLower(hid)] = p
				}
			}
			for _, m := range st.Members {
				if strings.TrimSpace(m.Role) != domain.SyncRoleDesktopAdmin {
					continue
				}
				hid := strings.TrimSpace(m.HostID)
				if hid == "" || (selfHostID != "" && strings.EqualFold(hid, selfHostID)) {
					continue
				}
				lk := strings.ToLower(hid)
				if seen[lk] {
					continue
				}
				if p, ok := peerByID[lk]; ok {
					if canRemote, _ := peerSupportsRemoteAutoUpdate(p.AppVersion); !canRemote {
						continue
					}
					if targetVersion != "" && strings.TrimSpace(p.AppVersion) != "" && updater.CompareVersions(p.AppVersion, targetVersion) >= 0 {
						continue
					}
				}
				seen[lk] = true
				remoteIDs = append(remoteIDs, hid)
			}
		}
	}

	results := make([]MultiHostPeerTriggerResult, len(remoteIDs))
	var wg sync.WaitGroup
	for i, hid := range remoteIDs {
		idx, target := i, hid
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[idx] = s.triggerOneRemotePeerUpdate(ctx, target, targetVersion, force)
		}()
	}
	wg.Wait()

	out := MultiHostBatchUpdateResult{
		TargetVersion: targetVersion,
		IncludeSelf:   includeSelf,
		Results:       results,
	}
	for _, r := range results {
		switch {
		case r.Busy:
			out.BusyCount++
		case r.Accepted:
			out.AcceptedCount++
			if r.Channel == "sync_mailbox" {
				out.MailboxCount++
			}
		default:
			out.FailedCount++
		}
	}
	// Never terminate this host process inside triggerMultiHostUpdate — return all remote results cleanly
	// so the frontend can display remote statuses first and then call downloadAndInstallUpdate for self!
	return out, nil
}
