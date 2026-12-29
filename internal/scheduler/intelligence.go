package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

const (
	intelLessonsKVKey           = "quality_lessons_v1"
	intelMaxCrossDiffSize       = 96 * 1024
	intelMaxCrossPerFileDiff    = 16 * 1024
	intelCrossReviewAITimeout   = 120 * time.Second
)

var (
	intelURLRe          = regexp.MustCompile(`(?i)https?://\S+`)
	intelFilePathRe     = regexp.MustCompile(`(?i)(?:[a-z]:\\|/(?:api|v\d|src|internal|pkg|cmd|app|web|ui)/|\b[\w\-/\\]+\.(?:go|ts|tsx|js|jsx|vue|java|py|sql|json|yaml|yml|md|css|html|sh|ps1)\b)`)
	intelAPIMethodRe    = regexp.MustCompile(`(?i)\b(?:GET|POST|PUT|DELETE|PATCH)\s+/\S+`)
	intelHashTagRe      = regexp.MustCompile(`(?:^|[\s,，;；(（])#([A-Za-z0-9_\-\p{Han}]{1,24})`)
	intelHexColorRe     = regexp.MustCompile(`^[0-9a-fA-F]{3}([0-9a-fA-F]{3})?$`)
	intelListItemRe     = regexp.MustCompile(`^\s*(?:(?:\d{1,2}|[①②③④⑤⑥⑦⑧⑨⑩])[.、)）]\s*|(?:\(\d{1,2}\)|（\d{1,2}）)\s*|[-*•▪]\s+|#{1,4}\s+)(.+)$`)
	intelHunkHeaderRe   = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
	intelAWSKeyRe       = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
	intelPrivateKeyRe   = regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH )?PRIVATE KEY-----`)
	intelSecretAssignRe = regexp.MustCompile(`(?i)\b(?:api[_-]?key|secret[_-]?key|app[_-]?secret|access[_-]?token|private[_-]?token|password|passwd|db[_-]?pass)\b\s*(?::=|:|=)\s*["']([^"'\r\n]{8,})["']`)
	intelTodoRe         = regexp.MustCompile(`\b(?:TODO|FIXME|HACK|XXX)\b`)
	intelDebugPrintRe   = regexp.MustCompile(`\b(?:fmt\.Println|fmt\.Printf|console\.log|console\.debug|System\.out\.println)\s*\(|\bdebugger\s*;`)
	intelErrCodeRe      = regexp.MustCompile(`(?i)\b(?:HTTP\s*[45]\d{2}|50[0234]|40[0134]|ERR_[A-Z0-9_]+|NullPointerException|panic:|line\s+\d+)\b`)
)

// FindSimilarTasks finds historically completed/archived/review tasks similar to taskID (#13).
func (s *Scheduler) FindSimilarTasks(ctx context.Context, taskID string, limit int) ([]domain.SimilarTaskMatch, error) {
	if limit <= 0 {
		limit = 3
	}
	target, err := s.store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return nil, err
	}
	if target == nil {
		return nil, errors.New("任务不存在")
	}
	allTasks, err := listTasksByStatusesFast(ctx, s.store, domain.StatusDone, domain.StatusArchived, domain.StatusReview)
	if err != nil {
		return nil, err
	}
	return intelFindSimilarFromList(*target, allTasks, limit), nil
}

func intelFindSimilarFromList(target domain.Task, allTasks []domain.Task, limit int) []domain.SimilarTaskMatch {
	if limit <= 0 {
		limit = 3
	}
	targetTokens := intelTokenize(target.Title + "\n" + target.Description)
	targetProj := strings.ToLower(strings.TrimSpace(target.SourceProject))
	targetRepo := intelNormalizePath(target.RepoPath)
	targetRepoLabel := intelNormalizeRepoLabel(target.RepoLabel)
	targetCat := strings.ToLower(strings.TrimSpace(target.SourceCategory))

	type intelScoredMatch struct {
		match domain.SimilarTaskMatch
		ts    time.Time
	}
	scored := make([]intelScoredMatch, 0, len(allTasks))

	for _, cand := range allTasks {
		if cand.ID == target.ID {
			continue
		}
		if cand.Status != domain.StatusDone && cand.Status != domain.StatusArchived && cand.Status != domain.StatusReview {
			continue
		}
		if strings.TrimSpace(cand.Title) == "" {
			continue
		}

		candTokens := intelTokenize(cand.Title + "\n" + cand.Description)
		cosSim := intelCosineSimilarity(targetTokens, candTokens)
		jacSim := intelJaccardSimilarity(targetTokens, candTokens)
		textSim := 0.7*cosSim + 0.3*jacSim

		score := textSim
		candProj := strings.ToLower(strings.TrimSpace(cand.SourceProject))
		if targetProj != "" && candProj != "" && targetProj == candProj {
			score += 0.25
		}

		candRepo := intelNormalizePath(cand.RepoPath)
		candRepoLabel := intelNormalizeRepoLabel(cand.RepoLabel)
		if (targetRepo != "" && candRepo != "" && targetRepo == candRepo) ||
			(targetRepoLabel != "" && candRepoLabel != "" && targetRepoLabel == candRepoLabel) {
			score += 0.25
		}

		candCat := strings.ToLower(strings.TrimSpace(cand.SourceCategory))
		if targetCat != "" && candCat != "" && targetCat == candCat {
			score += 0.10
		}

		if score > 1.0 {
			score = 1.0
		}
		score = math.Round(score*1000) / 1000
		if score < 0.15 {
			continue
		}

		summary := strings.TrimSpace(cand.Summary)
		if summary == "" {
			summary = strings.TrimSpace(cand.VerifyResult)
		}
		summary = intelTruncateRunes(summary, 220)

		files := make([]string, 0, 6)
		seenFiles := make(map[string]struct{}, 6)
		for _, fc := range cand.Files {
			fp := strings.TrimSpace(fc.Path)
			if fp == "" {
				continue
			}
			key := strings.ToLower(fp)
			if _, dup := seenFiles[key]; dup {
				continue
			}
			seenFiles[key] = struct{}{}
			files = append(files, fp)
			if len(files) >= 6 {
				break
			}
		}

		var ts time.Time
		completedAt := ""
		if cand.CompletedAt != nil && !cand.CompletedAt.IsZero() {
			ts = *cand.CompletedAt
			completedAt = cand.CompletedAt.Local().Format("2006-01-02 15:04")
		} else if !cand.UpdatedAt.IsZero() {
			ts = cand.UpdatedAt
			completedAt = cand.UpdatedAt.Local().Format("2006-01-02 15:04")
		}

		scored = append(scored, intelScoredMatch{
			match: domain.SimilarTaskMatch{
				TaskID:        cand.ID,
				Title:         cand.Title,
				SourceProject: cand.SourceProject,
				Repo:          intelTaskRepoDisplay(cand),
				Score:         score,
				Summary:       summary,
				Files:         files,
				CompletedAt:   completedAt,
			},
			ts: ts,
		})
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].match.Score != scored[j].match.Score {
			return scored[i].match.Score > scored[j].match.Score
		}
		if !scored[i].ts.Equal(scored[j].ts) {
			return scored[i].ts.After(scored[j].ts)
		}
		return scored[i].match.TaskID < scored[j].match.TaskID
	})

	if len(scored) > limit {
		scored = scored[:limit]
	}
	out := make([]domain.SimilarTaskMatch, 0, len(scored))
	for _, item := range scored {
		out = append(out, item.match)
	}
	return out
}

// DetectWorkspaceConflicts inspects active tasks for overlapping files, shared repo/branch without isolation, or concurrent repo edits (#3).
func (s *Scheduler) DetectWorkspaceConflicts(ctx context.Context, taskID, repoPath, branchName string) ([]domain.ConflictWarning, error) {
	allTasks, err := listTasksByStatusesFast(ctx, s.store,
		domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusQueued, domain.StatusReview)
	if err != nil {
		return nil, err
	}
	var target *domain.Task
	tid := strings.TrimSpace(taskID)
	if tid != "" {
		for i := range allTasks {
			if allTasks[i].ID == tid {
				tCopy := allTasks[i]
				target = &tCopy
				break
			}
		}
		if target == nil {
			target, _ = s.store.GetTask(ctx, tid)
		}
	}
	return intelDetectConflictsFromList(target, tid, repoPath, branchName, allTasks), nil
}

func intelDetectConflictsFromList(target *domain.Task, taskID, repoPath, branchName string, allTasks []domain.Task) []domain.ConflictWarning {
	effRepo := strings.TrimSpace(repoPath)
	effBranch := strings.TrimSpace(branchName)
	effWorkspace := ""
	targetFileMap := make(map[string]string) // normalized -> original display

	if target != nil {
		if effRepo == "" {
			effRepo = strings.TrimSpace(target.RepoPath)
		}
		if effBranch == "" {
			effBranch = strings.TrimSpace(target.BranchName)
		}
		effWorkspace = strings.TrimSpace(target.WorkspacePath)
		for _, fc := range target.Files {
			nf := intelNormalizeFileKey(fc.Path)
			if nf != "" {
				targetFileMap[nf] = strings.TrimSpace(fc.Path)
			}
		}
	}

	normRepo := intelNormalizePath(effRepo)
	normWorkspace := intelNormalizePath(effWorkspace)
	effRepoLabel := ""
	if target != nil {
		effRepoLabel = strings.TrimSpace(target.RepoLabel)
	}
	if effRepoLabel == "" && effRepo != "" {
		effRepoLabel = strings.TrimSpace(filepath.Base(filepath.Clean(effRepo)))
	}

	warnings := make([]domain.ConflictWarning, 0)
	for _, other := range allTasks {
		if taskID != "" && other.ID == taskID {
			continue
		}
		if !intelIsConflictActiveStatus(other.Status) {
			continue
		}

		otherNormRepo := intelNormalizePath(other.RepoPath)
		otherBranch := strings.TrimSpace(other.BranchName)
		sameRepo := normRepo != "" && otherNormRepo != "" && normRepo == otherNormRepo
		if !sameRepo && (otherNormRepo == "" || normRepo == "") {
			otherRepoLabel := strings.TrimSpace(other.RepoLabel)
			if otherRepoLabel == "" && strings.TrimSpace(other.RepoPath) != "" {
				otherRepoLabel = strings.TrimSpace(filepath.Base(filepath.Clean(other.RepoPath)))
			}
			if effRepoLabel != "" && otherRepoLabel != "" && strings.EqualFold(effRepoLabel, otherRepoLabel) {
				sameRepo = true
			} else if effBranch != "" && otherBranch != "" && strings.EqualFold(effBranch, otherBranch) {
				sameRepo = true
			} else if len(targetFileMap) > 0 && len(other.Files) > 0 {
				for _, fc := range other.Files {
					if nf := intelNormalizeFileKey(fc.Path); nf != "" {
						if _, ok := targetFileMap[nf]; ok {
							sameRepo = true
							break
						}
					}
				}
			}
		}
		if !sameRepo {
			continue
		}

		// Collect overlapping changed files in the same repo
		overlap := make([]string, 0)
		if len(targetFileMap) > 0 && len(other.Files) > 0 {
			seen := make(map[string]struct{})
			for _, fc := range other.Files {
				nf := intelNormalizeFileKey(fc.Path)
				if nf == "" {
					continue
				}
				if orig, ok := targetFileMap[nf]; ok {
					if _, dup := seen[nf]; !dup {
						seen[nf] = struct{}{}
						overlap = append(overlap, orig)
					}
				}
			}
			sort.Strings(overlap)
		}

		otherNormWS := intelNormalizePath(other.WorkspacePath)
		sameBranchNoIsolation := effBranch != "" && otherBranch != "" &&
			strings.EqualFold(effBranch, otherBranch) &&
			(normWorkspace == "" || otherNormWS == "" || normWorkspace == otherNormWS)
		displayRepo := effRepo
		if displayRepo == "" {
			displayRepo = effRepoLabel
		}
		if displayRepo == "" {
			displayRepo = strings.TrimSpace(other.RepoLabel)
		}

		if len(overlap) > 0 {
			preview := overlap
			if len(preview) > 3 {
				preview = preview[:3]
			}
			msg := fmt.Sprintf("与任务「%s」(%s) 在同一仓库存在 %d 个重叠改动文件（%s），并行修改极易产生合并冲突。",
				other.Title, intelStatusLabel(other.Status), len(overlap), strings.Join(preview, "、"))
			warnings = append(warnings, domain.ConflictWarning{
				Severity:        "high",
				OtherTaskID:     other.ID,
				OtherTaskTitle:  other.Title,
				OtherTaskStatus: string(other.Status),
				RepoPath:        displayRepo,
				BranchName:      otherBranch,
				OverlapFiles:    overlap,
				Message:         msg,
				SuggestedAction: "depend",
			})
			continue
		}

		if sameBranchNoIsolation {
			msg := fmt.Sprintf("与任务「%s」(%s) 共用同一仓库和分支 %s 且未隔离独立工作区，直接派发可能互相覆盖改动。",
				other.Title, intelStatusLabel(other.Status), effBranch)
			warnings = append(warnings, domain.ConflictWarning{
				Severity:        "high",
				OtherTaskID:     other.ID,
				OtherTaskTitle:  other.Title,
				OtherTaskStatus: string(other.Status),
				RepoPath:        displayRepo,
				BranchName:      otherBranch,
				Message:         msg,
				SuggestedAction: "worktree",
			})
			continue
		}

		if other.Status == domain.StatusRunning || other.Status == domain.StatusQueued || other.Status == domain.StatusNeedsMe {
			msg := fmt.Sprintf("同仓库已有活跃任务「%s」(%s)，建议启用独立 worktree 隔离分支或配置串行依赖。",
				other.Title, intelStatusLabel(other.Status))
			warnings = append(warnings, domain.ConflictWarning{
				Severity:        "medium",
				OtherTaskID:     other.ID,
				OtherTaskTitle:  other.Title,
				OtherTaskStatus: string(other.Status),
				RepoPath:        displayRepo,
				BranchName:      otherBranch,
				Message:         msg,
				SuggestedAction: "worktree",
			})
		}
	}

	sort.SliceStable(warnings, func(i, j int) bool {
		si := intelSeverityRank(warnings[i].Severity)
		sj := intelSeverityRank(warnings[j].Severity)
		if si != sj {
			return si > sj
		}
		return warnings[i].OtherTaskID < warnings[j].OtherTaskID
	})
	return warnings
}

// AnalyzeTaskPreflight runs pre-dispatch requirement clarity scoring, follow-up draft generation,
// repo/branch suggestion, quality lessons matching, similar history lookup, and conflict radar (#1).
func (s *Scheduler) AnalyzeTaskPreflight(ctx context.Context, taskID, repoPath string) (domain.PreflightReport, error) {
	task, err := s.store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return domain.PreflightReport{}, err
	}
	if task == nil {
		return domain.PreflightReport{}, errors.New("任务不存在")
	}

	cfg, _ := s.store.LoadSettings(ctx)
	allTasks, _ := s.store.ListTasksLight(ctx)

	score, level, issues := intelEvaluateClarity(*task)
	followUp := ""
	if score < 70 {
		followUp = intelBuildFollowUpDraft(*task, issues)
	}

	effRepo := strings.TrimSpace(repoPath)
	suggestedRepo, suggestedBranch := intelSuggestRepoAndBranch(*task, cfg, allTasks)
	if effRepo == "" {
		effRepo = suggestedRepo
	}
	effBranch := strings.TrimSpace(task.BranchName)
	if effBranch == "" {
		effBranch = suggestedBranch
	}

	lessons := s.intelMatchLessons(ctx, *task, effRepo, 4)
	similar := intelFindSimilarFromList(*task, allTasks, 3)
	conflicts := intelDetectConflictsFromList(task, task.ID, effRepo, effBranch, allTasks)

	return domain.PreflightReport{
		TaskID:          task.ID,
		ClarityScore:    score,
		ClarityLevel:    level,
		Issues:          issues,
		SuggestedRepo:   suggestedRepo,
		SuggestedBranch: suggestedBranch,
		FollowUpDraft:   followUp,
		Lessons:         lessons,
		SimilarTasks:    similar,
		Conflicts:       conflicts,
		Engine:          "本地预检引擎",
	}, nil
}

// SplitTaskProposal breaks a coarse task or product requirement into bounded subtasks using Helper AI with deterministic offline fallback.
func (s *Scheduler) SplitTaskProposal(ctx context.Context, taskID string, useAI bool) (domain.SubtaskSplitProposal, error) {
	return s.SplitTaskProposalWithOptions(ctx, taskID, domain.SplitProposalOptions{UseAI: useAI})
}

// SplitTaskProposalWithMode supports both cross-role product requirement decomposition ("requirement")
// and local engineering step breakdown ("steps"). When mode is empty, it auto-selects based on task provenance.
func (s *Scheduler) SplitTaskProposalWithMode(ctx context.Context, taskID string, useAI bool, mode string) (domain.SubtaskSplitProposal, error) {
	return s.SplitTaskProposalWithOptions(ctx, taskID, domain.SplitProposalOptions{UseAI: useAI, Mode: mode})
}

// SaveSplitProjectRules persists per-project (or global) team architecture & split boundary rules.
func (s *Scheduler) SaveSplitProjectRules(ctx context.Context, projectKey, rules string) (string, error) {
	key := strings.TrimSpace(projectKey)
	clean := strings.TrimSpace(rules)
	_, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		if key == "" || key == "__global__" {
			cur.SplitGlobalRules = clean
			return nil
		}
		if cur.SplitProjectRules == nil {
			cur.SplitProjectRules = map[string]string{}
		}
		if clean == "" {
			delete(cur.SplitProjectRules, key)
		} else {
			cur.SplitProjectRules[key] = clean
		}
		return nil
	})
	return clean, err
}

func intelResolveProjectSplitRules(task domain.Task, cfg domain.AppSettings, yxCtx sources.YunxiaoSplitContext, repoPath, inlineOverride string) (ruleKey, projectRules, combinedForPrompt string) {
	ruleKey = "__global__"
	for _, cand := range []string{yxCtx.ProjectID, task.SourceProjectID, yxCtx.ProjectName, task.SourceProject} {
		if tr := strings.TrimSpace(cand); tr != "" {
			ruleKey = tr
			break
		}
	}
	if strings.TrimSpace(inlineOverride) != "" {
		projectRules = strings.TrimSpace(inlineOverride)
	} else if ruleKey == "__global__" {
		projectRules = strings.TrimSpace(cfg.SplitGlobalRules)
	} else if cfg.SplitProjectRules != nil {
		if v := strings.TrimSpace(cfg.SplitProjectRules[ruleKey]); v != "" {
			projectRules = v
		} else if pName := intelFallbackStr(strings.TrimSpace(yxCtx.ProjectName), strings.TrimSpace(task.SourceProject)); pName != "" {
			projectRules = strings.TrimSpace(cfg.SplitProjectRules[pName])
		}
	}

	var sections []string
	if projectRules != "" {
		sections = append(sections, projectRules)
	}
	if g := strings.TrimSpace(cfg.SplitGlobalRules); g != "" && ruleKey != "__global__" && g != projectRules {
		sections = append(sections, g)
	}
	if rp := strings.TrimSpace(repoPath); rp != "" {
		for _, rel := range []string{"SPLIT_RULES.md", filepath.Join(".starhelm", "split-rules.md")} {
			fp := filepath.Join(rp, rel)
			if data, err := os.ReadFile(fp); err == nil && len(data) > 0 && utf8.Valid(data) {
				if txt := strings.TrimSpace(intelTruncateRunes(string(data), 1600)); txt != "" {
					sections = append(sections, fmt.Sprintf("（来自仓库 %s）\n%s", rel, txt))
					break
				}
			}
		}
	}
	return ruleKey, projectRules, strings.Join(sections, "\n\n")
}

// PrepareTaskSplit loads Yunxiao project/member/type context, syncs latest comments & remote attachments,
// resolves project split rules & default repo path WITHOUT running AI, so the split modal opens immediately.
func (s *Scheduler) PrepareTaskSplit(ctx context.Context, taskID, mode string) (domain.SubtaskSplitProposal, error) {
	return s.PrepareTaskSplitWithProject(ctx, taskID, mode, "")
}

func (s *Scheduler) PrepareTaskSplitWithProject(ctx context.Context, taskID, mode, yunxiaoProjectID string) (domain.SubtaskSplitProposal, error) {
	task, err := s.store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return domain.SubtaskSplitProposal{}, err
	}
	if task == nil {
		return domain.SubtaskSplitProposal{}, errors.New("任务不存在")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "requirement" && mode != "steps" {
		if intelIsProductRequirement(*task) {
			mode = "requirement"
		} else {
			mode = "steps"
		}
	}

	yxTask := *task
	if pid := strings.TrimSpace(yunxiaoProjectID); pid != "" {
		if pid != strings.TrimSpace(task.SourceProjectID) {
			yxTask.SourceProject = ""
			yxTask.SourceWorkItemTypeID = ""
		}
		yxTask.SourceProjectID = pid
	}

	var (
		yxCtx sources.YunxiaoSplitContext
		wg    sync.WaitGroup
	)
	if s.syncer != nil && cfg.EffectiveFeatures().YunxiaoSource {
		wg.Add(1)
		go func() {
			defer wg.Done()
			yxCtx = s.syncer.FetchSplitContext(ctx, cfg, yxTask)
		}()
	}
	// Concurrently pull latest remote comments & attachments (e.g. Yunxiao PRD/screenshots) so AI never splits blind.
	if s.syncer != nil && task.ExternalID != "" && task.Source != domain.SourceLocal {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			_, _ = s.FetchTaskMeta(mCtx, task.ID, false)
		}()
	}
	wg.Wait()

	// Reload task after FetchTaskMeta so fresh comments and SourceMedia are included.
	if fresh, fErr := s.store.GetTask(ctx, task.ID); fErr == nil && fresh != nil {
		task = fresh
	}

	// Hydrate up to 4 uncached remote media attachments (images/docs) concurrently with a tight 6s budget.
	if s.syncer != nil && len(task.SourceMedia) > 0 && s.workspace != nil {
		var toHydrate []domain.SourceMedia
		for _, m := range task.SourceMedia {
			if strings.TrimSpace(m.LocalPath) != "" {
				if fi, stErr := os.Stat(m.LocalPath); stErr == nil && !fi.IsDir() && fi.Size() > 0 {
					continue
				}
			}
			if m.ID != "" && (m.SizeBytes <= 0 || m.SizeBytes <= 12*1024*1024) {
				toHydrate = append(toHydrate, m)
				if len(toHydrate) >= 4 {
					break
				}
			}
		}
		if len(toHydrate) > 0 {
			dlCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			var dlWG sync.WaitGroup
			for _, m := range toHydrate {
				dlWG.Add(1)
				go func(mid string) {
					defer dlWG.Done()
					_, _ = s.EnsureSourceMediaLocal(dlCtx, task.ID, mid)
				}(m.ID)
			}
			dlWG.Wait()
			cancel()
			if fresh2, fErr := s.store.GetTask(ctx, task.ID); fErr == nil && fresh2 != nil {
				task = fresh2
			}
		}
	}

	// Single ListTasksLight scan reused for both local member merging and historical few-shot examples.
	var allTasks []domain.Task
	if s.store != nil {
		allTasks, _ = s.store.ListTasksLight(ctx)
	}
	if s.syncer != nil && cfg.EffectiveFeatures().YunxiaoSource {
		mergeParent := yxTask
		if strings.TrimSpace(yxCtx.ProjectID) != "" {
			mergeParent.SourceProjectID = strings.TrimSpace(yxCtx.ProjectID)
		}
		yxCtx.Members = intelMergeLocalSplitMembers(allTasks, cfg, mergeParent, yxCtx.Members)
	}

	repoPath := intelResolveSplitRepoPath(*task, cfg, "")
	ruleKey, projRules, _ := intelResolveProjectSplitRules(*task, cfg, yxCtx, repoPath, "")
	autoFiles := intelBuildSplitAutoRefFiles(*task)
	histExamples := intelFindHistoricalSplitExamplesFrom(allTasks, *task, cfg, 3)
	var jobSummaries []domain.SplitJobSummary
	if s.splitQueue != nil {
		jobSummaries = s.ListSplitJobSummaries()
	}
	relatedTasks := intelFindRelatedSplitTasks(*task, allTasks, jobSummaries)

	prop := domain.SubtaskSplitProposal{
		TaskID:             task.ID,
		Mode:               mode,
		RepoPath:           repoPath,
		SyncedCommentCount: len(task.Comments),
		AutoRefFiles:       autoFiles,
		ProjectRuleKey:     ruleKey,
		ProjectSplitRules:  projRules,
		HistoryMatchCount:  len(histExamples),
		RelatedSplitTasks:  relatedTasks,
	}
	intelEnrichSplitProposal(&prop, *task, cfg, yxCtx)
	return prop, nil
}

func intelBuildSplitAutoRefFiles(task domain.Task) []domain.SplitRefFile {
	var out []domain.SplitRefFile
	seen := map[string]bool{}
	add := func(id, name, path, src string, isImg bool) {
		p := strings.TrimSpace(path)
		if p == "" {
			return
		}
		key := strings.ToLower(filepath.Clean(p))
		if seen[key] {
			return
		}
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() <= 0 {
			return
		}
		seen[key] = true
		if strings.TrimSpace(name) == "" {
			name = filepath.Base(p)
		}
		ext := strings.ToLower(filepath.Ext(name))
		if !isImg {
			isImg = ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".gif" || ext == ".bmp"
		}
		out = append(out, domain.SplitRefFile{
			ID:         id,
			Name:       name,
			StoredPath: p,
			IsImage:    isImg,
			Source:     src,
		})
	}
	for _, att := range task.Attachments {
		add(att.ID, att.Name, att.StoredPath, "attachment", strings.HasPrefix(strings.ToLower(att.MimeType), "image/"))
	}
	for _, m := range task.SourceMedia {
		add(m.ID, m.Name, m.LocalPath, intelFallbackStr(m.Source, "remote"), m.Kind == "image" || strings.HasPrefix(strings.ToLower(m.MimeType), "image/"))
	}
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

// intelFindHistoricalSplitExamplesFrom retrieves up to limit most-similar past user-confirmed splits (or "不拆" decisions)
// from a pre-loaded task list to serve as few-shot calibration examples without redundant SQLite scans.
func intelFindHistoricalSplitExamplesFrom(allTasks []domain.Task, current domain.Task, cfg domain.AppSettings, limit int) []string {
	if len(allTasks) == 0 || limit <= 0 {
		return nil
	}
	curProjID := strings.TrimSpace(current.SourceProjectID)
	curProjName := strings.TrimSpace(current.SourceProject)
	curTokens := intelSplitKeywordSet(current.Title + "\n" + current.Description)

	type scoredHist struct {
		task  domain.Task
		score float64
	}
	var cands []scoredHist
	for _, tk := range allTasks {
		if tk.ID == current.ID {
			continue
		}
		if len(tk.SplitChildren) == 0 && !tk.SplitReviewed {
			continue
		}
		if curProjID != "" && strings.TrimSpace(tk.SourceProjectID) != "" && strings.TrimSpace(tk.SourceProjectID) != curProjID {
			continue
		} else if curProjID == "" && curProjName != "" && strings.TrimSpace(tk.SourceProject) != "" && !strings.EqualFold(strings.TrimSpace(tk.SourceProject), curProjName) {
			continue
		}
		tkTokens := intelSplitKeywordSet(tk.Title + "\n" + tk.Description)
		overlap := 0
		for k := range curTokens {
			if tkTokens[k] {
				overlap++
			}
		}
		score := 0.0
		if len(curTokens) > 0 && overlap > 0 {
			score = float64(overlap) / float64(min(len(curTokens), len(tkTokens)))
		}
		cands = append(cands, scoredHist{task: tk, score: score})
	}
	if len(cands) == 0 {
		return nil
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].task.UpdatedAt.After(cands[j].task.UpdatedAt)
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		tk := c.task
		title := intelTruncateRunes(strings.TrimSpace(tk.Title), 44)
		if len(tk.SplitChildren) == 0 && tk.SplitReviewed {
			note := strings.TrimSpace(tk.SplitReviewNote)
			if note == "" {
				note = "仅本人单人开发，直接用原需求单"
			}
			out = append(out, fmt.Sprintf("- 需求「%s」→ 最终决策：不拆（%s）", title, intelTruncateRunes(note, 50)))
			continue
		}
		var parts []string
		for _, ch := range tk.SplitChildren {
			lbl := intelFallbackStr(ch.RoleLabel, intelSplitRoleLabelWithCfg(ch.Role, cfg))
			owner := ""
			if strings.TrimSpace(ch.AssigneeName) != "" {
				owner = "/" + strings.TrimSpace(ch.AssigneeName)
			}
			parts = append(parts, fmt.Sprintf("[%s%s] %s", lbl, owner, intelTruncateRunes(strings.TrimSpace(ch.Title), 28)))
		}
		out = append(out, fmt.Sprintf("- 需求「%s」→ 最终拆为：%s", title, strings.Join(parts, " + ")))
	}
	return out
}

func intelSplitKeywordSet(text string) map[string]bool {
	out := map[string]bool{}
	var hanRun []rune
	flushHan := func() {
		if len(hanRun) >= 2 {
			for i := 0; i < len(hanRun)-1; i++ {
				out[string(hanRun[i:i+2])] = true
			}
		}
		hanRun = hanRun[:0]
	}
	var asciiRun []rune
	flushASCII := func() {
		if len(asciiRun) >= 2 {
			out[strings.ToLower(string(asciiRun))] = true
		}
		asciiRun = asciiRun[:0]
	}
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			flushASCII()
			hanRun = append(hanRun, r)
		} else if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			flushHan()
			asciiRun = append(asciiRun, r)
		} else {
			flushHan()
			flushASCII()
		}
	}
	flushHan()
	flushASCII()
	return out
}

// intelMergeLocalSplitMembers enriches Yunxiao project members with saved role defaults and any colleagues
// observed on local Yunxiao tasks in the same project so no active teammate is ever missing from the dropdown.
func intelMergeLocalSplitMembers(allTasks []domain.Task, cfg domain.AppSettings, parent domain.Task, remote []domain.TaskMemberOption) []domain.TaskMemberOption {
	var extra []domain.TaskMemberOption
	for _, mp := range cfg.EffectiveSplitMemberProfiles() {
		id := strings.TrimSpace(mp.ID)
		name := strings.TrimSpace(mp.Name)
		// Never synthesize a Chinese display name as a fake Yunxiao accountId (causes 400 Invalid.UserAccountId).
		if name == "" || !sources.IsLikelyYunxiaoAccountID(id) {
			continue
		}
		roleLbl := "团队成员"
		if len(mp.Roles) > 0 {
			roleLbl = intelSplitRoleLabelWithCfg(mp.Roles[0], cfg)
		}
		extra = append(extra, domain.TaskMemberOption{
			ID:   id,
			Name: name,
			Role: roleLbl,
		})
	}
	for rKey, a := range cfg.SplitRoleAssignees {
		id := strings.TrimSpace(a.ID)
		if strings.TrimSpace(a.Name) == "" || !sources.IsLikelyYunxiaoAccountID(id) {
			continue
		}
		extra = append(extra, domain.TaskMemberOption{
			ID:   id,
			Name: strings.TrimSpace(a.Name),
			Role: intelSplitRoleLabelWithCfg(rKey, cfg),
		})
	}
	targetProj := strings.TrimSpace(parent.SourceProjectID)
	if targetProj != "" {
		for _, tk := range allTasks {
			if tk.Source != domain.SourceYunxiao {
				continue
			}
			if strings.TrimSpace(tk.SourceProjectID) != targetProj {
				continue
			}
			if name := strings.TrimSpace(tk.SourceAssignee); name != "" && sources.IsLikelyYunxiaoAccountID(tk.SourceAssigneeID) {
				extra = append(extra, domain.TaskMemberOption{
					ID:   strings.TrimSpace(tk.SourceAssigneeID),
					Name: name,
					Role: "本项目成员",
				})
			}
			for _, ch := range tk.SplitChildren {
				if name := strings.TrimSpace(ch.AssigneeName); name != "" && sources.IsLikelyYunxiaoAccountID(ch.AssigneeID) {
					extra = append(extra, domain.TaskMemberOption{
						ID:   strings.TrimSpace(ch.AssigneeID),
						Name: name,
						Role: "本项目成员",
					})
				}
			}
		}
	}
	merged := sources.MergeMemberOptions(remote, extra)
	// Keep project/team members ahead of org-only fallback members while preserving relative order.
	proj := make([]domain.TaskMemberOption, 0, len(merged))
	orgOnly := make([]domain.TaskMemberOption, 0)
	for _, m := range merged {
		if m.Role == "组织成员" {
			orgOnly = append(orgOnly, m)
		} else {
			proj = append(proj, m)
		}
	}
	return append(proj, orgOnly...)
}

func intelResolveSplitRepoPath(task domain.Task, cfg domain.AppSettings, requested string) string {
	candidates := []string{strings.TrimSpace(requested), strings.TrimSpace(task.WorkspacePath), strings.TrimSpace(task.RepoPath)}
	for _, r := range cfg.Repos {
		if r.Default {
			candidates = append(candidates, strings.TrimSpace(r.Path))
		}
	}
	for _, r := range cfg.Repos {
		candidates = append(candidates, strings.TrimSpace(r.Path))
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return p
		}
	}
	return ""
}

type intelSplitRepoTarget struct {
	Name        string
	Path        string
	Description string
	IsGit       bool
}

func intelRepoPathIsAncestor(parentPath, childPath string) bool {
	p := strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(parentPath))))
	c := strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(childPath))))
	if p == "" || c == "" || p == c {
		return false
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return strings.HasPrefix(c, p)
}

func intelExtractAlnumTokens(s string) []string {
	low := strings.ToLower(s)
	seen := map[string]bool{}
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() >= 3 {
			tok := cur.String()
			if !seen[tok] {
				seen[tok] = true
				out = append(out, tok)
			}
		}
		cur.Reset()
	}
	for _, r := range low {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func intelExtractCJKBigrams(s string) map[string]bool {
	out := map[string]bool{}
	var run []rune
	flush := func() {
		if len(run) >= 2 {
			for i := 0; i < len(run)-1; i++ {
				out[string(run[i:i+2])] = true
			}
		}
		run = run[:0]
	}
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			run = append(run, r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

// intelResolveSplitCodeRepos resolves and validates repositories for read-only code inspection.
// When InspectCode is enabled with UseAI, caller MUST explicitly select either CodeInspectMode="auto"
// or at least one valid repository in RepoPaths (or legacy RepoPath).
func intelResolveSplitCodeRepos(task domain.Task, cfg domain.AppSettings, opts domain.SplitProposalOptions) (effectiveMode string, targets []intelSplitRepoTarget, err error) {
	if !opts.InspectCode {
		return "", nil, nil
	}
	mode := strings.ToLower(strings.TrimSpace(opts.CodeInspectMode))
	repoMetaByPath := map[string]domain.RepoEntry{}
	for _, r := range cfg.Repos {
		if p := strings.TrimSpace(r.Path); p != "" {
			repoMetaByPath[strings.ToLower(filepath.Clean(p))] = r
		}
	}
	makeTarget := func(p string) (intelSplitRepoTarget, bool) {
		p = strings.TrimSpace(p)
		if p == "" {
			return intelSplitRepoTarget{}, false
		}
		fi, stErr := os.Stat(p)
		if stErr != nil || !fi.IsDir() {
			return intelSplitRepoTarget{}, false
		}
		meta := repoMetaByPath[strings.ToLower(filepath.Clean(p))]
		name := strings.TrimSpace(meta.Name)
		if name == "" {
			name = filepath.Base(p)
		}
		return intelSplitRepoTarget{
			Name:        name,
			Path:        p,
			Description: strings.TrimSpace(meta.Description),
			IsGit:       meta.IsGit,
		}, true
	}

	if mode == "auto" {
		// Gather all non-excluded configured repos (+ task's own repo), skipping giant non-Git parent
		// container directories when their child repos are already registered, and rank by bidirectional
		// name + description relevance so active/documented repos always beat legacy traps.
		seen := map[string]bool{}
		var pool []intelSplitRepoTarget
		excludedParents := map[string]bool{}
		for _, r := range cfg.Repos {
			if !r.IsGit {
				for _, other := range cfg.Repos {
					if intelRepoPathIsAncestor(r.Path, other.Path) {
						excludedParents[strings.ToLower(filepath.Clean(r.Path))] = true
						break
					}
				}
			}
		}
		addPool := func(p string, respectExclude bool) {
			t, ok := makeTarget(p)
			if !ok {
				return
			}
			k := strings.ToLower(filepath.Clean(t.Path))
			if seen[k] {
				return
			}
			if respectExclude {
				if meta, hasMeta := repoMetaByPath[k]; hasMeta && meta.ExcludeFromSplit {
					return
				}
				if excludedParents[k] {
					return
				}
				// Skip non-Git parent workspace folders (e.g. D:/赢他科技) in auto mode when child repos under it are registered,
				// even when the parent comes from task.WorkspacePath / DefaultWorkspace instead of cfg.Repos.
				if _, gitErr := os.Stat(filepath.Join(t.Path, ".git")); gitErr != nil {
					for _, other := range cfg.Repos {
						if intelRepoPathIsAncestor(t.Path, other.Path) {
							return
						}
					}
				}
			}
			seen[k] = true
			pool = append(pool, t)
		}
		addPool(task.WorkspacePath, true)
		addPool(task.RepoPath, true)
		for _, r := range cfg.Repos {
			addPool(r.Path, true)
		}
		if len(pool) == 0 {
			if opts.UseAI {
				return "", nil, errors.New("开启「读代码查证」但尚未配置任何参与拆单的本地代码仓库，请在设置中检查仓库配置或取消排除")
			}
			return "", nil, nil
		}
		queryRaw := task.Title + "\n" + task.Description + "\n" + opts.ExtraPrompt + "\n" + task.SourceProject + "\n" + task.SourceChannel
		queryLow := strings.ToLower(queryRaw)
		queryAlnum := intelExtractAlnumTokens(queryRaw)
		queryBigrams := intelExtractCJKBigrams(queryRaw)
		taskRepoKey := strings.ToLower(filepath.Clean(intelFallbackStr(strings.TrimSpace(task.WorkspacePath), strings.TrimSpace(task.RepoPath))))
		type scoredRepo struct {
			target intelSplitRepoTarget
			score  int
		}
		scored := make([]scoredRepo, 0, len(pool))
		for _, r := range pool {
			sc := 0
			rk := strings.ToLower(filepath.Clean(r.Path))
			if taskRepoKey != "" && rk == taskRepoKey {
				sc += 50
			}
			nameLow := strings.ToLower(strings.TrimSpace(r.Name))
			baseLow := strings.ToLower(filepath.Base(r.Path))
			if len(nameLow) >= 2 && strings.Contains(queryLow, nameLow) {
				sc += 30
			}
			if len(baseLow) >= 2 && strings.Contains(queryLow, baseLow) {
				sc += 25
			}
			for _, tok := range strings.FieldsFunc(nameLow+" "+baseLow, func(c rune) bool {
				return c == '-' || c == '_' || c == '/' || c == '\\' || c == ' ' || c == '.'
			}) {
				if len(tok) >= 3 && strings.Contains(queryLow, tok) {
					sc += 10
				}
			}
			// Reverse containment: if query mentions "oona" or "decor", repos like "bffoona" or "oona-admin"
			// MUST match too instead of losing to a bare legacy "oona" repo!
			for _, qtok := range queryAlnum {
				if len(qtok) >= 4 && (strings.Contains(nameLow, qtok) || strings.Contains(baseLow, qtok)) {
					sc += 22
				}
			}
			// Description semantic matching (alphanumeric tokens + CJK bigrams)
			if r.Description != "" {
				sc += 6
				descLow := strings.ToLower(r.Description)
				if strings.Contains(descLow, "归档") || strings.Contains(descLow, "废弃") || strings.Contains(descLow, "老旧") || strings.Contains(descLow, "已下线") || strings.Contains(descLow, "deprecated") || strings.Contains(descLow, "legacy") {
					sc -= 35
				}
				for _, qtok := range queryAlnum {
					if len(qtok) >= 3 && strings.Contains(descLow, qtok) {
						sc += 14
					}
				}
				descBigrams := intelExtractCJKBigrams(r.Description)
				bgHits := 0
				for bg := range descBigrams {
					if queryBigrams[bg] {
						bgHits++
						if bgHits >= 6 {
							break
						}
					}
				}
				sc += bgHits * 8
			}
			scored = append(scored, scoredRepo{target: r, score: sc})
		}
		sort.SliceStable(scored, func(i, j int) bool {
			return scored[i].score > scored[j].score
		})
		maxAuto := 10
		if len(scored) < maxAuto {
			maxAuto = len(scored)
		}
		for i := 0; i < maxAuto; i++ {
			targets = append(targets, scored[i].target)
		}
		return "auto", targets, nil
	}

	// Explicit multi-repo mode (or backwards-compatible single RepoPath)
	rawPaths := make([]string, 0, len(opts.RepoPaths)+1)
	rawPaths = append(rawPaths, opts.RepoPaths...)
	if len(rawPaths) == 0 && strings.TrimSpace(opts.RepoPath) != "" {
		rawPaths = append(rawPaths, opts.RepoPath)
	}
	seen := map[string]bool{}
	for _, p := range rawPaths {
		t, ok := makeTarget(p)
		if !ok {
			continue
		}
		k := strings.ToLower(filepath.Clean(t.Path))
		if seen[k] {
			continue
		}
		seen[k] = true
		targets = append(targets, t)
	}
	if len(targets) == 0 {
		// Gracefully skip code inspection for non-code local tasks when no explicit repos were chosen
		if task.Source == domain.SourceLocal && !task.IsCodeTask && strings.TrimSpace(opts.CodeInspectMode) == "" && len(opts.RepoPaths) == 0 && strings.TrimSpace(opts.RepoPath) == "" {
			return "", nil, nil
		}
		if opts.UseAI {
			return "", nil, errors.New("开启「读代码查证」时，请选择「AI 自动识别」或至少勾选 1 个本地代码仓库")
		}
		return "", nil, nil
	}
	return "repos", targets, nil
}

// SplitTaskProposalWithOptions runs grounded, deterministic AI (or rule-based) task splitting with optional
// user prompt guidance, locked target roles, attached reference files/screenshots, and read-only codebase inspection.
func (s *Scheduler) SplitTaskProposalWithOptions(ctx context.Context, taskID string, opts domain.SplitProposalOptions) (domain.SubtaskSplitProposal, error) {
	return s.splitTaskProposalWithStage(ctx, taskID, opts, nil)
}

// hydrateSplitTaskContext pulls latest remote comments and downloads up to 4 uncached remote media files
// within a tight budget so both direct StartSplitJob/BatchStartSplitJobs and PrepareTaskSplit never split blind.
func (s *Scheduler) hydrateSplitTaskContext(ctx context.Context, task *domain.Task) *domain.Task {
	if s == nil || task == nil || s.syncer == nil {
		return task
	}
	if task.ExternalID != "" && task.Source != domain.SourceLocal {
		mCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		_, _ = s.FetchTaskMeta(mCtx, task.ID, false)
		cancel()
		if fresh, fErr := s.store.GetTask(ctx, task.ID); fErr == nil && fresh != nil {
			task = fresh
		}
	}
	if len(task.SourceMedia) > 0 && s.workspace != nil {
		var toHydrate []domain.SourceMedia
		for _, m := range task.SourceMedia {
			if strings.TrimSpace(m.LocalPath) != "" {
				if fi, stErr := os.Stat(m.LocalPath); stErr == nil && !fi.IsDir() && fi.Size() > 0 {
					continue
				}
			}
			if m.ID != "" && (m.SizeBytes <= 0 || m.SizeBytes <= 12*1024*1024) {
				toHydrate = append(toHydrate, m)
				if len(toHydrate) >= 4 {
					break
				}
			}
		}
		if len(toHydrate) > 0 {
			dlCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			var dlWG sync.WaitGroup
			for _, m := range toHydrate {
				dlWG.Add(1)
				go func(mid string) {
					defer dlWG.Done()
					_, _ = s.EnsureSourceMediaLocal(dlCtx, task.ID, mid)
				}(m.ID)
			}
			dlWG.Wait()
			cancel()
			if fresh2, fErr := s.store.GetTask(ctx, task.ID); fErr == nil && fresh2 != nil {
				task = fresh2
			}
		}
	}
	return task
}

func (s *Scheduler) splitTaskProposalWithStage(ctx context.Context, taskID string, opts domain.SplitProposalOptions, onStage func(status domain.SplitJobStatus, stage string)) (domain.SubtaskSplitProposal, error) {
	report := func(st domain.SplitJobStatus, stage string) {
		if onStage != nil {
			onStage(st, stage)
		}
	}
	task, err := s.store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return domain.SubtaskSplitProposal{}, err
	}
	if task == nil {
		return domain.SubtaskSplitProposal{}, errors.New("任务不存在")
	}

	// Ensure remote comments and media attachments are hydrated even when called from BatchStartSplitJobs / direct StartSplitJob.
	task = s.hydrateSplitTaskContext(ctx, task)

	// Load and hydrate any secondary tasks merged into this unified split concurrently (deduplicated, max 10).
	var mergedTasks []domain.Task
	var mergedSummaries []domain.SplitMergedTaskSummary
	if len(opts.MergedTaskIDs) > 0 {
		seenM := map[string]bool{task.ID: true}
		var candTasks []*domain.Task
		for _, rawMID := range opts.MergedTaskIDs {
			mid := strings.TrimSpace(rawMID)
			if mid == "" || seenM[mid] {
				continue
			}
			seenM[mid] = true
			mt, mErr := s.store.GetTask(ctx, mid)
			if mErr != nil || mt == nil {
				continue
			}
			candTasks = append(candTasks, mt)
			if len(candTasks) >= 10 {
				break
			}
		}
		if len(candTasks) > 0 {
			hydrated := make([]*domain.Task, len(candTasks))
			var hwg sync.WaitGroup
			for i, mt := range candTasks {
				hwg.Add(1)
				go func(idx int, tPtr *domain.Task) {
					defer hwg.Done()
					hydrated[idx] = s.hydrateSplitTaskContext(ctx, tPtr)
				}(i, mt)
			}
			hwg.Wait()
			for _, mt := range hydrated {
				if mt == nil {
					continue
				}
				mergedTasks = append(mergedTasks, *mt)
				mergedSummaries = append(mergedSummaries, domain.SplitMergedTaskSummary{
					ID:            mt.ID,
					Title:         mt.Title,
					Source:        mt.Source,
					SourceLabel:   mt.SourceLabel,
					SourceProject: mt.SourceProject,
				})
			}
		}
	}

	cfg, _ := s.store.LoadSettings(ctx)
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode != "requirement" && mode != "steps" {
		if intelIsProductRequirement(*task) {
			mode = "requirement"
		} else {
			mode = "steps"
		}
	}

	// Fresh reset explicitly discards previous draft items and multi-turn adjustment history.
	if opts.FreshReset {
		opts.DraftItems = nil
		opts.DraftRationale = ""
		opts.RevisionHistory = nil
	}

	// Enforce explicit code-inspection repo choice before launching any AI or network calls.
	codeMode, codeRepos, repoErr := intelResolveSplitCodeRepos(*task, cfg, opts)
	if repoErr != nil {
		return domain.SubtaskSplitProposal{}, repoErr
	}

	// Normalize locked roles (deduplicated, preserving user selection order, supporting custom roles).
	var lockedRoles []string
	seenRole := map[string]bool{}
	for _, rawRole := range opts.LockedRoles {
		norm := intelNormalizeSplitRoleWithCfg(rawRole, cfg)
		if norm == "" || seenRole[norm] {
			continue
		}
		seenRole[norm] = true
		lockedRoles = append(lockedRoles, norm)
	}

	// Single ListTasksLight scan reused for both local member merging and historical few-shot examples.
	var allTasks []domain.Task
	if s.store != nil {
		allTasks, _ = s.store.ListTasksLight(ctx)
	}

	// Fetch Yunxiao split context BEFORE building the prompt (10m cached; usually 0ms after PrepareTaskSplit)
	// for ALL tasks (including non-Yunxiao tasks) whenever Yunxiao integration is enabled so users can create
	// Yunxiao Req/Bug/Task work items from any task.
	var yxCtx sources.YunxiaoSplitContext
	if s.syncer != nil && cfg.EffectiveFeatures().YunxiaoSource {
		report(domain.SplitJobPreparing, "同步云效项目、成员与工作项类型")
		yxTask := *task
		if pid := strings.TrimSpace(opts.YunxiaoProjectID); pid != "" {
			if pid != strings.TrimSpace(task.SourceProjectID) {
				yxTask.SourceProject = ""
				yxTask.SourceWorkItemTypeID = ""
			}
			yxTask.SourceProjectID = pid
		}
		yxCtx = s.syncer.FetchSplitContext(ctx, cfg, yxTask)
		mergeParent := yxTask
		if strings.TrimSpace(yxCtx.ProjectID) != "" {
			mergeParent.SourceProjectID = strings.TrimSpace(yxCtx.ProjectID)
		}
		yxCtx.Members = intelMergeLocalSplitMembers(allTasks, cfg, mergeParent, yxCtx.Members)
	}

	primaryRepoPath := ""
	if len(codeRepos) > 0 {
		primaryRepoPath = codeRepos[0].Path
	} else {
		primaryRepoPath = intelResolveSplitRepoPath(*task, cfg, opts.RepoPath)
	}
	ruleKey, projRules, combinedRules := intelResolveProjectSplitRules(*task, cfg, yxCtx, primaryRepoPath, opts.ProjectRules)
	histExamples := intelFindHistoricalSplitExamplesFrom(allTasks, *task, cfg, 3)
	splitFiles := intelCollectSplitReferenceFiles(*task, opts.FilePaths, opts.FilePathsExplicit)
	// Also include reference files/screenshots from merged secondary tasks (unless user explicitly curated FilePaths).
	if len(mergedTasks) > 0 && !opts.FilePathsExplicit {
		seenPath := make(map[string]bool, len(splitFiles))
		for _, f := range splitFiles {
			seenPath[strings.ToLower(filepath.Clean(f.Path))] = true
		}
		for _, mt := range mergedTasks {
			for _, mf := range intelCollectSplitReferenceFiles(mt, nil, false) {
				k := strings.ToLower(filepath.Clean(mf.Path))
				if seenPath[k] {
					continue
				}
				seenPath[k] = true
				splitFiles = append(splitFiles, mf)
			}
		}
	}
	hasVisualOrBinary := false
	var extraReadDirs []string
	seenDirs := map[string]bool{}
	addReadDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		k := strings.ToLower(filepath.Clean(dir))
		if seenDirs[k] {
			return
		}
		seenDirs[k] = true
		extraReadDirs = append(extraReadDirs, dir)
	}
	workDir := ""
	if len(codeRepos) > 0 {
		workDir = codeRepos[0].Path
		seenDirs[strings.ToLower(filepath.Clean(workDir))] = true
		for _, r := range codeRepos[1:] {
			addReadDir(r.Path)
		}
	}
	for _, sf := range splitFiles {
		if sf.IsImage || sf.IsBinaryDoc {
			hasVisualOrBinary = true
		}
		addReadDir(filepath.Dir(sf.Path))
	}
	allowReadOnlyTools := len(codeRepos) > 0 || hasVisualOrBinary
	// Follow-up refinements ("这个是否一个人就行了", "合并成一条", "换负责人") already have the previous round's
	// proposal and code-grounded rationale in DraftItems/DraftRationale. Avoid redundant full repo re-scans unless
	// the user explicitly selected specific repos, attached new files/images, challenged clarifications, or asked to re-check code.
	isFollowUpRevision := !opts.FreshReset && len(opts.DraftItems) > 0 && strings.TrimSpace(opts.ExtraPrompt) != ""
	if isFollowUpRevision && !opts.ClarifyFollowUp && !opts.AnalyzeOnly && opts.PrevCodeInspected && allowReadOnlyTools && !hasVisualOrBinary && codeMode != "repos" && !intelFollowUpNeedsCodeReinspect(opts.ExtraPrompt) {
		allowReadOnlyTools = false
		codeRepos = nil
		codeMode = "off"
		workDir = ""
		extraReadDirs = nil
	}

	var jobSummaries []domain.SplitJobSummary
	if s.splitQueue != nil {
		jobSummaries = s.ListSplitJobSummaries()
	}
	relatedTasks := intelFindRelatedSplitTasks(*task, allTasks, jobSummaries)
	mergedSet := map[string]bool{task.ID: true}
	for _, mt := range mergedTasks {
		mergedSet[mt.ID] = true
	}

	var inspectedRepoNames []string
	for _, r := range codeRepos {
		inspectedRepoNames = append(inspectedRepoNames, r.Name)
	}

	var prop domain.SubtaskSplitProposal
	var gotAI bool
	var aiFallbackNotice string
	if opts.UseAI {
		stations := s.intelSnapshotStations()
		if intelHasReadyAI(cfg, stations) {
			prompt := intelBuildSplitPromptWithOptions(*task, mode, cfg, yxCtx, opts, lockedRoles, splitFiles, combinedRules, histExamples, codeMode, codeRepos, hasVisualOrBinary)
			if len(mergedTasks) > 0 {
				var mb strings.Builder
				mb.WriteString(fmt.Sprintf("\n\n【合并拆解的关联需求/任务（共 %d 条，与主需求属于同一事项，请综合全部上下文统一拆解并自动去重，绝不重复拆出相同子单）】\n", len(mergedTasks)))
				for idx, mt := range mergedTasks {
					srcTag := intelFallbackStr(strings.TrimSpace(mt.SourceLabel), string(mt.Source))
					mb.WriteString(fmt.Sprintf("\n--- 关联任务 %d：%s（来源：%s）---\n", idx+1, strings.TrimSpace(mt.Title), srcTag))
					if desc := strings.TrimSpace(mt.Description); desc != "" {
						mb.WriteString("详情：\n" + intelTruncateRunes(desc, 1400) + "\n")
					}
					if notes := strings.TrimSpace(mt.ExtraNotes); notes != "" {
						mb.WriteString("补充说明：\n" + intelTruncateRunes(notes, 500) + "\n")
					}
					if len(mt.Comments) > 0 {
						mb.WriteString("近期评论：\n")
						cLimit := len(mt.Comments)
						if cLimit > 4 {
							cLimit = 4
						}
						for ci := 0; ci < cLimit; ci++ {
							c := mt.Comments[ci]
							if txt := strings.TrimSpace(c.Content); txt != "" {
								mb.WriteString(fmt.Sprintf("- %s (%s): %s\n", intelFallbackStr(c.Author, "成员"), c.CreatedAt, intelTruncateRunes(strings.ReplaceAll(txt, "\n", " "), 220)))
							}
						}
					}
				}
				prompt += mb.String()
			}
			if len(relatedTasks) > 0 {
				var rb strings.Builder
				for _, rt := range relatedTasks {
					if mergedSet[rt.TaskID] || rt.SplitChildrenCount == 0 {
						continue
					}
					relLbl := "关联单"
					if rt.Relation == "parent" {
						relLbl = "上游原需求"
					} else if rt.Relation == "child" {
						relLbl = "关联子单"
					}
					rb.WriteString(fmt.Sprintf("- %s %s「%s」已拆出 %d 条子单，请避开已覆盖的工作内容避免重复建单。\n", relLbl, rt.Serial, intelTruncateRunes(rt.Title, 48), rt.SplitChildrenCount))
				}
				if rb.Len() > 0 {
					prompt += "\n\n【关联单据去重提醒】\n" + rb.String()
				}
			}
			sysPrompt := "你是资深研发架构师。你只输出合法 JSON 对象，不输出 Markdown 代码块说明或多余文字。"
			if opts.AnalyzeOnly {
				sysPrompt = "你是资深研发技术负责人，正在对产品需求做开工前的需求预审（只分析需求完整度、歧义与代码现状差异，不生成子任务，items 一律输出空数组）。只输出严格合法的 JSON 对象，不输出 Markdown 代码块或多余说明。"
			} else if mode == "requirement" {
				sysPrompt = "你是资深技术负责人与研发架构师，擅长结合实际代码和需求文档，将产品需求准确拆解为边界清晰、可独立推进的子任务。只输出严格合法的 JSON 对象，不输出 Markdown 代码块或多余说明。"
			}
			var imagePaths []string
			for _, f := range splitFiles {
				if f.IsImage && strings.TrimSpace(f.Path) != "" {
					imagePaths = append(imagePaths, f.Path)
				}
			}
			prefStation := strings.TrimSpace(opts.Station)
			strictEngine := false
			if prefStation != "" && !strings.EqualFold(prefStation, "auto") {
				strictEngine = true
			} else {
				prefStation = intelPreferredEngine(cfg)
			}
			effort := strings.ToLower(strings.TrimSpace(opts.Effort))
			if effort != "low" && effort != "medium" && effort != "high" {
				effort = ""
			}
			if opts.ClarifyFollowUp {
				report(domain.SplitJobAnalyzing, "需求预审 · 结合追问重新核实待澄清点")
			} else if opts.AnalyzeOnly {
				report(domain.SplitJobAnalyzing, "需求预审 · 分析完整度与待澄清点")
			} else if len(codeRepos) > 0 {
				report(domain.SplitJobAnalyzing, "只读查证代码并生成拆单方案")
			} else if isFollowUpRevision {
				report(domain.SplitJobAnalyzing, "基于当前方案快速追问调整")
			} else {
				report(domain.SplitJobAnalyzing, "AI 分析并生成拆单方案")
			}
			maxCands := 3
			if strictEngine {
				maxCands = 1
			}
			// No artificial timeout for AI split: runs until completion or explicit user cancellation ("停止").
			var stageMu sync.Mutex
			lastStageAt := time.Time{}
			basePhase := "AI 分析中"
			if opts.ClarifyFollowUp {
				basePhase = "需求预审复核中"
			} else if opts.AnalyzeOnly {
				basePhase = "需求预审中"
			} else if len(codeRepos) > 0 {
				basePhase = "只读查证代码并拆单"
			} else if isFollowUpRevision {
				basePhase = "追问微调方案"
			}
			raw, engine, aiErr := sources.RunUnifiedHelperAI(ctx, cfg, stations, sources.HelperAIOptions{
				PreferredEngine:    prefStation,
				SubAgent:           strings.TrimSpace(opts.SubAgent),
				StrictEngine:       strictEngine,
				MaxCandidates:      maxCands,
				Model:              strings.TrimSpace(opts.Model),
				SystemPrompt:       sysPrompt,
				UserPrompt:         prompt,
				Temperature:        0,
				NoTimeout:          true,
				BackgroundBudget:   false,
				WorkDir:            workDir,
				AllowReadOnlyTools: allowReadOnlyTools,
				AddDirs:            extraReadDirs,
				ImagePaths:         imagePaths,
				Effort:             effort,
				OnStatus: func(eng string) {
					if eng = strings.TrimSpace(eng); eng != "" {
						report(domain.SplitJobAnalyzing, fmt.Sprintf("%s · %s", eng, basePhase))
					}
				},
				OnChunk: func(partial, eng string) {
					stageMu.Lock()
					now := time.Now()
					if !lastStageAt.IsZero() && now.Sub(lastStageAt) < 1200*time.Millisecond {
						stageMu.Unlock()
						return
					}
					lastStageAt = now
					stageMu.Unlock()
					engPrefix := strings.TrimSpace(eng)
					if engPrefix != "" {
						engPrefix += " · "
					}
					if opts.AnalyzeOnly {
						qHits := strings.Count(partial, `"question"`)
						if qHits > 0 {
							report(domain.SplitJobAnalyzing, fmt.Sprintf("%s正在整理待澄清项（已识别 %d 项）…", engPrefix, qHits))
						} else if n := len([]rune(partial)); n > 20 {
							report(domain.SplitJobAnalyzing, fmt.Sprintf("%s正在输出预审结论（已生成 %d 字）…", engPrefix, n))
						}
					} else {
						itemHits := strings.Count(partial, `"title"`)
						if itemHits > 0 {
							report(domain.SplitJobAnalyzing, fmt.Sprintf("%s正在生成第 %d 条子任务…", engPrefix, itemHits))
						} else if n := len([]rune(partial)); n > 20 {
							report(domain.SplitJobAnalyzing, fmt.Sprintf("%s正在输出方案（已生成 %d 字）…", engPrefix, n))
						}
					}
				},
			})
			if aiErr == nil && strings.TrimSpace(raw) != "" {
				maxParseItems := 0
				if len(mergedTasks) > 0 {
					maxParseItems = 10
					if len(mergedTasks) >= 4 {
						maxParseItems = 12
					}
				}
				effPolicy := NormalizeSplitAmbiguityPolicy(opts.AmbiguityPolicy)
				if strings.TrimSpace(opts.AmbiguityPolicy) == "" {
					effPolicy = NormalizeSplitAmbiguityPolicy(cfg.SplitAmbiguityPolicy)
				}
				allowEmptyItems := opts.AnalyzeOnly || (effPolicy == "clarify_first" && !opts.IgnoreAmbiguityBlock)
				if parsed, ok := intelParseSplitJSONFull(task.ID, raw, mode, cfg, maxParseItems, allowEmptyItems); ok {
					parsed.Engine = engine
					parsed.Station = strings.TrimSpace(opts.Station)
					parsed.SubAgent = strings.TrimSpace(opts.SubAgent)
					parsed.Model = strings.TrimSpace(opts.Model)
					parsed.Effort = effort
					parsed.CodeInspected = len(codeRepos) > 0 && sources.IsToolCapableEngineName(engine)
					if parsed.CodeInspected {
						if codeMode == "auto" {
							if len(parsed.InspectedRepos) == 0 {
								parsed.InspectedRepos = []string{"AI 自动识别"}
							}
						} else {
							parsed.InspectedRepos = inspectedRepoNames
						}
					} else {
						parsed.InspectedRepos = nil
					}
					prop = parsed
					gotAI = true
				} else {
					preview := strings.Join(strings.Fields(raw), " ")
					if preview != "" {
						aiFallbackNotice = fmt.Sprintf("AI（%s）返回格式无法解析（%s），已自动回退为内置规则拆解，建议重试", engine, intelTruncateRunes(preview, 64))
					} else {
						aiFallbackNotice = fmt.Sprintf("AI（%s）返回格式无法解析，已自动回退为内置规则拆解，建议重试", engine)
					}
				}
			} else if aiErr != nil {
				aiFallbackNotice = fmt.Sprintf("AI 拆单调用未成功（%s），已自动回退为内置规则拆解", intelTruncateRunes(strings.TrimSpace(aiErr.Error()), 90))
			}
		}
	}

	if !gotAI {
		if ctx.Err() != nil {
			return domain.SubtaskSplitProposal{}, ctx.Err()
		}
		report(domain.SplitJobAnalyzing, "内置规则拆解中")
		prop = intelHeuristicSplitTaskWithMode(*task, mode, cfg)
		prop.Clarification = intelHeuristicClarification(*task, opts)
	}
	report(domain.SplitJobAnalyzing, "校验与补全拆单方案")
	// Attach evidence/coverage downgrades BEFORE applying ambiguity policy so downgraded
	// low-confidence items do not falsely hold the draft with zero blocking items.
	intelReconcileClarificationFollowUp(prop.Clarification, opts)
	intelAttachClarificationCoverage(&prop, *task, opts, splitFiles)
	// Apply ambiguity policy deterministically (A: draft_with_warning | B: clarify_first | analyze_only)
	intelApplyClarificationPolicy(&prop, cfg, opts)
	prop.Mode = mode
	prop.RepoPath = primaryRepoPath
	prop.SyncedCommentCount = len(task.Comments)
	autoRefs := intelBuildSplitAutoRefFiles(*task)
	if len(mergedTasks) > 0 {
		seenRef := make(map[string]bool, len(autoRefs))
		for _, af := range autoRefs {
			seenRef[strings.ToLower(filepath.Clean(af.StoredPath))] = true
		}
		for _, mt := range mergedTasks {
			for _, af := range intelBuildSplitAutoRefFiles(mt) {
				k := strings.ToLower(filepath.Clean(af.StoredPath))
				if seenRef[k] {
					continue
				}
				seenRef[k] = true
				autoRefs = append(autoRefs, af)
			}
		}
	}
	prop.AutoRefFiles = autoRefs
	prop.MergedTasks = mergedSummaries
	prop.RelatedSplitTasks = relatedTasks
	prop.ProjectRuleKey = ruleKey
	prop.ProjectSplitRules = projRules
	prop.HistoryMatchCount = len(histExamples)
	if len(prop.Items) > 0 {
		intelMergeLockedDraftItems(&prop, opts.DraftItems, cfg)
		if mode == "requirement" && len(lockedRoles) > 0 {
			intelEnforceLockedSplitRoles(&prop, lockedRoles, *task, cfg)
		}
	}
	if mode == "requirement" {
		intelFilterOutOfScopeSplitRoles(&prop, *task, opts, lockedRoles, cfg)
	}
	isServerScoped, _ := intelDetectServerScopedSubtask(*task)
	suppressAppRole := mode == "requirement" && isServerScoped && !intelPromptExplicitlyRequestsApp(opts, lockedRoles)
	intelEnrichSplitProposalWithOptions(&prop, *task, cfg, yxCtx, opts, lockedRoles, suppressAppRole)
	intelValidateSplitProposal(&prop, prop.CodeInspected, cfg)
	if aiFallbackNotice != "" {
		prop.Warnings = append([]string{aiFallbackNotice}, prop.Warnings...)
	}
	for _, rt := range relatedTasks {
		if mergedSet[rt.TaskID] {
			continue
		}
		if rt.SplitChildrenCount > 0 {
			ref := rt.Title
			if rt.Serial != "" {
				ref = rt.Serial + " " + ref
			}
			prop.Warnings = append([]string{fmt.Sprintf("检测到关联单据「%s」已拆出 %d 条子单，请核对是否重复拆单（可先确认或直接标为不拆）", intelTruncateRunes(ref, 48), rt.SplitChildrenCount)}, prop.Warnings...)
		} else if rt.SplitJobStatus == string(domain.SplitJobReady) || rt.SplitJobStatus == string(domain.SplitJobAnalyzing) || rt.SplitJobStatus == string(domain.SplitJobQueued) {
			ref := rt.Title
			if rt.Serial != "" {
				ref = rt.Serial + " " + ref
			}
			prop.Warnings = append([]string{fmt.Sprintf("检测到关联单据「%s」也正在拆单中，建议合并拆单避免重复建单", intelTruncateRunes(ref, 48))}, prop.Warnings...)
		}
	}
	return prop, nil
}

// intelFollowUpNeedsCodeReinspect reports whether a follow-up refinement prompt explicitly asks
// to inspect/re-verify repository code, schemas, APIs, or source files rather than purely adjusting
// assignees, grouping, scope, or acceptance criteria of an already-inspected split proposal.
func intelFollowUpNeedsCodeReinspect(extraPrompt string) bool {
	low := strings.ToLower(strings.TrimSpace(extraPrompt))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"代码", "源码", "查代码", "看代码", "看下实现", "查一下", "查证", "核对实现", "核实代码",
		"仓库", "目录", "文件", "表结构", "数据库", "字段", "接口实现", "调用链", "落库",
		"controller", "service", "repository", "mapper", "handler", "schema", "table", "sql", ".go", ".java", ".ts", ".py",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// ApplyTaskSplit materializes proposed split items and returns created local inbox tasks (backwards-compatible wrapper).
func (s *Scheduler) ApplyTaskSplit(ctx context.Context, parentTaskID string, items []domain.SubtaskSplitItem) ([]domain.Task, error) {
	res, err := s.ApplyTaskSplitEx(ctx, parentTaskID, items)
	if err != nil {
		return nil, err
	}
	return res.CreatedLocal, nil
}

// intelSanitizeSplitDeps removes self-links, out-of-range indices, and cycles while preserving BOTH backward & forward deps.
func intelSanitizeSplitDeps(items []domain.SubtaskSplitItem) []int {
	n := len(items)
	deps := make([]int, n)
	for i := range items {
		d := items[i].DependsOnIndex
		if d < 0 || d >= n || d == i {
			deps[i] = -1
		} else {
			deps[i] = d
		}
	}
	// Break ONLY the back-edge inside any cycle (preserving valid non-cycle tail edges on rho-graphs like 0 -> 1 <-> 2).
	for i := 0; i < n; i++ {
		if deps[i] < 0 {
			continue
		}
		visited := map[int]bool{i: true}
		prev := i
		cur := deps[i]
		for cur >= 0 {
			if visited[cur] {
				deps[prev] = -1
				break
			}
			visited[cur] = true
			prev = cur
			cur = deps[cur]
		}
	}
	return deps
}

// ApplyTaskSplitEx materializes proposed split items in two passes:
// Pass 1: Parallel Yunxiao subtask creation (bounded 3 workers) + local task creation for self-owned work.
// Pass 2: Full DAG dependency wiring (supporting both backward & forward DependsOnIndex) on Yunxiao & local tasks.
func (s *Scheduler) ApplyTaskSplitEx(ctx context.Context, parentTaskID string, items []domain.SubtaskSplitItem) (domain.ApplyTaskSplitResult, error) {
	return s.ApplyTaskSplitWithMerged(ctx, parentTaskID, items, nil)
}

// ApplyTaskSplitWithMerged applies split items to parentTaskID and marks any mergedTaskIDs as split-reviewed.
func (s *Scheduler) ApplyTaskSplitWithMerged(ctx context.Context, parentTaskID string, items []domain.SubtaskSplitItem, mergedTaskIDs []string) (domain.ApplyTaskSplitResult, error) {
	id := strings.TrimSpace(parentTaskID)
	if s.splitQueue != nil && id != "" {
		if j, ok := s.GetSplitJob(id); ok && j.Status == domain.SplitJobApplying {
			return domain.ApplyTaskSplitResult{}, errors.New("该任务正在创建拆分子单，请勿重复提交")
		}
	}
	res, err := s.applyTaskSplitCore(ctx, id, items, mergedTaskIDs)
	if err == nil && s.splitQueue != nil && id != "" {
		s.markSplitJobAppliedFromSync(id, res)
	}
	return res, err
}

func (s *Scheduler) applyTaskSplitCore(ctx context.Context, parentTaskID string, items []domain.SubtaskSplitItem, mergedTaskIDs []string) (domain.ApplyTaskSplitResult, error) {
	parent, err := s.store.GetTask(ctx, strings.TrimSpace(parentTaskID))
	if err != nil {
		return domain.ApplyTaskSplitResult{}, err
	}
	if parent == nil {
		return domain.ApplyTaskSplitResult{}, errors.New("父任务不存在")
	}
	if len(items) == 0 {
		return domain.ApplyTaskSplitResult{}, errors.New("子任务列表不能为空")
	}

	// Filter non-empty items while remapping DependsOnIndex cleanly.
	origToClean := make(map[int]int, len(items))
	cleanItems := make([]domain.SubtaskSplitItem, 0, len(items))
	for i, it := range items {
		if strings.TrimSpace(it.Title) == "" {
			continue
		}
		origToClean[i] = len(cleanItems)
		cleanItems = append(cleanItems, it)
	}
	if len(cleanItems) == 0 {
		return domain.ApplyTaskSplitResult{}, errors.New("没有有效的子任务标题")
	}

	parentSyncKey := store.ComputeTaskSyncKey(*parent)
	syncCoord := s.activeSyncCoord()
	if syncCoord != nil {
		tok, won, lErr := syncCoord.AcquireLease(ctx, "split:"+parentSyncKey, parent.ID, 120*time.Second)
		if !won || lErr != nil {
			return domain.ApplyTaskSplitResult{}, fmt.Errorf("其他主机正在对该任务执行拆单建单（%s），请勿重复提交", parent.Title)
		}
		if tok != nil {
			defer func() {
				rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer rCancel()
				_ = syncCoord.ReleaseLease(rCtx, tok)
			}()
		}
	}

	for i := range cleanItems {
		if mapped, ok := origToClean[cleanItems[i].DependsOnIndex]; ok && mapped != i {
			cleanItems[i].DependsOnIndex = mapped
		} else {
			cleanItems[i].DependsOnIndex = -1
		}
	}
	sanitizedDeps := intelSanitizeSplitDeps(cleanItems)

	cfg, _ := s.store.LoadSettings(ctx)
	now := time.Now().UTC()
	var result domain.ApplyTaskSplitResult
	parentShort := intelTruncateRunes(strings.TrimSpace(parent.Title), 28)

	// Remember role -> colleague defaults ONLY for collaboration ("other") roles with valid account IDs.
	rolePrefUpdates := map[string]domain.SplitRoleAssignee{}
	for _, it := range cleanItems {
		role := intelNormalizeSplitRoleWithCfg(it.Role, cfg)
		ownerScope := strings.ToLower(strings.TrimSpace(it.OwnerScope))
		if ownerScope != "self" && ownerScope != "other" {
			ownerScope = intelSplitRoleOwnerWithCfg(role, cfg)
		}
		aid := strings.TrimSpace(it.AssigneeID)
		aname := strings.TrimSpace(it.AssigneeName)
		if role != "" && role != "other" && ownerScope == "other" && intelSplitRoleOwnerWithCfg(role, cfg) == "other" && aid != "" && sources.IsLikelyYunxiaoAccountID(aid) && !strings.EqualFold(aid, aname) {
			rolePrefUpdates[role] = domain.SplitRoleAssignee{
				ID:   aid,
				Name: intelFallbackStr(aname, aid),
			}
		}
	}
	if len(rolePrefUpdates) > 0 {
		_, _ = s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			if cur.SplitRoleAssignees == nil {
				cur.SplitRoleAssignees = map[string]domain.SplitRoleAssignee{}
			}
			for r, a := range rolePrefUpdates {
				cur.SplitRoleAssignees[r] = a
			}
			return nil
		})
	}

	type yxCreateOutcome struct {
		res              sources.CreateLinkedWorkItemResult
		err              error
		dedupSkipped     bool
		matchedExisting  bool
		existingLocalID  string
	}
	yxOutcomes := make([]yxCreateOutcome, len(cleanItems))

	// Build normalized title index of already-created split children on parent to prevent cross-host duplicates.
	existingChildByNormTitle := make(map[string]domain.SplitChildRecord, len(parent.SplitChildren))
	for _, ex := range parent.SplitChildren {
		if strings.TrimSpace(ex.YunxiaoID) != "" {
			nt := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(ex.Title)), " "))
			if nt != "" {
				existingChildByNormTitle[nt] = ex
			}
		}
	}

	// Pass 1A: Parallel Yunxiao creation (bounded 3 concurrent workers for low latency without rate-limiting).
	var yxWG sync.WaitGroup
	sem := make(chan struct{}, 3)
	for i, item := range cleanItems {
		if !item.CreateYunxiao {
			continue
		}
		if s.syncer == nil {
			yxOutcomes[i] = yxCreateOutcome{err: errors.New("云效适配器未初始化")}
			continue
		}
		yxWG.Add(1)
		sem <- struct{}{}
		go func(idx int, it domain.SubtaskSplitItem) {
			defer yxWG.Done()
			defer func() { <-sem }()
			normRole := intelNormalizeSplitRoleWithCfg(it.Role, cfg)
			normTitle := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(it.Title)), " "))
			wbKey := fmt.Sprintf("split_child:%s:%s:%s", parentSyncKey, normRole, syncShortHash(normTitle))
			if ex, exists := existingChildByNormTitle[normTitle]; exists && strings.TrimSpace(ex.YunxiaoID) != "" {
				yxOutcomes[idx] = yxCreateOutcome{
					matchedExisting: true,
					existingLocalID: strings.TrimSpace(ex.LocalTaskID),
					res: sources.CreateLinkedWorkItemResult{
						OrgID:            ex.YunxiaoOrgID,
						ProjectID:        ex.YunxiaoProjectID,
						WorkitemID:       ex.YunxiaoID,
						SerialNumber:     ex.YunxiaoSerial,
						URL:              ex.YunxiaoURL,
						Status:           ex.YunxiaoStatus,
						WorkitemTypeID:   ex.WorkitemTypeID,
						WorkitemTypeName: ex.WorkitemTypeName,
						WorkitemCategory: ex.WorkitemCategory,
						RelationType:     ex.RelationType,
						AssignedToID:     ex.AssigneeID,
						AssignedToName:   ex.AssigneeName,
					},
				}
				return
			}
			if s.store != nil {
				if has, _ := s.store.HasWritebackKey(ctx, wbKey); has {
					yxOutcomes[idx] = yxCreateOutcome{dedupSkipped: true}
					return
				}
			}
			yxDesc := intelResolveYunxiaoSubtaskDescription(*parent, it)
			createdYX, yxErr := s.syncer.CreateLinkedSubWorkItem(ctx, cfg, *parent, sources.CreateLinkedWorkItemRequest{
				ProjectID:        strings.TrimSpace(it.YunxiaoProjectID),
				Title:            strings.TrimSpace(it.Title),
				Description:      yxDesc,
				AssigneeID:       strings.TrimSpace(it.AssigneeID),
				AssigneeName:     strings.TrimSpace(it.AssigneeName),
				WorkitemCategory: intelFallbackStr(strings.TrimSpace(it.WorkitemCategory), "Task"),
				WorkitemTypeID:   strings.TrimSpace(it.WorkitemTypeID),
				SprintID:         strings.TrimSpace(it.SprintID),
				VersionIDs:       append([]string(nil), it.VersionIDs...),
				ParticipantIDs:   append([]string(nil), it.ParticipantIDs...),
				TrackerIDs:       append([]string(nil), it.TrackerIDs...),
				VerifierID:       strings.TrimSpace(it.VerifierID),
				Attachments:      append([]domain.SplitRefFile(nil), it.Attachments...),
			})
			if s.store != nil && yxErr == nil && strings.TrimSpace(createdYX.WorkitemID) != "" {
				wbCtx, wbCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_ = s.store.RecordWritebackSuccess(wbCtx, wbKey, parent.ID, domain.SourceYunxiao, createdYX.WorkitemID, strings.TrimSpace(it.Title))
				wbCancel()
			}
			yxOutcomes[idx] = yxCreateOutcome{res: createdYX, err: yxErr}
		}(i, item)
	}
	yxWG.Wait()

	yxOrgID := strings.TrimSpace(parent.SourceOrgID)
	if yxOrgID == "" {
		yxOrgID = strings.TrimSpace(cfg.YunxiaoOrgID)
	}

	// Pass 1B: Build SplitChildRecords & local inbox tasks deterministically in original order.
	newChildren := make([]domain.SplitChildRecord, len(cleanItems))
	localTasks := make([]*domain.Task, len(cleanItems))
	for i, item := range cleanItems {
		title := strings.TrimSpace(item.Title)
		role := intelNormalizeSplitRoleWithCfg(item.Role, cfg)
		roleLbl := intelFallbackStr(strings.TrimSpace(item.RoleLabel), intelSplitRoleLabelWithCfg(role, cfg))
		ownerScope := strings.ToLower(strings.TrimSpace(item.OwnerScope))
		if ownerScope != "self" && ownerScope != "other" {
			ownerScope = intelSplitRoleOwnerWithCfg(role, cfg)
		}

		createLocal := true
		if item.CreateLocalTask != nil {
			createLocal = *item.CreateLocalTask
		} else if item.CreateYunxiao && ownerScope == "other" {
			createLocal = false
		}
		// Never allow a dead orphan item with both Yunxiao and local disabled.
		if !item.CreateYunxiao && !createLocal {
			createLocal = true
		}

		desc := strings.TrimSpace(item.Description)
		acc := strings.TrimSpace(item.Acceptance)
		fullDesc := desc
		if acc != "" {
			if fullDesc != "" {
				fullDesc += "\n\n验收标准：\n" + acc
			} else {
				fullDesc = "验收标准：\n" + acc
			}
		}

		childRec := domain.SplitChildRecord{
			ID:               "spc_" + uuid.NewString()[:8],
			Title:            title,
			Role:             role,
			RoleLabel:        roleLbl,
			ServiceName:      strings.TrimSpace(item.ServiceName),
			Description:        desc,
			Acceptance:         acc,
			YunxiaoDescription: strings.TrimSpace(item.YunxiaoDescription),
			Rationale:          strings.TrimSpace(item.Rationale),
			OwnerScope:       ownerScope,
			AssigneeID:       strings.TrimSpace(item.AssigneeID),
			AssigneeName:     strings.TrimSpace(item.AssigneeName),
			AssigneeReason:   strings.TrimSpace(item.AssigneeReason),
			WorkitemCategory: intelFallbackStr(strings.TrimSpace(item.WorkitemCategory), "Task"),
			WorkitemTypeID:   strings.TrimSpace(item.WorkitemTypeID),
			WorkitemTypeName: strings.TrimSpace(item.WorkitemTypeName),
			SprintID:         strings.TrimSpace(item.SprintID),
			SprintName:       strings.TrimSpace(item.SprintName),
			VersionIDs:       append([]string(nil), item.VersionIDs...),
			ParticipantIDs:   append([]string(nil), item.ParticipantIDs...),
			TrackerIDs:       append([]string(nil), item.TrackerIDs...),
			VerifierID:       strings.TrimSpace(item.VerifierID),
			Attachments:      append([]domain.SplitRefFile(nil), item.Attachments...),
			YunxiaoProjectID: strings.TrimSpace(item.YunxiaoProjectID),
			CreatedAt:        now.Add(time.Duration(i) * time.Millisecond),
		}

		var yxRes sources.CreateLinkedWorkItemResult
		skipLocalBecauseDedup := false
		if item.CreateYunxiao {
			outc := yxOutcomes[i]
			if outc.dedupSkipped {
				skipLocalBecauseDedup = true
				result.Warnings = append(result.Warnings, fmt.Sprintf("「%s」已创建云效子单，已自动去重跳过", title))
			} else if outc.matchedExisting {
				yxRes = outc.res
				childRec.YunxiaoOrgID = intelFallbackStr(yxRes.OrgID, yxOrgID)
				childRec.YunxiaoProjectID = intelFallbackStr(yxRes.ProjectID, childRec.YunxiaoProjectID)
				childRec.YunxiaoID = yxRes.WorkitemID
				childRec.YunxiaoSerial = yxRes.SerialNumber
				childRec.YunxiaoURL = yxRes.URL
				childRec.YunxiaoStatus = intelFallbackStr(yxRes.Status, "待处理")
				if outc.existingLocalID != "" {
					childRec.LocalTaskID = outc.existingLocalID
					skipLocalBecauseDedup = true
				}
				result.Warnings = append(result.Warnings, fmt.Sprintf("「%s」已存在同标题云效子单（%s），已自动避重", title, intelFallbackStr(yxRes.SerialNumber, yxRes.WorkitemID)))
			} else if outc.err != nil {
				childRec.SyncError = outc.err.Error()
				result.YunxiaoFailed++
				result.Warnings = append(result.Warnings, fmt.Sprintf("「%s」云效建单失败：%v", title, outc.err))
			} else {
				yxRes = outc.res
				if yxOrgID == "" {
					yxOrgID = yxRes.OrgID
				}
				childRec.YunxiaoOrgID = intelFallbackStr(yxRes.OrgID, yxOrgID)
				childRec.YunxiaoProjectID = intelFallbackStr(yxRes.ProjectID, childRec.YunxiaoProjectID)
				childRec.YunxiaoID = yxRes.WorkitemID
				childRec.YunxiaoSerial = yxRes.SerialNumber
				childRec.YunxiaoURL = yxRes.URL
				childRec.YunxiaoStatus = intelFallbackStr(yxRes.Status, "待处理")
				childRec.WorkitemTypeID = intelFallbackStr(yxRes.WorkitemTypeID, childRec.WorkitemTypeID)
				if yxRes.WorkitemTypeName != "" && (childRec.WorkitemTypeName == "" || (yxRes.WorkitemTypeName != "需求" && yxRes.WorkitemTypeName != "任务" && yxRes.WorkitemTypeName != "缺陷")) {
					childRec.WorkitemTypeName = yxRes.WorkitemTypeName
				}
				childRec.WorkitemCategory = intelFallbackStr(yxRes.WorkitemCategory, childRec.WorkitemCategory)
				childRec.RelationType = yxRes.RelationType
				if yxRes.AssignedToID != "" && (childRec.AssigneeID == "" || !sources.IsLikelyYunxiaoAccountID(childRec.AssigneeID) || strings.EqualFold(childRec.AssigneeID, childRec.AssigneeName)) {
					childRec.AssigneeID = yxRes.AssignedToID
				}
				if yxRes.AssignedToName != "" && childRec.AssigneeName == "" {
					childRec.AssigneeName = yxRes.AssignedToName
				}
				if yxRes.FellBackToSelf && ownerScope == "other" {
					result.Warnings = append(result.Warnings, fmt.Sprintf("「%s」未指定负责人，云效已暂指派给当前账号（可随时在云效改派）", title))
				}
				if yxRes.RelationWarning != "" {
					result.Warnings = append(result.Warnings, fmt.Sprintf("「%s」%s", title, yxRes.RelationWarning))
				}
				tNow := time.Now().UTC()
				childRec.StatusUpdatedAt = &tNow
				result.YunxiaoCreated++
			}
		}

		if createLocal && !skipLocalBecauseDedup {
			newID := "tsk_" + uuid.NewString()[:8]
			childSource := domain.SourceLocal
			childExtID := newID
			childSrcLbl := "拆分任务"
			childSrcURL := ""
			childSrcOrg := parent.SourceOrgID
			childSrcProjID := parent.SourceProjectID
			childSrcProj := parent.SourceProject
			childSrcStatus := ""
			childWtID := ""
			if yxRes.WorkitemID != "" {
				childSource = domain.SourceYunxiao
				childExtID = yxRes.WorkitemID
				if yxRes.SerialNumber != "" {
					childSrcLbl = "云效 · " + yxRes.SerialNumber
				} else {
					childSrcLbl = "云效 · 拆分子单"
				}
				childSrcURL = yxRes.URL
				childSrcOrg = intelFallbackStr(yxRes.OrgID, parent.SourceOrgID)
				childSrcProjID = intelFallbackStr(yxRes.ProjectID, parent.SourceProjectID)
				childSrcProj = intelFallbackStr(yxRes.ProjectName, parent.SourceProject)
				childSrcStatus = intelFallbackStr(yxRes.Status, "待处理")
				childWtID = yxRes.WorkitemTypeID
			}

			child := domain.Task{
				ID:                   newID,
				Source:               childSource,
				ExternalID:           childExtID,
				SourceOrgID:          childSrcOrg,
				SourceProject:        childSrcProj,
				SourceProjectID:      childSrcProjID,
				SourceChannel:        parent.SourceChannel,
				SourceCategory:       intelFallbackStr(childRec.WorkitemCategory, parent.SourceCategory),
				SourceWorkItemTypeID: childWtID,
				SourceLabel:          childSrcLbl,
				SourceURL:            childSrcURL,
				SourceStatus:         childSrcStatus,
				SourceAssignee:       childRec.AssigneeName,
				SourceAssigneeID:     childRec.AssigneeID,
				Title:                title,
				Description:          fullDesc,
				Priority:             parent.Priority,
				DueAt:                parent.DueAt,
				Status:               domain.StatusInbox,
				RepoPath:             parent.RepoPath,
				RepoLabel:            parent.RepoLabel,
				IsCodeTask:           parent.IsCodeTask || childSource == domain.SourceYunxiao,
				WritebackStatus:      domain.WritebackNone,
				CreatedAt:            now.Add(time.Duration(i) * time.Millisecond),
				UpdatedAt:            now.Add(time.Duration(i) * time.Millisecond),
			}
			if parentShort != "" {
				parentRef := parentShort
				if parent.SourceLabel != "" && strings.Contains(parent.SourceLabel, "·") {
					parentRef = parent.SourceLabel + " " + parentShort
				}
				child.Fields = append(child.Fields, domain.TaskField{Key: "父需求", Value: parentRef})
			}
			if roleLbl != "" {
				child.Fields = append(child.Fields, domain.TaskField{Key: "职能角色", Value: roleLbl})
			}
			if desc != "" {
				child.Fields = append(child.Fields, domain.TaskField{Key: "说明", Value: desc})
			}
			if acc != "" {
				child.Fields = append(child.Fields, domain.TaskField{Key: "验收标准", Value: acc})
			}
			childRec.LocalTaskID = newID
			localTasks[i] = &child
		}
		newChildren[i] = childRec
	}

	// Pass 2: Resolve ALL DAG dependencies (both backward & forward DependsOnIndex), wire Yunxiao DEPEND_ON & local task deps!
	var depWG sync.WaitGroup
	var warnMu sync.Mutex
	for i := range newChildren {
		depIdx := sanitizedDeps[i]
		if depIdx < 0 || depIdx >= len(newChildren) || depIdx == i {
			continue
		}
		predRec := &newChildren[depIdx]
		curRec := &newChildren[i]
		curRec.DependsOnChildIDs = append(curRec.DependsOnChildIDs, predRec.ID)
		depLbl := predRec.Title
		if predRec.YunxiaoSerial != "" {
			depLbl = predRec.YunxiaoSerial + " " + depLbl
		}
		if predRec.YunxiaoID == "" && (predRec.Role == "" || predRec.Role == "backend_self") {
			depLbl = fmt.Sprintf("[步骤 #%d] %s", depIdx+1, depLbl)
		} else if predRec.RoleLabel != "" {
			depLbl = "[" + predRec.RoleLabel + "] " + depLbl
		}
		curRec.DependsOnLabels = append(curRec.DependsOnLabels, depLbl)

		if curRec.YunxiaoID != "" && predRec.YunxiaoID != "" && s.syncer != nil {
			depWG.Add(1)
			go func(depYX, preYX, org, curTitle string) {
				defer depWG.Done()
				if linkErr := s.syncer.LinkWorkItemDependency(ctx, cfg, org, depYX, preYX); linkErr != nil {
					warnMu.Lock()
					result.Warnings = append(result.Warnings, fmt.Sprintf("「%s」云效依赖关联写入失败：%v", curTitle, linkErr))
					warnMu.Unlock()
				}
			}(curRec.YunxiaoID, predRec.YunxiaoID, intelFallbackStr(curRec.YunxiaoOrgID, yxOrgID), curRec.Title)
		}

		if localTasks[i] != nil {
			if localTasks[depIdx] != nil {
				localTasks[i].DependsOnTaskID = localTasks[depIdx].ID
				localTasks[i].AutoDispatchOnDep = true
			} else {
				ownerHint := predRec.AssigneeName
				if ownerHint != "" {
					ownerHint = "（" + ownerHint + "）"
				}
				depNote := fmt.Sprintf("前置协作依赖：%s%s", depLbl, ownerHint)
				if localTasks[i].Description != "" {
					localTasks[i].Description += "\n\n" + depNote
				} else {
					localTasks[i].Description = depNote
				}
				localTasks[i].Fields = append(localTasks[i].Fields, domain.TaskField{Key: "外部依赖", Value: depNote})
			}
		}
	}
	depWG.Wait()

	// Persist local tasks after Pass 2; even if a later SaveTask fails, ALWAYS persist parent.SplitChildren
	// so already-created Yunxiao work items never lose traceability or anti-pollution tracking!
	var saveErr error
	failedFrom := -1
	for i := range localTasks {
		if localTasks[i] == nil {
			continue
		}
		if err := s.store.SaveTask(ctx, *localTasks[i]); err != nil {
			saveErr = fmt.Errorf("保存拆分任务 %q 失败: %w", localTasks[i].Title, err)
			failedFrom = i
			for j := i; j < len(newChildren); j++ {
				newChildren[j].LocalTaskID = ""
			}
			break
		}
		result.CreatedLocal = append(result.CreatedLocal, *localTasks[i])
	}

	// Filter out phantom pure-local records that never persisted after a SaveTask failure,
	// while ALWAYS keeping already-created Yunxiao/failed records so traceability & anti-pollution never break!
	persistedChildren := make([]domain.SplitChildRecord, 0, len(newChildren))
	for i, ch := range newChildren {
		if i < len(yxOutcomes) && yxOutcomes[i].dedupSkipped && ch.LocalTaskID == "" && ch.YunxiaoID == "" && ch.SyncError == "" {
			continue
		}
		if failedFrom >= 0 && i >= failedFrom && ch.LocalTaskID == "" && ch.YunxiaoID == "" && ch.SyncError == "" {
			continue
		}
		persistedChildren = append(persistedChildren, ch)
	}

	if len(persistedChildren) > 0 || result.YunxiaoCreated > 0 {
		persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer persistCancel()
		_, _ = s.store.UpdateTask(persistCtx, parent.ID, func(cur *domain.Task) (bool, error) {
			existingYX := make(map[string]bool, len(cur.SplitChildren))
			for _, ex := range cur.SplitChildren {
				if yid := strings.TrimSpace(ex.YunxiaoID); yid != "" {
					existingYX[yid] = true
				}
			}
			for _, ch := range persistedChildren {
				if yid := strings.TrimSpace(ch.YunxiaoID); yid != "" {
					if existingYX[yid] {
						continue
					}
					existingYX[yid] = true
				}
				cur.SplitChildren = append(cur.SplitChildren, ch)
			}
			cur.SplitReviewed = false
			cur.SplitReviewNote = ""
			if cur.Status == domain.StatusInbox && !hasParentAgentWork(cur) && strings.TrimSpace(cur.Phase) == "" && len(cur.SplitChildren) > 0 {
				cur.Phase = "拆分追踪中"
			}
			return true, nil
		})
		s.EvaluateSplitParentCompletion(persistCtx, parent.ID)
		// Mark secondary merged tasks as split-reviewed ONLY when at least one child actually succeeded.
		if len(mergedTaskIDs) > 0 && (result.YunxiaoCreated > 0 || len(result.CreatedLocal) > 0) {
			seenM := map[string]bool{parent.ID: true}
			mergeNote := fmt.Sprintf("已合并至「%s」统一拆单", intelTruncateRunes(strings.TrimSpace(parent.Title), 44))
			for _, rawMID := range mergedTaskIDs {
				mid := strings.TrimSpace(rawMID)
				if mid == "" || seenM[mid] {
					continue
				}
				seenM[mid] = true
				_, _ = s.store.UpdateTask(persistCtx, mid, func(cur *domain.Task) (bool, error) {
					cur.SplitReviewed = true
					cur.SplitReviewNote = mergeNote
					cur.UpdatedAt = time.Now().UTC()
					return true, nil
				})
				s.markSplitJobSkipped(mid)
			}
		}
		s.refreshTrayBadge(persistCtx)
	} else {
		s.refreshTrayBadge(ctx)
	}
	result.SplitChildren = persistedChildren

	s.emit("state:changed", nil)
	return result, saveErr
}

// RefreshSplitChildren queries live Yunxiao status/assignee for all tracked Yunxiao child work items on a parent task,
// and also discovers any newly added Yunxiao SUB children when supported by the adapter.
func (s *Scheduler) RefreshSplitChildren(ctx context.Context, parentTaskID string) ([]domain.SplitChildRecord, int, error) {
	res, err := s.RefreshSplitChildrenEx(ctx, parentTaskID)
	if err != nil {
		return res.SplitChildren, 0, err
	}
	return res.SplitChildren, res.UpdatedCount + res.AddedCount, nil
}

// RefreshSplitChildrenEx refreshes tracked Yunxiao split children statuses/assignees/sprints and discovers
// any newly created Yunxiao SUB children on the parent requirement, returning detailed added/updated counts.
func (s *Scheduler) RefreshSplitChildrenEx(ctx context.Context, parentTaskID string) (domain.SyncSplitChildrenResult, error) {
	var out domain.SyncSplitChildrenResult
	parent, err := s.store.GetTask(ctx, strings.TrimSpace(parentTaskID))
	if err != nil {
		return out, err
	}
	if parent == nil {
		return out, errors.New("任务不存在")
	}
	out.SplitChildren = parent.SplitChildren
	out.TotalCount = len(parent.SplitChildren)

	if s.syncer == nil {
		if len(parent.SplitChildren) == 0 {
			return out, nil
		}
		return out, errors.New("云效适配器未初始化")
	}
	cfg, _ := s.store.LoadSettings(ctx)

	// When adapter supports SUB discovery and parent is a Yunxiao requirement, discover any newly added SUB children too!
	canDiscoverSub := s.syncer.SupportsExistingSubWorkItems() &&
		(parent.Source == domain.SourceYunxiao || strings.TrimSpace(parent.ExternalID) != "") &&
		strings.TrimSpace(parent.ExternalID) != ""

	var fetchedSub sources.ExistingSplitChildrenResult
	var subFetched bool
	if canDiscoverSub {
		if res, fErr := s.syncer.FetchExistingSubWorkItems(ctx, cfg, *parent, nil); fErr == nil {
			fetchedSub = res
			subFetched = true
		} else if len(parent.SplitChildren) == 0 {
			return out, fErr
		}
	}

	if len(parent.SplitChildren) == 0 && (!subFetched || len(fetchedSub.Items) == 0) {
		return out, nil
	}

	// Collect any tracked Yunxiao children not covered by the SUB fetch (e.g. ASSOCIATED or manually bound items).
	coveredYX := make(map[string]bool, len(fetchedSub.Items))
	for _, it := range fetchedSub.Items {
		if id := strings.TrimSpace(it.ID); id != "" {
			coveredYX[id] = true
		}
	}
	var remainingChildren []domain.SplitChildRecord
	orgID := strings.TrimSpace(fetchedSub.OrgID)
	if orgID == "" {
		orgID = strings.TrimSpace(parent.SourceOrgID)
	}
	for _, ch := range parent.SplitChildren {
		yxID := strings.TrimSpace(ch.YunxiaoID)
		if yxID == "" {
			continue
		}
		if orgID == "" && strings.TrimSpace(ch.YunxiaoOrgID) != "" {
			orgID = strings.TrimSpace(ch.YunxiaoOrgID)
		}
		if !coveredYX[yxID] {
			remainingChildren = append(remainingChildren, ch)
		}
	}
	if orgID == "" {
		orgID = strings.TrimSpace(cfg.YunxiaoOrgID)
	}

	var statusUpdates map[string]sources.SplitChildStatusUpdate
	if len(remainingChildren) > 0 {
		statusUpdates = s.syncer.RefreshSplitChildrenStatuses(ctx, cfg, orgID, remainingChildren)
	}
	if (!subFetched || len(fetchedSub.Items) == 0) && len(statusUpdates) == 0 {
		if len(parent.SplitChildren) > 0 {
			hasYX := false
			for _, ch := range parent.SplitChildren {
				if strings.TrimSpace(ch.YunxiaoID) != "" {
					hasYX = true
					break
				}
			}
			if hasYX {
				return out, errors.New("未能从云效拉取到子单状态，请检查云效连接或权限")
			}
		}
		return out, nil
	}

	return s.mergeSyncedYunxiaoSplitChildren(ctx, parent, cfg, fetchedSub, statusUpdates, false)
}

var reSplitTitleBracketPrefix = regexp.MustCompile(`^\s*[【\[]([^】\]]{1,24})[】\]]`)

func inferSyncedSplitChildRoleAndOwner(item sources.YunxiaoSubWorkItem, cfg domain.AppSettings, curUID, curUName string) (role, roleLabel, ownerScope string) {
	ownerScope = "other"
	if curUID != "" && strings.TrimSpace(item.AssigneeID) != "" && strings.EqualFold(strings.TrimSpace(item.AssigneeID), strings.TrimSpace(curUID)) {
		ownerScope = "self"
	} else if curUName != "" && strings.TrimSpace(item.AssigneeName) != "" && strings.EqualFold(strings.TrimSpace(item.AssigneeName), strings.TrimSpace(curUName)) {
		ownerScope = "self"
	}

	adjustBackendByOwner := func(r string) string {
		if r == "backend_self" && ownerScope == "other" {
			for _, cr := range cfg.EffectiveSplitRoles() {
				if strings.EqualFold(cr.ID, "backend_other") {
					return cr.ID
				}
			}
			return "backend_other"
		}
		if r == "backend_other" && ownerScope == "self" {
			for _, cr := range cfg.EffectiveSplitRoles() {
				if strings.EqualFold(cr.ID, "backend_self") {
					return cr.ID
				}
			}
			return "backend_self"
		}
		return r
	}

	// 1. Explicit title bracket prefix (e.g. 【App】 / 【算法】 / 【服务端/后台】 / 【前端】 / 【测试】)
	title := strings.TrimSpace(item.Title)
	if m := reSplitTitleBracketPrefix.FindStringSubmatch(title); len(m) >= 2 {
		tag := strings.TrimSpace(m[1])
		lowTag := strings.ToLower(tag)
		switch {
		case strings.Contains(lowTag, "app") || strings.Contains(lowTag, "ios") || strings.Contains(lowTag, "android") || strings.Contains(lowTag, "客户端") || strings.Contains(lowTag, "移动"):
			role = "app"
		case strings.Contains(lowTag, "算法") || strings.Contains(lowTag, "algo") || strings.Contains(lowTag, "模型") || strings.Contains(lowTag, "视觉"):
			role = "algorithm"
		case strings.Contains(lowTag, "前端") || strings.Contains(lowTag, "web") || strings.Contains(lowTag, "h5") || strings.Contains(lowTag, "管理后台"):
			role = "frontend"
		case strings.Contains(lowTag, "测试") || strings.Contains(lowTag, "qa"):
			role = "qa"
		case strings.Contains(lowTag, "服务端") || strings.Contains(lowTag, "后端") || strings.Contains(lowTag, "后台") || strings.Contains(lowTag, "云侧"):
			role = adjustBackendByOwner("backend_self")
		default:
			role = adjustBackendByOwner(intelNormalizeSplitRoleWithCfg(tag, cfg))
		}
	}

	// 2. Remembered role-assignee mapping / member profiles
	if role == "" && (strings.TrimSpace(item.AssigneeID) != "" || strings.TrimSpace(item.AssigneeName) != "") {
		aID := strings.TrimSpace(item.AssigneeID)
		aName := strings.TrimSpace(item.AssigneeName)
		for rk, ra := range cfg.SplitRoleAssignees {
			if (aID != "" && strings.EqualFold(strings.TrimSpace(ra.ID), aID)) ||
				(aName != "" && strings.EqualFold(strings.TrimSpace(ra.Name), aName)) {
				role = adjustBackendByOwner(intelNormalizeSplitRoleWithCfg(rk, cfg))
				break
			}
		}
		if role == "" {
			for _, mp := range cfg.SplitMemberProfiles {
				if (aID != "" && strings.EqualFold(strings.TrimSpace(mp.ID), aID)) ||
					(aName != "" && strings.EqualFold(strings.TrimSpace(mp.Name), aName)) {
					if len(mp.Roles) > 0 {
						role = adjustBackendByOwner(intelNormalizeSplitRoleWithCfg(mp.Roles[0], cfg))
						break
					}
				}
			}
		}
	}

	// 3. Title keyword heuristics
	if role == "" {
		lowTitle := strings.ToLower(title)
		switch {
		case strings.Contains(lowTitle, "app") || strings.Contains(lowTitle, "ios") || strings.Contains(lowTitle, "android") || strings.Contains(lowTitle, "客户端"):
			role = "app"
		case strings.Contains(lowTitle, "算法") || strings.Contains(lowTitle, "推荐引擎") || strings.Contains(lowTitle, "大模型") || strings.Contains(lowTitle, "模型"):
			role = "algorithm"
		case strings.Contains(lowTitle, "前端") || strings.Contains(lowTitle, "web") || strings.Contains(lowTitle, "h5"):
			role = "frontend"
		case strings.Contains(lowTitle, "测试") || strings.Contains(lowTitle, "qa"):
			role = "qa"
		default:
			if ownerScope == "self" {
				role = intelDefaultSplitRoleID(cfg.EffectiveSplitRoles())
			} else {
				role = adjustBackendByOwner("backend_other")
			}
		}
	}

	role = intelNormalizeSplitRoleWithCfg(role, cfg)
	roleLabel = intelSplitRoleLabelWithCfg(role, cfg)
	return role, roleLabel, ownerScope
}

// SyncYunxiaoSplitChildren reads existing Yunxiao SUB children of parentTaskID (or explicitly specified
// Yunxiao work item IDs/serial numbers) and idempotently merges them into parent.SplitChildren.
// Strictly read-only on Yunxiao: never creates duplicate work items, preserves local role tuning on existing records,
// backfills LocalTaskID when a matching local task exists, persists via store.UpdateTask for cross-device sync,
// and triggers EvaluateSplitParentCompletion.
func (s *Scheduler) SyncYunxiaoSplitChildren(ctx context.Context, parentTaskID string, workItemIDs []string) (domain.SyncSplitChildrenResult, error) {
	return s.SyncYunxiaoSplitChildrenWithOptions(ctx, parentTaskID, workItemIDs, false)
}

// SyncYunxiaoSplitChildrenWithOptions extends SyncYunxiaoSplitChildren with enterTracking=true,
// moving non-running parent tasks (e.g. inbox/shelved/done) into split tracking ("拆分追踪中") once
// Yunxiao child work items are present, then evaluating completion to promote to review if all done.
func (s *Scheduler) SyncYunxiaoSplitChildrenWithOptions(ctx context.Context, parentTaskID string, workItemIDs []string, enterTracking bool) (domain.SyncSplitChildrenResult, error) {
	var out domain.SyncSplitChildrenResult
	parent, err := s.store.GetTask(ctx, strings.TrimSpace(parentTaskID))
	if err != nil {
		return out, err
	}
	if parent == nil {
		return out, errors.New("任务不存在")
	}
	if s.syncer == nil {
		return out, errors.New("云效适配器未初始化")
	}
	cfg, _ := s.store.LoadSettings(ctx)
	fetched, err := s.syncer.FetchExistingSubWorkItems(ctx, cfg, *parent, workItemIDs)
	if err != nil {
		return out, err
	}
	if len(fetched.Items) == 0 && !(enterTracking && len(parent.SplitChildren) > 0) {
		out.SplitChildren = parent.SplitChildren
		out.TotalCount = len(parent.SplitChildren)
		return out, nil
	}
	return s.mergeSyncedYunxiaoSplitChildren(ctx, parent, cfg, fetched, nil, true, enterTracking)
}

func (s *Scheduler) mergeSyncedYunxiaoSplitChildren(
	ctx context.Context,
	parent *domain.Task,
	cfg domain.AppSettings,
	fetched sources.ExistingSplitChildrenResult,
	extraStatusUpdates map[string]sources.SplitChildStatusUpdate,
	forceSyncClock bool,
	enterTracking ...bool,
) (domain.SyncSplitChildrenResult, error) {
	wantEnterTracking := len(enterTracking) > 0 && enterTracking[0]
	var out domain.SyncSplitChildrenResult
	allTasks, _ := s.store.ListTasksLight(ctx)
	localByExt := make(map[string]string, len(allTasks))
	localBySerial := make(map[string]string, len(allTasks))
	for _, tk := range allTasks {
		if tk.ID == parent.ID {
			continue
		}
		if ext := strings.TrimSpace(tk.ExternalID); ext != "" {
			localByExt[ext] = tk.ID
		}
		if tk.Source == domain.SourceYunxiao {
			for _, k := range sources.ExtractIssueKeys(tk.SourceLabel + " " + tk.Title) {
				if _, exists := localBySerial[strings.ToUpper(k)]; !exists {
					localBySerial[strings.ToUpper(k)] = tk.ID
				}
			}
		}
	}
	matchLocalTaskID := func(yxID, yxSerial string) string {
		if yxID != "" {
			if lid, ok := localByExt[yxID]; ok {
				return lid
			}
		}
		if yxSerial != "" {
			if lid, ok := localBySerial[strings.ToUpper(strings.TrimSpace(yxSerial))]; ok {
				return lid
			}
		}
		return ""
	}

	now := time.Now().UTC()
	addedCount := 0
	updatedCount := 0
	realChanged := false

	mutateFn := func(cur *domain.Task) (bool, error) {
		changed := false
		idxByYXID := make(map[string]int, len(cur.SplitChildren))
		idxBySerial := make(map[string]int, len(cur.SplitChildren))
		for i, ch := range cur.SplitChildren {
			if yid := strings.TrimSpace(ch.YunxiaoID); yid != "" {
				idxByYXID[yid] = i
			}
			if ser := strings.ToUpper(strings.TrimSpace(ch.YunxiaoSerial)); ser != "" {
				idxBySerial[ser] = i
			}
		}

		// 1. Merge fetched existing Yunxiao work items (idempotent by YunxiaoID / SerialNumber)
		for _, it := range fetched.Items {
			yid := strings.TrimSpace(it.ID)
			ser := strings.ToUpper(strings.TrimSpace(it.SerialNumber))
			if yid == "" {
				continue
			}
			existingIdx, found := idxByYXID[yid]
			if !found && ser != "" {
				existingIdx, found = idxBySerial[ser]
			}
			matchedLocal := matchLocalTaskID(yid, ser)

			if found {
				ch := &cur.SplitChildren[existingIdx]
				itemChanged := false
				if ch.YunxiaoID == "" {
					ch.YunxiaoID = yid
					itemChanged = true
				}
				if ser != "" && ch.YunxiaoSerial != ser {
					ch.YunxiaoSerial = ser
					itemChanged = true
				}
				if it.Status != "" && ch.YunxiaoStatus != it.Status {
					ch.YunxiaoStatus = it.Status
					itemChanged = true
				}
				if it.AssigneeName != "" && ch.AssigneeName != it.AssigneeName {
					ch.AssigneeName = it.AssigneeName
					itemChanged = true
				}
				if it.AssigneeID != "" && ch.AssigneeID != it.AssigneeID {
					ch.AssigneeID = it.AssigneeID
					itemChanged = true
				}
				if it.SprintID != "" && ch.SprintID != it.SprintID {
					ch.SprintID = it.SprintID
					itemChanged = true
				}
				if it.SprintName != "" && ch.SprintName != it.SprintName {
					ch.SprintName = it.SprintName
					itemChanged = true
				}
				if ch.YunxiaoURL == "" && it.URL != "" {
					ch.YunxiaoURL = it.URL
					itemChanged = true
				}
				if ch.YunxiaoOrgID == "" && it.OrgID != "" {
					ch.YunxiaoOrgID = it.OrgID
					itemChanged = true
				}
				if ch.YunxiaoProjectID == "" && it.ProjectID != "" {
					ch.YunxiaoProjectID = it.ProjectID
					itemChanged = true
				}
				if ch.WorkitemCategory == "" && it.Category != "" {
					ch.WorkitemCategory = it.Category
					itemChanged = true
				}
				if ch.WorkitemTypeID == "" && it.WorkitemTypeID != "" {
					ch.WorkitemTypeID = it.WorkitemTypeID
					itemChanged = true
				}
				if ch.WorkitemTypeName == "" && it.WorkitemTypeName != "" {
					ch.WorkitemTypeName = it.WorkitemTypeName
					itemChanged = true
				}
				if ch.LocalTaskID == "" && matchedLocal != "" {
					ch.LocalTaskID = matchedLocal
					itemChanged = true
				}
				if ch.SyncError != "" {
					ch.SyncError = ""
					itemChanged = true
				}
				// Refresh ownerScope if assignee changed and we know current user, WITHOUT overwriting local Role/RoleLabel!
				if fetched.CurrentUserID != "" || fetched.CurrentUserName != "" {
					_, _, inferredOwner := inferSyncedSplitChildRoleAndOwner(it, cfg, fetched.CurrentUserID, fetched.CurrentUserName)
					if inferredOwner != "" && ch.OwnerScope != inferredOwner {
						ch.OwnerScope = inferredOwner
						itemChanged = true
					}
				}
				tCopy := now
				ch.StatusUpdatedAt = &tCopy
				if itemChanged {
					realChanged = true
					changed = true
				} else if !forceSyncClock {
					changed = true
				}
				updatedCount++
				continue
			}

			role, roleLabel, ownerScope := inferSyncedSplitChildRoleAndOwner(it, cfg, fetched.CurrentUserID, fetched.CurrentUserName)
			createdAt := it.CreatedAt
			if createdAt.IsZero() {
				createdAt = now
			}
			tCopy := now
			rec := domain.SplitChildRecord{
				ID:               "sc_" + uuid.NewString()[:8],
				Title:            it.Title,
				Role:             role,
				RoleLabel:        roleLabel,
				Description:      intelTruncateRunes(it.Description, 1200),
				OwnerScope:       ownerScope,
				AssigneeID:       it.AssigneeID,
				AssigneeName:     it.AssigneeName,
				WorkitemCategory: intelFallbackStr(it.Category, "Task"),
				WorkitemTypeID:   it.WorkitemTypeID,
				WorkitemTypeName: it.WorkitemTypeName,
				SprintID:         it.SprintID,
				SprintName:       it.SprintName,
				YunxiaoOrgID:     intelFallbackStr(intelFallbackStr(it.OrgID, fetched.OrgID), cur.SourceOrgID),
				YunxiaoProjectID: intelFallbackStr(it.ProjectID, cur.SourceProjectID),
				YunxiaoID:        yid,
				YunxiaoSerial:    ser,
				YunxiaoURL:       it.URL,
				YunxiaoStatus:    it.Status,
				RelationType:     intelFallbackStr(it.RelationType, "PARENT_CHILD"),
				LocalTaskID:      matchedLocal,
				CreatedAt:        createdAt,
				StatusUpdatedAt:  &tCopy,
			}
			cur.SplitChildren = append(cur.SplitChildren, rec)
			newIdx := len(cur.SplitChildren) - 1
			idxByYXID[yid] = newIdx
			if ser != "" {
				idxBySerial[ser] = newIdx
			}
			addedCount++
			realChanged = true
			changed = true
		}

		// 2. Apply any extra status updates (for tracked non-SUB children or mock adapters)
		for i := range cur.SplitChildren {
			ch := &cur.SplitChildren[i]
			upd, ok := extraStatusUpdates[strings.TrimSpace(ch.YunxiaoID)]
			if !ok {
				continue
			}
			itemChanged := false
			if upd.SerialNumber != "" && upd.SerialNumber != ch.YunxiaoSerial {
				ch.YunxiaoSerial = upd.SerialNumber
				itemChanged = true
			}
			if upd.Status != "" && upd.Status != ch.YunxiaoStatus {
				ch.YunxiaoStatus = upd.Status
				itemChanged = true
			}
			if upd.AssigneeName != "" && upd.AssigneeName != ch.AssigneeName {
				ch.AssigneeName = upd.AssigneeName
				itemChanged = true
			}
			if upd.AssigneeID != "" && upd.AssigneeID != ch.AssigneeID {
				ch.AssigneeID = upd.AssigneeID
				itemChanged = true
			}
			if upd.SprintID != "" && upd.SprintID != ch.SprintID {
				ch.SprintID = upd.SprintID
				itemChanged = true
			}
			if upd.SprintName != "" && upd.SprintName != ch.SprintName {
				ch.SprintName = upd.SprintName
				itemChanged = true
			}
			tCopy := now
			ch.StatusUpdatedAt = &tCopy
			if itemChanged {
				realChanged = true
			}
			changed = true
			updatedCount++
		}

		// 3. Resolve DEPEND_ON relations among sibling Yunxiao split children
		if len(fetched.Items) > 0 {
			for _, it := range fetched.Items {
				if len(it.DependsOnYXIDs) == 0 {
					continue
				}
				curIdx, ok := idxByYXID[strings.TrimSpace(it.ID)]
				if !ok {
					continue
				}
				ch := &cur.SplitChildren[curIdx]
				existingDepIDs := make(map[string]bool, len(ch.DependsOnChildIDs))
				for _, did := range ch.DependsOnChildIDs {
					existingDepIDs[did] = true
				}
				for _, depYX := range it.DependsOnYXIDs {
					predIdx, predOK := idxByYXID[strings.TrimSpace(depYX)]
					if !predOK || predIdx == curIdx {
						continue
					}
					pred := cur.SplitChildren[predIdx]
					if existingDepIDs[pred.ID] {
						continue
					}
					existingDepIDs[pred.ID] = true
					ch.DependsOnChildIDs = append(ch.DependsOnChildIDs, pred.ID)
					depLbl := pred.Title
					if pred.YunxiaoSerial != "" {
						depLbl = pred.YunxiaoSerial + " " + depLbl
					}
					if pred.RoleLabel != "" {
						depLbl = "[" + pred.RoleLabel + "] " + depLbl
					}
					ch.DependsOnLabels = append(ch.DependsOnLabels, depLbl)
					realChanged = true
					changed = true
				}
			}
		}

		if addedCount > 0 {
			if cur.SplitReviewed {
				cur.SplitReviewed = false
				cur.SplitReviewNote = ""
			}
			if cur.Status == domain.StatusInbox && !hasParentAgentWork(cur) && strings.TrimSpace(cur.Phase) == "" {
				cur.Phase = "拆分追踪中"
			}
		}
		if wantEnterTracking && len(cur.SplitChildren) > 0 {
			if cur.SplitReviewed {
				cur.SplitReviewed = false
				cur.SplitReviewNote = ""
				changed = true
				realChanged = true
			}
			switch cur.Status {
			case domain.StatusShelved, domain.StatusDone, domain.StatusCancelled, domain.StatusFailed, domain.StatusArchived:
				cur.Status = domain.StatusInbox
				cur.ManuallyArchived = false
				cur.CompletedAt = nil
				cur.ShelvedUntil = nil
				cur.ShelvedFrom = ""
				cur.HandedOffTo = ""
				cur.HandedOffToID = ""
				cur.HandedOffAt = nil
				cur.SplitReadyPrompted = false
				cur.Phase = "拆分追踪中"
				changed = true
				realChanged = true
			case domain.StatusInbox:
				if strings.TrimSpace(cur.Phase) == "" {
					cur.Phase = "拆分追踪中"
					changed = true
					realChanged = true
				}
			}
		}
		return changed, nil
	}

	var updatedTask *domain.Task
	var err error
	if forceSyncClock || len(fetched.Items) > 0 {
		// Use normal store.UpdateTask so cross-device sync clock & OpLog record new/changed splitChildren!
		updatedTask, err = s.store.UpdateTask(ctx, parent.ID, mutateFn)
	} else {
		updatedTask, err = s.store.UpdateTaskQuiet(ctx, parent.ID, mutateFn)
	}
	if err != nil {
		return out, err
	}
	if addedCount > 0 || (wantEnterTracking && updatedTask != nil && len(updatedTask.SplitChildren) > 0) {
		// Parent now tracks real Yunxiao children: clear any stale unapplied AI split job so no ghost "待审" badge lingers.
		s.DismissSplitJob(parent.ID)
	}

	s.EvaluateSplitParentCompletion(ctx, parent.ID)
	if addedCount > 0 || realChanged {
		s.refreshTrayBadge(ctx)
	}
	s.emit("state:changed", nil)

	finalChildren := parent.SplitChildren
	if latest, gErr := s.store.GetTask(ctx, parent.ID); gErr == nil && latest != nil {
		finalChildren = latest.SplitChildren
	} else if updatedTask != nil {
		finalChildren = updatedTask.SplitChildren
	}
	out.SplitChildren = finalChildren
	out.AddedCount = addedCount
	out.UpdatedCount = updatedCount
	out.TotalCount = len(finalChildren)
	return out, nil
}

// isSplitChildDoneStatus reports whether a Yunxiao/local child status string represents completion/closure.
func isSplitChildDoneStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		return false
	}
	for _, kw := range []string{"完成", "已修复", "已关闭", "已取消", "已拒绝", "暂不修复", "无需修复", "已放弃", "已删除", "done", "closed", "resolved", "fixed", "completed", "cancelled", "deleted"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// isPureSplitParentTask reports whether a task is a split parent requirement that has never been
// executed directly by an AI agent (so its StatusReview placement came purely from split tracking).
func isPureSplitParentTask(t *domain.Task) bool {
	if t == nil || len(t.SplitChildren) == 0 {
		return false
	}
	return !hasParentAgentWork(t)
}

func hasParentAgentWork(t *domain.Task) bool {
	if t == nil {
		return false
	}
	return strings.TrimSpace(string(t.StationID)) != "" ||
		strings.TrimSpace(t.Summary) != "" ||
		strings.TrimSpace(t.SessionID) != "" ||
		strings.TrimSpace(t.OrcaSessionID) != "" ||
		strings.TrimSpace(t.OrcaResumeCmd) != "" ||
		len(t.Files) > 0 ||
		len(t.Subtasks) > 0
}

func isSplitChildRecordDone(ch domain.SplitChildRecord, byID, byExt map[string]domain.Task) bool {
	if strings.TrimSpace(ch.SyncError) != "" && strings.TrimSpace(ch.YunxiaoID) == "" && strings.TrimSpace(ch.LocalTaskID) == "" {
		return false
	}
	yxStatus := strings.TrimSpace(ch.YunxiaoStatus)
	if isSplitChildDoneStatus(yxStatus) {
		return true
	}
	var linked *domain.Task
	if lid := strings.TrimSpace(ch.LocalTaskID); lid != "" {
		if lt, ok := byID[lid]; ok {
			linked = &lt
		}
	}
	if linked == nil {
		if yid := strings.TrimSpace(ch.YunxiaoID); yid != "" {
			if lt, ok := byExt[yid]; ok {
				linked = &lt
			}
		}
	}
	if linked == nil {
		return false
	}
	// If Yunxiao live status was refreshed strictly after local completion and explicitly reports a non-done status
	// (e.g. reopened in Yunxiao), prefer the fresher authoritative Yunxiao status.
	if strings.TrimSpace(ch.YunxiaoID) != "" && yxStatus != "" && ch.StatusUpdatedAt != nil && linked.CompletedAt != nil && ch.StatusUpdatedAt.After(*linked.CompletedAt) {
		return false
	}
	return linked.Status == domain.StatusDone || linked.Status == domain.StatusCancelled ||
		(linked.Status == domain.StatusArchived && linked.CompletedAt != nil) ||
		isSplitChildDoneStatus(linked.SourceStatus)
}

// EvaluateSplitParentCompletion inspects all tracked split children of a parent requirement.
// When all children are done and the parent is still in StatusInbox (and hasn't already been prompted for this cycle),
// it promotes the parent into StatusReview ("待验收") and emits a non-blocking split:parent_ready notification.
// Conversely, if a pure split-parent in StatusReview drops back to incomplete (e.g. a Yunxiao child was reopened
// from "已完成" back to "处理中", or a new unfinished child was split out), it demotes the parent back to StatusInbox ("拆分追踪中").
func (s *Scheduler) EvaluateSplitParentCompletion(ctx context.Context, parentTaskID string) (bool, int, int) {
	parentTaskID = strings.TrimSpace(parentTaskID)
	if parentTaskID == "" {
		return false, 0, 0
	}
	parent, err := s.store.GetTask(ctx, parentTaskID)
	if err != nil || parent == nil || len(parent.SplitChildren) == 0 {
		return false, 0, 0
	}
	allTasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return false, 0, len(parent.SplitChildren)
	}
	byID := make(map[string]domain.Task, len(allTasks))
	byExt := make(map[string]domain.Task, len(allTasks))
	for _, tk := range allTasks {
		byID[tk.ID] = tk
		if ext := strings.TrimSpace(tk.ExternalID); ext != "" {
			byExt[ext] = tk
		}
	}

	total := len(parent.SplitChildren)
	doneCnt := 0
	unfinishedLabels := make([]string, 0, 3)
	for _, ch := range parent.SplitChildren {
		if isSplitChildRecordDone(ch, byID, byExt) {
			doneCnt++
			continue
		}
		if len(unfinishedLabels) < 3 {
			lbl := strings.TrimSpace(ch.YunxiaoSerial)
			if lbl == "" {
				lbl = strings.TrimSpace(ch.Title)
			}
			st := strings.TrimSpace(ch.YunxiaoStatus)
			if st == "" && strings.TrimSpace(ch.SyncError) != "" {
				st = "建单失败"
			}
			if lbl != "" {
				if st != "" {
					unfinishedLabels = append(unfinishedLabels, lbl+" "+st)
				} else {
					unfinishedLabels = append(unfinishedLabels, lbl)
				}
			}
		}
	}

	allDone := total > 0 && doneCnt == total
	if !allDone {
		needDemote := parent.Status == domain.StatusReview && isPureSplitParentTask(parent)
		if parent.SplitReadyPrompted || needDemote {
			demoted := false
			_, _ = s.store.UpdateTask(ctx, parent.ID, func(cur *domain.Task) (bool, error) {
				changed := false
				if cur.SplitReadyPrompted {
					cur.SplitReadyPrompted = false
					changed = true
				}
				if cur.Status == domain.StatusReview && isPureSplitParentTask(cur) {
					cur.Status = domain.StatusInbox
					cur.Phase = "拆分追踪中"
					demoted = true
					changed = true
				}
				return changed, nil
			})
			if demoted {
				detail := ""
				if len(unfinishedLabels) > 0 {
					detail = "，未完成：" + strings.Join(unfinishedLabels, "、")
				}
				_, _ = s.store.AppendStep(ctx, domain.StepEvent{
					TaskID: parent.ID,
					RunID:  "split_reverted",
					Kind:   "SYSTEM",
					Title:  fmt.Sprintf("检测到拆分子单未全部完成（当前 %d/%d%s），已自动退回「拆分追踪」继续跟踪。", doneCnt, total, detail),
				})
				s.refreshTrayBadge(ctx)
				s.emit("state:changed", nil)
			}
		}
		return false, doneCnt, total
	}

	if parent.Status != domain.StatusInbox || parent.SplitReadyPrompted {
		return false, doneCnt, total
	}

	var promotedTitle string
	promoted := false
	_, _ = s.store.UpdateTask(ctx, parent.ID, func(cur *domain.Task) (bool, error) {
		if cur.Status != domain.StatusInbox || cur.SplitReadyPrompted || len(cur.SplitChildren) == 0 {
			return false, nil
		}
		cur.Status = domain.StatusReview
		cur.Phase = "待验收"
		cur.SplitReadyPrompted = true
		promotedTitle = cur.Title
		promoted = true
		return true, nil
	})
	if promoted {
		_, _ = s.store.AppendStep(ctx, domain.StepEvent{
			TaskID: parent.ID,
			RunID:  "split_ready",
			Kind:   "SYSTEM",
			Title:  fmt.Sprintf("已拆分的全部 %d 条子单均已完成，已自动移至「待验收」，核对联调结果后可直接一键完结父需求。", total),
		})
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		s.emit("split:parent_ready", map[string]any{
			"taskId": parent.ID,
			"title":  promotedTitle,
			"total":  total,
		})
	}
	return promoted, doneCnt, total
}

// RefreshTrackedSplitParents refreshes Yunxiao child statuses for open split parent requirements
// (throttled to 90s per parent unless force=true) and promotes any parent whose children are all completed.
func (s *Scheduler) RefreshTrackedSplitParents(ctx context.Context, force bool) (int, int) {
	if s.syncer == nil {
		return 0, 0
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil || len(tasks) == 0 {
		return 0, 0
	}
	cfg, _ := s.store.LoadSettings(ctx)
	now := time.Now().UTC()
	refreshedParents := 0
	promotedParents := 0
	const maxPerCycle = 8
	for _, t := range tasks {
		if ctx.Err() != nil {
			break
		}
		if t.Status != domain.StatusInbox && t.Status != domain.StatusReview && t.Status != domain.StatusShelved {
			continue
		}
		if len(t.SplitChildren) == 0 {
			continue
		}
		hasYX := false
		newestTouch := time.Time{}
		for _, ch := range t.SplitChildren {
			if strings.TrimSpace(ch.YunxiaoID) != "" {
				hasYX = true
			}
			if ch.StatusUpdatedAt != nil && ch.StatusUpdatedAt.After(newestTouch) {
				newestTouch = *ch.StatusUpdatedAt
			}
		}
		if hasYX && (force || newestTouch.IsZero() || now.Sub(newestTouch) >= 90*time.Second) {
			if refreshedParents >= maxPerCycle && !force {
				continue
			}
			orgID := strings.TrimSpace(t.SourceOrgID)
			if orgID == "" {
				for _, ch := range t.SplitChildren {
					if strings.TrimSpace(ch.YunxiaoOrgID) != "" {
						orgID = strings.TrimSpace(ch.YunxiaoOrgID)
						break
					}
				}
			}
			if orgID == "" {
				orgID = strings.TrimSpace(cfg.YunxiaoOrgID)
			}
			tCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			updates := s.syncer.RefreshSplitChildrenStatuses(tCtx, cfg, orgID, t.SplitChildren)
			cancel()
			if len(updates) > 0 {
				parentChanged := false
				_, _ = s.store.UpdateTaskQuiet(ctx, t.ID, func(cur *domain.Task) (bool, error) {
					changed := false
					realFieldChanged := false
					for i := range cur.SplitChildren {
						ch := &cur.SplitChildren[i]
						upd, ok := updates[strings.TrimSpace(ch.YunxiaoID)]
						if !ok {
							continue
						}
						childChanged := false
						if upd.SerialNumber != "" && upd.SerialNumber != ch.YunxiaoSerial {
							ch.YunxiaoSerial = upd.SerialNumber
							childChanged = true
						}
						if upd.Status != "" && upd.Status != ch.YunxiaoStatus {
							ch.YunxiaoStatus = upd.Status
							childChanged = true
						}
						if upd.AssigneeName != "" && upd.AssigneeName != ch.AssigneeName {
							ch.AssigneeName = upd.AssigneeName
							childChanged = true
						}
						if upd.AssigneeID != "" && upd.AssigneeID != ch.AssigneeID {
							ch.AssigneeID = upd.AssigneeID
							childChanged = true
						}
						if childChanged {
							tc := now
							ch.StatusUpdatedAt = &tc
							changed = true
							realFieldChanged = true
						} else {
							// Stamp StatusUpdatedAt so the 90s throttle resets even when statuses are unchanged.
							tc := now
							ch.StatusUpdatedAt = &tc
							changed = true
						}
					}
					if realFieldChanged {
						cur.UpdatedAt = now
						parentChanged = true
					}
					return changed, nil
				})
				if parentChanged {
					refreshedParents++
				}
			}
		}
		if prom, _, _ := s.EvaluateSplitParentCompletion(ctx, t.ID); prom {
			promotedParents++
		}
	}
	if refreshedParents > 0 && promotedParents == 0 {
		s.emit("state:changed", nil)
	}
	return refreshedParents, promotedParents
}

// notifySplitParentsOnChildDone updates any open split parent referencing the completed child task
// and immediately evaluates whether all children of that parent are now complete.
func (s *Scheduler) notifySplitParentsOnChildDone(ctx context.Context, childTaskID, childExtID, childStatus string) {
	childTaskID = strings.TrimSpace(childTaskID)
	childExtID = strings.TrimSpace(childExtID)
	if childTaskID == "" && childExtID == "" {
		return
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	doneLbl := strings.TrimSpace(childStatus)
	if !isSplitChildDoneStatus(doneLbl) {
		doneLbl = "已完成"
	}
	now := time.Now().UTC()
	for _, t := range tasks {
		if t.ID == childTaskID || len(t.SplitChildren) == 0 {
			continue
		}
		if t.Status != domain.StatusInbox && t.Status != domain.StatusReview && t.Status != domain.StatusShelved {
			continue
		}
		matched := false
		for _, ch := range t.SplitChildren {
			if (childTaskID != "" && strings.TrimSpace(ch.LocalTaskID) == childTaskID) ||
				(childExtID != "" && strings.TrimSpace(ch.YunxiaoID) == childExtID) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			changed := false
			for i := range cur.SplitChildren {
				ch := &cur.SplitChildren[i]
				if (childTaskID != "" && strings.TrimSpace(ch.LocalTaskID) == childTaskID) ||
					(childExtID != "" && strings.TrimSpace(ch.YunxiaoID) == childExtID) {
					if ch.YunxiaoStatus != doneLbl {
						ch.YunxiaoStatus = doneLbl
						tc := now
						ch.StatusUpdatedAt = &tc
						changed = true
					}
				}
			}
			return changed, nil
		})
		s.EvaluateSplitParentCompletion(ctx, t.ID)
	}
}

// notifySplitParentsOnChildReopened updates any open split parent referencing a reopened child task
// and re-evaluates whether the parent should move back from StatusReview to split tracking.
func (s *Scheduler) notifySplitParentsOnChildReopened(ctx context.Context, childTaskID, childExtID, childStatus string) {
	childTaskID = strings.TrimSpace(childTaskID)
	childExtID = strings.TrimSpace(childExtID)
	if childTaskID == "" && childExtID == "" {
		return
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	nextLbl := strings.TrimSpace(childStatus)
	if nextLbl == "" || isSplitChildDoneStatus(nextLbl) {
		nextLbl = "处理中"
	}
	now := time.Now().UTC()
	for _, t := range tasks {
		if t.ID == childTaskID || len(t.SplitChildren) == 0 {
			continue
		}
		if t.Status != domain.StatusInbox && t.Status != domain.StatusReview && t.Status != domain.StatusShelved {
			continue
		}
		matched := false
		for _, ch := range t.SplitChildren {
			if (childTaskID != "" && strings.TrimSpace(ch.LocalTaskID) == childTaskID) ||
				(childExtID != "" && strings.TrimSpace(ch.YunxiaoID) == childExtID) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			changed := false
			for i := range cur.SplitChildren {
				ch := &cur.SplitChildren[i]
				if (childTaskID != "" && strings.TrimSpace(ch.LocalTaskID) == childTaskID) ||
					(childExtID != "" && strings.TrimSpace(ch.YunxiaoID) == childExtID) {
					if isSplitChildDoneStatus(ch.YunxiaoStatus) || strings.TrimSpace(ch.YunxiaoStatus) == "" {
						ch.YunxiaoStatus = nextLbl
						tc := now
						ch.StatusUpdatedAt = &tc
						changed = true
					}
				}
			}
			return changed, nil
		})
		s.EvaluateSplitParentCompletion(ctx, t.ID)
	}
}

// RetrySplitChildYunxiao retries creating a failed Yunxiao child work item without duplicating sibling subtasks,
// guarded by splitRetryInFlight against concurrent double-clicks, performing parent CAS before re-binding LocalTaskID.
func (s *Scheduler) RetrySplitChildYunxiao(ctx context.Context, parentTaskID, childID string) (domain.SplitChildRecord, error) {
	pid := strings.TrimSpace(parentTaskID)
	cid := strings.TrimSpace(childID)
	inFlightKey := pid + ":" + cid
	if _, loaded := s.splitRetryInFlight.LoadOrStore(inFlightKey, struct{}{}); loaded {
		return domain.SplitChildRecord{}, errors.New("该子单正在重试建单中，请勿重复点击")
	}
	defer s.splitRetryInFlight.Delete(inFlightKey)

	parent, err := s.store.GetTask(ctx, pid)
	if err != nil {
		return domain.SplitChildRecord{}, err
	}
	if parent == nil {
		return domain.SplitChildRecord{}, errors.New("父任务不存在")
	}
	if s.syncer == nil {
		return domain.SplitChildRecord{}, errors.New("云效适配器未初始化")
	}
	var targetIdx = -1
	for i := range parent.SplitChildren {
		if parent.SplitChildren[i].ID == cid {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return domain.SplitChildRecord{}, errors.New("未找到对应的拆分子单记录")
	}
	ch := parent.SplitChildren[targetIdx]
	if ch.YunxiaoID != "" {
		return ch, nil
	}
	cfg, _ := s.store.LoadSettings(ctx)
	parentSyncKey := store.ComputeTaskSyncKey(*parent)
	normRole := intelNormalizeSplitRoleWithCfg(ch.Role, cfg)
	normTitle := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(ch.Title)), " "))
	retryWBKey := fmt.Sprintf("split_child:%s:%s:%s", parentSyncKey, normRole, syncShortHash(normTitle))
	if coord := s.activeSyncCoord(); coord != nil {
		tok, won, lErr := coord.AcquireLease(ctx, "split:"+parentSyncKey, parent.ID+":retry:"+ch.ID, 60*time.Second)
		if !won || lErr != nil {
			return domain.SplitChildRecord{}, errors.New("其他主机正在重试创建该云效子单，请稍候")
		}
		if tok != nil {
			defer func() {
				rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer rCancel()
				_ = coord.ReleaseLease(rCtx, tok)
			}()
		}
		if has, _ := s.store.HasWritebackKey(ctx, retryWBKey); has {
			return ch, nil
		}
	}
	yxDesc := intelResolveYunxiaoSubtaskDescription(*parent, domain.SubtaskSplitItem{
		Title:              ch.Title,
		Description:        ch.Description,
		Acceptance:         ch.Acceptance,
		YunxiaoDescription: ch.YunxiaoDescription,
		Role:               ch.Role,
		RoleLabel:          ch.RoleLabel,
		ServiceName:        ch.ServiceName,
		Rationale:          ch.Rationale,
		WorkitemCategory:   ch.WorkitemCategory,
	})
	createdYX, yxErr := s.syncer.CreateLinkedSubWorkItem(ctx, cfg, *parent, sources.CreateLinkedWorkItemRequest{
		ProjectID:        strings.TrimSpace(ch.YunxiaoProjectID),
		Title:            ch.Title,
		Description:      yxDesc,
		AssigneeID:       ch.AssigneeID,
		AssigneeName:     ch.AssigneeName,
		WorkitemCategory: intelFallbackStr(ch.WorkitemCategory, "Task"),
		WorkitemTypeID:   ch.WorkitemTypeID,
		SprintID:         strings.TrimSpace(ch.SprintID),
		VersionIDs:       append([]string(nil), ch.VersionIDs...),
		ParticipantIDs:   append([]string(nil), ch.ParticipantIDs...),
		TrackerIDs:       append([]string(nil), ch.TrackerIDs...),
		VerifierID:       strings.TrimSpace(ch.VerifierID),
		Attachments:      append([]domain.SplitRefFile(nil), ch.Attachments...),
	})
	if yxErr != nil {
		_, _ = s.store.UpdateTask(ctx, parent.ID, func(cur *domain.Task) (bool, error) {
			for i := range cur.SplitChildren {
				if cur.SplitChildren[i].ID == ch.ID && cur.SplitChildren[i].YunxiaoID == "" {
					cur.SplitChildren[i].SyncError = yxErr.Error()
					return true, nil
				}
			}
			return false, nil
		})
		return domain.SplitChildRecord{}, yxErr
	}
	if s.activeSyncCoord() != nil && strings.TrimSpace(createdYX.WorkitemID) != "" {
		_ = s.store.RecordWritebackSuccess(ctx, retryWBKey, parent.ID, domain.SourceYunxiao, createdYX.WorkitemID, strings.TrimSpace(ch.Title))
	}
	now := time.Now().UTC()
	orgID := intelFallbackStr(createdYX.OrgID, intelFallbackStr(parent.SourceOrgID, cfg.YunxiaoOrgID))
	ch.YunxiaoOrgID = orgID
	ch.YunxiaoProjectID = intelFallbackStr(createdYX.ProjectID, ch.YunxiaoProjectID)
	ch.YunxiaoID = createdYX.WorkitemID
	ch.YunxiaoSerial = createdYX.SerialNumber
	ch.YunxiaoURL = createdYX.URL
	ch.YunxiaoStatus = intelFallbackStr(createdYX.Status, "待处理")
	ch.WorkitemCategory = intelFallbackStr(createdYX.WorkitemCategory, ch.WorkitemCategory)
	ch.WorkitemTypeID = intelFallbackStr(createdYX.WorkitemTypeID, ch.WorkitemTypeID)
	if createdYX.WorkitemTypeName != "" && (ch.WorkitemTypeName == "" || (createdYX.WorkitemTypeName != "需求" && createdYX.WorkitemTypeName != "任务" && createdYX.WorkitemTypeName != "缺陷")) {
		ch.WorkitemTypeName = createdYX.WorkitemTypeName
	}
	ch.RelationType = createdYX.RelationType
	if createdYX.AssignedToID != "" && (ch.AssigneeID == "" || !sources.IsLikelyYunxiaoAccountID(ch.AssigneeID)) {
		ch.AssigneeID = createdYX.AssignedToID
	}
	if createdYX.AssignedToName != "" && ch.AssigneeName == "" {
		ch.AssigneeName = createdYX.AssignedToName
	}
	ch.SyncError = ""
	ch.StatusUpdatedAt = &now

	// Perform CAS on parent.SplitChildren BEFORE re-binding LocalTaskID so a losing race can never split-brain LocalTaskID!
	wonCAS := false
	var latestChildren []domain.SplitChildRecord
	_, _ = s.store.UpdateTask(ctx, parent.ID, func(cur *domain.Task) (bool, error) {
		for i := range cur.SplitChildren {
			if cur.SplitChildren[i].ID == ch.ID {
				if cur.SplitChildren[i].YunxiaoID != "" {
					ch = cur.SplitChildren[i]
					return false, nil
				}
				cur.SplitChildren[i] = ch
				latestChildren = append([]domain.SplitChildRecord(nil), cur.SplitChildren...)
				wonCAS = true
				return true, nil
			}
		}
		return false, nil
	})
	if !wonCAS {
		return ch, nil
	}

	// Wire BOTH forward (ch -> dep) and reverse (sibling -> ch) DEPEND_ON relations on Yunxiao using latest CAS snapshot!
	for _, depID := range ch.DependsOnChildIDs {
		for _, sib := range latestChildren {
			if sib.ID == depID && sib.YunxiaoID != "" {
				_ = s.syncer.LinkWorkItemDependency(ctx, cfg, orgID, ch.YunxiaoID, sib.YunxiaoID)
			}
		}
	}
	for _, sib := range latestChildren {
		if sib.ID == ch.ID || sib.YunxiaoID == "" {
			continue
		}
		for _, sibDep := range sib.DependsOnChildIDs {
			if sibDep == ch.ID {
				_ = s.syncer.LinkWorkItemDependency(ctx, cfg, orgID, sib.YunxiaoID, ch.YunxiaoID)
				break
			}
		}
	}

	// Re-bind linked local inbox task to the newly created Yunxiao work item so next sync never duplicates it!
	if strings.TrimSpace(ch.LocalTaskID) != "" {
		_, _ = s.store.UpdateTask(ctx, strings.TrimSpace(ch.LocalTaskID), func(lt *domain.Task) (bool, error) {
			lt.Source = domain.SourceYunxiao
			lt.ExternalID = createdYX.WorkitemID
			lt.SourceOrgID = orgID
			lt.SourceProjectID = intelFallbackStr(createdYX.ProjectID, lt.SourceProjectID)
			lt.SourceProject = intelFallbackStr(createdYX.ProjectName, lt.SourceProject)
			lt.SourceURL = createdYX.URL
			lt.SourceStatus = intelFallbackStr(createdYX.Status, "待处理")
			lt.SourceWorkItemTypeID = intelFallbackStr(createdYX.WorkitemTypeID, lt.SourceWorkItemTypeID)
			if createdYX.SerialNumber != "" {
				lt.SourceLabel = "云效 · " + createdYX.SerialNumber
			} else {
				lt.SourceLabel = "云效 · 拆分子单"
			}
			lt.IsCodeTask = true
			return true, nil
		})
	}

	s.emit("state:changed", nil)
	return ch, nil
}

// RemoveSplitChild removes a dismissed or obsolete SplitChildRecord from the parent requirement's tracking list.
func (s *Scheduler) RemoveSplitChild(ctx context.Context, parentTaskID, childID string) ([]domain.SplitChildRecord, error) {
	cid := strings.TrimSpace(childID)
	if cid == "" {
		return nil, errors.New("缺少子单记录 ID")
	}
	var removedRec domain.SplitChildRecord
	updated, err := s.store.UpdateTask(ctx, strings.TrimSpace(parentTaskID), func(cur *domain.Task) (bool, error) {
		next := make([]domain.SplitChildRecord, 0, len(cur.SplitChildren))
		removed := false
		for _, ch := range cur.SplitChildren {
			if ch.ID == cid {
				removedRec = ch
				removed = true
				continue
			}
			next = append(next, ch)
		}
		if !removed {
			return false, nil
		}
		cur.SplitChildren = next
		if len(next) == 0 && cur.SplitReadyPrompted {
			cur.SplitReadyPrompted = false
			if cur.Status == domain.StatusReview && !hasParentAgentWork(cur) {
				cur.Status = domain.StatusInbox
				cur.Phase = "待派发"
			}
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	// Clear the removed child's writeback idempotency key so re-splitting the same subtask is not permanently blocked.
	if updated != nil && strings.TrimSpace(removedRec.Title) != "" && s.store != nil {
		cfg, _ := s.store.LoadSettings(ctx)
		parentSyncKey := strings.TrimSpace(updated.ExternalID)
		if parentSyncKey == "" {
			parentSyncKey = updated.ID
		}
		normRole := intelNormalizeSplitRoleWithCfg(removedRec.Role, cfg)
		normTitle := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(removedRec.Title)), " "))
		wbKey := fmt.Sprintf("split_child:%s:%s:%s", parentSyncKey, normRole, syncShortHash(normTitle))
		_ = s.store.DeleteWritebackKey(ctx, updated.ID, wbKey)
	}
	// If the removed record was a pure local split child (no Yunxiao work item), detach its "父需求" field
	// so the parent doesn't stay stuck with a ghost inferred child count!
	if strings.TrimSpace(removedRec.LocalTaskID) != "" && strings.TrimSpace(removedRec.YunxiaoID) == "" {
		_, _ = s.store.UpdateTask(ctx, strings.TrimSpace(removedRec.LocalTaskID), func(lt *domain.Task) (bool, error) {
			if len(lt.Fields) == 0 {
				return false, nil
			}
			kept := make([]domain.TaskField, 0, len(lt.Fields))
			dropped := false
			for _, f := range lt.Fields {
				if f.Key == "父需求" || f.Key == "拆分自" {
					dropped = true
					continue
				}
				kept = append(kept, f)
			}
			if !dropped {
				return false, nil
			}
			lt.Fields = kept
			return true, nil
		})
	}
	if updated != nil && len(updated.SplitChildren) > 0 {
		s.EvaluateSplitParentCompletion(ctx, updated.ID)
	}
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	if updated != nil {
		return updated.SplitChildren, nil
	}
	return nil, nil
}

// SaveSplitRoles persists the user's customized AI split roles (passing empty resets to defaults)
// and prunes any deleted role IDs from SplitMemberProfiles so ghost roles never linger.
func (s *Scheduler) SaveSplitRoles(ctx context.Context, roles []domain.SplitRoleConfig) ([]domain.SplitRoleConfig, error) {
	norm := domain.NormalizeSplitRoles(roles)
	validRoles := make(map[string]bool, len(norm))
	for _, r := range norm {
		validRoles[strings.ToLower(strings.TrimSpace(r.ID))] = true
	}
	cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cur.SplitRoles = norm
		if len(cur.SplitMemberProfiles) > 0 {
			pruned := make([]domain.SplitMemberProfile, 0, len(cur.SplitMemberProfiles))
			for _, mp := range cur.SplitMemberProfiles {
				nextRoles := make([]string, 0, len(mp.Roles))
				for _, rk := range mp.Roles {
					if validRoles[strings.ToLower(strings.TrimSpace(rk))] {
						nextRoles = append(nextRoles, rk)
					}
				}
				mp.Roles = nextRoles
				pruned = append(pruned, mp)
			}
			cur.SplitMemberProfiles = domain.NormalizeSplitMemberProfiles(pruned)
		}
		if len(cur.SplitRoleAssignees) > 0 {
			for k := range cur.SplitRoleAssignees {
				if !validRoles[strings.ToLower(strings.TrimSpace(k))] {
					delete(cur.SplitRoleAssignees, k)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return cfg.EffectiveSplitRoles(), nil
}

// SaveSplitMemberProfiles persists per-member responsibility descriptions used as AI split context.
func (s *Scheduler) SaveSplitMemberProfiles(ctx context.Context, profiles []domain.SplitMemberProfile) ([]domain.SplitMemberProfile, error) {
	cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		validRoles := make(map[string]bool)
		for _, r := range cur.EffectiveSplitRoles() {
			validRoles[strings.ToLower(strings.TrimSpace(r.ID))] = true
		}
		filtered := make([]domain.SplitMemberProfile, 0, len(profiles))
		for _, mp := range profiles {
			nextRoles := make([]string, 0, len(mp.Roles))
			for _, rk := range mp.Roles {
				if validRoles[strings.ToLower(strings.TrimSpace(rk))] {
					nextRoles = append(nextRoles, rk)
				}
			}
			mp.Roles = nextRoles
			filtered = append(filtered, mp)
		}
		cur.SplitMemberProfiles = domain.NormalizeSplitMemberProfiles(filtered)
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return cfg.EffectiveSplitMemberProfiles(), nil
}

// ClearSplitRoleAssignee removes a remembered role -> assignee default (or all defaults when role is empty).
func (s *Scheduler) ClearSplitRoleAssignee(ctx context.Context, role string) (map[string]domain.SplitRoleAssignee, error) {
	r := strings.TrimSpace(role)
	cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		if cur.SplitRoleAssignees == nil {
			return nil
		}
		if r == "" {
			cur.SplitRoleAssignees = map[string]domain.SplitRoleAssignee{}
		} else {
			delete(cur.SplitRoleAssignees, intelNormalizeSplitRoleWithCfg(r, *cur))
			delete(cur.SplitRoleAssignees, r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return cfg.SplitRoleAssignees, nil
}

// SetTaskSplitReviewed marks or unmarks a task as split-reviewed (no child subtasks needed; use original ticket directly).
func (s *Scheduler) SetTaskSplitReviewed(ctx context.Context, taskID string, reviewed bool, note string) (domain.Task, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return domain.Task{}, errors.New("缺少任务 ID")
	}
	trimmedNote := strings.TrimSpace(note)
	if !reviewed {
		trimmedNote = ""
	}
	updated, err := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
		if cur.SplitReviewed == reviewed && cur.SplitReviewNote == trimmedNote {
			return false, nil
		}
		cur.SplitReviewed = reviewed
		cur.SplitReviewNote = trimmedNote
		cur.UpdatedAt = time.Now().UTC()
		return true, nil
	})
	if err != nil {
		return domain.Task{}, err
	}
	if updated == nil {
		return domain.Task{}, errors.New("任务不存在")
	}
	if reviewed {
		s.markSplitJobSkipped(id)
	}
	s.emit("state:changed", nil)
	return *updated, nil
}

// HandoffTaskWithoutSplit marks a task as split-reviewed ("不拆") AND directly reassigns/hands off the
// original ticket to the selected colleague (pushing the assignee change to Yunxiao / Dida365 synchronously
// and moving the task cleanly into「已转交」). If the remote reassignment fails, local state is rolled back cleanly.
func (s *Scheduler) HandoffTaskWithoutSplit(ctx context.Context, taskID, assigneeID, assigneeName, note string) (domain.Task, string, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return domain.Task{}, "", errors.New("缺少任务 ID")
	}
	rawAsgID := strings.TrimSpace(assigneeID)
	rawAsgName := strings.TrimSpace(assigneeName)
	if rawAsgID == "" && rawAsgName == "" {
		return domain.Task{}, "", errors.New("请选择要转派的负责人")
	}
	if s.splitQueue != nil {
		if j, ok := s.GetSplitJob(id); ok && j.Status == domain.SplitJobApplying {
			return domain.Task{}, "", errors.New("该任务正在创建拆分子单，请稍后再试")
		}
	}
	task, err := s.store.GetTask(ctx, id)
	if err != nil {
		return domain.Task{}, "", err
	}
	if task == nil {
		return domain.Task{}, "", errors.New("任务不存在")
	}
	if task.Status == domain.StatusRunning || task.Status == domain.StatusQueued {
		return domain.Task{}, "", errors.New("当前任务正在执行或排队中，请先停止后再转派")
	}

	cfg, _ := s.store.LoadSettings(ctx)
	if task.Source == domain.SourceYunxiao && !cfg.YunxiaoTwoWaySync {
		return domain.Task{}, "", errors.New("云效双向同步未开启，无法同步转派负责人；请先在设置中开启「云效双向同步」")
	}
	resolvedID := rawAsgID
	resolvedName := rawAsgName
	if task.Source == domain.SourceYunxiao && s.syncer != nil {
		yxCtx := s.syncer.FetchSplitContext(ctx, cfg, *task)
		if (resolvedID != "" && yxCtx.CurrentUserID != "" && strings.EqualFold(resolvedID, yxCtx.CurrentUserID)) ||
			(resolvedName != "" && yxCtx.CurrentUserName != "" && strings.EqualFold(resolvedName, yxCtx.CurrentUserName)) {
			return domain.Task{}, "", errors.New("不能转派给自己，如无需拆单请直接点击「不拆」")
		}
		matchedRealMember := false
		if resolvedID != "" {
			for _, m := range yxCtx.Members {
				if strings.EqualFold(strings.TrimSpace(m.ID), resolvedID) {
					resolvedID = strings.TrimSpace(m.ID)
					resolvedName = intelFallbackStr(strings.TrimSpace(m.Name), resolvedName)
					matchedRealMember = true
					break
				}
			}
		}
		if !matchedRealMember && resolvedName != "" {
			for _, mp := range cfg.EffectiveSplitMemberProfiles() {
				if strings.EqualFold(strings.TrimSpace(mp.Name), resolvedName) && strings.TrimSpace(mp.ID) != "" {
					for _, m := range yxCtx.Members {
						if strings.EqualFold(strings.TrimSpace(m.ID), strings.TrimSpace(mp.ID)) {
							resolvedID = strings.TrimSpace(m.ID)
							resolvedName = intelFallbackStr(strings.TrimSpace(m.Name), mp.Name)
							matchedRealMember = true
							break
						}
					}
					if !matchedRealMember {
						resolvedID = strings.TrimSpace(mp.ID)
						resolvedName = strings.TrimSpace(mp.Name)
						matchedRealMember = true
					}
					break
				}
			}
		}
		if !matchedRealMember && resolvedName != "" {
			for _, m := range yxCtx.Members {
				if strings.EqualFold(strings.TrimSpace(m.Name), resolvedName) && strings.TrimSpace(m.ID) != "" {
					resolvedID = strings.TrimSpace(m.ID)
					resolvedName = strings.TrimSpace(m.Name)
					matchedRealMember = true
					break
				}
			}
		}
		if !matchedRealMember && (resolvedID == "" || !sources.IsLikelyYunxiaoAccountID(resolvedID) || strings.EqualFold(resolvedID, resolvedName)) {
			return domain.Task{}, "", fmt.Errorf("未找到「%s」对应的云效账号 ID，请从云效项目成员列表选择", intelFallbackStr(resolvedName, resolvedID))
		}
	}
	if resolvedName == "" {
		resolvedName = resolvedID
	}

	preSnap := *task
	trimmedNote := strings.TrimSpace(note)
	reviewNote := "不拆并转派给 " + resolvedName
	if trimmedNote != "" {
		plainSnippet := strings.Join(strings.Fields(strings.NewReplacer("###", "", "##", "", "#", "", "**", "", "`", "").Replace(trimmedNote)), " ")
		if plainSnippet != "" {
			reviewNote += "：" + intelTruncateRunes(plainSnippet, 80)
		}
	}

	editAssigneeID := resolvedID
	if task.Source == domain.SourceDida || task.Source == domain.SourceDingTalkDida {
		// Never forward a Yunxiao accountId into Dida365's assigneeUsername field.
		editAssigneeID = ""
	}
	edited, editErr := s.EditTask(ctx, domain.TaskEditRequest{
		TaskID:          id,
		Title:           task.Title,
		Description:     task.Description,
		ExtraNotes:      task.ExtraNotes,
		StartAt:         task.StartAt,
		Due:             task.DueAt,
		Priority:        task.Priority,
		Tags:            task.Tags,
		Progress:        task.Progress,
		HasProgress:     true,
		Assignee:        resolvedName,
		AssigneeID:      editAssigneeID,
		StatusID:        task.SourceStatusID,
		StatusName:      task.SourceStatus,
		AsyncRemoteSync: false,
	})
	if editErr != nil {
		// Roll back ALL mutated local fields so a failed remote reassignment never leaves partial handoff state.
		_, _ = s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
			cur.SourceAssignee = preSnap.SourceAssignee
			cur.SourceAssigneeID = preSnap.SourceAssigneeID
			cur.HandedOffTo = preSnap.HandedOffTo
			cur.HandedOffToID = preSnap.HandedOffToID
			cur.HandedOffAt = preSnap.HandedOffAt
			cur.Status = preSnap.Status
			cur.ManuallyArchived = preSnap.ManuallyArchived
			cur.Pinned = preSnap.Pinned
			cur.ActiveCheckpoint = preSnap.ActiveCheckpoint
			cur.NeedsMeSince = preSnap.NeedsMeSince
			cur.Stalled = preSnap.Stalled
			cur.ShelvedUntil = preSnap.ShelvedUntil
			cur.ShelvedFrom = preSnap.ShelvedFrom
			cur.SourceEvents = preSnap.SourceEvents
			cur.Phase = preSnap.Phase
			cur.SourceChanged = preSnap.SourceChanged
			cur.SourceUpdateMsg = preSnap.SourceUpdateMsg
			return true, nil
		})
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
		return domain.Task{}, "", editErr
	}

	nowHandoff := time.Now().UTC()
	finalTask, uErr := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
		cur.SplitReviewed = true
		cur.SplitReviewNote = reviewNote
		cur.HandedOffTo = resolvedName
		cur.HandedOffToID = resolvedID
		if cur.HandedOffAt == nil {
			cur.HandedOffAt = &nowHandoff
		}
		switch cur.Status {
		case domain.StatusInbox, domain.StatusShelved, domain.StatusReview, domain.StatusPaused:
			cur.Status = domain.StatusArchived
			cur.ManuallyArchived = false
			cur.ShelvedUntil = nil
			cur.ShelvedFrom = ""
			cur.Pinned = false
			cur.Phase = "已转交给 " + resolvedName
		}
		cur.UpdatedAt = nowHandoff
		return true, nil
	})
	if uErr != nil || finalTask == nil {
		if edited != nil {
			finalTask = edited
		} else {
			return domain.Task{}, "", uErr
		}
	}

	commentWarn := ""
	if trimmedNote != "" && task.Source == domain.SourceYunxiao {
		if _, cErr := s.AddTaskComment(ctx, id, trimmedNote); cErr != nil {
			commentWarn = "已转派成功，但附言评论同步失败：" + cErr.Error()
		} else if refreshed, rErr := s.store.GetTask(ctx, id); rErr == nil && refreshed != nil {
			finalTask = refreshed
		}
	}
	s.markSplitJobSkipped(id)
	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return *finalTask, commentWarn, nil
}

// AdviseCheckpoint assesses risk and recommends a decision for a task's active checkpoint (#2).
func (s *Scheduler) AdviseCheckpoint(ctx context.Context, taskID string, useAI bool) (domain.CheckpointAdvice, error) {
	task, err := s.store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return domain.CheckpointAdvice{}, err
	}
	if task == nil {
		return domain.CheckpointAdvice{}, errors.New("任务不存在")
	}
	if task.ActiveCheckpoint == nil {
		return domain.CheckpointAdvice{}, errors.New("当前任务没有待处理的确认节点")
	}
	cp := *task.ActiveCheckpoint

	highRisk, riskReason := intelDetectHighRiskCheckpoint(cp)
	fallback := intelDeterministicCheckpointAdvice(*task, cp, highRisk, riskReason)

	if useAI {
		cfg, _ := s.store.LoadSettings(ctx)
		stations := s.intelSnapshotStations()
		if intelHasReadyAI(cfg, stations) {
			prompt := intelBuildCheckpointPrompt(*task, cp)
			raw, engine, aiErr := sources.RunUnifiedHelperAI(ctx, cfg, stations, sources.HelperAIOptions{
				PreferredEngine:  intelPreferredEngine(cfg),
				SystemPrompt:     "你是严谨的研发安全与工程顾问。如果所属任务是批处理或多轮追问，你必须只针对当前这一道待拍板问题和它的可选项做分析，绝不分析其他子任务或上一题。请用简洁中文输出合法 JSON，不带多余说明。",
				UserPrompt:       prompt,
				Temperature:      0.1,
				Timeout:          25 * time.Second,
				BackgroundBudget: false,
			})
			if aiErr == nil && strings.TrimSpace(raw) != "" {
				if parsed, ok := intelParseCheckpointAdviceJSON(task.ID, cp.ID, raw); ok {
					parsed.QuestionTitle = strings.TrimSpace(cp.Title)
					parsed.QuestionPrompt = strings.TrimSpace(cp.Prompt)
					parsed.Engine = engine
					parsed.GeneratedAt = time.Now().Format("15:04:05")
					if strings.TrimSpace(parsed.RecommendedOption) == "" {
						parsed.RecommendedOption = fallback.RecommendedOption
					}
					if highRisk {
						parsed.RiskLevel = "high"
						parsed.AutoApproveSafe = false
						if !strings.Contains(parsed.Consequence, "高风险") && riskReason != "" {
							parsed.Consequence = "高风险操作（" + riskReason + "）：" + parsed.Consequence
						}
					}
					return parsed, nil
				}
			}
		}
	}

	return fallback, nil
}

var (
	crossReviewActiveMu  sync.Mutex
	crossReviewActiveSet = make(map[string]struct{})
)

func (s *Scheduler) acquireCrossReviewGuard(tid string) (func(), bool) {
	key := fmt.Sprintf("%p:%s", s, tid)
	crossReviewActiveMu.Lock()
	if _, exists := crossReviewActiveSet[key]; exists {
		crossReviewActiveMu.Unlock()
		return nil, false
	}
	crossReviewActiveSet[key] = struct{}{}
	crossReviewActiveMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			crossReviewActiveMu.Lock()
			delete(crossReviewActiveSet, key)
			crossReviewActiveMu.Unlock()
		})
	}, true
}

// RunCrossReview performs an independent code/delivery review on a task and persists findings (#20).
// MarkReviewFindingsSent stamps SentAt on selected cross-review findings so the workbench clearly
// distinguishes issues already dispatched to the agent from pending ones.
func (s *Scheduler) MarkReviewFindingsSent(ctx context.Context, taskID string, findingIDs []string, indices []int) (*domain.Task, error) {
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		return nil, errors.New("taskId 不能为空")
	}
	idSet := make(map[string]bool, len(findingIDs))
	for _, id := range findingIDs {
		if clean := strings.TrimSpace(id); clean != "" {
			idSet[clean] = true
		}
	}
	idxSet := make(map[int]bool, len(indices))
	for _, idx := range indices {
		if idx >= 0 {
			idxSet[idx] = true
		}
	}
	if len(idSet) == 0 && len(idxSet) == 0 {
		return s.store.GetTask(ctx, tid)
	}
	now := time.Now().UTC()
	updated, err := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
		changed := false
		for i := range cur.ReviewFindings {
			fid := strings.TrimSpace(cur.ReviewFindings[i].ID)
			if idxSet[i] || (fid != "" && idSet[fid]) {
				ts := now
				cur.ReviewFindings[i].SentAt = &ts
				changed = true
			}
		}
		if changed {
			cur.UpdatedAt = now
		}
		return changed, nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return updated, nil
}

func (s *Scheduler) RunCrossReview(ctx context.Context, taskID string, useAI bool) ([]domain.ReviewFinding, string, error) {
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		return nil, "", errors.New("任务不存在")
	}
	releaseGuard, acquired := s.acquireCrossReviewGuard(tid)
	if !acquired {
		return nil, "", fmt.Errorf("该任务正在交叉审查中，请稍候")
	}
	defer releaseGuard()

	task, err := s.store.GetTask(ctx, tid)
	if err != nil {
		return nil, "", err
	}
	if task == nil {
		return nil, "", errors.New("任务不存在")
	}

	prevStatus := task.CrossReviewStatus
	// Mark cross-review as running immediately so UI shows live progress
	_, _ = s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
		cur.CrossReviewStatus = "running"
		return true, nil
	})

	finalized := false
	defer func() {
		if !finalized {
			_, _ = s.store.UpdateTask(context.Background(), tid, func(cur *domain.Task) (bool, error) {
				if cur.CrossReviewStatus == "running" {
					fallbackStatus := prevStatus
					if fallbackStatus == "running" {
						if len(cur.ReviewFindings) > 0 {
							fallbackStatus = "issues"
						} else {
							fallbackStatus = ""
						}
					}
					cur.CrossReviewStatus = fallbackStatus
					return true, nil
				}
				return false, nil
			})
			s.emit("state:changed", nil)
		}
	}()
	s.emit("state:changed", nil)
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}

	// Refresh task.Files (supporting multi-repo, linked worktrees & committed diffs) before reviewing so
	// the reviewer always sees the latest changed-file list aligned with the workbench Diff view.
	wsPath := s.resolveTaskWorkspaceForGitOps(ctx, task)
	if wsPath != "" && strings.TrimSpace(task.WorkspacePath) == "" {
		task.WorkspacePath = wsPath
	}
	reviewWorkDir := wsPath
	if wsPath != "" {
		if discoveredRepos := gitOpsDiscoverTaskRepos(ctx, task); len(discoveredRepos) == 1 && strings.TrimSpace(discoveredRepos[0].Dir) != "" {
			reviewWorkDir = discoveredRepos[0].Dir
		}
		if discovered := s.CollectTaskGitChanges(ctx, task); len(discovered) > 0 {
			merged := intelMergeFileChanges(task.Files, discovered)
			if len(merged) != len(task.Files) || len(task.Files) == 0 {
				task.Files = merged
				persisted := append([]domain.FileChange(nil), merged...)
				_, _ = s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
					cur.Files = persisted
					return true, nil
				})
			}
		}
	}

	// Hydrate execution evidence (live in-memory screen first, then SQLite screen + key steps) so the
	// reviewer always sees the latest follow-up fix/verification output even before periodic DB flush.
	s.mu.Lock()
	rawScreen := s.liveScreens[tid]
	s.mu.Unlock()
	if strings.TrimSpace(rawScreen) == "" {
		rawScreen = task.LiveScreen
	}
	if strings.TrimSpace(rawScreen) == "" {
		if dbScr, sErr := s.store.GetTaskScreen(ctx, tid); sErr == nil && strings.TrimSpace(dbScr) != "" {
			rawScreen = dbScr
		}
	}
	screenTail := ""
	if strings.TrimSpace(rawScreen) != "" {
		screenTail = intelTruncateRunes(gitOpsStripANSITail(rawScreen, 12000), 4500)
	}
	var stepHighlights []string
	if steps, stErr := s.store.ListSteps(ctx, tid, 48); stErr == nil && len(steps) > 0 {
		stepHighlights = intelExtractCrossReviewStepHighlights(steps, 24)
	}

	gitBundle := intelCollectCrossReviewGitBundle(ctx, *task, intelMaxCrossDiffSize)
	reviewCtx := intelCrossReviewContext{
		Task:                 *task,
		WorkspacePath:        reviewWorkDir,
		ScopedFiles:          gitBundle.ScopedFiles,
		ExcludedPreExisting:  gitBundle.ExcludedPreExisting,
		CommitLog:            gitBundle.CommitLog,
		DiffStat:             gitBundle.DiffStat,
		DiffText:             gitBundle.DiffText,
		TruncatedFiles:       gitBundle.TruncatedFiles,
		OmittedFiles:         gitBundle.OmittedFiles,
		ScreenTail:           screenTail,
		StepHighlights:       stepHighlights,
		ReadOnlyToolsEnabled: reviewWorkDir != "",
	}

	var findings []domain.ReviewFinding
	engine := "本地静态审查"
	aiSucceeded := false

	if useAI {
		cfg, _ := s.store.LoadSettings(ctx)
		stations := s.intelSnapshotStations()
		if intelHasReadyAI(cfg, stations) {
			prompt := intelBuildCrossReviewPromptFull(reviewCtx)
			raw, aiEngine, aiErr := sources.RunUnifiedHelperAI(ctx, cfg, stations, sources.HelperAIOptions{
				PreferredEngine:    intelPreferredEngine(cfg),
				SystemPrompt:       "你是严谨的独立代码与交付审查专家。请综合任务需求、补充说明、评论、提交记录、改动 Diff 以及全部验证证据（VerifyResult、交付摘要、终端日志、步骤记录、流水线状态）进行客观复审；若具备只读代码工具，遇到截断文件或需确认上下文时应先查阅源码再下结论，避免误报。只输出合法 JSON 数组。",
				UserPrompt:         prompt,
				Temperature:        0.1,
				Timeout:            intelCrossReviewAITimeout,
				BackgroundBudget:   false,
				WorkDir:            reviewWorkDir,
				AllowReadOnlyTools: reviewWorkDir != "",
			})
			if aiErr == nil && strings.TrimSpace(raw) != "" {
				if parsed, ok := intelParseReviewFindingsJSON(raw); ok {
					findings = parsed
					engine = aiEngine
					aiSucceeded = true
				}
			}
		}
	}

	if !aiSucceeded {
		findings = intelStaticCrossReviewFull(reviewCtx)
		engine = "本地静态审查"
	}

	reviewStatus := "passed"
	for _, f := range findings {
		if f.Severity == "high" || f.Severity == "medium" {
			reviewStatus = "issues"
			break
		}
	}

	_, updErr := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
		cur.ReviewFindings = findings
		cur.CrossReviewStatus = reviewStatus
		return true, nil
	})
	if updErr != nil {
		return findings, engine, updErr
	}
	finalized = true
	s.emit("state:changed", nil)
	return findings, engine, nil
}

// ParseQuickCapture turns raw pasted text, logs, or meeting notes into a structured QuickCaptureDraft (#18).
func (s *Scheduler) ParseQuickCapture(ctx context.Context, rawText string, hasImage bool) (domain.QuickCaptureDraft, error) {
	cleaned := strings.TrimSpace(rawText)
	if cleaned == "" {
		if hasImage {
			return domain.QuickCaptureDraft{
				Title:       "截图速记任务",
				Description: "已附带截图，请结合图片上下文排查并处理。",
				Priority:    1,
				Engine:      "本地规则解析",
			}, nil
		}
		return domain.QuickCaptureDraft{}, errors.New("请输入速记内容")
	}

	cfg, _ := s.store.LoadSettings(ctx)
	allTasks, _ := s.store.ListTasksLight(ctx)
	knownProjects := intelCollectKnownProjects(cfg, allTasks)
	stations := s.intelSnapshotStations()

	if intelHasReadyAI(cfg, stations) {
		prompt := intelBuildQuickCapturePrompt(cleaned, hasImage, knownProjects)
		aiCtx, aiCancel := context.WithTimeout(ctx, 55*time.Second)
		raw, engine, aiErr := sources.RunUnifiedHelperAI(aiCtx, cfg, stations, sources.HelperAIOptions{
			PreferredEngine:  intelPreferredEngine(cfg),
			SystemPrompt:     "你是高效的研发任务整理助手。你只输出合法 JSON 对象，不输出解释文字。",
			UserPrompt:       prompt,
			Temperature:      0.1,
			Timeout:          45 * time.Second,
			BackgroundBudget: false,
		})
		aiCancel()
		if aiErr == nil && strings.TrimSpace(raw) != "" {
			if parsed, ok := intelParseQuickCaptureJSON(raw, cleaned); ok {
				parsed.Engine = engine
				if parsed.Project == "" {
					parsed.Project = intelMatchProjectName(cleaned, knownProjects)
				}
				return parsed, nil
			}
		}
	}

	return intelHeuristicQuickCapture(cleaned, hasImage, knownProjects), nil
}

// =========================================================================
// Package-private helpers (all prefixed with intel to avoid collisions)
// =========================================================================

func (s *Scheduler) intelSnapshotStations() []domain.StationProbe {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.StationProbe(nil), s.stations...)
}

func intelPreferredEngine(cfg domain.AppSettings) string {
	if p := strings.TrimSpace(cfg.PolishAgentStation); p != "" {
		return p
	}
	return strings.TrimSpace(cfg.DingTalkAgentStation)
}

func intelHasReadyAI(cfg domain.AppSettings, stations []domain.StationProbe) bool {
	if _, ok := cfg.EffectiveCloudAgentConfig(); ok {
		return true
	}
	if strings.TrimSpace(cfg.PolishBaseURL) != "" && (strings.TrimSpace(cfg.PolishAPIKey) != "" || sources.IsLocalEndpointURL(cfg.PolishBaseURL)) {
		return true
	}
	for _, ca := range cfg.CustomAgents {
		if ca.Enabled && strings.TrimSpace(ca.BaseURL) != "" && strings.TrimSpace(ca.Model) != "" && (strings.TrimSpace(ca.APIKey) != "" || sources.IsLocalEndpointURL(ca.BaseURL)) {
			return true
		}
	}
	for _, st := range stations {
		if !st.Ready || strings.TrimSpace(st.EffectivePath) == "" {
			continue
		}
		switch st.ID {
		case domain.StationClaude, domain.StationCodex, domain.StationCursor, domain.StationDeepSeekHarness, domain.StationAgy:
			return true
		}
	}
	return false
}

func intelTokenize(text string) map[string]float64 {
	tokens := make(map[string]float64)
	lower := strings.ToLower(text)
	var asciiBuf strings.Builder
	var cjkRun []rune

	flushASCII := func() {
		if asciiBuf.Len() >= 2 {
			tokens[asciiBuf.String()]++
		}
		asciiBuf.Reset()
	}
	flushCJK := func() {
		n := len(cjkRun)
		if n == 1 {
			tokens[string(cjkRun)]++
		} else if n >= 2 {
			for i := 0; i < n-1; i++ {
				tokens[string(cjkRun[i:i+2])]++
			}
		}
		cjkRun = cjkRun[:0]
	}

	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			flushCJK()
			asciiBuf.WriteRune(r)
		} else if unicode.Is(unicode.Han, r) {
			flushASCII()
			cjkRun = append(cjkRun, r)
		} else {
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return tokens
}

func intelCosineSimilarity(a, b map[string]float64) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	var dot, normA, normB float64
	for k, va := range a {
		normA += va * va
		if vb, ok := b[k]; ok {
			dot += va * vb
		}
	}
	for _, vb := range b {
		normB += vb * vb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

func intelJaccardSimilarity(a, b map[string]float64) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union <= 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func intelNormalizePath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	slashed := filepath.ToSlash(cleaned)
	slashed = strings.TrimRight(slashed, "/")
	return strings.ToLower(slashed)
}

func intelNormalizeFileKey(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	slashed := filepath.ToSlash(filepath.Clean(trimmed))
	slashed = strings.TrimPrefix(slashed, "./")
	return strings.ToLower(slashed)
}

func intelNormalizeRepoLabel(lbl string) string {
	v := strings.ToLower(strings.TrimSpace(lbl))
	if v == "" || v == "独立非代码目录" {
		return ""
	}
	v = strings.TrimSuffix(v, " / worktree")
	return strings.TrimSpace(v)
}

func intelTaskRepoDisplay(t domain.Task) string {
	if lbl := strings.TrimSpace(t.RepoLabel); lbl != "" && lbl != "独立非代码目录" {
		return lbl
	}
	if rp := strings.TrimSpace(t.RepoPath); rp != "" {
		return filepath.Base(filepath.Clean(rp))
	}
	return ""
}

func intelIsConflictActiveStatus(st domain.TaskStatus) bool {
	switch st {
	case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusQueued, domain.StatusReview:
		return true
	default:
		return false
	}
}

func intelStatusLabel(st domain.TaskStatus) string {
	switch st {
	case domain.StatusRunning:
		return "执行中"
	case domain.StatusNeedsMe:
		return "待确认"
	case domain.StatusPaused:
		return "已暂停"
	case domain.StatusQueued:
		return "排队中"
	case domain.StatusReview:
		return "待验收"
	default:
		return string(st)
	}
}

func intelSeverityRank(sev string) int {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

func intelTruncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(rs[:maxRunes])) + "…"
}

func intelTruncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	b := []byte(s[:maxBytes])
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	kb := maxBytes / 1024
	if kb <= 0 {
		return string(b) + fmt.Sprintf("\n... [已截断，超过 %dB 上限]", maxBytes)
	}
	return string(b) + fmt.Sprintf("\n... [已截断，超过 %dKB 上限]", kb)
}

func intelEvaluateClarity(task domain.Task) (int, string, []string) {
	var descBuilder strings.Builder
	if d := strings.TrimSpace(task.Description); d != "" {
		descBuilder.WriteString(d)
	}
	if n := strings.TrimSpace(task.ExtraNotes); n != "" {
		if descBuilder.Len() > 0 {
			descBuilder.WriteByte('\n')
		}
		descBuilder.WriteString(n)
	}
	for _, f := range task.Fields {
		v := strings.TrimSpace(f.Value)
		if v != "" && !strings.Contains(descBuilder.String(), v) {
			if descBuilder.Len() > 0 {
				descBuilder.WriteByte('\n')
			}
			descBuilder.WriteString(f.Key)
			descBuilder.WriteString("：")
			descBuilder.WriteString(v)
		}
	}
	for _, c := range task.Comments {
		v := strings.TrimSpace(c.Content)
		if v != "" {
			if descBuilder.Len() > 0 {
				descBuilder.WriteByte('\n')
			}
			descBuilder.WriteString(v)
		}
	}

	descText := strings.TrimSpace(descBuilder.String())
	combined := strings.TrimSpace(task.Title + "\n" + descText)
	lowerCombined := strings.ToLower(combined)

	score := 0
	issues := make([]string, 0, 5)

	titleRunes := len([]rune(strings.TrimSpace(task.Title)))
	switch {
	case titleRunes >= 8:
		score += 15
	case titleRunes >= 4:
		score += 8
	default:
		issues = append(issues, "任务标题过短，缺少明确的模块或目标描述")
	}

	descRunes := len([]rune(descText))
	switch {
	case descRunes >= 120:
		score += 30
	case descRunes >= 50:
		score += 22
	case descRunes >= 20:
		score += 12
	default:
		issues = append(issues, "任务描述偏少，缺少背景说明或具体修改范围")
	}

	acceptanceKeywords := []string{
		"验收", "预期", "期望", "应该", "需要支持", "完成后", "标准", "满足",
		"expected", "acceptance", "criteria", "should", "must",
	}
	if intelContainsAny(lowerCombined, acceptanceKeywords) {
		score += 20
	} else {
		issues = append(issues, "缺少明确的验收标准或预期结果")
	}

	reproKeywords := []string{
		"复现", "步骤", "场景", "点击", "进入", "日志", "报错", "异常", "堆栈",
		"环境", "版本", "触发", "重现", "接口", "字段", "页面",
		"repro", "steps", "error", "exception", "stack", "trace", "env",
	}
	if intelContainsAny(lowerCombined, reproKeywords) {
		score += 15
	} else {
		issues = append(issues, "缺少复现步骤、触发场景或错误上下文")
	}

	hasConcreteID := intelURLRe.MatchString(combined) ||
		intelFilePathRe.MatchString(combined) ||
		intelAPIMethodRe.MatchString(combined) ||
		intelErrCodeRe.MatchString(combined) ||
		len(task.SourceMedia) > 0 ||
		len(task.Attachments) > 0
	if hasConcreteID {
		score += 20
	} else {
		issues = append(issues, "未提供具体的接口路径、文件位置、链接或截图附件")
	}

	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}

	level := "sparse"
	switch {
	case score >= 70:
		level = "good"
	case score >= 45:
		level = "warn"
	}
	return score, level, issues
}

func intelBuildFollowUpDraft(task domain.Task, issues []string) string {
	var b strings.Builder
	req := strings.TrimSpace(task.SourceRequester)
	if req != "" {
		b.WriteString("@")
		b.WriteString(req)
		b.WriteString(" ")
	}
	b.WriteString(fmt.Sprintf("你好，关于「%s」准备开始处理，麻烦帮忙补充确认以下信息，方便一次改到位：\n", strings.TrimSpace(task.Title)))

	questions := make([]string, 0, len(issues))
	for _, iss := range issues {
		switch {
		case strings.Contains(iss, "描述偏少"):
			questions = append(questions, "具体要改动的业务场景或功能范围是什么？")
		case strings.Contains(iss, "验收标准"):
			questions = append(questions, "改完后的预期效果 / 验收标准是什么？")
		case strings.Contains(iss, "复现步骤"):
			questions = append(questions, "问题是在哪个环境、按什么操作步骤复现的？")
		case strings.Contains(iss, "截图附件") || strings.Contains(iss, "接口路径"):
			questions = append(questions, "方便贴一下相关页面链接、报错日志、接口路径或截图吗？")
		default:
			questions = append(questions, iss)
		}
	}
	if len(questions) == 0 {
		questions = append(questions, "方便补充一下具体复现路径和预期验收标准吗？")
	}
	for i, q := range questions {
		b.WriteString(fmt.Sprintf("%d. %s\n", i+1, q))
	}
	b.WriteString("辛苦啦，确认后我这边立刻推进。")
	return b.String()
}

func intelSuggestRepoAndBranch(task domain.Task, cfg domain.AppSettings, allTasks []domain.Task) (string, string) {
	if rp := strings.TrimSpace(task.RepoPath); rp != "" {
		br := strings.TrimSpace(task.BranchName)
		if br == "" {
			br = intelDefaultBranchSuggestion(task)
		}
		return rp, br
	}

	taskText := strings.ToLower(strings.TrimSpace(task.Title + " " + task.Description + " " + task.SourceProject + " " + task.SourceChannel + " " + strings.Join(task.Tags, " ")))
	taskTokens := intelTokenize(taskText)
	taskProj := strings.ToLower(strings.TrimSpace(task.SourceProject))

	type intelRepoCandidate struct {
		path   string
		branch string
		score  float64
	}
	candidates := make(map[string]*intelRepoCandidate)
	addScore := func(rp, br string, delta float64) {
		rp = strings.TrimSpace(rp)
		if rp == "" {
			return
		}
		key := intelNormalizePath(rp)
		c, ok := candidates[key]
		if !ok {
			c = &intelRepoCandidate{path: rp}
			candidates[key] = c
		}
		c.score += delta
		if c.branch == "" && strings.TrimSpace(br) != "" {
			c.branch = strings.TrimSpace(br)
		}
	}

	// 1. Score configured repos in cfg.Repos
	for _, repo := range cfg.Repos {
		rp := strings.TrimSpace(repo.Path)
		if rp == "" {
			continue
		}
		nameLower := strings.ToLower(strings.TrimSpace(repo.Name))
		baseLower := strings.ToLower(filepath.Base(filepath.Clean(rp)))
		score := 0.0
		if nameLower != "" && len([]rune(nameLower)) >= 2 && strings.Contains(taskText, nameLower) {
			score += 3.0
		}
		if baseLower != "" && len([]rune(baseLower)) >= 2 && strings.Contains(taskText, baseLower) {
			score += 2.5
		}
		repoTokens := intelTokenize(nameLower + " " + baseLower)
		if sim := intelCosineSimilarity(taskTokens, repoTokens); sim > 0.1 {
			score += sim * 2.0
		}
		if repo.Default {
			score += 0.2
		}
		if score > 0 {
			addScore(rp, "", score)
		}
	}

	// 2. Score from recent tasks sharing SourceProject or high similarity
	recent := make([]domain.Task, 0, len(allTasks))
	for _, other := range allTasks {
		if other.ID == task.ID || strings.TrimSpace(other.RepoPath) == "" {
			continue
		}
		recent = append(recent, other)
	}
	sort.SliceStable(recent, func(i, j int) bool {
		return recent[i].UpdatedAt.After(recent[j].UpdatedAt)
	})
	for _, other := range recent {
		delta := 0.0
		otherProj := strings.ToLower(strings.TrimSpace(other.SourceProject))
		if taskProj != "" && otherProj != "" && taskProj == otherProj {
			delta += 2.2
		}
		sim := intelCosineSimilarity(taskTokens, intelTokenize(other.Title+" "+other.Description))
		if sim >= 0.25 {
			delta += sim * 3.0
		}
		if delta > 0 {
			addScore(other.RepoPath, other.BranchName, delta)
		}
	}

	var best *intelRepoCandidate
	for _, c := range candidates {
		if best == nil || c.score > best.score || (c.score == best.score && c.path < best.path) {
			best = c
		}
	}
	if best == nil || best.score < 0.2 {
		return "", ""
	}
	branch := best.branch
	if branch == "" {
		branch = intelDefaultBranchSuggestion(task)
	}
	return best.path, branch
}

func intelDefaultBranchSuggestion(task domain.Task) string {
	prefix := "feat"
	combined := strings.ToLower(task.SourceCategory + " " + task.Title)
	if intelContainsAny(combined, []string{"缺陷", "bug", "修复", "fix", "报错", "异常", "崩溃"}) {
		prefix = "fix"
	}
	shortID := strings.TrimSpace(task.ID)
	shortID = strings.TrimPrefix(shortID, "tsk_")
	shortID = strings.TrimPrefix(shortID, "loc_")
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	var clean strings.Builder
	for _, r := range strings.ToLower(shortID) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			clean.WriteRune(r)
		}
	}
	slug := clean.String()
	if slug == "" {
		slug = "task"
	}
	return prefix + "/" + slug
}

func (s *Scheduler) intelMatchLessons(ctx context.Context, task domain.Task, effectiveRepo string, limit int) []domain.QualityLesson {
	raw, err := s.store.GetKV(ctx, intelLessonsKVKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	var all []domain.QualityLesson
	if err := json.Unmarshal([]byte(raw), &all); err != nil || len(all) == 0 {
		return nil
	}

	taskProj := strings.ToLower(strings.TrimSpace(task.SourceProject))
	taskRepoNorm := intelNormalizePath(effectiveRepo)
	taskRepoBase := strings.ToLower(filepath.Base(filepath.Clean(effectiveRepo)))
	if effectiveRepo == "" {
		taskRepoBase = ""
	}
	taskRepoLabel := intelNormalizeRepoLabel(task.RepoLabel)
	taskTokens := intelTokenize(task.Title + "\n" + task.Description + "\n" + task.SourceProject)

	type intelScoredLesson struct {
		lesson domain.QualityLesson
		score  float64
	}
	matched := make([]intelScoredLesson, 0, len(all))

	for _, ls := range all {
		if !ls.Enabled {
			continue
		}
		score := 0.0
		lsProj := strings.ToLower(strings.TrimSpace(ls.Project))
		lsRepo := strings.TrimSpace(ls.Repo)
		lsRepoNorm := intelNormalizePath(lsRepo)
		lsRepoLower := strings.ToLower(lsRepo)

		if lsProj != "" && taskProj != "" && (lsProj == taskProj || strings.Contains(taskProj, lsProj) || strings.Contains(lsProj, taskProj)) {
			score += 3.0
		}
		if lsRepo != "" {
			if (taskRepoNorm != "" && lsRepoNorm == taskRepoNorm) ||
				(taskRepoBase != "" && (lsRepoLower == taskRepoBase || strings.Contains(lsRepoNorm, "/"+taskRepoBase))) ||
				(taskRepoLabel != "" && strings.Contains(lsRepoLower, taskRepoLabel)) {
				score += 3.0
			}
		}

		lsTokens := intelTokenize(ls.Title + "\n" + ls.Rule)
		sim := intelCosineSimilarity(taskTokens, lsTokens)
		if sim >= 0.12 {
			score += sim * 4.0
		}

		// Global lessons with no project/repo restriction match when they have any keyword relevance
		if score <= 0 && lsProj == "" && lsRepo == "" && sim >= 0.08 {
			score = 0.5 + sim
		}
		if score > 0 {
			matched = append(matched, intelScoredLesson{lesson: ls, score: score})
		}
	}

	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].score != matched[j].score {
			return matched[i].score > matched[j].score
		}
		if matched[i].lesson.EvidenceCount != matched[j].lesson.EvidenceCount {
			return matched[i].lesson.EvidenceCount > matched[j].lesson.EvidenceCount
		}
		return matched[i].lesson.ID < matched[j].lesson.ID
	})

	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	out := make([]domain.QualityLesson, 0, len(matched))
	for _, item := range matched {
		out = append(out, item.lesson)
	}
	return out
}

func intelFallbackStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func intelIsProductRequirement(task domain.Task) bool {
	catLow := strings.ToLower(strings.TrimSpace(task.SourceCategory))
	if strings.Contains(catLow, "bug") || strings.Contains(catLow, "缺陷") {
		return false
	}
	if task.Source == domain.SourceYunxiao {
		return true
	}
	if strings.Contains(catLow, "req") || strings.Contains(catLow, "需求") || strings.Contains(catLow, "story") || strings.Contains(catLow, "feature") {
		return true
	}
	combined := strings.ToLower(task.Title + " " + task.Description + " " + task.ExtraNotes)
	return intelContainsAny(combined, []string{"app端", "app开发", "客户端", "ios", "android", "算法", "模型", "推荐", "前端", "联调", "产品需求"})
}

func intelDefaultSplitRoleID(roles []domain.SplitRoleConfig) string {
	for _, r := range roles {
		if r.OwnerScope == "self" && strings.TrimSpace(r.ID) != "" {
			return r.ID
		}
	}
	if len(roles) > 0 && strings.TrimSpace(roles[0].ID) != "" {
		return roles[0].ID
	}
	return "backend_self"
}

func intelNormalizeSplitRole(raw string) string {
	return intelNormalizeSplitRoleWithCfg(raw, domain.AppSettings{})
}

func intelNormalizeSplitRoleWithCfg(raw string, cfg domain.AppSettings) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	roles := cfg.EffectiveSplitRoles()
	if s == "" {
		return intelDefaultSplitRoleID(roles)
	}
	// 1. Exact ID match against configured roles (supports all user-added custom roles!)
	for _, r := range roles {
		if strings.EqualFold(r.ID, s) {
			return r.ID
		}
	}
	// 2. Exact case-insensitive label match across ALL configured roles first (prevents short-prefix hijack!)
	for _, r := range roles {
		lblLow := strings.ToLower(strings.TrimSpace(r.Label))
		if lblLow != "" && s == lblLow {
			return r.ID
		}
	}
	// 3. Partial label match: require >=2 runes on both sides; prefer longest contained label; allow reverse
	//    containment (lblLow contains s) ONLY when unique across all configured roles.
	if len([]rune(s)) >= 2 {
		bestID := ""
		bestLen := 0
		for _, r := range roles {
			lblLow := strings.ToLower(strings.TrimSpace(r.Label))
			rl := len([]rune(lblLow))
			if rl >= 2 && strings.Contains(s, lblLow) && rl > bestLen {
				bestID = r.ID
				bestLen = rl
			}
		}
		if bestID != "" {
			return bestID
		}
		var revMatches []string
		for _, r := range roles {
			lblLow := strings.ToLower(strings.TrimSpace(r.Label))
			if len([]rune(lblLow)) >= 2 && strings.Contains(lblLow, s) {
				revMatches = append(revMatches, r.ID)
			}
		}
		if len(revMatches) == 1 {
			return revMatches[0]
		}
	}
	// 4. Built-in synonym normalization (legacy compatibility)
	switch {
	case s == "app" || strings.Contains(s, "app") || strings.Contains(s, "ios") || strings.Contains(s, "android") || strings.Contains(s, "客户端") || strings.Contains(s, "移动"):
		return "app"
	case s == "algorithm" || s == "algo" || strings.Contains(s, "算法") || strings.Contains(s, "算法模型") || strings.Contains(s, "大模型") || strings.Contains(s, "推荐") || strings.Contains(s, "视觉"):
		return "algorithm"
	case s == "backend_other" || strings.Contains(s, "其他服务") || strings.Contains(s, "其他后端") || strings.Contains(s, "协作服务"):
		return "backend_other"
	case s == "backend_self" || s == "backend" || s == "self" || strings.Contains(s, "后端") || strings.Contains(s, "服务端") || strings.Contains(s, "自己"):
		return "backend_self"
	case s == "frontend" || s == "web" || strings.Contains(s, "前端") || strings.Contains(s, "后台页面") || strings.Contains(s, "h5") || strings.Contains(s, "web"):
		return "frontend"
	case s == "qa" || s == "test" || strings.Contains(s, "测试") || strings.Contains(s, "qa"):
		return "qa"
	default:
		// Preserve custom ASCII role IDs instead of silently clobbering them to default
		isASCIIKey := len(s) >= 2 && len(s) <= 40
		for _, ch := range s {
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-') {
				isASCIIKey = false
				break
			}
		}
		if isASCIIKey {
			return s
		}
		return intelDefaultSplitRoleID(roles)
	}
}

func intelSplitRoleLabel(role string) string {
	return intelSplitRoleLabelWithCfg(role, domain.AppSettings{})
}

func intelSplitRoleLabelWithCfg(role string, cfg domain.AppSettings) string {
	norm := intelNormalizeSplitRoleWithCfg(role, cfg)
	for _, r := range cfg.EffectiveSplitRoles() {
		if strings.EqualFold(r.ID, norm) && strings.TrimSpace(r.Label) != "" {
			return r.Label
		}
	}
	switch norm {
	case "app":
		return "APP 开发"
	case "algorithm":
		return "算法支持"
	case "backend_self":
		return "后端（自己）"
	case "backend_other":
		return "后端（其他服务）"
	case "frontend":
		return "前端 / Web"
	case "qa":
		return "测试验收"
	default:
		if trimmed := strings.TrimSpace(role); trimmed != "" {
			return trimmed
		}
		return "其他协作"
	}
}

func intelSplitRoleOwnerWithCfg(role string, cfg domain.AppSettings) string {
	norm := intelNormalizeSplitRoleWithCfg(role, cfg)
	for _, r := range cfg.EffectiveSplitRoles() {
		if strings.EqualFold(r.ID, norm) {
			if r.OwnerScope == "self" {
				return "self"
			}
			return "other"
		}
	}
	if norm == "backend_self" {
		return "self"
	}
	return "other"
}

type intelSplitRefFile struct {
	Name        string
	Path        string
	IsImage     bool
	IsBinaryDoc bool
	TextExcerpt string
}

func intelCollectSplitReferenceFiles(task domain.Task, explicitPaths []string, explicitOnly bool) []intelSplitRefFile {
	var rawPaths []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		key := strings.ToLower(filepath.Clean(p))
		if seen[key] {
			return
		}
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() <= 0 {
			return
		}
		seen[key] = true
		rawPaths = append(rawPaths, p)
	}
	for _, p := range explicitPaths {
		add(p)
	}
	if !explicitOnly {
		for _, att := range task.Attachments {
			add(att.StoredPath)
		}
		for _, m := range task.SourceMedia {
			add(m.LocalPath)
		}
	}
	if len(rawPaths) > 12 {
		rawPaths = rawPaths[:12]
	}

	const maxTotalText = 9000
	const maxPerFileText = 3500
	usedText := 0
	var out []intelSplitRefFile
	for _, p := range rawPaths {
		ext := strings.ToLower(filepath.Ext(p))
		name := filepath.Base(p)
		isImg := ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".gif" || ext == ".bmp"
		isBinDoc := ext == ".pdf" || ext == ".docx" || ext == ".doc" || ext == ".xlsx" || ext == ".pptx"
		item := intelSplitRefFile{Name: name, Path: p, IsImage: isImg, IsBinaryDoc: isBinDoc}
		if !isImg && !isBinDoc && usedText < maxTotalText {
			if data, err := os.ReadFile(p); err == nil && len(data) > 0 && utf8.Valid(data) && !bytes.ContainsRune(data[:min(len(data), 512)], 0) {
				remain := maxTotalText - usedText
				lim := maxPerFileText
				if remain < lim {
					lim = remain
				}
				excerpt := intelTruncateRunes(strings.TrimSpace(string(data)), lim)
				if excerpt != "" {
					item.TextExcerpt = excerpt
					usedText += len([]rune(excerpt))
				}
			}
		}
		out = append(out, item)
	}
	return out
}

func intelEnforceLockedSplitRoles(prop *domain.SubtaskSplitProposal, lockedRoles []string, task domain.Task, cfg domain.AppSettings) {
	if prop == nil || len(lockedRoles) == 0 {
		return
	}
	allowed := make(map[string]bool, len(lockedRoles))
	for _, r := range lockedRoles {
		allowed[r] = true
	}
	origToNew := make(map[int]int, len(prop.Items))
	kept := make([]domain.SubtaskSplitItem, 0, len(prop.Items))
	present := make(map[string]bool, len(lockedRoles))
	for origIdx, it := range prop.Items {
		role := intelNormalizeSplitRoleWithCfg(it.Role, cfg)
		// Never discard a user-locked draft item even if its role wasn't checked in lockedRoles.
		if !it.Locked && !allowed[role] {
			continue
		}
		it.Role = role
		origToNew[origIdx] = len(kept)
		kept = append(kept, it)
		present[role] = true
	}
	for i := range kept {
		if mapped, ok := origToNew[kept[i].DependsOnIndex]; ok && mapped != i {
			kept[i].DependsOnIndex = mapped
		} else {
			kept[i].DependsOnIndex = -1
		}
	}
	// Ensure every user-locked role has at least one item even if the model omitted it.
	shortTitle := intelTruncateRunes(strings.TrimSpace(task.Title), 36)
	for _, r := range lockedRoles {
		if present[r] {
			continue
		}
		ownerScope := intelSplitRoleOwnerWithCfg(r, cfg)
		lbl := intelSplitRoleLabelWithCfg(r, cfg)
		kept = append(kept, domain.SubtaskSplitItem{
			Role:             r,
			RoleLabel:        lbl,
			OwnerScope:       ownerScope,
			Title:            fmt.Sprintf("%s-%s", strings.Split(lbl, "（")[0], shortTitle),
			Description:      fmt.Sprintf("配合「%s」完成%s侧改造与联调验证。", shortTitle, lbl),
			Rationale:        "按用户已锁定的涉及端补充生成",
			DependsOnIndex:   -1,
			WorkitemCategory: "Task",
		})
	}
	prop.Items = kept
}

// intelMergeLockedDraftItems guarantees that any user-locked draft items (Locked == true) are preserved verbatim
// during incremental re-split without duplication, while keeping newly generated/refined items intact.
func intelMergeLockedDraftItems(prop *domain.SubtaskSplitProposal, draftItems []domain.SubtaskSplitItem, cfg domain.AppSettings) {
	if prop == nil || len(draftItems) == 0 {
		return
	}
	var locked []domain.SubtaskSplitItem
	for _, it := range draftItems {
		if it.Locked && strings.TrimSpace(it.Title) != "" {
			it.Locked = true
			locked = append(locked, it)
		}
	}
	if len(locked) == 0 {
		return
	}

	normKey := func(role, title string) string {
		r := intelNormalizeSplitRoleWithCfg(role, cfg)
		t := strings.ToLower(strings.TrimSpace(title))
		return r + "\x00" + t
	}

	// Build final list: keep locked items verbatim in their relative slots, replace matching AI echoes, append new unlocked items.
	lockedByKey := make(map[string][]int, len(locked))
	lockedByRole := make(map[string][]int, len(locked))
	// Record each locked item's predecessor identity from the previous draftItems slice so DependsOnIndex remaps accurately.
	lockedPredKey := make(map[int]string, len(locked))
	for i, l := range locked {
		k := normKey(l.Role, l.Title)
		lockedByKey[k] = append(lockedByKey[k], i)
		r := intelNormalizeSplitRoleWithCfg(l.Role, cfg)
		lockedByRole[r] = append(lockedByRole[r], i)
		if l.DependsOnIndex >= 0 && l.DependsOnIndex < len(draftItems) {
			pred := draftItems[l.DependsOnIndex]
			lockedPredKey[i] = normKey(pred.Role, pred.Title)
		}
	}
	usedLocked := make(map[int]bool, len(locked))
	var merged []domain.SubtaskSplitItem
	mergedLockedOrigIdx := make(map[int]int, len(locked)) // mergedIndex (pre-prepend) -> index in locked[]
	origToMerged := make(map[int]int, len(prop.Items))
	for origIdx, it := range prop.Items {
		k := normKey(it.Role, it.Title)
		matchedLocked := -1
		for _, lIdx := range lockedByKey[k] {
			if !usedLocked[lIdx] {
				matchedLocked = lIdx
				break
			}
		}
		if matchedLocked < 0 {
			// Also match if same role and high title overlap (AI slightly reworded a locked item)
			r := intelNormalizeSplitRoleWithCfg(it.Role, cfg)
			itT := strings.ToLower(strings.TrimSpace(it.Title))
			for _, lIdx := range lockedByRole[r] {
				if usedLocked[lIdx] {
					continue
				}
				lt := strings.ToLower(strings.TrimSpace(locked[lIdx].Title))
				ltRunes := len([]rune(lt))
				itRunes := len([]rune(itT))
				if lt == itT || (ltRunes >= 6 && strings.Contains(itT, lt)) || (itRunes >= 6 && strings.Contains(lt, itT)) {
					matchedLocked = lIdx
					break
				}
			}
		}
		if matchedLocked >= 0 {
			usedLocked[matchedLocked] = true
			origToMerged[origIdx] = len(merged)
			mergedLockedOrigIdx[len(merged)] = matchedLocked
			merged = append(merged, locked[matchedLocked])
			continue
		}
		origToMerged[origIdx] = len(merged)
		merged = append(merged, it)
	}
	// Prepend any locked items the AI omitted completely.
	var prepended []domain.SubtaskSplitItem
	var prependedOrigIdx []int
	for i, l := range locked {
		if !usedLocked[i] {
			prepended = append(prepended, l)
			prependedOrigIdx = append(prependedOrigIdx, i)
		}
	}
	shift := len(prepended)
	if shift > 0 {
		for i := range merged {
			if merged[i].Locked {
				continue
			}
			if mapped, ok := origToMerged[merged[i].DependsOnIndex]; ok {
				merged[i].DependsOnIndex = mapped + shift
			} else if merged[i].DependsOnIndex >= 0 {
				merged[i].DependsOnIndex = -1
			}
		}
		shiftedLockedOrig := make(map[int]int, len(mergedLockedOrigIdx)+shift)
		for i, lIdx := range prependedOrigIdx {
			shiftedLockedOrig[i] = lIdx
		}
		for mi, lIdx := range mergedLockedOrigIdx {
			shiftedLockedOrig[mi+shift] = lIdx
		}
		mergedLockedOrigIdx = shiftedLockedOrig
		merged = append(prepended, merged...)
	} else {
		for i := range merged {
			if merged[i].Locked {
				continue
			}
			if mapped, ok := origToMerged[merged[i].DependsOnIndex]; ok && mapped != i {
				merged[i].DependsOnIndex = mapped
			} else {
				merged[i].DependsOnIndex = -1
			}
		}
	}
	// Remap locked items' DependsOnIndex by predecessor (role, title) in the final merged list.
	finalKeyToIdx := make(map[string]int, len(merged))
	for i, it := range merged {
		k := normKey(it.Role, it.Title)
		if _, exists := finalKeyToIdx[k]; !exists {
			finalKeyToIdx[k] = i
		}
	}
	for mi, lIdx := range mergedLockedOrigIdx {
		pk := lockedPredKey[lIdx]
		if pk == "" {
			merged[mi].DependsOnIndex = -1
			continue
		}
		if targetIdx, ok := finalKeyToIdx[pk]; ok && targetIdx != mi {
			merged[mi].DependsOnIndex = targetIdx
		} else {
			merged[mi].DependsOnIndex = -1
		}
	}
	// Break out-of-range links, self-loops, and multi-node cycles cleanly.
	sanitized := intelSanitizeSplitDeps(merged)
	for i := range merged {
		merged[i].DependsOnIndex = sanitized[i]
	}
	prop.Items = merged
}

// intelValidateSplitProposal runs deterministic self-contradiction and grounding checks across proposed items.
func intelValidateSplitProposal(prop *domain.SubtaskSplitProposal, codeInspected bool, cfg domain.AppSettings) {
	if prop == nil || len(prop.Items) == 0 {
		return
	}
	for i := range prop.Items {
		prop.Items[i].Warning = ""
	}

	type roleDenyRule struct {
		targetRoles []string
		roleName    string
		cues        []string
	}
	denyRules := []roleDenyRule{
		{
			targetRoles: []string{"app", "frontend"},
			roleName:    "前端/APP",
			cues:        []string{"前端无需", "无需前端", "app无需", "app 无需", "无需app", "无需 app", "客户端无需", "无需客户端", "前端不需要", "app不需要", "app 不需要", "不涉及app", "不涉及 app", "不涉及前端", "前端无改动", "app无改动", "app 无改动", "前端无需额外适配"},
		},
		{
			targetRoles: []string{"algorithm"},
			roleName:    "算法",
			cues:        []string{"算法无需", "无需算法", "算法不需要", "不涉及算法", "算法无改动", "算法侧无需"},
		},
		{
			targetRoles: []string{"backend_other"},
			roleName:    "其他后端服务",
			cues:        []string{"其他服务无需", "不涉及其他后端", "其他后端无需", "仅需单人后端"},
		},
	}

	addWarning := func(msg string) {
		for _, w := range prop.Warnings {
			if w == msg {
				return
			}
		}
		prop.Warnings = append(prop.Warnings, msg)
	}

	// 1. Cross-item contradiction check (e.g. #1 claims "前端无需额外适配" while #2 creates an APP task).
	for i, it := range prop.Items {
		textLow := strings.ToLower(it.Description + "\n" + it.Acceptance + "\n" + it.Rationale)
		for _, rule := range denyRules {
			matchedCue := ""
			for _, cue := range rule.cues {
				if strings.Contains(textLow, cue) {
					matchedCue = cue
					break
				}
			}
			if matchedCue == "" {
				continue
			}
			for j, other := range prop.Items {
				if i == j {
					continue
				}
				otherRole := intelNormalizeSplitRoleWithCfg(other.Role, cfg)
				hitRole := false
				for _, tr := range rule.targetRoles {
					if otherRole == tr {
						hitRole = true
						break
					}
				}
				if hitRole {
					wMsg := fmt.Sprintf("自检发现矛盾：#%d 提到「%s」，但 #%d 又拆出了 %s 子任务，建议确认是否需要删除 #%d", i+1, matchedCue, j+1, intelSplitRoleLabelWithCfg(otherRole, cfg), j+1)
					addWarning(wMsg)
					if prop.Items[j].Warning == "" {
						prop.Items[j].Warning = fmt.Sprintf("与 #%d 描述存在矛盾（#%d 提到「%s」），请核实是否多余", i+1, i+1, matchedCue)
					}
				}
			}
		}
	}

	// 2. Duplicate role + near-identical title check & missing grounding evidence check.
	seenTitle := map[string]int{}
	for i, it := range prop.Items {
		k := intelNormalizeSplitRoleWithCfg(it.Role, cfg) + "|" + strings.ToLower(strings.TrimSpace(it.Title))
		if prevIdx, dup := seenTitle[k]; dup {
			wMsg := fmt.Sprintf("#%d 与 #%d 角色和标题重复，请核对是否合并", prevIdx+1, i+1)
			addWarning(wMsg)
			if prop.Items[i].Warning == "" {
				prop.Items[i].Warning = fmt.Sprintf("与 #%d 疑似重复", prevIdx+1)
			}
		} else {
			seenTitle[k] = i
		}
		if codeInspected && prop.Engine != "内置规则" && strings.TrimSpace(it.Rationale) == "" && !it.Locked {
			if prop.Items[i].Warning == "" {
				prop.Items[i].Warning = "未给出具体代码/接口改动依据，建议人工核对"
			}
		}
	}
}

func intelBuildSplitPromptWithContext(task domain.Task, mode string, cfg domain.AppSettings, yxCtx sources.YunxiaoSplitContext) string {
	return intelBuildSplitPromptWithOptions(task, mode, cfg, yxCtx, domain.SplitProposalOptions{Mode: mode}, nil, nil, "", nil, "", nil, false)
}

func intelAppendSplitCodeReposSection(b *strings.Builder, codeMode string, codeRepos []intelSplitRepoTarget, allConfiguredRepos []domain.RepoEntry) {
	if len(codeRepos) == 0 {
		return
	}
	if codeMode == "auto" {
		b.WriteString("\n【AI 自动识别仓库 · 可查证本地代码库清单】\n")
		b.WriteString("请先对照各仓库用途说明与需求判断最相关的 1~3 个活跃仓库，再用 Read/Grep/Glob 在对应路径下做精准只读核查（切勿修改文件）：\n")
	} else {
		b.WriteString("\n【用户指定查证代码库（可跨仓库核实上下游接口与调用链，切勿修改文件）】\n")
	}
	for _, r := range codeRepos {
		if desc := strings.TrimSpace(r.Description); desc != "" {
			b.WriteString(fmt.Sprintf("- %s：%s（用途：%s）\n", r.Name, r.Path, desc))
		} else {
			b.WriteString(fmt.Sprintf("- %s：%s\n", r.Name, r.Path))
		}
	}

	// When the user selected a parent workspace directory (e.g. D:/赢他科技), surface registered active sub-repos
	// inside it so the AI navigates straight to the right active service instead of stumbling into legacy folders!
	if codeMode != "auto" && len(allConfiguredRepos) > 0 {
		var activeChildren []domain.RepoEntry
		seenChild := map[string]bool{}
		for _, target := range codeRepos {
			if target.IsGit {
				continue
			}
			for _, cr := range allConfiguredRepos {
				if cr.ExcludeFromSplit || !intelRepoPathIsAncestor(target.Path, cr.Path) {
					continue
				}
				k := strings.ToLower(filepath.Clean(cr.Path))
				if seenChild[k] {
					continue
				}
				seenChild[k] = true
				activeChildren = append(activeChildren, cr)
			}
		}
		if len(activeChildren) > 0 {
			b.WriteString("\n【所选工作区下的活跃子仓库清单（请按业务用途精准进入对应子仓查证）】\n")
			for _, cr := range activeChildren {
				if desc := strings.TrimSpace(cr.Description); desc != "" {
					b.WriteString(fmt.Sprintf("- %s：%s（用途：%s）\n", cr.Name, cr.Path, desc))
				} else {
					b.WriteString(fmt.Sprintf("- %s：%s\n", cr.Name, cr.Path))
				}
			}
		}
	}

	// Explicitly forbid reading/citing any repo the user marked ExcludeFromSplit (e.g. deprecated/legacy repos)
	var excluded []domain.RepoEntry
	selectedKeys := map[string]bool{}
	for _, r := range codeRepos {
		selectedKeys[strings.ToLower(filepath.Clean(r.Path))] = true
	}
	for _, cr := range allConfiguredRepos {
		if !cr.ExcludeFromSplit {
			continue
		}
		// If the user explicitly picked this exact excluded repo by itself, honor their explicit selection.
		if codeMode != "auto" && selectedKeys[strings.ToLower(filepath.Clean(cr.Path))] {
			continue
		}
		excluded = append(excluded, cr)
	}
	if len(excluded) > 0 {
		b.WriteString("\n【严禁查证/忽略的归档或老旧仓库（最高约束）】以下仓库已由用户标记为不参与 AI 拆单，切勿读取、检索、引用其源码，也绝不可将其作为拆单或派单依据：\n")
		for _, er := range excluded {
			if desc := strings.TrimSpace(er.Description); desc != "" {
				b.WriteString(fmt.Sprintf("- %s（%s）：%s\n", er.Name, er.Path, desc))
			} else {
				b.WriteString(fmt.Sprintf("- %s（%s）\n", er.Name, er.Path))
			}
		}
	}
}

func intelBuildSplitPromptWithOptions(
	task domain.Task,
	mode string,
	cfg domain.AppSettings,
	yxCtx sources.YunxiaoSplitContext,
	opts domain.SplitProposalOptions,
	lockedRoles []string,
	files []intelSplitRefFile,
	projectRules string,
	historyExamples []string,
	codeMode string,
	codeRepos []intelSplitRepoTarget,
	hasVisualFiles bool,
) string {
	inspectCode := len(codeRepos) > 0
	if opts.AnalyzeOnly {
		return intelBuildPreflightOnlyPrompt(task, cfg, yxCtx, opts, files, projectRules, codeMode, codeRepos, hasVisualFiles)
	}
	if mode != "requirement" {
		var b strings.Builder
		b.WriteString("请以客观、干脆、清晰的工作项表述，把下面的任务拆成 2~5 个可执行子任务，并标好先后顺序。直接写清楚做什么和怎么验，不要写聊天喊话、客套话或「拆分依据」「根据分析」这类套话。\n")
		if inspectCode {
			b.WriteString("【硬性时间与只读查证预算（必须严格遵守）】\n")
			b.WriteString("- 你当前处于只读代码查证模式，最多只能执行 **2 轮只读工具调用（总计不超过 4 次 rg/Grep/Read）**！\n")
			b.WriteString("- 第 1 轮：定位最相关的 1~2 个仓库入口文件；第 2 轮：只读 1~3 个核心源码文件（跳过 AGENTS.md / CLAUDE.md / codex-steering / 测试文件）。\n")
			b.WriteString("- 读完后**立即停止继续探索**，直接输出严格合法的 JSON（绝不展开第 3 轮检索；严禁调用 subagent/swarm/workflow/schedule，也不要修改任何文件）。\n")
			intelAppendSplitCodeReposSection(&b, codeMode, codeRepos, cfg.Repos)
		}
		b.WriteString("要求只输出严格合法的 JSON 对象：\n")
		b.WriteString(`{"rationale":"一句话简短说明拆分思路","items":[{"title":"子任务标题（简洁）","description":"简明写清楚要做什么（自然口吻；多项内容用 \\n 逐条换行写列表，关键小标题用 **加粗**，禁止把 1) 2) 挤在同一行）","acceptance":"具体的核对要点（多条必须用 \\n 逐条换行，如 1. ...\\n2. ...，可留空）","rationale":"一句话改动依据（如定位到的模块/文件）","dependsOnIndex":-1}]}` + "\n")
		b.WriteString("其中 dependsOnIndex 为 -1 表示可并行无前置依赖，为 0..i-1 表示依赖前面对应下标的子任务。\n\n")
		intelAppendSplitSharedContext(&b, task, cfg, opts, files, projectRules, historyExamples, hasVisualFiles)
		return b.String()
	}

	cfgRoles := cfg.EffectiveSplitRoles()
	isServerScoped, serverScopeReason := intelDetectServerScopedSubtask(task)
	suppressAppRole := isServerScoped && !intelPromptExplicitlyRequestsApp(opts, lockedRoles)
	roleIDs := make([]string, 0, len(cfgRoles))
	roleIDCodes := make([]string, 0, len(cfgRoles))
	selfRoleCodes := make([]string, 0, len(cfgRoles))
	roleDescs := make([]string, 0, len(cfgRoles))
	for _, r := range cfgRoles {
		if suppressAppRole && intelIsAppLikeSplitRole(r.ID, r.Label) {
			continue
		}
		roleIDs = append(roleIDs, r.ID)
		roleIDCodes = append(roleIDCodes, "`"+r.ID+"`")
		ownerTxt := "他人协作"
		if r.OwnerScope == "self" {
			ownerTxt = "本人负责"
			selfRoleCodes = append(selfRoleCodes, "`"+r.ID+"`")
		}
		roleDescs = append(roleDescs, fmt.Sprintf("%s（role=%s，%s）", r.Label, r.ID, ownerTxt))
	}
	primarySelfRole := intelDefaultSplitRoleID(cfgRoles)
	memberProfiles := cfg.EffectiveSplitMemberProfiles()
	hasColleagueProfiles := false
	for _, mp := range memberProfiles {
		isSelfOnly := len(mp.Roles) > 0
		for _, rk := range mp.Roles {
			if intelSplitRoleOwnerWithCfg(rk, cfg) != "self" {
				isSelfOnly = false
				break
			}
		}
		if !isSelfOnly && (yxCtx.CurrentUserID == "" || !strings.EqualFold(mp.ID, yxCtx.CurrentUserID)) &&
			(yxCtx.CurrentUserName == "" || !strings.EqualFold(mp.Name, yxCtx.CurrentUserName)) {
			hasColleagueProfiles = true
			break
		}
	}

	if opts.AnalyzeOnly {
		return intelBuildPreflightOnlyPrompt(task, cfg, yxCtx, opts, files, projectRules, codeMode, codeRepos, hasVisualFiles)
	}

	var b strings.Builder
	b.WriteString("请作为研发技术负责人，把下面的产品需求拆解为边界清晰、可独立推进的 1~6 个云效子任务，并标注合理的先后依赖关系。\n\n")
	b.WriteString("【拆分原则与稳定性要求】\n")
	b.WriteString("1. 绝不靠猜硬拆端：必须基于需求原文、评论结论、附件文档、项目分工规则或已查证的代码事实来判断涉及哪些端。只有确有改动需求时才拆出对应角色；纯后端改动不要生造 APP/前端/算法任务；常规测试回归不要拆 `qa`。\n")
	b.WriteString("2. 严禁自相矛盾：如果某条后端子任务写明「接口兼容、前端/APP 无需改动」，就绝不要同时再拆一条 APP/前端子任务。\n")
	b.WriteString("3. 每个子任务都必须提供两项本地审阅依据（仅在本地界面供参考，绝不写入云效工单）：`rationale` 用 1 句简短事实说明「为什么需要该端改动」（例如「bffoona 活动标签接口未透传 refresh 参数，APP 已通用传参」）；`assigneeReason` 用 1 句简短话说明「为什么指派给该负责人」（对照下方【团队成员分工说明】的具体职责匹配点，例如「分工说明明确其主责 bffoona 社区/接口层及后台管理」）。\n")
	if hasColleagueProfiles {
		b.WriteString(fmt.Sprintf("4. 按成员分工精准指派（禁止习惯性全派给自己）：当前用户作为技术负责人接收原单并拆单，**严禁因为原单当前指派在自己名下或本机有对应代码库，就把子单默认归成 `%s`（`ownerScope: \"self\"`）或指派给本人**。只要下方【团队成员分工说明】中有更明确负责该模块/服务的同事，必须优先指派给该同事（填写其 `assigneeName` / `assigneeId`，并把 `role` 与 `ownerScope` 设为其对应的协作角色如 `backend_other`/`algorithm`、`ownerScope: \"other\"`）。当当前用户偏统筹/SE、而同事是具体模块的主责或协防执行人时，具体开发/排查子单优先分给执行同事；仅当确属本人直接承担且无更合适执行同事时才归给 `%s`。若整单仅需单人（本人或某位同事）独立完成、无需拆分协作，直接只输出 1 条，方便界面一键「不拆·自研」或「不拆并转派原单」。\n", primarySelfRole, primarySelfRole))
	} else {
		b.WriteString(fmt.Sprintf("4. 仅本人开发的单人需求直接给 1 条：如果只需我自己完成开发、不涉及其他同事协作，请只输出 1 条 `%s`（`ownerScope: \"self\"`），并在顶层 rationale 里说明直接用原需求单即可。\n", primarySelfRole))
	}
	if len(selfRoleCodes) > 0 {
		b.WriteString(fmt.Sprintf("5. 清晰区分归属：role 仅限下方「可用拆单端/角色清单」中的 %s；其中 ownerScope：%s 为 `self`，其余协作角色为 `other`；且 `role`、`ownerScope` 必须与最终选定的 `assigneeName` 在分工说明中的角色保持一致。\n", strings.Join(roleIDCodes, "、"), strings.Join(selfRoleCodes, "、")))
	} else {
		b.WriteString(fmt.Sprintf("5. 清晰区分归属：role 仅限下方「可用拆单端/角色清单」中的 %s；ownerScope 需严格与清单中的本人负责（`self`）/他人协作（`other`）保持一致。\n", strings.Join(roleIDCodes, "、")))
	}
	if suppressAppRole {
		b.WriteString(fmt.Sprintf("\n【当前单据范围边界（最高约束：上游拆转的服务端/云侧单，严禁反向拆出 APP/客户端子单）】\n- 检测到当前单据本身已经是其他端（如 App/客户端）从原需求拆出并转交给服务端/云侧承接的专项单（%s），App/客户端开发由上游团队独立负责。\n- 本次拆解**仅限服务端/云侧内部研发分工**（例如后端各模块、管理后台、算法支持等），**严禁再次拆出 `app`（APP/移动端/iOS/Android/客户端）子任务**；原文中提到的 App/客户端/老版本兼容仅作为接口契约与联调约束，不要反向给 App 建单。\n\n", serverScopeReason))
	}
	b.WriteString("6. 同一人负责的紧密耦合后端工作默认合为 1 条，除非涉及明显不同的服务模块或需要分阶段交付。\n")
	b.WriteString("7. 云效工单写法与三类排版风格（必须遵守）：`title`、`description`、`acceptance` 会直接同步创建为云效子任务单，必须使用客观、干脆、专业的工作项描述。严禁写成聊天或喊话语气——不要出现同事人名（如「请某某这边」「麻烦某某」），不要出现第一/第二人称指派或承诺（如「我会…」「我这边…」「由你负责」「和你们联调」「辛苦配合」），也不要把 `assigneeReason` / `rationale`、成员分工理由或「拆分依据」「为了支撑…」「赋能」「闭环」等套话写进 `description` / `acceptance`。系统会自动为云效正文套用对应的 `###` 章节结构，请你按 `workitemCategory` 输出对应风格的 `description` 与 `acceptance`（严禁把多项挤在同一行）：\n")
	b.WriteString("   - **Task（任务 · 默认研发交付）**：`description` 用无序圆点列表逐条换行（`- **要点名**：具体改动、接口/参数/数据口径或灰度兼容说明`），含多个主题/技术债项时先用 `#### 主题小节` 分组再列圆点；`acceptance` 用 `1. ...\\n2. ...` 逐条编号写可核验的验收标准，关键耗时/阈值/单号用 `**加粗**`（如 `**3 秒以内**`、`**WTFP-1755**`）。\n")
	b.WriteString("   - **Req（需求 · 产品/子需求）**：`description` 先用 1 句交代业务目标，再空一行用 `- **功能模块/规则**：功能范围与边界说明` 逐条列出；`acceptance` 用 `1. ...\\n2. ...` 写业务与交互验收标准。\n")
	b.WriteString("   - **Bug（缺陷 · 排查/修复）**：`description` 用 `- **问题现象**：...\\n- **排查范围**：核对日志、错误码分布、配置与近期变更...\\n- **修复与兼容**：具体修复、边界兜底与回滚要求` 逐条写清；`acceptance` 用 `1. ...\\n2. ...` 写根因证据、修复验证与回归要点。\n")
	b.WriteString("   - 统一细节：涉及服务名写入 `serviceName` 字段；服务名/接口路径/配置键可用反引号 `` ` ``；不要在 `description` 里重复写 `### 任务要求` 或 `### 验收标准`（系统会自动包装章节标题）。\n")
	b.WriteString("8. 依赖关系准确：例如 APP 依赖后端接口时 dependsOnIndex 指向后端下标，后端依赖算法接口时指向算法下标；可并行则为 -1。\n")
	if inspectCode {
		if codeMode == "auto" {
			b.WriteString("9. 【AI 自动识别仓库 + 只读代码查证 · 硬性时间与工具预算（必须严格遵守）】你拥有本地只读查证权限，但最多只能执行 **2 轮只读工具调用（总计不超过 4 次 rg/Grep/Read）**：\n")
			b.WriteString("   - 第 1 轮：从下方清单选出最相关的 1~2 个仓库，用 1 条 rg/Grep 定位核心入口文件；\n")
			b.WriteString("   - 第 2 轮：只读 1~3 个最关键的核心源码文件（跳过 AGENTS.md / CLAUDE.md / codex-steering / 测试文件与规范文档）；\n")
			b.WriteString("   - 读完后**立即停止继续探索**，直接一次性输出严格合法的 JSON（绝不展开第 3 轮检索；严禁调用 subagent/swarm/workflow/schedule 等异步派发工具，切勿修改任何文件，也不要等待人工审批；可在顶层 `inspectedRepos` 中列出实际查证的仓库名）。\n")
		} else {
			b.WriteString("9. 【多仓库只读代码查证 · 硬性时间与工具预算（必须严格遵守）】你拥有本地只读查证权限，但最多只能执行 **2 轮只读工具调用（总计不超过 4 次 rg/Grep/Read）**：\n")
			b.WriteString("   - 第 1 轮：在下方用户指定的仓库路径中，用 1 条 rg/Grep 定位核心接口、入参、字段或调用链文件；\n")
			b.WriteString("   - 第 2 轮：只读 1~3 个最关键的核心源码文件（跳过 AGENTS.md / CLAUDE.md / codex-steering / 测试文件与规范文档）；\n")
			b.WriteString("   - 读完后**立即停止继续探索**，直接一次性输出严格合法的 JSON（绝不展开第 3 轮检索；严禁调用 subagent/swarm/workflow/schedule 等异步派发工具，切勿修改任何文件，也不要等待人工审批）。\n")
		}
		intelAppendSplitCodeReposSection(&b, codeMode, codeRepos, cfg.Repos)
	}
	b.WriteString("\n【可用拆单端/角色清单】" + strings.Join(roleDescs, "、") + "\n")
	if len(memberProfiles) > 0 {
		b.WriteString("\n【团队成员分工说明（核心派单依据：请逐条对比每个子任务的所属模块/服务与成员分工，必须为每条子任务选出最合适的一位负责人写入 JSON 的 assigneeName / assigneeId，并同步对齐 role 与 ownerScope；严禁把人名写进 description/acceptance 正文）】\n")
		for _, mp := range memberProfiles {
			var metaParts []string
			if mp.ID != "" {
				metaParts = append(metaParts, "id="+mp.ID)
			}
			if len(mp.Roles) > 0 {
				var rLabels []string
				for _, rk := range mp.Roles {
					rLabels = append(rLabels, fmt.Sprintf("%s(%s)", intelSplitRoleLabelWithCfg(rk, cfg), rk))
				}
				metaParts = append(metaParts, "负责端="+strings.Join(rLabels, "/"))
			}
			metaSuffix := ""
			if len(metaParts) > 0 {
				metaSuffix = "（" + strings.Join(metaParts, "，") + "）"
			}
			respTxt := strings.TrimSpace(mp.Responsibility)
			if respTxt == "" {
				respTxt = "负责上述端相关需求开发"
			}
			b.WriteString(fmt.Sprintf("- %s%s：%s\n", mp.Name, metaSuffix, respTxt))
		}
	}
	if len(lockedRoles) > 0 {
		roleLabels := make([]string, 0, len(lockedRoles))
		for _, r := range lockedRoles {
			roleLabels = append(roleLabels, fmt.Sprintf("%s(%s)", intelSplitRoleLabelWithCfg(r, cfg), r))
		}
		b.WriteString("\n【已锁定涉及端（最高约束，必须严格遵守）】\n")
		b.WriteString("用户已明确锁定本次拆单仅包含以下端/角色：" + strings.Join(roleLabels, "、") + "。\n")
		b.WriteString("请严格只输出这些角色对应的子任务：禁止擅自新增未勾选的角色，也不要遗漏已勾选的角色。\n")
	}
	effPolicy := NormalizeSplitAmbiguityPolicy(opts.AmbiguityPolicy)
	if strings.TrimSpace(opts.AmbiguityPolicy) == "" {
		effPolicy = NormalizeSplitAmbiguityPolicy(cfg.SplitAmbiguityPolicy)
	}
	b.WriteString("\n【需求清晰度分析与澄清要求（每次必须输出 clarification 字段）】\n")
	b.WriteString("- 拆单前请先客观评估原需求是否存在**真正影响接口契约、数据口径、范围边界、权限规则或验收标准**的模糊/缺失点；需求已经清楚时不要硬凑挑刺，items 留空数组即可。\n")
	b.WriteString("- `severity` 分两档：`blocking`（不确认会导致返工或做偏的关键歧义）、`advisory`（可按默认方案推进但建议同步确认的细节）。\n")
	b.WriteString("- 每条问题的 `question`、`impact`、`defaultAssumption` 用自然直接的日常工作中文表达，不写套话、不出现「外包」字样；`suggestedOwner` 优先写产品/提出人姓名或具体对接端。\n")
	if opts.AnalyzeOnly {
		b.WriteString("- **本次为独立「需求预审」模式**：请重点输出完整的 `clarification` 分析，不要生成子任务草稿，`items` 一律输出空数组 `[]`。\n")
	} else if effPolicy == "clarify_first" && !opts.IgnoreAmbiguityBlock {
		b.WriteString("- **当前阻塞策略为「先澄清再出草稿」**：若存在 1 条及以上 `blocking` 级未确认歧义，请把 `clarification.clarity` 设为 `\"needs_clarification\"` 且 `items` 输出空数组 `[]`，等待人工确认后再拆；若无 `blocking` 歧义，则正常输出完整 `items`。\n")
	} else {
		b.WriteString("- **当前策略为「按默认假设先出草稿 + 醒目提醒」**：即使存在 `blocking` 歧义，也请先在 `clarification` 列出全部待确认点，并按每条的 `defaultAssumption` 正常输出完整的 `items` 草稿供审阅。\n")
	}
	if opts.ClarifyFollowUp {
		b.WriteString("- **本次为「需求预审多轮追问复核」（最高优先级）**：用户对上一轮列出的部分待澄清点提出了质疑、追问或补充线索（AI 上一轮可能存在误判或漏看代码/文档）。\n")
		b.WriteString("  1. 请结合用户本轮追问与现有代码/需求上下文**重新独立核实**每一条待澄清问题。\n")
		b.WriteString("  2. **凡是核实后确认不需要澄清的问题**（例如代码中已有明确实现/约定、原需求或评论中已有答案、或经用户补充后已无歧义），**必须从 `clarification.items` 中彻底移除（消除）**，并在 `clarification.dismissedItems` 中记录原问题 `question` 及一句简明核实依据 `reason`。\n")
		b.WriteString("  3. 仅将核实后**确实仍需澄清**的条目保留在 `clarification.items` 中（可按最新核实结果修正措辞或调整 `severity`）；若全部待澄清项均已消除，`clarification.items` 必须输出 `[]` 且 `clarification.clarity` 必须设为 `\"clear\"`。\n")
		b.WriteString("  4. 严禁硬凑或把已消除的问题换个说法重新塞回 `clarification.items`。\n")
	}
	if len(opts.Clarifications) > 0 {
		var resolvedLines, ignoredLines, openLines []string
		for _, c := range opts.Clarifications {
			q := strings.TrimSpace(c.Question)
			if q == "" {
				continue
			}
			if c.Ignored {
				ignoredLines = append(ignoredLines, fmt.Sprintf("- %s", q))
				continue
			}
			ans := strings.TrimSpace(c.Answer)
			if c.Resolved || ans != "" {
				if ans == "" {
					ans = intelFallbackStr(strings.TrimSpace(c.DefaultAssumption), "按默认方案推进")
				}
				resolvedLines = append(resolvedLines, fmt.Sprintf("- 问题：%s → 已确认结论：%s", q, ans))
			} else {
				openLines = append(openLines, fmt.Sprintf("- [%s] %s（默认假设：%s）", intelFallbackStr(c.Severity, "advisory"), q, intelFallbackStr(c.DefaultAssumption, "待定")))
			}
		}
		if len(resolvedLines) > 0 {
			b.WriteString("\n【已确认的需求澄清结论（最高约束，严格按此口径拆解，且不要再把已确认项重复列为未解决歧义）】\n")
			b.WriteString(strings.Join(resolvedLines, "\n") + "\n")
		}
		if len(ignoredLines) > 0 {
			b.WriteString("\n【评审人已主动忽略的条目（无需澄清，禁止再次提出）】\n")
			b.WriteString(strings.Join(ignoredLines, "\n") + "\n")
		}
		if len(openLines) > 0 && !opts.IgnoreAmbiguityBlock {
			if opts.ClarifyFollowUp {
				b.WriteString("\n【上一轮识别的待澄清问题清单（请结合本轮追问逐条核实：确认无需澄清的请从 items 移除并写入 dismissedItems，仍需澄清的保留）】\n")
			} else {
				b.WriteString("\n【此前识别但尚未确认的问题（如已有新评论覆盖或代码已明确请自动消解，否则可继续保留提醒）】\n")
			}
			b.WriteString(strings.Join(openLines, "\n") + "\n")
		}
	}

	b.WriteString("\n请只输出严格合法的 JSON 对象：\n")
	b.WriteString(fmt.Sprintf(`{"rationale":"一句话简短说明整体拆分思路与查证结论","clarification":{"clarity":"clear|minor_gaps|needs_clarification","summary":"一句话评估需求清晰度（如：核心链路明确，有 2 处数据口径建议开工前确认）","checkedFiles":["本次实际查证过的核心代码文件或附件名，没查代码留空数组"],"items":[{"severity":"blocking|advisory","confidence":"high|medium|low","question":"具体待确认问题","evidence":"一句事实依据（如引用原文缺口/评论/实际查证的代码类名）","impact":"不确认会影响哪端/什么","defaultAssumption":"不回复时的默认推进方案","suggestedOwner":"建议确认人/角色"}],"dismissedItems":[{"question":"复核后确认无需澄清并消除的原问题（无则留空数组）","reason":"一句话说明核实依据及为何无需澄清"}]},"items":[{"role":"%s","serviceName":"可选：目标服务/端名称","ownerScope":"self|other","assigneeName":"根据【团队成员分工说明】匹配到的最合适负责人姓名（配置了分工表时尽量必填）","assigneeId":"对应成员 id（如分工表中有提供则必填）","assigneeReason":"一句话说明为什么指派给该负责人（对照【团队成员分工说明】的具体匹配点，仅供本地审阅参考，绝不写入云效正文）","title":"简洁明确的子任务标题（含端/模块前缀，与最终负责端一致）","description":"工整自然的 Markdown 描述（写清本子单要做什么、接口/参数/数据口径与联调要求；多项必须用 \\n 逐条换行写列表并用 **加粗** 突出小标题或编号，严禁把 1) 2) 挤在一行；不含人名、指派依据及聊天口吻）","acceptance":"1~3条具体核对要点（多条必须用 \\n 逐条换行写成 1. ...\\n2. ...，可留空）","rationale":"一句话事实依据（说明为何该端需改动，仅本地参考）","dependsOnIndex":-1,"workitemCategory":"Task"}]}`, strings.Join(roleIDs, "|")) + "\n")
	var subAllowedCats []string
	if len(yxCtx.WorkitemTypes) > 0 {
		seenSubCat := map[string]bool{}
		for _, cat := range []string{"Task", "Req", "Bug"} {
			for _, wt := range yxCtx.WorkitemTypes {
				if wt.SubCompatible && strings.EqualFold(strings.TrimSpace(wt.Category), cat) && !seenSubCat[cat] {
					seenSubCat[cat] = true
					subAllowedCats = append(subAllowedCats, cat)
				}
			}
		}
		for _, wt := range yxCtx.WorkitemTypes {
			cat := strings.TrimSpace(wt.Category)
			if wt.SubCompatible && cat != "" && !seenSubCat[cat] {
				seenSubCat[cat] = true
				subAllowedCats = append(subAllowedCats, cat)
			}
		}
	}
	if len(subAllowedCats) == 1 && subAllowedCats[0] == "Task" {
		b.WriteString("工作项大类规则：当前云效父单仅允许挂载 \"Task\"（任务）作为子项，所有条目的 workitemCategory 必须填 \"Task\"，严禁填 \"Req\" 或 \"Bug\"（否则云效无法建立父子子项关系）。\n\n")
	} else if len(subAllowedCats) > 0 {
		quoted := make([]string, 0, len(subAllowedCats))
		hasTask := false
		for _, c := range subAllowedCats {
			quoted = append(quoted, `"`+c+`"`)
			if c == "Task" {
				hasTask = true
			}
		}
		if hasTask {
			b.WriteString(fmt.Sprintf("工作项大类规则：当前云效父单允许挂载为子项的工作项大类仅限 %s；研发拆分子任务 workitemCategory 默认一律填 \"Task\"（任务），不要因为父单是产品需求就照抄 \"Req\"，严禁填写上述范围外的大类（否则云效无法建立父子子项关系）。\n\n", strings.Join(quoted, " / ")))
		} else {
			b.WriteString(fmt.Sprintf("工作项大类规则：当前云效父单允许挂载为子项的工作项大类仅限 %s，所有条目的 workitemCategory 必须从上述允许范围中选择（优先 %s），严禁填写范围外的大类（否则云效无法建立父子子项关系）。\n\n", strings.Join(quoted, " / "), quoted[0]))
		}
	} else {
		b.WriteString("工作项大类规则：研发拆分子任务 workitemCategory 默认一律填 \"Task\"（任务）；仅当明确要创建独立缺陷单时填 \"Bug\"，极少数明确要建子产品需求时才填 \"Req\"，不要因为父单是产品需求就照抄 \"Req\"。\n\n")
	}

	if len(cfg.Repos) > 0 {
		repoNames := make([]string, 0, len(cfg.Repos))
		for _, r := range cfg.Repos {
			if r.ExcludeFromSplit {
				continue
			}
			if n := strings.TrimSpace(r.Name); n != "" {
				if d := strings.TrimSpace(r.Description); d != "" {
					repoNames = append(repoNames, fmt.Sprintf("%s(%s)", n, d))
				} else {
					repoNames = append(repoNames, n)
				}
			}
		}
		if len(repoNames) > 0 {
			if hasColleagueProfiles {
				b.WriteString("本机已登记的关联代码库（仅供查证代码与定位模块，不代表都由当前用户本人开发，具体负责人以【团队成员分工说明】为准）：" + strings.Join(repoNames, "、") + "\n")
			} else {
				b.WriteString("当前用户自己负责的本地代码库/后端服务：" + strings.Join(repoNames, "、") + "\n")
			}
		}
	}
	if yxCtx.CurrentUserName != "" {
		b.WriteString("当前开发人（仅用于区分本人负责 / 他人协作，严禁写入子任务正文）：" + yxCtx.CurrentUserName + "\n")
	}
	intelAppendSplitSharedContext(&b, task, cfg, opts, files, projectRules, historyExamples, hasVisualFiles)
	if len(task.SplitChildren) > 0 {
		b.WriteString("\n【已拆出子单（请勿重复拆分以下已覆盖角色/内容，只补充尚未拆解的缺口）】\n")
		for _, ch := range task.SplitChildren {
			ref := ch.Title
			if ch.YunxiaoSerial != "" {
				ref = ch.YunxiaoSerial + " " + ref
			}
			b.WriteString(fmt.Sprintf("- [%s] %s（负责人：%s，状态：%s）\n",
				intelFallbackStr(ch.RoleLabel, intelSplitRoleLabelWithCfg(ch.Role, cfg)),
				ref,
				intelFallbackStr(ch.AssigneeName, "未指定"),
				intelFallbackStr(ch.YunxiaoStatus, "已记录")))
		}
	}
	return b.String()
}

// intelBuildPreflightOnlyPrompt constructs a dedicated, high-precision prompt for standalone
// requirement preflight ("需求预审"), avoiding subtask-splitting prompt dilution and enforcing
// verify-before-asking discipline with grounded evidence and confidence calibration.
func intelBuildPreflightOnlyPrompt(
	task domain.Task,
	cfg domain.AppSettings,
	yxCtx sources.YunxiaoSplitContext,
	opts domain.SplitProposalOptions,
	files []intelSplitRefFile,
	projectRules string,
	codeMode string,
	codeRepos []intelSplitRepoTarget,
	hasVisualFiles bool,
) string {
	inspectCode := len(codeRepos) > 0
	var b strings.Builder
	b.WriteString("你是资深研发技术负责人，正在对下面的产品需求做开工前的「需求预审」（只做需求完整度、歧义与边界核查，**不拆分也不输出任何子任务**，`items` 一律输出空数组 `[]`）。\n\n")

	b.WriteString("【需求预审核心纪律（宁缺毋滥，绝不拍脑袋乱提问）】\n")
	b.WriteString("1. **只抓真正会导致返工或线上口径出错的问题**：聚焦接口契约冲突、核心业务状态流转缺失、数据统计/权限边界不清、历史存量数据兼容未交代、或需求描述与现状代码明显矛盾的点。常规技术实现细节、研发可自行拍板的小方案、已有明确团队约定的内容**严禁提问**。\n")
	b.WriteString("2. **先反证再提问（核心自检）**：每想到一个疑似问题，必须先在需求正文、评论、附件/截图和（若开启）本地代码库里**反向寻找答案**；只要已有明确口径、现成代码实现或评论已确认，立刻放弃提问。需求清晰时 `items` 直接输出 `[]`、`clarity` 填 `\"clear\"`，不要为了显得认真硬凑问题。\n")
	b.WriteString("3. **每条问题必须给硬证据（`evidence`）与可信度（`confidence`）**：\n")
	b.WriteString("   - `evidence`：用 1 句具体事实说明“凭什么判断这里缺了/有矛盾”（例如「正文仅提“支持撤销认证”，未说明撤销后历史帖子徽标是否同步取消；已查 `AuthService.java` 现有表无关联清理逻辑」）；严禁写「文档未明确」这类空话。\n")
	b.WriteString("   - `confidence` 三档（必须诚实标注，严禁夸大）：\n")
	b.WriteString("     * `high`（已核实缺失）：对照完整需求正文、评论与已查证的代码/附件，确认确实未定义或存在直接矛盾；\n")
	b.WriteString("     * `medium`（较可能缺失）：可见文本未写，但可能依赖外部原型/口头约定；\n")
	b.WriteString("     * `low`（有盲区/待人工自核）：因存在未抓取的外链原型、未查证代码或信息不全，只是怀疑缺失——**`low` 严禁标为 `blocking`**，一律标为 `advisory`。\n")
	b.WriteString("4. **如实报告查证过的文件（`checkedFiles`）**：把本次实际查看过的核心源码文件名或附件名写入 `clarification.checkedFiles`（如 `[\"AdminAuthController.java\", \"AuthService.java\"]`），没查代码留 `[]`，严禁编造未读过的文件名。\n")
	b.WriteString("5. **自然直接的日常工作中文**：`question`、`evidence`、`impact`、`defaultAssumption` 简明直接，不写客套话和 AI 套话，严禁出现「外包」字样；`suggestedOwner` 优先写产品/提出人姓名或具体对接端。\n")

	if inspectCode {
		if codeMode == "auto" {
			b.WriteString("\n【只读代码查证预算（需求预审专用 · 最多 4 轮 / 8 次只读调用）】\n")
			b.WriteString("- 先从下方清单挑选最相关的 1~2 个仓库，用 rg/Grep 定位相关 Controller/Service/Mapper/表结构或前端入口，再精读最关键的 2~5 个源码文件核实「现有代码是不是已经支持/已有约定」。\n")
			b.WriteString("- 跳过 AGENTS.md / CLAUDE.md / codex-steering 与无关测试文件；严禁修改文件或调用 subagent/swarm/workflow/schedule；核实完立即输出严格 JSON，并在顶层 `inspectedRepos` 与 `clarification.checkedFiles` 中如实列出查证过的仓库和文件名。\n")
		} else {
			b.WriteString("\n【多仓库只读代码查证预算（需求预审专用 · 最多 4 轮 / 8 次只读调用）】\n")
			b.WriteString("- 在下方用户指定的仓库中，用 rg/Grep 定位核心接口、字段、权限、状态机或表结构，精读最关键的 2~5 个源码文件核实现状与需求的差异。\n")
			b.WriteString("- 跳过 AGENTS.md / CLAUDE.md / codex-steering 与无关测试文件；严禁修改文件或调用 subagent/swarm/workflow/schedule；核实完立即输出严格 JSON，并在 `clarification.checkedFiles` 中如实列出实际读取过的文件名。\n")
		}
		intelAppendSplitCodeReposSection(&b, codeMode, codeRepos, cfg.Repos)
	} else {
		b.WriteString("\n【查证范围提醒】本次未开启本地代码库查证。凡涉及「现有系统/接口/表结构/权限是否已支持」的疑点，**禁止**凭空标为 `high` 置信度或 `blocking` 阻塞，必须标明需结合代码自核（`confidence: \"low\"` 或 `\"medium\"`）。\n")
	}

	extLinks := intelExtractExternalDocLinks(task)
	if len(extLinks) > 0 {
		b.WriteString(fmt.Sprintf("\n【外部链接盲区提醒】需求中包含 %d 个外部链接（如在线文档/原型图，你无法打开访问）：%s。若某个交互或文案细节很可能写在这些链接里，请诚实标为 `confidence: \"low\"`（提醒人工先扫一眼原型），不要武断标成高置信 `blocking`。\n", len(extLinks), strings.Join(extLinks, "、")))
	}

	if opts.ClarifyFollowUp {
		b.WriteString("\n【本轮为「需求预审多轮追问复核」（最高优先级）】\n")
		b.WriteString("用户对上一轮列出的部分待澄清点提出了追问、纠偏或补充线索（上一轮可能存在误判或漏看代码/文档）：\n")
		b.WriteString("1. 请结合用户追问与代码/原需求上下文**重新独立核实**每一条待澄清问题。\n")
		b.WriteString("2. **凡核实后确认不需要澄清的项**，必须从 `clarification.items` 中彻底移除（消除），并写入 `clarification.dismissedItems`（注明 `question` 和 1 句基于事实的核实依据 `reason`）。\n")
		b.WriteString("3. 仅将核实后确实仍需澄清的项保留在 `clarification.items`（同步更新 `evidence`/`confidence`/`severity`）；若全部消除，`clarification.items` 必须为 `[]` 且 `clarity` 为 `\"clear\"`。\n")
		b.WriteString("4. 严禁把已消除或用户已忽略的问题换个说法重新塞回 `clarification.items`。\n")
	}

	if len(opts.Clarifications) > 0 {
		var resolvedLines, ignoredLines, openLines []string
		for _, c := range opts.Clarifications {
			q := strings.TrimSpace(c.Question)
			if q == "" {
				continue
			}
			if c.Ignored {
				ignoredLines = append(ignoredLines, fmt.Sprintf("- %s", q))
				continue
			}
			ans := strings.TrimSpace(c.Answer)
			if c.Resolved || ans != "" {
				if ans == "" {
					ans = intelFallbackStr(strings.TrimSpace(c.DefaultAssumption), "按默认方案推进")
				}
				resolvedLines = append(resolvedLines, fmt.Sprintf("- 问题：%s → 已确认结论：%s", q, ans))
			} else {
				ev := strings.TrimSpace(c.Evidence)
				if ev != "" {
					ev = "；原依据：" + intelTruncateRunes(ev, 100)
				}
				openLines = append(openLines, fmt.Sprintf("- [%s/%s] %s（默认假设：%s%s）", intelFallbackStr(c.Severity, "advisory"), intelFallbackStr(c.Confidence, "medium"), q, intelFallbackStr(c.DefaultAssumption, "待定"), ev))
			}
		}
		if len(resolvedLines) > 0 {
			b.WriteString("\n【已确认的需求澄清结论（不要再把已确认项列为待澄清）】\n")
			b.WriteString(strings.Join(resolvedLines, "\n") + "\n")
		}
		if len(ignoredLines) > 0 {
			b.WriteString("\n【评审人已主动忽略的条目（禁止再次提出）】\n")
			b.WriteString(strings.Join(ignoredLines, "\n") + "\n")
		}
		if len(openLines) > 0 {
			if opts.ClarifyFollowUp {
				b.WriteString("\n【上一轮识别的待澄清问题清单（请结合本轮追问逐条核实：确认无需澄清的从 items 移除并写入 dismissedItems，仍需澄清的保留）】\n")
			} else {
				b.WriteString("\n【此前识别但尚未确认的问题（如经重新查证代码/评论已明确请自动消除，否则继续保留）】\n")
			}
			b.WriteString(strings.Join(openLines, "\n") + "\n")
		}
	}

	if yxCtx.CurrentUserName != "" {
		b.WriteString(fmt.Sprintf("\n当前评审人：%s\n", yxCtx.CurrentUserName))
	}

	b.WriteString("\n请只输出严格合法的 JSON 对象（`items` 必须为空数组 `[]`）：\n")
	b.WriteString(`{"rationale":"一句话概括本次预审查证了哪些信息源与核心结论","inspectedRepos":["实际查证的仓库名，未查代码留空"],"clarification":{"clarity":"clear|minor_gaps|needs_clarification","summary":"一句话评估需求清晰度（如：核心链路与现有代码对齐，仅 1 处撤销影响范围需与产品确认）","checkedFiles":["实际读取核实过的核心文件名或附件名"],"items":[{"severity":"blocking|advisory","confidence":"high|medium|low","question":"具体待确认问题","evidence":"一句具体查证依据（引用原文/评论缺口或已查代码文件与现状）","impact":"不确认会影响哪端/什么","defaultAssumption":"不回复时的默认推进方案","suggestedOwner":"建议确认人/角色"}],"dismissedItems":[{"question":"复核后确认无需澄清并消除的原问题（无则留空数组）","reason":"一句话说明核实依据及为何无需澄清"}]},"items":[]}` + "\n")

	intelAppendSplitSharedContext(&b, task, cfg, opts, files, projectRules, nil, hasVisualFiles)
	return b.String()
}

func intelAppendSplitSharedContext(b *strings.Builder, task domain.Task, cfg domain.AppSettings, opts domain.SplitProposalOptions, files []intelSplitRefFile, projectRules string, historyExamples []string, hasVisualFiles bool) {
	if rules := strings.TrimSpace(projectRules); rules != "" {
		b.WriteString("\n【团队架构边界与拆单规则（必须遵守）】\n")
		b.WriteString(intelTruncateRunes(rules, 2400) + "\n")
	}
	if len(historyExamples) > 0 {
		b.WriteString("\n【同项目历史真实拆单参考（以最终确认结果为准）】\n")
		for _, ex := range historyExamples {
			b.WriteString(ex + "\n")
		}
	}
	if len(opts.RevisionHistory) > 0 {
		b.WriteString("\n【历史拆单与追问记录】\n")
		start := 0
		if len(opts.RevisionHistory) > 6 {
			start = len(opts.RevisionHistory) - 6
		}
		for _, turn := range opts.RevisionHistory[start:] {
			pTxt := strings.TrimSpace(turn.Prompt)
			if pTxt == "" {
				pTxt = "初始拆单"
			}
			b.WriteString(fmt.Sprintf("- 第 %d 轮指令：%s\n", turn.Round, intelTruncateRunes(strings.ReplaceAll(pTxt, "\n", " "), 220)))
			if rTxt := strings.TrimSpace(turn.Rationale); rTxt != "" {
				b.WriteString("  结论：" + intelTruncateRunes(strings.ReplaceAll(rTxt, "\n", " "), 180) + "\n")
			}
			if len(turn.ItemSummaries) > 0 {
				b.WriteString("  产物：" + strings.Join(turn.ItemSummaries, "；") + "\n")
			}
		}
	}
	if len(opts.DraftItems) > 0 {
		b.WriteString("\n【上一轮拆单结果（请基于此结果按本轮追问定向调整，保留合理部分与已锁定条目，不要无故推倒重来）】\n")
		if dr := strings.TrimSpace(opts.DraftRationale); dr != "" {
			b.WriteString("上一轮拆解思路：" + intelTruncateRunes(strings.ReplaceAll(dr, "\n", " "), 260) + "\n")
		}
		for i, it := range opts.DraftItems {
			tag := "可调整"
			if it.Locked {
				tag = "已锁定-必须原样保留"
			}
			lbl := intelFallbackStr(strings.TrimSpace(it.RoleLabel), intelSplitRoleLabelWithCfg(it.Role, cfg))
			var metaParts []string
			if sn := strings.TrimSpace(it.ServiceName); sn != "" {
				metaParts = append(metaParts, "服务:"+sn)
			}
			if an := strings.TrimSpace(it.AssigneeName); an != "" {
				metaParts = append(metaParts, "负责人:"+an)
			}
			if cat := strings.TrimSpace(it.WorkitemCategory); cat != "" && cat != "Task" {
				metaParts = append(metaParts, "大类:"+cat)
			}
			if it.DependsOnIndex >= 0 && it.DependsOnIndex < len(opts.DraftItems) {
				metaParts = append(metaParts, fmt.Sprintf("依赖 #%d", it.DependsOnIndex+1))
			}
			metaTxt := ""
			if len(metaParts) > 0 {
				metaTxt = "（" + strings.Join(metaParts, "，") + "）"
			}
			b.WriteString(fmt.Sprintf("- #%d [%s] [%s] %s%s\n", i+1, tag, lbl, strings.TrimSpace(it.Title), metaTxt))
			if desc := strings.TrimSpace(it.Description); desc != "" {
				b.WriteString("  具体内容：\n  " + strings.ReplaceAll(intelTruncateRunes(desc, 1200), "\n", "\n  ") + "\n")
			}
			if acc := strings.TrimSpace(it.Acceptance); acc != "" {
				b.WriteString("  验收要点：\n  " + strings.ReplaceAll(intelTruncateRunes(acc, 600), "\n", "\n  ") + "\n")
			}
		}
	}
	if extra := strings.TrimSpace(opts.ExtraPrompt); extra != "" {
		if opts.ClarifyFollowUp {
			b.WriteString("\n【本轮需求预审追问与核查要求（最高优先级，请据此重新核实待澄清项并消除无需澄清的误判项）】\n")
		} else if len(opts.DraftItems) > 0 {
			b.WriteString("\n【本轮追问调整指令（最高优先级，必须基于上一轮结果严格落实调整）】\n")
		} else {
			b.WriteString("\n【用户补充提示与边界要求（最高优先级）】\n")
		}
		b.WriteString(intelTruncateRunes(extra, 2000) + "\n")
	}
	b.WriteString("\n原需求标题：" + strings.TrimSpace(task.Title) + "\n")
	if task.SourceProject != "" {
		b.WriteString("所属项目：" + task.SourceProject + "\n")
	}
	if task.SourceCategory != "" {
		b.WriteString("需求分类：" + task.SourceCategory + "\n")
	}
	if task.SourceRequester != "" {
		b.WriteString("产品/提出人：" + task.SourceRequester + "\n")
	}
	descLimit := 2400
	notesLimit := 800
	commentLimit := 8
	commentBudget := 1600
	if opts.AnalyzeOnly {
		descLimit = 6500
		notesLimit = 1600
		commentLimit = 15
		commentBudget = 3200
	}
	if desc := strings.TrimSpace(task.Description); desc != "" {
		b.WriteString("需求详情：\n" + intelTruncateRunes(desc, descLimit) + "\n")
	}
	if notes := strings.TrimSpace(task.ExtraNotes); notes != "" {
		b.WriteString("补充说明：\n" + intelTruncateRunes(notes, notesLimit) + "\n")
	}
	if len(task.Comments) > 0 {
		b.WriteString("\n近期评论与沟通结论：\n")
		used := 0
		limit := len(task.Comments)
		if limit > commentLimit {
			limit = commentLimit
		}
		for i := 0; i < limit && used < commentBudget; i++ {
			c := task.Comments[i]
			txt := strings.TrimSpace(c.Content)
			if txt == "" {
				continue
			}
			line := fmt.Sprintf("- %s (%s): %s\n", intelFallbackStr(c.Author, "成员"), c.CreatedAt, intelTruncateRunes(strings.ReplaceAll(txt, "\n", " "), 320))
			b.WriteString(line)
			used += len([]rune(line))
		}
	}
	if len(files) > 0 {
		b.WriteString("\n【附加参考文件与截图】\n")
		if hasVisualFiles {
			b.WriteString("注意：下方包含图片或文档路径，请务必先用 Read 工具查看关键截图/文档内容后再拆单。\n")
		}
		for _, f := range files {
			kindLbl := "文件"
			if f.IsImage {
				kindLbl = "图片"
			}
			b.WriteString(fmt.Sprintf("- [%s] %s（本地路径：%s）\n", kindLbl, f.Name, f.Path))
			if f.TextExcerpt != "" {
				b.WriteString("  内容摘录：\n" + f.TextExcerpt + "\n")
			}
		}
	}
}

func intelBuildSplitPrompt(task domain.Task) string {
	var b strings.Builder
	b.WriteString("请以我本人的日常研发口吻，把下面的任务拆成 2~5 个清晰、好落地的子任务，并标好先后顺序。文案要自然、简明、直接说清楚做什么和怎么验，不要写「拆分依据」「根据分析」这类生硬套话。\n")
	b.WriteString("要求只输出严格合法的 JSON 对象：\n")
	b.WriteString(`{"rationale":"一句话简短说明拆分思路","items":[{"title":"子任务标题（简洁）","description":"简明写清楚要做什么（自然口吻）","acceptance":"具体的核对要点（简明，可留空）","dependsOnIndex":-1}]}` + "\n")
	b.WriteString("其中 dependsOnIndex 为 -1 表示可并行无前置依赖，为 0..i-1 表示依赖前面对应下标的子任务。\n\n")
	b.WriteString("任务标题：" + strings.TrimSpace(task.Title) + "\n")
	if task.SourceProject != "" {
		b.WriteString("所属项目：" + task.SourceProject + "\n")
	}
	if task.SourceCategory != "" {
		b.WriteString("任务分类：" + task.SourceCategory + "\n")
	}
	if desc := strings.TrimSpace(task.Description); desc != "" {
		b.WriteString("任务描述：\n" + intelTruncateRunes(desc, 1600) + "\n")
	}
	if notes := strings.TrimSpace(task.ExtraNotes); notes != "" {
		b.WriteString("补充说明：\n" + intelTruncateRunes(notes, 600) + "\n")
	}
	return b.String()
}

type intelFlexString string

func (f *intelFlexString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		*f = intelFlexString(s)
		return nil
	}
	var arr []string
	if err := json.Unmarshal(trimmed, &arr); err == nil {
		parts := make([]string, 0, len(arr))
		for _, item := range arr {
			if t := strings.TrimSpace(item); t != "" {
				parts = append(parts, t)
			}
		}
		*f = intelFlexString(strings.Join(parts, "\n"))
		return nil
	}
	var anyArr []any
	if err := json.Unmarshal(trimmed, &anyArr); err == nil {
		parts := make([]string, 0, len(anyArr))
		for _, item := range anyArr {
			if t := strings.TrimSpace(fmt.Sprint(item)); t != "" && t != "<nil>" {
				parts = append(parts, t)
			}
		}
		*f = intelFlexString(strings.Join(parts, "\n"))
		return nil
	}
	return nil
}

type intelFlexStringSlice []string

func (f *intelFlexStringSlice) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = nil
		return nil
	}
	var arr []string
	if err := json.Unmarshal(trimmed, &arr); err == nil {
		*f = intelFlexStringSlice(arr)
		return nil
	}
	var single string
	if err := json.Unmarshal(trimmed, &single); err == nil {
		if t := strings.TrimSpace(single); t != "" {
			*f = intelFlexStringSlice([]string{t})
		}
		return nil
	}
	return nil
}

type intelFlexDepIndex struct {
	Set   bool
	Value int
}

func (f *intelFlexDepIndex) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var iv int
	if err := json.Unmarshal(trimmed, &iv); err == nil {
		f.Set, f.Value = true, iv
		return nil
	}
	var fv float64
	if err := json.Unmarshal(trimmed, &fv); err == nil {
		f.Set, f.Value = true, int(fv)
		return nil
	}
	var sv string
	if err := json.Unmarshal(trimmed, &sv); err == nil {
		sv = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sv), "#"))
		if n, err2 := strconv.Atoi(sv); err2 == nil {
			f.Set, f.Value = true, n
		}
		return nil
	}
	var ivs []int
	if err := json.Unmarshal(trimmed, &ivs); err == nil {
		for _, n := range ivs {
			if n >= 0 {
				f.Set, f.Value = true, n
				return nil
			}
		}
		return nil
	}
	return nil
}

// intelStripTrailingJSONCommas removes illegal trailing commas before '}' or ']' outside JSON strings.
func intelStripTrailingJSONCommas(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	inStr := false
	escaped := false
	for i := 0; i < len(src); i++ {
		ch := src[i]
		if inStr {
			b.WriteByte(ch)
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			b.WriteByte(ch)
			continue
		}
		if ch == ',' {
			j := i + 1
			for j < len(src) && (src[j] == ' ' || src[j] == '\t' || src[j] == '\r' || src[j] == '\n') {
				j++
			}
			if j < len(src) && (src[j] == '}' || src[j] == ']') {
				continue
			}
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// intelScanBalancedJSONSpans finds balanced top-level openCh..closeCh spans while respecting JSON string literals.
func intelScanBalancedJSONSpans(raw string, openCh, closeCh byte) []string {
	var spans []string
	inStr := false
	escaped := false
	depth := 0
	start := -1
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inStr {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			if depth > 0 {
				inStr = true
			}
			continue
		}
		if ch == openCh {
			if depth == 0 {
				start = i
			}
			depth++
		} else if ch == closeCh && depth > 0 {
			depth--
			if depth == 0 && start >= 0 {
				spans = append(spans, raw[start:i+1])
				start = -1
			}
		}
	}
	return spans
}

// intelExtractSplitJSONCandidates extracts ordered JSON object candidates from free-form AI output,
// handling prose with braces like `/api/{id}`, multiple code blocks, trailing commas, and bare arrays.
func intelExtractSplitJSONCandidates(raw string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}

	// 1. Fenced code blocks (last to first — final answer is typically at the end).
	var fences []string
	rem := raw
	for {
		idx := strings.Index(rem, "```")
		if idx < 0 {
			break
		}
		rest := rem[idx+3:]
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			break
		}
		body := rest[nl+1:]
		end := strings.Index(body, "```")
		if end < 0 {
			fences = append(fences, strings.TrimSpace(body))
			break
		}
		fences = append(fences, strings.TrimSpace(body[:end]))
		rem = body[end+3:]
	}
	for i := len(fences) - 1; i >= 0; i-- {
		f := fences[i]
		if strings.HasPrefix(f, "{") {
			add(f)
		} else if strings.HasPrefix(f, "[") {
			add(`{"items":` + f + `}`)
		}
		for _, sp := range intelScanBalancedJSONSpans(f, '{', '}') {
			add(sp)
		}
	}

	// 2. Balanced top-level {...} objects in full raw output (prefer ones mentioning "items"/"subtasks"/"tasks", last to first).
	objs := intelScanBalancedJSONSpans(raw, '{', '}')
	for i := len(objs) - 1; i >= 0; i-- {
		low := strings.ToLower(objs[i])
		if strings.Contains(low, `"items"`) || strings.Contains(low, `"subtasks"`) || strings.Contains(low, `"tasks"`) {
			add(objs[i])
		}
	}
	for i := len(objs) - 1; i >= 0; i-- {
		add(objs[i])
	}

	// 3. Bare top-level [...] array fallback.
	arrs := intelScanBalancedJSONSpans(raw, '[', ']')
	for i := len(arrs) - 1; i >= 0; i-- {
		if strings.Contains(arrs[i], "{") {
			add(`{"items":` + arrs[i] + `}`)
		}
	}

	// 4. Legacy outer-brace fallback.
	if leg := intelExtractJSONObject(raw); leg != "" {
		add(leg)
	}
	return out
}

func intelParseSplitJSON(taskID, raw, mode string) (domain.SubtaskSplitProposal, bool) {
	return intelParseSplitJSONWithCfg(taskID, raw, mode, domain.AppSettings{})
}

func intelParseSplitJSONWithCfg(taskID, raw, mode string, cfg domain.AppSettings) (domain.SubtaskSplitProposal, bool) {
	return intelParseSplitJSONWithLimit(taskID, raw, mode, cfg, 0)
}

func intelParseSplitJSONWithLimit(taskID, raw, mode string, cfg domain.AppSettings, customMaxItems int) (domain.SubtaskSplitProposal, bool) {
	return intelParseSplitJSONFull(taskID, raw, mode, cfg, customMaxItems, false)
}

func intelParseSplitJSONFull(taskID, raw, mode string, cfg domain.AppSettings, customMaxItems int, allowEmptyItems bool) (domain.SubtaskSplitProposal, bool) {
	candidates := intelExtractSplitJSONCandidates(raw)
	if len(candidates) == 0 {
		return domain.SubtaskSplitProposal{}, false
	}
	type rawClarificationItem struct {
		ID                string          `json:"id"`
		Severity          string          `json:"severity"`
		Level             string          `json:"level"`
		Confidence        string          `json:"confidence"`
		Question          intelFlexString `json:"question"`
		Title             intelFlexString `json:"title"`
		Evidence          intelFlexString `json:"evidence"`
		Basis             intelFlexString `json:"basis"`
		Reason            intelFlexString `json:"reason"`
		Impact            intelFlexString `json:"impact"`
		DefaultAssumption intelFlexString `json:"defaultAssumption"`
		DefaultPlan       intelFlexString `json:"defaultPlan"`
		SuggestedOwner    intelFlexString `json:"suggestedOwner"`
		Owner             intelFlexString `json:"owner"`
	}
	type rawClarificationDismissed struct {
		ID       string          `json:"id"`
		Question intelFlexString `json:"question"`
		Title    intelFlexString `json:"title"`
		Reason   intelFlexString `json:"reason"`
		Note     intelFlexString `json:"note"`
	}
	type rawClarificationPayload struct {
		Clarity         string                      `json:"clarity"`
		Summary         intelFlexString             `json:"summary"`
		CheckedFiles    intelFlexStringSlice        `json:"checkedFiles"`
		Items           []rawClarificationItem      `json:"items"`
		Questions       []rawClarificationItem      `json:"questions"`
		DismissedItems  []rawClarificationDismissed `json:"dismissedItems"`
		EliminatedItems []rawClarificationDismissed `json:"eliminatedItems"`
		ResolvedItems   []rawClarificationDismissed `json:"resolvedItems"`
	}
	type rawSplitItem struct {
		Title            intelFlexString   `json:"title"`
		Name             intelFlexString   `json:"name"`
		Summary          intelFlexString   `json:"summary"`
		Description      intelFlexString   `json:"description"`
		Acceptance       intelFlexString   `json:"acceptance"`
		DependsOnIndex   intelFlexDepIndex `json:"dependsOnIndex"`
		Role             string            `json:"role"`
		RoleLabel        string            `json:"roleLabel"`
		ServiceName      string            `json:"serviceName"`
		Rationale        intelFlexString   `json:"rationale"`
		OwnerScope       string            `json:"ownerScope"`
		AssigneeID       string            `json:"assigneeId"`
		AssigneeName     string            `json:"assigneeName"`
		AssigneeReason   intelFlexString   `json:"assigneeReason"`
		AssignReason     intelFlexString   `json:"assignReason"`
		WorkitemCategory string            `json:"workitemCategory"`
	}
	type splitPayload struct {
		Rationale      intelFlexString          `json:"rationale"`
		InspectedRepos intelFlexStringSlice     `json:"inspectedRepos"`
		Clarification  *rawClarificationPayload `json:"clarification"`
		Items          []rawSplitItem           `json:"items"`
		Subtasks       []rawSplitItem           `json:"subtasks"`
		Tasks          []rawSplitItem           `json:"tasks"`
	}

	var payload splitPayload
	var rawItems []rawSplitItem
	parsedOK := false
	for _, cand := range candidates {
		var p splitPayload
		err := json.Unmarshal([]byte(cand), &p)
		if err != nil {
			cleaned := intelStripTrailingJSONCommas(cand)
			if cleaned != cand {
				err = json.Unmarshal([]byte(cleaned), &p)
			}
		}
		if err != nil {
			continue
		}
		items := p.Items
		if len(items) == 0 {
			items = p.Subtasks
		}
		if len(items) == 0 {
			items = p.Tasks
		}
		hasClar := p.Clarification != nil && (strings.TrimSpace(string(p.Clarification.Summary)) != "" || len(p.Clarification.Items) > 0 || len(p.Clarification.Questions) > 0 || len(p.Clarification.DismissedItems) > 0 || len(p.Clarification.EliminatedItems) > 0 || strings.TrimSpace(p.Clarification.Clarity) != "")
		if len(items) == 0 && !(allowEmptyItems && hasClar) {
			continue
		}
		payload = p
		rawItems = items
		parsedOK = true
		break
	}
	if !parsedOK {
		return domain.SubtaskSplitProposal{}, false
	}

	var clarReport *domain.SplitClarificationReport
	if payload.Clarification != nil {
		rawDismissed := payload.Clarification.DismissedItems
		if len(rawDismissed) == 0 {
			rawDismissed = payload.Clarification.EliminatedItems
		}
		if len(rawDismissed) == 0 {
			rawDismissed = payload.Clarification.ResolvedItems
		}
		cleanDismissed := make([]domain.SplitClarificationDismissed, 0, len(rawDismissed))
		dismissedKeys := make(map[string]bool, len(rawDismissed))
		for _, di := range rawDismissed {
			q := strings.TrimSpace(string(di.Question))
			if q == "" {
				q = strings.TrimSpace(string(di.Title))
			}
			if q == "" {
				continue
			}
			k := intelNormalizeClarificationKey(q)
			if dismissedKeys[k] {
				continue
			}
			dismissedKeys[k] = true
			cleanDismissed = append(cleanDismissed, domain.SplitClarificationDismissed{
				ID:       strings.TrimSpace(di.ID),
				Question: q,
				Reason:   intelFallbackStr(strings.TrimSpace(string(di.Reason)), strings.TrimSpace(string(di.Note))),
			})
			if len(cleanDismissed) >= 12 {
				break
			}
		}

		rawCItems := payload.Clarification.Items
		if len(rawCItems) == 0 {
			rawCItems = payload.Clarification.Questions
		}
		cleanC := make([]domain.SplitClarificationItem, 0, len(rawCItems))
		hasBlocking := false
		for i, ci := range rawCItems {
			q := strings.TrimSpace(string(ci.Question))
			if q == "" {
				q = strings.TrimSpace(string(ci.Title))
			}
			if q == "" || dismissedKeys[intelNormalizeClarificationKey(q)] {
				continue
			}
			sev := strings.ToLower(strings.TrimSpace(intelFallbackStr(ci.Severity, ci.Level)))
			if sev == "blocking" || sev == "blocker" || sev == "high" || sev == "must" || sev == "需确认" {
				sev = "blocking"
			} else {
				sev = "advisory"
			}
			conf := strings.ToLower(strings.TrimSpace(ci.Confidence))
			switch conf {
			case "high", "verified", "高", "已核实":
				conf = "high"
			case "low", "uncertain", "suspect", "低", "疑似", "待自核":
				conf = "low"
				// Low-confidence / blind-spot items must never be blocking.
				sev = "advisory"
			default:
				conf = "medium"
			}
			if sev == "blocking" {
				hasBlocking = true
			}
			ev := intelFallbackStr(strings.TrimSpace(string(ci.Evidence)), intelFallbackStr(strings.TrimSpace(string(ci.Basis)), strings.TrimSpace(string(ci.Reason))))
			cid := strings.TrimSpace(ci.ID)
			if cid == "" {
				cid = fmt.Sprintf("clr_%d", i+1)
			}
			cleanC = append(cleanC, domain.SplitClarificationItem{
				ID:                cid,
				Severity:          sev,
				Question:          q,
				Evidence:          ev,
				Confidence:        conf,
				Impact:            strings.TrimSpace(string(ci.Impact)),
				DefaultAssumption: intelFallbackStr(strings.TrimSpace(string(ci.DefaultAssumption)), strings.TrimSpace(string(ci.DefaultPlan))),
				SuggestedOwner:    intelFallbackStr(strings.TrimSpace(string(ci.SuggestedOwner)), strings.TrimSpace(string(ci.Owner))),
			})
			if len(cleanC) >= 10 {
				break
			}
		}
		var cleanChecked []string
		seenChecked := map[string]bool{}
		for _, cf := range payload.Clarification.CheckedFiles {
			cf = strings.TrimSpace(cf)
			if cf == "" || seenChecked[strings.ToLower(cf)] {
				continue
			}
			seenChecked[strings.ToLower(cf)] = true
			cleanChecked = append(cleanChecked, cf)
			if len(cleanChecked) >= 10 {
				break
			}
		}
		clarity := strings.ToLower(strings.TrimSpace(payload.Clarification.Clarity))
		if len(cleanC) == 0 {
			clarity = "clear"
		} else if clarity != "clear" && clarity != "minor_gaps" && clarity != "needs_clarification" {
			if hasBlocking {
				clarity = "needs_clarification"
			} else {
				clarity = "minor_gaps"
			}
		} else if hasBlocking && clarity == "clear" {
			clarity = "needs_clarification"
		} else if clarity == "clear" {
			clarity = "minor_gaps"
		}
		sum := strings.TrimSpace(string(payload.Clarification.Summary))
		if sum == "" {
			if len(cleanC) == 0 {
				sum = "需求描述与边界清晰，可直接拆解推进。"
			} else if hasBlocking {
				sum = fmt.Sprintf("识别到 %d 处需求待澄清点（含需优先确认项），建议同步确认后再落单。", len(cleanC))
			} else {
				sum = fmt.Sprintf("核心需求明确，另有 %d 处细节可按默认假设推进并顺手同步确认。", len(cleanC))
			}
		}
		var parsedCov *domain.SplitClarificationCoverage
		if len(cleanChecked) > 0 {
			parsedCov = &domain.SplitClarificationCoverage{CheckedFiles: cleanChecked}
		}
		clarReport = &domain.SplitClarificationReport{
			Clarity:        clarity,
			Summary:        sum,
			Items:          cleanC,
			DismissedItems: cleanDismissed,
			Coverage:       parsedCov,
		}
	}

	maxItems := 5
	minItems := 2
	if mode == "requirement" {
		maxItems = 6
		minItems = 1
	}
	if allowEmptyItems && clarReport != nil {
		minItems = 0
	}
	if customMaxItems > maxItems {
		maxItems = customMaxItems
	}
	clean := make([]domain.SubtaskSplitItem, 0, len(rawItems))
	origToClean := make(map[int]int, len(rawItems))
	rawDeps := make([]int, 0, len(rawItems))
	for origIdx, it := range rawItems {
		title := strings.TrimSpace(string(it.Title))
		if title == "" {
			title = strings.TrimSpace(string(it.Name))
		}
		if title == "" {
			title = strings.TrimSpace(string(it.Summary))
		}
		if title == "" {
			continue
		}
		dep := -1
		if it.DependsOnIndex.Set && it.DependsOnIndex.Value >= 0 {
			dep = it.DependsOnIndex.Value
		}
		role := intelNormalizeSplitRoleWithCfg(it.Role, cfg)
		if strings.TrimSpace(it.Role) == "" && mode != "requirement" {
			role = "backend_self"
		}
		ownerScope := strings.ToLower(strings.TrimSpace(it.OwnerScope))
		if ownerScope != "self" && ownerScope != "other" {
			ownerScope = intelSplitRoleOwnerWithCfg(role, cfg)
		}
		cat := "Task"
		switch strings.ToLower(strings.TrimSpace(it.WorkitemCategory)) {
		case "req", "需求", "子需求":
			cat = "Req"
		case "bug", "缺陷", "故障":
			cat = "Bug"
		}
		origToClean[origIdx] = len(clean)
		rawDeps = append(rawDeps, dep)
		clean = append(clean, domain.SubtaskSplitItem{
			Title:            intelTruncateRunes(title, 64),
			Description:      strings.TrimSpace(string(it.Description)),
			Acceptance:       strings.TrimSpace(string(it.Acceptance)),
			DependsOnIndex:   -1,
			Role:             role,
			RoleLabel:        intelFallbackStr(strings.TrimSpace(it.RoleLabel), intelSplitRoleLabelWithCfg(role, cfg)),
			ServiceName:      strings.TrimSpace(it.ServiceName),
			Rationale:        strings.TrimSpace(string(it.Rationale)),
			OwnerScope:       ownerScope,
			AssigneeID:       strings.TrimSpace(it.AssigneeID),
			AssigneeName:     strings.TrimSpace(it.AssigneeName),
			AssigneeReason:   intelFallbackStr(strings.TrimSpace(string(it.AssigneeReason)), strings.TrimSpace(string(it.AssignReason))),
			WorkitemCategory: cat,
		})
		if len(clean) >= maxItems {
			break
		}
	}
	if len(clean) < minItems {
		return domain.SubtaskSplitProposal{}, false
	}
	// Remap raw indices across any skipped empty-title entries, then sanitize cycles/bounds while preserving forward deps!
	for i, rd := range rawDeps {
		if rd >= 0 {
			if mapped, ok := origToClean[rd]; ok {
				clean[i].DependsOnIndex = mapped
			}
		}
	}
	sanitizedDeps := intelSanitizeSplitDeps(clean)
	for i := range clean {
		clean[i].DependsOnIndex = sanitizedDeps[i]
	}
	rationale := strings.TrimSpace(string(payload.Rationale))
	if rationale == "" {
		if mode == "requirement" {
			rationale = fmt.Sprintf("已按职能分工与上下游依赖拆解为 %d 个协作子任务。", len(clean))
		} else {
			rationale = fmt.Sprintf("已按功能模块与执行依赖拆分为 %d 个子任务。", len(clean))
		}
	}
	var inspected []string
	seenInsp := map[string]bool{}
	for _, r := range payload.InspectedRepos {
		r = strings.TrimSpace(r)
		if r == "" || seenInsp[strings.ToLower(r)] {
			continue
		}
		seenInsp[strings.ToLower(r)] = true
		inspected = append(inspected, intelTruncateRunes(r, 48))
		if len(inspected) >= 6 {
			break
		}
	}
	return domain.SubtaskSplitProposal{
		TaskID:         taskID,
		Mode:           mode,
		Items:          clean,
		Rationale:      rationale,
		InspectedRepos: inspected,
		Clarification:  clarReport,
	}, true
}

// NormalizeSplitAmbiguityPolicy normalizes the user setting controlling blocking-ambiguity behavior.
func NormalizeSplitAmbiguityPolicy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "clarify_first", "b":
		return "clarify_first"
	default:
		return "draft_with_warning"
	}
}

func intelCountUnresolvedClarifications(rep *domain.SplitClarificationReport) (total, blocking int) {
	if rep == nil {
		return 0, 0
	}
	for _, it := range rep.Items {
		if it.Ignored || it.Resolved || strings.TrimSpace(it.Answer) != "" {
			continue
		}
		total++
		if strings.EqualFold(strings.TrimSpace(it.Severity), "blocking") {
			blocking++
		}
	}
	return total, blocking
}

func intelExtractExternalDocLinks(task domain.Task) []string {
	var sourcesText []string
	if s := strings.TrimSpace(task.Description); s != "" {
		sourcesText = append(sourcesText, s)
	}
	if s := strings.TrimSpace(task.ExtraNotes); s != "" {
		sourcesText = append(sourcesText, s)
	}
	for i, c := range task.Comments {
		if i >= 15 {
			break
		}
		if s := strings.TrimSpace(c.Content); s != "" {
			sourcesText = append(sourcesText, s)
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, txt := range sourcesText {
		for _, rawURL := range intelURLRe.FindAllString(txt, -1) {
			u := strings.TrimRight(strings.TrimSpace(rawURL), ".,;:!?)】》」'\"`")
			low := strings.ToLower(u)
			if u == "" || seen[low] {
				continue
			}
			// Skip direct static image/media asset links or Yunxiao's own attachment CDN already hydrated locally.
			if strings.Contains(low, "aliyuncs.com/") || strings.Contains(low, "oss-cn-") ||
				strings.HasSuffix(low, ".png") || strings.HasSuffix(low, ".jpg") || strings.HasSuffix(low, ".jpeg") ||
				strings.HasSuffix(low, ".gif") || strings.HasSuffix(low, ".webp") || strings.HasSuffix(low, ".svg") {
				continue
			}
			if task.SourceURL != "" && strings.EqualFold(strings.TrimRight(task.SourceURL, "/"), strings.TrimRight(u, "/")) {
				continue
			}
			seen[low] = true
			out = append(out, u)
			if len(out) >= 6 {
				return out
			}
		}
	}
	return out
}

func intelAttachClarificationCoverage(prop *domain.SubtaskSplitProposal, task domain.Task, opts domain.SplitProposalOptions, files []intelSplitRefFile) {
	if prop == nil || prop.Clarification == nil {
		return
	}
	descLimit := 2400
	commentLimit := 8
	if opts.AnalyzeOnly {
		descLimit = 6500
		commentLimit = 15
	}
	descTotal := len([]rune(strings.TrimSpace(task.Description)))
	descTrunc := descTotal > descLimit
	extLinks := intelExtractExternalDocLinks(task)
	var checkedFiles []string
	if prop.Clarification.Coverage != nil && len(prop.Clarification.Coverage.CheckedFiles) > 0 {
		checkedFiles = append([]string(nil), prop.Clarification.Coverage.CheckedFiles...)
	}
	var blindSpots []string
	if descTrunc {
		blindSpots = append(blindSpots, fmt.Sprintf("需求正文较长（%d 字），仅纳入前 %d 字", descTotal, descLimit))
	}
	if !prop.CodeInspected {
		blindSpots = append(blindSpots, "未查证本地代码库，涉及现有实现/接口的判断需人工复核")
	}
	if len(extLinks) > 0 {
		blindSpots = append(blindSpots, fmt.Sprintf("含 %d 个外部链接（原型/在线文档），预审无法直接读取", len(extLinks)))
	}
	if len(task.Comments) > commentLimit {
		blindSpots = append(blindSpots, fmt.Sprintf("仅纳入最近 %d/%d 条评论", commentLimit, len(task.Comments)))
	}
	prop.Clarification.Coverage = &domain.SplitClarificationCoverage{
		DescCharsTotal:  descTotal,
		DescTruncated:   descTrunc,
		CommentCount:    len(task.Comments),
		AttachmentCount: len(files),
		CodeInspected:   prop.CodeInspected,
		InspectedRepos:  append([]string(nil), prop.InspectedRepos...),
		CheckedFiles:    checkedFiles,
		ExternalLinks:   extLinks,
		BlindSpots:      blindSpots,
	}

	// Calibrate per-item confidence & severity against actual inspection reality so AI cannot
	// claim "high" verified confidence on code questions when code was never inspected.
	codeHintWords := []string{"现有", "已有", "接口", "字段", "表", "数据库", "权限", "代码", "服务", "校验", "拦截", "复用"}
	hasBlocking := false
	for i := range prop.Clarification.Items {
		it := &prop.Clarification.Items[i]
		conf := strings.ToLower(strings.TrimSpace(it.Confidence))
		if conf != "high" && conf != "medium" && conf != "low" {
			conf = "medium"
		}
		if !prop.CodeInspected && conf == "high" && intelContainsAny(it.Question+" "+it.Evidence, codeHintWords) {
			if strings.TrimSpace(it.Evidence) == "" {
				conf = "low"
			} else {
				conf = "medium"
			}
		}
		if strings.TrimSpace(it.Evidence) == "" && conf == "high" {
			conf = "medium"
		}
		it.Confidence = conf
		if conf == "low" && strings.EqualFold(it.Severity, "blocking") {
			it.Severity = "advisory"
		}
		if !it.Ignored && !it.Resolved && strings.TrimSpace(it.Answer) == "" && strings.EqualFold(it.Severity, "blocking") {
			hasBlocking = true
		}
	}
	if len(prop.Clarification.Items) == 0 {
		prop.Clarification.Clarity = "clear"
	} else if !hasBlocking && prop.Clarification.Clarity == "needs_clarification" {
		prop.Clarification.Clarity = "minor_gaps"
	}
}

func intelHeuristicClarification(task domain.Task, opts domain.SplitProposalOptions) *domain.SplitClarificationReport {
	desc := strings.TrimSpace(task.Description)
	notes := strings.TrimSpace(task.ExtraNotes)
	owner := intelFallbackStr(strings.TrimSpace(task.SourceRequester), "需求提出人")
	hasResolvedClar := false
	for _, c := range opts.Clarifications {
		if c.Resolved || strings.TrimSpace(c.Answer) != "" {
			hasResolvedClar = true
			break
		}
	}
	var items []domain.SplitClarificationItem
	if !hasResolvedClar && len([]rune(desc)) < 24 && len([]rune(notes)) < 24 && len(task.Comments) == 0 {
		items = append(items, domain.SplitClarificationItem{
			ID:                "clr_1",
			Severity:          "blocking",
			Question:          "当前需求仅有标题或极简描述，具体功能范围、交互入口和验收口径尚未明确，请补充详细说明或原型链接。",
			Impact:            "影响各端拆解边界与接口字段设计",
			DefaultAssumption: "先按标题字面意思拆出基础开发骨架，待补充后再微调",
			SuggestedOwner:    owner,
		})
	}
	if len(items) == 0 {
		return &domain.SplitClarificationReport{
			Clarity: "clear",
			Summary: "规则预检未发现明显缺口，可直接审阅子任务草稿。",
		}
	}
	return &domain.SplitClarificationReport{
		Clarity: "needs_clarification",
		Summary: fmt.Sprintf("检测到 %d 处需补充的需求信息，建议确认后再正式建单。", len(items)),
		Items:   items,
	}
}

func intelNormalizeClarificationKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func intelClarificationQuestionsSimilar(a, b string) bool {
	na := intelNormalizeClarificationKey(a)
	nb := intelNormalizeClarificationKey(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	ra := []rune(na)
	rb := []rune(nb)
	minLen := len(ra)
	if len(rb) < minLen {
		minLen = len(rb)
	}
	if minLen >= 6 && (strings.Contains(na, nb) || strings.Contains(nb, na)) {
		return true
	}
	if len(ra) < 2 || len(rb) < 2 {
		return false
	}
	bgA := make(map[string]int, len(ra)-1)
	for i := 0; i < len(ra)-1; i++ {
		bgA[string(ra[i:i+2])]++
	}
	inter := 0
	for i := 0; i < len(rb)-1; i++ {
		g := string(rb[i : i+2])
		if bgA[g] > 0 {
			inter++
			bgA[g]--
		}
	}
	return float64(2*inter)/float64((len(ra)-1)+(len(rb)-1)) >= 0.48
}

func intelReconcileClarificationFollowUp(clar *domain.SplitClarificationReport, opts domain.SplitProposalOptions) {
	if clar == nil || len(opts.Clarifications) == 0 {
		return
	}
	// Preserve user-entered answers/ignored/synced flags on items that still remain,
	// retain previously answered or ignored items omitted by AI so confirmed decisions
	// are never lost across rounds, and record auto-dismissed items during ClarifyFollowUp.
	existingDismissed := make([]domain.SplitClarificationDismissed, 0, len(clar.DismissedItems))
	existingDismissed = append(existingDismissed, clar.DismissedItems...)
	for i := range clar.Items {
		for _, prev := range opts.Clarifications {
			if intelClarificationQuestionsSimilar(clar.Items[i].Question, prev.Question) {
				if len(prev.SyncedTo) > 0 && len(clar.Items[i].SyncedTo) == 0 {
					clar.Items[i].SyncedTo = append([]string(nil), prev.SyncedTo...)
				}
				if (prev.Resolved || strings.TrimSpace(prev.Answer) != "") && strings.TrimSpace(clar.Items[i].Answer) == "" {
					clar.Items[i].Answer = prev.Answer
					clar.Items[i].Resolved = prev.Resolved
				}
				if prev.Ignored {
					clar.Items[i].Ignored = true
				}
				break
			}
		}
	}
	for _, prev := range opts.Clarifications {
		pq := strings.TrimSpace(prev.Question)
		if pq == "" {
			continue
		}
		stillPresent := false
		for _, cur := range clar.Items {
			if intelClarificationQuestionsSimilar(cur.Question, pq) {
				stillPresent = true
				break
			}
		}
		if stillPresent {
			continue
		}
		if prev.Ignored || prev.Resolved || strings.TrimSpace(prev.Answer) != "" {
			// Retain confirmed/ignored items so subsequent AI split rounds keep user decisions & ignore state.
			retained := prev
			if strings.TrimSpace(retained.Answer) != "" {
				retained.Resolved = true
			}
			clar.Items = append(clar.Items, retained)
			continue
		}
		if !opts.ClarifyFollowUp {
			continue
		}
		alreadyDismissed := false
		for _, d := range existingDismissed {
			if intelClarificationQuestionsSimilar(d.Question, pq) {
				alreadyDismissed = true
				break
			}
		}
		if !alreadyDismissed {
			existingDismissed = append(existingDismissed, domain.SplitClarificationDismissed{
				ID:       prev.ID,
				Question: pq,
				Reason:   "经结合追问重新分析，确认该项无需澄清并已消除",
			})
		}
	}
	clar.DismissedItems = existingDismissed
	openCnt, _ := intelCountUnresolvedClarifications(clar)
	if opts.ClarifyFollowUp && openCnt == 0 {
		clar.Clarity = "clear"
		if strings.TrimSpace(clar.Summary) == "" {
			clar.Summary = "经追问复核，待澄清项已全部消除，需求清晰可直接拆解。"
		}
	}
}

func intelApplyClarificationPolicy(prop *domain.SubtaskSplitProposal, cfg domain.AppSettings, opts domain.SplitProposalOptions) {
	if prop == nil {
		return
	}
	effPolicy := NormalizeSplitAmbiguityPolicy(opts.AmbiguityPolicy)
	if strings.TrimSpace(opts.AmbiguityPolicy) == "" {
		effPolicy = NormalizeSplitAmbiguityPolicy(cfg.SplitAmbiguityPolicy)
	}
	if prop.Clarification == nil {
		prop.Clarification = &domain.SplitClarificationReport{
			Clarity: "clear",
			Summary: "需求边界清晰，未发现阻塞性歧义。",
		}
	}
	intelReconcileClarificationFollowUp(prop.Clarification, opts)
	_, unresolvedBlocking := intelCountUnresolvedClarifications(prop.Clarification)
	if opts.AnalyzeOnly {
		prop.Items = nil
		prop.Clarification.DraftHeld = true
		prop.Clarification.PolicyApplied = "analyze_only"
		return
	}
	if effPolicy == "clarify_first" && !opts.IgnoreAmbiguityBlock && unresolvedBlocking > 0 {
		prop.Items = nil
		prop.Clarification.DraftHeld = true
		prop.Clarification.PolicyApplied = "clarify_first"
		return
	}
	prop.Clarification.DraftHeld = false
	prop.Clarification.PolicyApplied = "draft_with_warning"
}

func intelHeuristicSplitTaskWithMode(task domain.Task, mode string, cfg domain.AppSettings) domain.SubtaskSplitProposal {
	if mode != "requirement" {
		prop := intelHeuristicSplitTask(task)
		prop.Mode = "steps"
		return prop
	}
	rawText := strings.TrimSpace(task.Title + "\n" + task.Description + "\n" + task.ExtraNotes)
	low := strings.ToLower(rawText)
	shortTitle := intelTruncateRunes(strings.TrimSpace(task.Title), 36)

	hasAlgo := intelContainsAny(low, []string{"算法", "算法模型", "大模型", "推荐模型", "训练模型", "推理模型", "视觉模型", "风控模型", "推荐策略", "召回", "排序", "向量", "特征工程", "ocr", "打标模型", "视觉识别", "相似度", "生图"})
	hasApp := intelContainsAny(low, []string{"app", "ios", "android", "客户端", "端侧", "弹窗", "页面交互", "按钮", "埋点", "h5页", "手势", "版本强更", "移动端"})
	if isServerScoped, _ := intelDetectServerScopedSubtask(task); isServerScoped {
		hasApp = false
	}
	hasFront := intelContainsAny(low, []string{"管理后台", "后台页面", "运营后台", "web端", "前端", "看板页面", "列表页", "表单页", "控制台"})
	hasOtherSvc := intelContainsAny(low, []string{"其他服务", "数据平台", "数仓", "中台", "第三方对接", "支付服务", "基础架构", "运维部署"})
	hasBackend := intelContainsAny(low, []string{"接口", "api", "后端", "服务端", "数据库", "表结构", "字段", "落库", "同步", "回调", "任务", "配置", "权限", "聚合"}) || (!hasAlgo && !hasApp && !hasFront)

	// If explicit multi-role cross-team cues are detected, split cleanly by functional role!
	roleCount := 0
	if hasAlgo {
		roleCount++
	}
	if hasApp {
		roleCount++
	}
	if hasFront {
		roleCount++
	}
	if hasOtherSvc {
		roleCount++
	}
	if hasBackend {
		roleCount++
	}
	// Track already-split roles so "继续拆解" skips roles that already have active split children
	existingRoles := map[string]bool{}
	for _, ch := range task.SplitChildren {
		if ch.SyncError == "" {
			existingRoles[intelNormalizeSplitRoleWithCfg(ch.Role, cfg)] = true
		}
	}
	configuredRoleSet := map[string]bool{}
	for _, cr := range cfg.EffectiveSplitRoles() {
		configuredRoleSet[strings.ToLower(cr.ID)] = true
	}
	selfRoleID := intelDefaultSplitRoleID(cfg.EffectiveSplitRoles())
	if roleCount >= 2 && (hasAlgo || hasApp || hasFront || hasOtherSvc) {
		var items []domain.SubtaskSplitItem
		algoIdx, backendIdx := -1, -1
		if hasAlgo && configuredRoleSet["algorithm"] && !existingRoles["algorithm"] {
			algoIdx = len(items)
			items = append(items, domain.SubtaskSplitItem{
				Title:            "[算法] " + shortTitle + " - 算法能力/接口支持",
				Description:      "梳理算法模型或策略产出口径，提供稳定的算法调用接口/数据结果与耗时基线。",
				Acceptance:       "算法接口/特征产出符合需求精度与响应耗时要求，联调通过。",
				Rationale:        "需求涉及算法模型/策略支持，需算法侧独立排期交付。",
				Role:             "algorithm",
				RoleLabel:        intelSplitRoleLabelWithCfg("algorithm", cfg),
				OwnerScope:       intelSplitRoleOwnerWithCfg("algorithm", cfg),
				DependsOnIndex:   -1,
				WorkitemCategory: "Task",
			})
		}
		if hasOtherSvc && configuredRoleSet["backend_other"] && !existingRoles["backend_other"] {
			items = append(items, domain.SubtaskSplitItem{
				Title:            "[其他服务] " + shortTitle + " - 上下游协作服务改造",
				Description:      "完成关联协作服务的接口/数据字段补充与权限联调，明确上下游契约。",
				Acceptance:       "协作服务接口在测试环境可用并通过联调验证。",
				Rationale:        "需求依赖其他后端/基础服务配合，拆出协作子单便于追踪。",
				Role:             "backend_other",
				RoleLabel:        intelSplitRoleLabelWithCfg("backend_other", cfg),
				OwnerScope:       intelSplitRoleOwnerWithCfg("backend_other", cfg),
				DependsOnIndex:   -1,
				WorkitemCategory: "Task",
			})
		}
		if hasBackend && !existingRoles[selfRoleID] {
			backendIdx = len(items)
			items = append(items, domain.SubtaskSplitItem{
				Title:            "[后端] " + shortTitle + " - 核心业务逻辑与接口实现",
				Description:      "完成后端数据模型、核心业务编排与对外 API 契约实现，保障兼容性与边界容错。",
				Acceptance:       "核心接口单元测试与测试环境联调全部通过。",
				Rationale:        "核心服务端业务与接口由本侧后端负责开发交付。",
				Role:             selfRoleID,
				RoleLabel:        intelSplitRoleLabelWithCfg(selfRoleID, cfg),
				OwnerScope:       intelSplitRoleOwnerWithCfg(selfRoleID, cfg),
				DependsOnIndex:   algoIdx,
				WorkitemCategory: "Task",
			})
		}
		if hasApp && configuredRoleSet["app"] && !existingRoles["app"] {
			dep := backendIdx
			if dep < 0 {
				dep = algoIdx
			}
			items = append(items, domain.SubtaskSplitItem{
				Title:            "[APP] " + shortTitle + " - 客户端交互与接口接入",
				Description:      "按需求完成 APP 端页面交互、状态展示与服务端接口对接，覆盖空态/弱网异常处理。",
				Acceptance:       "iOS/Android 客户端主流程与异常态联调通过，符合设计稿预期。",
				Rationale:        "需求包含客户端页面/交互改动，需 APP 开发独立跟进。",
				Role:             "app",
				RoleLabel:        intelSplitRoleLabelWithCfg("app", cfg),
				OwnerScope:       intelSplitRoleOwnerWithCfg("app", cfg),
				DependsOnIndex:   dep,
				WorkitemCategory: "Task",
			})
		}
		if hasFront && configuredRoleSet["frontend"] && !existingRoles["frontend"] {
			items = append(items, domain.SubtaskSplitItem{
				Title:            "[前端] " + shortTitle + " - 后台页面与交互接入",
				Description:      "完成 Web/管理后台页面组件、表单校验与后端接口联调。",
				Acceptance:       "后台页面展示与操作链路验收通过。",
				Rationale:        "需求涉及管理后台/Web 端界面改动，需前端配合交付。",
				Role:             "frontend",
				RoleLabel:        intelSplitRoleLabelWithCfg("frontend", cfg),
				OwnerScope:       intelSplitRoleOwnerWithCfg("frontend", cfg),
				DependsOnIndex:   backendIdx,
				WorkitemCategory: "Task",
			})
		}
		if len(items) > 0 {
			return domain.SubtaskSplitProposal{
				TaskID:    task.ID,
				Mode:      "requirement",
				Items:     items,
				Rationale: fmt.Sprintf("识别到该产品需求涉及 %d 个待拆研发职能，已按跨端分工与依赖关系拆解为协作子任务。", len(items)),
				Engine:    "本地需求规则拆分",
			}
		}
	}

	// If the requirement already lists explicit numbered/bullet items, preserve them as self-owned subtasks
	// instead of collapsing them into a single summary item.
	bulletCount := 0
	for _, line := range strings.Split(strings.TrimSpace(task.Description+"\n"+task.ExtraNotes), "\n") {
		if m := intelListItemRe.FindStringSubmatch(strings.TrimSpace(line)); len(m) == 2 && len([]rune(strings.TrimSpace(m[1]))) >= 4 {
			bulletCount++
		}
	}
	if bulletCount >= 2 {
		prop := intelHeuristicSplitTask(task)
		prop.Mode = "requirement"
		return prop
	}

	// No cross-role signals and no explicit multi-bullet list: return a single self-only summary item
	// so the UI immediately offers the "仅本人开发，推荐直接用原需求单" 1-click no-split flow!
	return domain.SubtaskSplitProposal{
		TaskID: task.ID,
		Mode:   "requirement",
		Items: []domain.SubtaskSplitItem{
			{
				Title:            intelTruncateRunes(strings.TrimSpace(task.Title), 64),
				Description:      intelFallbackStr(strings.TrimSpace(task.Description), "仅需本人后端独立开发与自测验收，不涉及跨端协作。"),
				Acceptance:       "核心功能开发完成，单测与自测验收通过。",
				Rationale:        "未检测到 APP / 算法 / 其他同事协作依赖，可直接使用原需求单开发。",
				DependsOnIndex:   -1,
				Role:             selfRoleID,
				RoleLabel:        intelSplitRoleLabelWithCfg(selfRoleID, cfg),
				OwnerScope:       intelSplitRoleOwnerWithCfg(selfRoleID, cfg),
				WorkitemCategory: "Task",
			},
		},
		Rationale: "未识别到跨端或跨团队协作需求，仅本人后端开发即可完成，推荐直接标记「不拆」使用原需求单。",
		Engine:    "本地需求规则拆分",
	}
}

func intelEnrichSplitProposal(prop *domain.SubtaskSplitProposal, task domain.Task, cfg domain.AppSettings, yxCtx sources.YunxiaoSplitContext) {
	intelEnrichSplitProposalWithOptions(prop, task, cfg, yxCtx, domain.SplitProposalOptions{}, nil, false)
}

func intelEnrichSplitProposalWithOptions(prop *domain.SubtaskSplitProposal, task domain.Task, cfg domain.AppSettings, yxCtx sources.YunxiaoSplitContext, opts domain.SplitProposalOptions, lockedRoles []string, suppressAppRole bool) {
	if prop == nil {
		return
	}
	lockedRoleSet := make(map[string]bool, len(lockedRoles))
	hasLockedSelfRole := false
	for _, r := range lockedRoles {
		nr := intelNormalizeSplitRoleWithCfg(r, cfg)
		if nr != "" {
			lockedRoleSet[nr] = true
			if intelSplitRoleOwnerWithCfg(nr, cfg) == "self" {
				hasLockedSelfRole = true
			}
		}
	}
	roleAllowed := func(rk string) bool {
		nr := intelNormalizeSplitRoleWithCfg(rk, cfg)
		if nr == "" {
			return false
		}
		if len(lockedRoleSet) > 0 && !lockedRoleSet[nr] {
			return false
		}
		if suppressAppRole && intelIsAppLikeSplitRole(nr, intelSplitRoleLabelWithCfg(nr, cfg)) {
			return false
		}
		return true
	}
	prop.CanCreateYunxiao = yxCtx.CanCreate
	prop.YunxiaoOrgID = yxCtx.OrgID
	prop.YunxiaoProjectID = yxCtx.ProjectID
	prop.YunxiaoProjectName = yxCtx.ProjectName
	prop.YunxiaoProjects = yxCtx.Projects
	prop.CurrentUserID = yxCtx.CurrentUserID
	prop.CurrentUserName = yxCtx.CurrentUserName
	prop.Members = yxCtx.Members
	prop.WorkitemTypes = yxCtx.WorkitemTypes
	prop.DefaultTaskTypeID = yxCtx.DefaultTaskTypeID
	prop.DefaultReqTypeID = yxCtx.DefaultReqTypeID
	prop.DefaultBugTypeID = yxCtx.DefaultBugTypeID
	prop.Sprints = yxCtx.Sprints
	prop.DefaultSprintID = yxCtx.DefaultSprintID
	prop.Versions = yxCtx.Versions
	prop.SplitRoles = cfg.EffectiveSplitRoles()
	memberProfiles := cfg.EffectiveSplitMemberProfiles()
	prop.SplitMemberProfiles = memberProfiles
	if len(cfg.SplitRoleAssignees) > 0 {
		prop.SavedRoleAssignees = make(map[string]domain.SplitRoleAssignee, len(cfg.SplitRoleAssignees))
		for k, v := range cfg.SplitRoleAssignees {
			prop.SavedRoleAssignees[k] = v
		}
	}

	findMemberProfile := func(hid, hname string) *domain.SplitMemberProfile {
		hid = strings.TrimSpace(hid)
		hname = strings.TrimSpace(hname)
		for i := range memberProfiles {
			mp := &memberProfiles[i]
			if (hid != "" && mp.ID != "" && strings.EqualFold(mp.ID, hid)) ||
				(hname != "" && strings.EqualFold(mp.Name, hname)) {
				return mp
			}
		}
		return nil
	}

	resolveAssigneeFromHint := func(hintID, hintName string) (string, string) {
		hid := strings.TrimSpace(hintID)
		hname := strings.TrimSpace(hintName)
		if hid == "" && hname == "" {
			return "", ""
		}
		// 1. Exact ID match against Yunxiao members
		if hid != "" {
			for _, m := range yxCtx.Members {
				if strings.EqualFold(strings.TrimSpace(m.ID), hid) {
					return m.ID, intelFallbackStr(strings.TrimSpace(m.Name), m.ID)
				}
			}
		}
		// 2. Match against configured member profiles to recover bound Yunxiao ID/Name
		var matchedProfile *domain.SplitMemberProfile
		for i := range memberProfiles {
			mp := &memberProfiles[i]
			if (hid != "" && mp.ID != "" && strings.EqualFold(mp.ID, hid)) || (hname != "" && strings.EqualFold(mp.Name, hname)) {
				matchedProfile = mp
				if mp.ID != "" {
					for _, m := range yxCtx.Members {
						if strings.EqualFold(strings.TrimSpace(m.ID), mp.ID) {
							return m.ID, intelFallbackStr(strings.TrimSpace(m.Name), mp.Name)
						}
					}
					return mp.ID, mp.Name
				}
				hname = mp.Name
				break
			}
		}
		// 3. Exact or unambiguous partial name match against Yunxiao members
		if hname != "" {
			low := strings.ToLower(hname)
			for _, m := range yxCtx.Members {
				if strings.EqualFold(strings.TrimSpace(m.Name), hname) {
					return m.ID, m.Name
				}
			}
			var partial *domain.TaskMemberOption
			for i := range yxCtx.Members {
				mn := strings.ToLower(strings.TrimSpace(yxCtx.Members[i].Name))
				if mn != "" && (strings.Contains(mn, low) || strings.Contains(low, mn)) {
					if partial != nil {
						partial = nil // ambiguous
						break
					}
					partial = &yxCtx.Members[i]
				}
			}
			if partial != nil {
				return partial.ID, partial.Name
			}
		}
		// If the name came from a user-configured SplitMemberProfile (even without bound Yunxiao ID),
		// preserve the profile name instead of dropping it and falling back to currentUser.
		if matchedProfile != nil {
			return matchedProfile.ID, matchedProfile.Name
		}
		// Never pass through an unverified hallucinated AI ID when authoritative Yunxiao members are loaded.
		if len(yxCtx.Members) > 0 {
			return "", ""
		}
		return hid, hname
	}

	alignRoleAndScopeToAssignee := func(it *domain.SubtaskSplitItem) {
		isSelfUser := false
		if yxCtx.CurrentUserID != "" && it.AssigneeID != "" {
			isSelfUser = strings.EqualFold(it.AssigneeID, yxCtx.CurrentUserID)
		} else if yxCtx.CurrentUserName != "" && it.AssigneeName != "" {
			isSelfUser = strings.EqualFold(it.AssigneeName, yxCtx.CurrentUserName)
		}
		mp := findMemberProfile(it.AssigneeID, it.AssigneeName)
		if mp != nil && len(mp.Roles) > 0 {
			roleMatchesProfile := false
			for _, rk := range mp.Roles {
				if strings.EqualFold(rk, it.Role) {
					roleMatchesProfile = true
					break
				}
			}
			if !roleMatchesProfile {
				// Align role with the matched member's configured role only if that role respects lockedRoles and scope guards.
				for _, rk := range mp.Roles {
					cand := intelNormalizeSplitRoleWithCfg(rk, cfg)
					if cand != "" && roleAllowed(cand) {
						it.Role = cand
						it.RoleLabel = intelSplitRoleLabelWithCfg(cand, cfg)
						break
					}
				}
			}
			if !isSelfUser {
				hasSelfRole := false
				for _, rk := range mp.Roles {
					if intelSplitRoleOwnerWithCfg(rk, cfg) == "self" {
						hasSelfRole = true
						break
					}
				}
				if hasSelfRole && yxCtx.CurrentUserID == "" && yxCtx.CurrentUserName == "" {
					it.OwnerScope = "self"
				} else {
					it.OwnerScope = "other"
				}
			} else {
				it.OwnerScope = "self"
			}
			intelAlignTitlePrefixToRole(it, cfg)
			return
		}
		if yxCtx.CurrentUserID != "" && it.AssigneeID != "" {
			if isSelfUser {
				it.OwnerScope = "self"
				if intelSplitRoleOwnerWithCfg(it.Role, cfg) != "self" {
					for _, cr := range cfg.EffectiveSplitRoles() {
						if cr.OwnerScope == "self" && roleAllowed(cr.ID) {
							it.Role = cr.ID
							it.RoleLabel = cr.Label
							break
						}
					}
				}
			} else {
				it.OwnerScope = "other"
				if intelSplitRoleOwnerWithCfg(it.Role, cfg) == "self" {
					// Re-map self role to a non-self backend role when assigned to a colleague.
					for _, cr := range cfg.EffectiveSplitRoles() {
						if cr.OwnerScope == "other" && roleAllowed(cr.ID) && (cr.ID == "backend_other" || strings.Contains(cr.Label, "后端")) {
							it.Role = cr.ID
							it.RoleLabel = cr.Label
							break
						}
					}
				}
			}
		}
		intelAlignTitlePrefixToRole(it, cfg)
	}

	subCompatibleCats := map[string]bool{}
	subCompatibleTypeIDs := map[string]bool{}
	subCompatibleDefaultByCat := map[string]domain.YunxiaoWorkitemTypeOption{}
	firstSubCat := ""
	if task.Source == domain.SourceYunxiao {
		for _, wt := range yxCtx.WorkitemTypes {
			if !wt.SubCompatible {
				continue
			}
			cat := strings.TrimSpace(wt.Category)
			if cat == "" {
				cat = "Task"
			}
			subCompatibleCats[cat] = true
			if wt.ID != "" {
				subCompatibleTypeIDs[wt.ID] = true
				if _, exists := subCompatibleDefaultByCat[cat]; !exists {
					subCompatibleDefaultByCat[cat] = wt
				}
			}
			if firstSubCat == "" {
				firstSubCat = cat
			}
		}
	}
	hasSubConstraint := len(subCompatibleCats) > 0

	for i := range prop.Items {
		it := &prop.Items[i]
		it.Role = intelNormalizeSplitRoleWithCfg(it.Role, cfg)
		if strings.TrimSpace(it.RoleLabel) == "" {
			it.RoleLabel = intelSplitRoleLabelWithCfg(it.Role, cfg)
		}
		if (it.AssigneeID == "" && it.AssigneeName == "") || (it.OwnerScope != "self" && it.OwnerScope != "other") {
			it.OwnerScope = intelSplitRoleOwnerWithCfg(it.Role, cfg)
		}
		switch strings.ToLower(strings.TrimSpace(it.WorkitemCategory)) {
		case "req", "需求", "子需求":
			it.WorkitemCategory = "Req"
		case "bug", "缺陷", "故障":
			it.WorkitemCategory = "Bug"
		default:
			it.WorkitemCategory = "Task"
		}
		if hasSubConstraint && !it.Locked {
			if !subCompatibleCats[it.WorkitemCategory] {
				if subCompatibleCats["Task"] {
					it.WorkitemCategory = "Task"
				} else if firstSubCat != "" {
					it.WorkitemCategory = firstSubCat
				}
				it.WorkitemTypeID = ""
				it.WorkitemTypeName = ""
			} else if it.WorkitemTypeID != "" && !subCompatibleTypeIDs[it.WorkitemTypeID] {
				it.WorkitemTypeID = ""
				it.WorkitemTypeName = ""
			}
		}
		if it.WorkitemTypeID != "" && len(yxCtx.WorkitemTypes) > 0 {
			// Validate that WorkitemTypeID belongs to the current target project and matches WorkitemCategory.
			validWT := false
			for _, wt := range yxCtx.WorkitemTypes {
				if wt.ID == it.WorkitemTypeID && (wt.Category == "" || strings.EqualFold(wt.Category, it.WorkitemCategory)) {
					validWT = true
					if it.WorkitemTypeName == "" {
						it.WorkitemTypeName = wt.Name
					}
					break
				}
			}
			if !validWT {
				it.WorkitemTypeID = ""
				it.WorkitemTypeName = ""
			}
		}
		if it.WorkitemTypeID == "" {
			pickDefault := func(defID string) string {
				if defID != "" && (!hasSubConstraint || it.Locked || subCompatibleTypeIDs[defID]) {
					return defID
				}
				return ""
			}
			if it.WorkitemCategory == "Req" {
				it.WorkitemTypeID = pickDefault(yxCtx.DefaultReqTypeID)
			} else if it.WorkitemCategory == "Bug" {
				it.WorkitemTypeID = pickDefault(yxCtx.DefaultBugTypeID)
			} else {
				it.WorkitemTypeID = pickDefault(yxCtx.DefaultTaskTypeID)
			}
			if it.WorkitemTypeID == "" && hasSubConstraint && !it.Locked {
				if subDef, ok := subCompatibleDefaultByCat[it.WorkitemCategory]; ok {
					it.WorkitemTypeID = subDef.ID
					it.WorkitemTypeName = subDef.Name
				}
			}
			if it.WorkitemTypeID == "" && yxCtx.DefaultTaskTypeID != "" {
				it.WorkitemTypeID = yxCtx.DefaultTaskTypeID
			}
		}
		if it.WorkitemTypeID != "" && it.WorkitemTypeName == "" {
			for _, wt := range yxCtx.WorkitemTypes {
				if wt.ID == it.WorkitemTypeID {
					it.WorkitemTypeName = wt.Name
					break
				}
			}
		}
		if it.SprintID != "" && len(yxCtx.Sprints) > 0 {
			validSP := false
			for _, sp := range yxCtx.Sprints {
				if sp.ID == it.SprintID {
					validSP = true
					if it.SprintName == "" {
						it.SprintName = sp.Name
					}
					break
				}
			}
			if !validSP {
				it.SprintID = ""
				it.SprintName = ""
			}
		}
		if !it.Locked && it.SprintID == "" {
			if yxCtx.DefaultSprintID != "" {
				if len(yxCtx.Sprints) == 0 {
					it.SprintID = yxCtx.DefaultSprintID
				} else {
					for _, sp := range yxCtx.Sprints {
						if sp.ID == yxCtx.DefaultSprintID {
							it.SprintID = sp.ID
							it.SprintName = sp.Name
							break
						}
					}
				}
			}
			if it.SprintID == "" && len(yxCtx.Sprints) > 0 {
				it.SprintID = yxCtx.Sprints[0].ID
				it.SprintName = yxCtx.Sprints[0].Name
			}
		}
		if it.SprintID != "" && it.SprintName == "" {
			for _, sp := range yxCtx.Sprints {
				if sp.ID == it.SprintID {
					it.SprintName = sp.Name
					break
				}
			}
		}
		if it.YunxiaoProjectID == "" && yxCtx.ProjectID != "" {
			it.YunxiaoProjectID = yxCtx.ProjectID
		}
		// Resolve AI-matched assignee (from SplitMemberProfiles) to authoritative Yunxiao member ID/Name first.
		// Never overwrite or clear user-locked draft item assignee choices.
		if !it.Locked {
			aiAssigned := false
			if it.AssigneeID != "" || it.AssigneeName != "" {
				rid, rname := resolveAssigneeFromHint(it.AssigneeID, it.AssigneeName)
				if rid != "" || rname != "" {
					it.AssigneeID = rid
					it.AssigneeName = rname
					aiAssigned = true
					alignRoleAndScopeToAssignee(it)
				} else if len(yxCtx.Members) > 0 {
					// Authoritative Yunxiao member list is loaded and neither ID nor name matched:
					// clear hallucinated AI assignee so downstream fallbacks / UI picker take over cleanly.
					it.AssigneeID = ""
					it.AssigneeName = ""
					it.AssigneeReason = ""
				}
			}
			// If AI defaulted to self (or left assignee blank) while configured SplitMemberProfiles contain
			// a much stronger concrete module owner for this subtask, prefer that domain owner!
			if len(memberProfiles) > 0 {
				if !aiAssigned {
					if bestMP := intelMatchBestMemberProfile(*it, task, memberProfiles, cfg, yxCtx.CurrentUserID, yxCtx.CurrentUserName, false); bestMP != nil {
						if rid, rname := resolveAssigneeFromHint(bestMP.ID, bestMP.Name); rid != "" || rname != "" {
							it.AssigneeID = rid
							it.AssigneeName = rname
							alignRoleAndScopeToAssignee(it)
							if resp := intelTruncateRunes(strings.TrimSpace(bestMP.Responsibility), 64); resp != "" {
								it.AssigneeReason = fmt.Sprintf("匹配成员分工：%s（%s）", intelFallbackStr(rname, bestMP.Name), resp)
							} else {
								it.AssigneeReason = fmt.Sprintf("按分工表匹配到 %s", intelFallbackStr(rname, bestMP.Name))
							}
						}
					}
				} else if it.OwnerScope == "self" && strings.TrimSpace(opts.ExtraPrompt) == "" && !hasLockedSelfRole {
					// Only override an AI self-assignment on initial auto splits (never when user follow-up prompt or locked self role asked for self).
					// domain match than the self profile (e.g. admin portal / search / sticker owned exclusively by a teammate).
					if bestMP := intelMatchBestMemberProfile(*it, task, memberProfiles, cfg, yxCtx.CurrentUserID, yxCtx.CurrentUserName, true); bestMP != nil {
						if rid, rname := resolveAssigneeFromHint(bestMP.ID, bestMP.Name); rid != "" || rname != "" {
							it.AssigneeID = rid
							it.AssigneeName = rname
							alignRoleAndScopeToAssignee(it)
							if resp := intelTruncateRunes(strings.TrimSpace(bestMP.Responsibility), 64); resp != "" {
								it.AssigneeReason = fmt.Sprintf("按分工表更匹配 %s（%s）", intelFallbackStr(rname, bestMP.Name), resp)
							} else {
								it.AssigneeReason = fmt.Sprintf("按分工表更匹配 %s", intelFallbackStr(rname, bestMP.Name))
							}
						}
					}
				}
			}
			// Auto-fill preferred assignee from sole matching member profile, saved role defaults, or Yunxiao currentUser for self.
			// Require both AssigneeID and AssigneeName empty so offline/local AI-matched names are preserved.
			if it.AssigneeID == "" && it.AssigneeName == "" {
				var roleProfiles []domain.SplitMemberProfile
				for _, mp := range memberProfiles {
					for _, rk := range mp.Roles {
						if strings.EqualFold(rk, it.Role) {
							roleProfiles = append(roleProfiles, mp)
							break
						}
					}
				}
				if len(roleProfiles) == 1 {
					if rid, rname := resolveAssigneeFromHint(roleProfiles[0].ID, roleProfiles[0].Name); rid != "" || rname != "" {
						it.AssigneeID = rid
						it.AssigneeName = rname
						alignRoleAndScopeToAssignee(it)
						if strings.TrimSpace(it.AssigneeReason) == "" {
							if resp := intelTruncateRunes(strings.TrimSpace(roleProfiles[0].Responsibility), 56); resp != "" {
								it.AssigneeReason = fmt.Sprintf("分工表中「%s」唯一对应成员（%s）", it.RoleLabel, resp)
							} else {
								it.AssigneeReason = fmt.Sprintf("分工表中「%s」唯一对应成员", it.RoleLabel)
							}
						}
					}
				}
			}
			if it.AssigneeID == "" && it.AssigneeName == "" {
				if it.OwnerScope == "self" && yxCtx.CurrentUserID != "" {
					it.AssigneeID = yxCtx.CurrentUserID
					it.AssigneeName = yxCtx.CurrentUserName
					if strings.TrimSpace(it.AssigneeReason) == "" {
						it.AssigneeReason = fmt.Sprintf("「%s」归属本人负责", it.RoleLabel)
					}
				} else if saved, ok := cfg.SplitRoleAssignees[it.Role]; ok && strings.TrimSpace(saved.ID) != "" {
					it.AssigneeID = saved.ID
					it.AssigneeName = saved.Name
					if strings.TrimSpace(it.AssigneeReason) == "" {
						it.AssigneeReason = fmt.Sprintf("沿用「%s」默认负责人配置", it.RoleLabel)
					}
				}
			}
			// If AI selected an assignee that matches a configured member profile but omitted assigneeReason,
			// backfill a concise local-only reference from the profile's responsibility description.
			if strings.TrimSpace(it.AssigneeReason) == "" && (it.AssigneeID != "" || it.AssigneeName != "") {
				if mp := findMemberProfile(it.AssigneeID, it.AssigneeName); mp != nil {
					if resp := intelTruncateRunes(strings.TrimSpace(mp.Responsibility), 64); resp != "" {
						it.AssigneeReason = fmt.Sprintf("匹配成员分工：%s", resp)
					}
				}
			}
			intelAlignTitlePrefixToRole(it, cfg)
			it.Description = intelFormatSplitBlockMarkdown(it.Description, "bullet")
			it.Acceptance = intelFormatSplitBlockMarkdown(it.Acceptance, "ordered")
		}
		// In requirement mode with Yunxiao connected, default to creating linked Yunxiao work items;
		// self-owned items also enter local inbox, while others stay tracked on the parent requirement only!
		// Preserve user-locked draft item CreateYunxiao / CreateLocalTask choices during follow-up refinement.
		if it.Locked {
			if it.CreateYunxiao && !yxCtx.CanCreate {
				it.CreateYunxiao = false
			}
			if it.CreateLocalTask == nil || (!it.CreateYunxiao && !*it.CreateLocalTask) {
				createLocal := !it.CreateYunxiao || it.OwnerScope == "self"
				it.CreateLocalTask = &createLocal
			}
		} else if prop.Mode == "requirement" && yxCtx.CanCreate {
			it.CreateYunxiao = true
			createLocal := it.OwnerScope == "self"
			it.CreateLocalTask = &createLocal
		} else {
			it.CreateYunxiao = false
			createLocal := true
			it.CreateLocalTask = &createLocal
		}
	// For non-Yunxiao tasks (DingTalk / Dida365 / Local), automatically carry original attachments/images
	// onto each newly generated Yunxiao subtask so nothing from the original request is lost.
	autoRefFiles := prop.AutoRefFiles
	if len(autoRefFiles) == 0 {
		autoRefFiles = intelBuildSplitAutoRefFiles(task)
		if len(autoRefFiles) > 0 {
			prop.AutoRefFiles = autoRefFiles
		}
	}
	if !it.Locked && task.Source != domain.SourceYunxiao && it.Attachments == nil && len(autoRefFiles) > 0 {
		it.Attachments = append([]domain.SplitRefFile(nil), autoRefFiles...)
	}
	}
}

var (
	intelServerScopePrefixRe = regexp.MustCompile(`^(?:\s*[【\[（(]\s*(服务端|后端|云侧|云端|后台|管理后台|算法|服务端开发|后端开发)\s*[】\]）)])`)
	intelBackendPrefixRe     = regexp.MustCompile(`^\s*(?:[【\[（(]\s*(?:后端|服务端|后端开发|服务端开发)\s*[】\]）)]\s*|(?:后端|服务端)\s*[-：:]\s*)`)
	intelYxSerialTokenRe     = regexp.MustCompile(`\b([A-Z]{2,12}-\d{1,8})\b`)
	intelOriginSerialRefRe   = regexp.MustCompile(`(?i)(?:\*{0,2}(?:关联)?原需求\*{0,2}|拆自|父需求|上游需求|来源)\s*[：:\s\[]*([A-Z]{2,12}-\d{1,8})`)
	intelAppScopePrefixRe    = regexp.MustCompile(`(?i)^(?:\s*[【\[（(]\s*(app|ios|android|客户端|移动端|端侧)\s*[】\]）)])`)
	intelOriginSplitDescRe   = regexp.MustCompile(`(?i)(?:\*\*原需求\*\*|原需求\s*[：:]|拆自\s*[A-Z]{2,10}-\d+|来源\s*[：:]\s*[A-Z]{2,10}-\d+|\*\*服务端交付\*\*)`)
	intelMemberIdentRe       = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_-]{1,31}`)
	intelMemberStopIdents    = map[string]bool{
		"se": true, "pm": true, "rd": true, "qa": true, "fe": true, "be": true,
		"p0": true, "p1": true, "p2": true, "v1": true, "v2": true, "v3": true,
		"api": true, "app": true, "web": true, "http": true, "https": true,
	}
	intelMemberStopBigrams = map[string]bool{
		"负责": true, "以及": true, "包括": true, "配合": true, "协助": true, "协同": true,
		"持续": true, "跟进": true, "优化": true, "支撑": true, "一些": true, "实现": true,
		"兼顾": true, "分担": true, "唯一": true, "主责": true, "整体": true, "衔接": true,
		"交付": true, "推进": true, "开发": true, "维护": true, "相关": true, "模块": true,
		"链路": true, "接口": true, "能力": true, "方案": true, "工作": true, "功能": true,
		"系统": true, "需求": true, "任务": true, "问题": true, "缺陷": true, "修复": true,
		"处理": true, "排查": true, "支持": true, "对应": true, "核心": true, "主要": true,
		"其他": true, "或者": true, "另外": true, "统筹": true, "把关": true, "对齐": true,
		"排期": true, "复盘": true, "每周": true, "体验": true, "效果": true, "速度": true,
		"转化": true, "降本": true, "机动": true, "专项": true, "一体": true, "服务": true,
	}
)

func intelIsAppLikeSplitRole(roleID, roleLabel string) bool {
	id := strings.ToLower(strings.TrimSpace(roleID))
	lbl := strings.ToLower(strings.TrimSpace(roleLabel))
	if id == "app" || id == "ios" || id == "android" || id == "mobile" || id == "client" {
		return true
	}
	return strings.Contains(lbl, "app") || strings.Contains(lbl, "客户端") || strings.Contains(lbl, "移动端") || strings.Contains(lbl, "ios") || strings.Contains(lbl, "android")
}

// intelAlignTitlePrefixToRole fixes contradictory leading [后端]/[服务端] prefixes when the item's
// resolved role/service is clearly frontend or admin-frontend (e.g. "[后端] oona-web ...").
func intelAlignTitlePrefixToRole(it *domain.SubtaskSplitItem, cfg domain.AppSettings) {
	if it == nil || it.Locked {
		return
	}
	title := strings.TrimSpace(it.Title)
	if title == "" {
		return
	}
	roleLow := strings.ToLower(strings.TrimSpace(it.Role))
	lblLow := strings.ToLower(strings.TrimSpace(it.RoleLabel))
	svcLow := strings.ToLower(strings.TrimSpace(it.ServiceName))
	titleLow := strings.ToLower(title)
	isFrontendRole := roleLow == "frontend" || strings.Contains(lblLow, "前端") || strings.Contains(lblLow, "web")
	isFrontendSvc := strings.Contains(svcLow, "oona-web") || strings.Contains(svcLow, "frontend") || strings.Contains(titleLow, "oona-web") || strings.Contains(titleLow, "appmng-frontend")
	if !isFrontendRole && !isFrontendSvc {
		return
	}
	// Do not touch titles explicitly targeting a pure backend service unless role itself is frontend.
	if !isFrontendRole && (strings.Contains(titleLow, "community") || strings.Contains(titleLow, "bffoona") || strings.Contains(titleLow, "apigw") || strings.Contains(titleLow, "cif")) {
		return
	}
	if loc := intelBackendPrefixRe.FindStringIndex(title); loc != nil && loc[0] == 0 {
		rest := strings.TrimSpace(title[loc[1]:])
		if rest == "" {
			return
		}
		prefix := "[前端] "
		if strings.Contains(titleLow, "管理后台") || strings.Contains(titleLow, "后台") || strings.Contains(titleLow, "oona-web") || strings.Contains(titleLow, "appmng") {
			prefix = "[管理后台] "
		}
		if strings.HasPrefix(rest, "[") || strings.HasPrefix(rest, "【") {
			prefix = strings.TrimSpace(prefix)
		}
		it.Title = prefix + rest
	}
}

func intelExtractTaskSerial(task domain.Task) string {
	for _, cand := range []string{task.SourceLabel, task.Title} {
		if m := intelYxSerialTokenRe.FindStringSubmatch(cand); len(m) >= 2 {
			return strings.ToUpper(m[1])
		}
	}
	return ""
}

func intelExtractReferencedSerials(task domain.Task) []string {
	selfSerial := intelExtractTaskSerial(task)
	seen := map[string]bool{}
	var out []string
	for _, text := range []string{task.Description, task.ExtraNotes} {
		for _, m := range intelOriginSerialRefRe.FindAllStringSubmatch(text, 8) {
			if len(m) < 2 {
				continue
			}
			sn := strings.ToUpper(strings.TrimSpace(m[1]))
			if sn == "" || sn == selfSerial || seen[sn] {
				continue
			}
			seen[sn] = true
			out = append(out, sn)
		}
	}
	return out
}

// intelFindRelatedSplitTasks finds open parent/child/sibling tasks referencing the same requirement serial
// (e.g. WTFP-1783 and colleague-created subtask WTFP-1798) so users are alerted before duplicate splitting.
func intelFindRelatedSplitTasks(task domain.Task, allTasks []domain.Task, jobs []domain.SplitJobSummary) []domain.SplitRelatedTaskHint {
	if len(allTasks) == 0 {
		return nil
	}
	selfSerial := intelExtractTaskSerial(task)
	selfRefs := intelExtractReferencedSerials(task)
	selfRefSet := map[string]bool{}
	for _, sn := range selfRefs {
		selfRefSet[sn] = true
	}
	if selfSerial == "" && len(selfRefSet) == 0 {
		return nil
	}
	jobStatusByID := make(map[string]string, len(jobs))
	for _, j := range jobs {
		if j.TaskID != "" && j.Status != "" {
			jobStatusByID[j.TaskID] = string(j.Status)
		}
	}
	var out []domain.SplitRelatedTaskHint
	seen := map[string]bool{task.ID: true}
	for _, other := range allTasks {
		if other.ID == "" || seen[other.ID] || other.Status == domain.StatusArchived {
			continue
		}
		otherSerial := intelExtractTaskSerial(other)
		otherRefs := intelExtractReferencedSerials(other)
		rel := ""
		if otherSerial != "" && selfRefSet[otherSerial] {
			rel = "parent"
		} else if selfSerial != "" {
			for _, ref := range otherRefs {
				if ref == selfSerial {
					rel = "child"
					break
				}
			}
		}
		if rel == "" && len(selfRefSet) > 0 && len(otherRefs) > 0 {
			for _, ref := range otherRefs {
				if selfRefSet[ref] {
					rel = "sibling"
					break
				}
			}
		}
		if rel == "" {
			continue
		}
		seen[other.ID] = true
		out = append(out, domain.SplitRelatedTaskHint{
			TaskID:             other.ID,
			Serial:             otherSerial,
			Title:              other.Title,
			Relation:           rel,
			SplitChildrenCount: len(other.SplitChildren),
			SplitJobStatus:     jobStatusByID[other.ID],
			SplitReviewed:      other.SplitReviewed,
		})
		if len(out) >= 5 {
			break
		}
	}
	return out
}

// intelDetectServerScopedSubtask reports whether a task is already a server/cloud/admin/algorithm-scoped
// subtask (e.g. split over from an upstream App/client requirement by a colleague) so AI Split should NOT
// re-split out an App/client subtask unless the user explicitly asks for one.
func intelDetectServerScopedSubtask(task domain.Task) (bool, string) {
	title := strings.TrimSpace(task.Title)
	desc := strings.TrimSpace(task.Description)
	if intelAppScopePrefixRe.MatchString(title) {
		return false, ""
	}
	hasOrigin := intelOriginSplitDescRe.MatchString(desc)
	if m := intelServerScopePrefixRe.FindStringSubmatch(title); len(m) >= 2 {
		if hasOrigin {
			return true, fmt.Sprintf("标题带「%s」范围标记且正文含上游原需求来源", m[1])
		}
		return true, fmt.Sprintf("标题明确限定为「%s」专项单", m[1])
	}
	if hasOrigin {
		head := desc
		if r := []rune(head); len(r) > 400 {
			head = string(r[:400])
		}
		lowHead := strings.ToLower(head)
		if strings.Contains(lowHead, "服务端交付") || strings.Contains(lowHead, "云侧统筹") ||
			strings.Contains(lowHead, "云侧交付") || strings.Contains(lowHead, "后端交付") ||
			strings.Contains(lowHead, "服务端接口") {
			return true, "正文注明为上游拆转的服务端/云侧专项单"
		}
	}
	return false, ""
}

// intelPromptExplicitlyRequestsApp reports whether the user explicitly locked an App role or
// affirmatively asked to split an App/client subtask in ExtraPrompt (ignoring negative phrases like "不拆APP").
func intelPromptExplicitlyRequestsApp(opts domain.SplitProposalOptions, lockedRoles []string) bool {
	for _, r := range lockedRoles {
		if intelIsAppLikeSplitRole(r, "") {
			return true
		}
	}
	extra := strings.ToLower(strings.TrimSpace(opts.ExtraPrompt))
	if extra == "" {
		return false
	}
	// Strip negated mentions before checking affirmative requests.
	for _, neg := range []string{"不要拆app", "不拆app", "不用拆app", "无需app", "不需要app", "不涉及app", "不要app", "不要客户端", "不拆客户端", "不涉及客户端", "不要移动端", "不拆移动端"} {
		extra = strings.ReplaceAll(extra, neg, " ")
	}
	return intelContainsAny(extra, []string{"拆app", "加app", "含app", "包含app", "需要app", "拆出app", "拆分app", "给app建", "app子单", "app任务", "拆客户端", "客户端子单", "拆移动端", "移动端任务", "拆ios", "拆android"})
}

// intelFilterOutOfScopeSplitRoles removes spurious APP/client items when splitting an already server-scoped
// subtask (unless the user explicitly locked APP or requested it in ExtraPrompt), cleanly remapping DependsOnIndex.
func intelFilterOutOfScopeSplitRoles(prop *domain.SubtaskSplitProposal, task domain.Task, opts domain.SplitProposalOptions, lockedRoles []string, cfg domain.AppSettings) {
	if prop == nil || len(prop.Items) == 0 {
		return
	}
	isServerScoped, _ := intelDetectServerScopedSubtask(task)
	if !isServerScoped || intelPromptExplicitlyRequestsApp(opts, lockedRoles) {
		return
	}
	if len(prop.Items) == 1 {
		it := prop.Items[0]
		role := intelNormalizeSplitRoleWithCfg(it.Role, cfg)
		lbl := intelFallbackStr(strings.TrimSpace(it.RoleLabel), intelSplitRoleLabelWithCfg(role, cfg))
		if !it.Locked && intelIsAppLikeSplitRole(role, lbl) {
			prop.Warnings = append(prop.Warnings, "当前原单属于服务端/云侧专项单，AI 误拆成了 APP/客户端角色，请确认改为后端角色或直接转派")
		}
		return
	}
	filtered := make([]domain.SubtaskSplitItem, 0, len(prop.Items))
	oldToNew := make(map[int]int, len(prop.Items))
	removedCount := 0
	for i, it := range prop.Items {
		role := intelNormalizeSplitRoleWithCfg(it.Role, cfg)
		lbl := intelFallbackStr(strings.TrimSpace(it.RoleLabel), intelSplitRoleLabelWithCfg(role, cfg))
		if !it.Locked && intelIsAppLikeSplitRole(role, lbl) {
			removedCount++
			continue
		}
		oldToNew[i] = len(filtered)
		filtered = append(filtered, it)
	}
	if removedCount == 0 || len(filtered) == 0 {
		return
	}
	for i := range filtered {
		if filtered[i].DependsOnIndex >= 0 {
			if mapped, ok := oldToNew[filtered[i].DependsOnIndex]; ok && mapped != i {
				filtered[i].DependsOnIndex = mapped
			} else {
				filtered[i].DependsOnIndex = -1
			}
		}
	}
	prop.Items = filtered
}

func intelExtractMemberDomainTokens(text string) (idents map[string]bool, bigrams map[string]bool) {
	idents = map[string]bool{}
	bigrams = map[string]bool{}
	if strings.TrimSpace(text) == "" {
		return idents, bigrams
	}
	for _, tok := range intelMemberIdentRe.FindAllString(text, -1) {
		lt := strings.ToLower(strings.Trim(tok, "_-"))
		if len(lt) < 2 || intelMemberStopIdents[lt] {
			continue
		}
		idents[lt] = true
	}
	var run []rune
	flush := func() {
		if len(run) >= 2 {
			for i := 0; i < len(run)-1; i++ {
				bg := string(run[i : i+2])
				if !intelMemberStopBigrams[bg] {
					bigrams[bg] = true
				}
			}
		}
		run = run[:0]
	}
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			run = append(run, r)
		} else {
			flush()
		}
	}
	flush()
	return idents, bigrams
}

func intelProfileIsSelf(mp domain.SplitMemberProfile, cfg domain.AppSettings, currentUserID, currentUserName string) bool {
	if currentUserID != "" && mp.ID != "" && strings.EqualFold(mp.ID, currentUserID) {
		return true
	}
	if currentUserName != "" && mp.Name != "" && strings.EqualFold(mp.Name, currentUserName) {
		return true
	}
	if len(mp.Roles) > 0 {
		allSelf := true
		for _, rk := range mp.Roles {
			if intelSplitRoleOwnerWithCfg(rk, cfg) != "self" {
				allSelf = false
				break
			}
		}
		if allSelf {
			return true
		}
	}
	return false
}

func intelProfileCompatibleWithRole(mp domain.SplitMemberProfile, itemRole string, cfg domain.AppSettings) bool {
	if len(mp.Roles) == 0 {
		return true
	}
	normItem := intelNormalizeSplitRoleWithCfg(itemRole, cfg)
	for _, rk := range mp.Roles {
		if strings.EqualFold(rk, normItem) {
			return true
		}
	}
	// Backend & admin-frontend tracks frequently overlap (e.g. a full-stack admin owner listed under backend_other
	// for a subtask tagged backend_self or frontend). Never cross-match algorithm/app/qa into backend tracks.
	isBackendOrFE := normItem == "backend_self" || normItem == "backend_other" || normItem == "frontend"
	if isBackendOrFE {
		for _, rk := range mp.Roles {
			r := strings.ToLower(strings.TrimSpace(rk))
			if r == "backend_self" || r == "backend_other" || r == "frontend" {
				return true
			}
		}
	}
	return false
}

// intelMatchBestMemberProfile scores user-configured SplitMemberProfiles against a subtask's title,
// serviceName, and description using generic token extraction from each member's Responsibility description.
// When strictOverrideSelf is true, it returns a non-self teammate ONLY when their domain match overwhelmingly
// exceeds the current user's own profile score (preventing habitual self-assignment on colleague-owned modules).
func intelMatchBestMemberProfile(
	item domain.SubtaskSplitItem,
	parent domain.Task,
	profiles []domain.SplitMemberProfile,
	cfg domain.AppSettings,
	currentUserID, currentUserName string,
	strictOverrideSelf bool,
) *domain.SplitMemberProfile {
	if len(profiles) == 0 {
		return nil
	}
	titleText := strings.TrimSpace(item.Title + " " + item.ServiceName)
	bodyText := strings.TrimSpace(item.Description + "\n" + parent.Title)
	titleIdents, titleBigrams := intelExtractMemberDomainTokens(titleText)
	bodyIdents, bodyBigrams := intelExtractMemberDomainTokens(bodyText)

	scoreProfile := func(mp domain.SplitMemberProfile) int {
		if strings.TrimSpace(mp.Responsibility) == "" {
			return 0
		}
		pIdents, pBigrams := intelExtractMemberDomainTokens(mp.Responsibility)
		score := 0
		for id := range pIdents {
			if titleIdents[id] {
				if len(id) >= 4 || strings.Contains(id, "-") {
					score += 6
				} else {
					score += 4
				}
			} else if bodyIdents[id] {
				if len(id) >= 4 || strings.Contains(id, "-") {
					score += 4
				} else {
					score += 3
				}
			}
		}
		for bg := range pBigrams {
			if titleBigrams[bg] {
				score += 2
			} else if bodyBigrams[bg] {
				score += 1
			}
		}
		return score
	}

	var bestOverall *domain.SplitMemberProfile
	bestOverallScore := 0
	bestOverallIsSelf := true

	var bestColleague *domain.SplitMemberProfile
	bestColleagueScore := 0
	bestSelfScore := 0

	var selfRespLow string
	for i := range profiles {
		mp := &profiles[i]
		if !intelProfileCompatibleWithRole(*mp, item.Role, cfg) {
			continue
		}
		sc := scoreProfile(*mp)
		isSelf := intelProfileIsSelf(*mp, cfg, currentUserID, currentUserName)
		if isSelf {
			selfRespLow = strings.ToLower(mp.Responsibility)
			if sc > bestSelfScore {
				bestSelfScore = sc
			}
		} else {
			if sc > bestColleagueScore {
				bestColleagueScore = sc
				bestColleague = mp
			}
		}
		if sc > bestOverallScore || (sc == bestOverallScore && sc > 0 && bestOverallIsSelf && !isSelf) {
			bestOverallScore = sc
			bestOverall = mp
			bestOverallIsSelf = isSelf
		}
	}

	if strictOverrideSelf {
		// Override an AI self-assignment on strong colleague domain ownership; when the current user's profile
		// explicitly marks a lead/coordinator role ("统筹/SE/把关/评审"), allow a colleague with explicit
		// module ownership to win even when both profiles mention the same repo name.
		selfIsLead := strings.Contains(selfRespLow, "统筹") || strings.Contains(selfRespLow, "se") || strings.Contains(selfRespLow, "把关") || strings.Contains(selfRespLow, "评审")
		margin := 4
		if selfIsLead && bestColleague != nil {
			cLow := strings.ToLower(bestColleague.Responsibility)
			if strings.Contains(cLow, "主责") || strings.Contains(cLow, "负责") || strings.Contains(cLow, "开发") || strings.Contains(cLow, "维护") {
				margin = 0
			}
		}
		if bestColleague != nil && bestColleagueScore >= 4 && bestColleagueScore >= bestSelfScore+margin {
			return bestColleague
		}
		return nil
	}
	if bestOverall != nil && bestOverallScore >= 3 {
		return bestOverall
	}
	return nil
}

var (
	intelLineMarkerNormRe  = regexp.MustCompile(`^\s*(?:\((\d{1,2})\)|（(\d{1,2})）|(\d{1,2})[)）、.]|[-*•·])\s+(.+)$`)
	intelLineNumOnlyRe     = regexp.MustCompile(`^\s*(?:\((\d{1,2})\)|（(\d{1,2})）|(\d{1,2})[)）、])\s*(.+)$`)
	intelListItemLabelRe   = regexp.MustCompile(`^(\d{1,2}\.\s+|[-*]\s+)([^：:\n*` + "`" + `\[\]]{2,20})([：:])(.*)$`)
	intelInlineNumMarkerRe = regexp.MustCompile(`(?:^|[。；;！？!?\s])(?:(\d{1,2})[)）、.]|[\(（](\d{1,2})[\)）])\s*`)
)

// intelFormatSplitBlockMarkdown turns single-line walls of inline numbered items
// (e.g. "1) TD-01：...。2) TD-07：..." or "1. xxx；2. yyy；3. zzz") into clean,
// multi-line Markdown lists with bolded concise lead-in labels.
// listStyle is "bullet" (for 任务要求/功能要求/排查与修复要求) or "ordered" (for 验收标准).
func intelFormatSplitBlockMarkdown(raw string, listStyle string) string {
	text := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if text == "" {
		return ""
	}
	rawLines := strings.Split(text, "\n")
	outLines := make([]string, 0, len(rawLines)+4)
	inFence := false
	isOrdered := listStyle == "ordered"

	boldLeadLabel := func(line string) string {
		m := intelListItemLabelRe.FindStringSubmatch(line)
		if len(m) != 5 {
			return line
		}
		prefix, label, colon, rest := m[1], strings.TrimSpace(m[2]), m[3], m[4]
		if label == "" || strings.ContainsAny(label, "，。；;,！？/\\") {
			return line
		}
		lowLbl := strings.ToLower(label)
		if strings.Contains(lowLbl, "http") || strings.Contains(lowLbl, "www.") {
			return line
		}
		if colon == ":" {
			if rest == "" || (rest[0] != ' ' && rest[0] < 0x80) {
				return line
			}
		}
		return prefix + "**" + label + "**" + colon + rest
	}

	splitInlineSequential := func(line string) []string {
		matches := intelInlineNumMarkerRe.FindAllStringSubmatchIndex(line, -1)
		if len(matches) < 2 {
			return nil
		}
		type hit struct {
			num       int
			matchBeg  int
			markerBeg int
			contentAt int
		}
		var hits []hit
		for _, m := range matches {
			numStr := ""
			if m[2] >= 0 && m[3] > m[2] {
				numStr = line[m[2]:m[3]]
			} else if m[4] >= 0 && m[5] > m[4] {
				numStr = line[m[4]:m[5]]
			}
			n, err := strconv.Atoi(numStr)
			if err != nil || n < 1 || n > 20 {
				continue
			}
			if m[1] < len(line) && line[m[1]] >= '0' && line[m[1]] <= '9' {
				continue
			}
			markerBeg := m[0]
			if m[2] >= 0 && m[2] > m[0] {
				markerBeg = m[2]
			} else if m[4] >= 0 && m[4] > m[0] {
				prefixSlice := line[m[0]:m[4]]
				if idx := strings.LastIndexAny(prefixSlice, "(（"); idx >= 0 {
					markerBeg = m[0] + idx
				} else {
					markerBeg = m[4]
				}
			}
			hits = append(hits, hit{num: n, matchBeg: m[0], markerBeg: markerBeg, contentAt: m[1]})
		}
		var chain []hit
		want := 1
		for _, h := range hits {
			if h.num == want {
				chain = append(chain, h)
				want++
			}
		}
		if len(chain) < 2 {
			return nil
		}
		var parts []string
		if lead := strings.TrimSpace(line[:chain[0].markerBeg]); lead != "" {
			parts = append(parts, lead, "")
		}
		for i, h := range chain {
			end := len(line)
			if i+1 < len(chain) {
				end = chain[i+1].markerBeg
			}
			seg := strings.TrimSpace(line[h.contentAt:end])
			if seg == "" {
				continue
			}
			var itemLine string
			if isOrdered {
				itemLine = fmt.Sprintf("%d. %s", h.num, seg)
			} else {
				itemLine = "- " + seg
			}
			parts = append(parts, boldLeadLabel(itemLine))
		}
		if len(parts) < 2 {
			return nil
		}
		return parts
	}

	ordSeq := 1
	for _, rawLine := range rawLines {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			outLines = append(outLines, rawLine)
			continue
		}
		if inFence || trimmed == "" {
			outLines = append(outLines, rawLine)
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			ordSeq = 1
			outLines = append(outLines, trimmed)
			continue
		}
		if expanded := splitInlineSequential(trimmed); len(expanded) > 0 {
			outLines = append(outLines, expanded...)
			ordSeq += len(expanded)
			continue
		}
		if isOrdered {
			if m := intelLineMarkerNormRe.FindStringSubmatch(trimmed); len(m) == 5 {
				body := strings.TrimSpace(m[4])
				if body != "" {
					outLines = append(outLines, boldLeadLabel(fmt.Sprintf("%d. %s", ordSeq, body)))
					ordSeq++
					continue
				}
			}
			if m := intelLineNumOnlyRe.FindStringSubmatch(trimmed); len(m) == 5 {
				body := strings.TrimSpace(m[4])
				if body != "" {
					outLines = append(outLines, boldLeadLabel(fmt.Sprintf("%d. %s", ordSeq, body)))
					ordSeq++
					continue
				}
			}
			outLines = append(outLines, fmt.Sprintf("%d. %s", ordSeq, trimmed))
			ordSeq++
			continue
		}
		// Bullet style for description body
		if m := intelLineNumOnlyRe.FindStringSubmatch(trimmed); len(m) == 5 {
			body := strings.TrimSpace(m[4])
			if body != "" {
				outLines = append(outLines, boldLeadLabel("- "+body))
				continue
			}
		}
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || (len(trimmed) >= 3 && trimmed[0] >= '1' && trimmed[0] <= '9' && strings.Contains(trimmed[:min(4, len(trimmed))], ". ")) {
			outLines = append(outLines, boldLeadLabel(trimmed))
			continue
		}
		outLines = append(outLines, rawLine)
	}
	res := strings.TrimSpace(strings.Join(outLines, "\n"))
	for strings.Contains(res, "\n\n\n") {
		res = strings.ReplaceAll(res, "\n\n\n", "\n\n")
	}
	return res
}

type intelYunxiaoStyleHeadings struct {
	bgHeading   string
	bodyHeading string
	svcLabel    string
}

func intelYunxiaoStyleForCategory(cat string) intelYunxiaoStyleHeadings {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "req", "需求", "子需求":
		return intelYunxiaoStyleHeadings{
			bgHeading:   "### 需求背景与目标",
			bodyHeading: "### 功能要求",
			svcLabel:    "涉及范围",
		}
	case "bug", "缺陷", "故障":
		return intelYunxiaoStyleHeadings{
			bgHeading:   "### 问题现象与范围",
			bodyHeading: "### 排查与修复要求",
			svcLabel:    "涉及服务",
		}
	default:
		return intelYunxiaoStyleHeadings{
			bgHeading:   "### 背景与范围",
			bodyHeading: "### 任务要求",
			svcLabel:    "涉及服务",
		}
	}
}

var (
	yunxiaoLeakLineRe  = regexp.MustCompile(`(?i)^\s*(?:[-*]\s*)?(?:\*\*)?(?:拆单依据|拆分依据|指派依据|分工依据|仅本地参考|本地参考)(?:\*\*)?\s*[：:]`)
	yunxiaoOutsourceRe = regexp.MustCompile(`外包(?:同事|人员|研发|同学|团队|后端|前端|测试)?`)
	yunxiaoSecondPerRe = regexp.MustCompile(`由你(?:独立|来|直接)?负责`)
)

// intelSanitizeYunxiaoText deterministically strips leaked internal assignment rationale,
// forbidden "外包" labels, and second-person "由你负责" phrasing before writing to Yunxiao.
func intelSanitizeYunxiaoText(raw string) string {
	text := strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		if yunxiaoLeakLineRe.MatchString(ln) {
			continue
		}
		cleaned := yunxiaoOutsourceRe.ReplaceAllString(ln, "协作研发")
		cleaned = yunxiaoSecondPerRe.ReplaceAllString(cleaned, "")
		kept = append(kept, cleaned)
	}
	out := strings.TrimSpace(strings.Join(kept, "\n"))
	for strings.Contains(out, "\n\n\n") {
		out = strings.ReplaceAll(out, "\n\n\n", "\n\n")
	}
	return out
}

func intelResolveYunxiaoSubtaskDescription(parent domain.Task, it domain.SubtaskSplitItem) string {
	if custom := strings.TrimSpace(it.YunxiaoDescription); custom != "" {
		return intelSanitizeYunxiaoText(custom)
	}
	st := intelYunxiaoStyleForCategory(it.WorkitemCategory)
	desc := intelSanitizeYunxiaoText(intelFormatSplitBlockMarkdown(it.Description, "bullet"))
	acc := intelSanitizeYunxiaoText(intelFormatSplitBlockMarkdown(it.Acceptance, "ordered"))

	var metaBullets []string
	if parent.Source == domain.SourceYunxiao {
		parentRef := strings.TrimSpace(parent.Title)
		if lbl := strings.TrimSpace(parent.SourceLabel); lbl != "" {
			lbl = strings.TrimPrefix(lbl, "云效 · ")
			lbl = strings.TrimSpace(lbl)
			if lbl != "" {
				parentRef = lbl + " · " + parentRef
			}
		}
		if strings.TrimSpace(parent.SourceURL) != "" && parentRef != "" {
			metaBullets = append(metaBullets, fmt.Sprintf("- **关联原需求**：[%s](%s)", parentRef, strings.TrimSpace(parent.SourceURL)))
		} else if parentRef != "" {
			metaBullets = append(metaBullets, fmt.Sprintf("- **关联原需求**：%s", parentRef))
		}
	}
	if svc := strings.TrimSpace(it.ServiceName); svc != "" && !strings.Contains(desc, "**"+st.svcLabel+"**") {
		metaBullets = append(metaBullets, fmt.Sprintf("- **%s**：%s", st.svcLabel, svc))
	}

	var sections []string
	hasCustomBg := strings.HasPrefix(desc, "### 背景") || strings.HasPrefix(desc, "### 需求背景") || strings.HasPrefix(desc, "### 问题现象")
	if len(metaBullets) > 0 && !hasCustomBg {
		sections = append(sections, st.bgHeading+"\n\n"+strings.Join(metaBullets, "\n"))
	}
	if desc != "" {
		if strings.HasPrefix(desc, "### ") {
			sections = append(sections, desc)
		} else {
			sections = append(sections, st.bodyHeading+"\n\n"+desc)
		}
	}
	if acc != "" && !strings.Contains(desc, "### 验收标准") {
		sections = append(sections, "### 验收标准\n\n"+acc)
	}
	return strings.TrimSpace(strings.Join(sections, "\n\n"))
}

func intelBuildYunxiaoSubtaskMarkdown(parent domain.Task, it domain.SubtaskSplitItem, body string) string {
	var sections []string
	st := intelYunxiaoStyleForCategory(it.WorkitemCategory)
	if parent.Source == domain.SourceYunxiao {
		parentRef := strings.TrimSpace(parent.Title)
		if lbl := strings.TrimSpace(parent.SourceLabel); lbl != "" {
			lbl = strings.TrimPrefix(lbl, "云效 · ")
			lbl = strings.TrimSpace(lbl)
			if lbl != "" {
				parentRef = lbl + " · " + parentRef
			}
		}
		if strings.TrimSpace(parent.SourceURL) != "" && parentRef != "" {
			sections = append(sections, fmt.Sprintf("%s\n\n- **关联原需求**：[%s](%s)", st.bgHeading, parentRef, strings.TrimSpace(parent.SourceURL)))
		} else if parentRef != "" {
			sections = append(sections, fmt.Sprintf("%s\n\n- **关联原需求**：%s", st.bgHeading, parentRef))
		}
	}
	if cleaned := intelSanitizeYunxiaoText(body); cleaned != "" {
		sections = append(sections, cleaned)
	}
	return strings.TrimSpace(strings.Join(sections, "\n\n"))
}

func intelHeuristicSplitTask(task domain.Task) domain.SubtaskSplitProposal {
	rawText := strings.TrimSpace(task.Description)
	if notes := strings.TrimSpace(task.ExtraNotes); notes != "" {
		if rawText != "" {
			rawText += "\n" + notes
		} else {
			rawText = notes
		}
	}

	// 1. Extract explicit numbered / bullet / heading items
	var extracted []string
	for _, line := range strings.Split(rawText, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if m := intelListItemRe.FindStringSubmatch(line); len(m) == 2 {
			clause := strings.TrimSpace(m[1])
			if len([]rune(clause)) >= 4 {
				extracted = append(extracted, clause)
			}
		}
	}

	rationale := "按任务描述中的条目自动拆分为可独立推进的子任务。"

	// 2. If no explicit list items, try splitting multi-clause text by newlines / semicolons
	if len(extracted) < 2 && rawText != "" {
		parts := intelSplitClauses(rawText)
		if len(parts) >= 2 {
			extracted = parts
			rationale = "按描述中的独立要点拆分为边界清晰的子任务。"
		}
	}

	if len(extracted) >= 2 {
		if len(extracted) > 5 {
			// Fold trailing clauses into the 5th item so nothing is lost
			merged := strings.Join(extracted[4:], "；")
			extracted = append(extracted[:4], merged)
		}
		items := make([]domain.SubtaskSplitItem, 0, len(extracted))
		seqHints := []string{"然后", "再", "接着", "之后", "基于上一步", "依赖", "完成后", "验证", "测试", "上线"}
		for i, clause := range extracted {
			dep := -1
			if i > 0 && intelContainsAny(strings.ToLower(clause), seqHints) {
				dep = i - 1
			}
			items = append(items, domain.SubtaskSplitItem{
				Title:          intelExtractClauseTitle(clause, 42),
				Description:    clause,
				Acceptance:     "完成该子项实现并确认与原任务目标一致。",
				DependsOnIndex: dep,
			})
		}
		return domain.SubtaskSplitProposal{
			TaskID:    task.ID,
			Items:     items,
			Rationale: rationale,
			Engine:    "本地规则拆分",
		}
	}

	// 3. Fallback: clean 3-step engineering workflow tailored to bug vs feature
	shortTitle := intelTruncateRunes(strings.TrimSpace(task.Title), 32)
	isBug := intelContainsAny(strings.ToLower(task.SourceCategory+" "+task.Title+" "+rawText), []string{"缺陷", "bug", "修复", "报错", "异常", "崩溃", "失败"})
	if isBug {
		return domain.SubtaskSplitProposal{
			TaskID:    task.ID,
			Rationale: "原任务描述未分条列出，已按缺陷排查标准拆分为「根因定位 → 修复实现 → 回归验证」三步串联链路。",
			Engine:    "本地规则拆分",
			Items: []domain.SubtaskSplitItem{
				{
					Title:          "定位根因与复现：" + shortTitle,
					Description:    "复现问题现象，定位涉及的代码路径、日志或数据状态，明确根因与影响面。",
					Acceptance:     "输出可复现路径与明确根因结论。",
					DependsOnIndex: -1,
				},
				{
					Title:          "实施修复与边界保护：" + shortTitle,
					Description:    "基于根因结论实施最小化精确修复，并补齐必要的空值/边界异常处理。",
					Acceptance:     "代码修改干净聚焦，编译/静态检查通过。",
					DependsOnIndex: 0,
				},
				{
					Title:          "回归测试与验收：" + shortTitle,
					Description:    "补充对应单元测试或回归验证用例，确认主流程与边界场景均通过。",
					Acceptance:     "自动化测试通过，原问题不再复现。",
					DependsOnIndex: 1,
				},
			},
		}
	}

	return domain.SubtaskSplitProposal{
		TaskID:    task.ID,
		Rationale: "原任务描述未分条列出，已按研发交付标准拆分为「方案梳理 → 核心实现 → 测试验收」三步串联链路。",
		Engine:    "本地规则拆分",
		Items: []domain.SubtaskSplitItem{
			{
				Title:          "梳理方案与接口边界：" + shortTitle,
				Description:    "确认涉及的模块、数据结构、接口契约与兼容性约束，明确改动清单。",
				Acceptance:     "明确目标文件范围与关键接口定义。",
				DependsOnIndex: -1,
			},
			{
				Title:          "完成核心功能实现：" + shortTitle,
				Description:    "按方案实现核心业务逻辑与必要的错误处理，保持改动范围收敛。",
				Acceptance:     "核心功能可运行，编译无错误。",
				DependsOnIndex: 0,
			},
			{
				Title:          "补充测试与联调验收：" + shortTitle,
				Description:    "补充单测与关键路径验证，整理变更摘要与验证结果。",
				Acceptance:     "测试全部通过，满足任务预期目标。",
				DependsOnIndex: 1,
			},
		},
	}
}

func intelSplitClauses(text string) []string {
	raw := strings.ReplaceAll(text, "\r\n", "\n")
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Split long single lines on Chinese/ASCII semicolons
		sub := strings.FieldsFunc(line, func(r rune) bool {
			return r == '；' || r == ';'
		})
		for _, s := range sub {
			s = strings.TrimSpace(s)
			if len([]rune(s)) >= 6 {
				out = append(out, s)
			}
		}
	}
	return out
}

func intelExtractClauseTitle(clause string, maxRunes int) string {
	c := strings.TrimSpace(clause)
	for _, sep := range []string{"：", ":", "，", ",", "。"} {
		if idx := strings.Index(c, sep); idx > 0 {
			prefix := strings.TrimSpace(c[:idx])
			if rLen := len([]rune(prefix)); rLen >= 4 && rLen <= maxRunes {
				return prefix
			}
		}
	}
	return intelTruncateRunes(c, maxRunes)
}

func intelDetectHighRiskCheckpoint(cp domain.Checkpoint) (bool, string) {
	// Scan ONLY the current checkpoint's own title, prompt, command, and options — never unrelated subtasks in cp.Context!
	combined := strings.ToLower(strings.TrimSpace(cp.Title + "\n" + cp.Prompt + "\n" + cp.Command + "\n" + strings.Join(cp.Options, "\n")))
	type intelRiskPattern struct {
		needle string
		label  string
	}
	highPatterns := []intelRiskPattern{
		{"rm -rf", "包含强制递归删除命令 rm -rf"},
		{"rm -fr", "包含强制递归删除命令 rm -fr"},
		{"remove-item -recurse -force", "包含强制递归删除命令"},
		{"del /f", "包含强制删除文件命令"},
		{"drop table", "包含删表 SQL（DROP TABLE）"},
		{"drop database", "包含删库 SQL（DROP DATABASE）"},
		{"truncate ", "包含清空数据表 SQL（TRUNCATE）"},
		{"truncate\t", "包含清空数据表 SQL（TRUNCATE）"},
		{"git push --force", "包含强制推送 git push --force"},
		{"git push -f", "包含强制推送 git push -f"},
		{"git reset --hard", "包含丢弃改动的 git reset --hard"},
		{"git clean -fd", "包含强制清理工作区 git clean -fd"},
		{"kubectl delete", "包含集群资源删除操作"},
		{"production", "涉及生产环境（production）"},
		{"生产环境", "涉及生产环境变更"},
		{"生产库", "涉及生产数据库操作"},
		{"线上发布", "涉及线上发布操作"},
		{"正式环境", "涉及正式环境操作"},
		{"生产", "涉及生产相关操作"},
	}
	for _, p := range highPatterns {
		if strings.Contains(combined, p.needle) {
			return true, p.label
		}
	}
	if cp.HighRisk || strings.EqualFold(strings.TrimSpace(cp.Kind), "high_risk") {
		return true, "节点已标记为高风险门禁"
	}
	return false, ""
}

func intelPickRecommendedOption(options []string, highRisk bool) string {
	for _, opt := range options {
		lower := strings.ToLower(strings.TrimSpace(opt))
		if strings.Contains(lower, "(recommended)") ||
			strings.Contains(opt, "（推荐）") ||
			strings.Contains(opt, "[推荐]") ||
			strings.Contains(opt, "推荐") ||
			strings.Contains(lower, "(default)") ||
			strings.Contains(opt, "（默认）") {
			return strings.TrimSpace(opt)
		}
	}
	if highRisk {
		// On high risk, prefer a cautious/cancel/review option if available
		for _, opt := range options {
			lower := strings.ToLower(strings.TrimSpace(opt))
			if intelContainsAny(lower, []string{"拒绝", "取消", "暂不", "手动", "检查", "cancel", "deny", "abort", "no", "skip"}) {
				return strings.TrimSpace(opt)
			}
		}
		return ""
	}
	for _, opt := range options {
		lower := strings.ToLower(strings.TrimSpace(opt))
		if intelContainsAny(lower, []string{"允许", "同意", "继续", "确认", "批准", "yes", "allow", "approve", "continue"}) {
			return strings.TrimSpace(opt)
		}
	}
	if len(options) > 0 {
		return strings.TrimSpace(options[0])
	}
	return ""
}

func intelDeterministicCheckpointAdvice(task domain.Task, cp domain.Checkpoint, highRisk bool, riskReason string) domain.CheckpointAdvice {
	// Evaluate risk ONLY against the current question/command/options so multi-task batch context never leaks across questions.
	combined := strings.ToLower(cp.Title + "\n" + cp.Prompt + "\n" + cp.Command + "\n" + strings.Join(cp.Options, "\n"))
	riskLevel := "low"
	if highRisk {
		riskLevel = "high"
	} else if cp.Kind == "permission" || cp.Kind == "failure" ||
		intelContainsAny(combined, []string{"git push", "git commit", "deploy", "部署", "迁移", "migration", "数据库", "apollo", "重启", "chmod", "install"}) {
		riskLevel = "medium"
	}

	rec := intelPickRecommendedOption(cp.Options, highRisk)
	subject := strings.TrimSpace(cp.Prompt)
	if subject != "" {
		subject = intelTruncateRunes(subject, 48)
	} else if strings.TrimSpace(cp.Title) != "" {
		subject = strings.TrimSpace(cp.Title)
	}
	if subject == "" && strings.TrimSpace(cp.Command) != "" {
		subject = "执行命令 " + intelTruncateRunes(strings.TrimSpace(cp.Command), 36)
	}
	if subject == "" {
		subject = "确认后续步骤"
	}

	var summary, consequence string
	switch riskLevel {
	case "high":
		summary = fmt.Sprintf("高风险确认：%s（%s），请务必人工核对命令与目标环境。", subject, riskReason)
		consequence = "一旦放行可能造成不可逆的数据丢失、代码覆盖或生产环境变更，禁止自动批准。"
	case "medium":
		summary = fmt.Sprintf("待确认操作：%s，会影响仓库状态、配置或外部依赖。", subject)
		consequence = "确认后智能体将继续执行对应修改或命令，建议快速核对参数与作用范围。"
	default:
		summary = fmt.Sprintf("常规确认：%s，属于低风险常规交互。", subject)
		consequence = "确认后任务会按既定计划继续推进，不会直接触发不可逆或高危变更。"
	}

	autoSafe := riskLevel == "low" && !highRisk && cp.Kind != "failure"
	return domain.CheckpointAdvice{
		TaskID:            task.ID,
		CheckpointID:      cp.ID,
		QuestionTitle:     strings.TrimSpace(cp.Title),
		QuestionPrompt:    strings.TrimSpace(cp.Prompt),
		Summary:           summary,
		RecommendedOption: rec,
		RiskLevel:         riskLevel,
		Consequence:       consequence,
		AutoApproveSafe:   autoSafe,
		Engine:            "本地安全分析",
		GeneratedAt:       time.Now().Format("15:04:05"),
	}
}

var intelTicketIDRe = regexp.MustCompile(`(?i)\b[A-Z]{2,12}-\d{1,8}\b`)

// intelExtractRelevantCheckpointContext slices only the portion of cp.Context relevant to the
// current question (e.g. matching a specific ticket ID like WTFP-1468 in a batch task), so
// earlier subtasks in a long multi-item analysis never hijack the AI advisor's focus.
func intelExtractRelevantCheckpointContext(prompt, contextText string, maxRunes int) string {
	ctxClean := strings.TrimSpace(contextText)
	if ctxClean == "" || maxRunes <= 0 {
		return ""
	}
	// 1. Prefer exact ticket ID match from current question prompt (e.g., WTFP-1468)
	tickets := intelTicketIDRe.FindAllString(prompt, 3)
	lowerCtx := strings.ToLower(ctxClean)
	for _, tk := range tickets {
		needle := strings.ToLower(tk)
		// Prefer a section header occurrence (e.g. "3. WTFP-1468" or "## WTFP-1468") over an early summary list mention
		bestIdx := -1
		searchFrom := 0
		for {
			rel := strings.Index(lowerCtx[searchFrom:], needle)
			if rel < 0 {
				break
			}
			pos := searchFrom + rel
			lineStart := strings.LastIndexByte(ctxClean[:pos], '\n') + 1
			linePrefix := strings.TrimSpace(ctxClean[lineStart:pos])
			if bestIdx < 0 {
				bestIdx = pos
			}
			if linePrefix == "" || strings.HasSuffix(linePrefix, ".") || strings.HasSuffix(linePrefix, "、") || strings.HasPrefix(linePrefix, "#") || strings.HasPrefix(linePrefix, "**") {
				bestIdx = pos
			}
			searchFrom = pos + len(needle)
		}
		if bestIdx >= 0 {
			start := strings.LastIndexByte(ctxClean[:bestIdx], '\n')
			if start < 0 {
				start = 0
			} else {
				start++
			}
			slice := strings.TrimSpace(ctxClean[start:])
			// Stop before the next section header for a DIFFERENT ticket (e.g. "3. WTFP-1499 ...")
			lines := strings.Split(slice, "\n")
			var kept []string
			for i, ln := range lines {
				if i > 0 {
					tr := strings.TrimSpace(ln)
					if otherTks := intelTicketIDRe.FindAllString(tr, 2); len(otherTks) > 0 {
						isOther := true
						for _, ot := range otherTks {
							if strings.EqualFold(ot, tk) {
								isOther = false
								break
							}
						}
						if isOther && (strings.HasPrefix(tr, "#") || strings.HasPrefix(tr, "**") || (len(tr) > 2 && tr[0] >= '1' && tr[0] <= '9' && (tr[1] == '.' || tr[1] == ')' || strings.HasPrefix(tr[1:], "、")))) {
							break
						}
					}
				}
				kept = append(kept, ln)
			}
			return intelTruncateRunes(strings.TrimSpace(strings.Join(kept, "\n")), maxRunes)
		}
	}
	// 2. Fallback: look for distinctive CJK phrase inside parentheses or after colon in prompt
	if pClean := strings.TrimSpace(prompt); pClean != "" {
		var keywords []string
		for _, part := range strings.FieldsFunc(pClean, func(r rune) bool {
			return r == '(' || r == ')' || r == '（' || r == '）' || r == ':' || r == '：' || r == '?' || r == '？' || r == '\n'
		}) {
			part = strings.TrimSpace(part)
			if len([]rune(part)) >= 4 && !strings.HasPrefix(strings.ToLower(part), "question ") {
				keywords = append(keywords, part)
			}
		}
		for _, kw := range keywords {
			if idx := strings.Index(lowerCtx, strings.ToLower(kw)); idx >= 0 {
				start := strings.LastIndexByte(ctxClean[:idx], '\n')
				if start < 0 {
					start = 0
				} else {
					start++
				}
				return intelTruncateRunes(strings.TrimSpace(ctxClean[start:]), maxRunes)
			}
		}
	}
	// 3. No specific topic match: pass only a compact tail so recent reasoning helps without overwhelming the question
	runes := []rune(ctxClean)
	if len(runes) > maxRunes/2 {
		return "…" + strings.TrimSpace(string(runes[len(runes)-maxRunes/2:]))
	}
	return ctxClean
}

func intelBuildCheckpointPrompt(task domain.Task, cp domain.Checkpoint) string {
	var b strings.Builder
	b.WriteString("请评估以下 AI 智能体暂停等待人工确认的【当前单个问题】，给出简洁的两行级中文建议。\n")
	b.WriteString("重要规则：\n")
	b.WriteString("1. 如果所属任务是批处理（包含多个子任务）或多轮提问（如 Question 2/3），你必须【只针对下方「当前待拍板问题」和「当前可选项」】进行分析！严禁分析任务标题或其他子任务的内容。\n")
	b.WriteString("2. summary 必须直接概括当前这一题的核心纠结点；recommendedOption 必须严格从「当前可选项」中挑选（若无可选项则留空）。\n")
	b.WriteString("只输出合法 JSON：\n")
	b.WriteString(`{"summary":"一句话说明当前这一题在问什么","recommendedOption":"推荐选项原文或留空","riskLevel":"low|medium|high","consequence":"选择后的影响","autoApproveSafe":false}` + "\n\n")
	b.WriteString("=== 当前待拍板问题（分析的唯一主体） ===\n")
	b.WriteString("节点类型：" + cp.Kind + "\n")
	if cp.Title != "" {
		b.WriteString("节点标题：" + cp.Title + "\n")
	}
	if cp.Prompt != "" {
		b.WriteString("当前询问内容：" + intelTruncateRunes(cp.Prompt, 800) + "\n")
	}
	if cp.Command != "" {
		b.WriteString("待执行命令：" + cp.Command + "\n")
	}
	if len(cp.Options) > 0 {
		b.WriteString("当前可选项：\n")
		for i, opt := range cp.Options {
			b.WriteString(fmt.Sprintf("  %d. %s\n", i+1, opt))
		}
	}
	if cp.HighRisk {
		b.WriteString("系统标记：高风险（highRisk=true）\n")
	}
	if relCtx := intelExtractRelevantCheckpointContext(cp.Prompt, cp.Context, 1200); relCtx != "" {
		b.WriteString("\n=== 与当前问题相关的上下文摘录（仅供参考，禁止跑题到其他问题） ===\n")
		b.WriteString(relCtx + "\n")
	}
	b.WriteString("\n所属任务标题（可能包含其他批处理子任务，请勿据此跑题）：" + task.Title + "\n")
	return b.String()
}

func intelParseCheckpointAdviceJSON(taskID, cpID, raw string) (domain.CheckpointAdvice, bool) {
	jsonText := intelExtractJSONObject(raw)
	if jsonText == "" {
		return domain.CheckpointAdvice{}, false
	}
	var payload struct {
		Summary           string `json:"summary"`
		RecommendedOption string `json:"recommendedOption"`
		RiskLevel         string `json:"riskLevel"`
		Consequence       string `json:"consequence"`
		AutoApproveSafe   bool   `json:"autoApproveSafe"`
	}
	if err := json.Unmarshal([]byte(jsonText), &payload); err != nil {
		return domain.CheckpointAdvice{}, false
	}
	summary := strings.TrimSpace(payload.Summary)
	if summary == "" {
		return domain.CheckpointAdvice{}, false
	}
	rl := strings.ToLower(strings.TrimSpace(payload.RiskLevel))
	if rl != "low" && rl != "medium" && rl != "high" {
		rl = "medium"
	}
	autoSafe := payload.AutoApproveSafe
	if rl == "high" {
		autoSafe = false
	}
	consequence := strings.TrimSpace(payload.Consequence)
	if consequence == "" {
		consequence = "请根据任务上下文确认影响后再选择。"
	}
	return domain.CheckpointAdvice{
		TaskID:            taskID,
		CheckpointID:      cpID,
		Summary:           summary,
		RecommendedOption: strings.TrimSpace(payload.RecommendedOption),
		RiskLevel:         rl,
		Consequence:       consequence,
		AutoApproveSafe:   autoSafe,
	}, true
}

type intelCrossReviewGitBundle struct {
	ScopedFiles         []domain.FileChange
	ExcludedPreExisting []string
	CommitLog           string
	DiffStat            string
	DiffText            string
	TruncatedFiles      []string
	OmittedFiles        []string
}

type intelCrossReviewContext struct {
	Task                 domain.Task
	WorkspacePath        string
	ScopedFiles          []domain.FileChange
	ExcludedPreExisting  []string
	CommitLog            string
	DiffStat             string
	DiffText             string
	TruncatedFiles       []string
	OmittedFiles         []string
	ScreenTail           string
	StepHighlights       []string
	ReadOnlyToolsEnabled bool
}

func intelMergeFileChanges(existing, discovered []domain.FileChange) []domain.FileChange {
	if len(discovered) == 0 {
		return existing
	}
	seen := make(map[string]int, len(existing)+len(discovered))
	out := make([]domain.FileChange, 0, len(existing)+len(discovered))
	add := func(fc domain.FileChange) {
		p := gitOpsNormalizeRel(fc.Path)
		if p == "" {
			return
		}
		key := strings.ToLower(p)
		fc.Path = p
		if idx, ok := seen[key]; ok {
			if (out[idx].Add == "" || out[idx].Add == "0") && fc.Add != "" {
				out[idx].Add = fc.Add
			}
			if (out[idx].Del == "" || out[idx].Del == "0") && fc.Del != "" {
				out[idx].Del = fc.Del
			}
			return
		}
		seen[key] = len(out)
		out = append(out, fc)
	}
	// Put freshly discovered files first so accurate stats win, then preserve any prior recorded files.
	for _, f := range discovered {
		add(f)
	}
	for _, f := range existing {
		add(f)
	}
	return out
}

func intelExtractCrossReviewStepHighlights(steps []domain.StepEvent, limit int) []string {
	if len(steps) == 0 || limit <= 0 {
		return nil
	}
	isInteresting := func(st domain.StepEvent) bool {
		kind := strings.ToUpper(strings.TrimSpace(st.Kind))
		title := strings.ToLower(strings.TrimSpace(st.Title + " " + st.Raw))
		if kind == "CMD" || kind == "SYSTEM" || kind == "USER" {
			return true
		}
		return intelContainsAny(title, []string{
			"test", "build", "mvn", "gradle", "npm", "pytest", "go test", "curl",
			"verify", "deploy", "commit", "merge", "mr", "error", "fail", "pass", "ok",
			"验证", "测试", "构建", "部署", "提交", "报错", "失败", "通过", "接口", "数据库", "mysql",
		})
	}
	selected := make([]domain.StepEvent, 0, limit)
	for i := len(steps) - 1; i >= 0 && len(selected) < limit; i-- {
		if isInteresting(steps[i]) {
			selected = append(selected, steps[i])
		}
	}
	if len(selected) == 0 {
		start := len(steps) - limit
		if start < 0 {
			start = 0
		}
		selected = append(selected, steps[start:]...)
	} else {
		// Restore chronological order
		for i, j := 0, len(selected)-1; i < j; i, j = i+1, j-1 {
			selected[i], selected[j] = selected[j], selected[i]
		}
	}
	out := make([]string, 0, len(selected))
	for _, st := range selected {
		text := strings.TrimSpace(st.Title)
		if text == "" {
			text = strings.TrimSpace(st.Raw)
		}
		if text == "" {
			continue
		}
		text = intelTruncateRunes(strings.ReplaceAll(text, "\r\n", " "), 220)
		prefix := strings.TrimSpace(st.Kind)
		if st.Timestamp != "" {
			prefix = st.Timestamp + " " + prefix
		}
		out = append(out, fmt.Sprintf("[%s] %s", strings.TrimSpace(prefix), text))
	}
	return out
}

func intelIsLockOrGeneratedFile(path string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(path)))
	switch base {
	case "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "go.sum", "cargo.lock", "poetry.lock", "composer.lock", "gemfile.lock":
		return true
	}
	low := strings.ToLower(strings.TrimSpace(path))
	return strings.HasSuffix(low, ".min.js") || strings.HasSuffix(low, ".min.css") || strings.HasSuffix(low, ".map")
}

func intelCrossReviewFilePriority(path string) int {
	if intelIsLockOrGeneratedFile(path) {
		return 5
	}
	if intelIsCodeFile(path) && !intelIsTestFile(path) {
		return 1
	}
	if intelIsTestFile(path) {
		return 2
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".sql", ".yaml", ".yml", ".json", ".xml", ".properties", ".toml", ".conf", ".sh", ".ps1", ".dockerfile":
		return 3
	case ".md", ".txt", ".rst":
		return 4
	default:
		return 3
	}
}

func intelIsUntouchedPreExistingDirty(task domain.Task, repoDir, repoName, repoRel string) bool {
	if task.Baseline == nil || len(task.Baseline.PreExistingDirty) == 0 {
		return false
	}
	relKey := gitOpsNormalizeRel(repoRel)
	if relKey == "" {
		return false
	}
	dispKey := relKey
	if repoName != "" {
		dispKey = repoName + "/" + relKey
	}
	baseHash, ok := task.Baseline.PreExistingDirty[dispKey]
	if !ok && repoName != "" {
		baseHash, ok = task.Baseline.PreExistingDirty[relKey]
	}
	if !ok {
		return false
	}
	full := filepath.Join(repoDir, filepath.FromSlash(relKey))
	curHash := gitOpsHashFile(full)
	return curHash == baseHash
}

func intelPrefixUnifiedDiffHeaders(repoName, raw string) string {
	if repoName == "" || strings.TrimSpace(raw) == "" {
		return raw
	}
	lines := strings.Split(raw, "\n")
	for i, ln := range lines {
		if strings.HasPrefix(ln, "+++ b/") {
			tail := strings.TrimPrefix(ln, "+++ b/")
			if !strings.HasPrefix(tail, repoName+"/") {
				lines[i] = "+++ b/" + repoName + "/" + tail
			}
		} else if strings.HasPrefix(ln, "--- a/") {
			tail := strings.TrimPrefix(ln, "--- a/")
			if !strings.HasPrefix(tail, repoName+"/") {
				lines[i] = "--- a/" + repoName + "/" + tail
			}
		}
	}
	return strings.Join(lines, "\n")
}

func intelCollectCrossReviewGitBundle(ctx context.Context, task domain.Task, maxBytes int) intelCrossReviewGitBundle {
	if maxBytes <= 0 {
		maxBytes = intelMaxCrossDiffSize
	}
	repos := gitOpsDiscoverTaskRepos(ctx, &task)
	if len(repos) == 0 {
		return intelCrossReviewGitBundle{ScopedFiles: append([]domain.FileChange(nil), task.Files...)}
	}

	type repoInfo struct {
		repo           gitOpsTaskRepo
		hasHEAD        bool
		curBranch      string
		commits        []string
		commitFiles    map[string]domain.FileChange // lower repoRel -> FileChange
		wtFiles        map[string]bool              // lower repoRel -> tracked/untracked dirty
		untrackedFiles map[string]bool              // lower repoRel -> untracked
		baselineAnc    bool                         // task.Baseline.Commit is valid ancestor of HEAD in this repo
	}

	infos := make([]repoInfo, 0, len(repos))
	repoByName := make(map[string]*repoInfo, len(repos))
	var commitLogLines []string
	var excludedPre []string
	seenExcluded := map[string]bool{}

	for _, r := range repos {
		ri := repoInfo{
			repo:           r,
			commitFiles:    make(map[string]domain.FileChange),
			wtFiles:        make(map[string]bool),
			untrackedFiles: make(map[string]bool),
		}
		if _, err := intelRunGit(ctx, r.Dir, 4*time.Second, "rev-parse", "--verify", "HEAD"); err == nil {
			ri.hasHEAD = true
		}
		if br, err := intelRunGit(ctx, r.Dir, 4*time.Second, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
			ri.curBranch = strings.TrimSpace(br)
		}

		// 1. Task commits matched by SHA/serial/branch
		ri.commits = gitOpsFindTaskCommits(ctx, r.Dir, &task)

		// Check if task.Baseline.Commit applies to this repo and is an ancestor of HEAD
		if ri.hasHEAD && task.Baseline != nil && strings.TrimSpace(task.Baseline.Commit) != "" {
			sameRepo := len(repos) == 1 || intelNormalizePath(task.Baseline.RepoPath) == intelNormalizePath(r.Dir)
			if sameRepo {
				baseSHA := strings.TrimSpace(task.Baseline.Commit)
				if _, err := intelRunGit(ctx, r.Dir, 4*time.Second, "merge-base", "--is-ancestor", baseSHA, "HEAD"); err == nil {
					ri.baselineAnc = true
					// If no explicit commits were matched yet and HEAD advanced moderately on a non-generic branch
					// (or single repo with <=12 commits since baseline), include Baseline.Commit..HEAD commits.
					if len(ri.commits) == 0 {
						if cntRaw, cErr := intelRunGit(ctx, r.Dir, 4*time.Second, "rev-list", "--count", baseSHA+"..HEAD"); cErr == nil {
							if cnt, pErr := strconv.Atoi(strings.TrimSpace(cntRaw)); pErr == nil && cnt > 0 && cnt <= 15 {
								if !gitOpsIsGenericBranchName(strings.ToLower(ri.curBranch)) || cnt <= 5 {
									if logSHAs, lErr := intelRunGit(ctx, r.Dir, 5*time.Second, "rev-list", "--max-count=15", baseSHA+"..HEAD"); lErr == nil {
										for _, sha := range strings.Split(strings.TrimSpace(logSHAs), "\n") {
											sha = strings.TrimSpace(sha)
											if sha != "" {
												ri.commits = append(ri.commits, sha)
											}
										}
									}
								}
							}
						}
					}
				}
			}
		}

		if len(ri.commits) > 0 {
			for _, fc := range gitOpsCollectCommitFiles(ctx, r.Dir, ri.commits) {
				if rel := gitOpsNormalizeRel(fc.Path); rel != "" {
					ri.commitFiles[strings.ToLower(rel)] = fc
				}
			}
			for _, sha := range ri.commits {
				if len(commitLogLines) >= 20 {
					break
				}
				if line, err := intelRunGit(ctx, r.Dir, 4*time.Second, "show", "-s", "--format=%h %ad %s", "--date=short", sha); err == nil {
					txt := strings.TrimSpace(line)
					if txt != "" {
						if r.Name != "" {
							commitLogLines = append(commitLogLines, "["+r.Name+"] "+txt)
						} else {
							commitLogLines = append(commitLogLines, txt)
						}
					}
				}
			}
		}

		// 2. Working tree status (excluding untouched pre-existing dirty files recorded in Baseline)
		if porOut, pErr := intelRunGit(ctx, r.Dir, 5*time.Second, "-c", "core.quotepath=false", "status", "--porcelain=v1", "-uall"); pErr == nil {
			for _, e := range gitOpsParseStatusPorcelain(porOut) {
				rel := gitOpsNormalizeRel(e.RelPath)
				if rel == "" {
					continue
				}
				low := strings.ToLower(rel)
				if _, inCommit := ri.commitFiles[low]; !inCommit && intelIsUntouchedPreExistingDirty(task, r.Dir, r.Name, rel) {
					disp := rel
					if r.Name != "" {
						disp = r.Name + "/" + rel
					}
					if !seenExcluded[strings.ToLower(disp)] {
						seenExcluded[strings.ToLower(disp)] = true
						excludedPre = append(excludedPre, disp)
					}
					continue
				}
				ri.wtFiles[low] = true
				if e.Untracked {
					ri.untrackedFiles[low] = true
				}
			}
		}

		infos = append(infos, ri)
	}
	for i := range infos {
		repoByName[strings.ToLower(infos[i].repo.Name)] = &infos[i]
	}

	// Build scoped file list:
	// - Prefer task.Files (already scoped across multi-repo/commits by CollectTaskGitChanges),
	//   filtering out any untouched Baseline.PreExistingDirty files not in task commits.
	// - Supplement with any committed task files discovered above.
	// - If still empty, include non-excluded working-tree files from single/matching repos.
	type fileTarget struct {
		fc       domain.FileChange
		ri       *repoInfo
		repoRel  string
		dispPath string
	}
	targets := make([]fileTarget, 0, len(task.Files)+16)
	seenTarget := map[string]bool{}

	resolveRepoForPath := func(dispPath string) (*repoInfo, string) {
		norm := gitOpsNormalizeRel(dispPath)
		if norm == "" {
			return nil, ""
		}
		if len(infos) == 1 && infos[0].repo.Name == "" {
			return &infos[0], norm
		}
		if idx := strings.IndexByte(norm, '/'); idx > 0 {
			prefix := strings.ToLower(norm[:idx])
			if ri, ok := repoByName[prefix]; ok {
				return ri, norm[idx+1:]
			}
		}
		if ri, ok := repoByName[""]; ok {
			return ri, norm
		}
		return &infos[0], norm
	}

	addTarget := func(fc domain.FileChange, ri *repoInfo, repoRel string) {
		repoRel = gitOpsNormalizeRel(repoRel)
		if ri == nil || repoRel == "" {
			return
		}
		disp := repoRel
		if ri.repo.Name != "" {
			disp = ri.repo.Name + "/" + repoRel
		}
		lowDisp := strings.ToLower(disp)
		if seenTarget[lowDisp] {
			return
		}
		lowRel := strings.ToLower(repoRel)
		_, inCommit := ri.commitFiles[lowRel]
		if !inCommit && intelIsUntouchedPreExistingDirty(task, ri.repo.Dir, ri.repo.Name, repoRel) {
			if !seenExcluded[lowDisp] {
				seenExcluded[lowDisp] = true
				excludedPre = append(excludedPre, disp)
			}
			return
		}
		seenTarget[lowDisp] = true
		fc.Path = disp
		targets = append(targets, fileTarget{
			fc:       fc,
			ri:       ri,
			repoRel:  repoRel,
			dispPath: disp,
		})
	}

	for _, fc := range task.Files {
		ri, repoRel := resolveRepoForPath(fc.Path)
		if ri != nil && repoRel != "" {
			addTarget(fc, ri, repoRel)
		}
	}
	for i := range infos {
		ri := &infos[i]
		for _, fc := range ri.commitFiles {
			addTarget(fc, ri, fc.Path)
		}
	}
	if len(targets) == 0 {
		for i := range infos {
			ri := &infos[i]
			for lowRel := range ri.wtFiles {
				addTarget(domain.FileChange{Path: lowRel}, ri, lowRel)
			}
		}
	}

	// Sort targets so business code files get diff budget first, tests second, config third, docs/lockfiles last.
	sort.SliceStable(targets, func(i, j int) bool {
		pi := intelCrossReviewFilePriority(targets[i].dispPath)
		pj := intelCrossReviewFilePriority(targets[j].dispPath)
		if pi != pj {
			return pi < pj
		}
		return strings.ToLower(targets[i].dispPath) < strings.ToLower(targets[j].dispPath)
	})

	extractFileDiff := func(ft fileTarget) string {
		ri := ft.ri
		repoRel := ft.repoRel
		lowRel := strings.ToLower(repoRel)
		fullPath := filepath.Join(ri.repo.Dir, filepath.FromSlash(repoRel))
		if gitOpsIsBinaryFile(fullPath) {
			return ""
		}

		// If Baseline.Commit is a valid ancestor and this file has both commits and/or WT changes since baseline,
		// git diff <Baseline.Commit> -- <repoRel> yields a single unified diff covering commits + WT cleanly.
		if ri.baselineAnc && len(ri.commits) > 0 && ri.wtFiles[lowRel] && !ri.untrackedFiles[lowRel] {
			if out, err := intelRunGit(ctx, ri.repo.Dir, 8*time.Second, "-c", "core.quotepath=false", "diff", strings.TrimSpace(task.Baseline.Commit), "--", repoRel); err == nil && strings.TrimSpace(out) != "" {
				return intelPrefixUnifiedDiffHeaders(ri.repo.Name, strings.TrimRight(out, "\r\n"))
			}
		}

		var parts []string
		// 1. Committed task diff for this file
		if len(ri.commits) > 0 {
			if _, hasCommit := ri.commitFiles[lowRel]; hasCommit {
				if out := gitOpsCollectCommitFileDiff(ctx, ri.repo.Dir, repoRel, ri.commits); strings.TrimSpace(out) != "" {
					parts = append(parts, intelPrefixUnifiedDiffHeaders(ri.repo.Name, strings.TrimRight(out, "\r\n")))
				}
			}
		}

		// 2. Working tree diff for this file (staged + unstaged or untracked new file)
		wtDiff := ""
		if ri.wtFiles[lowRel] || len(parts) == 0 {
			if ri.untrackedFiles[lowRel] {
				if syn, _, isBin, sErr := gitOpsSyntheticNewFileDiff(fullPath, repoRel, intelMaxCrossPerFileDiff); sErr == nil && !isBin && strings.TrimSpace(syn) != "" {
					wtDiff = syn
				}
			} else if ri.hasHEAD {
				if out, err := intelRunGit(ctx, ri.repo.Dir, 8*time.Second, "-c", "core.quotepath=false", "diff", "HEAD", "--", repoRel); err == nil && strings.TrimSpace(out) != "" {
					wtDiff = out
				}
			} else {
				if out, err := intelRunGit(ctx, ri.repo.Dir, 8*time.Second, "-c", "core.quotepath=false", "diff", "--", repoRel); err == nil && strings.TrimSpace(out) != "" {
					wtDiff = out
				}
				if wtDiff == "" {
					if out, err := intelRunGit(ctx, ri.repo.Dir, 8*time.Second, "-c", "core.quotepath=false", "diff", "--cached", "--", repoRel); err == nil && strings.TrimSpace(out) != "" {
						wtDiff = out
					}
				}
			}
			// Fallback for untracked file not caught in porcelain (e.g. from task.Files directly)
			if wtDiff == "" && len(parts) == 0 {
				if _, lsErr := intelRunGit(ctx, ri.repo.Dir, 4*time.Second, "ls-files", "--error-unmatch", "--", repoRel); lsErr != nil {
					if info, stErr := os.Stat(fullPath); stErr == nil && !info.IsDir() {
						if syn, _, isBin, sErr := gitOpsSyntheticNewFileDiff(fullPath, repoRel, intelMaxCrossPerFileDiff); sErr == nil && !isBin && strings.TrimSpace(syn) != "" {
							wtDiff = syn
						}
					}
				}
			}
			// Final fallback if already committed in HEAD without explicit SHA match
			if wtDiff == "" && len(parts) == 0 && ri.hasHEAD {
				if out, err := intelRunGit(ctx, ri.repo.Dir, 6*time.Second, "-c", "core.quotepath=false", "show", "--format=", "HEAD", "--", repoRel); err == nil && strings.TrimSpace(out) != "" {
					wtDiff = out
				}
			}
		}
		if strings.TrimSpace(wtDiff) != "" {
			parts = append(parts, intelPrefixUnifiedDiffHeaders(ri.repo.Name, strings.TrimRight(wtDiff, "\r\n")))
		}
		return strings.Join(parts, "\n")
	}

	scopedFiles := make([]domain.FileChange, 0, len(targets))
	statLines := make([]string, 0, len(targets))
	diffChunks := make([]string, 0, len(targets))
	var truncatedFiles, omittedFiles []string

	// Count how many non-lockfile targets need diff budget
	budgetedTotal := 0
	for _, ft := range targets {
		if !intelIsLockOrGeneratedFile(ft.dispPath) {
			budgetedTotal++
		}
	}
	remainingBytes := maxBytes
	remainingBudgeted := budgetedTotal

	for _, ft := range targets {
		if intelIsLockOrGeneratedFile(ft.dispPath) {
			scopedFiles = append(scopedFiles, ft.fc)
			statLines = append(statLines, fmt.Sprintf(" %s | (lock/generated file, raw diff omitted)", ft.dispPath))
			continue
		}
		rawDiff := extractFileDiff(ft)
		addCnt, delCnt := gitOpsCountDiffLines(rawDiff)
		fc := ft.fc
		if (fc.Add == "" || fc.Add == "0") && addCnt > 0 {
			fc.Add = "+" + strconv.Itoa(addCnt)
		}
		if (fc.Del == "" || fc.Del == "0") && delCnt > 0 {
			fc.Del = "-" + strconv.Itoa(delCnt)
		}
		scopedFiles = append(scopedFiles, fc)

		statTag := ""
		if fc.Add != "" || fc.Del != "" {
			statTag = fmt.Sprintf(" (%s / %s)", fc.Add, fc.Del)
		}
		statLines = append(statLines, fmt.Sprintf(" %s%s", ft.dispPath, statTag))

		if strings.TrimSpace(rawDiff) == "" {
			remainingBudgeted--
			continue
		}
		if remainingBytes < 512 {
			omittedFiles = append(omittedFiles, ft.dispPath)
			remainingBudgeted--
			continue
		}
		perFileCap := intelMaxCrossPerFileDiff
		if remainingBudgeted > 0 {
			fairShare := remainingBytes / remainingBudgeted
			if fairShare > perFileCap {
				perFileCap = fairShare
			}
			if perFileCap > remainingBytes {
				perFileCap = remainingBytes
			}
			if fairShare < 3*1024 && remainingBytes >= 3*1024 {
				perFileCap = 3 * 1024
			}
		}
		if perFileCap > remainingBytes {
			perFileCap = remainingBytes
		}

		chunk := rawDiff
		if len(chunk) > perFileCap {
			b := []byte(chunk[:perFileCap])
			for len(b) > 0 && !utf8.Valid(b) {
				b = b[:len(b)-1]
			}
			chunk = string(b) + fmt.Sprintf("\n... [文件 %s 的 diff 已按配额截断，原始约 %dKB，展示前 %dKB]", ft.dispPath, (len(rawDiff)+1023)/1024, (len(b)+1023)/1024)
			truncatedFiles = append(truncatedFiles, ft.dispPath)
		}
		diffChunks = append(diffChunks, chunk)
		remainingBytes -= len(chunk) + 1
		remainingBudgeted--
	}

	return intelCrossReviewGitBundle{
		ScopedFiles:         scopedFiles,
		ExcludedPreExisting: excludedPre,
		CommitLog:           strings.Join(commitLogLines, "\n"),
		DiffStat:            strings.Join(statLines, "\n"),
		DiffText:            strings.Join(diffChunks, "\n"),
		TruncatedFiles:      truncatedFiles,
		OmittedFiles:        omittedFiles,
	}
}

func intelCollectGitDiff(ctx context.Context, task domain.Task, maxBytes int) (string, string) {
	bundle := intelCollectCrossReviewGitBundle(ctx, task, maxBytes)
	return bundle.DiffStat, bundle.DiffText
}

func intelRunGit(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	cCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, _, err := runGitHidden(cCtx, dir, "", args...)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func intelDirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func intelBuildCrossReviewPrompt(task domain.Task, diffStat, diffText string) string {
	return intelBuildCrossReviewPromptFull(intelCrossReviewContext{
		Task:        task,
		ScopedFiles: task.Files,
		DiffStat:    diffStat,
		DiffText:    diffText,
	})
}

func intelBuildCrossReviewPromptFull(rc intelCrossReviewContext) string {
	task := rc.Task
	var b strings.Builder
	b.WriteString("请作为独立代码与交付审查者，基于下方完整任务上下文、改动文件、提交记录、Diff 及全部验证证据进行严谨、客观的复审。\n")
	b.WriteString("审查原则：\n")
	b.WriteString("1. 严格以本任务的需求、补充说明、评论和实际归属改动为准，不要把无关文件或猜测当成缺陷。\n")
	b.WriteString("2. 验证证据可能分布在「验证记录」「交付摘要」「DevOps 流水线状态」「关键执行步骤」以及「终端执行与验收日志」中；请综合全部证据核查，不要仅因「验证记录」单字段为空就误报未验证。\n")
	if rc.ReadOnlyToolsEnabled {
		b.WriteString("3. 若某文件因配额截断、或需要核对未改动的调用方/DTO/接口/测试代码，且当前环境提供只读文件查看工具，请先直接读取工作区源码核实后再下结论，不要在未核实前猜测漏改。\n")
	} else {
		b.WriteString("3. 若某文件确实因体积被截断而无法确认细节，请明确标注为 low 级别提示，不要误判为高/中危确认缺陷。\n")
	}
	b.WriteString("4. 只输出合法 JSON 数组（若无真实问题输出 []），每项结构：\n")
	b.WriteString(`[{"id":"rv_1","severity":"high|medium|low","file":"相对路径或空","line":0,"title":"问题标题","detail":"具体问题描述","suggestion":"修复建议"}]` + "\n\n")

	b.WriteString("=== 一、任务信息与完整需求 ===\n")
	b.WriteString("任务标题：" + strings.TrimSpace(task.Title) + "\n")
	var metaParts []string
	if task.SourceLabel != "" {
		metaParts = append(metaParts, "来源="+task.SourceLabel)
	}
	if task.SourceProject != "" {
		metaParts = append(metaParts, "项目="+task.SourceProject)
	}
	if task.SourceStatus != "" {
		metaParts = append(metaParts, "来源状态="+task.SourceStatus)
	}
	if task.BranchName != "" {
		metaParts = append(metaParts, "分支="+task.BranchName)
	}
	if task.RepoLabel != "" {
		metaParts = append(metaParts, "仓库="+task.RepoLabel)
	}
	if len(metaParts) > 0 {
		b.WriteString("任务元信息：" + strings.Join(metaParts, " | ") + "\n")
	}
	if rc.WorkspacePath != "" {
		b.WriteString("本地工作区：" + rc.WorkspacePath + "\n")
	}
	if desc := strings.TrimSpace(task.Description); desc != "" {
		b.WriteString("\n任务需求详情：\n" + intelTruncateRunes(desc, 4500) + "\n")
	}
	if notes := strings.TrimSpace(task.ExtraNotes); notes != "" {
		b.WriteString("\n用户补充要求：\n" + intelTruncateRunes(notes, 2000) + "\n")
	}
	if len(task.Fields) > 0 {
		var fLines []string
		for _, f := range task.Fields {
			k := strings.TrimSpace(f.Key)
			v := strings.TrimSpace(f.Value)
			if k != "" && v != "" {
				fLines = append(fLines, fmt.Sprintf("- %s：%s", k, intelTruncateRunes(v, 300)))
			}
			if len(fLines) >= 20 {
				break
			}
		}
		if len(fLines) > 0 {
			b.WriteString("\n任务结构化字段：\n" + strings.Join(fLines, "\n") + "\n")
		}
	}
	if len(task.Comments) > 0 {
		start := len(task.Comments) - 12
		if start < 0 {
			start = 0
		}
		var cLines []string
		for _, c := range task.Comments[start:] {
			txt := strings.TrimSpace(c.Content)
			if txt == "" {
				continue
			}
			who := strings.TrimSpace(c.Author)
			if who == "" {
				who = "成员"
			}
			ts := strings.TrimSpace(c.CreatedAt)
			if ts != "" {
				cLines = append(cLines, fmt.Sprintf("- [%s %s] %s", who, ts, intelTruncateRunes(txt, 500)))
			} else {
				cLines = append(cLines, fmt.Sprintf("- [%s] %s", who, intelTruncateRunes(txt, 500)))
			}
		}
		if len(cLines) > 0 {
			b.WriteString("\n任务评论与需求澄清记录（最近）：\n" + strings.Join(cLines, "\n") + "\n")
		}
	}
	if len(task.Subtasks) > 0 {
		var sLines []string
		for _, st := range task.Subtasks {
			if strings.TrimSpace(st.Title) == "" {
				continue
			}
			mark := "未完成"
			if st.Done {
				mark = "已完成"
			}
			sLines = append(sLines, fmt.Sprintf("- [%s] %s", mark, strings.TrimSpace(st.Title)))
		}
		if len(sLines) > 0 {
			b.WriteString("\n关联子任务：\n" + strings.Join(sLines, "\n") + "\n")
		}
	}
	if len(task.ReworkHistory) > 0 {
		start := len(task.ReworkHistory) - 5
		if start < 0 {
			start = 0
		}
		var rwLines []string
		for _, rw := range task.ReworkHistory[start:] {
			if strings.TrimSpace(rw.Reason) != "" {
				rwLines = append(rwLines, "- "+intelTruncateRunes(rw.Reason, 400))
			}
		}
		if len(rwLines) > 0 {
			b.WriteString("\n历史返工记录：\n" + strings.Join(rwLines, "\n") + "\n")
		}
	}

	b.WriteString("\n=== 二、交付摘要与全部验证证据 ===\n")
	if sum := strings.TrimSpace(task.Summary); sum != "" {
		b.WriteString("交付摘要：\n" + intelTruncateRunes(sum, 3000) + "\n")
	} else {
		b.WriteString("交付摘要：（空）\n")
	}
	if cav := strings.TrimSpace(task.Caveats); cav != "" {
		b.WriteString("已知限制/注意事项：" + intelTruncateRunes(cav, 1200) + "\n")
	}
	if prog := strings.TrimSpace(task.LatestProgress); prog != "" {
		b.WriteString("最新进展：" + intelTruncateRunes(prog, 800) + "\n")
	}
	if ver := strings.TrimSpace(task.VerifyResult); ver != "" {
		b.WriteString("结构化验证记录：\n" + intelTruncateRunes(ver, 2500) + "\n")
	} else {
		b.WriteString("结构化验证记录：（未单独填写，请结合下方交付摘要、执行步骤、终端日志与流水线状态综合核验）\n")
	}
	if task.DevOps != nil {
		var dParts []string
		if task.DevOps.RepoName != "" {
			dParts = append(dParts, "仓库="+task.DevOps.RepoName)
		}
		if task.DevOps.Branch != "" {
			dParts = append(dParts, "分支="+task.DevOps.Branch)
		}
		if task.DevOps.MRStatus != "" {
			dParts = append(dParts, fmt.Sprintf("MR=%s(%s)", task.DevOps.MRStatus, task.DevOps.MRTitle))
		}
		if task.DevOps.PipelineStatus != "" {
			dParts = append(dParts, fmt.Sprintf("流水线=%s(%s)", task.DevOps.PipelineStatus, task.DevOps.PipelineName))
		}
		if task.DevOps.DeployEnv != "" {
			dParts = append(dParts, "部署环境="+task.DevOps.DeployEnv)
		}
		if len(dParts) > 0 {
			b.WriteString("DevOps MR/流水线状态：" + strings.Join(dParts, " | ") + "\n")
		}
		if failTail := strings.TrimSpace(task.DevOps.FailureLogTail); failTail != "" {
			b.WriteString("流水线报错日志尾部：\n" + intelTruncateRunes(failTail, 1500) + "\n")
		}
	}
	if len(rc.StepHighlights) > 0 {
		b.WriteString("\n关键执行步骤摘录：\n" + strings.Join(rc.StepHighlights, "\n") + "\n")
	}
	if strings.TrimSpace(rc.ScreenTail) != "" {
		b.WriteString("\n终端执行与验收输出（尾部摘录）：\n" + rc.ScreenTail + "\n")
	}

	b.WriteString("\n=== 三、本任务归属改动与 Diff ===\n")
	if strings.TrimSpace(rc.CommitLog) != "" {
		b.WriteString("本任务关联 Git 提交：\n" + rc.CommitLog + "\n")
	}
	files := rc.ScopedFiles
	if len(files) == 0 {
		files = task.Files
	}
	if len(files) > 0 {
		names := make([]string, 0, len(files))
		for _, fc := range files {
			lbl := fc.Path
			if fc.Add != "" || fc.Del != "" {
				lbl += fmt.Sprintf(" (%s/%s)", fc.Add, fc.Del)
			}
			names = append(names, lbl)
		}
		b.WriteString(fmt.Sprintf("本任务改动文件（共 %d 个）：\n- %s\n", len(names), strings.Join(names, "\n- ")))
	}
	if len(rc.ExcludedPreExisting) > 0 {
		b.WriteString(fmt.Sprintf("说明：已自动排除 %d 个任务开始前即存在且未被智能体修改的工作区脏文件，它们不属于本次任务改动。\n", len(rc.ExcludedPreExisting)))
	}
	if strings.TrimSpace(rc.DiffStat) != "" {
		b.WriteString("\nGit Diff Stat:\n" + rc.DiffStat + "\n")
	}
	if len(rc.TruncatedFiles) > 0 {
		b.WriteString("配额截断文件（共 " + strconv.Itoa(len(rc.TruncatedFiles)) + " 个）：" + strings.Join(rc.TruncatedFiles, ", ") + "\n")
	}
	if len(rc.OmittedFiles) > 0 {
		b.WriteString("超出总配额未内联 Diff 的文件（共 " + strconv.Itoa(len(rc.OmittedFiles)) + " 个）：" + strings.Join(rc.OmittedFiles, ", ") + "\n")
	}
	if strings.TrimSpace(rc.DiffText) != "" {
		b.WriteString(fmt.Sprintf("\nGit Diff（总配额 %dKB，按文件动态分配，代码文件优先）：\n%s\n", intelMaxCrossDiffSize/1024, rc.DiffText))
	}
	return b.String()
}

func intelParseReviewFindingsJSON(raw string) ([]domain.ReviewFinding, bool) {
	trimmed := strings.TrimSpace(raw)
	var items []domain.ReviewFinding

	if arrText := intelExtractJSONArray(trimmed); arrText != "" {
		if err := json.Unmarshal([]byte(arrText), &items); err == nil {
			return intelSanitizeReviewFindings(items), true
		}
	}
	if objText := intelExtractJSONObject(trimmed); objText != "" {
		var wrapped struct {
			Findings []domain.ReviewFinding `json:"findings"`
		}
		if err := json.Unmarshal([]byte(objText), &wrapped); err == nil && wrapped.Findings != nil {
			return intelSanitizeReviewFindings(wrapped.Findings), true
		}
	}
	return nil, false
}

func intelSanitizeReviewFindings(raw []domain.ReviewFinding) []domain.ReviewFinding {
	out := make([]domain.ReviewFinding, 0, len(raw))
	for i, f := range raw {
		title := strings.TrimSpace(f.Title)
		if title == "" {
			continue
		}
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev != "high" && sev != "medium" && sev != "low" {
			sev = "low"
		}
		id := strings.TrimSpace(f.ID)
		if id == "" {
			id = fmt.Sprintf("rv_%d", i+1)
		}
		out = append(out, domain.ReviewFinding{
			ID:         id,
			Severity:   sev,
			File:       strings.TrimSpace(f.File),
			Line:       f.Line,
			Title:      title,
			Detail:     strings.TrimSpace(f.Detail),
			Suggestion: strings.TrimSpace(f.Suggestion),
			Resolved:   f.Resolved,
		})
	}
	return out
}

func intelHasEvidenceOfVerification(rc intelCrossReviewContext) bool {
	verify := strings.TrimSpace(rc.Task.VerifyResult)
	verifyLower := strings.ToLower(verify)
	if verify != "" && !intelContainsAny(verifyLower, []string{"未验证", "未执行", "未运行", "跳过测试", "skip", "not run"}) {
		return true
	}
	if rc.Task.DevOps != nil && strings.EqualFold(strings.TrimSpace(rc.Task.DevOps.PipelineStatus), "success") {
		return true
	}
	evidenceCorpus := strings.ToLower(strings.Join([]string{
		rc.Task.Summary,
		rc.ScreenTail,
		strings.Join(rc.StepHighlights, "\n"),
	}, "\n"))
	if strings.TrimSpace(evidenceCorpus) == "" {
		return false
	}
	return intelContainsAny(evidenceCorpus, []string{
		"go test", "mvn test", "npm test", "pytest", "build success", "tests run:",
		"passed", "exit 0", "exit code 0", "单元测试通过", "编译通过", "接口验收", "测试通过", "验证通过",
	})
}

func intelStaticCrossReview(task domain.Task, diffStat, diffText string) []domain.ReviewFinding {
	return intelStaticCrossReviewFull(intelCrossReviewContext{
		Task:        task,
		ScopedFiles: task.Files,
		DiffStat:    diffStat,
		DiffText:    diffText,
	})
}

func intelStaticCrossReviewFull(rc intelCrossReviewContext) []domain.ReviewFinding {
	task := rc.Task
	diffText := rc.DiffText
	findings := make([]domain.ReviewFinding, 0)
	nextID := 1
	addFinding := func(sev, file string, line int, title, detail, suggestion string) {
		findings = append(findings, domain.ReviewFinding{
			ID:         fmt.Sprintf("rv_%d", nextID),
			Severity:   sev,
			File:       file,
			Line:       line,
			Title:      title,
			Detail:     detail,
			Suggestion: suggestion,
		})
		nextID++
	}

	// 1. Missing verification / test execution (checks VerifyResult + Summary + ScreenTail + Steps + DevOps)
	if !intelHasEvidenceOfVerification(rc) {
		addFinding("medium", "", 0,
			"缺少构建或测试验证记录",
			"任务未记录已通过的单元测试、构建或关键路径验证结果，无法确认改动未引入回归。",
			"补充运行相关单元测试或编译检查，并将真实结果与退出码记录到验证结果中。")
	}

	// 2. Empty delivery summary
	if strings.TrimSpace(task.Summary) == "" {
		addFinding("low", "", 0,
			"缺少交付摘要",
			"任务尚未填写清晰的改动摘要，不利于快速验收和后续回溯。",
			"补充一句话说明修改内容、影响范围及验证方式。")
	}

	// 3. Scan added lines in git diff for secrets, debug prints, TODO/FIXME, and diff size metrics
	codeFiles := make(map[string]struct{})
	hasTestFile := false
	addedCodeLines := 0

	scanFiles := rc.ScopedFiles
	if len(scanFiles) == 0 {
		scanFiles = task.Files
	}
	for _, fc := range scanFiles {
		fp := strings.TrimSpace(fc.Path)
		if fp == "" {
			continue
		}
		if intelIsTestFile(fp) {
			hasTestFile = true
		} else if intelIsCodeFile(fp) {
			codeFiles[strings.ToLower(fp)] = struct{}{}
		}
	}

	debugCountByFile := make(map[string]int)
	todoCountByFile := make(map[string]int)
	secretCount := 0

	if diffText != "" {
		curFile := ""
		curLine := 0
		inHunk := false
		for _, rawLine := range strings.Split(strings.ReplaceAll(diffText, "\r\n", "\n"), "\n") {
			if strings.HasPrefix(rawLine, "diff --git ") {
				inHunk = false
				curLine = 0
				continue
			}
			if strings.HasPrefix(rawLine, "+++ b/") {
				curFile = strings.TrimSpace(strings.TrimPrefix(rawLine, "+++ b/"))
				inHunk = false
				curLine = 0
				if intelIsTestFile(curFile) {
					hasTestFile = true
				} else if intelIsCodeFile(curFile) {
					codeFiles[strings.ToLower(curFile)] = struct{}{}
				}
				continue
			}
			if m := intelHunkHeaderRe.FindStringSubmatch(rawLine); len(m) == 2 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					curLine = n
					inHunk = true
				}
				continue
			}
			if !inHunk {
				continue
			}
			if strings.HasPrefix(rawLine, "+") && !strings.HasPrefix(rawLine, "+++") {
				added := rawLine[1:]
				if !intelIsTestFile(curFile) && intelIsCodeFile(curFile) {
					addedCodeLines++
				}

				// Secret / credential detection (high severity)
				if secretCount < 5 && intelLooksLikeSecret(added) {
					secretCount++
					addFinding("high", curFile, curLine,
						"新增代码疑似包含硬编码凭据或密钥",
						fmt.Sprintf("在 %s:%d 新增行中检测到疑似硬编码密钥/密码字面量，存在敏感信息泄漏风险。", curFile, curLine),
						"改为从环境变量或密钥管理服务读取，并移除明文凭据。")
				}

				// Debug print detection in non-test files
				if !intelIsTestFile(curFile) && intelDebugPrintRe.MatchString(added) {
					debugCountByFile[curFile]++
					if debugCountByFile[curFile] == 1 {
						addFinding("low", curFile, curLine,
							"新增代码包含调试打印语句",
							fmt.Sprintf("在 %s:%d 检测到疑似临时调试输出（如 fmt.Println / console.log / debugger）。", curFile, curLine),
							"若非刻意面向终端的输出，建议清理调试日志或改用结构化日志器。")
					}
				}

				// TODO / FIXME / HACK markers
				if intelTodoRe.MatchString(added) {
					todoCountByFile[curFile]++
					if todoCountByFile[curFile] == 1 {
						addFinding("low", curFile, curLine,
							"新增代码遗留 TODO/FIXME 标记",
							fmt.Sprintf("在 %s:%d 新增了待办或临时补丁标记（TODO/FIXME/HACK）。", curFile, curLine),
							"确认是否为可接受的后续事项，或在本轮交付前补齐完整实现。")
					}
				}
				curLine++
			} else if !strings.HasPrefix(rawLine, "-") && !strings.HasPrefix(rawLine, `\`) && curLine > 0 {
				curLine++
			}
		}
	}

	// 4. Large risky diff without test file updates
	if (len(codeFiles) >= 5 || addedCodeLines >= 150) && !hasTestFile {
		addFinding("medium", "", 0,
			"改动体量较大但未同步补充测试文件",
			fmt.Sprintf("本次涉及 %d 个源码文件（新增约 %d 行），但未观察到对应测试文件改动。", len(codeFiles), addedCodeLines),
			"建议为核心逻辑和关键边界条件补充自动化单元测试，降低后续返工风险。")
	}

	sort.SliceStable(findings, func(i, j int) bool {
		return intelSeverityRank(findings[i].Severity) > intelSeverityRank(findings[j].Severity)
	})
	return findings
}

func intelLooksLikeSecret(line string) bool {
	if intelAWSKeyRe.MatchString(line) || intelPrivateKeyRe.MatchString(line) {
		return true
	}
	if m := intelSecretAssignRe.FindStringSubmatch(line); len(m) == 2 {
		val := strings.ToLower(strings.TrimSpace(m[1]))
		placeholders := []string{"example", "changeme", "placeholder", "your_", "dummy", "sample", "xxxx", "****", "<secret>", "test_secret", "fake"}
		if !intelContainsAny(val, placeholders) {
			return true
		}
	}
	return false
}

func intelIsTestFile(p string) bool {
	lower := strings.ToLower(filepath.ToSlash(strings.TrimSpace(p)))
	return strings.HasSuffix(lower, "_test.go") ||
		strings.Contains(lower, ".test.") ||
		strings.Contains(lower, ".spec.") ||
		strings.HasSuffix(lower, "test.java") ||
		strings.Contains(lower, "/__tests__/") ||
		strings.HasPrefix(filepath.Base(lower), "test_")
}

func intelIsCodeFile(p string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(p)))
	switch ext {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".vue", ".java", ".py", ".rs", ".c", ".cpp", ".cs", ".rb", ".php", ".kt", ".swift", ".sql":
		return true
	default:
		return false
	}
}

func intelCollectKnownProjects(cfg domain.AppSettings, allTasks []domain.Task) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(cfg.Repos)+8)
	add := func(name string) {
		n := strings.TrimSpace(name)
		if len([]rune(n)) < 2 {
			return
		}
		key := strings.ToLower(n)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, n)
	}
	for _, r := range cfg.Repos {
		add(r.Name)
		if r.Path != "" {
			add(filepath.Base(filepath.Clean(r.Path)))
		}
	}
	for _, t := range allTasks {
		add(t.SourceProject)
	}
	// Sort longest first so more specific project names match before short substrings
	sort.SliceStable(out, func(i, j int) bool {
		if len([]rune(out[i])) != len([]rune(out[j])) {
			return len([]rune(out[i])) > len([]rune(out[j]))
		}
		return out[i] < out[j]
	})
	return out
}

func intelMatchProjectName(text string, knownProjects []string) string {
	lower := strings.ToLower(text)
	for _, proj := range knownProjects {
		if strings.Contains(lower, strings.ToLower(proj)) {
			return proj
		}
	}
	return ""
}

func intelBuildQuickCapturePrompt(rawText string, hasImage bool, knownProjects []string) string {
	var b strings.Builder
	b.WriteString("请把下面这段零散速记/报错日志/会议记录整理为结构化研发任务草稿。\n")
	b.WriteString("当前本地时间：" + time.Now().In(time.Local).Format("2006-01-02 15:04 (Mon)") + "\n")
	b.WriteString("只输出合法 JSON 对象：\n")
	b.WriteString(`{"title":"简洁标题（<=48字，去掉日期时间词）","description":"整理后的清晰描述","due":"YYYY-MM-DD HH:MM 或 YYYY-MM-DD（原文未提时间则为空）","priority":1,"project":"匹配到的项目名或空","tags":["标签1"]}` + "\n")
	b.WriteString("priority 仅允许 0(无)、1(低)、3(中/重要)、5(高/紧急)。\n")
	if len(knownProjects) > 0 {
		sample := knownProjects
		if len(sample) > 15 {
			sample = sample[:15]
		}
		b.WriteString("已知项目候选：" + strings.Join(sample, "、") + "\n")
	}
	if hasImage {
		b.WriteString("附带信息：用户同时粘贴了截图。\n")
	}
	b.WriteString("\n原始内容：\n" + intelTruncateRunes(rawText, 1600) + "\n")
	return b.String()
}

func intelParseQuickCaptureJSON(raw, fallbackDesc string) (domain.QuickCaptureDraft, bool) {
	jsonText := intelExtractJSONObject(raw)
	if jsonText == "" {
		return domain.QuickCaptureDraft{}, false
	}
	var payload struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Due         string `json:"due"`
		Priority    any    `json:"priority"`
		Project     string `json:"project"`
		Tags        any    `json:"tags"`
	}
	if err := json.Unmarshal([]byte(jsonText), &payload); err != nil {
		return domain.QuickCaptureDraft{}, false
	}
	title := intelTruncateRunes(strings.TrimSpace(payload.Title), 48)
	if title == "" {
		return domain.QuickCaptureDraft{}, false
	}
	desc := strings.TrimSpace(payload.Description)
	if desc == "" {
		desc = fallbackDesc
	}
	rawPrio := 1
	switch v := payload.Priority.(type) {
	case float64:
		rawPrio = int(v)
	case string:
		low := strings.ToLower(strings.TrimSpace(v))
		switch {
		case low == "5" || strings.Contains(low, "p0") || strings.Contains(low, "高") || strings.Contains(low, "high") || strings.Contains(low, "紧急"):
			rawPrio = 5
		case low == "3" || strings.Contains(low, "p1") || strings.Contains(low, "中") || strings.Contains(low, "medium"):
			rawPrio = 3
		case low == "0" || strings.Contains(low, "无") || strings.Contains(low, "none"):
			rawPrio = 0
		default:
			rawPrio = 1
		}
	}
	prio := intelNormalizePriority(rawPrio)
	var rawTags []string
	switch tv := payload.Tags.(type) {
	case []any:
		for _, item := range tv {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				rawTags = append(rawTags, strings.TrimSpace(s))
			}
		}
	case string:
		for _, part := range strings.FieldsFunc(tv, func(r rune) bool { return r == ',' || r == '，' || r == ';' || r == '、' }) {
			if s := strings.TrimSpace(part); s != "" {
				rawTags = append(rawTags, s)
			}
		}
	}
	tags := intelCleanTags(rawTags)
	due := strings.TrimSpace(payload.Due)
	if due == "" {
		due = extractHeuristicDue(fallbackDesc, time.Now().In(time.Local))
	}
	return domain.QuickCaptureDraft{
		Title:       title,
		Description: desc,
		Due:         due,
		Priority:    prio,
		Project:     strings.TrimSpace(payload.Project),
		Tags:        tags,
	}, true
}

func intelHeuristicQuickCapture(rawText string, hasImage bool, knownProjects []string) domain.QuickCaptureDraft {
	lines := strings.Split(strings.ReplaceAll(rawText, "\r\n", "\n"), "\n")
	firstLine := ""
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			firstLine = ln
			break
		}
	}

	// Clean common markdown prefixes and hashtag tokens from the title candidate
	title := strings.TrimLeft(firstLine, "#-*•> \t")
	title = strings.TrimSpace(intelHashTagRe.ReplaceAllString(title, " "))
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		title = strings.TrimSpace(firstLine)
	}
	title = intelTruncateRunes(title, 48)

	lower := strings.ToLower(rawText)
	priority := 1
	switch {
	case intelContainsAny(lower, []string{"紧急", "线上", "p0", "报错", "崩溃", "宕机", "阻塞", "严重", "urgent", "critical", "fatal", "panic", "exception"}):
		priority = 5
	case intelContainsAny(lower, []string{"重要", "今天", "今日", "尽快", "p1", "本周", "优先", "important", "asap"}):
		priority = 3
	}

	project := intelMatchProjectName(rawText, knownProjects)

	tags := make([]string, 0, 4)
	seenTag := make(map[string]struct{})
	for _, m := range intelHashTagRe.FindAllStringSubmatch(rawText, 8) {
		if len(m) != 2 {
			continue
		}
		tag := strings.TrimSpace(m[1])
		if tag == "" || intelHexColorRe.MatchString(tag) {
			continue
		}
		key := strings.ToLower(tag)
		if _, dup := seenTag[key]; dup {
			continue
		}
		seenTag[key] = struct{}{}
		tags = append(tags, tag)
	}

	desc := rawText
	if hasImage && !strings.Contains(desc, "截图") {
		desc += "\n\n（已附带截图）"
	}

	return domain.QuickCaptureDraft{
		Title:       title,
		Description: desc,
		Due:         extractHeuristicDue(rawText, time.Now().In(time.Local)),
		Priority:    priority,
		Project:     project,
		Tags:        tags,
		Engine:      "本地规则解析",
	}
}

func intelNormalizePriority(p int) int {
	switch {
	case p >= 5:
		return 5
	case p >= 3:
		return 3
	case p >= 1:
		return 1
	default:
		return 0
	}
}

func intelCleanTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	seen := make(map[string]struct{})
	for _, t := range tags {
		v := strings.TrimSpace(strings.TrimPrefix(t, "#"))
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, v)
		if len(out) >= 6 {
			break
		}
	}
	return out
}

func intelContainsAny(lowerText string, keywords []string) bool {
	for _, kw := range keywords {
		if strings.Contains(lowerText, kw) {
			return true
		}
	}
	return false
}

func intelExtractJSONObject(raw string) string {
	txt := strings.TrimSpace(raw)
	start := strings.IndexByte(txt, '{')
	end := strings.LastIndexByte(txt, '}')
	if start >= 0 && end > start {
		return txt[start : end+1]
	}
	return ""
}

func intelExtractJSONArray(raw string) string {
	txt := strings.TrimSpace(raw)
	start := strings.IndexByte(txt, '[')
	end := strings.LastIndexByte(txt, ']')
	if start >= 0 && end > start {
		return txt[start : end+1]
	}
	return ""
}
