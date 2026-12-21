package scheduler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

const (
	gitOpsMaxDiffBytes        = 64 * 1024
	gitOpsMaxNewFileDiffBytes = 40 * 1024
	gitOpsCmdTimeout          = 15 * time.Second
)

type gitOpsStatusEntry struct {
	X            byte
	Y            byte
	RelPath      string
	OrigRelPath  string
	Untracked    bool
	AddedInIndex bool
}

type gitOpsChecklistAIItem struct {
	ID          string   `json:"id"`
	Requirement string   `json:"requirement"`
	Status      string   `json:"status"`
	Files       []string `json:"files"`
	Evidence    string   `json:"evidence"`
}

type gitOpsChecklistAIResp struct {
	Summary string                  `json:"summary"`
	Items   []gitOpsChecklistAIItem `json:"items"`
}

// CaptureWorkspaceBaseline snapshots the repository HEAD, branch, and pre-existing dirty/untracked
// file SHA-256 hashes before agent dispatch so surgical rollback never touches user edits (#14).
// Returns (nil, nil) gracefully if repoPath is empty or not a git repository.
func CaptureWorkspaceBaseline(ctx context.Context, repoPath string) (*domain.WorkspaceBaseline, error) {
	rp := strings.TrimSpace(repoPath)
	if rp == "" {
		return nil, nil
	}
	absRepo, err := filepath.Abs(rp)
	if err != nil {
		return nil, err
	}
	info, statErr := os.Stat(absRepo)
	if statErr != nil || !info.IsDir() {
		return nil, nil
	}
	if !gitOpsIsGitRepo(ctx, absRepo) {
		// Support multi-repo parent workspaces (containing immediate child .git repos) with bounded concurrency.
		dirEnts, rErr := os.ReadDir(absRepo)
		if rErr != nil {
			return nil, nil
		}
		var childRepos []string
		for _, ent := range dirEnts {
			if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
				continue
			}
			if _, sErr := os.Stat(filepath.Join(absRepo, ent.Name(), ".git")); sErr == nil {
				childRepos = append(childRepos, ent.Name())
				if len(childRepos) >= 16 {
					break
				}
			}
		}
		if len(childRepos) == 0 {
			return nil, nil
		}
		bCtx, bCancel := gitOpsTimeoutCtx(ctx, 3*time.Second)
		defer bCancel()
		type childRes struct {
			dirty map[string]string
		}
		results := make([]childRes, len(childRepos))
		var wg sync.WaitGroup
		wg.Add(len(childRepos))
		for i, name := range childRepos {
			go func(idx int, repoName string) {
				defer wg.Done()
				cDir := filepath.Join(absRepo, repoName)
				out, sErr := gitOpsRun(bCtx, cDir, "-c", "core.quotepath=false", "status", "--porcelain=v1", "-uall")
				if sErr != nil || strings.TrimSpace(out) == "" {
					return
				}
				ents := gitOpsParseStatusPorcelain(out)
				if len(ents) == 0 {
					return
				}
				m := make(map[string]string, len(ents))
				for _, e := range ents {
					if e.RelPath != "" {
						m[repoName+"/"+e.RelPath] = gitOpsHashFile(filepath.Join(cDir, filepath.FromSlash(e.RelPath)))
					}
					if e.OrigRelPath != "" && e.OrigRelPath != e.RelPath {
						key := repoName + "/" + e.OrigRelPath
						if _, ok := m[key]; !ok {
							m[key] = gitOpsHashFile(filepath.Join(cDir, filepath.FromSlash(e.OrigRelPath)))
						}
					}
				}
				results[idx].dirty = m
			}(i, name)
		}
		wg.Wait()
		preExisting := make(map[string]string)
		for _, r := range results {
			for k, v := range r.dirty {
				preExisting[k] = v
			}
		}
		return &domain.WorkspaceBaseline{
			RepoPath:         absRepo,
			PreExistingDirty: preExisting,
			CapturedAt:       time.Now().UTC(),
		}, nil
	}

	commit := ""
	if out, cErr := gitOpsRun(ctx, absRepo, "rev-parse", "HEAD"); cErr == nil {
		commit = strings.TrimSpace(out)
	}

	branch := ""
	if out, bErr := gitOpsRun(ctx, absRepo, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil {
		branch = strings.TrimSpace(out)
	} else if out2, bErr2 := gitOpsRun(ctx, absRepo, "symbolic-ref", "--short", "HEAD"); bErr2 == nil {
		branch = strings.TrimSpace(out2)
	}

	statusOut, err := gitOpsRun(ctx, absRepo, "-c", "core.quotepath=false", "status", "--porcelain=v1", "-uall")
	if err != nil {
		return nil, fmt.Errorf("捕获工作区基线失败：%w", err)
	}

	entries := gitOpsParseStatusPorcelain(statusOut)
	preExisting := make(map[string]string, len(entries))
	for _, e := range entries {
		if e.RelPath != "" {
			full := filepath.Join(absRepo, filepath.FromSlash(e.RelPath))
			preExisting[e.RelPath] = gitOpsHashFile(full)
		}
		if e.OrigRelPath != "" && e.OrigRelPath != e.RelPath {
			if _, exists := preExisting[e.OrigRelPath]; !exists {
				origFull := filepath.Join(absRepo, filepath.FromSlash(e.OrigRelPath))
				preExisting[e.OrigRelPath] = gitOpsHashFile(origFull)
			}
		}
	}

	return &domain.WorkspaceBaseline{
		RepoPath:         absRepo,
		Commit:           commit,
		Branch:           branch,
		PreExistingDirty: preExisting,
		CapturedAt:       time.Now().UTC(),
	}, nil
}

// CaptureWorkspaceBaseline delegates to package-level CaptureWorkspaceBaseline for Scheduler callers (#14).
func (s *Scheduler) CaptureWorkspaceBaseline(ctx context.Context, repoPath string) (*domain.WorkspaceBaseline, error) {
	return CaptureWorkspaceBaseline(ctx, repoPath)
}

// PreviewAgentRollback inspects current git status against the task's pre-dispatch baseline and
// separates agent-touched files (ToRevert / ToDelete) from protected user edits (#14).
func (s *Scheduler) PreviewAgentRollback(ctx context.Context, taskID string) (domain.RollbackPreview, error) {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil {
		return domain.RollbackPreview{}, err
	}
	if t == nil {
		return domain.RollbackPreview{}, errors.New("任务不存在")
	}

	wsPath := gitOpsResolveTaskWorkspace(t)
	if wsPath == "" {
		return domain.RollbackPreview{}, errors.New("任务未关联本地工作区或仓库")
	}
	absWS, err := filepath.Abs(wsPath)
	if err != nil {
		return domain.RollbackPreview{}, err
	}
	repos := gitOpsDiscoverTaskRepos(ctx, t)
	if len(repos) == 0 {
		return domain.RollbackPreview{}, fmt.Errorf("工作区不是有效的 Git 仓库：%s", absWS)
	}

	var entries []gitOpsStatusEntry
	for _, r := range repos {
		statusOut, sErr := gitOpsRun(ctx, r.Dir, "-c", "core.quotepath=false", "status", "--porcelain=v1", "-uall")
		if sErr != nil {
			if len(repos) == 1 {
				return domain.RollbackPreview{}, fmt.Errorf("读取工作区 Git 状态失败：%w", sErr)
			}
			continue
		}
		for _, e := range gitOpsParseStatusPorcelain(statusOut) {
			if r.Name != "" {
				if e.RelPath != "" {
					e.RelPath = r.Name + "/" + e.RelPath
				}
				if e.OrigRelPath != "" {
					e.OrigRelPath = r.Name + "/" + e.OrigRelPath
				}
			}
			entries = append(entries, e)
		}
	}

	preview := domain.RollbackPreview{
		TaskID:             t.ID,
		WorkspacePath:      absWS,
		ToRevert:           []string{},
		ToDelete:           []string{},
		ProtectedUserFiles: []string{},
	}

	if t.Baseline != nil {
		preview.BaselineBranch = t.Baseline.Branch
		preview.BaselineCommit = t.Baseline.Commit
		pre := t.Baseline.PreExistingDirty
		for _, e := range entries {
			if e.RelPath == "" {
				continue
			}
			if _, protected := pre[e.RelPath]; protected {
				preview.ProtectedUserFiles = append(preview.ProtectedUserFiles, e.RelPath)
				continue
			}
			if e.OrigRelPath != "" {
				if _, protectedOrig := pre[e.OrigRelPath]; protectedOrig {
					preview.ProtectedUserFiles = append(preview.ProtectedUserFiles, e.RelPath)
					continue
				}
			}
			if e.Untracked || e.AddedInIndex {
				preview.ToDelete = append(preview.ToDelete, e.RelPath)
			} else {
				preview.ToRevert = append(preview.ToRevert, e.RelPath)
			}
		}
	} else {
		// Safe fallback when no baseline was captured: only consider files explicitly recorded in task.Files,
		// and protect every other dirty/untracked file in the workspace.
		taskFileSet := make(map[string]bool, len(t.Files))
		for _, fc := range t.Files {
			if norm := gitOpsNormalizeRel(fc.Path); norm != "" {
				taskFileSet[strings.ToLower(norm)] = true
			}
		}
		for _, e := range entries {
			if e.RelPath == "" {
				continue
			}
			if !taskFileSet[strings.ToLower(e.RelPath)] {
				preview.ProtectedUserFiles = append(preview.ProtectedUserFiles, e.RelPath)
				continue
			}
			if e.Untracked || e.AddedInIndex {
				preview.ToDelete = append(preview.ToDelete, e.RelPath)
			} else {
				preview.ToRevert = append(preview.ToRevert, e.RelPath)
			}
		}
	}

	preview.ToRevert = gitOpsUniqueSorted(preview.ToRevert)
	preview.ToDelete = gitOpsUniqueSorted(preview.ToDelete)
	preview.ProtectedUserFiles = gitOpsUniqueSorted(preview.ProtectedUserFiles)

	if t.Baseline == nil {
		preview.Summary = fmt.Sprintf("可回滚 %d 个修改文件、删除 %d 个新增文件；已保护 %d 个其他本地改动文件（无派发基线，仅匹配任务变更清单）",
			len(preview.ToRevert), len(preview.ToDelete), len(preview.ProtectedUserFiles))
	} else {
		preview.Summary = fmt.Sprintf("可回滚 %d 个修改文件、删除 %d 个新增文件；已保护 %d 个用户原有本地修改文件",
			len(preview.ToRevert), len(preview.ToDelete), len(preview.ProtectedUserFiles))
	}
	return preview, nil
}

// RollbackAgentChanges performs a surgical per-file rollback of ONLY agent-touched files,
// never running destructive repo-wide commands (`git reset --hard`, `git clean`, `git stash`)
// and strictly preserving all protected pre-existing user edits (#14).
func (s *Scheduler) RollbackAgentChanges(ctx context.Context, taskID string) (domain.RollbackResult, error) {
	preview, err := s.PreviewAgentRollback(ctx, taskID)
	if err != nil {
		return domain.RollbackResult{}, err
	}
	wsPath := preview.WorkspacePath

	res := domain.RollbackResult{
		TaskID:             taskID,
		RevertedFiles:      []string{},
		DeletedFiles:       []string{},
		ProtectedUserFiles: append([]string(nil), preview.ProtectedUserFiles...),
	}

	var errs []string

	for _, rel := range preview.ToRevert {
		_, cleanRel, pErr := gitOpsSafePathInWorkspace(wsPath, rel)
		if pErr != nil {
			errs = append(errs, fmt.Sprintf("跳过非法路径 %s: %v", rel, pErr))
			continue
		}
		repoDir, repoRel, isGit, rErr := gitOpsResolveFileRepo(ctx, wsPath, cleanRel)
		if rErr != nil || !isGit {
			errs = append(errs, fmt.Sprintf("回滚 %s 失败: 无法定位所属 Git 仓库", cleanRel))
			continue
		}
		if _, cErr := gitOpsRun(ctx, repoDir, "checkout", "HEAD", "--", repoRel); cErr != nil {
			if _, cErr2 := gitOpsRun(ctx, repoDir, "checkout", "--", repoRel); cErr2 != nil {
				errs = append(errs, fmt.Sprintf("回滚 %s 失败: %v", cleanRel, cErr2))
				continue
			}
		}
		res.RevertedFiles = append(res.RevertedFiles, cleanRel)
	}

	for _, rel := range preview.ToDelete {
		fullPath, cleanRel, pErr := gitOpsSafePathInWorkspace(wsPath, rel)
		if pErr != nil {
			errs = append(errs, fmt.Sprintf("跳过非法删除路径 %s: %v", rel, pErr))
			continue
		}
		if repoDir, repoRel, isGit, rErr := gitOpsResolveFileRepo(ctx, wsPath, cleanRel); rErr == nil && isGit {
			// If the agent staged this newly created file, remove it from index first (single-path only).
			_, _ = gitOpsRun(ctx, repoDir, "rm", "--cached", "--quiet", "--", repoRel)
		}
		if rmErr := os.Remove(fullPath); rmErr != nil && !os.IsNotExist(rmErr) {
			errs = append(errs, fmt.Sprintf("删除 %s 失败: %v", cleanRel, rmErr))
			continue
		}
		res.DeletedFiles = append(res.DeletedFiles, cleanRel)
	}

	res.RevertedFiles = gitOpsUniqueSorted(res.RevertedFiles)
	res.DeletedFiles = gitOpsUniqueSorted(res.DeletedFiles)
	res.Summary = fmt.Sprintf("已回滚 %d 个修改文件，删除 %d 个新增文件，保护 %d 个用户原有本地修改文件",
		len(res.RevertedFiles), len(res.DeletedFiles), len(res.ProtectedUserFiles))
	if len(errs) > 0 {
		res.Summary += fmt.Sprintf("（%d 项失败）", len(errs))
	}

	var activeRunID string
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		activeRunID = cur.ActiveRunID
		cur.Files = nil
		return true, nil
	})
	if activeRunID == "" {
		activeRunID = "rollback"
	}
	_, _ = s.store.AppendStep(ctx, domain.StepEvent{
		TaskID: taskID,
		RunID:  activeRunID,
		Kind:   "SYSTEM",
		Title:  "外科手术回滚：" + res.Summary,
	})
	s.emit("state:changed", nil)

	if len(errs) > 0 {
		return res, errors.New(strings.Join(errs, "；"))
	}
	return res, nil
}

// resolveTaskWorkspaceForGitOps resolves the task's local workspace/repo directory across
// WorkspacePath, RepoPath, RepoCanonicalID (local_repo_mappings), and RepoLabel (settings.Repos).
func (s *Scheduler) resolveTaskWorkspaceForGitOps(ctx context.Context, t *domain.Task) string {
	if t == nil {
		return ""
	}
	if ws := gitOpsResolveTaskWorkspace(t); ws != "" {
		if info, err := os.Stat(ws); err == nil && info.IsDir() {
			return ws
		}
	}
	if s != nil {
		canonicalID := ""
		if t.ScheduledDispatch != nil {
			canonicalID = strings.TrimSpace(t.ScheduledDispatch.RepoCanonicalID)
		}
		if mapped := s.resolveLocalRepoPath(ctx, t.RepoPath, canonicalID); mapped != "" {
			if info, err := os.Stat(mapped); err == nil && info.IsDir() {
				return mapped
			}
		}
		if lbl := strings.TrimSpace(t.RepoLabel); lbl != "" && s.store != nil {
			if cfg, err := s.store.LoadSettings(ctx); err == nil {
				for _, r := range cfg.Repos {
					rp := strings.TrimSpace(r.Path)
					if rp == "" {
						continue
					}
					if strings.EqualFold(strings.TrimSpace(r.Name), lbl) || strings.EqualFold(filepath.Base(rp), lbl) {
						if info, sErr := os.Stat(rp); sErr == nil && info.IsDir() {
							return rp
						}
					}
				}
			}
		}
	}
	return gitOpsResolveTaskWorkspace(t)
}

// GetTaskFileDiff returns a scoped unified diff for inline code review with strict path-traversal
// protection, binary file detection, synthetic diff for untracked new files, and 64KB cap (#12).
func (s *Scheduler) GetTaskFileDiff(ctx context.Context, taskID, filePath string) (domain.FileDiffResult, error) {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil {
		return domain.FileDiffResult{}, err
	}
	if t == nil {
		return domain.FileDiffResult{}, errors.New("任务不存在")
	}
	res, err := s.getTaskFileDiffLocal(ctx, t, filePath)
	if err == nil && strings.TrimSpace(t.DiffsBlobSHA256) == "" && len(t.Files) > 0 && !s.isOwnedByOtherHost(t.OwnerHostID) {
		s.uploadTaskDiffsAsync(t.ID)
	}
	return res, err
}

func (s *Scheduler) getTaskFileDiffLocal(ctx context.Context, t *domain.Task, filePath string) (domain.FileDiffResult, error) {
	wsPath := s.resolveTaskWorkspaceForGitOps(ctx, t)
	if wsPath == "" {
		return domain.FileDiffResult{}, errors.New("任务未关联本地工作区或仓库")
	}
	absWS, err := filepath.Abs(wsPath)
	if err != nil {
		return domain.FileDiffResult{}, err
	}

	fullPath, cleanRel, err := gitOpsSafePathInWorkspace(absWS, filePath)
	if err != nil {
		return domain.FileDiffResult{}, err
	}

	res := domain.FileDiffResult{
		TaskID:   t.ID,
		FilePath: cleanRel,
	}

	repoDir, repoRel, isGit, rErr := gitOpsResolveFileRepo(ctx, absWS, cleanRel)
	if rErr != nil {
		return domain.FileDiffResult{}, rErr
	}
	if isGit {
		if preferred := gitOpsPreferTaskWorktree(ctx, repoDir, t); preferred != "" && preferred != repoDir {
			repoDir = preferred
			fullPath = filepath.Join(repoDir, filepath.FromSlash(repoRel))
		}
	}

	// Binary check on current file on disk (NUL byte detection).
	if gitOpsIsBinaryFile(fullPath) {
		res.IsBinary = true
		res.Diff = "Binary file (preview unavailable)"
		return res, nil
	}
	var diffText string

	if isGit {
		// 1. Combined staged + unstaged working-tree diff against HEAD (so partial staging never hides changes)
		if _, hErr := gitOpsRun(ctx, repoDir, "rev-parse", "--verify", "HEAD"); hErr == nil {
			if out, dErr := gitOpsRun(ctx, repoDir, "-c", "core.quotepath=false", "diff", "HEAD", "--", repoRel); dErr == nil && strings.TrimSpace(out) != "" {
				diffText = out
				if strings.Contains(out, "\nnew file mode ") || strings.HasPrefix(out, "new file mode ") {
					res.IsNew = true
				}
			}
		}
		// 2. Fallback for unborn repo without HEAD: unstaged then staged diff
		if diffText == "" {
			if out, dErr := gitOpsRun(ctx, repoDir, "-c", "core.quotepath=false", "diff", "--", repoRel); dErr == nil && strings.TrimSpace(out) != "" {
				diffText = out
			}
		}
		if diffText == "" {
			if out, dErr := gitOpsRun(ctx, repoDir, "-c", "core.quotepath=false", "diff", "--cached", "--", repoRel); dErr == nil && strings.TrimSpace(out) != "" {
				diffText = out
				if strings.Contains(out, "\nnew file mode ") || strings.HasPrefix(out, "new file mode ") {
					res.IsNew = true
				}
			}
		}
		// 3. Untracked new file -> synthetic unified diff capped at 40KB
		if diffText == "" {
			if _, lsErr := gitOpsRun(ctx, repoDir, "ls-files", "--error-unmatch", "--", repoRel); lsErr != nil {
				if info, stErr := os.Stat(fullPath); stErr == nil && !info.IsDir() {
					synDiff, truncated, isBin, sErr := gitOpsSyntheticNewFileDiff(fullPath, cleanRel, gitOpsMaxNewFileDiffBytes)
					if sErr == nil {
						res.IsNew = true
						if isBin {
							res.IsBinary = true
							res.Diff = "Binary file (preview unavailable)"
							return res, nil
						}
						diffText = synDiff
						res.Truncated = truncated
					}
				}
			}
		}
		// 4. Task-matched commits (works after MR merge & worktree cleanup)
		if diffText == "" {
			if commits := gitOpsFindTaskCommits(ctx, repoDir, t); len(commits) > 0 {
				if out := gitOpsCollectCommitFileDiff(ctx, repoDir, repoRel, commits); strings.TrimSpace(out) != "" {
					diffText = out
					if strings.Contains(out, "\nnew file mode ") || strings.HasPrefix(out, "new file mode ") {
						res.IsNew = true
					}
				}
			}
		}
		// 5. Already committed in HEAD -> git show HEAD -- <repoRel>
		if diffText == "" {
			if out, sErr := gitOpsRun(ctx, repoDir, "-c", "core.quotepath=false", "show", "--format=", "HEAD", "--", repoRel); sErr == nil && strings.TrimSpace(out) != "" {
				diffText = out
				if strings.Contains(out, "\nnew file mode ") || strings.HasPrefix(out, "new file mode ") {
					res.IsNew = true
				}
			}
		}
		// 6. Latest commit touching this file (if HEAD moved forward after merge)
		if diffText == "" {
			if out, lErr := gitOpsRun(ctx, repoDir, "-c", "core.quotepath=false", "log", "-n", "1", "-p", "--format=", "--", repoRel); lErr == nil && strings.TrimSpace(out) != "" {
				diffText = out
				if strings.Contains(out, "\nnew file mode ") || strings.HasPrefix(out, "new file mode ") {
					res.IsNew = true
				}
			}
		}
	} else {
		// Non-git workspace: render synthetic preview if file exists
		if info, stErr := os.Stat(fullPath); stErr == nil && !info.IsDir() {
			synDiff, truncated, isBin, sErr := gitOpsSyntheticNewFileDiff(fullPath, cleanRel, gitOpsMaxNewFileDiffBytes)
			if sErr == nil {
				res.IsNew = true
				if isBin {
					res.IsBinary = true
					res.Diff = "Binary file (preview unavailable)"
					return res, nil
				}
				diffText = synDiff
				res.Truncated = truncated
			}
		}
	}

	if bytes.IndexByte([]byte(diffText), 0) >= 0 ||
		strings.Contains(diffText, "GIT binary patch") ||
		(strings.Contains(diffText, "Binary files ") && strings.Contains(diffText, " differ")) {
		res.IsBinary = true
		res.Diff = "Binary file (preview unavailable)"
		return res, nil
	}

	if len(diffText) > gitOpsMaxDiffBytes {
		diffText = gitOpsTruncateUTF8(diffText, gitOpsMaxDiffBytes) + "\n... (diff truncated at 64KB)"
		res.Truncated = true
	}

	add, del := gitOpsCountDiffLines(diffText)
	res.Diff = diffText
	res.Additions = add
	res.Deletions = del
	return res, nil
}

// GenerateReviewChecklist maps task requirements from title/description/fields to changed files,
// summary, and verification evidence, optionally enhanced via RunUnifiedHelperAI with a 25s timeout (#12).
func (s *Scheduler) GenerateReviewChecklist(ctx context.Context, taskID string, useAI bool) (domain.ReviewChecklist, error) {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil {
		return domain.ReviewChecklist{}, err
	}
	if t == nil {
		return domain.ReviewChecklist{}, errors.New("任务不存在")
	}

	files := make([]domain.FileChange, 0, len(t.Files))
	files = append(files, t.Files...)
	if len(files) == 0 {
		files = s.CollectTaskGitChanges(ctx, t)
		if len(files) > 0 {
			discovered := append([]domain.FileChange(nil), files...)
			if _, uErr := s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
				if len(cur.Files) > 0 {
					return false, nil
				}
				cur.Files = discovered
				cur.UpdatedAt = time.Now().UTC()
				return true, nil
			}); uErr == nil {
				s.emit("state:changed", nil)
			}
		}
	}

	heuristic := gitOpsBuildHeuristicChecklist(t, files)
	if !useAI {
		return heuristic, nil
	}

	cfg, _ := s.store.LoadSettings(ctx)
	s.mu.Lock()
	stations := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()

	pref := strings.TrimSpace(cfg.PolishAgentStation)
	if pref == "" {
		pref = strings.TrimSpace(cfg.DingTalkAgentStation)
	}

	rawReply, engine, aiErr := sources.RunUnifiedHelperAI(ctx, cfg, stations, sources.HelperAIOptions{
		PreferredEngine:  pref,
		SystemPrompt:     "你是资深代码验收评审工程师。请严格输出合法 JSON，不输出任何 Markdown 说明或前后缀。",
		UserPrompt:       gitOpsBuildChecklistPrompt(t, files),
		Temperature:      0.2,
		Timeout:          25 * time.Second,
		BackgroundBudget: false,
	})
	if aiErr == nil && strings.TrimSpace(rawReply) != "" {
		if parsed, ok := gitOpsParseChecklistJSON(rawReply, t.ID); ok {
			parsed.Engine = engine
			parsed.GeneratedAt = time.Now().Format("15:04:05")
			return parsed, nil
		}
	}

	return heuristic, nil
}

// SendLineReviewFeedback formats a crisp actionable line-level review steer message and delivers it via SendSteer
// (or automatically falls back to ReviewRework when the task is in review/shelved/failed without a resumable handle) (#12).
func (s *Scheduler) SendLineReviewFeedback(ctx context.Context, taskID, filePath string, lineNum int, comment string) error {
	fp := strings.TrimSpace(filePath)
	if fp == "" {
		return errors.New("文件路径不能为空")
	}
	c := strings.TrimSpace(comment)
	if c == "" {
		return errors.New("评审意见不能为空")
	}
	if lineNum < 0 {
		lineNum = 0
	}
	t, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || t == nil {
		return errors.New("任务不存在")
	}
	if t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
		return errors.New("该任务已完结，请先重新派发后再打回修改")
	}
	msg := fmt.Sprintf("【验收逐行打回】请修改 `%s:%d`：\n%s\n修改完成后请重新自检并反馈结果。", fp, lineNum, c)

	if t.Status == domain.StatusReview || t.Status == domain.StatusShelved || t.Status == domain.StatusFailed {
		sid := strings.TrimSpace(t.SessionID)
		isOrcaChat := t.StationID == domain.StationOrca && strings.HasPrefix(sid, "orca_session_id:")
		canResume := !isOrcaChat && ((t.Detachable && hasResumableHandle(t, sid)) || s.hasLiveManagedPTY(taskID))
		if !canResume {
			return s.ReviewRework(ctx, taskID, msg, "")
		}
	}
	return s.SendSteer(ctx, taskID, msg)
}

// ScanWorktreeCleanup scans completed/cancelled/archived tasks for isolated worktree directories
// that still exist on disk, computing size, age, and git cleanliness safety (#25).
func (s *Scheduler) ScanWorktreeCleanup(ctx context.Context, olderThanDays int) ([]domain.WorktreeCleanupCandidate, error) {
	if olderThanDays < 0 {
		olderThanDays = 0
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return nil, err
	}

	// Track active workspace paths so we never mark a directory safe if another active task still uses it.
	activeWS := make(map[string]bool)
	for _, t := range tasks {
		if t.Status != domain.StatusDone && t.Status != domain.StatusCancelled && t.Status != domain.StatusArchived {
			if ws := strings.TrimSpace(t.WorkspacePath); ws != "" {
				if key := gitOpsCanonicalKey(ws); key != "" {
					activeWS[key] = true
				}
			}
		}
	}

	now := time.Now()
	candidates := make([]domain.WorktreeCleanupCandidate, 0)

	for _, t := range tasks {
		if t.Status != domain.StatusDone && t.Status != domain.StatusCancelled && t.Status != domain.StatusArchived {
			continue
		}
		wsPath := strings.TrimSpace(t.WorkspacePath)
		repoPath := strings.TrimSpace(t.RepoPath)
		if wsPath == "" {
			continue
		}
		if repoPath != "" && gitOpsSamePath(wsPath, repoPath) {
			continue
		}
		absWS, aErr := filepath.Abs(wsPath)
		if aErr != nil {
			continue
		}
		info, statErr := os.Stat(absWS)
		if statErr != nil || !info.IsDir() {
			continue
		}

		refTime := t.UpdatedAt
		if t.CompletedAt != nil && !t.CompletedAt.IsZero() {
			refTime = *t.CompletedAt
		}
		if refTime.IsZero() {
			refTime = info.ModTime()
		}
		ageDays := int(now.Sub(refTime).Hours() / 24)
		if ageDays < 0 {
			ageDays = 0
		}
		if olderThanDays > 0 && ageDays < olderThanDays {
			continue
		}

		sizeBytes := gitOpsDirSize(absWS)
		safe := true
		unsafeReason := ""

		if activeWS[gitOpsCanonicalKey(absWS)] {
			safe = false
			unsafeReason = "仍有活跃任务正在使用该工作区"
		} else if isPendingProdRelease(t) {
			safe = false
			unsafeReason = "该任务位于「发版中心 · 待发生产」清单中，请发布到生产后再清理工作树"
		} else if gitOpsIsGitRepo(ctx, absWS) {
			if gitFi, gitStatErr := os.Stat(filepath.Join(absWS, ".git")); gitStatErr == nil && gitFi.IsDir() {
				safe = false
				unsafeReason = "主仓库目录不可作为 worktree 清理"
			} else if statusOut, stErr := gitOpsRun(ctx, absWS, "-c", "core.quotepath=false", "status", "--porcelain"); stErr != nil {
				safe = false
				unsafeReason = "无法读取 Git 状态"
			} else if strings.TrimSpace(statusOut) != "" {
				safe = false
				unsafeReason = "工作区存在未提交改动或未跟踪文件"
			} else {
				// If branch tracks an upstream, verify there are no unpushed commits.
				if _, upErr := gitOpsRun(ctx, absWS, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); upErr == nil {
					if aheadOut, aErr := gitOpsRun(ctx, absWS, "rev-list", "--count", "@{u}..HEAD"); aErr == nil {
						if ahead, pErr := strconv.Atoi(strings.TrimSpace(aheadOut)); pErr == nil && ahead > 0 {
							safe = false
							unsafeReason = fmt.Sprintf("当前分支存在 %d 个未推送提交", ahead)
						}
					}
				} else if unmerged := gitOpsCountUnmergedNoUpstream(ctx, absWS, repoPath); unmerged > 0 {
					safe = false
					unsafeReason = fmt.Sprintf("当前分支存在 %d 个未合并/未推送提交", unmerged)
				}
			}
		} else {
			if s.workspace == nil || !gitOpsIsSubPath(s.workspace.dataRoot, absWS) {
				safe = false
				unsafeReason = "非 Git 工作树且不在 StarHelm 托管目录内"
			}
		}

		branch := strings.TrimSpace(t.BranchName)
		if branch == "" && gitOpsIsGitRepo(ctx, absWS) {
			if bOut, bErr := gitOpsRun(ctx, absWS, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil {
				branch = strings.TrimSpace(bOut)
			}
		}

		candidates = append(candidates, domain.WorktreeCleanupCandidate{
			TaskID:       t.ID,
			TaskTitle:    t.Title,
			TaskStatus:   string(t.Status),
			Path:         absWS,
			RepoPath:     repoPath,
			Branch:       branch,
			SizeBytes:    sizeBytes,
			AgeDays:      ageDays,
			SafeToClean:  safe,
			UnsafeReason: unsafeReason,
		})
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].AgeDays != candidates[j].AgeDays {
			return candidates[i].AgeDays > candidates[j].AgeDays
		}
		if candidates[i].SizeBytes != candidates[j].SizeBytes {
			return candidates[i].SizeBytes > candidates[j].SizeBytes
		}
		return candidates[i].TaskID < candidates[j].TaskID
	})

	return candidates, nil
}

// CleanWorktreeCandidates re-verifies safety for each requested taskID, removes only safe isolated
// worktrees (never the main RepoPath or dirty/unpushed worktrees), and prunes merged branches with `-d` only (#25).
func (s *Scheduler) CleanWorktreeCandidates(ctx context.Context, taskIDs []string) (domain.WorktreeCleanupResult, error) {
	res := domain.WorktreeCleanupResult{
		CleanedPaths: []string{},
		SkippedPaths: []string{},
	}
	if len(taskIDs) == 0 {
		res.Summary = "未选择需要清理的工作树"
		return res, nil
	}

	candidates, err := s.ScanWorktreeCleanup(ctx, 0)
	if err != nil {
		return res, err
	}
	candByID := make(map[string]domain.WorktreeCleanupCandidate, len(candidates))
	for _, c := range candidates {
		candByID[c.TaskID] = c
	}

	seen := make(map[string]bool, len(taskIDs))
	for _, rawID := range taskIDs {
		tid := strings.TrimSpace(rawID)
		if tid == "" || seen[tid] {
			continue
		}
		seen[tid] = true

		cand, ok := candByID[tid]
		if !ok {
			if t, tErr := s.store.GetTaskMeta(ctx, tid); tErr == nil && t != nil && strings.TrimSpace(t.WorkspacePath) != "" {
				res.SkippedPaths = append(res.SkippedPaths, strings.TrimSpace(t.WorkspacePath))
			} else {
				res.SkippedPaths = append(res.SkippedPaths, tid)
			}
			continue
		}

		// Hard guard: never touch main RepoPath root or unsafe worktrees.
		if (cand.RepoPath != "" && gitOpsSamePath(cand.Path, cand.RepoPath)) || !cand.SafeToClean {
			res.SkippedPaths = append(res.SkippedPaths, cand.Path)
			continue
		}

		removed := false
		if cand.RepoPath != "" && gitOpsIsGitRepo(ctx, cand.RepoPath) {
			if _, rmErr := gitOpsRun(ctx, cand.RepoPath, "worktree", "remove", cand.Path); rmErr == nil {
				removed = true
			} else if s.workspace != nil && gitOpsIsSubPath(s.workspace.dataRoot, cand.Path) {
				// Fallback for detached/orphaned worktree directories strictly inside StarHelm's worktree base.
				gitOpsMakeWritable(cand.Path)
				if os.RemoveAll(cand.Path) == nil {
					_, _ = gitOpsRun(ctx, cand.RepoPath, "worktree", "prune")
					removed = true
				}
			}
		} else if s.workspace != nil && gitOpsIsSubPath(s.workspace.dataRoot, cand.Path) {
			gitOpsMakeWritable(cand.Path)
			if os.RemoveAll(cand.Path) == nil {
				removed = true
			}
		}

		if !removed {
			res.SkippedPaths = append(res.SkippedPaths, cand.Path)
			continue
		}

		// Delete merged branch with lowercase `-d` ONLY (NEVER `-D`).
		if cand.RepoPath != "" && cand.Branch != "" && cand.Branch != "HEAD" && cand.Branch != "detached" {
			_, _ = gitOpsRun(ctx, cand.RepoPath, "branch", "-d", cand.Branch)
		}

		res.CleanedPaths = append(res.CleanedPaths, cand.Path)
		res.FreedBytes += cand.SizeBytes
	}

	if len(res.CleanedPaths) > 0 {
		s.emit("state:changed", nil)
	}
	res.Summary = fmt.Sprintf("已清理 %d 个工作树，释放 %s，跳过 %d 个",
		len(res.CleanedPaths), gitOpsFormatBytes(res.FreedBytes), len(res.SkippedPaths))
	return res, nil
}

// ---- Package-private helpers (all prefixed with gitOps to avoid symbol collisions) ----

// gitOpsResolveMainWorktreeHead resolves the main repository HEAD commit SHA either from repoPath
// or from `git worktree list --porcelain` (where the primary worktree is listed first).
func gitOpsResolveMainWorktreeHead(ctx context.Context, absWS, repoPath string) string {
	if repoPath != "" && gitOpsIsGitRepo(ctx, repoPath) {
		if out, err := gitOpsRun(ctx, repoPath, "rev-parse", "--verify", "HEAD"); err == nil {
			if sha := strings.TrimSpace(out); sha != "" {
				return sha
			}
		}
	}
	wtOut, err := gitOpsRun(ctx, absWS, "worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	var curWT, curHead string
	for _, rawLine := range strings.Split(wtOut, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			if curWT != "" && curHead != "" && !gitOpsSamePath(curWT, absWS) {
				return curHead
			}
			curWT, curHead = "", ""
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			curWT = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		} else if strings.HasPrefix(line, "HEAD ") {
			h := strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
			if h != "" && strings.Trim(h, "0") != "" {
				curHead = h
			}
		}
	}
	if curWT != "" && curHead != "" && !gitOpsSamePath(curWT, absWS) {
		return curHead
	}
	return ""
}

// gitOpsCountUnmergedNoUpstream counts commits reachable from HEAD when no @{u} upstream is configured
// that are neither reachable from any remote-tracking ref nor ancestors of the main worktree HEAD.
func gitOpsCountUnmergedNoUpstream(ctx context.Context, absWS, repoPath string) int {
	if _, err := gitOpsRun(ctx, absWS, "rev-parse", "--verify", "HEAD"); err != nil {
		return 0
	}
	remOut, remErr := gitOpsRun(ctx, absWS, "for-each-ref", "--format=%(refname)", "refs/remotes")
	hasRemotes := remErr == nil && strings.TrimSpace(remOut) != ""
	mainHead := gitOpsResolveMainWorktreeHead(ctx, absWS, repoPath)

	var args []string
	switch {
	case hasRemotes && mainHead != "":
		args = []string{"rev-list", "--count", "HEAD", "--not", mainHead, "--remotes"}
	case mainHead != "":
		args = []string{"rev-list", "--count", mainHead + "..HEAD"}
	case hasRemotes:
		args = []string{"rev-list", "--count", "HEAD", "--not", "--remotes"}
	default:
		args = []string{"rev-list", "--count", "HEAD", "--not", "--branches"}
	}
	out, err := gitOpsRun(ctx, absWS, args...)
	if err != nil {
		return 0
	}
	n, pErr := strconv.Atoi(strings.TrimSpace(out))
	if pErr != nil || n < 0 {
		return 0
	}
	return n
}

func gitOpsTimeoutCtx(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < d {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

func gitOpsRun(ctx context.Context, dir string, args ...string) (string, error) {
	runCtx, cancel := gitOpsTimeoutCtx(ctx, gitOpsCmdTimeout)
	defer cancel()
	stdout, stderr, err := runGitHidden(runCtx, dir, "", args...)
	if err != nil {
		errMsg := strings.TrimSpace(string(stderr))
		if errMsg == "" {
			errMsg = err.Error()
		}
		return string(stdout), fmt.Errorf("git %s: %s", strings.Join(args, " "), errMsg)
	}
	return string(stdout), nil
}

func gitOpsIsGitRepo(ctx context.Context, dir string) bool {
	out, err := gitOpsRun(ctx, dir, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

func gitOpsParseStatusPorcelain(raw string) []gitOpsStatusEntry {
	var out []gitOpsStatusEntry
	raw = strings.TrimRight(raw, "\r\n")
	if raw == "" {
		return out
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 4 {
			continue
		}
		x := line[0]
		y := line[1]
		pathPart := line[3:]
		var rel, orig string
		if (x == 'R' || x == 'C' || y == 'R' || y == 'C') && strings.Contains(pathPart, " -> ") {
			parts := strings.SplitN(pathPart, " -> ", 2)
			orig = gitOpsNormalizeRel(gitOpsUnquotePath(parts[0]))
			rel = gitOpsNormalizeRel(gitOpsUnquotePath(parts[1]))
		} else {
			rel = gitOpsNormalizeRel(gitOpsUnquotePath(pathPart))
		}
		if rel == "" {
			continue
		}
		out = append(out, gitOpsStatusEntry{
			X:            x,
			Y:            y,
			RelPath:      rel,
			OrigRelPath:  orig,
			Untracked:    x == '?' && y == '?',
			AddedInIndex: x == 'A',
		})
	}
	return out
}

func gitOpsUnquotePath(p string) string {
	p = strings.TrimSpace(p)
	if len(p) >= 2 && p[0] == '"' && p[len(p)-1] == '"' {
		if uq, err := strconv.Unquote(p); err == nil {
			return uq
		}
		return p[1 : len(p)-1]
	}
	return p
}

func gitOpsNormalizeRel(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	return strings.TrimSuffix(p, "/")
}

func gitOpsHashFile(fullPath string) string {
	info, err := os.Stat(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "deleted"
		}
		return "unreadable"
	}
	if info.IsDir() {
		return "dir"
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return "unreadable"
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "unreadable"
	}
	return hex.EncodeToString(h.Sum(nil))
}

func gitOpsResolveTaskWorkspace(t *domain.Task) string {
	if t == nil {
		return ""
	}
	if ws := strings.TrimSpace(t.WorkspacePath); ws != "" {
		return ws
	}
	return strings.TrimSpace(t.RepoPath)
}

func gitOpsResolvePath(p string) (string, error) {
	abs, err := filepath.Abs(strings.TrimSpace(p))
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(abs)
	if resolved, rErr := filepath.EvalSymlinks(clean); rErr == nil && resolved != "" {
		return filepath.Clean(resolved), nil
	}
	// If leaf doesn't exist yet, resolve existing parent directory (e.g. /var -> /private/var on macOS).
	parent := filepath.Dir(clean)
	if parent != clean {
		if resolvedParent, rErr := filepath.EvalSymlinks(parent); rErr == nil && resolvedParent != "" {
			return filepath.Clean(filepath.Join(resolvedParent, filepath.Base(clean))), nil
		}
	}
	return clean, nil
}

func gitOpsCanonicalKey(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	resolved, err := gitOpsResolvePath(p)
	if err != nil {
		resolved = filepath.Clean(p)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(resolved)
	}
	return resolved
}

func gitOpsSafePathInWorkspace(wsPath, targetPath string) (string, string, error) {
	raw := strings.TrimSpace(targetPath)
	if raw == "" {
		return "", "", errors.New("文件路径不能为空")
	}
	absWS, err := gitOpsResolvePath(wsPath)
	if err != nil {
		return "", "", err
	}

	// Reject explicit traversal segments up front.
	slashNorm := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(slashNorm, "/") {
		if seg == ".." {
			return "", "", fmt.Errorf("拒绝越界文件路径：%s", targetPath)
		}
	}

	var candidate string
	if filepath.IsAbs(raw) {
		if resolved, rErr := gitOpsResolvePath(raw); rErr == nil {
			candidate = resolved
		} else {
			candidate = filepath.Clean(raw)
		}
	} else {
		candidate = filepath.Clean(filepath.Join(absWS, filepath.FromSlash(slashNorm)))
	}

	rel, err := filepath.Rel(absWS, candidate)
	if err != nil {
		return "", "", fmt.Errorf("拒绝越界文件路径：%s", targetPath)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", fmt.Errorf("拒绝越界文件路径：%s", targetPath)
	}
	cleanRel := filepath.ToSlash(rel)
	if cleanRel == ".git" || strings.HasPrefix(cleanRel, ".git/") {
		return "", "", fmt.Errorf("拒绝访问 .git 内部路径：%s", targetPath)
	}
	return candidate, cleanRel, nil
}

func gitOpsSamePath(a, b string) bool {
	ka := gitOpsCanonicalKey(a)
	kb := gitOpsCanonicalKey(b)
	return ka != "" && ka == kb
}

func gitOpsIsSubPath(baseDir, targetDir string) bool {
	if strings.TrimSpace(baseDir) == "" || strings.TrimSpace(targetDir) == "" {
		return false
	}
	absBase, err1 := gitOpsResolvePath(baseDir)
	absTarget, err2 := gitOpsResolvePath(targetDir)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func gitOpsIsBinaryFile(fullPath string) bool {
	f, err := os.Open(fullPath)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 8192)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return false
	}
	return bytes.IndexByte(buf[:n], 0) >= 0
}

func gitOpsSyntheticNewFileDiff(fullPath, relPath string, maxBytes int) (string, bool, bool, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return "", false, false, err
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, int64(maxBytes+1)))
	if err != nil {
		return "", false, false, err
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return "", false, true, nil
	}

	truncated := false
	if len(raw) > maxBytes {
		raw = raw[:maxBytes]
		truncated = true
	}

	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	var b strings.Builder
	fmt.Fprintf(&b, "--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", relPath, len(lines))
	for _, ln := range lines {
		if b.Len()+len(ln)+2 > maxBytes {
			truncated = true
			break
		}
		b.WriteByte('+')
		b.WriteString(ln)
		b.WriteByte('\n')
	}
	if truncated {
		b.WriteString("... (new file preview truncated at 40KB)\n")
	}
	return b.String(), truncated, false, nil
}

func gitOpsTruncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func gitOpsCountDiffLines(diff string) (additions, deletions int) {
	if diff == "" {
		return 0, 0
	}
	inHunk := false
	for _, ln := range strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(ln, "diff --git ") {
			inHunk = false
			continue
		}
		if strings.HasPrefix(ln, "@@") {
			inHunk = true
			continue
		}
		if !inHunk || strings.HasPrefix(ln, "+++ ") || strings.HasPrefix(ln, "--- ") {
			continue
		}
		if strings.HasPrefix(ln, "+") {
			additions++
		} else if strings.HasPrefix(ln, "-") {
			deletions++
		}
	}
	return additions, deletions
}

func gitOpsBuildHeuristicChecklist(t *domain.Task, files []domain.FileChange) domain.ReviewChecklist {
	reqs := gitOpsExtractRequirements(t)
	filePaths := make([]string, 0, len(files))
	for _, fc := range files {
		if p := gitOpsNormalizeRel(fc.Path); p != "" {
			filePaths = append(filePaths, p)
		}
	}
	filePaths = gitOpsUniqueSorted(filePaths)

	verifyPassed := gitOpsVerifyPassed(t.VerifyResult)
	hasSummary := strings.TrimSpace(t.Summary) != ""
	hasVerify := strings.TrimSpace(t.VerifyResult) != ""

	items := make([]domain.ReviewChecklistItem, 0, len(reqs))
	verifiedCnt, partialCnt, unverifiedCnt := 0, 0, 0

	for i, req := range reqs {
		matched := gitOpsMatchFiles(req, filePaths)
		if len(matched) == 0 && len(filePaths) > 0 && len(reqs) <= 2 {
			limit := len(filePaths)
			if limit > 4 {
				limit = 4
			}
			matched = append(matched, filePaths[:limit]...)
		}

		status := "unverified"
		var evParts []string

		if len(matched) > 0 {
			evParts = append(evParts, fmt.Sprintf("关联改动文件 %d 个", len(matched)))
		} else if len(filePaths) > 0 {
			evParts = append(evParts, fmt.Sprintf("本任务共改动 %d 个文件", len(filePaths)))
		}
		if hasSummary {
			evParts = append(evParts, "执行摘要："+firstSentence(t.Summary))
		}
		if hasVerify {
			evParts = append(evParts, "自检结果："+firstSentence(t.VerifyResult))
		}

		switch {
		case verifyPassed && (len(matched) > 0 || (len(filePaths) > 0 && hasSummary) || (!t.IsCodeTask && hasSummary)):
			status = "verified"
			verifiedCnt++
		case len(matched) > 0 || len(filePaths) > 0 || hasSummary || hasVerify:
			status = "partial"
			partialCnt++
		default:
			status = "unverified"
			unverifiedCnt++
		}

		evidence := strings.Join(evParts, "；")
		if evidence == "" {
			evidence = "尚无关联代码改动或验证记录"
		}

		items = append(items, domain.ReviewChecklistItem{
			ID:          fmt.Sprintf("chk-%d", i+1),
			Requirement: req,
			Status:      status,
			Files:       matched,
			Evidence:    evidence,
		})
	}

	summary := fmt.Sprintf("共梳理 %d 项验收要点：已验证 %d 项、部分覆盖 %d 项、待确认 %d 项。",
		len(items), verifiedCnt, partialCnt, unverifiedCnt)

	return domain.ReviewChecklist{
		TaskID:      t.ID,
		Items:       items,
		Summary:     summary,
		Engine:      "本地规则分析",
		GeneratedAt: time.Now().Format("15:04:05"),
	}
}

func gitOpsExtractRequirements(t *domain.Task) []string {
	var raw []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		s = strings.TrimLeft(s, "#>-*• ")
		// Strip leading checkbox or numbering like "1. " / "1、" / "[ ] "
		if strings.HasPrefix(s, "[ ] ") || strings.HasPrefix(s, "[x] ") || strings.HasPrefix(s, "[X] ") {
			s = strings.TrimSpace(s[4:])
		}
		for idx := 0; idx < len(s) && idx < 4; idx++ {
			if s[idx] >= '0' && s[idx] <= '9' {
				continue
			}
			if idx > 0 && (s[idx] == '.' || s[idx] == ')' || strings.HasPrefix(s[idx:], "、") || strings.HasPrefix(s[idx:], "）")) {
				rest := s[idx+1:]
				if strings.HasPrefix(s[idx:], "、") {
					rest = strings.TrimPrefix(s[idx:], "、")
				} else if strings.HasPrefix(s[idx:], "）") {
					rest = strings.TrimPrefix(s[idx:], "）")
				}
				s = strings.TrimSpace(rest)
			}
			break
		}
		s = strings.TrimSpace(s)
		if len([]rune(s)) < 4 {
			return
		}
		if len([]rune(s)) > 140 {
			s = string([]rune(s)[:140]) + "..."
		}
		key := strings.ToLower(s)
		if !seen[key] {
			seen[key] = true
			raw = append(raw, s)
		}
	}

	// Extract bullets / requirement lines from description
	if desc := strings.TrimSpace(t.Description); desc != "" {
		desc = strings.ReplaceAll(desc, "\r\n", "\n")
		for _, ln := range strings.Split(desc, "\n") {
			trimmed := strings.TrimSpace(ln)
			if trimmed == "" || strings.HasPrefix(trimmed, "```") {
				continue
			}
			isBullet := strings.HasPrefix(trimmed, "- ") ||
				strings.HasPrefix(trimmed, "* ") ||
				strings.HasPrefix(trimmed, "• ") ||
				strings.HasPrefix(trimmed, "[ ] ") ||
				strings.HasPrefix(trimmed, "[x] ") ||
				(len(trimmed) >= 3 && trimmed[0] >= '0' && trimmed[0] <= '9' &&
					(trimmed[1] == '.' || trimmed[1] == ')' || strings.HasPrefix(trimmed[1:], "、")))
			if isBullet {
				add(trimmed)
			}
		}
		// If no bullet items found, fall back to splitting non-empty lines/sentences
		if len(raw) == 0 {
			for _, ln := range strings.Split(desc, "\n") {
				trimmed := strings.TrimSpace(ln)
				if trimmed == "" || strings.HasPrefix(trimmed, "```") {
					continue
				}
				add(trimmed)
				if len(raw) >= 6 {
					break
				}
			}
		}
	}

	// Extract structured requirement fields
	for _, f := range t.Fields {
		k := strings.ToLower(strings.TrimSpace(f.Key))
		v := strings.TrimSpace(f.Value)
		if v == "" {
			continue
		}
		if strings.Contains(k, "验收") || strings.Contains(k, "需求") || strings.Contains(k, "目标") ||
			strings.Contains(k, "期望") || strings.Contains(k, "acceptance") || strings.Contains(k, "requirement") {
			add(f.Key + "：" + v)
		}
	}

	// Ensure task title is always represented if nothing else captured
	if len(raw) == 0 && strings.TrimSpace(t.Title) != "" {
		add(t.Title)
	}
	if len(raw) > 12 {
		raw = raw[:12]
	}
	return raw
}

func gitOpsTokenize(s string) []string {
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) >= 2 {
			tokens = append(tokens, strings.ToLower(string(cur)))
		}
		cur = cur[:0]
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func gitOpsMatchFiles(req string, filePaths []string) []string {
	if len(filePaths) == 0 {
		return nil
	}
	reqLower := strings.ToLower(req)
	reqTokens := gitOpsTokenize(req)
	var matched []string
	for _, fp := range filePaths {
		fpLower := strings.ToLower(fp)
		base := strings.ToLower(filepath.Base(fp))
		if strings.Contains(reqLower, base) || strings.Contains(reqLower, fpLower) {
			matched = append(matched, fp)
			continue
		}
		fpTokens := gitOpsTokenize(fp)
		hit := false
		for _, ft := range fpTokens {
			if len(ft) < 3 {
				continue
			}
			for _, rt := range reqTokens {
				if rt == ft || (len(rt) >= 4 && strings.Contains(rt, ft)) || (len(ft) >= 4 && strings.Contains(ft, rt)) {
					hit = true
					break
				}
			}
			if hit {
				break
			}
		}
		if hit {
			matched = append(matched, fp)
		}
	}
	return matched
}

func gitOpsVerifyPassed(verify string) bool {
	v := strings.ToLower(strings.TrimSpace(verify))
	if v == "" {
		return false
	}
	negatives := []string{"fail", "error", "未通过", "失败", "报错", "异常"}
	for _, neg := range negatives {
		if strings.Contains(v, neg) && !strings.Contains(v, "0 fail") && !strings.Contains(v, "0 error") {
			return false
		}
	}
	positives := []string{"pass", "ok", "通过", "成功", "exit 0", "0 failed", "verified", "all tests"}
	for _, pos := range positives {
		if strings.Contains(v, pos) {
			return true
		}
	}
	return false
}

func gitOpsBuildChecklistPrompt(t *domain.Task, files []domain.FileChange) string {
	var b strings.Builder
	b.WriteString("请根据以下研发任务需求与实际交付结果，生成逐条结构化验收清单。\n")
	b.WriteString("只输出合法 JSON 对象，格式：\n")
	b.WriteString(`{"summary":"一句话验收结论","items":[{"id":"chk-1","requirement":"具体验收要点","status":"verified|partial|unverified","files":["相关文件"],"evidence":"验证依据"}]}` + "\n\n")
	fmt.Fprintf(&b, "任务标题：%s\n", t.Title)
	if strings.TrimSpace(t.Description) != "" {
		desc := t.Description
		if len([]rune(desc)) > 1500 {
			desc = string([]rune(desc)[:1500]) + "..."
		}
		fmt.Fprintf(&b, "任务描述：\n%s\n", desc)
	}
	if len(t.Fields) > 0 {
		b.WriteString("附加字段：\n")
		for _, f := range t.Fields {
			fmt.Fprintf(&b, "- %s: %s\n", f.Key, f.Value)
		}
	}
	if len(files) > 0 {
		b.WriteString("变更文件：\n")
		for _, fc := range files {
			fmt.Fprintf(&b, "- %s (%s %s)\n", fc.Path, fc.Add, fc.Del)
		}
	}
	if strings.TrimSpace(t.Summary) != "" {
		fmt.Fprintf(&b, "执行摘要：%s\n", t.Summary)
	}
	if strings.TrimSpace(t.VerifyResult) != "" {
		fmt.Fprintf(&b, "验证结果：%s\n", t.VerifyResult)
	}
	return b.String()
}

func gitOpsParseChecklistJSON(raw, taskID string) (domain.ReviewChecklist, bool) {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "{"); idx >= 0 {
		if end := strings.LastIndex(s, "}"); end > idx {
			s = s[idx : end+1]
		}
	}
	var payload gitOpsChecklistAIResp
	if err := json.Unmarshal([]byte(s), &payload); err != nil || len(payload.Items) == 0 {
		return domain.ReviewChecklist{}, false
	}
	items := make([]domain.ReviewChecklistItem, 0, len(payload.Items))
	for i, it := range payload.Items {
		req := strings.TrimSpace(it.Requirement)
		if req == "" {
			continue
		}
		id := strings.TrimSpace(it.ID)
		if id == "" {
			id = fmt.Sprintf("chk-%d", i+1)
		}
		items = append(items, domain.ReviewChecklistItem{
			ID:          id,
			Requirement: req,
			Status:      gitOpsNormalizeChecklistStatus(it.Status),
			Files:       it.Files,
			Evidence:    strings.TrimSpace(it.Evidence),
		})
	}
	if len(items) == 0 {
		return domain.ReviewChecklist{}, false
	}
	summary := strings.TrimSpace(payload.Summary)
	if summary == "" {
		summary = fmt.Sprintf("AI 已生成 %d 项结构化验收要点。", len(items))
	}
	return domain.ReviewChecklist{
		TaskID:  taskID,
		Items:   items,
		Summary: summary,
	}, true
}

func gitOpsNormalizeChecklistStatus(st string) string {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case "verified", "pass", "passed", "done":
		return "verified"
	case "unverified", "missing", "failed", "none":
		return "unverified"
	default:
		return "partial"
	}
}

func gitOpsDirSize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, iErr := d.Info(); iErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func gitOpsMakeWritable(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o755)
		} else {
			_ = os.Chmod(p, 0o644)
		}
		return nil
	})
}

func gitOpsFormatBytes(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.2f GB", float64(n)/float64(gb))
	case n >= mb:
		return fmt.Sprintf("%.2f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func gitOpsUniqueSorted(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

type gitOpsTaskRepo struct {
	Name string // empty for single-repo workspace; child dir name for multi-repo parent workspace
	Dir  string // absolute path to git repository root
}

var (
	gitOpsCommitSHARe = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	gitOpsANSIRe      = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07`)
)

func gitOpsStripANSITail(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if maxBytes > 0 && len(s) > maxBytes {
		s = s[len(s)-maxBytes:]
	}
	return gitOpsANSIRe.ReplaceAllString(s, "")
}

func gitOpsResolveFileRepo(ctx context.Context, absWS, cleanRel string) (repoDir, repoRel string, isGit bool, err error) {
	if gitOpsIsGitRepo(ctx, absWS) {
		return absWS, cleanRel, true, nil
	}
	if idx := strings.IndexByte(cleanRel, '/'); idx > 0 {
		childSeg := cleanRel[:idx]
		childRel := cleanRel[idx+1:]
		if childRel == ".git" || strings.HasPrefix(childRel, ".git/") {
			return "", "", false, fmt.Errorf("拒绝访问 .git 内部路径：%s", cleanRel)
		}
		childDir := filepath.Join(absWS, childSeg)
		if _, stErr := os.Stat(filepath.Join(childDir, ".git")); stErr == nil {
			return childDir, childRel, true, nil
		}
	}
	return absWS, cleanRel, false, nil
}

func gitOpsHasBoundedToken(lowerText, lowerToken string) bool {
	if lowerText == "" || lowerToken == "" {
		return false
	}
	isIdent := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
	}
	off := 0
	for {
		idx := strings.Index(lowerText[off:], lowerToken)
		if idx < 0 {
			return false
		}
		start := off + idx
		end := start + len(lowerToken)
		leftOK := start == 0 || !isIdent(lowerText[start-1])
		rightOK := end == len(lowerText) || !isIdent(lowerText[end])
		if leftOK && rightOK {
			return true
		}
		off = start + 1
		if off >= len(lowerText) {
			return false
		}
	}
}

// gitOpsDiscoverTaskRepos returns the git repo(s) relevant to a task.
// For single-repo workspaces it returns the workspace itself; for multi-repo parent directories
// (containing child .git repos) it selects the child repos referenced by the task.
func gitOpsDiscoverTaskRepos(ctx context.Context, t *domain.Task) []gitOpsTaskRepo {
	wsPath := gitOpsResolveTaskWorkspace(t)
	if wsPath == "" {
		return nil
	}
	absWS, err := filepath.Abs(wsPath)
	if err != nil {
		return nil
	}
	absWS = filepath.Clean(absWS)
	if gitOpsIsGitRepo(ctx, absWS) {
		return []gitOpsTaskRepo{{Name: "", Dir: gitOpsPreferTaskWorktree(ctx, absWS, t)}}
	}

	entries, err := os.ReadDir(absWS)
	if err != nil {
		return nil
	}
	var childNames []string
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if _, stErr := os.Stat(filepath.Join(absWS, name, ".git")); stErr == nil {
			childNames = append(childNames, name)
		}
	}
	if len(childNames) == 0 {
		return nil
	}
	if len(childNames) == 1 {
		childDir := filepath.Join(absWS, childNames[0])
		return []gitOpsTaskRepo{{Name: childNames[0], Dir: gitOpsPreferTaskWorktree(ctx, childDir, t)}}
	}

	wsSlashLow := strings.ToLower(strings.TrimRight(filepath.ToSlash(absWS), "/")) + "/"
	primaryCorpus := strings.ToLower(strings.Join([]string{
		t.Summary,
		t.LatestProgress,
		gitOpsStripANSITail(t.LiveScreen, 16000),
	}, "\n"))
	secondaryCorpus := strings.ToLower(strings.Join([]string{
		t.Title,
		t.Description,
		t.BranchName,
		t.ExtraNotes,
	}, "\n"))

	filePrefixSet := map[string]bool{}
	for _, f := range t.Files {
		norm := gitOpsNormalizeRel(f.Path)
		if idx := strings.IndexByte(norm, '/'); idx > 0 {
			filePrefixSet[strings.ToLower(norm[:idx])] = true
		}
	}
	devOpsRepo := ""
	if t.DevOps != nil {
		devOpsRepo = strings.ToLower(strings.TrimSpace(t.DevOps.RepoName))
	}

	type scoredRepo struct {
		repo  gitOpsTaskRepo
		score int
	}
	var matched []scoredRepo
	for _, name := range childNames {
		lowName := strings.ToLower(name)
		score := 0
		if filePrefixSet[lowName] {
			score += 100
		}
		if devOpsRepo != "" && (devOpsRepo == lowName || strings.HasSuffix(devOpsRepo, "/"+lowName)) {
			score += 90
		}
		if strings.Contains(primaryCorpus, wsSlashLow+lowName+"/") ||
			strings.Contains(primaryCorpus, "/"+lowName+"/change/") ||
			strings.Contains(primaryCorpus, "/"+lowName+"/commit") {
			score += 80
		}
		if len(lowName) >= 2 && gitOpsHasBoundedToken(primaryCorpus, lowName) {
			score += 50
		}
		if len(lowName) >= 2 && gitOpsHasBoundedToken(secondaryCorpus, lowName) {
			score += 30
		}
		if score > 0 {
			matched = append(matched, scoredRepo{
				repo:  gitOpsTaskRepo{Name: name, Dir: filepath.Join(absWS, name)},
				score: score,
			})
		}
	}

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].score != matched[j].score {
			return matched[i].score > matched[j].score
		}
		return matched[i].repo.Name < matched[j].repo.Name
	})

	const maxRepos = 6
	if len(matched) > maxRepos {
		matched = matched[:maxRepos]
	}
	out := make([]gitOpsTaskRepo, 0, len(matched))
	for _, m := range matched {
		repo := m.repo
		repo.Dir = gitOpsPreferTaskWorktree(ctx, repo.Dir, t)
		out = append(out, repo)
	}
	return out
}

// gitOpsPreferTaskWorktree checks if a git repository has a linked worktree matching the task's
// serial (e.g. WTFP-1987) or task branch when the main repo is currently checked out on another branch.
func gitOpsPreferTaskWorktree(ctx context.Context, repoDir string, t *domain.Task) string {
	cleanDir := filepath.Clean(strings.TrimSpace(repoDir))
	if cleanDir == "" || t == nil {
		return cleanDir
	}
	serialLow := strings.ToLower(strings.TrimSpace(sources.ExtractDevOpsSerial(*t)))
	serialCompact := strings.ReplaceAll(serialLow, "-", "")
	branchLow := strings.ToLower(strings.TrimSpace(t.BranchName))
	if gitOpsIsGenericBranchName(branchLow) {
		branchLow = strings.ToLower(strings.TrimSpace(sources.ExtractDevOpsBranchHint(*t)))
	}
	if gitOpsIsGenericBranchName(branchLow) {
		branchLow = ""
	}
	if serialLow == "" && branchLow == "" {
		return cleanDir
	}

	matchesBranchOrPath := func(br, pathStr string) bool {
		brLow := strings.ToLower(strings.TrimSpace(br))
		if branchLow != "" && brLow == branchLow {
			return true
		}
		if serialLow != "" {
			if brLow != "" && (strings.Contains(brLow, serialLow) || (len(serialCompact) >= 5 && strings.Contains(strings.ReplaceAll(brLow, "-", ""), serialCompact))) {
				return true
			}
			baseLow := strings.ToLower(filepath.Base(strings.TrimSpace(pathStr)))
			if baseLow != "" && (strings.Contains(baseLow, serialLow) || (len(serialCompact) >= 5 && strings.Contains(strings.ReplaceAll(baseLow, "-", ""), serialCompact))) {
				return true
			}
		}
		return false
	}

	wCtx, wCancel := gitOpsTimeoutCtx(ctx, 3*time.Second)
	defer wCancel()
	if curBr, err := gitOpsRun(wCtx, cleanDir, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		if matchesBranchOrPath(curBr, cleanDir) {
			return cleanDir
		}
	}

	wtOut, err := gitOpsRun(wCtx, cleanDir, "worktree", "list", "--porcelain")
	if err != nil || strings.TrimSpace(wtOut) == "" {
		return cleanDir
	}
	var curPath, curBranch string
	checkEntry := func() string {
		p := strings.TrimSpace(curPath)
		if p == "" {
			return ""
		}
		if !matchesBranchOrPath(curBranch, p) {
			return ""
		}
		if info, sErr := os.Stat(p); sErr == nil && info.IsDir() {
			return filepath.Clean(p)
		}
		return ""
	}
	for _, rawLine := range strings.Split(wtOut, "\n") {
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if line == "" {
			if hit := checkEntry(); hit != "" {
				return hit
			}
			curPath, curBranch = "", ""
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			curPath = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		} else if strings.HasPrefix(line, "branch ") {
			br := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			curBranch = strings.TrimPrefix(br, "refs/heads/")
		}
	}
	if hit := checkEntry(); hit != "" {
		return hit
	}
	return cleanDir
}

func gitOpsIsLikelyCommitSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	if len(s) == 40 {
		return true
	}
	hasDigit := false
	hasAlpha := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
		} else if c >= 'a' && c <= 'f' {
			hasAlpha = true
		} else {
			return false
		}
	}
	return hasDigit && hasAlpha
}

func gitOpsIsGenericBranchName(b string) bool {
	low := strings.ToLower(strings.TrimSpace(b))
	switch low {
	case "", "main", "master", "dev", "develop", "development", "test", "staging", "release", "head":
		return true
	}
	if strings.HasPrefix(low, "release/") {
		return true
	}
	return false
}

func gitOpsCommitParents(ctx context.Context, repoDir, sha string) []string {
	out, err := gitOpsRun(ctx, repoDir, "rev-list", "--parents", "-n", "1", sha)
	if err != nil {
		return nil
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) <= 1 {
		return nil
	}
	return fields[1:]
}

func gitOpsDedupeCommitSet(ctx context.Context, repoDir string, shas []string) []string {
	if len(shas) <= 1 {
		return shas
	}
	type info struct {
		sha     string
		parents []string
	}
	var merges []info
	var normals []info
	seen := map[string]bool{}
	for _, s := range shas {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		p := gitOpsCommitParents(ctx, repoDir, s)
		if len(p) >= 2 {
			merges = append(merges, info{sha: s, parents: p})
		} else {
			normals = append(normals, info{sha: s, parents: p})
		}
	}
	if len(merges) == 0 {
		out := make([]string, 0, len(normals))
		for _, n := range normals {
			out = append(out, n.sha)
		}
		return out
	}

	out := make([]string, 0, len(merges)+len(normals))
	for _, m := range merges {
		out = append(out, m.sha)
	}
	for _, n := range normals {
		covered := false
		for _, m := range merges {
			if _, err2 := gitOpsRun(ctx, repoDir, "merge-base", "--is-ancestor", n.sha, m.parents[1]); err2 == nil {
				if _, err1 := gitOpsRun(ctx, repoDir, "merge-base", "--is-ancestor", n.sha, m.parents[0]); err1 != nil {
					covered = true
					break
				}
			}
		}
		if !covered {
			out = append(out, n.sha)
		}
	}
	return out
}

// gitOpsBatchVerifyCommits verifies up to 24 candidate SHAs in ONE single `git cat-file --batch-check`
// subprocess (avoiding 24 separate git.exe spawns on Windows).
func gitOpsBatchVerifyCommits(ctx context.Context, repoDir string, candidates []string) []string {
	if len(candidates) == 0 || strings.TrimSpace(repoDir) == "" {
		return nil
	}
	cCtx, cancel := gitOpsTimeoutCtx(ctx, 5*time.Second)
	defer cancel()
	var inBuf bytes.Buffer
	for _, c := range candidates {
		inBuf.WriteString(c)
		inBuf.WriteString("^{commit}\n")
	}
	out, _, err := runGitHidden(cCtx, repoDir, inBuf.String(), "cat-file", "--batch-check=%(objectname)\t%(objecttype)")
	if err != nil && len(out) == 0 {
		return nil
	}
	var verified []string
	seen := map[string]bool{}
	for _, ln := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.Split(strings.TrimRight(ln, "\r"), "\t")
		if len(parts) != 2 || parts[1] != "commit" {
			continue
		}
		sha := strings.TrimSpace(parts[0])
		if len(sha) == 40 && !seen[sha] {
			seen[sha] = true
			verified = append(verified, sha)
		}
	}
	return verified
}

// gitOpsFindTaskCommits locates verified git commits in repoDir belonging to task t,
// checking explicit commit SHAs in the deliverable summary first and falling back to recent git log.
func gitOpsFindTaskCommits(ctx context.Context, repoDir string, t *domain.Task) []string {
	if t == nil || strings.TrimSpace(repoDir) == "" {
		return nil
	}
	var candidates []string
	seenCand := map[string]bool{}
	for _, text := range []string{t.Summary, t.LatestProgress, gitOpsStripANSITail(t.LiveScreen, 16000)} {
		if strings.TrimSpace(text) == "" {
			continue
		}
		for _, m := range gitOpsCommitSHARe.FindAllString(text, -1) {
			if !gitOpsIsLikelyCommitSHA(m) || seenCand[m] {
				continue
			}
			seenCand[m] = true
			candidates = append(candidates, m)
			if len(candidates) >= 24 {
				break
			}
		}
		if len(candidates) >= 24 {
			break
		}
	}

	verified := gitOpsBatchVerifyCommits(ctx, repoDir, candidates)
	if len(verified) > 0 {
		return gitOpsDedupeCommitSet(ctx, repoDir, verified)
	}
	seenFull := map[string]bool{}

	// Fallback: match recent git log commits by task serial or non-generic branch name.
	serialLow := strings.ToLower(strings.TrimSpace(sources.ExtractDevOpsSerial(*t)))
	branchLow := strings.ToLower(strings.TrimSpace(t.BranchName))
	if gitOpsIsGenericBranchName(branchLow) {
		branchLow = strings.ToLower(strings.TrimSpace(sources.ExtractDevOpsBranchHint(*t)))
	}
	if gitOpsIsGenericBranchName(branchLow) {
		branchLow = ""
	}
	if serialLow == "" && branchLow == "" {
		return nil
	}

	// If repoDir is checked out on a task-specific branch matching serialLow/branchLow,
	// collect all commits on this branch ahead of main/master (so follow-up fix commits that omit
	// the ticket serial in their subject are never missed).
	if curBr, bErr := gitOpsRun(ctx, repoDir, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil {
		curBrLow := strings.ToLower(strings.TrimSpace(curBr))
		serialCompact := strings.ReplaceAll(serialLow, "-", "")
		onTaskBranch := (branchLow != "" && curBrLow == branchLow) ||
			(serialLow != "" && (strings.Contains(curBrLow, serialLow) || (len(serialCompact) >= 5 && strings.Contains(strings.ReplaceAll(curBrLow, "-", ""), serialCompact))))
		if onTaskBranch && !gitOpsIsGenericBranchName(curBrLow) {
			for _, baseRef := range []string{"origin/main", "main", "origin/master", "master"} {
				if mb, mbErr := gitOpsRun(ctx, repoDir, "merge-base", baseRef, "HEAD"); mbErr == nil {
					mb = strings.TrimSpace(mb)
					if mb != "" {
						if revOut, rErr := gitOpsRun(ctx, repoDir, "rev-list", "--max-count=12", mb+"..HEAD"); rErr == nil && strings.TrimSpace(revOut) != "" {
							for _, sha := range strings.Split(strings.TrimSpace(revOut), "\n") {
								sha = strings.TrimSpace(sha)
								if sha != "" && !seenFull[sha] {
									seenFull[sha] = true
									verified = append(verified, sha)
								}
							}
							break
						}
					}
				}
			}
		}
	}

	logOut, err := gitOpsRun(ctx, repoDir, "log", "-n", "40", "--format=%H\t%s")
	if err == nil && strings.TrimSpace(logOut) != "" {
		for _, ln := range strings.Split(strings.TrimSpace(logOut), "\n") {
			parts := strings.SplitN(strings.TrimRight(ln, "\r"), "\t", 2)
			if len(parts) != 2 {
				continue
			}
			sha := strings.TrimSpace(parts[0])
			subj := strings.ToLower(strings.TrimSpace(parts[1]))
			if sha == "" || seenFull[sha] {
				continue
			}
			if (serialLow != "" && strings.Contains(subj, serialLow)) ||
				(branchLow != "" && strings.Contains(subj, branchLow)) {
				seenFull[sha] = true
				verified = append(verified, sha)
				if len(verified) >= 12 {
					break
				}
			}
		}
	}
	if len(verified) == 0 && serialLow != "" {
		if allOut, aErr := gitOpsRun(ctx, repoDir, "log", "--all", "-n", "12", "-i", "--grep="+serialLow, "--format=%H"); aErr == nil && strings.TrimSpace(allOut) != "" {
			for _, sha := range strings.Split(strings.TrimSpace(allOut), "\n") {
				sha = strings.TrimSpace(sha)
				if sha != "" && !seenFull[sha] {
					seenFull[sha] = true
					verified = append(verified, sha)
				}
			}
		}
	}
	return gitOpsDedupeCommitSet(ctx, repoDir, verified)
}

func gitOpsCollectCommitFiles(ctx context.Context, repoDir string, commits []string) []domain.FileChange {
	if len(commits) == 0 {
		return nil
	}
	type agg struct {
		add    int
		del    int
		binary bool
	}
	stats := map[string]*agg{}
	var order []string

	for _, sha := range commits {
		parents := gitOpsCommitParents(ctx, repoDir, sha)
		var raw string
		var err error
		if len(parents) >= 1 {
			raw, err = gitOpsRun(ctx, repoDir, "-c", "core.quotepath=false", "diff", "--no-renames", "--numstat", parents[0], sha)
		} else {
			raw, err = gitOpsRun(ctx, repoDir, "-c", "core.quotepath=false", "show", "--no-renames", "--numstat", "--format=", sha)
		}
		if err != nil || strings.TrimSpace(raw) == "" {
			continue
		}
		for _, ln := range strings.Split(strings.TrimSpace(raw), "\n") {
			parts := strings.Split(strings.TrimRight(ln, "\r"), "\t")
			if len(parts) < 3 {
				continue
			}
			rel := gitOpsNormalizeRel(gitOpsUnquotePath(parts[2]))
			if rel == "" {
				continue
			}
			a := stats[rel]
			if a == nil {
				a = &agg{}
				stats[rel] = a
				order = append(order, rel)
			}
			if parts[0] == "-" || parts[1] == "-" {
				a.binary = true
				continue
			}
			if n, convErr := strconv.Atoi(parts[0]); convErr == nil {
				a.add += n
			}
			if n, convErr := strconv.Atoi(parts[1]); convErr == nil {
				a.del += n
			}
		}
	}

	out := make([]domain.FileChange, 0, len(order))
	for _, rel := range order {
		a := stats[rel]
		if a.binary {
			out = append(out, domain.FileChange{Path: rel, Add: "bin", Del: "-"})
		} else {
			out = append(out, domain.FileChange{
				Path: rel,
				Add:  "+" + strconv.Itoa(a.add),
				Del:  "-" + strconv.Itoa(a.del),
			})
		}
	}
	return out
}

func gitOpsCollectCommitFileDiff(ctx context.Context, repoDir, repoRel string, commits []string) string {
	var chunks []string
	for _, sha := range commits {
		parents := gitOpsCommitParents(ctx, repoDir, sha)
		var out string
		var err error
		if len(parents) >= 1 {
			out, err = gitOpsRun(ctx, repoDir, "-c", "core.quotepath=false", "diff", parents[0], sha, "--", repoRel)
		} else {
			out, err = gitOpsRun(ctx, repoDir, "-c", "core.quotepath=false", "show", "--format=", sha, "--", repoRel)
		}
		if err == nil && strings.TrimSpace(out) != "" {
			chunks = append(chunks, strings.TrimRight(out, "\r\n"))
			// If this is a merge commit diff, it already represents the full combined MR change for repoRel.
			if len(parents) >= 2 {
				break
			}
		}
	}
	return strings.Join(chunks, "\n")
}

// CollectTaskGitChanges collects changed files for a task across single-repo and multi-repo workspaces,
// covering both uncommitted working-tree edits and already-committed/merged task commits.
func (s *Scheduler) CollectTaskGitChanges(ctx context.Context, t *domain.Task) []domain.FileChange {
	if t == nil {
		return nil
	}
	repos := gitOpsDiscoverTaskRepos(ctx, t)
	if len(repos) == 0 {
		return nil
	}

	type repoScanResult struct {
		commits     []string
		wtFiles     []domain.FileChange
		commitFiles []domain.FileChange
		curBranch   string
	}
	results := make([]repoScanResult, len(repos))
	scanOne := func(i int, r gitOpsTaskRepo) {
		var res repoScanResult
		res.commits = gitOpsFindTaskCommits(ctx, r.Dir, t)
		if s.workspace != nil {
			res.wtFiles = s.workspace.CollectGitChanges(ctx, r.Dir)
		}
		if len(res.commits) > 0 {
			res.commitFiles = gitOpsCollectCommitFiles(ctx, r.Dir, res.commits)
		}
		if r.Name != "" && len(res.wtFiles) > 0 {
			res.curBranch = strings.ToLower(strings.TrimSpace(devopsDetectGitBranch(ctx, r.Dir)))
		}
		results[i] = res
	}
	if len(repos) == 1 {
		scanOne(0, repos[0])
	} else {
		var wg sync.WaitGroup
		wg.Add(len(repos))
		for i, r := range repos {
			go func(idx int, repo gitOpsTaskRepo) {
				defer wg.Done()
				scanOne(idx, repo)
			}(i, r)
		}
		wg.Wait()
	}

	anyTaskCommits := false
	for _, res := range results {
		if len(res.commits) > 0 {
			anyTaskCommits = true
			break
		}
	}

	taskSerial := strings.ToLower(strings.TrimSpace(sources.ExtractDevOpsSerial(*t)))
	taskBranch := strings.ToLower(strings.TrimSpace(t.BranchName))
	if gitOpsIsGenericBranchName(taskBranch) {
		taskBranch = strings.ToLower(strings.TrimSpace(sources.ExtractDevOpsBranchHint(*t)))
	}
	mentionedCorpus := strings.ToLower(strings.Join([]string{
		t.Summary,
		t.LatestProgress,
		gitOpsStripANSITail(t.LiveScreen, 16000),
	}, "\n"))

	const maxTotalFiles = 80
	var out []domain.FileChange
	seen := map[string]bool{}
	appendFile := func(prefix string, fc domain.FileChange) {
		if len(out) >= maxTotalFiles {
			return
		}
		rel := gitOpsNormalizeRel(fc.Path)
		if rel == "" {
			return
		}
		fullRel := rel
		if prefix != "" {
			fullRel = prefix + "/" + rel
		}
		lowKey := strings.ToLower(fullRel)
		if seen[lowKey] {
			return
		}
		seen[lowKey] = true
		fc.Path = fullRel
		out = append(out, fc)
	}

	for i, r := range repos {
		wtFiles := results[i].wtFiles
		commitFiles := results[i].commitFiles

		if r.Name == "" {
			for _, f := range wtFiles {
				if intelIsUntouchedPreExistingDirty(*t, r.Dir, "", f.Path) {
					continue
				}
				appendFile("", f)
			}
			for _, f := range commitFiles {
				appendFile("", f)
			}
			continue
		}

		// Multi-repo parent workspace: committed task files always belong to this task.
		for _, f := range commitFiles {
			appendFile(r.Name, f)
		}

		if len(wtFiles) == 0 {
			continue
		}
		curBranch := results[i].curBranch
		branchMatchesTask := !gitOpsIsGenericBranchName(curBranch) &&
			((taskBranch != "" && (curBranch == taskBranch || strings.Contains(curBranch, taskBranch) || strings.Contains(taskBranch, curBranch))) ||
				(taskSerial != "" && strings.Contains(curBranch, taskSerial)))

		includeAllWT := branchMatchesTask || (!anyTaskCommits && len(repos) == 1)
		for _, f := range wtFiles {
			if intelIsUntouchedPreExistingDirty(*t, r.Dir, r.Name, f.Path) {
				continue
			}
			if includeAllWT {
				appendFile(r.Name, f)
				continue
			}
			norm := strings.ToLower(gitOpsNormalizeRel(f.Path))
			base := strings.ToLower(filepath.Base(norm))
			if strings.Contains(mentionedCorpus, norm) || (len(base) >= 6 && strings.Contains(mentionedCorpus, base)) {
				appendFile(r.Name, f)
			}
		}
	}
	return out
}
