package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/sysutil"
)

var (
	relDirectProdRe   = regexp.MustCompile(`(?i)(?:生产环境.{0,8}(?:已发布|已上线|验收通过|部署完成|更新完成)|已发布(?:到|至)?生产|线上.{0,6}(?:已发布|验收通过|已验证|生效)|hotfix.{0,8}(?:已上线|已发布)|prod.{0,8}(?:deployed|released))`)
	relConfigFileRe   = regexp.MustCompile(`(?i)(?:apollo|application[\w\-]*\.(?:ya?ml|properties)|config[\w\-]*\.(?:ya?ml|json|toml|ini|properties)|\.env(?:\.\w+)?|nginx[\w\-]*\.conf|settings\.ya?ml|values[\w\-]*\.ya?ml)$`)
	relConfigLineRe   = regexp.MustCompile(`(?i)(?:apollo|配置中心|新增配置|修改配置|配置项|环境变量|nginx\s*配置|开关配置|config\s*key)`)
	relMigFileRe      = regexp.MustCompile(`(?i)(?:\.sql$|migrations?[/\\]|flyway|liquibase|schema[\w\-]*\.sql)`)
	relMigLineRe      = regexp.MustCompile(`(?i)(?:执行\s*sql|数据库变更|建表|加字段|新增字段|索引变更|数据迁移|刷数据|清理缓存|清\s*redis|初始化脚本|迁移脚本)`)
	relDepLineRe      = regexp.MustCompile(`(?i)(?:先发|后发|发布顺序|依赖服务|重启.{0,8}服务|联动|前置条件|注意顺序)`)
	relVerifyLineRe   = regexp.MustCompile(`(?i)(?:回归|验收要点|线上验证|发布后检查|验证点|冒烟)`)
	relConfigAssignRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9_.\-]{1,64})\s*[:=：]\s*[^\s,，;；)）]+`)
	relConfigKeyRe    = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_.\-]{3,64}`)
)

// DetectDirectProdHint reports whether a task's output indicates production deployment was already completed in-session.
func DetectDirectProdHint(t domain.Task) bool {
	hay := strings.TrimSpace(t.Summary + "\n" + t.LatestProgress)
	if hay == "" {
		return false
	}
	return relDirectProdRe.MatchString(hay)
}

func isPendingProdRelease(t domain.Task) bool {
	return t.Release != nil && t.Release.Stage == domain.ReleaseStagePendingProd
}

func markReleaseBlockedLocked(cur *domain.Task, reason string) bool {
	if cur == nil || cur.Release == nil || cur.Release.Stage != domain.ReleaseStagePendingProd {
		return false
	}
	if cur.Release.Blocked && cur.Release.BlockedReason == reason {
		return false
	}
	cur.Release.Blocked = true
	cur.Release.BlockedReason = reason
	cur.Release.UpdatedAt = time.Now().UTC()
	return true
}

func relRunGit(ctx context.Context, dir string, args ...string) string {
	out, _ := relRunGitStatus(ctx, dir, args...)
	return out
}

func relRunGitStatus(ctx context.Context, dir string, args ...string) (string, bool) {
	if strings.TrimSpace(dir) == "" {
		return "", false
	}
	gCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(gCtx, "git", append([]string{"-C", dir}, args...)...)
	sysutil.HideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

func relGitBranchAndHead(ctx context.Context, dir string) (string, string, bool) {
	head, ok := relRunGitStatus(ctx, dir, "rev-parse", "--short=8", "HEAD")
	if !ok || head == "" {
		return "", "", false
	}
	branch, _ := relRunGitStatus(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	return branch, head, true
}

func relValidStage(st domain.ReleaseStage) bool {
	return st == domain.ReleaseStageNone || st == domain.ReleaseStagePendingProd || st == domain.ReleaseStageReleasedProd
}

func relIsDeployOrVerifyTask(r *domain.ReleaseRecord) bool {
	return r != nil && (len(r.SourceTaskIDs) > 0 || strings.TrimSpace(r.DeployMode) != "")
}

func relNormalizeFilePath(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	s = strings.TrimPrefix(s, "./")
	return s
}

func relDedupeStrings(in []string, maxN int) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
		if maxN > 0 && len(out) >= maxN {
			break
		}
	}
	return out
}

func relExtractLinesByPattern(text string, re *regexp.Regexp, maxN int) []string {
	var out []string
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		line = strings.TrimLeft(line, "-*•▪#0123456789.、)） ")
		line = strings.TrimSpace(line)
		if len([]rune(line)) < 4 {
			continue
		}
		if re.MatchString(line) {
			if len([]rune(line)) > 140 {
				line = string([]rune(line)[:140]) + "…"
			}
			out = append(out, line)
		}
	}
	return relDedupeStrings(out, maxN)
}

func relExtractConfigKeys(items []string) []string {
	var keys []string
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		// Skip auto-generated file-change labels so filenames (e.g. application-prod.yml) are not misread as config keys.
		if strings.HasPrefix(trimmed, "配置文件变更：") || strings.HasPrefix(trimmed, "SQL/迁移文件：") {
			continue
		}
		// 1. Prefer explicit key=value / key: value / key：value assignments (handles single-word keys & avoids extracting values!).
		assigns := relConfigAssignRe.FindAllStringSubmatch(trimmed, 8)
		if len(assigns) > 0 {
			for _, sub := range assigns {
				if len(sub) < 2 {
					continue
				}
				k := strings.ToLower(strings.TrimSpace(sub[1]))
				if len(k) < 2 || strings.HasPrefix(k, "http") || k == "apollo" || k == "config" || k == "nginx" {
					continue
				}
				keys = append(keys, k)
			}
			continue
		}
		// 2. Fallback: dotted/underscored identifier tokens when no explicit assignment operator exists.
		for _, m := range relConfigKeyRe.FindAllString(trimmed, 8) {
			k := strings.ToLower(strings.TrimSpace(m))
			if len(k) < 4 || strings.HasPrefix(k, "http") || k == "apollo" || k == "config" {
				continue
			}
			if strings.HasSuffix(k, ".yml") || strings.HasSuffix(k, ".yaml") || strings.HasSuffix(k, ".json") ||
				strings.HasSuffix(k, ".properties") || strings.HasSuffix(k, ".conf") || strings.HasSuffix(k, ".toml") ||
				strings.HasSuffix(k, ".sql") {
				continue
			}
			if strings.ContainsAny(k, "._-") {
				keys = append(keys, k)
			}
		}
	}
	return relDedupeStrings(keys, 20)
}

// buildAutoReleaseManifest extracts structured release metadata from a task's Git workspaces, files, DevOps, and summary.
// If existing != nil, user-edited manual fields are strictly preserved!
func (s *Scheduler) buildAutoReleaseManifest(ctx context.Context, t domain.Task, existing *domain.ReleaseRecord) domain.ReleaseRecord {
	now := time.Now().UTC()
	var rec domain.ReleaseRecord
	if existing != nil {
		rec = *existing
	}

	// Ensure files are populated if workspace exists and task has no recorded files yet.
	files := append([]domain.FileChange(nil), t.Files...)
	if len(files) == 0 && gitOpsResolveTaskWorkspace(&t) != "" {
		gCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		discovered := s.CollectTaskGitChanges(gCtx, &t)
		cancel()
		if len(discovered) > 0 {
			files = discovered
		}
	}

	// Group changed files by lowercase repo prefix when multi-repo workspace is used.
	normFiles := make([]string, 0, len(files))
	filesByPrefix := make(map[string][]string)
	for _, f := range files {
		np := relNormalizeFilePath(f.Path)
		if np == "" {
			continue
		}
		normFiles = append(normFiles, np)
		if idx := strings.IndexByte(np, '/'); idx > 0 {
			pfx := strings.ToLower(np[:idx])
			filesByPrefix[pfx] = append(filesByPrefix[pfx], np)
		}
	}
	normFiles = relDedupeStrings(normFiles, 120)

	// Discover Git repos & capture live branch + short HEAD commit in ONE git spawn per repo.
	taskRepos := gitOpsDiscoverTaskRepos(ctx, &t)
	var repos []domain.ReleaseRepoEntry
	seenRepo := map[string]bool{}
	for _, tr := range taskRepos {
		name := strings.TrimSpace(tr.Name)
		if name == "" {
			name = filepath.Base(tr.Dir)
		}
		branch, head, _ := relGitBranchAndHead(ctx, tr.Dir)
		if branch == "" || branch == "HEAD" {
			branch = strings.TrimSpace(t.BranchName)
		}
		entry := domain.ReleaseRepoEntry{
			Name:          name,
			Dir:           tr.Dir,
			Branch:        branch,
			Commit:        head,
			CurrentBranch: branch,
			CurrentHead:   head,
		}
		pfxKey := strings.ToLower(strings.TrimSpace(tr.Name))
		if pfxKey != "" && len(filesByPrefix[pfxKey]) > 0 {
			entry.Files = relDedupeStrings(filesByPrefix[pfxKey], 60)
		} else if len(taskRepos) == 1 && len(normFiles) > 0 {
			entry.Files = normFiles
		}
		if t.DevOps != nil {
			if t.DevOps.RepoName == "" || strings.EqualFold(t.DevOps.RepoName, name) || len(taskRepos) == 1 {
				entry.MRID = strings.TrimSpace(t.DevOps.MRID)
				entry.MRURL = strings.TrimSpace(t.DevOps.MRURL)
			}
		}
		key := strings.ToLower(name)
		if !seenRepo[key] {
			seenRepo[key] = true
			repos = append(repos, entry)
		}
	}
	// Fallback single repo entry when task has repo label / DevOps info without local .git access.
	if len(repos) == 0 {
		fallbackName := strings.TrimSpace(t.RepoLabel)
		if fallbackName == "" && t.DevOps != nil {
			fallbackName = strings.TrimSpace(t.DevOps.RepoName)
		}
		if fallbackName == "" && strings.TrimSpace(t.RepoPath) != "" {
			fallbackName = filepath.Base(strings.TrimSpace(t.RepoPath))
		}
		if fallbackName != "" || strings.TrimSpace(t.BranchName) != "" {
			if fallbackName == "" {
				fallbackName = "默认仓库"
			}
			entry := domain.ReleaseRepoEntry{
				Name:   fallbackName,
				Dir:    strings.TrimSpace(t.RepoPath),
				Branch: strings.TrimSpace(t.BranchName),
				Files:  normFiles,
			}
			if t.DevOps != nil {
				entry.MRID = strings.TrimSpace(t.DevOps.MRID)
				entry.MRURL = strings.TrimSpace(t.DevOps.MRURL)
				if entry.Branch == "" {
					entry.Branch = strings.TrimSpace(t.DevOps.Branch)
				}
			}
			repos = append(repos, entry)
		}
	}

	// Auto-extract configs, migrations, dependencies, and verify points from files + summary.
	combinedText := strings.TrimSpace(t.Summary + "\n" + t.ExtraNotes + "\n" + t.Description)
	var autoConfigs []string
	var autoMigs []string
	for _, f := range normFiles {
		if relConfigFileRe.MatchString(f) {
			autoConfigs = append(autoConfigs, "配置文件变更："+f)
		}
		if relMigFileRe.MatchString(f) {
			autoMigs = append(autoMigs, "SQL/迁移文件："+f)
		}
	}
	autoConfigs = relDedupeStrings(append(autoConfigs, relExtractLinesByPattern(combinedText, relConfigLineRe, 6)...), 10)
	autoMigs = relDedupeStrings(append(autoMigs, relExtractLinesByPattern(combinedText, relMigLineRe, 6)...), 10)
	autoDeps := relExtractLinesByPattern(combinedText, relDepLineRe, 5)
	autoVerify := relExtractLinesByPattern(combinedText, relVerifyLineRe, 5)
	if len(autoVerify) == 0 && strings.TrimSpace(t.Summary) != "" {
		firstLine := strings.TrimSpace(strings.Split(strings.ReplaceAll(t.Summary, "\r\n", "\n"), "\n")[0])
		firstLine = strings.TrimLeft(firstLine, "#-*• ")
		if len([]rune(firstLine)) > 120 {
			firstLine = string([]rune(firstLine)[:120]) + "…"
		}
		if firstLine != "" {
			autoVerify = append(autoVerify, firstLine)
		}
	}

	// Merge fresh auto-detected repos/files while strictly preserving user-edited manual entries!
	if len(repos) > 0 {
		if rec.UserEdited && len(rec.Repos) > 0 {
			// Strictly preserve user-edited Branch/Commit/MR/Files; only refresh live CurrentBranch/CurrentHead or fill blank fields.
			byName := make(map[string]domain.ReleaseRepoEntry, len(repos))
			for _, r := range repos {
				byName[strings.ToLower(strings.TrimSpace(r.Name))] = r
			}
			merged := make([]domain.ReleaseRepoEntry, 0, len(rec.Repos))
			for _, old := range rec.Repos {
				k := strings.ToLower(strings.TrimSpace(old.Name))
				if fresh, ok := byName[k]; ok {
					if fresh.CurrentBranch != "" {
						old.CurrentBranch = fresh.CurrentBranch
					}
					if fresh.CurrentHead != "" {
						old.CurrentHead = fresh.CurrentHead
					}
					if old.Branch == "" && fresh.Branch != "" {
						old.Branch = fresh.Branch
					}
					if old.Commit == "" && fresh.Commit != "" {
						old.Commit = fresh.Commit
					}
					if old.MRID == "" && fresh.MRID != "" {
						old.MRID = fresh.MRID
					}
					if old.MRURL == "" && fresh.MRURL != "" {
						old.MRURL = fresh.MRURL
					}
					if len(old.Files) == 0 && len(fresh.Files) > 0 {
						old.Files = fresh.Files
					}
					if old.Dir == "" && fresh.Dir != "" {
						old.Dir = fresh.Dir
					}
				}
				merged = append(merged, old)
			}
			rec.Repos = merged
		} else {
			rec.Repos = repos
		}
	}
	if len(normFiles) > 0 && (!rec.UserEdited || len(rec.Files) == 0) {
		rec.Files = relDedupeStrings(append(rec.Files, normFiles...), 120)
	}
	if !rec.UserEdited {
		rec.Configs = relDedupeStrings(append(rec.Configs, autoConfigs...), 24)
		rec.Migrations = relDedupeStrings(append(rec.Migrations, autoMigs...), 24)
		rec.Dependencies = relDedupeStrings(append(rec.Dependencies, autoDeps...), 16)
		rec.VerifyPoints = relDedupeStrings(append(rec.VerifyPoints, autoVerify...), 16)
	} else if len(rec.VerifyPoints) == 0 && len(autoVerify) > 0 {
		rec.VerifyPoints = relDedupeStrings(autoVerify, 16)
	}
	rec.UpdatedAt = now
	return rec
}

// StageTaskRelease attaches or updates a task's production release stage (used right after ReviewAccept or manually).
func (s *Scheduler) StageTaskRelease(ctx context.Context, taskID string, stage domain.ReleaseStage, batch, notes string, directProd bool) (*domain.ReleaseRecord, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return nil, errors.New("taskId 不能为空")
	}
	if !relValidStage(stage) {
		return nil, fmt.Errorf("无效的发布阶段：%q（仅支持 pending_prod、released_prod 或空字符串）", stage)
	}
	t, err := s.store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, errors.New("任务不存在")
	}
	if stage == domain.ReleaseStageNone {
		mutated := false
		_, err = s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
			if cur.Release == nil {
				return false, nil
			}
			cur.Release = nil
			cur.UpdatedAt = time.Now().UTC()
			mutated = true
			return true, nil
		})
		if err != nil {
			return nil, err
		}
		if mutated {
			s.emit("state:changed", nil)
		}
		return nil, nil
	}
	if relIsDeployOrVerifyTask(t.Release) {
		return nil, errors.New("发版/核对任务本身不能加入待发生产清单，请直接勾选其关联的源待发任务")
	}

	// Only run Git discovery / auto-extraction when the task has no manifest yet, was blocked/reworked, or has no repos yet.
	var extracted *domain.ReleaseRecord
	if t.Release == nil || t.Release.Blocked || (!t.Release.UserEdited && len(t.Release.Repos) == 0) {
		b := s.buildAutoReleaseManifest(ctx, *t, t.Release)
		extracted = &b
	}

	now := time.Now().UTC()
	var saved domain.ReleaseRecord
	_, err = s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
		if relIsDeployOrVerifyTask(cur.Release) {
			return false, errors.New("发版/核对任务本身不能加入待发生产清单")
		}
		var next domain.ReleaseRecord
		if cur.Release != nil && extracted == nil {
			next = *cur.Release
		} else if extracted != nil {
			next = *extracted
			if cur.Release != nil && cur.Release.UserEdited && !next.UserEdited {
				next = *cur.Release
			}
		}
		next.Stage = stage
		next.Blocked = false
		next.BlockedReason = ""
		if strings.TrimSpace(batch) != "" {
			next.Batch = strings.TrimSpace(batch)
		}
		if strings.TrimSpace(notes) != "" {
			nTrim := strings.TrimSpace(notes)
			if strings.TrimSpace(next.Notes) == "" {
				next.Notes = nTrim
			} else if !strings.Contains(next.Notes, nTrim) {
				next.Notes = strings.TrimSpace(next.Notes) + "\n" + nTrim
			}
		}
		if stage == domain.ReleaseStagePendingProd {
			if next.StagedAt == nil {
				next.StagedAt = &now
			}
			next.ReleasedAt = nil
			next.DirectProd = false
			if next.ManualEntry {
				cur.Phase = "待发生产"
			}
		} else if stage == domain.ReleaseStageReleasedProd {
			next.ReleasedAt = &now
			next.DirectProd = directProd || next.DirectProd
			if next.StagedAt == nil {
				next.StagedAt = &now
			}
			if next.ManualEntry {
				cur.Phase = "已发生产"
			}
		}
		next.UpdatedAt = now
		copyRec := next
		cur.Release = &copyRec
		cur.UpdatedAt = now
		saved = next
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return &saved, nil
}

// SaveReleaseManifest updates an existing task's release manifest OR creates a standalone manual release entry.
func (s *Scheduler) SaveReleaseManifest(ctx context.Context, req domain.SaveReleaseManifestRequest) (*domain.Task, error) {
	now := time.Now().UTC()
	tid := strings.TrimSpace(req.TaskID)
	if !relValidStage(req.Stage) {
		return nil, fmt.Errorf("无效的发布阶段：%q", req.Stage)
	}

	// Case 1: Create a standalone manual release item (for hand-edited configs / non-StarHelm hotfixes).
	if tid == "" {
		title := strings.TrimSpace(req.Title)
		if title == "" {
			return nil, errors.New("手动登记待发项需要填写标题")
		}
		stage := req.Stage
		if stage == domain.ReleaseStageNone {
			stage = domain.ReleaseStagePendingProd
		}
		rec := domain.ReleaseRecord{
			Stage:        stage,
			Batch:        strings.TrimSpace(req.Batch),
			DirectProd:   req.DirectProd,
			ManualEntry:  true,
			Repos:        req.Repos,
			Configs:      relDedupeStrings(req.Configs, 24),
			Migrations:   relDedupeStrings(req.Migrations, 24),
			Dependencies: relDedupeStrings(req.Dependencies, 16),
			VerifyPoints: relDedupeStrings(req.VerifyPoints, 16),
			Notes:        strings.TrimSpace(req.Notes),
			ReleaseTag:   strings.TrimSpace(req.ReleaseTag),
			UserEdited:   true,
			StagedAt:     &now,
			UpdatedAt:    now,
		}
		if stage == domain.ReleaseStageReleasedProd {
			rec.ReleasedAt = &now
		}
		for _, r := range rec.Repos {
			rec.Files = relDedupeStrings(append(rec.Files, r.Files...), 120)
		}
		manID := "rel_" + uuid.NewString()[:8]
		t := domain.Task{
			ID:          manID,
			ExternalID:  manID,
			Source:      domain.SourceLocal,
			SourceLabel: "手动登记发布项",
			Title:       title,
			Description: strings.TrimSpace(req.Notes),
			Summary:     strings.TrimSpace(req.Notes),
			Status:      domain.StatusDone,
			Phase:       "待发生产",
			IsCodeTask:  true,
			Release:     &rec,
			CompletedAt: &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if stage == domain.ReleaseStageReleasedProd {
			t.Phase = "已发生产"
		}
		if err := s.store.SaveTask(ctx, t); err != nil {
			return nil, err
		}
		s.emit("state:changed", nil)
		return &t, nil
	}

	// Case 2: Update an existing task's release manifest.
	t, err := s.store.GetTask(ctx, tid)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, errors.New("任务不存在")
	}

	var autoExtracted *domain.ReleaseRecord
	if req.AutoExtract || t.Release == nil {
		b := s.buildAutoReleaseManifest(ctx, *t, t.Release)
		autoExtracted = &b
	}
	fullFormSave := req.Repos != nil && req.Configs != nil && req.Migrations != nil

	updated, err := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
		var base domain.ReleaseRecord
		if autoExtracted != nil && (req.AutoExtract || cur.Release == nil) {
			base = *autoExtracted
		} else if cur.Release != nil {
			base = *cur.Release
		}
		if req.Stage != "" {
			base.Stage = req.Stage
		} else if base.Stage == "" {
			base.Stage = domain.ReleaseStagePendingProd
		}
		if base.Stage == domain.ReleaseStagePendingProd {
			if base.StagedAt == nil {
				base.StagedAt = &now
			}
			base.ReleasedAt = nil
		}
		if base.Stage == domain.ReleaseStageReleasedProd && base.ReleasedAt == nil {
			base.ReleasedAt = &now
		}
		if req.DirectProd {
			base.DirectProd = true
		}
		if !req.AutoExtract {
			if base.ManualEntry && strings.TrimSpace(req.Title) != "" {
				cur.Title = strings.TrimSpace(req.Title)
			}
			if fullFormSave || strings.TrimSpace(req.Batch) != "" {
				base.Batch = strings.TrimSpace(req.Batch)
			}
			if req.Repos != nil {
				base.Repos = req.Repos
				var fAll []string
				for _, r := range req.Repos {
					fAll = append(fAll, r.Files...)
				}
				if len(fAll) > 0 {
					base.Files = relDedupeStrings(fAll, 120)
				}
			}
			if req.Configs != nil {
				base.Configs = relDedupeStrings(req.Configs, 24)
			}
			if req.Migrations != nil {
				base.Migrations = relDedupeStrings(req.Migrations, 24)
			}
			if req.Dependencies != nil {
				base.Dependencies = relDedupeStrings(req.Dependencies, 16)
			}
			if req.VerifyPoints != nil {
				base.VerifyPoints = relDedupeStrings(req.VerifyPoints, 16)
			}
			if fullFormSave || strings.TrimSpace(req.Notes) != "" {
				base.Notes = strings.TrimSpace(req.Notes)
			}
			if strings.TrimSpace(req.ReleaseTag) != "" {
				base.ReleaseTag = strings.TrimSpace(req.ReleaseTag)
			}
			base.UserEdited = true
		}
		if cur.Status == domain.StatusDone || cur.Status == domain.StatusArchived {
			base.Blocked = false
			base.BlockedReason = ""
		}
		if base.ManualEntry {
			if base.Stage == domain.ReleaseStageReleasedProd {
				cur.Phase = "已发生产"
			} else {
				cur.Phase = "待发生产"
			}
		}
		base.UpdatedAt = now
		copyRec := base
		cur.Release = &copyRec
		cur.UpdatedAt = now
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return updated, nil
}

// MarkTasksReleased marks tasks as released_prod, reverts released_prod -> pending_prod, or clears release tracking.
// When TaskIDs is empty and Revert/Remove are false, targets all non-blocked pending_prod tasks (whole release).
func (s *Scheduler) MarkTasksReleased(ctx context.Context, req domain.MarkReleasedRequest) (int, error) {
	ids := relDedupeStrings(req.TaskIDs, 200)
	if len(ids) == 0 && !req.Revert && !req.Remove {
		tasks, err := s.store.ListTasksLight(ctx)
		if err != nil {
			return 0, err
		}
		for _, t := range tasks {
			if t.Release != nil && t.Release.Stage == domain.ReleaseStagePendingProd && !t.Release.Blocked &&
				(t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusReview) {
				ids = append(ids, t.ID)
			}
		}
	}
	if len(ids) == 0 {
		return 0, errors.New("请至少选择一条发布项")
	}
	now := time.Now().UTC()
	changedCount := 0
	for _, id := range ids {
		if req.Remove {
			mutated := false
			_, uErr := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
				if cur.Release == nil {
					return false, nil
				}
				cur.Release = nil
				cur.UpdatedAt = now
				mutated = true
				return true, nil
			})
			if uErr == nil && mutated {
				changedCount++
			}
			continue
		}
		if req.Revert {
			mutated := false
			_, uErr := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
				if cur.Release == nil {
					return false, nil
				}
				cur.Release.Stage = domain.ReleaseStagePendingProd
				cur.Release.ReleasedAt = nil
				cur.Release.DirectProd = false
				if cur.Release.StagedAt == nil {
					cur.Release.StagedAt = &now
				}
				if strings.TrimSpace(req.Notes) != "" {
					cur.Release.Notes = strings.TrimSpace(strings.TrimSpace(cur.Release.Notes) + "\n[撤回待发布] " + strings.TrimSpace(req.Notes))
				}
				if cur.Release.ManualEntry {
					cur.Phase = "待发生产"
				}
				cur.Release.UpdatedAt = now
				cur.UpdatedAt = now
				mutated = true
				return true, nil
			})
			if uErr == nil && mutated {
				changedCount++
			}
			continue
		}
		// Mark released_prod — pre-extract only if task has no Release record yet.
		var autoRec *domain.ReleaseRecord
		if pre, pErr := s.store.GetTask(ctx, id); pErr == nil && pre != nil {
			if pre.Release == nil {
				b := s.buildAutoReleaseManifest(ctx, *pre, nil)
				autoRec = &b
			}
		} else {
			continue
		}
		mutated := false
		_, uErr := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
			var base domain.ReleaseRecord
			if cur.Release != nil {
				base = *cur.Release
			} else if autoRec != nil {
				base = *autoRec
			}
			base.Stage = domain.ReleaseStageReleasedProd
			base.Blocked = false
			base.BlockedReason = ""
			if base.StagedAt == nil {
				base.StagedAt = &now
			}
			base.ReleasedAt = &now
			if tag := strings.TrimSpace(req.ReleaseTag); tag != "" {
				base.ReleaseTag = tag
			}
			if batch := strings.TrimSpace(req.Batch); batch != "" {
				base.Batch = batch
			}
			if note := strings.TrimSpace(req.Notes); note != "" {
				if strings.TrimSpace(base.Notes) == "" {
					base.Notes = note
				} else if !strings.Contains(base.Notes, note) {
					base.Notes = strings.TrimSpace(base.Notes) + "\n" + note
				}
			}
			if base.ManualEntry {
				cur.Phase = "已发生产"
			}
			base.UpdatedAt = now
			copyRec := base
			cur.Release = &copyRec
			cur.UpdatedAt = now
			mutated = true
			return true, nil
		})
		if uErr == nil && mutated {
			changedCount++
		}
	}
	if changedCount > 0 {
		s.emit("state:changed", nil)
	}
	return changedCount, nil
}

// BuildReleaseCenterViewFromTasks constructs a pure in-memory ReleaseCenterView (zero Git spawns)
// shared by both live Scheduler and offline MCP fallback so their JSON contracts stay 100% identical.
func BuildReleaseCenterViewFromTasks(tasks []domain.Task) domain.ReleaseCenterView {
	return buildReleaseCenterView(context.Background(), tasks, false)
}

// ListReleaseCenter builds the live Release Center view with bounded parallel Git staleness and cross-task overlap diagnostics.
func (s *Scheduler) ListReleaseCenter(ctx context.Context, refreshGit bool) (domain.ReleaseCenterView, error) {
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return domain.ReleaseCenterView{}, err
	}
	return buildReleaseCenterView(ctx, tasks, refreshGit), nil
}

func buildReleaseCenterView(ctx context.Context, tasks []domain.Task, refreshGit bool) domain.ReleaseCenterView {
	view := domain.ReleaseCenterView{
		Pending:   make([]domain.ReleaseItemView, 0, 16),
		Released:  make([]domain.ReleaseItemView, 0, 24),
		CheckedAt: time.Now().UTC(),
	}

	type gitRepoLive struct {
		branch       string
		head         string
		behindOrigin int
		checked      bool
		missingDir   bool
	}
	type aheadQuery struct {
		dirKey string
		dir    string
		commit string
	}
	type aheadRes struct {
		count       int
		unreachable bool
	}

	resolveRepoDir := func(repo domain.ReleaseRepoEntry, taskRepoPath string) (string, bool) {
		dir := strings.TrimSpace(repo.Dir)
		if dir != "" {
			if st, err := os.Stat(dir); err == nil && st.IsDir() {
				return filepath.Clean(dir), true
			}
		}
		if rp := strings.TrimSpace(taskRepoPath); rp != "" {
			if strings.TrimSpace(repo.Name) != "" {
				cand := filepath.Join(rp, repo.Name)
				if st, err := os.Stat(cand); err == nil && st.IsDir() {
					return filepath.Clean(cand), true
				}
			}
			if st, err := os.Stat(rp); err == nil && st.IsDir() {
				return filepath.Clean(rp), true
			}
		}
		if dir != "" {
			return filepath.Clean(dir), false
		}
		return "", false
	}

	repoLiveCache := map[string]gitRepoLive{}
	aheadCache := map[string]aheadRes{}

	if refreshGit {
		uniqueDirs := map[string]string{}
		uniqueAheads := map[string]aheadQuery{}
		for _, t := range tasks {
			if t.Release == nil || t.Release.Stage != domain.ReleaseStagePendingProd {
				continue
			}
			for _, r := range t.Release.Repos {
				dir, exists := resolveRepoDir(r, t.RepoPath)
				if dir == "" {
					continue
				}
				dk := strings.ToLower(dir)
				if !exists {
					repoLiveCache[dk] = gitRepoLive{missingDir: true}
					continue
				}
				uniqueDirs[dk] = dir
				if c := strings.TrimSpace(r.Commit); c != "" {
					ak := dk + "|" + strings.ToLower(c)
					uniqueAheads[ak] = aheadQuery{dirKey: dk, dir: dir, commit: c}
				}
			}
		}

		probeCtx, cancelProbe := context.WithTimeout(ctx, 6*time.Second)
		defer cancelProbe()
		const maxWorkers = 6

		var mu sync.Mutex
		dirJobs := make(chan [2]string, len(uniqueDirs))
		for dk, dir := range uniqueDirs {
			dirJobs <- [2]string{dk, dir}
		}
		close(dirJobs)
		var wg sync.WaitGroup
		wCount := maxWorkers
		if len(uniqueDirs) < wCount {
			wCount = len(uniqueDirs)
		}
		for w := 0; w < wCount; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range dirJobs {
					dk, dir := job[0], job[1]
					br, hd, ok := relGitBranchAndHead(probeCtx, dir)
					behind := 0
					if ok && br != "" && br != "HEAD" {
						if cntStr, okCnt := relRunGitStatus(probeCtx, dir, "rev-list", "--count", "HEAD..origin/"+br); okCnt && cntStr != "" {
							if n, pErr := strconv.Atoi(cntStr); pErr == nil && n > 0 {
								behind = n
							}
						}
					}
					mu.Lock()
					repoLiveCache[dk] = gitRepoLive{branch: br, head: hd, behindOrigin: behind, checked: ok && hd != ""}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()

		var pendingAheads []aheadQuery
		for _, q := range uniqueAheads {
			live := repoLiveCache[q.dirKey]
			if live.checked && live.head != "" && !strings.EqualFold(q.commit, live.head) {
				pendingAheads = append(pendingAheads, q)
			}
		}
		if len(pendingAheads) > 0 {
			aJobs := make(chan aheadQuery, len(pendingAheads))
			for _, q := range pendingAheads {
				aJobs <- q
			}
			close(aJobs)
			awCount := maxWorkers
			if len(pendingAheads) < awCount {
				awCount = len(pendingAheads)
			}
			for w := 0; w < awCount; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for q := range aJobs {
						ak := q.dirKey + "|" + strings.ToLower(q.commit)
						cntStr, ok := relRunGitStatus(probeCtx, q.dir, "rev-list", "--count", q.commit+"..HEAD")
						var ar aheadRes
						if !ok {
							ar.unreachable = true
						} else if n, pErr := strconv.Atoi(cntStr); pErr == nil && n > 0 {
							ar.count = n
						}
						mu.Lock()
						aheadCache[ak] = ar
						mu.Unlock()
					}
				}()
			}
			wg.Wait()
		}
	}

	batchSet := map[string]bool{}
	var allTracked []domain.ReleaseItemView

	for _, t := range tasks {
		if t.Release == nil || t.Release.Stage == domain.ReleaseStageNone {
			continue
		}
		rec := *t.Release
		if rec.Stage == domain.ReleaseStagePendingProd &&
			t.Status != domain.StatusDone && t.Status != domain.StatusArchived && t.Status != domain.StatusReview {
			rec.Blocked = true
			if rec.BlockedReason == "" {
				rec.BlockedReason = "任务当前处于「" + string(t.Status) + "」状态，返工完成后将自动恢复可发布"
			}
		}
		if b := strings.TrimSpace(rec.Batch); b != "" {
			batchSet[b] = true
		}

		staleTotal := 0
		if refreshGit && rec.Stage == domain.ReleaseStagePendingProd {
			reposCopy := make([]domain.ReleaseRepoEntry, len(rec.Repos))
			copy(reposCopy, rec.Repos)
			for i := range reposCopy {
				dir, _ := resolveRepoDir(reposCopy[i], t.RepoPath)
				if dir == "" {
					continue
				}
				dk := strings.ToLower(dir)
				live := repoLiveCache[dk]
				if live.missingDir {
					reposCopy[i].DriftWarning = "本地工作目录已不存在，请核对远端仓库最新提交"
					continue
				}
				if live.checked {
					reposCopy[i].CurrentBranch = live.branch
					reposCopy[i].CurrentHead = live.head
					reposCopy[i].BehindOrigin = live.behindOrigin
					if reposCopy[i].Branch != "" && live.branch != "" && live.branch != "HEAD" && !strings.EqualFold(reposCopy[i].Branch, live.branch) {
						reposCopy[i].DriftWarning = fmt.Sprintf("本地分支已切换（快照：%s → 当前：%s）", reposCopy[i].Branch, live.branch)
					}
					if c := strings.TrimSpace(reposCopy[i].Commit); c != "" && live.head != "" && !strings.EqualFold(c, live.head) {
						ar := aheadCache[dk+"|"+strings.ToLower(c)]
						if ar.unreachable {
							if reposCopy[i].DriftWarning == "" {
								reposCopy[i].DriftWarning = fmt.Sprintf("快照提交 %s 在当前分支不可达（可能已变基或切分支）", c)
							}
						} else if ar.count > 0 {
							reposCopy[i].AheadCommits = ar.count
							staleTotal += ar.count
						}
					}
				}
			}
			rec.Repos = reposCopy
		}

		hasWT := false
		if t.UseWorktree || strings.TrimSpace(t.OrcaWorktreeID) != "" {
			ws := gitOpsResolveTaskWorkspace(&t)
			if ws != "" {
				if _, stErr := os.Stat(ws); stErr == nil {
					hasWT = true
				}
			}
		}

		var doneSubs []domain.BatchSubtask
		for _, sub := range t.Subtasks {
			if sub.Done {
				doneSubs = append(doneSubs, sub)
			}
		}

		sum := strings.TrimSpace(t.Summary)
		if len([]rune(sum)) > 220 {
			sum = string([]rune(sum)[:220]) + "…"
		}
		item := domain.ReleaseItemView{
			TaskID:       t.ID,
			Title:        t.Title,
			TaskStatus:   t.Status,
			Source:       t.Source,
			SourceLabel:  t.SourceLabel,
			SourceURL:    t.SourceURL,
			Subtasks:     doneSubs,
			Release:      rec,
			StaleCommits: staleTotal,
			HasWorktree:  hasWT,
			Summary:      sum,
		}
		allTracked = append(allTracked, item)
	}

	relAnnotateOverlaps(allTracked)

	for _, item := range allTracked {
		if item.Release.Stage == domain.ReleaseStagePendingProd {
			view.Pending = append(view.Pending, item)
			if item.Release.Blocked {
				view.BlockedCount++
			}
		} else if item.Release.Stage == domain.ReleaseStageReleasedProd {
			view.Released = append(view.Released, item)
		}
	}

	sort.SliceStable(view.Pending, func(i, j int) bool {
		return relItemTime(view.Pending[i]).After(relItemTime(view.Pending[j]))
	})
	sort.SliceStable(view.Released, func(i, j int) bool {
		return relItemTime(view.Released[i]).After(relItemTime(view.Released[j]))
	})
	if len(view.Released) > 120 {
		view.Released = view.Released[:120]
	}

	for b := range batchSet {
		view.Batches = append(view.Batches, b)
	}
	sort.Strings(view.Batches)
	view.PendingCount = len(view.Pending)
	view.ReleasedCount = len(view.Released)
	return view
}

func relItemTime(it domain.ReleaseItemView) time.Time {
	if it.Release.Stage == domain.ReleaseStageReleasedProd && it.Release.ReleasedAt != nil && !it.Release.ReleasedAt.IsZero() {
		return *it.Release.ReleasedAt
	}
	if it.Release.StagedAt != nil && !it.Release.StagedAt.IsZero() {
		return *it.Release.StagedAt
	}
	return it.Release.UpdatedAt
}

func relQualifyFileKey(repoName, filePath string) string {
	nf := strings.ToLower(relNormalizeFilePath(filePath))
	if nf == "" {
		return ""
	}
	rn := strings.ToLower(strings.TrimSpace(repoName))
	if rn == "" {
		return nf
	}
	if strings.HasPrefix(nf, rn+"/") {
		return nf
	}
	return rn + "/" + nf
}

func relAnnotateOverlaps(items []domain.ReleaseItemView) {
	type fpInfo struct {
		files   map[string]bool
		cfgKeys map[string]bool
		repos   map[string]bool
		ts      time.Time
		id      string
	}
	fps := make([]fpInfo, len(items))
	for i, it := range items {
		fm := map[string]bool{}
		rm := map[string]bool{}
		singleRepoName := ""
		if len(it.Release.Repos) == 1 {
			singleRepoName = strings.TrimSpace(it.Release.Repos[0].Name)
		}
		for _, r := range it.Release.Repos {
			if rn := strings.ToLower(strings.TrimSpace(r.Name)); rn != "" {
				rm[rn] = true
			}
			for _, f := range r.Files {
				if qf := relQualifyFileKey(r.Name, f); qf != "" {
					fm[qf] = true
				}
			}
		}
		for _, f := range it.Release.Files {
			if qf := relQualifyFileKey(singleRepoName, f); qf != "" {
				fm[qf] = true
			}
		}
		cm := map[string]bool{}
		for _, k := range relExtractConfigKeys(it.Release.Configs) {
			cm[k] = true
		}
		fps[i] = fpInfo{files: fm, cfgKeys: cm, repos: rm, ts: relItemTime(it), id: it.TaskID}
	}

	isNewer := func(other, self fpInfo) bool {
		if other.ts.After(self.ts) {
			return true
		}
		if other.ts.Equal(self.ts) {
			return other.id > self.id
		}
		return false
	}

	for i := range items {
		if items[i].Release.Stage != domain.ReleaseStagePendingProd {
			continue
		}
		for j := range items {
			if i == j {
				continue
			}
			if items[j].Release.Stage == domain.ReleaseStageReleasedProd && !isNewer(fps[j], fps[i]) {
				continue
			}
			var sharedFiles []string
			for f := range fps[i].files {
				if fps[j].files[f] {
					sharedFiles = append(sharedFiles, f)
				}
			}
			var sharedCfgs []string
			for k := range fps[i].cfgKeys {
				if fps[j].cfgKeys[k] {
					sharedCfgs = append(sharedCfgs, k)
				}
			}
			if len(sharedFiles) == 0 && len(sharedCfgs) == 0 {
				continue
			}
			sort.Strings(sharedFiles)
			sort.Strings(sharedCfgs)
			sharedRepo := ""
			for r := range fps[i].repos {
				if fps[j].repos[r] {
					sharedRepo = r
					break
				}
			}
			items[i].Overlaps = append(items[i].Overlaps, domain.ReleaseOverlapHint{
				OtherTaskID:    items[j].TaskID,
				OtherTaskTitle: items[j].Title,
				OtherStage:     string(items[j].Release.Stage),
				OtherBlocked:   items[j].Release.Blocked,
				Repo:           sharedRepo,
				SharedFiles:    sharedFiles,
				SharedConfigs:  sharedCfgs,
				NewerThanSelf:  isNewer(fps[j], fps[i]),
			})
		}
	}
}

// AnalyzeReleasePlan reconciles selected (or all non-blocked) pending_prod tasks into a unified final release plan,
// detecting stale commits, cross-task file/config overrides, and partial-release coupling risks, enhanced by AI when available.
func (s *Scheduler) AnalyzeReleasePlan(ctx context.Context, taskIDs []string, useAI bool) (domain.ReleaseAnalysisResult, error) {
	center, err := s.ListReleaseCenter(ctx, true)
	if err != nil {
		return domain.ReleaseAnalysisResult{}, err
	}

	selectedSet := map[string]bool{}
	explicitSelection := len(taskIDs) > 0
	for _, id := range taskIDs {
		if cid := strings.TrimSpace(id); cid != "" {
			selectedSet[cid] = true
		}
	}

	var chosen []domain.ReleaseItemView
	var unselectedPending []domain.ReleaseItemView
	for _, it := range center.Pending {
		if explicitSelection {
			if selectedSet[it.TaskID] {
				chosen = append(chosen, it)
			} else {
				unselectedPending = append(unselectedPending, it)
			}
		} else {
			if it.Release.Blocked {
				unselectedPending = append(unselectedPending, it)
			} else {
				chosen = append(chosen, it)
			}
		}
	}
	if len(chosen) == 0 {
		return domain.ReleaseAnalysisResult{}, errors.New("当前没有可分析的待发布任务（请先将测试通过的任务加入待发布，或勾选目标任务）")
	}

	// Order chronologically (oldest -> newest) so later changes clearly supersede earlier ones!
	sort.SliceStable(chosen, func(i, j int) bool {
		return relItemTime(chosen[i]).Before(relItemTime(chosen[j]))
	})

	scopeLabel := fmt.Sprintf("整体发布（全部 %d 项）", len(chosen))
	if explicitSelection {
		scopeLabel = fmt.Sprintf("自选发布（已选 %d / %d 项）", len(chosen), len(center.Pending))
	}

	res := buildDeterministicReleaseAnalysis(scopeLabel, chosen, unselectedPending, explicitSelection)

	if useAI {
		cfg, _ := s.store.LoadSettings(ctx)
		stations := s.intelSnapshotStations()
		if intelHasReadyAI(cfg, stations) {
			aiCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			raw, engine, aiErr := sources.RunUnifiedHelperAI(aiCtx, cfg, stations, sources.HelperAIOptions{
				PreferredEngine:  intelPreferredEngine(cfg),
				SystemPrompt:     "你是资深发布经理与 DevOps 架构师。请对多条跨天累计的待发生产任务做统一归并研判，特别关注后续改动覆盖旧配置/旧代码、部分发布时的耦合连带风险、以及 SQL 与服务发布先后顺序。只输出严格合法的 JSON 对象，不要 markdown 代码块包裹。",
				UserPrompt:       buildReleaseAnalysisPrompt(chosen, unselectedPending, res),
				Temperature:      0.15,
				Timeout:          22 * time.Second,
				BackgroundBudget: false,
			})
			cancel()
			if aiErr == nil && strings.TrimSpace(raw) != "" {
				if merged, ok := mergeAIReleaseAnalysis(res, raw, engine); ok {
					return merged, nil
				}
				res.Fallback = true
				res.ErrorDetail = "AI 返回格式非有效 JSON，已自动降级规则合成"
			} else if aiErr != nil {
				res.Fallback = true
				res.ErrorDetail = aiErr.Error()
			}
		}
	}
	return res, nil
}

func buildDeterministicReleaseAnalysis(scopeLabel string, chosen, unselected []domain.ReleaseItemView, isPartial bool) domain.ReleaseAnalysisResult {
	now := time.Now().UTC()
	chosenMap := make(map[string]bool, len(chosen))
	selectedIDs := make([]string, 0, len(chosen))
	for _, it := range chosen {
		chosenMap[it.TaskID] = true
		selectedIDs = append(selectedIDs, it.TaskID)
	}
	unselectedMap := make(map[string]domain.ReleaseItemView, len(unselected))
	for _, u := range unselected {
		unselectedMap[u.TaskID] = u
	}

	repoMap := map[string]*domain.ReleaseRepoPlan{}
	repoHasLiveCommit := map[string]bool{}
	var repoOrder []string
	var warnings []string
	var configDecisions []string
	var migrationOrder []string
	var verifyChecklist []string
	coupledIDs := map[string]bool{}

	for _, it := range chosen {
		if it.Release.Blocked {
			warnings = append(warnings, fmt.Sprintf("⛔ 「%s」当前处于返工/未就绪状态（%s），请确认是否移出本次发布", it.Title, it.Release.BlockedReason))
		}
		if it.StaleCommits > 0 {
			warnings = append(warnings, fmt.Sprintf("⏱ 「%s」入清单后关联仓库已前进 +%d 个提交，发布前请核对最新主干/分支代码", it.Title, it.StaleCommits))
		}
		for _, ov := range it.Overlaps {
			sharedAll := make([]string, 0, len(ov.SharedFiles)+len(ov.SharedConfigs))
			sharedAll = append(sharedAll, ov.SharedFiles...)
			sharedAll = append(sharedAll, ov.SharedConfigs...)
			reason := strings.Join(sharedAll, ", ")

			if ov.NewerThanSelf && ov.OtherStage == string(domain.ReleaseStageReleasedProd) {
				warnings = append(warnings, fmt.Sprintf("🔥 线上热修叠加风险：「%s」入清单后，已直发/已上线的「%s」也修改了 %s，发布前务必先拉取生产主干并合入冲突", it.Title, ov.OtherTaskTitle, reason))
				continue
			}
			if ov.NewerThanSelf && chosenMap[ov.OtherTaskID] {
				if len(ov.SharedConfigs) > 0 {
					configDecisions = append(configDecisions, fmt.Sprintf("配置重叠（%s）：「%s」之后被「%s」再次修改，请以后者最终值为准", strings.Join(ov.SharedConfigs, ", "), it.Title, ov.OtherTaskTitle))
				}
				if len(ov.SharedFiles) > 0 {
					warnings = append(warnings, fmt.Sprintf("⚡ 代码叠加：「%s」与后续「%s」共同改动了 %s，已按最新顺序归并", it.Title, ov.OtherTaskTitle, strings.Join(ov.SharedFiles, ", ")))
				}
			}
			if !chosenMap[ov.OtherTaskID] {
				if other, ok := unselectedMap[ov.OtherTaskID]; ok {
					coupledIDs[other.TaskID] = true
					if isPartial {
						warnings = append(warnings, fmt.Sprintf("⚠️ 部分发布耦合风险：已选「%s」与未勾选的「%s」重叠修改了 %s，单独发布可能连带上线或冲突", it.Title, other.Title, reason))
					} else if other.Release.Blocked {
						warnings = append(warnings, fmt.Sprintf("⚠️ 关联返工风险：已选「%s」与返工中的「%s」重叠修改了 %s，请核实代码隔离", it.Title, other.Title, reason))
					}
				}
			}
		}

		repos := it.Release.Repos
		if len(repos) == 0 {
			repos = []domain.ReleaseRepoEntry{{Name: "未指定仓库 / 配置项"}}
		}
		multiRepoTask := len(repos) > 1
		for idxR, r := range repos {
			rName := strings.TrimSpace(r.Name)
			if rName == "" {
				rName = "默认仓库"
			}
			rk := strings.ToLower(rName)
			plan, ok := repoMap[rk]
			if !ok {
				plan = &domain.ReleaseRepoPlan{Repo: rName}
				repoMap[rk] = plan
				repoOrder = append(repoOrder, rk)
			}
			if r.CurrentBranch != "" {
				plan.Branch = r.CurrentBranch
			} else if r.Branch != "" && !repoHasLiveCommit[rk] {
				plan.Branch = r.Branch
			}
			if r.CurrentHead != "" {
				plan.LatestCommit = r.CurrentHead
				repoHasLiveCommit[rk] = true
			} else if r.Commit != "" && !repoHasLiveCommit[rk] {
				plan.LatestCommit = r.Commit
			}
			if r.MRID != "" {
				mrLbl := "#" + r.MRID
				if r.MRURL != "" {
					mrLbl = fmt.Sprintf("[MR #%s](%s)", r.MRID, r.MRURL)
				}
				plan.MRs = relDedupeStrings(append(plan.MRs, mrLbl), 20)
			}
			plan.TaskTitles = relDedupeStrings(append(plan.TaskTitles, it.Title), 30)
			if !multiRepoTask || idxR == 0 {
				plan.Configs = relDedupeStrings(append(plan.Configs, it.Release.Configs...), 24)
				plan.Migrations = relDedupeStrings(append(plan.Migrations, it.Release.Migrations...), 24)
				plan.Dependencies = relDedupeStrings(append(plan.Dependencies, it.Release.Dependencies...), 16)
			}
			if r.AheadCommits > plan.StaleCommits {
				plan.StaleCommits = r.AheadCommits
			}
			if r.BehindOrigin > 0 {
				plan.CouplingRisks = relDedupeStrings(append(plan.CouplingRisks, fmt.Sprintf("本地分支落后 origin %d 个提交，发布前请先拉取同步", r.BehindOrigin)), 8)
			}
			if r.DriftWarning != "" {
				plan.CouplingRisks = relDedupeStrings(append(plan.CouplingRisks, r.DriftWarning), 8)
				warnings = append(warnings, fmt.Sprintf("⚠️ 仓库漂移（%s）：%s", rName, r.DriftWarning))
			}
		}

		for _, m := range it.Release.Migrations {
			migrationOrder = append(migrationOrder, fmt.Sprintf("[%s] %s", it.Title, m))
		}
		for _, v := range it.Release.VerifyPoints {
			verifyChecklist = append(verifyChecklist, fmt.Sprintf("[%s] %s", it.Title, v))
		}
	}

	repoPlans := make([]domain.ReleaseRepoPlan, 0, len(repoOrder))
	for _, rk := range repoOrder {
		repoPlans = append(repoPlans, *repoMap[rk])
	}
	var coupledList []string
	for id := range coupledIDs {
		coupledList = append(coupledList, id)
	}
	sort.Strings(coupledList)

	warnings = relDedupeStrings(warnings, 20)
	configDecisions = relDedupeStrings(configDecisions, 16)
	migrationOrder = relDedupeStrings(migrationOrder, 20)
	verifyChecklist = relDedupeStrings(verifyChecklist, 20)

	summary := fmt.Sprintf("共归并 %d 项待发任务，涉及 %d 个服务/仓库", len(chosen), len(repoPlans))
	if len(warnings) > 0 {
		summary += fmt.Sprintf("，检测到 %d 条风险/更新提醒", len(warnings))
	} else {
		summary += "，暂未发现明显重叠或落后风险"
	}

	res := domain.ReleaseAnalysisResult{
		ScopeLabel:           scopeLabel,
		SelectedTaskIDs:      selectedIDs,
		UnselectedCoupledIDs: coupledList,
		Summary:              summary,
		Warnings:             warnings,
		ConfigDecisions:      configDecisions,
		RepoPlans:            repoPlans,
		MigrationOrder:       migrationOrder,
		VerifyChecklist:      verifyChecklist,
		Engine:               "本地确定性归并引擎",
		GeneratedAt:          now,
	}
	res.TechMarkdown = renderReleaseTechMarkdown(res, chosen)
	res.AnnouncementMarkdown = renderReleaseAnnouncementMarkdown(res, chosen)
	return res
}

func buildReleaseAnalysisPrompt(chosen, unselected []domain.ReleaseItemView, base domain.ReleaseAnalysisResult) string {
	var sb strings.Builder
	sb.WriteString("请综合分析以下按时间从早到晚排序的待发布任务（后完成的改动会覆盖先完成的同名代码/配置），并输出唯一准确的最终生产发布归并方案。\n\n")
	sb.WriteString("【本次拟发布范围】" + base.ScopeLabel + "\n")
	sb.WriteString("【拟发布任务明细（按入清单时间先后排序）】\n")
	for idx, it := range chosen {
		sb.WriteString(fmt.Sprintf("%d. [%s] %s (入清单:%s)\n", idx+1, it.TaskID, it.Title, relItemTime(it).Local().Format("01-02 15:04")))
		for _, r := range it.Release.Repos {
			sb.WriteString(fmt.Sprintf("   - 仓库:%s 分支:%s(当前:%s) 快照Commit:%s(当前HEAD:%s, 前进+%d)\n",
				r.Name, r.Branch, r.CurrentBranch, r.Commit, r.CurrentHead, r.AheadCommits))
		}
		if len(it.Release.Configs) > 0 {
			sb.WriteString("   - 配置变更: " + strings.Join(it.Release.Configs, "；") + "\n")
		}
		if len(it.Release.Migrations) > 0 {
			sb.WriteString("   - SQL/脚本: " + strings.Join(it.Release.Migrations, "；") + "\n")
		}
		if len(it.Release.Dependencies) > 0 {
			sb.WriteString("   - 依赖/顺序: " + strings.Join(it.Release.Dependencies, "；") + "\n")
		}
		if it.Release.Notes != "" {
			sb.WriteString("   - 备注: " + it.Release.Notes + "\n")
		}
		if it.Summary != "" {
			sb.WriteString("   - 成果摘要: " + it.Summary + "\n")
		}
	}
	if len(unselected) > 0 {
		sb.WriteString("\n【本次未勾选的其余待发布任务（用于核查部分发布耦合风险）】\n")
		for _, u := range unselected {
			sb.WriteString(fmt.Sprintf("- [%s] %s (blocked=%v, files=%d)\n", u.TaskID, u.Title, u.Release.Blocked, len(u.Release.Files)))
		}
	}
	if len(base.Warnings) > 0 {
		sb.WriteString("\n【确定性预检已发现的告警】\n- " + strings.Join(base.Warnings, "\n- ") + "\n")
	}
	sb.WriteString(`
请严格返回如下 JSON（所有字段均为简体中文，简洁直接，不编造不存在的配置或仓库）：
{
  "summary": "一句话总结本次发版范围、关键变更与最大注意点",
  "warnings": ["去重后的关键风险与部分发布耦合告警（最多 8 条）"],
  "configDecisions": ["合并冲突后的最终配置裁定清单（注明最终值与生效原因）"],
  "migrationOrder": ["建议的 SQL/脚本/缓存清理执行先后顺序"],
  "verifyChecklist": ["合并去重后的生产上线回归验收检查点（最多 8 条）"]
}`)
	return sb.String()
}

func mergeAIReleaseAnalysis(base domain.ReleaseAnalysisResult, raw, engine string) (domain.ReleaseAnalysisResult, bool) {
	cleaned := strings.TrimSpace(raw)
	if idx := strings.IndexByte(cleaned, '{'); idx >= 0 {
		cleaned = cleaned[idx:]
	}
	if idx := strings.LastIndexByte(cleaned, '}'); idx >= 0 {
		cleaned = cleaned[:idx+1]
	}
	var parsed struct {
		Summary         string   `json:"summary"`
		Warnings        []string `json:"warnings"`
		ConfigDecisions []string `json:"configDecisions"`
		MigrationOrder  []string `json:"migrationOrder"`
		VerifyChecklist []string `json:"verifyChecklist"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return base, false
	}
	if strings.TrimSpace(parsed.Summary) != "" {
		base.Summary = strings.TrimSpace(parsed.Summary)
	}
	if len(parsed.Warnings) > 0 {
		base.Warnings = relDedupeStrings(append(parsed.Warnings, base.Warnings...), 16)
	}
	if len(parsed.ConfigDecisions) > 0 {
		base.ConfigDecisions = relDedupeStrings(parsed.ConfigDecisions, 16)
	}
	if len(parsed.MigrationOrder) > 0 {
		base.MigrationOrder = relDedupeStrings(parsed.MigrationOrder, 16)
	}
	if len(parsed.VerifyChecklist) > 0 {
		base.VerifyChecklist = relDedupeStrings(parsed.VerifyChecklist, 16)
	}
	base.Engine = engine
	base.TechMarkdown = renderReleaseTechMarkdown(base, nil)
	base.AnnouncementMarkdown = renderReleaseAnnouncementMarkdown(base, nil)
	return base, true
}

func renderReleaseTechMarkdown(res domain.ReleaseAnalysisResult, chosen []domain.ReleaseItemView) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# 生产发布清单（%s）\n\n", res.ScopeLabel))
	sb.WriteString(fmt.Sprintf("> 生成时间：%s · 分析引擎：%s\n\n", res.GeneratedAt.Local().Format("2006-01-02 15:04"), res.Engine))
	sb.WriteString("**总览**：" + res.Summary + "\n\n")

	if len(res.Warnings) > 0 {
		sb.WriteString("## ⚠️ 发版风险与更新提醒\n")
		for _, w := range res.Warnings {
			sb.WriteString("- " + w + "\n")
		}
		sb.WriteString("\n")
	}
	if len(res.ConfigDecisions) > 0 {
		sb.WriteString("## ⚙️ 配置覆盖最终裁定\n")
		for _, c := range res.ConfigDecisions {
			sb.WriteString("- " + c + "\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("## 🚀 按服务/仓库发布明细\n")
	for _, rp := range res.RepoPlans {
		sb.WriteString(fmt.Sprintf("### %s\n", rp.Repo))
		meta := []string{}
		if rp.Branch != "" {
			meta = append(meta, "分支：`"+rp.Branch+"`")
		}
		if rp.LatestCommit != "" {
			meta = append(meta, "最新 Commit：`"+rp.LatestCommit+"`")
		}
		if len(rp.MRs) > 0 {
			meta = append(meta, "MR："+strings.Join(rp.MRs, ", "))
		}
		if rp.StaleCommits > 0 {
			meta = append(meta, fmt.Sprintf("快照后前进 `+%d` 提交", rp.StaleCommits))
		}
		if len(meta) > 0 {
			sb.WriteString("- " + strings.Join(meta, " · ") + "\n")
		}
		if len(rp.TaskTitles) > 0 {
			sb.WriteString("- 包含任务：" + strings.Join(rp.TaskTitles, "；") + "\n")
		}
		if len(rp.Configs) > 0 {
			sb.WriteString("- 配置变更：\n")
			for _, c := range rp.Configs {
				sb.WriteString("  - " + c + "\n")
			}
		}
		if len(rp.Migrations) > 0 {
			sb.WriteString("- SQL / 脚本：\n")
			for _, m := range rp.Migrations {
				sb.WriteString("  - " + m + "\n")
			}
		}
		if len(rp.Dependencies) > 0 {
			sb.WriteString("- 依赖 / 顺序：" + strings.Join(rp.Dependencies, "；") + "\n")
		}
		sb.WriteString("\n")
	}
	if len(res.MigrationOrder) > 0 {
		sb.WriteString("## 🗄️ SQL / 脚本执行顺序\n")
		for i, m := range res.MigrationOrder {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, m))
		}
		sb.WriteString("\n")
	}
	if len(res.VerifyChecklist) > 0 {
		sb.WriteString("## ✅ 线上回归验证要点\n")
		for _, v := range res.VerifyChecklist {
			sb.WriteString("- [ ] " + v + "\n")
		}
		sb.WriteString("\n")
	}
	_ = chosen
	return strings.TrimSpace(sb.String())
}

func renderReleaseAnnouncementMarkdown(res domain.ReleaseAnalysisResult, chosen []domain.ReleaseItemView) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("【生产发布通告】本次计划发布 %d 项更新：\n", len(res.SelectedTaskIDs)))
	idx := 1
	seen := map[string]bool{}
	for _, rp := range res.RepoPlans {
		for _, title := range rp.TaskTitles {
			if seen[title] {
				continue
			}
			seen[title] = true
			sb.WriteString(fmt.Sprintf("%d. %s\n", idx, title))
			idx++
		}
	}
	if len(res.VerifyChecklist) > 0 {
		sb.WriteString("\n上线后重点核验：\n")
		for i, v := range res.VerifyChecklist {
			if i >= 5 {
				break
			}
			sb.WriteString("- " + v + "\n")
		}
	}
	_ = chosen
	return strings.TrimSpace(sb.String())
}

// CreateReleaseDeployTask creates a local StarHelm task pre-loaded with the reconciled release plan
// so the user can dispatch an agent to verify pre-release conflicts or execute production deployment.
func (s *Scheduler) CreateReleaseDeployTask(ctx context.Context, req domain.CreateReleaseDeployTaskRequest) (*domain.Task, domain.ReleaseAnalysisResult, error) {
	useAI := true
	if req.UseAI != nil {
		useAI = *req.UseAI
	}
	plan, err := s.AnalyzeReleasePlan(ctx, req.TaskIDs, useAI)
	if err != nil {
		return nil, domain.ReleaseAnalysisResult{}, err
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "verify" {
		mode = "deploy"
	}
	dateTag := time.Now().Format("01-02")
	prefix := "生产发布"
	actionHint := "请按以下归并后的最终生产发布清单逐项核对远端主干（先 git fetch 核验最新提交）、配置项、SQL/脚本与服务依赖，确认无遗漏与冲突后推进生产发布并完成线上验证。"
	if mode == "verify" {
		prefix = "发版前核对"
		actionHint = "请对以下归并后的生产发布清单执行只读发版前核查（先 git fetch）：核验各仓库分支是否均已合入目标发布分支、是否存在代码/配置覆盖冲突、是否有未合入提交或遗漏的 SQL/配置项，输出清晰核查结论，暂不直接触发生产发布。"
	}
	title := fmt.Sprintf("%s：%s（%s）", prefix, plan.ScopeLabel, dateTag)
	if b := strings.TrimSpace(req.Batch); b != "" {
		title = fmt.Sprintf("%s：%s（%d 项）", prefix, b, len(plan.SelectedTaskIDs))
	}

	repoPath := strings.TrimSpace(req.RepoPath)
	if repoPath == "" {
		cfg, _ := s.store.LoadSettings(ctx)
		if ws := strings.TrimSpace(cfg.DefaultWorkspace); ws != "" && ws != "__noncode__" {
			repoPath = ws
		}
	}

	now := time.Now().UTC()
	desc := actionHint + "\n\n" + plan.TechMarkdown
	deployID := "loc_" + uuid.NewString()[:8]
	t := domain.Task{
		ID:          deployID,
		ExternalID:  deployID,
		Source:      domain.SourceLocal,
		SourceLabel: "发版任务",
		Title:       title,
		Description: desc,
		Priority:    4,
		RepoPath:    repoPath,
		IsCodeTask:  true,
		Tags:        []string{"生产发布", dateTag},
		Status:      domain.StatusInbox,
		Phase:       "待派发",
		Release: &domain.ReleaseRecord{
			DeployMode:    mode,
			SourceTaskIDs: plan.SelectedTaskIDs,
			Batch:         strings.TrimSpace(req.Batch),
			UpdatedAt:     now,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.SaveTask(ctx, t); err != nil {
		return nil, plan, err
	}
	s.emit("state:changed", nil)
	return &t, plan, nil
}
