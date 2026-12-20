package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

var (
	smartTaskSerialRe    = regexp.MustCompile(`\b([A-Za-z][A-Za-z0-9_-]{1,15}-\d+)\b`)
	smartParentRefDescRe = regexp.MustCompile(`(?:关联)?原需求\*{0,2}[：:]\*{0,2}[^\n]*?\b([A-Za-z][A-Za-z0-9_-]{1,15}-\d+)\b`)
)

// smartSplitParentTaskIDs returns all task IDs that have already been split into child tasks
// (either via direct local SplitChildren records or via cross-device child descriptions referencing `关联原需求：<SERIAL>`).
// Already-split parent requirements are excluded from smart batch packing so only executable tasks
// (未拆 / 不拆 / 子单) are analyzed and grouped.
func smartSplitParentTaskIDs(allTasks []domain.Task) map[string]bool {
	parents := make(map[string]bool)
	taskBySerial := make(map[string]string, len(allTasks))
	for _, t := range allTasks {
		if len(t.SplitChildren) > 0 {
			parents[t.ID] = true
		}
		if m := smartTaskSerialRe.FindStringSubmatch(t.SourceLabel); len(m) == 2 {
			ser := strings.ToUpper(m[1])
			if _, exists := taskBySerial[ser]; !exists {
				taskBySerial[ser] = t.ID
			}
		}
	}
	for _, t := range allTasks {
		if t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
			continue
		}
		refSerial := ""
		if strings.TrimSpace(t.Description) != "" {
			if m := smartParentRefDescRe.FindStringSubmatch(t.Description); len(m) == 2 {
				refSerial = strings.ToUpper(m[1])
			}
		}
		if refSerial == "" && len(t.Fields) > 0 {
			for _, f := range t.Fields {
				lbl := strings.TrimSpace(f.Key)
				val := strings.TrimSpace(f.Value)
				if val == "" {
					continue
				}
				if lbl == "父需求" || lbl == "拆分自" {
					if m := smartTaskSerialRe.FindStringSubmatch(val); len(m) == 2 {
						refSerial = strings.ToUpper(m[1])
						break
					}
				} else if lbl == "描述" || lbl == "说明" {
					if m := smartParentRefDescRe.FindStringSubmatch(val); len(m) == 2 {
						refSerial = strings.ToUpper(m[1])
						break
					}
				}
			}
		}
		if refSerial != "" {
			if pid, ok := taskBySerial[refSerial]; ok && pid != t.ID {
				parents[pid] = true
			}
		}
	}
	return parents
}

// RecommendTaskBatches analyzes eligible StatusInbox tasks (未拆 / 不拆 / 子单, excluding already-split parents)
// with Helper AI (falling back to smart repo/module/theme clustering when offline).
func (s *Scheduler) RecommendTaskBatches(ctx context.Context, forceRefresh bool, preferredEngine string) (domain.SmartRecommendResult, error) {
	return s.RecommendTaskBatchesWithFilter(ctx, forceRefresh, preferredEngine, nil)
}

// RecommendTaskBatchesWithFilter analyzes eligible StatusInbox tasks (optionally restricted to explicit taskIDs)
// while always excluding already-split parent requirements.
func (s *Scheduler) RecommendTaskBatchesWithFilter(ctx context.Context, forceRefresh bool, preferredEngine string, taskIDs []string) (domain.SmartRecommendResult, error) {
	allTasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return domain.SmartRecommendResult{}, err
	}
	var allowSet map[string]bool
	if len(taskIDs) > 0 {
		allowSet = make(map[string]bool, len(taskIDs))
		for _, id := range taskIDs {
			if clean := strings.TrimSpace(id); clean != "" {
				allowSet[clean] = true
			}
		}
	}
	splitParents := smartSplitParentTaskIDs(allTasks)
	var inbox []domain.Task
	excludedSplitParents := 0
	for _, t := range allTasks {
		if t.Status == domain.StatusInbox && strings.TrimSpace(t.ParentBatchID) == "" {
			if splitParents[t.ID] {
				excludedSplitParents++
				continue
			}
			if len(allowSet) > 0 && !allowSet[t.ID] {
				continue
			}
			inbox = append(inbox, t)
		}
	}
	sort.SliceStable(inbox, func(i, j int) bool {
		if inbox[i].Priority != inbox[j].Priority {
			return inbox[i].Priority > inbox[j].Priority
		}
		return inbox[i].CreatedAt.After(inbox[j].CreatedAt)
	})
	fp := smartRecommendFingerprint(inbox, strings.TrimSpace(preferredEngine))

	if len(inbox) == 0 {
		emptyMsg := "当前待派发收件箱为空，暂无可推荐打包的任务。"
		if len(allowSet) > 0 {
			emptyMsg = "所选任务中没有可参与打包分析的待派发项（已拆父需求会自动排除）。"
		} else if excludedSplitParents > 0 {
			emptyMsg = fmt.Sprintf("当前待派发中的 %d 条均为已拆父需求（已自动排除），暂无可推荐打包的未拆/不拆/子单任务。", excludedSplitParents)
		}
		return domain.SmartRecommendResult{
			Summary:     emptyMsg,
			Engine:      "本地分析",
			GeneratedAt: time.Now().Format("15:04:05"),
			InboxCount:  0,
			Fingerprint: fp,
		}, nil
	}

	s.mu.Lock()
	cached := s.lastSmartRec
	s.mu.Unlock()
	if !forceRefresh && cached != nil && !cached.Fallback && cached.Fingerprint == fp && len(cached.Groups)+len(cached.SoloTaskIDs) > 0 {
		return *cached, nil
	}

	if len(inbox) == 1 {
		soloMsg := "当前仅有 1 条待派发任务，直接单独派发即可。"
		if excludedSplitParents > 0 {
			soloMsg = fmt.Sprintf("当前仅有 1 条可打包待办（已自动排除 %d 条已拆父需求），直接单独派发即可。", excludedSplitParents)
		}
		res := domain.SmartRecommendResult{
			SoloTaskIDs: []string{inbox[0].ID},
			Summary:     soloMsg,
			Engine:      "本地分析",
			GeneratedAt: time.Now().Format("15:04:05"),
			InboxCount:  1,
			Fingerprint: fp,
		}
		s.mu.Lock()
		s.lastSmartRec = &res
		s.mu.Unlock()
		return res, nil
	}

	cfg, _ := s.store.LoadSettings(ctx)
	s.mu.Lock()
	stations := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()

	// Cap prompt payload to top 40 inbox tasks to keep single-turn latency fast & crisp
	sample := inbox
	if len(sample) > 40 {
		sample = sample[:40]
	}
	prompt := buildSmartRecommendPrompt(sample, cfg)
	pref := strings.TrimSpace(preferredEngine)
	if pref == "" {
		pref = strings.TrimSpace(cfg.PolishAgentStation)
	}
	if pref == "" {
		pref = strings.TrimSpace(cfg.DingTalkAgentStation)
	}

	rawReply, engine, aiErr := sources.RunUnifiedHelperAI(ctx, cfg, stations, sources.HelperAIOptions{
		PreferredEngine:  pref,
		SystemPrompt:     "你是资深研发架构师和任务调度顾问。你只输出合法 JSON，不输出任何 Markdown 解释文字或前后缀。",
		UserPrompt:       prompt,
		Temperature:      0.2,
		Timeout:          55 * time.Second,
		BackgroundBudget: false,
	})

	if aiErr == nil && strings.TrimSpace(rawReply) != "" {
		if parsed, ok := parseSmartRecommendJSON(rawReply, inbox); ok {
			parsed.Engine = engine
			parsed.GeneratedAt = time.Now().Format("15:04:05")
			parsed.InboxCount = len(inbox)
			parsed.Fingerprint = fp
			s.mu.Lock()
			s.lastSmartRec = &parsed
			s.mu.Unlock()
			return parsed, nil
		}
	}

	// Deterministic local fallback clustering (same project / module prefix / source category, enforcing safe batch limits)
	res := buildHeuristicSmartRecommendations(inbox)
	res.Engine = "本地规则聚类（未连到 AI 引擎）"
	res.Fallback = true
	if aiErr != nil {
		res.ErrorDetail = aiErr.Error()
	}
	res.GeneratedAt = time.Now().Format("15:04:05")
	res.InboxCount = len(inbox)
	res.Fingerprint = fp
	// Do NOT poison s.lastSmartRec with offline fallback so once Helper AI comes online, next view upgrades automatically!
	return res, nil
}

func smartRecommendFingerprint(inbox []domain.Task, preferredEngine string) string {
	h := sha256.New()
	h.Write([]byte(preferredEngine))
	h.Write([]byte{'\n'})
	for _, t := range inbox {
		h.Write([]byte(t.ID))
		h.Write([]byte{'|'})
		h.Write([]byte(t.Title))
		h.Write([]byte{'|'})
		h.Write([]byte(t.SourceProject))
		h.Write([]byte{'|'})
		h.Write([]byte(t.SourceCategory))
		h.Write([]byte{'|'})
		h.Write([]byte(t.SourceStatus))
		h.Write([]byte{'|'})
		h.Write([]byte(t.SourceUpdateMsg))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func buildSmartRecommendPrompt(tasks []domain.Task, cfg domain.AppSettings) string {
	var b strings.Builder
	b.WriteString("请分析以下待派发研发任务清单，推荐将关联度高、同仓库或同模块的任务合并打包派发给同一个 AI 智能体会话，同时把高风险、再次打开（Reopen）或独立复杂的任务建议单独处理。\n\n")
	b.WriteString("【关键质量原则（务必遵守）】\n")
	b.WriteString("1. 控制合理批量粒度：缺陷修复单批建议 2~5 项，功能需求单批建议 2~3 项；严禁把 6 项以上或跨多个无关仓库/前后端客户端的任务混成一个超大批次。\n")
	b.WriteString("2. 标有「再次打开 / Reopen / 远端变更」的任务优先单独处理（放入 soloTaskIds），避免被合单淹没根因分析。\n")
	b.WriteString("3. 每个 taskId 只能出现在一个 group 或 soloTaskIds 中，不得重复或虚构 taskId。\n")
	b.WriteString("4. 只输出严格合法的 JSON 对象，结构如下：\n")
	b.WriteString(`{"summary":"一句话总体建议","groups":[{"title":"分组名称（简洁）","reason":"为何适合一起打包处理（说明共同模块/关联点）","taskIds":["id1","id2"],"suggestedRepo":"建议仓库路径或留空","strategy":"merge","riskNote":"可选风险提示或留空","confidence":"high"}],"soloTaskIds":["id3"]}` + "\n\n")
	if len(cfg.Repos) > 0 {
		b.WriteString("【已配置工作区/仓库】\n")
		for _, r := range cfg.Repos {
			b.WriteString(fmt.Sprintf("- %s (%s)\n", r.Name, r.Path))
		}
		b.WriteString("\n")
	}
	b.WriteString("【待派发任务清单】\n")
	for i, t := range tasks {
		flags := []string{}
		if isReopenedTask(t) {
			flags = append(flags, "再次打开/Reopen")
		}
		if t.Priority >= 3 {
			flags = append(flags, fmt.Sprintf("高优P%d", t.Priority))
		}
		desc := strings.ReplaceAll(strings.TrimSpace(t.Description), "\n", " ")
		if r := []rune(desc); len(r) > 120 {
			desc = string(r[:120]) + "…"
		}
		b.WriteString(fmt.Sprintf("%d. id=%s | 来源=%s | 项目/频道=%s | 分类=%s | 状态=%s | 标题=%s",
			i+1, t.ID, t.SourceLabel, t.SourceProject+"/"+t.SourceChannel, t.SourceCategory, t.SourceStatus, t.Title))
		if len(flags) > 0 {
			b.WriteString(" | 标记=" + strings.Join(flags, ","))
		}
		if desc != "" {
			b.WriteString(" | 摘要=" + desc)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func parseSmartRecommendJSON(raw string, inbox []domain.Task) (domain.SmartRecommendResult, bool) {
	txt := strings.TrimSpace(raw)
	if start := strings.IndexByte(txt, '{'); start >= 0 {
		if end := strings.LastIndexByte(txt, '}'); end > start {
			txt = txt[start : end+1]
		}
	}
	var payload struct {
		Summary     string                           `json:"summary"`
		Groups      []domain.TaskBatchRecommendation `json:"groups"`
		SoloTaskIDs []string                         `json:"soloTaskIds"`
	}
	if err := json.Unmarshal([]byte(txt), &payload); err != nil {
		return domain.SmartRecommendResult{}, false
	}
	validByID := make(map[string]domain.Task, len(inbox))
	for _, t := range inbox {
		validByID[t.ID] = t
	}
	used := map[string]bool{}
	var cleanGroups []domain.TaskBatchRecommendation
	for idx, g := range payload.Groups {
		var ids []string
		for _, id := range g.TaskIDs {
			id = strings.TrimSpace(id)
			if _, ok := validByID[id]; ok && !used[id] {
				used[id] = true
				ids = append(ids, id)
			}
		}
		if len(ids) < 2 {
			// Single-item groups belong in soloTaskIds
			for _, id := range ids {
				delete(used, id)
			}
			continue
		}
		st := strings.TrimSpace(g.Strategy)
		if st != "merge" && st != "split" {
			st = "merge"
		}
		conf := strings.TrimSpace(g.Confidence)
		if conf != "high" && conf != "medium" {
			conf = "high"
		}
		title := strings.TrimSpace(g.Title)
		if title == "" {
			title = fmt.Sprintf("推荐打包组 #%d", idx+1)
		}
		reason := strings.TrimSpace(g.Reason)
		if reason == "" {
			reason = "同属相近业务模块，适合在同一上下文中联动处理与统一回归验证。"
		}
		cleanGroups = append(cleanGroups, domain.TaskBatchRecommendation{
			ID:               fmt.Sprintf("rec_%d", idx+1),
			Title:            title,
			Reason:           reason,
			TaskIDs:          ids,
			SuggestedRepo:    strings.TrimSpace(g.SuggestedRepo),
			SuggestedStation: strings.TrimSpace(g.SuggestedStation),
			Strategy:         st,
			RiskNote:         strings.TrimSpace(g.RiskNote),
			Confidence:       conf,
		})
	}
	var solo []string
	for _, id := range payload.SoloTaskIDs {
		id = strings.TrimSpace(id)
		if _, ok := validByID[id]; ok && !used[id] {
			used[id] = true
			solo = append(solo, id)
		}
	}
	for _, t := range inbox {
		if !used[t.ID] {
			solo = append(solo, t.ID)
		}
	}
	if len(cleanGroups) == 0 && len(solo) == 0 {
		return domain.SmartRecommendResult{}, false
	}
	sum := strings.TrimSpace(payload.Summary)
	if sum == "" {
		sum = fmt.Sprintf("已分析 %d 条待办，推荐 %d 组可打包任务，%d 条建议单独处理。", len(inbox), len(cleanGroups), len(solo))
	}
	return domain.SmartRecommendResult{
		Groups:      cleanGroups,
		SoloTaskIDs: solo,
		Summary:     sum,
	}, true
}

func isReopenedTask(t domain.Task) bool {
	return strings.Contains(t.SourceStatus, "再次打开") ||
		strings.Contains(strings.ToLower(t.SourceStatus), "reopen") ||
		strings.Contains(t.SourceUpdateMsg, "重新打开") ||
		strings.Contains(t.SourceUpdateMsg, "再次打开")
}

func extractTaskModuleKeys(t domain.Task) (fineKey, coarseKey string) {
	title := strings.TrimSpace(t.Title)
	// Handle bracketed module prefix like "【活动管理】..." or "[OONA] ..."
	if strings.HasPrefix(title, "【") {
		if end := strings.Index(title, "】"); end > len("【") {
			mod := strings.ToLower(strings.TrimSpace(title[len("【"):end]))
			if mod != "" {
				return mod, mod
			}
		}
	}
	norm := strings.ReplaceAll(title, "——", "-")
	norm = strings.ReplaceAll(norm, "—", "-")
	norm = strings.ReplaceAll(norm, "--", "-")
	parts := strings.Split(norm, "-")
	var segs []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			segs = append(segs, p)
		}
		if len(segs) >= 3 {
			break
		}
	}
	if len(segs) >= 3 {
		fine := strings.ToLower(segs[0] + "/" + segs[1] + "/" + segs[2])
		coarse := strings.ToLower(segs[0] + "/" + segs[1])
		return fine, coarse
	}
	if len(segs) == 2 && len([]rune(segs[0])) <= 12 {
		coarse := strings.ToLower(segs[0])
		if len([]rune(segs[1])) <= 12 {
			return strings.ToLower(segs[0] + "/" + segs[1]), coarse
		}
		return coarse, coarse
	}
	if sp := strings.TrimSpace(t.SourceProject); sp != "" {
		fine := "proj:" + strings.ToLower(sp) + "|" + strings.ToLower(strings.TrimSpace(t.SourceCategory))
		return fine, "proj:" + strings.ToLower(sp)
	}
	if sc := strings.TrimSpace(t.SourceChannel); sc != "" {
		k := "chan:" + strings.ToLower(sc)
		return k, k
	}
	k := "src:" + string(t.Source)
	return k, k
}

func buildHeuristicSmartRecommendations(inbox []domain.Task) domain.SmartRecommendResult {
	fineBuckets := map[string][]domain.Task{}
	var fineOrder []string
	coarseByTask := map[string]string{}
	var solo []string

	for _, t := range inbox {
		// Reopened defects deserve focused solo root-cause investigation
		if isReopenedTask(t) {
			solo = append(solo, t.ID)
			continue
		}
		fine, coarse := extractTaskModuleKeys(t)
		coarseByTask[t.ID] = coarse
		if _, ok := fineBuckets[fine]; !ok {
			fineOrder = append(fineOrder, fine)
		}
		fineBuckets[fine] = append(fineBuckets[fine], t)
	}

	// Pass 2: roll up singleton 3-segment fine keys into their 2-segment module / project bucket
	// so tasks like "OONA-后台-登录报错" & "OONA-后台-导出失败" group under "oona/后台" instead of all becoming solos!
	buckets := map[string][]domain.Task{}
	var order []string
	addBucket := func(key string, items ...domain.Task) {
		if _, ok := buckets[key]; !ok {
			order = append(order, key)
		}
		buckets[key] = append(buckets[key], items...)
	}
	for _, key := range fineOrder {
		items := fineBuckets[key]
		if len(items) >= 2 {
			addBucket(key, items...)
		} else if len(items) == 1 {
			ck := coarseByTask[items[0].ID]
			if ck == "" {
				ck = key
			}
			addBucket(ck, items[0])
		}
	}

	var groups []domain.TaskBatchRecommendation
	gIdx := 0
	for _, key := range order {
		items := buckets[key]
		if len(items) < 2 {
			solo = append(solo, items[0].ID)
			continue
		}
		// Enforce safe max batch size: 3 for features, 5 for bugs/defects
		isDefect := strings.Contains(strings.ToLower(items[0].SourceLabel+items[0].SourceCategory+items[0].Title), "缺陷") ||
			strings.Contains(strings.ToLower(items[0].Title), "bug")
		maxChunk := 3
		if isDefect {
			maxChunk = 5
		}
		for start := 0; start < len(items); start += maxChunk {
			end := min(start+maxChunk, len(items))
			chunk := items[start:end]
			if len(chunk) < 2 {
				solo = append(solo, chunk[0].ID)
				continue
			}
			gIdx++
			ids := make([]string, 0, len(chunk))
			for _, it := range chunk {
				ids = append(ids, it.ID)
			}
			cleanName := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(key, "proj:"), "chan:"), "src:")
			cleanName = strings.TrimSuffix(cleanName, "|")
			if cleanName == "" {
				cleanName = "同类待办"
			}
			title := fmt.Sprintf("%s 关联任务（%d 项）", cleanName, len(chunk))
			if len(items) > maxChunk {
				title = fmt.Sprintf("%s 拆批 #%d（%d 项）", cleanName, (start/maxChunk)+1, len(chunk))
			}
			risk := ""
			if len(items) > maxChunk {
				risk = fmt.Sprintf("同模块共 %d 项，已按质量护栏拆分为 ≤%d 项/批以降低漏测风险", len(items), maxChunk)
			}
			groups = append(groups, domain.TaskBatchRecommendation{
				ID:         fmt.Sprintf("rec_%d", gIdx),
				Title:      title,
				Reason:     fmt.Sprintf("属于同一模块/项目分组（%s），上下文高度共享，适合合并排查与集中回归验证。", cleanName),
				TaskIDs:    ids,
				Strategy:   "merge",
				RiskNote:   risk,
				Confidence: "medium",
			})
		}
	}

	summary := fmt.Sprintf("基于模块与来源聚类分析了 %d 条待办：推荐 %d 个打包方案，%d 条建议单独处理。", len(inbox), len(groups), len(solo))
	return domain.SmartRecommendResult{
		Groups:      groups,
		SoloTaskIDs: solo,
		Summary:     summary,
	}
}
