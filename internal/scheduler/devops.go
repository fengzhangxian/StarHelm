package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

// RefreshTaskGitChanges performs a pure local Git file & branch scan for the Review Workbench,
// completely decoupled from Yunxiao or any remote DevOps platform.
func (s *Scheduler) RefreshTaskGitChanges(ctx context.Context, taskID string, forceRefresh bool) ([]domain.FileChange, string, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return nil, "", errors.New("taskId 不能为空")
	}
	t, err := s.store.GetTask(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if t == nil {
		return nil, "", fmt.Errorf("任务不存在: %s", id)
	}

	taskCopy := *t
	ownedByOther := s.isOwnedByOtherHost(taskCopy.OwnerHostID)
	hasLocalWS := devopsHasLocalWorkspaceDir(&taskCopy)
	var discoveredFiles []domain.FileChange
	scannedGit := false
	if (forceRefresh || len(taskCopy.Files) == 0) && gitOpsResolveTaskWorkspace(&taskCopy) != "" && !(ownedByOther && !hasLocalWS) {
		gCtx, gCancel := context.WithTimeout(ctx, 8*time.Second)
		discoveredFiles = s.CollectTaskGitChanges(gCtx, &taskCopy)
		gCancel()
		scannedGit = true
		if len(discoveredFiles) > 0 {
			taskCopy.Files = discoveredFiles
		}
	}
	detectedBranch := strings.TrimSpace(taskCopy.BranchName)
	if detectedBranch == "" {
		if detected := devopsDetectTaskBranch(ctx, &taskCopy); detected != "" {
			detectedBranch = detected
		}
	}

	if _, uErr := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
		changed := false
		if strings.TrimSpace(cur.BranchName) == "" && detectedBranch != "" {
			cur.BranchName = detectedBranch
			changed = true
		}
		if scannedGit && (forceRefresh || len(cur.Files) == 0) {
			if len(discoveredFiles) > 0 {
				cur.Files = discoveredFiles
				changed = true
			} else if forceRefresh && len(cur.Files) > 0 && !s.isOwnedByOtherHost(cur.OwnerHostID) {
				cur.Files = nil
				changed = true
			}
		}
		if changed {
			cur.UpdatedAt = time.Now().UTC()
		}
		return changed, nil
	}); uErr != nil {
		return discoveredFiles, detectedBranch, uErr
	}

	s.emit("state:changed", nil)
	return taskCopy.Files, detectedBranch, nil
}

// GetTaskDevOpsStatus returns the optional Yunxiao Codeup MR & Flow pipeline status for a task,
// serving a 2-minute cache when fresh and healthy unless forceRefresh is true.
// When Yunxiao is not configured, it cleanly skips remote calls without erroring and only updates local Git metadata.
func (s *Scheduler) GetTaskDevOpsStatus(ctx context.Context, taskID string, forceRefresh bool) (domain.DevOpsStatus, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return domain.DevOpsStatus{}, errors.New("taskId 不能为空")
	}
	t, err := s.store.GetTask(ctx, id)
	if err != nil {
		return domain.DevOpsStatus{}, err
	}
	if t == nil {
		return domain.DevOpsStatus{}, fmt.Errorf("任务不存在: %s", id)
	}

	if !forceRefresh && t.DevOps != nil && time.Since(t.DevOps.CheckedAt) < 2*time.Minute && strings.TrimSpace(t.DevOps.Error) == "" {
		if len(t.Files) > 0 || gitOpsResolveTaskWorkspace(t) == "" {
			return *t.DevOps, nil
		}
	}

	taskCopy := *t
	ownedByOther := s.isOwnedByOtherHost(taskCopy.OwnerHostID)
	hasLocalWS := devopsHasLocalWorkspaceDir(&taskCopy)
	var discoveredFiles []domain.FileChange
	scannedGit := false
	if (forceRefresh || len(taskCopy.Files) == 0) && gitOpsResolveTaskWorkspace(&taskCopy) != "" && !(ownedByOther && !hasLocalWS) {
		gCtx, gCancel := context.WithTimeout(ctx, 8*time.Second)
		discoveredFiles = s.CollectTaskGitChanges(gCtx, &taskCopy)
		gCancel()
		scannedGit = true
		if len(discoveredFiles) > 0 {
			taskCopy.Files = discoveredFiles
		}
	}
	if strings.TrimSpace(taskCopy.BranchName) == "" {
		if detected := devopsDetectTaskBranch(ctx, &taskCopy); detected != "" {
			taskCopy.BranchName = detected
		}
	}

	cfg, cfgErr := s.store.LoadSettings(ctx)
	if cfgErr != nil {
		cfg = domain.DefaultSettings()
	}

	yunxiaoReady := sources.IsSourceConfigured(cfg, "yunxiao")
	shouldFetchYunxiao := cfg.EffectiveFeatures().DevOpsPipeline &&
		yunxiaoReady &&
		(taskCopy.Source == domain.SourceYunxiao || taskCopy.DevOps != nil || !gitOpsIsGenericBranchName(taskCopy.BranchName))

	var status domain.DevOpsStatus
	if shouldFetchYunxiao {
		status = sources.FetchYunxiaoDevOpsStatus(ctx, cfg, taskCopy)
	} else {
		status = domain.DevOpsStatus{
			Branch:    strings.TrimSpace(taskCopy.BranchName),
			CheckedAt: time.Now().UTC(),
		}
	}
	statusCopy := status

	if _, uErr := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
		changed := false
		if shouldFetchYunxiao {
			cur.DevOps = &statusCopy
			changed = true
		} else if !yunxiaoReady && cur.DevOps != nil && strings.TrimSpace(cur.DevOps.Error) != "" &&
			strings.TrimSpace(cur.DevOps.MRURL) == "" && strings.TrimSpace(cur.DevOps.PipelineURL) == "" {
			// Clear stale remote error stub when Yunxiao is not configured.
			cur.DevOps = nil
			changed = true
		}
		if strings.TrimSpace(cur.BranchName) == "" && strings.TrimSpace(statusCopy.Branch) != "" {
			cur.BranchName = strings.TrimSpace(statusCopy.Branch)
			changed = true
		}
		if scannedGit && (forceRefresh || len(cur.Files) == 0) {
			if len(discoveredFiles) > 0 {
				cur.Files = discoveredFiles
				changed = true
			} else if forceRefresh && len(cur.Files) > 0 && !s.isOwnedByOtherHost(cur.OwnerHostID) {
				cur.Files = nil
				changed = true
			}
		}
		if changed {
			cur.UpdatedAt = time.Now().UTC()
		}
		return changed, nil
	}); uErr != nil {
		return status, uErr
	}

	s.emit("state:changed", nil)
	return status, nil
}

func devopsHasLocalWorkspaceDir(t *domain.Task) bool {
	ws := gitOpsResolveTaskWorkspace(t)
	if ws == "" {
		return false
	}
	info, err := os.Stat(ws)
	return err == nil && info.IsDir()
}

func devopsDetectTaskBranch(ctx context.Context, t *domain.Task) string {
	if t == nil {
		return ""
	}
	// 1. Direct git repo on WorkspacePath / RepoPath takes top priority.
	directBranch := devopsDetectGitBranch(ctx, t.WorkspacePath, t.RepoPath)
	if directBranch != "" && !gitOpsIsGenericBranchName(directBranch) {
		return directBranch
	}
	// 2. For multi-repo parent workspaces (where WorkspacePath itself is not a git repo),
	// prefer explicit branch hints from the task itself BEFORE scanning child repos,
	// and only inspect child repos touched by task.Files so an unrelated sibling repo (e.g. docs/)
	// checked out on a stale branch never hijacks this task's branch.
	if hinted := sources.ExtractDevOpsBranchHint(*t); hinted != "" {
		return hinted
	}
	touchedRepos := map[string]bool{}
	for _, f := range t.Files {
		norm := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(f.Path), "\\", "/"), "./")
		if idx := strings.IndexByte(norm, '/'); idx > 0 {
			touchedRepos[strings.ToLower(norm[:idx])] = true
		}
	}
	if len(touchedRepos) > 0 {
		var dirs []string
		for _, r := range gitOpsDiscoverTaskRepos(ctx, t) {
			if touchedRepos[strings.ToLower(strings.TrimSpace(r.Name))] {
				dirs = append(dirs, r.Dir)
			}
		}
		if b := devopsDetectGitBranch(ctx, dirs...); b != "" && !gitOpsIsGenericBranchName(b) {
			return b
		}
	}
	return directBranch
}

func devopsDetectGitBranch(ctx context.Context, dirs ...string) string {
	fallback := ""
	for _, rawDir := range dirs {
		dir := strings.TrimSpace(rawDir)
		if dir == "" {
			continue
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		gitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		out, _, runErr := runGitHidden(gitCtx, dir, "", "rev-parse", "--abbrev-ref", "HEAD")
		cancel()
		if runErr != nil {
			continue
		}
		branch := strings.TrimSpace(string(out))
		if branch == "" || strings.EqualFold(branch, "HEAD") {
			continue
		}
		if !gitOpsIsGenericBranchName(branch) {
			return branch
		}
		if fallback == "" {
			fallback = branch
		}
	}
	return fallback
}
