package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

const (
	qrLessonsKVKey = "quality_lessons_v1"
)

var (
	qrLessonsMu   sync.Mutex
	qrLessonIDSeq atomic.Int64
	qrANSIRegex   = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
)

// =========================================================================
// 1. Quality Lessons Persistence & Rework Self-Evolution (#4)
// =========================================================================

// ListQualityLessons loads all active (non-deleted) distilled or manually authored quality lessons from kv_settings.
func (s *Scheduler) ListQualityLessons(ctx context.Context) ([]domain.QualityLesson, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("scheduler store unavailable")
	}
	qrLessonsMu.Lock()
	defer qrLessonsMu.Unlock()
	all, err := s.qrLoadLessonsLocked(ctx)
	if err != nil {
		return nil, err
	}
	return qrFilterActiveLessons(all), nil
}

// SaveQualityLesson creates or updates a quality lesson in kv_settings and emits state:changed.
func (s *Scheduler) SaveQualityLesson(ctx context.Context, lesson domain.QualityLesson) (domain.QualityLesson, error) {
	if s == nil || s.store == nil {
		return domain.QualityLesson{}, errors.New("scheduler store unavailable")
	}
	lesson.ID = strings.TrimSpace(lesson.ID)
	lesson.Project = strings.TrimSpace(lesson.Project)
	lesson.Repo = strings.TrimSpace(lesson.Repo)
	lesson.Title = strings.TrimSpace(lesson.Title)
	lesson.Rule = strings.TrimSpace(lesson.Rule)
	if lesson.Title == "" {
		return domain.QualityLesson{}, errors.New("质量教训标题不能为空")
	}
	if lesson.Rule == "" {
		return domain.QualityLesson{}, errors.New("质量教训规则内容不能为空")
	}
	if lesson.EvidenceCount < 0 {
		lesson.EvidenceCount = 0
	}
	lesson.SourceTaskIDs = qrDedupStrings(lesson.SourceTaskIDs)

	qrLessonsMu.Lock()
	lessons, err := s.qrLoadLessonsLocked(ctx)
	if err != nil {
		qrLessonsMu.Unlock()
		return domain.QualityLesson{}, err
	}

	now := time.Now().UTC()
	existingIDs := make(map[string]bool, len(lessons))
	for _, l := range lessons {
		existingIDs[l.ID] = true
	}

	if lesson.ID == "" {
		lesson.ID = qrNewLessonID(now, existingIDs)
	}

	updated := false
	for i := range lessons {
		if lessons[i].ID == lesson.ID {
			if lesson.CreatedAt.IsZero() {
				lesson.CreatedAt = lessons[i].CreatedAt
			}
			if lesson.CreatedAt.IsZero() {
				lesson.CreatedAt = now
			}
			if lesson.EvidenceCount == 0 && lessons[i].EvidenceCount > 0 {
				lesson.EvidenceCount = lessons[i].EvidenceCount
			}
			if len(lesson.SourceTaskIDs) == 0 && len(lessons[i].SourceTaskIDs) > 0 {
				lesson.SourceTaskIDs = append([]string(nil), lessons[i].SourceTaskIDs...)
			}
			lesson.DeletedAt = nil
			lesson.UpdatedAt = now
			lessons[i] = lesson
			updated = true
			break
		}
	}
	if !updated {
		if lesson.CreatedAt.IsZero() {
			lesson.CreatedAt = now
		}
		lesson.DeletedAt = nil
		lesson.UpdatedAt = now
		lessons = append(lessons, lesson)
	}

	qrSortLessons(lessons)
	err = s.qrSaveLessonsLocked(ctx, lessons)
	qrLessonsMu.Unlock()
	if err != nil {
		return domain.QualityLesson{}, err
	}
	s.emit("state:changed", nil)
	return lesson, nil
}

// DeleteQualityLesson soft-deletes a quality lesson by ID (setting DeletedAt/UpdatedAt so lessons_union CRDT
// merge never resurrects it across hosts) and emits state:changed.
func (s *Scheduler) DeleteQualityLesson(ctx context.Context, id string) error {
	if s == nil || s.store == nil {
		return errors.New("scheduler store unavailable")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("质量教训 ID 不能为空")
	}

	qrLessonsMu.Lock()
	lessons, err := s.qrLoadLessonsLocked(ctx)
	if err != nil {
		qrLessonsMu.Unlock()
		return err
	}
	now := time.Now().UTC()
	removed := false
	for i := range lessons {
		if lessons[i].ID == id && lessons[i].DeletedAt == nil {
			delAt := now
			lessons[i].DeletedAt = &delAt
			lessons[i].UpdatedAt = now
			lessons[i].Enabled = false
			removed = true
			break
		}
	}
	if removed {
		err = s.qrSaveLessonsLocked(ctx, lessons)
	}
	qrLessonsMu.Unlock()
	if err != nil {
		return err
	}
	if removed {
		s.emit("state:changed", nil)
	}
	return nil
}

// MatchingLessonsForTask returns up to 5 most relevant enabled quality lessons for a given task.
func (s *Scheduler) MatchingLessonsForTask(ctx context.Context, t domain.Task) []domain.QualityLesson {
	lessons, err := s.ListQualityLessons(ctx)
	if err != nil || len(lessons) == 0 {
		return []domain.QualityLesson{}
	}

	taskProjects := qrNonEmptyLower(t.SourceProject, t.SourceChannel)
	taskRepos := qrRepoCandidates(t.RepoPath, t.RepoLabel)
	taskContextLower := strings.ToLower(t.Title + " " + t.Description + " " + t.ExtraNotes)

	type qrScoredLesson struct {
		lesson domain.QualityLesson
		score  int
	}
	var matched []qrScoredLesson

	for _, l := range lessons {
		if l.DeletedAt != nil || !l.Enabled {
			continue
		}
		lp := strings.ToLower(strings.TrimSpace(l.Project))
		lr := qrNormalizeRepo(l.Repo)
		lrRaw := strings.ToLower(strings.TrimSpace(l.Repo))

		score := 0
		isGlobal := lp == "" && lrRaw == ""
		if isGlobal {
			score = 10
		} else {
			projScore := 0
			if lp != "" {
				for _, tp := range taskProjects {
					if tp == lp {
						if projScore < 60 {
							projScore = 60
						}
					} else if len(lp) >= 2 && len(tp) >= 2 && (strings.Contains(tp, lp) || strings.Contains(lp, tp)) {
						if projScore < 35 {
							projScore = 35
						}
					}
				}
			}

			repoScore := 0
			if lrRaw != "" {
				for _, tr := range taskRepos {
					if tr == lrRaw || (lr != "" && tr == lr) {
						if repoScore < 60 {
							repoScore = 60
						}
					} else if len(lr) >= 2 && len(tr) >= 2 && (strings.Contains(tr, lr) || strings.Contains(lr, tr)) {
						if repoScore < 35 {
							repoScore = 35
						}
					}
				}
			}

			score = projScore + repoScore
			if score == 0 {
				continue
			}
		}

		// Boost when title/rule tokens appear directly in task context
		if taskContextLower != "" {
			for _, kw := range qrLessonKeywords(l.Title) {
				if strings.Contains(taskContextLower, kw) {
					score += 5
				}
			}
		}
		evBonus := l.EvidenceCount
		if evBonus > 20 {
			evBonus = 20
		}
		score += evBonus

		matched = append(matched, qrScoredLesson{lesson: l, score: score})
	}

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].score != matched[j].score {
			return matched[i].score > matched[j].score
		}
		if matched[i].lesson.EvidenceCount != matched[j].lesson.EvidenceCount {
			return matched[i].lesson.EvidenceCount > matched[j].lesson.EvidenceCount
		}
		if !matched[i].lesson.UpdatedAt.Equal(matched[j].lesson.UpdatedAt) {
			return matched[i].lesson.UpdatedAt.After(matched[j].lesson.UpdatedAt)
		}
		return matched[i].lesson.ID < matched[j].lesson.ID
	})

	limit := len(matched)
	if limit > 5 {
		limit = 5
	}
	out := make([]domain.QualityLesson, 0, limit)
	for i := 0; i < limit; i++ {
		out = append(out, matched[i].lesson)
	}
	return out
}

type qrReworkSample struct {
	TaskID       string
	Title        string
	Project      string
	Repo         string
	ReworkCount  int
	Reasons      []string
	Files        []string
	CombinedText string
	LatestAt     time.Time
}

// AnalyzeReworkLessons scans reworked/reopened tasks, distills actionable prevention rules via AI or
// deterministic keyword heuristics, deduplicates against existing lessons, and persists to kv_settings.
func (s *Scheduler) AnalyzeReworkLessons(ctx context.Context, useAI bool) ([]domain.QualityLesson, string, error) {
	if s == nil || s.store == nil {
		return nil, "", errors.New("scheduler store unavailable")
	}

	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return nil, "", err
	}

	samples := make([]qrReworkSample, 0)
	for _, t := range tasks {
		count, reasons, latestAt, hasReopen := qrExtractReworkSignals(t)
		if count == 0 && !hasReopen {
			continue
		}
		if count == 0 && hasReopen {
			count = 1
		}
		files := make([]string, 0, len(t.Files))
		for _, f := range t.Files {
			if p := strings.TrimSpace(f.Path); p != "" {
				files = append(files, p)
			}
		}
		var sb strings.Builder
		sb.WriteString(t.Title)
		sb.WriteByte(' ')
		sb.WriteString(strings.Join(reasons, " "))
		if t.Caveats != "" {
			sb.WriteByte(' ')
			sb.WriteString(t.Caveats)
		}
		if t.Summary != "" {
			sb.WriteByte(' ')
			sb.WriteString(t.Summary)
		}
		if t.Description != "" {
			sb.WriteByte(' ')
			sb.WriteString(t.Description)
		}

		samples = append(samples, qrReworkSample{
			TaskID:       t.ID,
			Title:        strings.TrimSpace(t.Title),
			Project:      qrTaskProject(t),
			Repo:         qrTaskRepo(t),
			ReworkCount:  count,
			Reasons:      reasons,
			Files:        files,
			CombinedText: sb.String(),
			LatestAt:     latestAt,
		})
	}

	if len(samples) == 0 {
		existing, lErr := s.ListQualityLessons(ctx)
		if lErr != nil {
			return nil, "", lErr
		}
		return existing, "暂无返工样本", nil
	}

	sort.Slice(samples, func(i, j int) bool {
		if !samples[i].LatestAt.Equal(samples[j].LatestAt) {
			return samples[i].LatestAt.After(samples[j].LatestAt)
		}
		return samples[i].TaskID < samples[j].TaskID
	})

	var candidates []domain.QualityLesson
	engine := "本地规则提炼"
	aiProduced := false

	if useAI {
		aiLessons, aiEngine, aiErr := s.qrAnalyzeReworkWithAI(ctx, samples)
		if aiErr == nil && len(aiLessons) > 0 {
			candidates = aiLessons
			engine = aiEngine
			aiProduced = true
		} else {
			engine = "本地规则提炼（AI 降级）"
		}
	}
	if len(candidates) == 0 {
		candidates = qrDistillReworkHeuristic(samples)
	}

	qrLessonsMu.Lock()
	existing, err := s.qrLoadLessonsLocked(ctx)
	if err != nil {
		qrLessonsMu.Unlock()
		return nil, "", err
	}

	now := time.Now().UTC()
	byKey := make(map[string]int, len(existing))
	existingIDs := make(map[string]bool, len(existing))
	for i, l := range existing {
		existingIDs[l.ID] = true
		if l.DeletedAt != nil {
			continue
		}
		byKey[qrNormalizeKey(l.Project, l.Title)] = i
	}

	changed := false
	for _, cand := range candidates {
		cand.Project = strings.TrimSpace(cand.Project)
		cand.Repo = strings.TrimSpace(cand.Repo)
		cand.Title = strings.TrimSpace(cand.Title)
		cand.Rule = strings.TrimSpace(cand.Rule)
		cand.SourceTaskIDs = qrDedupStrings(cand.SourceTaskIDs)
		if cand.Title == "" || cand.Rule == "" {
			continue
		}
		if cand.EvidenceCount < len(cand.SourceTaskIDs) {
			cand.EvidenceCount = len(cand.SourceTaskIDs)
		}
		if cand.EvidenceCount <= 0 {
			cand.EvidenceCount = 1
		}

		key := qrNormalizeKey(cand.Project, cand.Title)
		if idx, ok := byKey[key]; ok {
			cur := existing[idx]
			mergedIDs := qrDedupStrings(append(append([]string(nil), cur.SourceTaskIDs...), cand.SourceTaskIDs...))
			newEvidence := cur.EvidenceCount
			if cand.EvidenceCount > newEvidence {
				newEvidence = cand.EvidenceCount
			}
			if len(mergedIDs) > newEvidence {
				newEvidence = len(mergedIDs)
			}
			if len(mergedIDs) != len(cur.SourceTaskIDs) || newEvidence != cur.EvidenceCount {
				cur.SourceTaskIDs = mergedIDs
				cur.EvidenceCount = newEvidence
				cur.UpdatedAt = now
				changed = true
			}
			if cur.Repo == "" && cand.Repo != "" {
				cur.Repo = cand.Repo
				cur.UpdatedAt = now
				changed = true
			}
			if aiProduced && cand.Rule != "" && cand.Rule != cur.Rule {
				cur.Rule = cand.Rule
				cur.UpdatedAt = now
				changed = true
			}
			existing[idx] = cur
		} else {
			newID := qrNewLessonID(now, existingIDs)
			existingIDs[newID] = true
			cand.ID = newID
			cand.Enabled = true
			cand.CreatedAt = now
			cand.UpdatedAt = now
			existing = append(existing, cand)
			byKey[key] = len(existing) - 1
			changed = true
		}
	}

	qrSortLessons(existing)
	if changed {
		err = s.qrSaveLessonsLocked(ctx, existing)
	}
	qrLessonsMu.Unlock()
	if err != nil {
		return nil, "", err
	}
	if changed {
		s.emit("state:changed", nil)
	}
	return qrFilterActiveLessons(existing), engine, nil
}

func (s *Scheduler) qrAnalyzeReworkWithAI(ctx context.Context, samples []qrReworkSample) ([]domain.QualityLesson, string, error) {
	cfg, _ := s.store.LoadSettings(ctx)
	s.mu.Lock()
	stations := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()

	pref := strings.TrimSpace(cfg.PolishAgentStation)
	if pref == "" {
		pref = strings.TrimSpace(cfg.DingTalkAgentStation)
	}

	limit := len(samples)
	if limit > 25 {
		limit = 25
	}
	var sb strings.Builder
	sb.WriteString("以下是近期发生返工或重新打开的研发任务样本，请提炼 1~6 条具体、可执行、防复发的工程预防规则。\n")
	sb.WriteString("仅输出合法 JSON 数组，格式：[{\"project\":\"项目名或空\",\"repo\":\"仓库名或空\",\"title\":\"简短规则标题\",\"rule\":\"具体可执行的预防检查动作\",\"sourceTaskIds\":[\"taskId\"]}]。\n\n")
	for i := 0; i < limit; i++ {
		sm := samples[i]
		sb.WriteString(fmt.Sprintf("- taskId=%s | project=%s | repo=%s | reworkCount=%d | title=%s",
			sm.TaskID, qrFirstNonEmpty(sm.Project, "未分类"), qrFirstNonEmpty(sm.Repo, "未指定"), sm.ReworkCount, sm.Title))
		if len(sm.Reasons) > 0 {
			sb.WriteString(" | reasons=" + strings.Join(sm.Reasons, "; "))
		}
		if len(sm.Files) > 0 {
			fLim := len(sm.Files)
			if fLim > 5 {
				fLim = 5
			}
			sb.WriteString(" | files=" + strings.Join(sm.Files[:fLim], ", "))
		}
		sb.WriteByte('\n')
	}

	raw, engine, err := sources.RunUnifiedHelperAI(ctx, cfg, stations, sources.HelperAIOptions{
		PreferredEngine:  pref,
		SystemPrompt:     "你是资深研发质量架构师。你只输出合法 JSON 数组，不要输出 Markdown 解释或多余文本。",
		UserPrompt:       sb.String(),
		Temperature:      0.2,
		Timeout:          35 * time.Second,
		BackgroundBudget: false,
	})
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil, "", errors.New("helper AI unavailable")
	}

	parsed := qrParseAILessons(raw, samples)
	if len(parsed) == 0 {
		return nil, "", errors.New("empty AI lesson output")
	}
	return parsed, engine, nil
}

func qrParseAILessons(raw string, samples []qrReworkSample) []domain.QualityLesson {
	cleaned := strings.TrimSpace(raw)
	if strings.HasPrefix(cleaned, "```") {
		if nl := strings.IndexByte(cleaned, '\n'); nl >= 0 {
			cleaned = cleaned[nl+1:]
		}
		if end := strings.LastIndex(cleaned, "```"); end >= 0 {
			cleaned = cleaned[:end]
		}
		cleaned = strings.TrimSpace(cleaned)
	}
	start := strings.IndexByte(cleaned, '[')
	end := strings.LastIndexByte(cleaned, ']')
	if start >= 0 && end > start {
		cleaned = cleaned[start : end+1]
	}

	type qrAILessonDTO struct {
		Project       string   `json:"project"`
		Repo          string   `json:"repo"`
		Title         string   `json:"title"`
		Rule          string   `json:"rule"`
		SourceTaskIDs []string `json:"sourceTaskIds"`
	}
	var dtos []qrAILessonDTO
	if err := json.Unmarshal([]byte(cleaned), &dtos); err != nil {
		return nil
	}

	validTaskIDs := make(map[string]bool, len(samples))
	for _, sm := range samples {
		validTaskIDs[sm.TaskID] = true
	}

	out := make([]domain.QualityLesson, 0, len(dtos))
	for _, d := range dtos {
		title := strings.TrimSpace(d.Title)
		rule := strings.TrimSpace(d.Rule)
		if title == "" || rule == "" {
			continue
		}
		ids := make([]string, 0, len(d.SourceTaskIDs))
		for _, id := range d.SourceTaskIDs {
			id = strings.TrimSpace(id)
			if validTaskIDs[id] {
				ids = append(ids, id)
			}
		}
		ids = qrDedupStrings(ids)
		evCount := len(ids)
		if evCount == 0 {
			evCount = 1
		}
		out = append(out, domain.QualityLesson{
			Project:       strings.TrimSpace(d.Project),
			Repo:          strings.TrimSpace(d.Repo),
			Title:         title,
			Rule:          rule,
			EvidenceCount: evCount,
			SourceTaskIDs: ids,
			Enabled:       true,
		})
	}
	return out
}

type qrKeywordPattern struct {
	key      string
	keywords []string
	title    string
	rule     string
}

var qrReworkPatterns = []qrKeywordPattern{
	{
		key:      "test",
		keywords: []string{"测试", "单测", "回归", "漏测", "未验证", "用例", "test", "unit"},
		title:    "交付前补齐核心路径与回归测试",
		rule:     "涉及本模块改动提交评审前，必须运行受影响单测与关键边界回归验证，并在交付说明中列出验证命令及结果。",
	},
	{
		key:      "null",
		keywords: []string{"空值", "空指针", "判空", "边界", "null", "nil", "undefined", "npe", "越界"},
		title:    "加强空值、空集合与边界条件防御校验",
		rule:     "访问接口入参、上游返回值及嵌套字段前必须显式判空并处理默认值与空集合边界，防止运行期空指针或越界返工。",
	},
	{
		key:      "callback",
		keywords: []string{"回调", "异步", "重试", "幂等", "重复", "超时", "并发", "竞态", "callback", "webhook"},
		title:    "异步回调与重试链路保障幂等及超时兜底",
		rule:     "回调处理、异步消费与自动重试必须具备幂等去重、状态前置守卫和超时保护，避免重复执行或状态错乱。",
	},
	{
		key:      "style",
		keywords: []string{"样式", "布局", "对齐", "弹窗", "滚动", "遮挡", "截断", "错位", "css", "ui", "视觉"},
		title:    "界面样式改动覆盖多尺寸与长文本检查",
		rule:     "修改前端样式、弹窗或表格布局时，交付前检查常规屏与窄屏适配、长文本滚动溢出及交互状态，避免视觉遮挡返工。",
	},
	{
		key:      "config",
		keywords: []string{"配置", "环境", "apollo", "开关", "参数", "默认值", "yaml", "env", "硬编码"},
		title:    "核对多环境配置项、默认值与降级兼容",
		rule:     "新增或调整配置项时，逐一核对测试/生产配置键名、缺失配置时的安全默认值及热更新生效逻辑，禁止硬编码环境值。",
	},
	{
		key:      "state",
		keywords: []string{"状态", "流转", "状态机", "同步", "缓存", "一致性", "脏数据", "刷新"},
		title:    "保障业务状态流转与缓存数据一致性",
		rule:     "变更业务状态前校验合法前置状态，持久化成功后同步刷新或失效关联缓存，避免列表与详情状态不一致。",
	},
	{
		key:      "auth",
		keywords: []string{"权限", "鉴权", "越权", "登录", "角色", "token", "401", "403", "auth"},
		title:    "严格校验接口权限、数据归属与登录态边界",
		rule:     "新增或改造接口及菜单入口时，必须核查角色权限、租户/数据归属过滤和登录态失效提示，防止越权或误拦截。",
	},
	{
		key:      "contract",
		keywords: []string{"接口", "字段", "兼容", "序列化", "类型", "协议", "json", "sql", "入参", "出参"},
		title:    "核对上下游接口契约与字段向前兼容",
		rule:     "变更 DTO、SQL 或返回结构时，逐项核对字段命名、空值序列化及旧客户端兼容性，避免联调或线上解析报错。",
	},
}

func qrDistillReworkHeuristic(samples []qrReworkSample) []domain.QualityLesson {
	type qrGroup struct {
		project string
		repo    string
		items   []qrReworkSample
	}
	groupOrder := make([]string, 0)
	groups := make(map[string]*qrGroup)
	for _, sm := range samples {
		gKey := strings.ToLower(sm.Project) + "||" + strings.ToLower(sm.Repo)
		g, ok := groups[gKey]
		if !ok {
			g = &qrGroup{project: sm.Project, repo: sm.Repo}
			groups[gKey] = g
			groupOrder = append(groupOrder, gKey)
		}
		g.items = append(g.items, sm)
	}

	out := make([]domain.QualityLesson, 0)
	for _, gKey := range groupOrder {
		g := groups[gKey]
		type qrPatHit struct {
			pat     qrKeywordPattern
			taskIDs []string
			hits    int
		}
		patHits := make([]qrPatHit, 0)
		covered := make(map[string]bool)

		for _, pat := range qrReworkPatterns {
			var matchedIDs []string
			totalHits := 0
			for _, sm := range g.items {
				lower := strings.ToLower(sm.CombinedText)
				h := 0
				for _, kw := range pat.keywords {
					if strings.Contains(lower, kw) {
						h++
					}
				}
				if h > 0 {
					matchedIDs = append(matchedIDs, sm.TaskID)
					totalHits += h
				}
			}
			if len(matchedIDs) > 0 {
				patHits = append(patHits, qrPatHit{
					pat:     pat,
					taskIDs: qrDedupStrings(matchedIDs),
					hits:    totalHits,
				})
			}
		}

		sort.Slice(patHits, func(i, j int) bool {
			if len(patHits[i].taskIDs) != len(patHits[j].taskIDs) {
				return len(patHits[i].taskIDs) > len(patHits[j].taskIDs)
			}
			if patHits[i].hits != patHits[j].hits {
				return patHits[i].hits > patHits[j].hits
			}
			return patHits[i].pat.key < patHits[j].pat.key
		})

		limit := len(patHits)
		if limit > 3 {
			limit = 3
		}
		for i := 0; i < limit; i++ {
			ph := patHits[i]
			for _, id := range ph.taskIDs {
				covered[id] = true
			}
			out = append(out, domain.QualityLesson{
				Project:       g.project,
				Repo:          g.repo,
				Title:         ph.pat.title,
				Rule:          ph.pat.rule,
				EvidenceCount: len(ph.taskIDs),
				SourceTaskIDs: ph.taskIDs,
				Enabled:       true,
			})
		}

		// Fallback general rule for reworked tasks in this group that matched no specific keyword bucket
		if len(covered) == 0 {
			ids := make([]string, 0, len(g.items))
			reasonHints := make([]string, 0, 3)
			for _, sm := range g.items {
				ids = append(ids, sm.TaskID)
				for _, r := range sm.Reasons {
					r = strings.TrimSpace(r)
					if r != "" && len(reasonHints) < 3 {
						reasonHints = append(reasonHints, qrTruncateRunes(r, 40))
					}
				}
			}
			ruleText := "提交评审或交付回写前，逐项对照原始需求验收条件与受影响改动文件完成自检，确认无遗漏后再流转状态。"
			if len(reasonHints) > 0 {
				ruleText = fmt.Sprintf("结合近期返工记录（%s），交付前逐项核对原需求验收点与回归路径，确认无遗漏后再提测或回写。", strings.Join(reasonHints, "；"))
			}
			out = append(out, domain.QualityLesson{
				Project:       g.project,
				Repo:          g.repo,
				Title:         "交付前对照原需求逐项完成自检",
				Rule:          ruleText,
				EvidenceCount: len(ids),
				SourceTaskIDs: qrDedupStrings(ids),
				Enabled:       true,
			})
		}
	}
	return out
}

// =========================================================================
// 2. Quality & Efficiency Radar (#19)
// =========================================================================

// GetQualityRadar aggregates delivery first-pass rate, rework distribution, checkpoint wait times,
// recent rework samples, and active quality lessons over the trailing `days` window.
func (s *Scheduler) GetQualityRadar(ctx context.Context, days int) (domain.QualityRadarStats, error) {
	return s.qrGetQualityRadarAt(ctx, days, time.Now())
}

func (s *Scheduler) qrGetQualityRadarAt(ctx context.Context, days int, now time.Time) (domain.QualityRadarStats, error) {
	if s == nil || s.store == nil {
		return domain.QualityRadarStats{}, errors.New("scheduler store unavailable")
	}
	if days <= 0 {
		days = 30
	} else if days > 365 {
		days = 365
	}

	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return domain.QualityRadarStats{}, err
	}
	lessons, err := s.ListQualityLessons(ctx)
	if err != nil {
		lessons = []domain.QualityLesson{}
	}

	cutoff := now.AddDate(0, 0, -days)

	type qrProjAgg struct {
		name              string
		delivered         int
		reworkedDelivered int
		reworkTasks       int
		reworkEvents      int
	}
	projMap := make(map[string]*qrProjAgg)

	type qrRecentWrap struct {
		item       domain.ReworkSampleItem
		happenedAt time.Time
	}
	recentWraps := make([]qrRecentWrap, 0)

	totalDelivered := 0
	reworkedDelivered := 0
	totalReworkTasks := 0
	totalReworkEvents := 0
	cpWaitSum := 0
	cpWaitCount := 0

	for _, t := range tasks {
		// Skip merged batch subtasks that were archived without independent rework
		if t.ParentBatchID != "" && t.Status == domain.StatusArchived && t.ReworkCount == 0 && len(t.ReworkHistory) == 0 {
			continue
		}

		reworkEvents := t.ReworkCount
		if len(t.ReworkHistory) > reworkEvents {
			reworkEvents = len(t.ReworkHistory)
		}
		hasRework := reworkEvents > 0

		deliveredAt := qrDeliveredTime(t)
		reworkAt, latestReason := qrLatestReworkInfo(t)
		activityAt := qrActivityTime(t)

		isDelivered := t.Status == domain.StatusDone || t.Status == domain.StatusReview || (t.CompletedAt != nil && !t.CompletedAt.IsZero())
		deliveredInWindow := isDelivered && !deliveredAt.Before(cutoff)
		reworkedInWindow := hasRework && (!reworkAt.Before(cutoff) || deliveredInWindow)
		inWindow := deliveredInWindow || reworkedInWindow || !activityAt.Before(cutoff)

		if inWindow && t.CheckpointWaitSec > 0 {
			cpWaitSum += t.CheckpointWaitSec
			cpWaitCount++
		}

		if !deliveredInWindow && !reworkedInWindow {
			continue
		}

		projName := qrFirstNonEmpty(qrTaskProject(t), qrTaskRepo(t), "未分类")
		agg, ok := projMap[projName]
		if !ok {
			agg = &qrProjAgg{name: projName}
			projMap[projName] = agg
		}

		if deliveredInWindow {
			totalDelivered++
			agg.delivered++
			if hasRework {
				reworkedDelivered++
				agg.reworkedDelivered++
			}
		}

		if reworkedInWindow {
			totalReworkTasks++
			totalReworkEvents += reworkEvents
			agg.reworkTasks++
			agg.reworkEvents += reworkEvents

			recentWraps = append(recentWraps, qrRecentWrap{
				happenedAt: reworkAt,
				item: domain.ReworkSampleItem{
					TaskID:       t.ID,
					Title:        t.Title,
					Project:      qrTaskProject(t),
					Repo:         qrTaskRepo(t),
					ReworkCount:  reworkEvents,
					LatestReason: latestReason,
					HappenedAt:   reworkAt.In(now.Location()).Format("2006-01-02 15:04"),
				},
			})
		}
	}

	firstPassCount := totalDelivered - reworkedDelivered
	if firstPassCount < 0 {
		firstPassCount = 0
	}
	firstPassRate := 0.0
	if totalDelivered > 0 {
		firstPassRate = qrRound1(float64(firstPassCount) * 100.0 / float64(totalDelivered))
	}
	avgCheckpointWaitSec := 0
	if cpWaitCount > 0 {
		avgCheckpointWaitSec = int(math.Round(float64(cpWaitSum) / float64(cpWaitCount)))
	}

	topProjects := make([]domain.ReworkProjectStat, 0, len(projMap))
	for _, agg := range projMap {
		fp := agg.delivered - agg.reworkedDelivered
		if fp < 0 {
			fp = 0
		}
		rate := 0.0
		if agg.delivered > 0 {
			rate = qrRound1(float64(fp) * 100.0 / float64(agg.delivered))
		}
		topProjects = append(topProjects, domain.ReworkProjectStat{
			Name:          agg.name,
			Delivered:     agg.delivered,
			FirstPass:     fp,
			ReworkTasks:   agg.reworkTasks,
			ReworkEvents:  agg.reworkEvents,
			FirstPassRate: rate,
		})
	}
	sort.Slice(topProjects, func(i, j int) bool {
		if topProjects[i].ReworkEvents != topProjects[j].ReworkEvents {
			return topProjects[i].ReworkEvents > topProjects[j].ReworkEvents
		}
		if topProjects[i].Delivered != topProjects[j].Delivered {
			return topProjects[i].Delivered > topProjects[j].Delivered
		}
		return topProjects[i].Name < topProjects[j].Name
	})
	if len(topProjects) > 8 {
		topProjects = topProjects[:8]
	}

	sort.Slice(recentWraps, func(i, j int) bool {
		if !recentWraps[i].happenedAt.Equal(recentWraps[j].happenedAt) {
			return recentWraps[i].happenedAt.After(recentWraps[j].happenedAt)
		}
		if recentWraps[i].item.ReworkCount != recentWraps[j].item.ReworkCount {
			return recentWraps[i].item.ReworkCount > recentWraps[j].item.ReworkCount
		}
		return recentWraps[i].item.TaskID < recentWraps[j].item.TaskID
	})
	recentLimit := len(recentWraps)
	if recentLimit > 12 {
		recentLimit = 12
	}
	recentReworks := make([]domain.ReworkSampleItem, 0, recentLimit)
	for i := 0; i < recentLimit; i++ {
		recentReworks = append(recentReworks, recentWraps[i].item)
	}

	return domain.QualityRadarStats{
		Days:                 days,
		GeneratedAt:          now.Format("2006-01-02 15:04:05"),
		TotalDelivered:       totalDelivered,
		FirstPassCount:       firstPassCount,
		FirstPassRate:        firstPassRate,
		TotalReworkTasks:     totalReworkTasks,
		TotalReworkEvents:    totalReworkEvents,
		AvgCheckpointWaitSec: avgCheckpointWaitSec,
		TopReworkProjects:    topProjects,
		RecentReworks:        recentReworks,
		Lessons:              lessons,
	}, nil
}

// =========================================================================
// 3. Cross-All Full-Text Global Search (#24)
// =========================================================================

type qrSearchSegment struct {
	field  string
	weight int
	text   string
}

type qrSearchCandidate struct {
	hit              domain.GlobalSearchHit
	matchedTermCount int
	updatedAt        time.Time
}

type qrPreNormSegment struct {
	field  string
	weight int
	text   string
	lower  string
}

type qrIndexedTask struct {
	taskID      string
	title       string
	status      string
	sourceLabel string
	updatedAt   time.Time
	updatedStr  string
	liveScreen  string
	segments    []qrPreNormSegment
}

type qrSearchCorpusCache struct {
	storeSeq uint64
	tasks    []qrIndexedTask
}

func (s *Scheduler) getOrBuildSearchCorpus(ctx context.Context) ([]qrIndexedTask, error) {
	storeSeq := s.store.MutationSeq()
	s.qrSearchMu.RLock()
	if s.qrSearchCache != nil && s.qrSearchCache.storeSeq == storeSeq {
		corpus := s.qrSearchCache.tasks
		s.qrSearchMu.RUnlock()
		return corpus, nil
	}
	s.qrSearchMu.RUnlock()

	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return nil, err
	}
	indexed := make([]qrIndexedTask, 0, len(tasks))
	for _, t := range tasks {
		rawSegs := qrCollectSearchSegments(t, "")
		preSegs := make([]qrPreNormSegment, 0, len(rawSegs))
		for _, seg := range rawSegs {
			if strings.TrimSpace(seg.text) == "" {
				continue
			}
			cleanText := seg.text
			if seg.field == "终端日志" {
				cleanText = qrStripANSI(cleanText)
			}
			preSegs = append(preSegs, qrPreNormSegment{
				field:  seg.field,
				weight: seg.weight,
				text:   cleanText,
				lower:  strings.ToLower(cleanText),
			})
		}
		updAt := t.UpdatedAt
		if updAt.IsZero() {
			updAt = t.CreatedAt
		}
		updStr := ""
		if !updAt.IsZero() {
			updStr = updAt.UTC().Format(time.RFC3339)
		}
		srcLabel := strings.TrimSpace(t.SourceLabel)
		if srcLabel == "" {
			srcLabel = string(t.Source)
		}
		indexed = append(indexed, qrIndexedTask{
			taskID:      t.ID,
			title:       t.Title,
			status:      string(t.Status),
			sourceLabel: srcLabel,
			updatedAt:   updAt,
			updatedStr:  updStr,
			liveScreen:  t.LiveScreen,
			segments:    preSegs,
		})
	}
	if s.store.MutationSeq() == storeSeq {
		s.qrSearchMu.Lock()
		s.qrSearchCache = &qrSearchCorpusCache{
			storeSeq: storeSeq,
			tasks:    indexed,
		}
		s.qrSearchMu.Unlock()
	}
	return indexed, nil
}

// GlobalSearch performs case-insensitive full-text search across ALL tasks (including done & archived),
// covering titles, external IDs, changed files, source notices, comments, descriptions/fields, and terminal logs.
func (s *Scheduler) GlobalSearch(ctx context.Context, query string, limit int) ([]domain.GlobalSearchHit, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("scheduler store unavailable")
	}
	trimmedQuery := strings.TrimSpace(query)
	if trimmedQuery == "" {
		return []domain.GlobalSearchHit{}, nil
	}
	if limit <= 0 {
		limit = 30
	} else if limit > 100 {
		limit = 100
	}

	rawTerms := strings.Fields(strings.ToLower(trimmedQuery))
	terms := qrDedupStrings(rawTerms)
	if len(terms) == 0 {
		return []domain.GlobalSearchHit{}, nil
	}
	fullQueryLower := strings.ToLower(trimmedQuery)

	corpus, err := s.getOrBuildSearchCorpus(ctx)
	if err != nil {
		return nil, err
	}

	// Targeted bounded SQLite LIKE search over task_steps & task_screens for up to 4 distinct terms
	// so multi-term queries never miss hits when the first term is only in title/desc and another is in logs!
	logHitsByTask := map[string][]string{}
	maxLogTerms := min(len(terms), 4)
	if ms, ok := any(s.store).(interface {
		SearchTaskLogsMulti(ctx context.Context, terms []string, limit int) (map[string][]string, error)
	}); ok {
		if m, sErr := ms.SearchTaskLogsMulti(ctx, terms[:maxLogTerms], 240); sErr == nil && len(m) > 0 {
			logHitsByTask = m
		}
	} else if maxLogTerms == 1 {
		if m, sErr := s.store.SearchTaskLogs(ctx, terms[0], 240); sErr == nil && len(m) > 0 {
			logHitsByTask = m
		}
	} else {
		seenLogPerTask := map[string]map[string]struct{}{}
		for i := 0; i < maxLogTerms; i++ {
			hits, sErr := s.store.SearchTaskLogs(ctx, terms[i], 240)
			if sErr != nil || len(hits) == 0 {
				continue
			}
			for tid, txts := range hits {
				seen := seenLogPerTask[tid]
				if seen == nil {
					seen = make(map[string]struct{}, len(txts))
					seenLogPerTask[tid] = seen
				}
				for _, txt := range txts {
					if _, dup := seen[txt]; dup {
						continue
					}
					seen[txt] = struct{}{}
					logHitsByTask[tid] = append(logHitsByTask[tid], txt)
				}
			}
		}
	}

	// Snapshot live in-memory terminal screens so active runs are immediately searchable too
	s.mu.Lock()
	var memScreens map[string]string
	if len(s.liveScreens) > 0 {
		memScreens = make(map[string]string, len(s.liveScreens))
		for k, v := range s.liveScreens {
			if v != "" {
				memScreens[k] = v
			}
		}
	}
	s.mu.Unlock()

	fullMatches := make([]qrSearchCandidate, 0)
	partialMatches := make([]qrSearchCandidate, 0)
	termMatched := make([]bool, len(terms))

	for i := range corpus {
		it := &corpus[i]
		clear(termMatched)
		bestWeight := -1
		bestField := ""
		bestSegText := ""
		bestSegMatchedTerm := ""
		bestSegTermHits := 0
		exactPhraseMatched := false

		evalSegment := func(field string, weight int, cleanText, lower string) {
			segHits := 0
			firstTerm := ""
			for idx, term := range terms {
				if strings.Contains(lower, term) {
					termMatched[idx] = true
					segHits++
					if firstTerm == "" {
						firstTerm = term
					}
				}
			}
			if segHits == 0 {
				return
			}
			if len(terms) > 1 && strings.Contains(lower, fullQueryLower) {
				exactPhraseMatched = true
			}
			if weight > bestWeight || (weight == bestWeight && segHits > bestSegTermHits) {
				bestWeight = weight
				bestField = field
				bestSegText = cleanText
				bestSegMatchedTerm = firstTerm
				bestSegTermHits = segHits
			}
		}

		for j := range it.segments {
			seg := &it.segments[j]
			evalSegment(seg.field, seg.weight, seg.text, seg.lower)
		}
		if ms := memScreens[it.taskID]; ms != "" && ms != it.liveScreen {
			clean := qrStripANSI(ms)
			if strings.TrimSpace(clean) != "" {
				evalSegment("终端日志", 60, clean, strings.ToLower(clean))
			}
		}
		for _, logTxt := range logHitsByTask[it.taskID] {
			if strings.TrimSpace(logTxt) == "" {
				continue
			}
			clean := qrStripANSI(logTxt)
			evalSegment("终端日志", 60, clean, strings.ToLower(clean))
		}

		matchedCount := 0
		for _, ok := range termMatched {
			if ok {
				matchedCount++
			}
		}
		if matchedCount == 0 || bestWeight < 0 {
			continue
		}

		score := bestWeight
		if len(terms) > 1 {
			if matchedCount == len(terms) {
				score += 25
			} else {
				// Scale down partial match score by term coverage
				score = int(math.Round(float64(bestWeight) * float64(matchedCount) / float64(len(terms))))
			}
			if bestSegTermHits > 1 {
				score += (bestSegTermHits - 1) * 10
			}
			if exactPhraseMatched {
				score += 20
			}
		}

		snippetKeyword := bestSegMatchedTerm
		if len(terms) > 1 && strings.Contains(strings.ToLower(bestSegText), fullQueryLower) {
			snippetKeyword = fullQueryLower
		}
		snippet := qrExtractSnippet(bestSegText, snippetKeyword, 120)

		cand := qrSearchCandidate{
			matchedTermCount: matchedCount,
			updatedAt:        it.updatedAt,
			hit: domain.GlobalSearchHit{
				TaskID:      it.taskID,
				Title:       it.title,
				Status:      it.status,
				SourceLabel: it.sourceLabel,
				MatchField:  bestField,
				Snippet:     snippet,
				Score:       score,
				UpdatedAt:   it.updatedStr,
			},
		}
		if matchedCount == len(terms) {
			fullMatches = append(fullMatches, cand)
		} else {
			partialMatches = append(partialMatches, cand)
		}
	}

	pool := fullMatches
	if len(pool) == 0 && len(terms) > 1 {
		pool = partialMatches
	}

	sort.Slice(pool, func(i, j int) bool {
		if pool[i].matchedTermCount != pool[j].matchedTermCount {
			return pool[i].matchedTermCount > pool[j].matchedTermCount
		}
		if pool[i].hit.Score != pool[j].hit.Score {
			return pool[i].hit.Score > pool[j].hit.Score
		}
		if !pool[i].updatedAt.Equal(pool[j].updatedAt) {
			return pool[i].updatedAt.After(pool[j].updatedAt)
		}
		return pool[i].hit.TaskID < pool[j].hit.TaskID
	})

	if len(pool) > limit {
		pool = pool[:limit]
	}
	out := make([]domain.GlobalSearchHit, 0, len(pool))
	for _, c := range pool {
		out = append(out, c.hit)
	}
	return out, nil
}

func qrCollectSearchSegments(t domain.Task, memScreen string) []qrSearchSegment {
	segs := make([]qrSearchSegment, 0, 16)

	// 1. 标题 (100) + ExternalID (95)
	if t.Title != "" {
		segs = append(segs, qrSearchSegment{field: "标题", weight: 100, text: t.Title})
	}
	if t.ExternalID != "" {
		segs = append(segs, qrSearchSegment{field: "标题", weight: 95, text: t.ExternalID})
	}

	// 2. 改动文件 (85)
	if len(t.Files) > 0 {
		filePaths := make([]string, 0, len(t.Files))
		for _, f := range t.Files {
			if p := strings.TrimSpace(f.Path); p != "" {
				filePaths = append(filePaths, p)
			}
		}
		if len(filePaths) > 0 {
			segs = append(segs, qrSearchSegment{field: "改动文件", weight: 85, text: strings.Join(filePaths, " | ")})
		}
	}

	// 3. 来源通知 (80)
	if t.SourceUpdateMsg != "" {
		segs = append(segs, qrSearchSegment{field: "来源通知", weight: 80, text: t.SourceUpdateMsg})
	}
	for _, ev := range t.SourceEvents {
		parts := qrNonEmptyStrings(ev.Message, ev.StatusName, ev.Assignee)
		if len(parts) > 0 {
			segs = append(segs, qrSearchSegment{field: "来源通知", weight: 80, text: strings.Join(parts, " ")})
		}
	}

	// 4. 评论 (75)
	for _, c := range t.Comments {
		txt := strings.TrimSpace(c.Content)
		if c.Author != "" && txt != "" {
			txt = c.Author + ": " + txt
		} else if txt == "" {
			txt = strings.TrimSpace(c.Author)
		}
		if txt != "" {
			segs = append(segs, qrSearchSegment{field: "评论", weight: 75, text: txt})
		}
	}

	// 5. 描述 (70): Description, Fields, Summary, ExtraNotes
	if t.Description != "" {
		segs = append(segs, qrSearchSegment{field: "描述", weight: 70, text: t.Description})
	}
	if t.Summary != "" {
		segs = append(segs, qrSearchSegment{field: "描述", weight: 70, text: t.Summary})
	}
	if t.ExtraNotes != "" {
		segs = append(segs, qrSearchSegment{field: "描述", weight: 70, text: t.ExtraNotes})
	}
	for _, f := range t.Fields {
		kv := strings.TrimSpace(f.Key + ": " + f.Value)
		if kv != ":" && kv != "" {
			segs = append(segs, qrSearchSegment{field: "描述", weight: 70, text: kv})
		}
	}

	// 6. 终端日志 (60): Steps (Title/Raw/Diff) & LiveScreen
	for _, st := range t.Steps {
		parts := qrNonEmptyStrings(st.Title, st.Raw, st.Diff)
		if len(parts) > 0 {
			segs = append(segs, qrSearchSegment{field: "终端日志", weight: 60, text: strings.Join(parts, " ")})
		}
	}
	if t.LiveScreen != "" {
		segs = append(segs, qrSearchSegment{field: "终端日志", weight: 60, text: t.LiveScreen})
	}
	if memScreen != "" && memScreen != t.LiveScreen {
		segs = append(segs, qrSearchSegment{field: "终端日志", weight: 60, text: memScreen})
	}

	return segs
}

// =========================================================================
// 4. Automation Preset Template Library (#10)
// =========================================================================

// ListAutomationTemplates returns built-in ready-to-enable automation templates with valid AutomationRule configs.
func (s *Scheduler) ListAutomationTemplates() []domain.AutomationTemplate {
	morningPrompt := "今天是 {{date}}（{{weekday}}），请巡检 StarHelm 当前待办与进行中任务，重点梳理：\n" +
		"1. 已逾期或今日到期、以及高优先级任务清单；\n" +
		"2. 处于 needs_me（待我确认）或 review（待验收）的阻塞项；\n" +
		"3. 给出今天建议的执行顺序、可合并批处理的同仓库任务及风险提醒。\n" +
		"输出简洁明了的早间开工简报。"

	eodPrompt := "请扫描 StarHelm 中处于 review（待验收）与 done（已完成）状态的任务，执行 {{date}} 下班前未闭环体检：\n" +
		"1. 列出回写状态为 pending 或 failed、尚未同步远端（云效/滴答）的任务；\n" +
		"2. 检查来源为钉钉且仍有未回复沟通线程或未确认结论的任务；\n" +
		"3. 汇总仍停留在 review 未签收的交付项，并给出逐条一键收尾建议。"

	stallPrompt := "请检查 StarHelm 当前 running（运行中）与 needs_me（待我确认）任务，识别超过 15 分钟无新进展的停滞任务：\n" +
		"1. 汇总每个停滞任务的当前阶段、已等待时长和最近终端输出/检查点提问；\n" +
		"2. 判断卡点类型（权限审批、外部依赖超时、命令卡死或等待人工决策）；\n" +
		"3. 给出最直接的解除阻塞建议动作。如当前无停滞任务，简短报告运行健康即可。"

	weeklyPrompt := "请汇总本周（{{week_range}}）StarHelm 已完成的任务与交付记录，生成可直接用于周报和周会汇报的素材：\n" +
		"1. 按项目/仓库归类本周已完成的核心事项与业务价值结果；\n" +
		"2. 提炼主要改动模块、重点缺陷修复及返工复盘要点；\n" +
		"3. 列出当前仍在推进中的重点任务及下周计划建议，避免冗余编号与技术流水账。"

	// Pick an actually available station for built-in automation templates instead of hardcoding Orca.
	defaultStation := domain.StationCloudAI
	s.mu.Lock()
	for _, st := range s.stations {
		if st.Ready {
			defaultStation = st.ID
			break
		}
	}
	s.mu.Unlock()
	if cfg, cErr := s.store.LoadSettings(context.Background()); cErr == nil && !cfg.EffectiveFeatures().CLIStations {
		defaultStation = domain.StationCloudAI
	}

	return []domain.AutomationTemplate{
		{
			ID:           "tpl_morning_brief",
			Name:         "早间开工简报",
			Category:     "日常巡检",
			Description:  "工作日早上 09:30 自动梳理逾期、高优及等待确认的任务，给出今日推荐执行顺序。",
			TriggerType:  "cron",
			CronExpr:     "30 9 * * 1-5",
			Prompt:       morningPrompt,
			CallbackHint: "建议开启桌面通知或绑定钉钉推送，到工位即可看到今日优先队列。",
			Rule: domain.AutomationRule{
				Name:        "早间开工简报",
				Description: "工作日 09:30 汇总逾期、高优及待确认任务并推荐今日执行顺序",
				Enabled:     true,
				Trigger: domain.AutomationTrigger{
					Kind:     "cron",
					CronExpr: "30 9 * * 1-5",
				},
				Prompt:         morningPrompt,
				StationID:      defaultStation,
				IsCodeTask:     false,
				PermissionMode: domain.PermReadOnly,
				AutoAccept:     true,
				Callbacks: []domain.AutomationCallback{
					{
						Kind:     "notify",
						Enabled:  true,
						OnStatus: "all",
					},
				},
			},
		},
		{
			ID:           "tpl_eod_closure",
			Name:         "下班前未闭环体检",
			Category:     "交付闭环",
			Description:  "工作日 18:00 扫描待验收与已完成任务，排查待回写、回写失败和未回复的钉钉沟通线程。",
			TriggerType:  "cron",
			CronExpr:     "0 18 * * 1-5",
			Prompt:       eodPrompt,
			CallbackHint: "推荐配合桌面提醒或钉钉私信，确保每日交付状态与沟通线程闭环。",
			Rule: domain.AutomationRule{
				Name:        "下班前未闭环体检",
				Description: "工作日 18:00 扫描未回写、待验收及未回复钉钉线程的任务",
				Enabled:     true,
				Trigger: domain.AutomationTrigger{
					Kind:     "cron",
					CronExpr: "0 18 * * 1-5",
				},
				Prompt:         eodPrompt,
				StationID:      defaultStation,
				IsCodeTask:     false,
				PermissionMode: domain.PermReadOnly,
				AutoAccept:     true,
				Callbacks: []domain.AutomationCallback{
					{
						Kind:     "notify",
						Enabled:  true,
						OnStatus: "all",
					},
				},
			},
		},
		{
			ID:           "tpl_stall_watchdog",
			Name:         "任务停滞看门狗",
			Category:     "运行守护",
			Description:  "每 15 分钟巡检运行中与待我确认任务，捕获超过 15 分钟无进展的卡点并总结终端阻塞原因。",
			TriggerType:  "interval",
			IntervalMin:  15,
			Prompt:       stallPrompt,
			CallbackHint: "开启桌面通知后，卡在审批或命令等待时可第一时间介入处理。",
			Rule: domain.AutomationRule{
				Name:        "任务停滞看门狗",
				Description: "每 15 分钟检查停滞超过 15 分钟的运行中/待确认任务并总结阻塞点",
				Enabled:     true,
				Trigger: domain.AutomationTrigger{
					Kind:            "interval",
					IntervalMinutes: 15,
				},
				Prompt:         stallPrompt,
				StationID:      defaultStation,
				IsCodeTask:     false,
				PermissionMode: domain.PermReadOnly,
				AutoAccept:     true,
				SkipIfRunning:  true,
				Callbacks: []domain.AutomationCallback{
					{
						Kind:     "notify",
						Enabled:  true,
						OnStatus: "all",
					},
				},
			},
		},
		{
			ID:           "tpl_weekly_digest",
			Name:         "每周周报素材汇总",
			Category:     "复盘汇报",
			Description:  "每周五 17:00 自动归集本周已完成交付、变动模块与关键成果，生成可直接复用的周报素材。",
			TriggerType:  "cron",
			CronExpr:     "0 17 * * 5",
			Prompt:       weeklyPrompt,
			CallbackHint: "适合绑定钉钉推送或桌面通知，周五快速完成周报与周会汇总。",
			Rule: domain.AutomationRule{
				Name:        "每周周报素材汇总",
				Description: "每周五 17:00 汇总本周已完成任务、改动模块与关键成果",
				Enabled:     true,
				Trigger: domain.AutomationTrigger{
					Kind:     "cron",
					CronExpr: "0 17 * * 5",
				},
				Prompt:         weeklyPrompt,
				StationID:      defaultStation,
				IsCodeTask:     false,
				PermissionMode: domain.PermReadOnly,
				AutoAccept:     true,
				Callbacks: []domain.AutomationCallback{
					{
						Kind:     "notify",
						Enabled:  true,
						OnStatus: "all",
					},
				},
			},
		},
	}
}

// =========================================================================
// Package-private helpers (all prefixed with `qr` for zero collisions)
// =========================================================================

func (s *Scheduler) qrLoadLessonsLocked(ctx context.Context) ([]domain.QualityLesson, error) {
	raw, err := s.store.GetKV(ctx, qrLessonsKVKey)
	if err != nil {
		return nil, err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []domain.QualityLesson{}, nil
	}
	var lessons []domain.QualityLesson
	if err := json.Unmarshal([]byte(raw), &lessons); err != nil {
		return nil, fmt.Errorf("quality lessons json corrupted: %w", err)
	}
	if lessons == nil {
		lessons = []domain.QualityLesson{}
	}
	qrSortLessons(lessons)
	return lessons, nil
}

func qrFilterActiveLessons(lessons []domain.QualityLesson) []domain.QualityLesson {
	if len(lessons) == 0 {
		return []domain.QualityLesson{}
	}
	out := make([]domain.QualityLesson, 0, len(lessons))
	for _, l := range lessons {
		if l.DeletedAt != nil {
			continue
		}
		out = append(out, l)
	}
	return out
}

const qrLessonTombstoneMaxAge = 30 * 24 * time.Hour

func (s *Scheduler) qrSaveLessonsLocked(ctx context.Context, lessons []domain.QualityLesson) error {
	now := time.Now().UTC()
	pruned := make([]domain.QualityLesson, 0, len(lessons))
	for _, l := range lessons {
		if l.DeletedAt != nil && now.Sub(*l.DeletedAt) > qrLessonTombstoneMaxAge {
			continue
		}
		pruned = append(pruned, l)
	}
	b, err := json.Marshal(pruned)
	if err != nil {
		return err
	}
	return s.store.SetKV(ctx, qrLessonsKVKey, string(b))
}

func qrSortLessons(lessons []domain.QualityLesson) {
	sort.Slice(lessons, func(i, j int) bool {
		if lessons[i].EvidenceCount != lessons[j].EvidenceCount {
			return lessons[i].EvidenceCount > lessons[j].EvidenceCount
		}
		if !lessons[i].UpdatedAt.Equal(lessons[j].UpdatedAt) {
			return lessons[i].UpdatedAt.After(lessons[j].UpdatedAt)
		}
		return lessons[i].ID < lessons[j].ID
	})
}

func qrNewLessonID(now time.Time, existing map[string]bool) string {
	base := now.UnixNano()
	for i := 0; i < 1000; i++ {
		seq := qrLessonIDSeq.Add(1)
		cand := fmt.Sprintf("ql_%d", base+seq)
		if !existing[cand] {
			return cand
		}
	}
	return fmt.Sprintf("ql_%d", time.Now().UnixNano())
}

func qrNormalizeKey(project, title string) string {
	return strings.ToLower(strings.TrimSpace(project)) + "||" + strings.ToLower(strings.TrimSpace(title))
}

func qrNormalizeRepo(repo string) string {
	r := strings.TrimSpace(repo)
	if r == "" {
		return ""
	}
	if idx := strings.Index(r, " / "); idx > 0 {
		r = strings.TrimSpace(r[:idx])
	}
	r = strings.ReplaceAll(r, "\\", "/")
	r = strings.TrimRight(r, "/")
	if slash := strings.LastIndexByte(r, '/'); slash >= 0 && slash+1 < len(r) {
		r = r[slash+1:]
	}
	return strings.ToLower(strings.TrimSpace(r))
}

func qrRepoCandidates(repoPath, repoLabel string) []string {
	raw := []string{
		strings.ToLower(strings.TrimSpace(repoPath)),
		strings.ToLower(strings.TrimSpace(repoLabel)),
		qrNormalizeRepo(repoPath),
		qrNormalizeRepo(repoLabel),
	}
	return qrDedupStrings(raw)
}

func qrNonEmptyLower(vals ...string) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		s := strings.ToLower(strings.TrimSpace(v))
		if s != "" {
			out = append(out, s)
		}
	}
	return qrDedupStrings(out)
}

func qrNonEmptyStrings(vals ...string) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func qrFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func qrDedupStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" || seen[it] {
			continue
		}
		seen[it] = true
		out = append(out, it)
	}
	return out
}

func qrTaskProject(t domain.Task) string {
	return qrFirstNonEmpty(t.SourceProject, t.SourceChannel)
}

func qrTaskRepo(t domain.Task) string {
	if r := strings.TrimSpace(t.RepoLabel); r != "" {
		if idx := strings.Index(r, " / "); idx > 0 {
			return strings.TrimSpace(r[:idx])
		}
		return r
	}
	if p := strings.TrimSpace(t.RepoPath); p != "" {
		norm := strings.ReplaceAll(p, "\\", "/")
		norm = strings.TrimRight(norm, "/")
		if slash := strings.LastIndexByte(norm, '/'); slash >= 0 && slash+1 < len(norm) {
			return norm[slash+1:]
		}
		return norm
	}
	return ""
}

func qrLessonKeywords(title string) []string {
	lower := strings.ToLower(strings.TrimSpace(title))
	if lower == "" {
		return nil
	}
	var kws []string
	for _, pat := range qrReworkPatterns {
		for _, kw := range pat.keywords {
			if strings.Contains(lower, kw) {
				kws = append(kws, kw)
			}
		}
	}
	return qrDedupStrings(kws)
}

func qrExtractReworkSignals(t domain.Task) (int, []string, time.Time, bool) {
	count := t.ReworkCount
	if len(t.ReworkHistory) > count {
		count = len(t.ReworkHistory)
	}
	var reasons []string
	var latest time.Time
	for _, r := range t.ReworkHistory {
		if msg := strings.TrimSpace(r.Reason); msg != "" {
			reasons = append(reasons, msg)
		}
		if !r.HappenedAt.IsZero() && r.HappenedAt.After(latest) {
			latest = r.HappenedAt
		}
	}
	hasReopen := false
	for _, ev := range t.SourceEvents {
		if strings.EqualFold(strings.TrimSpace(ev.Kind), "reopened") {
			hasReopen = true
			if msg := strings.TrimSpace(ev.Message); msg != "" {
				reasons = append(reasons, msg)
			}
			if !ev.CreatedAt.IsZero() && ev.CreatedAt.After(latest) {
				latest = ev.CreatedAt
			}
		}
	}
	if latest.IsZero() {
		latest = qrActivityTime(t)
	}
	return count, qrDedupStrings(reasons), latest, hasReopen
}

func qrDeliveredTime(t domain.Task) time.Time {
	if t.CompletedAt != nil && !t.CompletedAt.IsZero() {
		return *t.CompletedAt
	}
	if !t.UpdatedAt.IsZero() {
		return t.UpdatedAt
	}
	return t.CreatedAt
}

func qrLatestReworkInfo(t domain.Task) (time.Time, string) {
	var latest time.Time
	latestReason := ""
	for _, r := range t.ReworkHistory {
		if !r.HappenedAt.IsZero() && (latest.IsZero() || r.HappenedAt.After(latest)) {
			latest = r.HappenedAt
			if msg := strings.TrimSpace(r.Reason); msg != "" {
				latestReason = msg
			}
		} else if latestReason == "" && strings.TrimSpace(r.Reason) != "" {
			latestReason = strings.TrimSpace(r.Reason)
		}
	}
	if latest.IsZero() {
		latest = qrActivityTime(t)
	}
	if latestReason == "" {
		latestReason = qrFirstNonEmpty(t.SourceUpdateMsg, "返工重做")
	}
	return latest, latestReason
}

func qrActivityTime(t domain.Task) time.Time {
	if !t.UpdatedAt.IsZero() {
		return t.UpdatedAt
	}
	if t.CompletedAt != nil && !t.CompletedAt.IsZero() {
		return *t.CompletedAt
	}
	return t.CreatedAt
}

func qrRound1(v float64) float64 {
	return math.Round(v*10.0) / 10.0
}

func qrStripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	return qrANSIRegex.ReplaceAllString(s, "")
}

func qrCollapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func qrTruncateRunes(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes || maxRunes <= 0 {
		return string(r)
	}
	return string(r[:maxRunes]) + "..."
}

func qrExtractSnippet(text, keyword string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 120
	}
	clean := qrCollapseWhitespace(qrStripANSI(text))
	if clean == "" {
		return ""
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}

	kwRunes := []rune(strings.ToLower(strings.TrimSpace(keyword)))
	lowerRunes := []rune(strings.ToLower(clean))

	matchPos := -1
	if len(kwRunes) > 0 && len(kwRunes) <= len(lowerRunes) {
		for i := 0; i <= len(lowerRunes)-len(kwRunes); i++ {
			ok := true
			for j := 0; j < len(kwRunes); j++ {
				if lowerRunes[i+j] != kwRunes[j] {
					ok = false
					break
				}
			}
			if ok {
				matchPos = i
				break
			}
		}
	}

	if matchPos < 0 {
		return string(runes[:maxRunes]) + "..."
	}

	half := (maxRunes - len(kwRunes)) / 2
	if half < 0 {
		half = 0
	}
	start := matchPos - half
	if start < 0 {
		start = 0
	}
	end := start + maxRunes
	if end > len(runes) {
		end = len(runes)
		start = end - maxRunes
		if start < 0 {
			start = 0
		}
	}

	var sb strings.Builder
	if start > 0 {
		sb.WriteString("...")
	}
	sb.WriteString(string(runes[start:end]))
	if end < len(runes) {
		sb.WriteString("...")
	}
	return sb.String()
}
