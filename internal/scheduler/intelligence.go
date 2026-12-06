package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

const (
	intelLessonsKVKey     = "quality_lessons_v1"
	intelMaxCrossDiffSize = 12 * 1024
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
	allTasks, err := s.store.ListTasks(ctx)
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
	allTasks, err := s.store.ListTasks(ctx)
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

	warnings := make([]domain.ConflictWarning, 0)
	for _, other := range allTasks {
		if taskID != "" && other.ID == taskID {
			continue
		}
		if !intelIsConflictActiveStatus(other.Status) {
			continue
		}

		otherNormRepo := intelNormalizePath(other.RepoPath)
		sameRepo := normRepo != "" && otherNormRepo != "" && normRepo == otherNormRepo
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

		otherBranch := strings.TrimSpace(other.BranchName)
		otherNormWS := intelNormalizePath(other.WorkspacePath)
		sameBranchNoIsolation := effBranch != "" && otherBranch != "" &&
			strings.EqualFold(effBranch, otherBranch) &&
			(normWorkspace == "" || otherNormWS == "" || normWorkspace == otherNormWS)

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
				RepoPath:        effRepo,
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
				RepoPath:        effRepo,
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
				RepoPath:        effRepo,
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
	allTasks, _ := s.store.ListTasks(ctx)

	score, level, issues := intelEvaluateClarity(*task)
	followUp := ""
	if score < 70 {
		followUp = intelBuildFollowUpDraft(*task, issues)
	}

	effRepo := strings.TrimSpace(repoPath)
	suggestedRepo := ""
	suggestedBranch := ""
	if effRepo == "" {
		suggestedRepo, suggestedBranch = intelSuggestRepoAndBranch(*task, cfg, allTasks)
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

// SplitTaskProposal breaks a coarse task into 2-5 bounded subtasks using Helper AI with deterministic offline fallback (#22).
func (s *Scheduler) SplitTaskProposal(ctx context.Context, taskID string, useAI bool) (domain.SubtaskSplitProposal, error) {
	task, err := s.store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return domain.SubtaskSplitProposal{}, err
	}
	if task == nil {
		return domain.SubtaskSplitProposal{}, errors.New("任务不存在")
	}

	if useAI {
		cfg, _ := s.store.LoadSettings(ctx)
		stations := s.intelSnapshotStations()
		if intelHasReadyAI(cfg, stations) {
			prompt := intelBuildSplitPrompt(*task)
			raw, engine, aiErr := sources.RunUnifiedHelperAI(ctx, cfg, stations, sources.HelperAIOptions{
				PreferredEngine:  intelPreferredEngine(cfg),
				SystemPrompt:     "你是资深研发架构师。你只输出合法 JSON 对象，不输出 Markdown 代码块说明或多余文字。",
				UserPrompt:       prompt,
				Temperature:      0.2,
				Timeout:          35 * time.Second,
				BackgroundBudget: false,
			})
			if aiErr == nil && strings.TrimSpace(raw) != "" {
				if proposal, ok := intelParseSplitJSON(task.ID, raw); ok {
					proposal.Engine = engine
					return proposal, nil
				}
			}
		}
	}

	return intelHeuristicSplitTask(*task), nil
}

// ApplyTaskSplit materializes proposed split items as local inbox tasks with dependency chain wiring (#22 + #15).
func (s *Scheduler) ApplyTaskSplit(ctx context.Context, parentTaskID string, items []domain.SubtaskSplitItem) ([]domain.Task, error) {
	parent, err := s.store.GetTask(ctx, strings.TrimSpace(parentTaskID))
	if err != nil {
		return nil, err
	}
	if parent == nil {
		return nil, errors.New("父任务不存在")
	}
	if len(items) == 0 {
		return nil, errors.New("子任务列表不能为空")
	}

	now := time.Now().UTC()
	created := make([]domain.Task, 0, len(items))
	idByIndex := make(map[int]string, len(items))
	parentShort := intelTruncateRunes(strings.TrimSpace(parent.Title), 20)

	for i, item := range items {
		title := strings.TrimSpace(item.Title)
		if title == "" {
			continue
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

		newID := "tsk_" + uuid.NewString()[:8]
		child := domain.Task{
			ID:              newID,
			Source:          domain.SourceLocal,
			ExternalID:      newID,
			SourceProject:   parent.SourceProject,
			SourceProjectID: parent.SourceProjectID,
			SourceChannel:   parent.SourceChannel,
			SourceCategory:  parent.SourceCategory,
			SourceLabel:     "拆分任务",
			Title:           title,
			Description:     fullDesc,
			Priority:        parent.Priority,
			DueAt:           parent.DueAt,
			Status:          domain.StatusInbox,
			RepoPath:        parent.RepoPath,
			RepoLabel:       parent.RepoLabel,
			IsCodeTask:      parent.IsCodeTask,
			WritebackStatus: domain.WritebackNone,
			CreatedAt:       now.Add(time.Duration(i) * time.Millisecond),
			UpdatedAt:       now.Add(time.Duration(i) * time.Millisecond),
		}
		if parentShort != "" {
			child.Fields = append(child.Fields, domain.TaskField{Key: "父任务", Value: parentShort})
		}
		if desc != "" {
			child.Fields = append(child.Fields, domain.TaskField{Key: "说明", Value: desc})
		}
		if acc != "" {
			child.Fields = append(child.Fields, domain.TaskField{Key: "验收标准", Value: acc})
		}

		if item.DependsOnIndex >= 0 && item.DependsOnIndex < i {
			if predID, ok := idByIndex[item.DependsOnIndex]; ok && predID != "" {
				child.DependsOnTaskID = predID
				child.AutoDispatchOnDep = true
			}
		}

		if err := s.store.SaveTask(ctx, child); err != nil {
			return created, fmt.Errorf("保存拆分任务 %q 失败: %w", title, err)
		}
		idByIndex[i] = newID
		created = append(created, child)
	}

	if len(created) == 0 {
		return nil, errors.New("没有有效的子任务标题")
	}

	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	return created, nil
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

// RunCrossReview performs an independent code/delivery review on a task and persists findings (#20).
func (s *Scheduler) RunCrossReview(ctx context.Context, taskID string, useAI bool) ([]domain.ReviewFinding, string, error) {
	tid := strings.TrimSpace(taskID)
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
	s.emit("state:changed", nil)

	finalized := false
	defer func() {
		if !finalized {
			_, _ = s.store.UpdateTask(context.Background(), tid, func(cur *domain.Task) (bool, error) {
				if cur.CrossReviewStatus == "running" {
					cur.CrossReviewStatus = prevStatus
					return true, nil
				}
				return false, nil
			})
			s.emit("state:changed", nil)
		}
	}()

	// Ensure task.Files is populated (supporting multi-repo & committed diffs) before reviewing
	if len(task.Files) == 0 && gitOpsResolveTaskWorkspace(task) != "" {
		if discovered := s.CollectTaskGitChanges(ctx, task); len(discovered) > 0 {
			task.Files = discovered
			_, _ = s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
				if len(cur.Files) > 0 {
					return false, nil
				}
				cur.Files = discovered
				return true, nil
			})
		}
	}

	diffStat, diffText := intelCollectGitDiff(ctx, *task, intelMaxCrossDiffSize)

	var findings []domain.ReviewFinding
	engine := "本地静态审查"
	aiSucceeded := false

	if useAI {
		cfg, _ := s.store.LoadSettings(ctx)
		stations := s.intelSnapshotStations()
		if intelHasReadyAI(cfg, stations) {
			prompt := intelBuildCrossReviewPrompt(*task, diffStat, diffText)
			raw, aiEngine, aiErr := sources.RunUnifiedHelperAI(ctx, cfg, stations, sources.HelperAIOptions{
				PreferredEngine:  intelPreferredEngine(cfg),
				SystemPrompt:     "你是独立代码审查专家。请严格依据需求和 diff 找出真实缺陷与风险，只输出合法 JSON 数组。",
				UserPrompt:       prompt,
				Temperature:      0.1,
				Timeout:          45 * time.Second,
				BackgroundBudget: false,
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
		findings = intelStaticCrossReview(*task, diffStat, diffText)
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
		aiCtx, aiCancel := context.WithTimeout(ctx, 7*time.Second)
		raw, engine, aiErr := sources.RunUnifiedHelperAI(aiCtx, cfg, stations, sources.HelperAIOptions{
			PreferredEngine:  intelPreferredEngine(cfg),
			SystemPrompt:     "你是高效的研发任务整理助手。你只输出合法 JSON 对象，不输出解释文字。",
			UserPrompt:       prompt,
			Temperature:      0.1,
			Timeout:          6 * time.Second,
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
	return string(b) + "\n... [已截断，超过 12KB 上限]"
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

func intelBuildSplitPrompt(task domain.Task) string {
	var b strings.Builder
	b.WriteString("请将以下研发任务拆分为 2~5 个边界清晰、可独立验收的子任务，并合理标注依赖顺序。\n")
	b.WriteString("要求只输出严格合法的 JSON 对象：\n")
	b.WriteString(`{"rationale":"一句话拆分思路","items":[{"title":"子任务标题（简洁）","description":"具体实施范围","acceptance":"明确验收标准","dependsOnIndex":-1}]}` + "\n")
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

func intelParseSplitJSON(taskID, raw string) (domain.SubtaskSplitProposal, bool) {
	jsonText := intelExtractJSONObject(raw)
	if jsonText == "" {
		return domain.SubtaskSplitProposal{}, false
	}
	var payload struct {
		Rationale string                    `json:"rationale"`
		Items     []domain.SubtaskSplitItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(jsonText), &payload); err != nil {
		return domain.SubtaskSplitProposal{}, false
	}
	clean := make([]domain.SubtaskSplitItem, 0, len(payload.Items))
	for _, it := range payload.Items {
		title := strings.TrimSpace(it.Title)
		if title == "" {
			continue
		}
		idx := len(clean)
		dep := it.DependsOnIndex
		if dep < -1 || dep >= idx {
			dep = -1
		}
		clean = append(clean, domain.SubtaskSplitItem{
			Title:          intelTruncateRunes(title, 60),
			Description:    strings.TrimSpace(it.Description),
			Acceptance:     strings.TrimSpace(it.Acceptance),
			DependsOnIndex: dep,
		})
		if len(clean) >= 5 {
			break
		}
	}
	if len(clean) < 2 {
		return domain.SubtaskSplitProposal{}, false
	}
	rationale := strings.TrimSpace(payload.Rationale)
	if rationale == "" {
		rationale = fmt.Sprintf("已按功能模块与执行依赖拆分为 %d 个子任务。", len(clean))
	}
	return domain.SubtaskSplitProposal{
		TaskID:    taskID,
		Items:     clean,
		Rationale: rationale,
	}, true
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

func intelCollectGitDiff(ctx context.Context, task domain.Task, maxBytes int) (string, string) {
	repos := gitOpsDiscoverTaskRepos(ctx, &task)
	if len(repos) == 0 {
		return "", ""
	}
	var statParts, diffParts []string
	prefixDiffHeaders := func(repoName, raw string) string {
		if repoName == "" || strings.TrimSpace(raw) == "" {
			return raw
		}
		lines := strings.Split(raw, "\n")
		for i, ln := range lines {
			if strings.HasPrefix(ln, "+++ b/") {
				lines[i] = "+++ b/" + repoName + "/" + strings.TrimPrefix(ln, "+++ b/")
			} else if strings.HasPrefix(ln, "--- a/") {
				lines[i] = "--- a/" + repoName + "/" + strings.TrimPrefix(ln, "--- a/")
			}
		}
		return strings.Join(lines, "\n")
	}

	for _, r := range repos {
		hasHEAD := false
		if _, err := intelRunGit(ctx, r.Dir, 5*time.Second, "rev-parse", "--verify", "HEAD"); err == nil {
			hasHEAD = true
		}

		var stOut, dfOut string
		if hasHEAD {
			stOut, _ = intelRunGit(ctx, r.Dir, 8*time.Second, "-c", "core.quotepath=false", "diff", "--stat", "HEAD")
			dfOut, _ = intelRunGit(ctx, r.Dir, 10*time.Second, "-c", "core.quotepath=false", "diff", "HEAD")
		} else {
			stOut, _ = intelRunGit(ctx, r.Dir, 8*time.Second, "-c", "core.quotepath=false", "diff", "--stat")
			dfOut, _ = intelRunGit(ctx, r.Dir, 10*time.Second, "-c", "core.quotepath=false", "diff")
			if strings.TrimSpace(dfOut) == "" {
				stOut, _ = intelRunGit(ctx, r.Dir, 8*time.Second, "-c", "core.quotepath=false", "diff", "--cached", "--stat")
				dfOut, _ = intelRunGit(ctx, r.Dir, 10*time.Second, "-c", "core.quotepath=false", "diff", "--cached")
			}
		}

		// Also include untracked new files (up to 6 files, capped per file) so brand-new code gets reviewed!
		if porOut, pErr := intelRunGit(ctx, r.Dir, 5*time.Second, "-c", "core.quotepath=false", "status", "--porcelain=v1", "-uall"); pErr == nil {
			untrackedAdded := 0
			for _, e := range gitOpsParseStatusPorcelain(porOut) {
				if !e.Untracked || e.RelPath == "" || untrackedAdded >= 6 {
					continue
				}
				full := filepath.Join(r.Dir, filepath.FromSlash(e.RelPath))
				dispRel := e.RelPath
				if r.Name != "" {
					dispRel = r.Name + "/" + e.RelPath
				}
				if syn, _, isBin, sErr := gitOpsSyntheticNewFileDiff(full, e.RelPath, 4096); sErr == nil && !isBin && strings.TrimSpace(syn) != "" {
					dfOut = strings.TrimRight(dfOut, "\n") + "\n" + syn
					stOut = strings.TrimRight(stOut, "\n") + "\n " + dispRel + " | new untracked file"
					untrackedAdded++
				}
			}
		}

		// If working tree is clean (already committed/merged), fall back to task commits!
		if strings.TrimSpace(dfOut) == "" {
			if commits := gitOpsFindTaskCommits(ctx, r.Dir, &task); len(commits) > 0 {
				var cDiffs, cStats []string
				for _, sha := range commits {
					parents := gitOpsCommitParents(ctx, r.Dir, sha)
					var sTmp, dTmp string
					if len(parents) >= 1 {
						sTmp, _ = intelRunGit(ctx, r.Dir, 6*time.Second, "-c", "core.quotepath=false", "diff", "--stat", parents[0], sha)
						dTmp, _ = intelRunGit(ctx, r.Dir, 8*time.Second, "-c", "core.quotepath=false", "diff", parents[0], sha)
					} else {
						sTmp, _ = intelRunGit(ctx, r.Dir, 6*time.Second, "-c", "core.quotepath=false", "show", "--stat", "--format=", sha)
						dTmp, _ = intelRunGit(ctx, r.Dir, 8*time.Second, "-c", "core.quotepath=false", "show", "--format=", sha)
					}
					if strings.TrimSpace(sTmp) != "" {
						cStats = append(cStats, strings.TrimSpace(sTmp))
					}
					if strings.TrimSpace(dTmp) != "" {
						cDiffs = append(cDiffs, strings.TrimRight(dTmp, "\r\n"))
					}
					if len(parents) >= 2 {
						break
					}
				}
				stOut = strings.Join(cStats, "\n")
				dfOut = strings.Join(cDiffs, "\n")
			}
		}

		if strings.TrimSpace(stOut) != "" {
			if r.Name != "" {
				statParts = append(statParts, "["+r.Name+"]\n"+strings.TrimSpace(stOut))
			} else {
				statParts = append(statParts, strings.TrimSpace(stOut))
			}
		}
		if strings.TrimSpace(dfOut) != "" {
			diffParts = append(diffParts, prefixDiffHeaders(r.Name, strings.TrimRight(dfOut, "\r\n")))
		}
	}

	statOut := strings.TrimSpace(strings.Join(statParts, "\n"))
	diffOut := intelTruncateUTF8Bytes(strings.Join(diffParts, "\n"), maxBytes)
	return statOut, diffOut
}

func intelRunGit(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	cCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cCtx, "git", args...)
	cmd.Dir = dir
	configureGitCmd(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}

func intelDirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func intelBuildCrossReviewPrompt(task domain.Task, diffStat, diffText string) string {
	var b strings.Builder
	b.WriteString("请作为独立审查者对以下任务交付成果进行代码与验收审查。\n")
	b.WriteString("只输出合法 JSON 数组（若无问题输出 []），每项结构：\n")
	b.WriteString(`[{"id":"rv_1","severity":"high|medium|low","file":"相对路径或空","line":0,"title":"问题标题","detail":"具体问题描述","suggestion":"修复建议"}]` + "\n\n")
	b.WriteString("任务标题：" + task.Title + "\n")
	if desc := strings.TrimSpace(task.Description); desc != "" {
		b.WriteString("任务需求：\n" + intelTruncateRunes(desc, 800) + "\n")
	}
	if sum := strings.TrimSpace(task.Summary); sum != "" {
		b.WriteString("交付摘要：" + intelTruncateRunes(sum, 500) + "\n")
	}
	if ver := strings.TrimSpace(task.VerifyResult); ver != "" {
		b.WriteString("验证记录：" + intelTruncateRunes(ver, 500) + "\n")
	} else {
		b.WriteString("验证记录：（空）\n")
	}
	if len(task.Files) > 0 {
		names := make([]string, 0, len(task.Files))
		for _, fc := range task.Files {
			names = append(names, fc.Path)
		}
		b.WriteString("改动文件：" + strings.Join(names, ", ") + "\n")
	}
	if diffStat != "" {
		b.WriteString("\nGit Diff Stat:\n" + diffStat + "\n")
	}
	if diffText != "" {
		b.WriteString("\nGit Diff (截断至 12KB):\n" + diffText + "\n")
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

func intelStaticCrossReview(task domain.Task, diffStat, diffText string) []domain.ReviewFinding {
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

	// 1. Missing verification / test execution
	verify := strings.TrimSpace(task.VerifyResult)
	verifyLower := strings.ToLower(verify)
	if verify == "" || intelContainsAny(verifyLower, []string{"未验证", "未执行", "未运行", "跳过测试", "skip", "not run"}) {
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

	for _, fc := range task.Files {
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
	b.WriteString("只输出合法 JSON 对象：\n")
	b.WriteString(`{"title":"简洁标题（<=48字）","description":"整理后的清晰描述","priority":1,"project":"匹配到的项目名或空","tags":["标签1"]}` + "\n")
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
		Title       string   `json:"title"`
		Description string   `json:"description"`
		Priority    int      `json:"priority"`
		Project     string   `json:"project"`
		Tags        []string `json:"tags"`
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
	prio := intelNormalizePriority(payload.Priority)
	tags := intelCleanTags(payload.Tags)
	return domain.QuickCaptureDraft{
		Title:       title,
		Description: desc,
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
