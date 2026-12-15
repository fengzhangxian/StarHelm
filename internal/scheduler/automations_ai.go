package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

var (
	autoAIWeekdayMap = []struct {
		token string
		day   int
	}{
		{"周日", 0}, {"星期日", 0}, {"星期天", 0}, {"礼拜日", 0}, {"礼拜天", 0},
		{"周一", 1}, {"星期一", 1}, {"礼拜一", 1},
		{"周二", 2}, {"星期二", 2}, {"礼拜二", 2},
		{"周三", 3}, {"星期三", 3}, {"礼拜三", 3},
		{"周四", 4}, {"星期四", 4}, {"礼拜四", 4},
		{"周五", 5}, {"星期五", 5}, {"礼拜五", 5},
		{"周六", 6}, {"星期六", 6}, {"礼拜六", 6},
	}
	autoAIIntervalMinRe  = regexp.MustCompile(`每\s*(\d{1,4})\s*分钟`)
	autoAIIntervalHourRe = regexp.MustCompile(`每\s*(\d{1,2})\s*(?:个)?小时`)
	autoAIHourRangeRe    = regexp.MustCompile(`(?:(\d{1,2})(?::(\d{2}))\s*(?:点|时)?|(\d{1,2})\s*(?:点|时))\s*(?:到|至|-|~|—)\s*(\d{1,2})(?::(\d{2}))?\s*(?:点|时)?`)
	autoAITimeClockRe    = regexp.MustCompile(`(?:(?:早上|上午|中午|下午|晚上|晚|早)\s*)?(\d{1,2})\s*(?:[:：]\s*(\d{1,2})|点(?:\s*(半|\d{1,2}\s*分?))?)`)
	autoAIRetainRunsRe   = regexp.MustCompile(`(?:最多|只|仅)?保留(?:最近)?\s*(\d{1,4})\s*条`)
	autoAIRetainDaysRe   = regexp.MustCompile(`(?:最多|只|仅)?保留(?:最近)?\s*(\d{1,4})\s*天`)
	autoAICronExprRe     = regexp.MustCompile(`(?m)(?:^|[\s"'` + "`" + `(:：])((?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?(?:,(?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?)*\s+(?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?(?:,(?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?)*\s+(?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?(?:,(?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?)*\s+(?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?(?:,(?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?)*\s+(?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?(?:,(?:\*|\d{1,2}(?:-\d{1,2})?)(?:/\d{1,2})?)*)(?:$|[\s"'` + "`" + `)，。;；])`)
)

type draftCancelEntry struct {
	cancel context.CancelFunc
}

// CancelAutomationDraft cancels an in-flight AI automation draft request by requestId.
func (s *Scheduler) CancelAutomationDraft(requestID string) bool {
	id := strings.TrimSpace(requestID)
	if id == "" {
		return false
	}
	if v, ok := s.autoDraftCancels.LoadAndDelete(id); ok {
		if entry, ok2 := v.(*draftCancelEntry); ok2 && entry != nil && entry.cancel != nil {
			entry.cancel()
			return true
		}
	}
	return false
}

// GenerateAutomationDraft creates or refines a complete AutomationRule draft from natural language.
// It uses the configured Helper AI engine (falling back to local rule parsing if AI is unavailable/errors),
// validates/sanitizes every field, and computes a live next-run preview hint.
func (s *Scheduler) GenerateAutomationDraft(ctx context.Context, req domain.AutomationDraftRequest) (domain.AutomationDraftResult, error) {
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		return domain.AutomationDraftResult{}, errors.New("请输入自动化任务描述")
	}

	reqID := strings.TrimSpace(req.RequestID)
	runCtx, runCancel := context.WithCancel(ctx)
	if reqID != "" {
		entry := &draftCancelEntry{cancel: runCancel}
		if prev, loaded := s.autoDraftCancels.Swap(reqID, entry); loaded {
			if prevEntry, ok := prev.(*draftCancelEntry); ok && prevEntry != nil && prevEntry.cancel != nil {
				prevEntry.cancel()
			}
		}
		defer func() {
			// CompareAndDelete guarantees an older cancelled call never erases a newer call's cancel entry.
			s.autoDraftCancels.CompareAndDelete(reqID, entry)
			runCancel()
		}()
	} else {
		defer runCancel()
	}

	cfg, _ := s.store.LoadSettings(runCtx)
	stations := s.intelSnapshotStations()

	var aiErr error
	if intelHasReadyAI(cfg, stations) {
		prompt := buildAutomationDraftPrompt(req, cfg, stations, time.Now())
		preferred := strings.TrimSpace(req.PreferredEngine)
		strict := preferred != "" && !strings.EqualFold(preferred, "auto")
		if preferred == "" {
			preferred = pickAutoHelperEngine(cfg, stations)
		}
		// Never impose an artificial timeout cap; run until completion or explicit user Stop (`CancelAutomationDraft`).
		raw, engine, err := sources.RunUnifiedHelperAI(runCtx, cfg, stations, sources.HelperAIOptions{
			PreferredEngine:  preferred,
			StrictEngine:     strict,
			SystemPrompt:     "你是星舵（StarHelm）自动化规则配置助手。你必须只输出一个合法 JSON 对象，禁止输出任何 Markdown 围栏之外的解释文字。",
			UserPrompt:       prompt,
			Temperature:      0.2,
			NoTimeout:        true,
			BackgroundBudget: false,
		})
		if runCtx.Err() != nil {
			return domain.AutomationDraftResult{}, errors.New("已取消 AI 生成")
		}
		if err == nil && strings.TrimSpace(raw) != "" {
			if parsed, summary, ok := parseAutomationDraftJSON(raw); ok {
				rule := sanitizeAutomationDraft(parsed, req.CurrentDraft, cfg, stations)
				if strings.TrimSpace(summary) == "" {
					if req.CurrentDraft != nil {
						summary = "已根据补充描述更新自动化规则草稿。"
					} else {
						summary = "已根据描述生成自动化规则草稿。"
					}
				}
				return domain.AutomationDraftResult{
					Rule:        rule,
					Summary:     summary,
					Engine:      engine,
					NextRunHint: formatAutoNextRunHint(rule),
				}, nil
			}
			aiErr = errors.New("AI 返回内容不是有效规则 JSON")
		} else {
			aiErr = err
		}
	}

	if runCtx.Err() != nil {
		return domain.AutomationDraftResult{}, errors.New("已取消 AI 生成")
	}

	rule, summary := heuristicAutomationDraft(req, cfg, stations)
	errDetail := ""
	if aiErr != nil {
		errDetail = aiErr.Error()
	}
	return domain.AutomationDraftResult{
		Rule:        rule,
		Summary:     summary,
		Engine:      "本地规则解析",
		Fallback:    true,
		ErrorDetail: errDetail,
		NextRunHint: formatAutoNextRunHint(rule),
	}, nil
}

func pickAutoHelperEngine(cfg domain.AppSettings, stations []domain.StationProbe) string {
	if _, ok := cfg.EffectiveCloudAgentConfig(); ok {
		return string(domain.StationCloudAI)
	}
	if p := strings.TrimSpace(cfg.PolishAgentStation); p != "" {
		return p
	}
	ready := map[domain.StationID]bool{}
	for _, st := range stations {
		if st.Ready {
			ready[st.ID] = true
		}
	}
	for _, pref := range []domain.StationID{domain.StationAgy, domain.StationClaude, domain.StationCodex, domain.StationCursor} {
		if ready[pref] {
			return string(pref)
		}
	}
	return intelPreferredEngine(cfg)
}

func buildAutomationDraftPrompt(req domain.AutomationDraftRequest, cfg domain.AppSettings, stations []domain.StationProbe, now time.Time) string {
	var b strings.Builder
	wNames := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	b.WriteString(fmt.Sprintf("当前本地时间：%s %s\n\n", now.Local().Format("2006-01-02 15:04"), wNames[int(now.Local().Weekday())]))

	b.WriteString("## 本机可用工位与模型\n")
	stationLines := 0
	for _, st := range stations {
		if st.IsCustom || !st.Ready {
			continue
		}
		stationLines++
		line := fmt.Sprintf("- stationId=%q (%s)", st.ID, st.Name)
		if len(st.AvailableModels) > 0 {
			capModels := st.AvailableModels
			if len(capModels) > 8 {
				capModels = capModels[:8]
			}
			line += fmt.Sprintf(" 可选模型=%v", capModels)
		}
		if len(st.SubAgents) > 0 {
			var subIDs []string
			for _, sa := range st.SubAgents {
				subIDs = append(subIDs, sa.ID)
			}
			line += fmt.Sprintf(" 子智能体=%v", subIDs)
		}
		b.WriteString(line + "\n")
	}
	for _, ca := range cfg.CustomAgents {
		if ca.Enabled {
			stationLines++
			b.WriteString(fmt.Sprintf("- stationId=%q (自定义:%s 模型=%q)\n", "custom:"+ca.ID, ca.Name, ca.Model))
		}
	}
	if stationLines == 0 {
		b.WriteString("- stationId=\"orca\" (Orca)\n")
	}

	b.WriteString("\n## 本地已配置仓库\n")
	if len(cfg.Repos) == 0 && strings.TrimSpace(cfg.DefaultWorkspace) == "" {
		b.WriteString("（暂无配置仓库，非代码任务可将 repoPath 留空且 isCodeTask=false）\n")
	} else {
		for _, r := range cfg.Repos {
			if strings.TrimSpace(r.Path) != "" {
				b.WriteString(fmt.Sprintf("- name=%q path=%q\n", r.Name, r.Path))
			}
		}
		if strings.TrimSpace(cfg.DefaultWorkspace) != "" {
			b.WriteString(fmt.Sprintf("- 默认工作区=%q\n", cfg.DefaultWorkspace))
		}
	}

	if len(cfg.DingTalkWatchGroups) > 0 {
		b.WriteString("\n## 常用钉钉群名称\n")
		for _, g := range cfg.DingTalkWatchGroups {
			if strings.TrimSpace(g) != "" {
				b.WriteString("- " + strings.TrimSpace(g) + "\n")
			}
		}
	}

	b.WriteString(`
## 可用提示词模板变量
执行时系统会自动替换：{{date}}（今天 YYYY-MM-DD）、{{time}}（当前时间 HH:MM）、{{weekday}}（星期几）、{{week_range}}（本周范围）、{{repo}}（仓库名）、{{repo_path}}（仓库绝对路径）、{{rule_name}}（规则名）。

## 字段约束
- trigger.kind 仅限："cron" | "interval" | "daily" | "weekly" | "manual" | "event"
  - cron: 5 段标准表达式 "分 时 日 月 周"（如工作日 9-21 点每 30 分钟为 "*/30 9-21 * * 1-5"）
  - interval: intervalMinutes >= 1
  - daily: timeOfDay 为 "HH:MM"
  - weekly: timeOfDay 为 "HH:MM"，weekdays 为 0..6 数组（0=周日, 1=周一..6=周六）
  - event: eventKind 仅限 "task_completed" | "task_failed"
- permissionMode 仅限："readonly" | "editable" | "autonomous_local"
- callbacks 中 kind 仅限："notify" | "dingtalk" | "webhook" | "create_task"，onStatus 仅限："all" | "completed" | "failed"，dingTalkMode 仅限："group" | "dm"
- maxRetainRuns: 0 表示不限，1..1000；maxRetainDays: 0 表示不限，1..3650
- prompt 需写成清晰、可执行、结构化的 Markdown（分段/要点明确目标、执行步骤、边界保护与输出格式），不要写空泛套话。
`)

	if req.CurrentDraft != nil {
		draftJSON, _ := json.MarshalIndent(req.CurrentDraft, "", "  ")
		b.WriteString("\n## 当前规则草稿（包含用户可能刚手动修改的字段，必须保留未提及变更的字段，特别是 id）\n```json\n")
		b.WriteString(string(draftJSON))
		b.WriteString("\n```\n")
	}

	if len(req.History) > 0 {
		b.WriteString("\n## 此前轮次的用户需求\n")
		for i, h := range req.History {
			h = strings.TrimSpace(h)
			if h != "" {
				b.WriteString(fmt.Sprintf("%d. %s\n", i+1, h))
			}
		}
	}

	if req.CurrentDraft != nil {
		b.WriteString("\n## 本次补充修改要求\n")
	} else {
		b.WriteString("\n## 用户自动化需求描述\n")
	}
	b.WriteString(strings.TrimSpace(req.Description))
	b.WriteString(`

## 输出要求
只返回一个严格合法的 JSON 对象，结构如下（不要包含注释或额外说明）：
{
  "summary": "用1-2句简洁自然中文说明生成了什么规则或做了哪些调整",
  "rule": {
    "name": "简明规则名称",
    "description": "一句话说明用途",
    "enabled": true,
    "trigger": {
      "kind": "cron",
      "cronExpr": "0 9 * * 1-5",
      "intervalMinutes": 60,
      "timeOfDay": "09:00",
      "weekdays": [1,2,3,4,5],
      "eventKind": "task_completed"
    },
    "prompt": "结构化 Markdown 执行提示词",
    "stationId": "从本机可用工位中选择",
    "subAgent": "",
    "model": "",
    "effort": "",
    "repoPath": "",
    "isCodeTask": false,
    "permissionMode": "editable",
    "autoAccept": true,
    "skipIfRunning": true,
    "maxRetainRuns": 0,
    "maxRetainDays": 0,
    "callbacks": []
  }
}`)
	return b.String()
}

func parseAutomationDraftJSON(raw string) (domain.AutomationRule, string, bool) {
	tryParse := func(candidate string) (domain.AutomationRule, string, bool) {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			return domain.AutomationRule{}, "", false
		}
		var wrapped struct {
			Summary string                 `json:"summary"`
			Rule    *domain.AutomationRule `json:"rule"`
		}
		if err := json.Unmarshal([]byte(candidate), &wrapped); err == nil && wrapped.Rule != nil {
			if strings.TrimSpace(wrapped.Rule.Name) != "" || strings.TrimSpace(wrapped.Rule.Prompt) != "" {
				return *wrapped.Rule, strings.TrimSpace(wrapped.Summary), true
			}
		}
		var direct domain.AutomationRule
		if err := json.Unmarshal([]byte(candidate), &direct); err == nil {
			if strings.TrimSpace(direct.Name) != "" || strings.TrimSpace(direct.Prompt) != "" {
				return direct, "", true
			}
		}
		return domain.AutomationRule{}, "", false
	}

	cleaned := strings.TrimSpace(raw)
	// 1. Prefer explicit ```json ... ``` fenced block using LastIndex for the closing fence so
	// Markdown code blocks inside rule.prompt never truncate the outer JSON object!
	if fenceStart := strings.Index(cleaned, "```"); fenceStart >= 0 {
		rest := cleaned[fenceStart+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if fenceEnd := strings.LastIndex(rest, "```"); fenceEnd >= 0 {
			if r, s, ok := tryParse(rest[:fenceEnd]); ok {
				return r, s, true
			}
		}
	}
	// 2. Fallback to outermost { ... } slice
	if idx := strings.Index(cleaned, "{"); idx >= 0 {
		cleaned = cleaned[idx:]
	}
	if idx := strings.LastIndex(cleaned, "}"); idx >= 0 {
		cleaned = cleaned[:idx+1]
	}
	return tryParse(cleaned)
}

func sanitizeAutomationDraft(cand domain.AutomationRule, current *domain.AutomationRule, cfg domain.AppSettings, stations []domain.StationProbe) domain.AutomationRule {
	out := cand

	// Preserve existing saved rule identity and runtime stats if refining an existing rule.
	if current != nil && strings.TrimSpace(current.ID) != "" {
		out.ID = current.ID
		out.CreatedAt = current.CreatedAt
		out.LastRunAt = current.LastRunAt
		out.LastStatus = current.LastStatus
		out.RunCount = current.RunCount
	} else {
		out.ID = ""
	}

	out.Name = strings.TrimSpace(out.Name)
	if out.Name == "" && current != nil {
		out.Name = strings.TrimSpace(current.Name)
	}
	if out.Name == "" {
		out.Name = "AI 生成的自动化规则"
	}
	out.Description = strings.TrimSpace(out.Description)
	out.Prompt = strings.TrimSpace(out.Prompt)
	if out.Prompt == "" && current != nil {
		out.Prompt = strings.TrimSpace(current.Prompt)
	}

	// Validate & normalize trigger so the draft is ALWAYS immediately saveable.
	out.Trigger.Kind = strings.ToLower(strings.TrimSpace(out.Trigger.Kind))
	switch out.Trigger.Kind {
	case "cron", "interval", "daily", "weekly", "manual", "event":
	default:
		if current != nil && strings.TrimSpace(current.Trigger.Kind) != "" {
			out.Trigger = current.Trigger
		} else {
			out.Trigger.Kind = "cron"
		}
	}
	out.Trigger.CronExpr = strings.TrimSpace(out.Trigger.CronExpr)
	out.Trigger.TimeOfDay = strings.TrimSpace(out.Trigger.TimeOfDay)
	out.Trigger.EventKind = strings.ToLower(strings.TrimSpace(out.Trigger.EventKind))
	if out.Trigger.IntervalMinutes <= 0 {
		out.Trigger.IntervalMinutes = 60
	}
	if out.Trigger.TimeOfDay == "" {
		out.Trigger.TimeOfDay = "09:00"
	}
	if len(out.Trigger.Weekdays) == 0 {
		out.Trigger.Weekdays = []int{1, 2, 3, 4, 5}
	} else {
		seen := map[int]bool{}
		var wds []int
		for _, w := range out.Trigger.Weekdays {
			if w == 7 {
				w = 0
			}
			if w >= 0 && w <= 6 && !seen[w] {
				seen[w] = true
				wds = append(wds, w)
			}
		}
		if len(wds) == 0 {
			wds = []int{1, 2, 3, 4, 5}
		}
		out.Trigger.Weekdays = wds
	}
	if out.Trigger.Kind == "event" && out.Trigger.EventKind != "task_failed" {
		out.Trigger.EventKind = "task_completed"
	}
	// Verify trigger compiles cleanly with ComputeNextAutomationRun; repair invalid values.
	probeRule := out
	probeRule.Enabled = true
	if _, err := ComputeNextAutomationRun(probeRule, time.Now()); err != nil {
		switch out.Trigger.Kind {
		case "cron":
			if current != nil && current.Trigger.Kind == "cron" && strings.TrimSpace(current.Trigger.CronExpr) != "" {
				if _, cErr := NextCronTime(current.Trigger.CronExpr, time.Now()); cErr == nil {
					out.Trigger.CronExpr = current.Trigger.CronExpr
				} else {
					out.Trigger.CronExpr = "0 9 * * 1-5"
				}
			} else {
				out.Trigger.CronExpr = "0 9 * * 1-5"
			}
		case "daily", "weekly":
			out.Trigger.TimeOfDay = "09:00"
		case "interval":
			out.Trigger.IntervalMinutes = 60
		}
	}

	// Validate stationId against known stations & custom agents.
	out.StationID = resolveValidAutoStation(out.StationID, current, cfg, stations)
	out.SubAgent = strings.TrimSpace(out.SubAgent)
	out.Model = strings.TrimSpace(out.Model)
	// Clear incompatible SubAgent when switched away from host stations (Orca/T3Code).
	if out.StationID != domain.StationOrca && out.StationID != domain.StationT3Code {
		out.SubAgent = ""
	}
	// Clear stale Model if StationID changed compared to current and AI copied old model verbatim.
	if current != nil && current.StationID != "" && current.StationID != out.StationID && out.Model == strings.TrimSpace(current.Model) {
		out.Model = ""
	}
	out.Effort = strings.ToLower(strings.TrimSpace(out.Effort))
	switch out.Effort {
	case "", "low", "medium", "high", "xhigh", "max":
	default:
		out.Effort = ""
	}

	// Match repoPath to configured repo if fuzzy name was returned, preserving an explicitly set custom current.RepoPath.
	out.RepoPath = resolveAutoRepoPath(out.RepoPath, current, cfg)
	if out.RepoPath == "" {
		out.IsCodeTask = false
	}
	if strings.TrimSpace(out.Sandbox) == "" && current != nil && strings.TrimSpace(current.Sandbox) != "" {
		out.Sandbox = strings.TrimSpace(current.Sandbox)
	}

	switch out.PermissionMode {
	case domain.PermReadOnly, domain.PermEditable, domain.PermAutonomousLocal:
	default:
		if current != nil && current.PermissionMode != "" {
			out.PermissionMode = current.PermissionMode
		} else {
			out.PermissionMode = domain.PermAutonomousLocal
		}
	}

	if out.MaxRetainRuns < 0 {
		out.MaxRetainRuns = 0
	}
	if out.MaxRetainRuns > 1000 {
		out.MaxRetainRuns = 1000
	}
	if out.MaxRetainDays < 0 {
		out.MaxRetainDays = 0
	}
	if out.MaxRetainDays > 3650 {
		out.MaxRetainDays = 3650
	}

	var cleanCBs []domain.AutomationCallback
	for _, cb := range out.Callbacks {
		cb.Kind = strings.ToLower(strings.TrimSpace(cb.Kind))
		switch cb.Kind {
		case "notify", "dingtalk", "webhook", "create_task":
		default:
			continue
		}
		if strings.TrimSpace(cb.ID) == "" {
			cb.ID = "cb_" + uuid.NewString()[:6]
		}
		cb.OnStatus = strings.ToLower(strings.TrimSpace(cb.OnStatus))
		switch cb.OnStatus {
		case "all", "completed", "failed":
		default:
			cb.OnStatus = "all"
		}
		if cb.Kind == "dingtalk" {
			cb.DingTalkMode = strings.ToLower(strings.TrimSpace(cb.DingTalkMode))
			if cb.DingTalkMode != "dm" {
				cb.DingTalkMode = "group"
			}
			cb.DingTalkTarget = strings.TrimSpace(cb.DingTalkTarget)
		}
		cleanCBs = append(cleanCBs, cb)
	}
	out.Callbacks = cleanCBs
	return out
}

func resolveValidAutoStation(cand domain.StationID, current *domain.AutomationRule, cfg domain.AppSettings, stations []domain.StationProbe) domain.StationID {
	raw := strings.TrimSpace(string(cand))
	low := strings.ToLower(raw)
	// Map common aliases returned by LLMs.
	switch low {
	case "antigravity", "agy":
		raw = string(domain.StationAgy)
	case "claude", "claude-code", "claudecode":
		raw = string(domain.StationClaude)
	case "codex":
		raw = string(domain.StationCodex)
	case "orca":
		raw = string(domain.StationOrca)
	case "t3", "t3code":
		raw = string(domain.StationT3Code)
	case "cursor":
		raw = string(domain.StationCursor)
	case "cloud", "cloud_ai":
		raw = string(domain.StationCloudAI)
	}
	if raw != "" {
		for _, st := range stations {
			if strings.EqualFold(string(st.ID), raw) {
				return st.ID
			}
		}
		if strings.HasPrefix(raw, "custom:") {
			cid := strings.TrimPrefix(raw, "custom:")
			for _, ca := range cfg.CustomAgents {
				if ca.Enabled && ca.ID == cid {
					return domain.StationID(raw)
				}
			}
		}
	}
	if current != nil && strings.TrimSpace(string(current.StationID)) != "" {
		return current.StationID
	}
	for _, pref := range []domain.StationID{domain.StationAgy, domain.StationOrca, domain.StationClaude, domain.StationCodex, domain.StationCloudAI} {
		for _, st := range stations {
			if st.ID == pref && st.Ready {
				return st.ID
			}
		}
	}
	for _, st := range stations {
		if st.Ready {
			return st.ID
		}
	}
	if !cfg.EffectiveFeatures().CLIStations && cfg.EffectiveFeatures().CloudAIStation {
		return domain.StationCloudAI
	}
	return domain.StationOrca
}

func resolveAutoRepoPath(cand string, current *domain.AutomationRule, cfg domain.AppSettings) string {
	s := strings.TrimSpace(cand)
	if s == "" {
		return ""
	}
	// Preserve an explicitly configured custom repoPath from the current draft when unchanged.
	if current != nil {
		curRepo := strings.TrimSpace(current.RepoPath)
		if curRepo != "" && (strings.EqualFold(curRepo, s) || strings.EqualFold(filepath.Base(curRepo), s)) {
			return curRepo
		}
	}
	// Pass 1: exact path / name / basename match against configured repos & default workspace
	for _, r := range cfg.Repos {
		rp := strings.TrimSpace(r.Path)
		if rp == "" {
			continue
		}
		if strings.EqualFold(rp, s) || strings.EqualFold(strings.TrimSpace(r.Name), s) || strings.EqualFold(filepath.Base(rp), s) {
			return rp
		}
	}
	if dw := strings.TrimSpace(cfg.DefaultWorkspace); dw != "" {
		if strings.EqualFold(dw, s) || strings.EqualFold(filepath.Base(dw), s) {
			return dw
		}
	}
	// Pass 2: fuzzy substring match against configured repos only (never accept arbitrary hallucinated paths)
	low := strings.ToLower(s)
	for _, r := range cfg.Repos {
		rp := strings.TrimSpace(r.Path)
		if rp == "" {
			continue
		}
		if strings.Contains(strings.ToLower(r.Name), low) || strings.Contains(strings.ToLower(filepath.Base(rp)), low) {
			return rp
		}
	}
	return ""
}

func formatAutoNextRunHint(rule domain.AutomationRule) string {
	probe := rule
	probe.Enabled = true
	next, err := ComputeNextAutomationRun(probe, time.Now())
	if err != nil || next == nil {
		return ""
	}
	loc := next.Local()
	wNames := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	return fmt.Sprintf("%s (%s)", loc.Format("01-02 15:04"), wNames[int(loc.Weekday())])
}

// heuristicAutomationDraft parses common Chinese schedule/station/retention/callback intents locally
// when no AI engine is configured or AI fails, so the feature remains immediately usable offline.
func heuristicAutomationDraft(req domain.AutomationDraftRequest, cfg domain.AppSettings, stations []domain.StationProbe) (domain.AutomationRule, string) {
	desc := strings.TrimSpace(req.Description)
	var base domain.AutomationRule
	if req.CurrentDraft != nil {
		base = *req.CurrentDraft
		if len(req.CurrentDraft.Trigger.Weekdays) > 0 {
			base.Trigger.Weekdays = append([]int(nil), req.CurrentDraft.Trigger.Weekdays...)
		}
		if len(req.CurrentDraft.Callbacks) > 0 {
			base.Callbacks = append([]domain.AutomationCallback(nil), req.CurrentDraft.Callbacks...)
		}
	} else {
		base = domain.AutomationRule{
			Enabled:        true,
			Trigger:        domain.AutomationTrigger{Kind: "daily", TimeOfDay: "09:00", IntervalMinutes: 60, Weekdays: []int{1, 2, 3, 4, 5}, CronExpr: "0 9 * * 1-5", EventKind: "task_completed"},
			PermissionMode: domain.PermAutonomousLocal,
			AutoAccept:     true,
			SkipIfRunning:  true,
		}
	}

	low := strings.ToLower(desc)

	// 1. Parse schedule / trigger
	if m := autoAICronExprRe.FindStringSubmatch(desc); len(m) > 1 {
		if _, err := NextCronTime(m[1], time.Now()); err == nil {
			base.Trigger.Kind = "cron"
			base.Trigger.CronExpr = strings.TrimSpace(m[1])
		}
	} else if strings.Contains(desc, "手动") || strings.Contains(desc, "按需触发") {
		base.Trigger.Kind = "manual"
	} else if strings.Contains(desc, "失败时") && strings.Contains(desc, "任务") && !strings.Contains(desc, "通知") {
		base.Trigger.Kind = "event"
		base.Trigger.EventKind = "task_failed"
	} else if strings.Contains(desc, "完成时") && strings.Contains(desc, "任务") && !strings.Contains(desc, "通知") {
		base.Trigger.Kind = "event"
		base.Trigger.EventKind = "task_completed"
	} else {
		isWorkday := strings.Contains(desc, "工作日") || strings.Contains(desc, "周一到周五") || strings.Contains(desc, "周一至周五")
		var explicitWeekdays []int
		seenWD := map[int]bool{}
		for _, item := range autoAIWeekdayMap {
			if strings.Contains(desc, item.token) && !seenWD[item.day] {
				seenWD[item.day] = true
				explicitWeekdays = append(explicitWeekdays, item.day)
			}
		}

		minStep := 0
		if m := autoAIIntervalMinRe.FindStringSubmatch(desc); len(m) > 1 {
			minStep, _ = strconv.Atoi(m[1])
		} else if strings.Contains(desc, "每半小时") {
			minStep = 30
		}
		hourStep := 0
		if m := autoAIIntervalHourRe.FindStringSubmatch(desc); len(m) > 1 {
			hourStep, _ = strconv.Atoi(m[1])
		} else if strings.Contains(desc, "每小时") {
			hourStep = 1
		}

		if minStep >= 60 && minStep%60 == 0 && hourStep == 0 {
			hourStep = minStep / 60
			minStep = 0
		}

		hStart, hEnd := -1, -1
		if m := autoAIHourRangeRe.FindStringSubmatch(desc); len(m) > 4 {
			aStr := m[1]
			if aStr == "" {
				aStr = m[3]
			}
			a, _ := strconv.Atoi(aStr)
			b, _ := strconv.Atoi(m[4])
			if a >= 0 && a <= 23 && b >= a && b <= 23 {
				hStart, hEnd = a, b
			}
		}

		dowField := "*"
		if isWorkday {
			dowField = "1-5"
		} else if len(explicitWeekdays) > 0 {
			parts := make([]string, 0, len(explicitWeekdays))
			for _, w := range explicitWeekdays {
				parts = append(parts, strconv.Itoa(w))
			}
			dowField = strings.Join(parts, ",")
		}

		if minStep > 0 && minStep < 60 && (hStart >= 0 || dowField != "*") {
			hourField := "*"
			if hStart >= 0 {
				hourField = fmt.Sprintf("%d-%d", hStart, hEnd)
			}
			base.Trigger.Kind = "cron"
			base.Trigger.CronExpr = fmt.Sprintf("*/%d %s * * %s", minStep, hourField, dowField)
		} else if hourStep > 0 && (hStart >= 0 || dowField != "*") {
			hourField := fmt.Sprintf("*/%d", hourStep)
			if hStart >= 0 {
				if hourStep == 1 {
					hourField = fmt.Sprintf("%d-%d", hStart, hEnd)
				} else {
					hourField = fmt.Sprintf("%d-%d/%d", hStart, hEnd, hourStep)
				}
			}
			base.Trigger.Kind = "cron"
			base.Trigger.CronExpr = fmt.Sprintf("0 %s * * %s", hourField, dowField)
		} else if minStep > 0 {
			base.Trigger.Kind = "interval"
			base.Trigger.IntervalMinutes = minStep
		} else if hourStep > 0 {
			base.Trigger.Kind = "interval"
			base.Trigger.IntervalMinutes = hourStep * 60
		} else if hhmm, ok := extractChineseClockHHMM(desc); ok {
			if isWorkday {
				base.Trigger.Kind = "weekly"
				base.Trigger.TimeOfDay = hhmm
				base.Trigger.Weekdays = []int{1, 2, 3, 4, 5}
			} else if len(explicitWeekdays) > 0 {
				base.Trigger.Kind = "weekly"
				base.Trigger.TimeOfDay = hhmm
				base.Trigger.Weekdays = explicitWeekdays
			} else {
				base.Trigger.Kind = "daily"
				base.Trigger.TimeOfDay = hhmm
			}
		} else if isWorkday && req.CurrentDraft == nil {
			base.Trigger.Kind = "cron"
			base.Trigger.CronExpr = "0 9 * * 1-5"
		}
	}

	// 2. Parse retention limits
	if m := autoAIRetainRunsRe.FindStringSubmatch(desc); len(m) > 1 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 {
			base.MaxRetainRuns = n
		}
	}
	if m := autoAIRetainDaysRe.FindStringSubmatch(desc); len(m) > 1 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 {
			base.MaxRetainDays = n
		}
	}
	if strings.Contains(desc, "不限条数") || strings.Contains(desc, "不限制保留") {
		base.MaxRetainRuns = 0
	}

	// 3. Parse station hint
	switch {
	case strings.Contains(low, "antigravity") || strings.Contains(low, "agy"):
		base.StationID = domain.StationAgy
	case strings.Contains(low, "claude"):
		base.StationID = domain.StationClaude
	case strings.Contains(low, "codex"):
		base.StationID = domain.StationCodex
	case strings.Contains(low, "orca"):
		base.StationID = domain.StationOrca
	case strings.Contains(low, "cursor"):
		base.StationID = domain.StationCursor
	}

	// 4. Match configured repo by name
	for _, r := range cfg.Repos {
		rn := strings.TrimSpace(r.Name)
		if rn != "" && strings.Contains(low, strings.ToLower(rn)) {
			base.RepoPath = r.Path
			base.IsCodeTask = true
			break
		}
	}

	// 5. Parse DingTalk callback hint
	if strings.Contains(desc, "钉钉") {
		target := ""
		for _, g := range cfg.DingTalkWatchGroups {
			gt := strings.TrimSpace(g)
			if gt != "" && strings.Contains(desc, gt) {
				target = gt
				break
			}
		}
		onStatus := "all"
		if strings.Contains(desc, "失败时") || strings.Contains(desc, "失败才") {
			onStatus = "failed"
		}
		hasDT := false
		for i := range base.Callbacks {
			if base.Callbacks[i].Kind == "dingtalk" {
				hasDT = true
				base.Callbacks[i].OnStatus = onStatus
				if target != "" {
					base.Callbacks[i].DingTalkTarget = target
				}
				break
			}
		}
		if !hasDT {
			base.Callbacks = append(base.Callbacks, domain.AutomationCallback{
				ID:             "cb_" + uuid.NewString()[:6],
				Kind:           "dingtalk",
				Enabled:        true,
				OnStatus:       onStatus,
				DingTalkMode:   "group",
				DingTalkTarget: target,
			})
		}
	}

	if strings.Contains(desc, "跳过") || strings.Contains(desc, "防重入") {
		base.SkipIfRunning = true
	}
	if strings.Contains(desc, "只读") {
		base.PermissionMode = domain.PermReadOnly
	}

	// 6. Populate name & prompt cleanly
	if req.CurrentDraft == nil || strings.TrimSpace(base.Name) == "" {
		base.Name = buildHeuristicAutoName(desc)
	}
	if req.CurrentDraft == nil || strings.TrimSpace(base.Prompt) == "" {
		base.Prompt = fmt.Sprintf("## 执行目标\n%s\n\n## 执行要求\n- 执行日期：{{date}}（{{weekday}}）\n- 按要求完成检查或处理，并在结束时输出简洁、可核对的 Markdown 执行摘要。\n- 如有异常或需要人工确认的事项，请单独列出原因与建议处理方式。", desc)
	} else {
		base.Prompt = strings.TrimSpace(base.Prompt) + "\n\n## 补充要求\n- " + desc
	}

	sanitized := sanitizeAutomationDraft(base, req.CurrentDraft, cfg, stations)
	if req.CurrentDraft != nil {
		return sanitized, "AI 引擎暂不可用，已使用本地规则按补充描述更新草稿，可继续手动微调。"
	}
	return sanitized, "AI 引擎暂不可用，已使用本地规则生成基础草稿，可继续手动微调。"
}

func extractChineseClockHHMM(desc string) (string, bool) {
	m := autoAITimeClockRe.FindStringSubmatch(desc)
	if len(m) < 2 {
		return "", false
	}
	h, err := strconv.Atoi(m[1])
	if err != nil || h < 0 || h > 23 {
		return "", false
	}
	minVal := 0
	if len(m) > 2 && m[2] != "" {
		minVal, _ = strconv.Atoi(m[2])
	} else if len(m) > 3 && m[3] != "" {
		if m[3] == "半" {
			minVal = 30
		} else {
			numStr := strings.TrimSpace(strings.TrimSuffix(m[3], "分"))
			minVal, _ = strconv.Atoi(numStr)
		}
	}
	full := m[0]
	if (strings.Contains(full, "下午") || strings.Contains(full, "晚上") || strings.Contains(full, "晚")) && h >= 1 && h <= 11 {
		h += 12
	}
	if minVal < 0 || minVal > 59 {
		minVal = 0
	}
	return fmt.Sprintf("%02d:%02d", h, minVal), true
}

func buildHeuristicAutoName(desc string) string {
	s := strings.TrimSpace(desc)
	for _, sep := range []string{"。", "\n", "；", ";", "，", ","} {
		if idx := strings.Index(s, sep); idx > 0 {
			cand := strings.TrimSpace(s[:idx])
			if len([]rune(cand)) >= 4 {
				s = cand
				break
			}
		}
	}
	runes := []rune(s)
	if len(runes) > 24 {
		s = string(runes[:24])
	}
	if s == "" {
		return "自动化规则"
	}
	return s
}
