package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/sysutil"
)

// GetTaskDevOpsStatus returns the Yunxiao Codeup MR & Flow pipeline status for a task,
// serving a 2-minute cache when fresh and healthy unless forceRefresh is true.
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
	var discoveredFiles []domain.FileChange
	scannedGit := false
	if (forceRefresh || len(taskCopy.Files) == 0) && gitOpsResolveTaskWorkspace(&taskCopy) != "" {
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

	shouldFetchYunxiao := cfg.EffectiveFeatures().DevOpsPipeline &&
		strings.TrimSpace(cfg.YunxiaoEndpoint) != "" &&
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
		}
		if strings.TrimSpace(cur.BranchName) == "" && strings.TrimSpace(statusCopy.Branch) != "" {
			cur.BranchName = strings.TrimSpace(statusCopy.Branch)
			changed = true
		}
		if scannedGit && (forceRefresh || len(cur.Files) == 0) {
			if len(discoveredFiles) > 0 {
				cur.Files = discoveredFiles
				changed = true
			} else if forceRefresh && len(cur.Files) > 0 {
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

func devopsDetectTaskBranch(ctx context.Context, t *domain.Task) string {
	if t == nil {
		return ""
	}
	dirs := []string{t.WorkspacePath, t.RepoPath}
	for _, r := range gitOpsDiscoverTaskRepos(ctx, t) {
		dirs = append(dirs, r.Dir)
	}
	localBranch := devopsDetectGitBranch(ctx, dirs...)
	if localBranch != "" && !gitOpsIsGenericBranchName(localBranch) {
		return localBranch
	}
	if hinted := sources.ExtractDevOpsBranchHint(*t); hinted != "" {
		return hinted
	}
	return localBranch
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
		cmd := exec.CommandContext(gitCtx, "git", "rev-parse", "--abbrev-ref", "HEAD")
		cmd.Dir = dir
		sysutil.ConfigureCmdLifecycle(cmd)
		out, runErr := cmd.Output()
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
