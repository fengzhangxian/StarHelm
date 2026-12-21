package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"starhelm/internal/domain"
)

const releaseStepDurationsKVKey = "release_step_durations"

var (
	relANSICodeRe       = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	relStepMarkerRe     = regexp.MustCompile(`\[REL_STEP:(start|done|fail|gate|skip):([^\]|\r\n]+)(?:\|([^\]\r\n]*))?\]`)
	relCheckMarkerRe    = regexp.MustCompile(`\[REL_CHECK:(done|fail|manual|undo):([^\]|\r\n]+)(?:\|([^\]\r\n]*))?\]`)
	relBaselineMarkerRe = regexp.MustCompile(`\[REL_BASELINE:(service|config|migration):([^\]|\r\n]+)\|([^\]\r\n]+)\]`)
	relStepsHeaderRe    = regexp.MustCompile(`\b(\d+)\s*/\s*(\d+)\s+steps\b`)
	relCountTokenRe     = regexp.MustCompile(`(\d+)\s*(?:个|条|项)`)
	relToolBulletSkipRe = regexp.MustCompile(`^(?:Called|Explored|Ran|Used|Thought|Read|Wrote|Edited|Searched|Listed|Updated|Created|Deleted|Checked|Waiting|Running|Thinking)\b`)
)

func (s *Scheduler) loadReleaseStepDurations(ctx context.Context) map[string]domain.ReleaseStepDurationStat {
	out := map[string]domain.ReleaseStepDurationStat{}
	if s == nil || s.store == nil {
		return out
	}
	raw, err := s.store.GetKV(ctx, releaseStepDurationsKVKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return out
	}
	var list []domain.ReleaseStepDurationStat
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return out
	}
	for _, st := range list {
		if k := strings.ToLower(strings.TrimSpace(st.Key)); k != "" && st.MedianSec > 0 {
			st.Key = k
			out[k] = st
		}
	}
	return out
}

func (s *Scheduler) recordReleaseStepDuration(ctx context.Context, step domain.ReleasePipelineStep, actualSec int) {
	if s == nil || s.store == nil || actualSec < 5 {
		return
	}
	if actualSec > 3600 {
		actualSec = 3600
	}
	s.relDurMu.Lock()
	defer s.relDurMu.Unlock()
	stats := s.loadReleaseStepDurations(ctx)
	keys := []string{"kind:" + strings.ToLower(strings.TrimSpace(step.Kind))}
	if repo := strings.ToLower(strings.TrimSpace(step.Repo)); repo != "" {
		keys = append(keys, "service:"+repo)
	}
	for _, k := range keys {
		if k == "kind:" || k == "service:" {
			continue
		}
		cur := stats[k]
		cur.Key = k
		cur.SamplesSec = append(cur.SamplesSec, actualSec)
		if len(cur.SamplesSec) > 12 {
			cur.SamplesSec = cur.SamplesSec[len(cur.SamplesSec)-12:]
		}
		sorted := append([]int(nil), cur.SamplesSec...)
		sort.Ints(sorted)
		cur.MedianSec = sorted[len(sorted)/2]
		stats[k] = cur
	}
	list := make([]domain.ReleaseStepDurationStat, 0, len(stats))
	for _, v := range stats {
		list = append(list, v)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Key < list[j].Key })
	if b, err := json.Marshal(list); err == nil {
		_ = s.store.SetKV(ctx, releaseStepDurationsKVKey, string(b))
	}
}

func estimateReleaseStepSec(stats map[string]domain.ReleaseStepDurationStat, kind, repo, title string) (int, bool) {
	if r := strings.ToLower(strings.TrimSpace(repo)); r != "" {
		if st, ok := stats["service:"+r]; ok && st.MedianSec > 0 {
			return st.MedianSec, true
		}
	}
	k := strings.ToLower(strings.TrimSpace(kind))
	if st, ok := stats["kind:"+k]; ok && st.MedianSec > 0 {
		return st.MedianSec, true
	}
	// Smart count-aware default baselines when no historical samples exist yet
	cnt := 0
	if m := relCountTokenRe.FindStringSubmatch(title); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			cnt = n
		}
	}
	switch k {
	case "preflight":
		return 60, false
	case "migration":
		if cnt > 1 {
			est := 45 + cnt*15
			if est > 600 {
				est = 600
			}
			return est, false
		}
		return 90, false
	case "config":
		return 75, false
	case "service":
		if cnt > 1 {
			est := cnt * 120
			if est > 1200 {
				est = 1200
			}
			return est, false
		}
		return 180, false
	case "custom":
		return 90, false
	case "verify":
		return 90, false
	case "rollback":
		return 120, false
	default:
		return 90, false
	}
}

func inferReleaseStepKindFromTitle(title string) (string, string) {
	low := strings.ToLower(strings.TrimSpace(title))
	switch {
	case strings.Contains(low, "回滚") || strings.Contains(low, "rollback"):
		return "rollback", ""
	case strings.Contains(low, "sql") || strings.Contains(low, "迁移") || strings.Contains(low, "索引") || strings.Contains(low, "补数") || strings.Contains(low, "表结构"):
		return "migration", ""
	case strings.Contains(low, "apollo") || strings.Contains(low, "配置") || strings.Contains(low, "config") || strings.Contains(low, "环境变量"):
		return "config", ""
	case strings.Contains(low, "健康检查") || strings.Contains(low, "回归") || strings.Contains(low, "验收") || strings.Contains(low, "验证"):
		return "verify", ""
	case strings.Contains(low, "核对") || strings.Contains(low, "基线") || strings.Contains(low, "预检") || strings.Contains(low, "preflight"):
		return "preflight", ""
	case strings.Contains(low, "流水线") || strings.Contains(low, "部署") || strings.Contains(low, "合并 mr") || strings.Contains(low, "发布") || strings.Contains(low, "服务") || strings.Contains(low, "镜像"):
		return "service", ""
	default:
		return "custom", ""
	}
}

func buildDeployPipelineSteps(stats map[string]domain.ReleaseStepDurationStat, plan domain.ReleaseAnalysisResult, gateHighRisk bool) []domain.ReleasePipelineStep {
	var steps []domain.ReleasePipelineStep
	addStep := func(id, kind, title, repo, branch, commit, detail string, requiresGate bool) {
		est, fromHist := estimateReleaseStepSec(stats, kind, repo, title)
		steps = append(steps, domain.ReleasePipelineStep{
			ID:             id,
			Kind:           kind,
			Title:          title,
			Repo:           repo,
			Branch:         branch,
			Commit:         commit,
			Detail:         detail,
			Status:         "pending",
			RequiresGate:   requiresGate,
			EstDurationSec: est,
			EstFromHistory: fromHist,
			Source:         "plan",
		})
	}

	addStep("preflight", "preflight", "发前复检与主干核验", "", "", "", "git fetch 核对分支、提交与配置基线", false)

	var allMigs []string
	allMigs = append(allMigs, plan.MigrationOrder...)
	for _, rp := range plan.RepoPlans {
		allMigs = append(allMigs, rp.Migrations...)
	}
	allMigs = relDedupeStrings(allMigs, 32)
	if len(allMigs) > 0 {
		addStep("migration", "migration", fmt.Sprintf("执行 %d 个 SQL / 数据迁移", len(allMigs)), "", "", "", strings.Join(allMigs[:minInt(len(allMigs), 3)], "；"), gateHighRisk)
	}

	var allCfgs []string
	allCfgs = append(allCfgs, plan.ConfigDecisions...)
	for _, rp := range plan.RepoPlans {
		allCfgs = append(allCfgs, rp.Configs...)
	}
	allCfgs = relDedupeStrings(allCfgs, 32)
	if len(allCfgs) > 0 {
		addStep("config", "config", fmt.Sprintf("发布 %d 项配置中心变更", len(allCfgs)), "", "", "", strings.Join(allCfgs[:minInt(len(allCfgs), 3)], "；"), gateHighRisk)
	}

	seenSvc := map[string]bool{}
	for _, rp := range plan.RepoPlans {
		rn := strings.TrimSpace(rp.Repo)
		if rn == "" || relIsNoiseRepoName(rn) {
			continue
		}
		key := strings.ToLower(rn)
		if seenSvc[key] {
			continue
		}
		seenSvc[key] = true
		stepID := "svc_" + relSafeStepSlug(rn)
		addStep(stepID, "service", rn, rn, rp.Branch, rp.LatestCommit, strings.Join(rp.TaskTitles[:minInt(len(rp.TaskTitles), 2)], " / "), false)
	}

	addStep("verify_post", "verify", "生产健康检查与线上回归", "", "", "", fmt.Sprintf("共 %d 项验证要点", len(plan.VerifyChecklist)), false)
	return steps
}

func relIsNoiseRepoName(name string) bool {
	s := strings.ToLower(strings.TrimSpace(name))
	switch s {
	case "", "文档", "doc", "docs", "notes", "worktree", "本地", "local", "未命名工程":
		return true
	}
	return strings.HasPrefix(s, "worktree ") || strings.Contains(s, "分支名未提供")
}

func relSafeStepSlug(s string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('_')
		}
	}
	out := strings.Trim(sb.String(), "_")
	if out == "" {
		return "item"
	}
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// relIsNoiseVerifyPoint filters out dev/test-stage logs, section headers, and local test commands
// that accidentally get copied from historical task summaries into a production regression checklist.
func relIsNoiseVerifyPoint(txt string) bool {
	s := strings.TrimSpace(txt)
	if len([]rune(s)) < 4 {
		return true
	}
	// Pure section headers ending in ":" or "："
	if strings.HasSuffix(s, ":") || strings.HasSuffix(s, "：") {
		return true
	}
	low := strings.ToLower(s)
	noiseMarkers := []string{
		"单元测试与构建",
		"测试环境部署与实测",
		"测试环境部署",
		"在测试环境",
		"测试流水线",
		"aliyun-ack-test",
		"node --test",
		"go test ",
		"mvn test",
		"npm test",
		"pytest",
		"独立 worktree",
		"本地真实浏览器",
		"驱动本地 mock",
		"本地 mock 宿主",
		"mock 宿主",
	}
	for _, nm := range noiseMarkers {
		if strings.Contains(low, nm) {
			return true
		}
	}
	return false
}

// relClassifyVerifyPoint tags a production regression item as safe read-only automated verification
// ("auto_readonly") vs write/mutating business operation requiring human or test-account confirmation ("manual_write").
func relClassifyVerifyPoint(txt string) string {
	low := strings.ToLower(strings.TrimSpace(txt))
	writeHints := []string{
		"删除", "新增", "创建", "保存", "上传", "修改", "编辑", "排序操作",
		"提交", "下单", "支付", "写入", "导入", "清空", "重置", "擦除",
		"发布作品", "发布模板", "扣款", "退款", "发券", "推送消息",
	}
	for _, wh := range writeHints {
		if strings.Contains(low, wh) {
			// Exception: explicit read-only / log / non-mutation phrasing
			if strings.Contains(low, "只读") || strings.Contains(low, "日志无报错") || strings.Contains(low, "查询接口") {
				return "auto_readonly"
			}
			return "manual_write"
		}
	}
	return "auto_readonly"
}

func buildVerifyChecklistItems(plan domain.ReleaseAnalysisResult) []domain.ReleaseVerifyCheckItem {
	var clean []string
	var nonHeaderFallback []string
	seen := map[string]bool{}
	for _, pt := range plan.VerifyChecklist {
		txt := strings.TrimSpace(pt)
		if txt == "" {
			continue
		}
		k := strings.ToLower(txt)
		if seen[k] {
			continue
		}
		seen[k] = true
		if !strings.HasSuffix(txt, ":") && !strings.HasSuffix(txt, "：") && len([]rune(txt)) >= 4 {
			nonHeaderFallback = append(nonHeaderFallback, txt)
		}
		if relIsNoiseVerifyPoint(txt) {
			continue
		}
		clean = append(clean, txt)
	}
	if len(clean) == 0 && len(nonHeaderFallback) > 0 {
		clean = nonHeaderFallback[:minInt(len(nonHeaderFallback), 6)]
	}
	out := make([]domain.ReleaseVerifyCheckItem, 0, len(clean))
	for i, txt := range clean {
		out = append(out, domain.ReleaseVerifyCheckItem{
			ID:       fmt.Sprintf("chk_%d", i+1),
			Text:     txt,
			Category: relClassifyVerifyPoint(txt),
			Status:   "pending",
		})
	}
	return out
}

func buildRollbackPlanEntries(allTasks []domain.Task, plan domain.ReleaseAnalysisResult) []domain.ReleaseRollbackEntry {
	// Find latest released_prod commit per repo as rollback target baseline
	lastProdCommit := map[string]string{}
	lastProdTime := map[string]time.Time{}
	for _, t := range allTasks {
		if t.Release == nil || t.Release.Stage != domain.ReleaseStageReleasedProd {
			continue
		}
		ts := t.Release.UpdatedAt
		if t.Release.ReleasedAt != nil && !t.Release.ReleasedAt.IsZero() {
			ts = *t.Release.ReleasedAt
		}
		for _, r := range t.Release.Repos {
			rk := strings.ToLower(strings.TrimSpace(r.Name))
			c := strings.TrimSpace(r.Commit)
			if rk == "" || c == "" {
				continue
			}
			if prevT, ok := lastProdTime[rk]; !ok || ts.After(prevT) {
				lastProdTime[rk] = ts
				lastProdCommit[rk] = c
			}
		}
	}

	var entries []domain.ReleaseRollbackEntry
	// Reverse service order for safe rollback!
	for i := len(plan.RepoPlans) - 1; i >= 0; i-- {
		rp := plan.RepoPlans[i]
		rn := strings.TrimSpace(rp.Repo)
		if rn == "" || relIsNoiseRepoName(rn) {
			continue
		}
		prevC := lastProdCommit[strings.ToLower(rn)]
		src := "unknown"
		if prevC != "" {
			src = "release_history"
		}
		entries = append(entries, domain.ReleaseRollbackEntry{
			Kind:           "service",
			Name:           rn,
			Branch:         rp.Branch,
			PrevCommit:     prevC,
			NewCommit:      rp.LatestCommit,
			BaselineSource: src,
			Detail:         fmt.Sprintf("按逆序回退服务 %s 至上线前版本", rn),
		})
	}
	var allCfgs []string
	allCfgs = append(allCfgs, plan.ConfigDecisions...)
	for _, rp := range plan.RepoPlans {
		allCfgs = append(allCfgs, rp.Configs...)
	}
	allCfgs = relDedupeStrings(allCfgs, 20)
	if len(allCfgs) > 0 {
		entries = append(entries, domain.ReleaseRollbackEntry{
			Kind:           "config",
			Name:           "配置中心 / Apollo",
			BaselineSource: "unknown",
			Detail:         strings.Join(allCfgs[:minInt(len(allCfgs), 6)], "；"),
		})
	}
	var allMigs []string
	allMigs = append(allMigs, plan.MigrationOrder...)
	for _, rp := range plan.RepoPlans {
		allMigs = append(allMigs, rp.Migrations...)
	}
	allMigs = relDedupeStrings(allMigs, 20)
	if len(allMigs) > 0 {
		entries = append(entries, domain.ReleaseRollbackEntry{
			Kind:           "migration",
			Name:           "SQL / 数据变更核查",
			BaselineSource: "unknown",
			Detail:         "确认是否需要保留兼容表结构或执行逆向回滚脚本（严禁盲目 DROP/DELETE）：" + strings.Join(allMigs[:minInt(len(allMigs), 4)], "；"),
		})
	}
	return entries
}

func buildDeployMarkerInstructions(steps []domain.ReleasePipelineStep, checks []domain.ReleaseVerifyCheckItem, gateHighRisk bool) string {
	var sb strings.Builder
	sb.WriteString("\n\n## 发布流水线进度、基线快照与回归同步规范\n")
	sb.WriteString("每开始、完成、卡点等待或失败某个步骤时，请单独输出一行标记：\n")
	sb.WriteString("- 开始步骤：`[REL_STEP:start:<stepId>]`\n")
	sb.WriteString("- 完成步骤：`[REL_STEP:done:<stepId>|简短结果]`\n")
	sb.WriteString("- 失败报错：`[REL_STEP:fail:<stepId>|失败原因]`\n")
	if gateHighRisk {
		sb.WriteString("- **高危卡点**：遇到标记「需人工放行」的步骤时，请先输出变更预览与 `[REL_STEP:gate:<stepId>|待放行说明]` 并暂停，待用户确认放行后再执行。\n")
	}
	sb.WriteString("- **发前真实线上基线快照（供可靠回滚使用）**：在 `preflight` 阶段合入/发布前，请采集每个涉及服务当前生产运行镜像与上一成功流水线号、以及涉及 Apollo 应用的当前发布版本，逐条输出：\n")
	sb.WriteString("  - `[REL_BASELINE:service:<服务名>|image=<当前生产镜像> pipeline=<上次成功流水线号> commit=<旧commit>]`\n")
	sb.WriteString("  - `[REL_BASELINE:config:<应用名>|apollo_release=<当前发布ID>]`\n")
	if len(steps) > 0 {
		sb.WriteString("\n步骤 ID 清单：\n")
		for _, st := range steps {
			gateTag := ""
			if st.RequiresGate {
				gateTag = "（高危·需人工放行）"
			}
			sb.WriteString(fmt.Sprintf("- `%s`：%s%s\n", st.ID, st.Title, gateTag))
		}
	}
	if len(checks) > 0 {
		sb.WriteString("\n上线后请对以下回归项执行**只读自动验证**（严禁在生产环境执行新增/修改/删除/上传等写操作，不制造脏数据）：\n")
		sb.WriteString("- 验证通过输出：`[REL_CHECK:done:<checkId>|简短实测证据]`\n")
		sb.WriteString("- 发现异常输出：`[REL_CHECK:fail:<checkId>|异常现象]`\n")
		sb.WriteString("- 涉及生产写操作需人工确认输出：`[REL_CHECK:manual:<checkId>|涉及写操作，建议人工确认]`\n")
		for _, ch := range checks {
			catTag := "（只读自动测）"
			if ch.Category == "manual_write" {
				catTag = "（写操作·勿改生产数据，标记 manual 交人工）"
			}
			sb.WriteString(fmt.Sprintf("- `%s`：%s %s\n", ch.ID, ch.Text, catTag))
		}
	}
	return sb.String()
}

func computeReleasePipelineETA(steps []domain.ReleasePipelineStep, now time.Time) (completed, total, estTotalSec, estRemSec int, overdueID, waitingGateID string) {
	total = len(steps)
	for _, st := range steps {
		est := st.EstDurationSec
		if est <= 0 {
			est = 90
		}
		estTotalSec += est
		switch st.Status {
		case "done", "skipped":
			completed++
		case "waiting_gate":
			if waitingGateID == "" {
				waitingGateID = st.ID
			}
			estRemSec += est
		case "running":
			rem := est
			if st.StartedAt != nil && !st.StartedAt.IsZero() {
				elapsed := int(now.Sub(*st.StartedAt).Seconds())
				if elapsed < 0 {
					elapsed = 0
				}
				rem = est - elapsed
				if rem < 15 {
					rem = 15
				}
				threshold := int(float64(est) * 1.5)
				if threshold < 90 {
					threshold = 90
				}
				if elapsed > threshold && overdueID == "" {
					overdueID = st.ID
				}
			}
			estRemSec += rem
		case "failed":
			estRemSec += est
		default: // pending
			estRemSec += est
		}
	}
	return
}

type parsedScreenStep struct {
	Title  string
	Status string // done | running | pending | failed
}

func stripANSIForRel(s string) string {
	return relANSICodeRe.ReplaceAllString(s, "")
}

// parseLiveChecklistFromScreen extracts the agent's live step checklist (e.g. Antigravity/Orca "1/7 steps" tree)
// so even an already-running deploy task started before v0.1.94 gets live visual progress & ETA with zero interruption!
func parseLiveChecklistFromScreen(screen string) []parsedScreenStep {
	if len(screen) > 16384 {
		screen = screen[len(screen)-16384:]
	}
	clean := strings.ReplaceAll(stripANSIForRel(screen), "\r\n", "\n")
	lines := strings.Split(clean, "\n")

	parseLine := func(raw string) (parsedScreenStep, bool, bool) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return parsedScreenStep{}, false, false
		}
		indented := strings.HasPrefix(raw, "  ") || strings.HasPrefix(raw, "\t") ||
			strings.HasPrefix(trimmed, "└") || strings.HasPrefix(trimmed, "├") || strings.HasPrefix(trimmed, "│")
		s := strings.TrimLeft(trimmed, "└├│─ ")
		status := ""
		rest := ""
		switch {
		case strings.HasPrefix(s, "✓ "):
			status, rest = "done", strings.TrimSpace(strings.TrimPrefix(s, "✓ "))
		case strings.HasPrefix(s, "✔ "):
			status, rest = "done", strings.TrimSpace(strings.TrimPrefix(s, "✔ "))
		case strings.HasPrefix(s, "[x] ") || strings.HasPrefix(s, "[X] "):
			status, rest = "done", strings.TrimSpace(s[4:])
		case strings.HasPrefix(s, "● "):
			status, rest = "running", strings.TrimSpace(strings.TrimPrefix(s, "● "))
		case strings.HasPrefix(s, "◉ "):
			status, rest = "running", strings.TrimSpace(strings.TrimPrefix(s, "◉ "))
		case strings.HasPrefix(s, "▶ "):
			status, rest = "running", strings.TrimSpace(strings.TrimPrefix(s, "▶ "))
		case strings.HasPrefix(s, "○ "):
			status, rest = "pending", strings.TrimSpace(strings.TrimPrefix(s, "○ "))
		case strings.HasPrefix(s, "◯ "):
			status, rest = "pending", strings.TrimSpace(strings.TrimPrefix(s, "◯ "))
		case strings.HasPrefix(s, "[ ] "):
			status, rest = "pending", strings.TrimSpace(s[4:])
		case strings.HasPrefix(s, "✗ ") || strings.HasPrefix(s, "✘ "):
			status, rest = "failed", strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "✗ "), "✘ "))
		default:
			return parsedScreenStep{}, false, indented
		}
		if rest == "" || relToolBulletSkipRe.MatchString(rest) || len([]rune(rest)) > 120 {
			return parsedScreenStep{}, false, indented
		}
		return parsedScreenStep{Title: rest, Status: status}, true, indented
	}

	// Prefer the LAST block anchored under an explicit "X/Y steps" header (Antigravity/Orca live checklist)
	lastHeaderIdx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if relStepsHeaderRe.MatchString(lines[i]) {
			lastHeaderIdx = i
			break
		}
	}
	if lastHeaderIdx >= 0 {
		var found []parsedScreenStep
		for i := lastHeaderIdx + 1; i < len(lines) && i <= lastHeaderIdx+24; i++ {
			if st, ok, _ := parseLine(lines[i]); ok {
				found = append(found, st)
			} else if len(found) > 0 && strings.TrimSpace(lines[i]) != "" {
				// Allow wrapped continuation line of header before first item, stop after checklist ends
				break
			}
		}
		if len(found) >= 2 {
			return found
		}
	}

	// Fallback: find the last contiguous indented checklist block (>= 2 items)
	var best []parsedScreenStep
	var cur []parsedScreenStep
	for _, ln := range lines {
		if st, ok, indented := parseLine(ln); ok && indented {
			cur = append(cur, st)
		} else {
			if len(cur) >= 2 {
				best = append([]parsedScreenStep(nil), cur...)
			}
			cur = cur[:0]
		}
	}
	if len(cur) >= 2 {
		best = append([]parsedScreenStep(nil), cur...)
	}
	return best
}

type relCompletedDuration struct {
	step domain.ReleasePipelineStep
	sec  int
}

func syncParsedScreenStepsLocked(cur *domain.Task, parsed []parsedScreenStep, stats map[string]domain.ReleaseStepDurationStat, now time.Time) (bool, []relCompletedDuration) {
	if cur == nil || cur.Release == nil || len(parsed) < 2 {
		return false, nil
	}
	// Never overwrite explicit marker/manual steps that already tracked progress unless existing steps came from screen or all pending plan!
	hasExplicitPlanProgress := false
	for _, st := range cur.Release.PipelineSteps {
		if st.Source == "plan" && st.Status != "pending" {
			hasExplicitPlanProgress = true
			break
		}
	}
	if hasExplicitPlanProgress {
		return false, nil
	}

	prevByTitle := map[string]domain.ReleasePipelineStep{}
	for _, st := range cur.Release.PipelineSteps {
		prevByTitle[strings.ToLower(strings.TrimSpace(st.Title))] = st
	}

	nextSteps := make([]domain.ReleasePipelineStep, 0, len(parsed))
	var completedDurs []relCompletedDuration
	changed := len(cur.Release.PipelineSteps) != len(parsed)
	for i, ps := range parsed {
		key := strings.ToLower(strings.TrimSpace(ps.Title))
		prev, existed := prevByTitle[key]
		if existed && prev.Source == "manual" {
			// Respect user's manual step override while continuing to sync other live screen steps!
			nextSteps = append(nextSteps, prev)
			continue
		}
		kind, repo := inferReleaseStepKindFromTitle(ps.Title)
		est, fromHist := estimateReleaseStepSec(stats, kind, repo, ps.Title)
		st := domain.ReleasePipelineStep{
			ID:             fmt.Sprintf("live_%d", i+1),
			Kind:           kind,
			Title:          ps.Title,
			Repo:           repo,
			Status:         ps.Status,
			EstDurationSec: est,
			EstFromHistory: fromHist,
			Source:         "screen",
		}
		if existed {
			st.ID = prev.ID
			st.StartedAt = prev.StartedAt
			st.FinishedAt = prev.FinishedAt
			st.ActualSec = prev.ActualSec
			st.Message = prev.Message
			st.GateApproved = prev.GateApproved
			if prev.Status != ps.Status || prev.Title != ps.Title {
				changed = true
			}
		} else {
			changed = true
		}
		if ps.Status == "running" && st.StartedAt == nil {
			tCopy := now
			if i == 0 && cur.StartedAt != nil && !cur.StartedAt.IsZero() {
				tCopy = *cur.StartedAt
			}
			st.StartedAt = &tCopy
			changed = true
		}
		if ps.Status == "done" && st.FinishedAt == nil {
			tCopy := now
			st.FinishedAt = &tCopy
			if st.StartedAt != nil && !st.StartedAt.IsZero() {
				sec := int(now.Sub(*st.StartedAt).Seconds())
				if sec >= 5 {
					st.ActualSec = sec
					completedDurs = append(completedDurs, relCompletedDuration{step: st, sec: sec})
				}
			}
			changed = true
		}
		nextSteps = append(nextSteps, st)
	}
	if !changed {
		return false, nil
	}
	cur.Release.PipelineSteps = nextSteps
	_, _, estTot, estRem, ovID, _ := computeReleasePipelineETA(nextSteps, now)
	cur.Release.EstTotalSec = estTot
	cur.Release.EstRemainingSec = estRem
	cur.Release.OverdueStepID = ovID
	cur.Release.UpdatedAt = now
	return true, completedDurs
}

func (s *Scheduler) recordCompletedStepDurations(ctx context.Context, list []relCompletedDuration) {
	for _, d := range list {
		s.recordReleaseStepDuration(ctx, d.step, d.sec)
	}
}

func parseBaselineKV(spec string) (image, pipelineRun, commit, configVer string) {
	for _, tok := range strings.Fields(spec) {
		kv := strings.SplitN(tok, "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(kv[0]))
		v := strings.Trim(strings.TrimSpace(kv[1]), "`'\",;；")
		if v == "" {
			continue
		}
		switch k {
		case "image", "img", "tag":
			image = v
		case "pipeline", "run", "flow":
			pipelineRun = v
		case "commit", "sha":
			commit = v
		case "apollo_release", "apollo", "config", "release", "ver", "version":
			configVer = v
		}
	}
	if image == "" && pipelineRun == "" && commit == "" && configVer == "" {
		clean := strings.TrimSpace(spec)
		if clean != "" {
			image = clean
		}
	}
	return
}

func applyCheckMatchesLocked(cur *domain.Task, checkMatches [][]string, now time.Time) bool {
	if cur == nil || cur.Release == nil || len(checkMatches) == 0 {
		return false
	}
	changed := false
	for _, m := range checkMatches {
		verb := strings.ToLower(strings.TrimSpace(m[1]))
		cid := strings.TrimSpace(m[2])
		ev := strings.TrimSpace(m[3])
		for i := range cur.Release.VerifyChecklist {
			ch := &cur.Release.VerifyChecklist[i]
			if !strings.EqualFold(ch.ID, cid) && strconv.Itoa(i+1) != cid {
				continue
			}
			nextChecked := ch.Checked
			nextStatus := ch.Status
			switch verb {
			case "done":
				nextChecked = true
				nextStatus = "passed"
			case "fail":
				nextChecked = false
				nextStatus = "failed"
			case "manual":
				nextChecked = false
				nextStatus = "skipped_manual"
			case "undo":
				nextChecked = false
				nextStatus = "pending"
			}
			if ch.Checked != nextChecked || ch.Status != nextStatus || (ev != "" && ch.Evidence != ev) {
				ch.Checked = nextChecked
				ch.Status = nextStatus
				if ev != "" {
					ch.Evidence = ev
				}
				if nextChecked {
					tCopy := now
					ch.CheckedAt = &tCopy
				} else {
					ch.CheckedAt = nil
				}
				changed = true
			}
			break
		}
	}
	return changed
}

// tryIngestReleasePipelineMarkers parses live [REL_STEP:...], [REL_CHECK:...], [REL_BASELINE:...], or native agent step checklists
// from streaming output/terminal screens of deploy/rollback/regression tasks without ever interrupting the running agent.
func (s *Scheduler) tryIngestReleasePipelineMarkers(ctx context.Context, taskID, text string) {
	if s == nil || s.store == nil || strings.TrimSpace(taskID) == "" || strings.TrimSpace(text) == "" {
		return
	}
	hasExplicit := strings.Contains(text, "[REL_STEP:") || strings.Contains(text, "[REL_CHECK:") || strings.Contains(text, "[REL_BASELINE:")
	hasChecklistHint := strings.Contains(text, " steps") || strings.Contains(text, "✓ ") || strings.Contains(text, "● ") || strings.Contains(text, "○ ")
	if !hasExplicit && !hasChecklistHint {
		return
	}
	// Fast O(1) in-memory filter so normal (non-deploy) running tasks NEVER hit SQLite on terminal ticks!
	if cached, ok := s.relTaskModeCache.Load(taskID); ok {
		if cached == "none" {
			return
		}
	} else {
		t, err := s.store.GetTask(ctx, taskID)
		if err != nil || t == nil {
			return
		}
		dm := ""
		if t.Release != nil {
			dm = strings.ToLower(strings.TrimSpace(t.Release.DeployMode))
		}
		if dm != "deploy" && dm != "rollback" && dm != "regression" {
			s.relTaskModeCache.Store(taskID, "none")
			return
		}
		s.relTaskModeCache.Store(taskID, dm)
	}

	var parsedScreen []parsedScreenStep
	if hasChecklistHint {
		parsedScreen = parseLiveChecklistFromScreen(text)
	}
	var stepMatches, checkMatches, baselineMatches [][]string
	if hasExplicit {
		stepMatches = relStepMarkerRe.FindAllStringSubmatch(text, -1)
		checkMatches = relCheckMarkerRe.FindAllStringSubmatch(text, -1)
		baselineMatches = relBaselineMarkerRe.FindAllStringSubmatch(text, -1)
	}
	if len(stepMatches) == 0 && len(checkMatches) == 0 && len(baselineMatches) == 0 && len(parsedScreen) < 2 {
		return
	}

	// Build a compact signature of parsed markers + live checklist so unchanged 2s terminal ticks skip SQLite completely!
	var sigBuilder strings.Builder
	for _, m := range stepMatches {
		sigBuilder.WriteString("S:")
		sigBuilder.WriteString(m[1])
		sigBuilder.WriteByte(':')
		sigBuilder.WriteString(m[2])
		sigBuilder.WriteByte(':')
		sigBuilder.WriteString(m[3])
		sigBuilder.WriteByte(';')
	}
	for _, m := range checkMatches {
		sigBuilder.WriteString("C:")
		sigBuilder.WriteString(m[1])
		sigBuilder.WriteByte(':')
		sigBuilder.WriteString(m[2])
		sigBuilder.WriteByte(':')
		sigBuilder.WriteString(m[3])
		sigBuilder.WriteByte(';')
	}
	for _, m := range baselineMatches {
		sigBuilder.WriteString("B:")
		sigBuilder.WriteString(m[1])
		sigBuilder.WriteByte(':')
		sigBuilder.WriteString(m[2])
		sigBuilder.WriteByte(':')
		sigBuilder.WriteString(m[3])
		sigBuilder.WriteByte(';')
	}
	for _, ps := range parsedScreen {
		sigBuilder.WriteString("P:")
		sigBuilder.WriteString(ps.Status)
		sigBuilder.WriteByte(':')
		sigBuilder.WriteString(ps.Title)
		sigBuilder.WriteByte(';')
	}
	sig := sigBuilder.String()
	if prev, ok := s.relLastMarkerSig.Load(taskID); ok && prev == sig {
		return
	}

	now := time.Now().UTC()
	stats := s.loadReleaseStepDurations(ctx)

	var mutated bool
	var mirrorDeployTaskID string
	var completedDurs []relCompletedDuration
	_, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Release == nil {
			return false, nil
		}
		if cur.Release.DeployMode == "regression" && strings.TrimSpace(cur.Release.DeployTaskID) != "" {
			mirrorDeployTaskID = strings.TrimSpace(cur.Release.DeployTaskID)
		}
		changed := false
		for _, m := range stepMatches {
			verb := strings.ToLower(strings.TrimSpace(m[1]))
			sid := strings.TrimSpace(m[2])
			msg := strings.TrimSpace(m[3])
			idx := -1
			for i := range cur.Release.PipelineSteps {
				if strings.EqualFold(cur.Release.PipelineSteps[i].ID, sid) || strings.EqualFold(cur.Release.PipelineSteps[i].Repo, sid) {
					idx = i
					break
				}
			}
			if idx < 0 {
				continue
			}
			st := &cur.Release.PipelineSteps[idx]
			nextStatus := st.Status
			switch verb {
			case "start":
				nextStatus = "running"
				if st.StartedAt == nil {
					tCopy := now
					st.StartedAt = &tCopy
				}
			case "gate":
				if !st.GateApproved {
					nextStatus = "waiting_gate"
				}
			case "done":
				nextStatus = "done"
				if st.FinishedAt == nil {
					tCopy := now
					st.FinishedAt = &tCopy
					if st.StartedAt != nil && !st.StartedAt.IsZero() {
						sec := int(now.Sub(*st.StartedAt).Seconds())
						if sec >= 5 {
							st.ActualSec = sec
							completedDurs = append(completedDurs, relCompletedDuration{step: *st, sec: sec})
						}
					}
				}
			case "fail":
				nextStatus = "failed"
				tCopy := now
				st.FinishedAt = &tCopy
			case "skip":
				nextStatus = "skipped"
			}
			if st.Status != nextStatus || (msg != "" && st.Message != msg) || st.Source != "marker" {
				st.Status = nextStatus
				if msg != "" {
					st.Message = msg
				}
				st.Source = "marker"
				changed = true
			}
		}
		if applyCheckMatchesLocked(cur, checkMatches, now) {
			changed = true
		}
		for _, m := range baselineMatches {
			bKind := strings.ToLower(strings.TrimSpace(m[1]))
			bName := strings.TrimSpace(m[2])
			bSpec := strings.TrimSpace(m[3])
			img, pipeRun, cmt, cfgVer := parseBaselineKV(bSpec)
			matched := false
			for i := range cur.Release.RollbackPlan {
				rb := &cur.Release.RollbackPlan[i]
				if bKind == "config" && rb.Kind == "config" {
					matched = true
				} else if strings.EqualFold(rb.Name, bName) {
					matched = true
				}
				if matched {
					if img != "" && rb.PrevImage != img {
						rb.PrevImage = img
						changed = true
					}
					if pipeRun != "" && rb.PrevPipelineRun != pipeRun {
						rb.PrevPipelineRun = pipeRun
						changed = true
					}
					if cmt != "" && rb.PrevCommit != cmt {
						rb.PrevCommit = cmt
						changed = true
					}
					if cfgVer != "" {
						entryTxt := bName + ":" + cfgVer
						if !strings.Contains(rb.PrevConfigVer, entryTxt) {
							if rb.PrevConfigVer != "" {
								rb.PrevConfigVer += "；" + entryTxt
							} else {
								rb.PrevConfigVer = entryTxt
							}
							changed = true
						}
					}
					if rb.BaselineSource != "live_snapshot" {
						rb.BaselineSource = "live_snapshot"
						changed = true
					}
					break
				}
			}
			if !matched && bName != "" && !relIsNoiseRepoName(bName) {
				cur.Release.RollbackPlan = append(cur.Release.RollbackPlan, domain.ReleaseRollbackEntry{
					Kind:            bKind,
					Name:            bName,
					PrevCommit:      cmt,
					PrevImage:       img,
					PrevPipelineRun: pipeRun,
					PrevConfigVer:   cfgVer,
					BaselineSource:  "live_snapshot",
					Detail:          fmt.Sprintf("已采集发前实机基线：%s", bSpec),
				})
				changed = true
			}
		}
		if len(parsedScreen) >= 2 && cur.Release.DeployMode != "regression" {
			if scChanged, durs := syncParsedScreenStepsLocked(cur, parsedScreen, stats, now); scChanged {
				changed = true
				completedDurs = append(completedDurs, durs...)
			}
		}
		if changed {
			_, _, estTot, estRem, ovID, _ := computeReleasePipelineETA(cur.Release.PipelineSteps, now)
			cur.Release.EstTotalSec = estTot
			cur.Release.EstRemainingSec = estRem
			cur.Release.OverdueStepID = ovID
			cur.Release.UpdatedAt = now
			mutated = true
		}
		return changed, nil
	})
	// Mirror regression checklist results from a standalone regression task back onto its parent deploy task!
	if mirrorDeployTaskID != "" && len(checkMatches) > 0 {
		_, _ = s.store.UpdateTask(ctx, mirrorDeployTaskID, func(parent *domain.Task) (bool, error) {
			if applyCheckMatchesLocked(parent, checkMatches, now) {
				parent.Release.UpdatedAt = now
				mutated = true
				return true, nil
			}
			return false, nil
		})
	}
	if err == nil {
		s.relLastMarkerSig.Store(taskID, sig)
	}
	if len(completedDurs) > 0 {
		s.recordCompletedStepDurations(ctx, completedDurs)
	}
	if mutated {
		s.emit("state:changed", nil)
	}
}

func relNeedsReleaseStepReconcile(t *domain.Task) bool {
	if t == nil || t.Release == nil {
		return false
	}
	dm := strings.ToLower(strings.TrimSpace(t.Release.DeployMode))
	if dm != "deploy" && dm != "rollback" {
		return false
	}
	for _, rb := range t.Release.RollbackPlan {
		if rb.Kind == "service" && relIsNoiseRepoName(rb.Name) {
			return true
		}
		if rb.BaselineSource == "" {
			return true
		}
	}
	for _, ch := range t.Release.VerifyChecklist {
		if ch.Category == "" || (!ch.Checked && relIsNoiseVerifyPoint(ch.Text)) {
			return true
		}
	}
	steps := t.Release.PipelineSteps
	if len(steps) == 0 {
		return false
	}
	hasRunning := false
	hasPending := false
	hasFailedOrGate := false
	hasExplicitTracking := false
	for _, st := range steps {
		if st.Kind == "service" && st.Source == "plan" && strings.TrimSpace(st.Repo) != "" && relIsNoiseRepoName(st.Repo) {
			return true
		}
		if st.Status == "running" {
			hasRunning = true
		}
		if st.Status == "pending" {
			hasPending = true
		}
		if st.Status == "failed" || st.Status == "waiting_gate" {
			hasFailedOrGate = true
		}
		if st.Status == "done" || st.Status == "skipped" || st.Source == "marker" || st.Source == "screen" || st.Source == "manual" {
			hasExplicitTracking = true
		}
	}
	switch t.Status {
	case domain.StatusDone:
		return hasRunning || hasPending || t.Release.OverdueStepID != "" || t.Release.EstRemainingSec > 0
	case domain.StatusReview:
		if hasRunning || t.Release.OverdueStepID != "" {
			return true
		}
		if !hasFailedOrGate && !hasExplicitTracking && hasPending {
			return true
		}
	case domain.StatusFailed, domain.StatusCancelled:
		return hasRunning || t.Release.OverdueStepID != ""
	}
	return false
}

// reconcileReleasePipelineOnTaskIdleLocked cleans noise service entries and reconciles stale running/plan steps
// once a deploy/rollback task finishes (StatusReview / StatusDone / StatusFailed) so timers never keep ticking
// "耗时偏长" after the agent has already completed execution.
func reconcileReleasePipelineOnTaskIdleLocked(cur *domain.Task, now time.Time) (bool, []relCompletedDuration) {
	if cur == nil || cur.Release == nil {
		return false, nil
	}
	dm := strings.ToLower(strings.TrimSpace(cur.Release.DeployMode))
	if dm != "deploy" && dm != "rollback" {
		return false, nil
	}
	changed := false
	var completedDurs []relCompletedDuration

	// 1. Strip non-service placeholder repos (e.g. "文档", "worktree") from existing persisted steps & rollback plan.
	if len(cur.Release.PipelineSteps) > 0 {
		filtered := cur.Release.PipelineSteps[:0]
		for _, st := range cur.Release.PipelineSteps {
			if st.Kind == "service" && st.Source == "plan" && strings.TrimSpace(st.Repo) != "" && relIsNoiseRepoName(st.Repo) {
				changed = true
				continue
			}
			filtered = append(filtered, st)
		}
		cur.Release.PipelineSteps = filtered
	}
	if len(cur.Release.RollbackPlan) > 0 {
		filteredRb := cur.Release.RollbackPlan[:0]
		for _, rb := range cur.Release.RollbackPlan {
			if rb.Kind == "service" && relIsNoiseRepoName(rb.Name) {
				changed = true
				continue
			}
			if rb.BaselineSource == "" {
				if rb.PrevImage != "" || rb.PrevPipelineRun != "" || rb.PrevConfigVer != "" {
					rb.BaselineSource = "live_snapshot"
				} else if rb.PrevCommit != "" {
					rb.BaselineSource = "release_history"
				} else {
					rb.BaselineSource = "unknown"
				}
				changed = true
			}
			filteredRb = append(filteredRb, rb)
		}
		cur.Release.RollbackPlan = filteredRb
	}
	if len(cur.Release.VerifyChecklist) > 0 {
		filteredChk := make([]domain.ReleaseVerifyCheckItem, 0, len(cur.Release.VerifyChecklist))
		for _, ch := range cur.Release.VerifyChecklist {
			if !ch.Checked && relIsNoiseVerifyPoint(ch.Text) {
				changed = true
				continue
			}
			if ch.Category == "" {
				ch.Category = relClassifyVerifyPoint(ch.Text)
				changed = true
			}
			if ch.Status == "" {
				if ch.Checked {
					ch.Status = "passed"
				} else {
					ch.Status = "pending"
				}
				changed = true
			}
			filteredChk = append(filteredChk, ch)
		}
		if len(filteredChk) > 0 {
			cur.Release.VerifyChecklist = filteredChk
		}
	}

	steps := cur.Release.PipelineSteps
	if len(steps) == 0 {
		return changed, nil
	}

	hasFailedOrGate := false
	hasExplicitTracking := false
	for _, st := range steps {
		if st.Status == "failed" || st.Status == "waiting_gate" {
			hasFailedOrGate = true
		}
		if st.Status == "done" || st.Status == "skipped" || st.Source == "marker" || st.Source == "screen" || st.Source == "manual" {
			hasExplicitTracking = true
		}
	}

	switch cur.Status {
	case domain.StatusDone:
		for i := range steps {
			st := &steps[i]
			if st.Status == "done" || st.Status == "skipped" || st.Status == "failed" {
				continue
			}
			wasRunning := st.Status == "running"
			st.Status = "done"
			tCopy := now
			st.FinishedAt = &tCopy
			if wasRunning && st.StartedAt != nil && !st.StartedAt.IsZero() && hasExplicitTracking {
				sec := int(now.Sub(*st.StartedAt).Seconds())
				if sec >= 5 {
					st.ActualSec = sec
					completedDurs = append(completedDurs, relCompletedDuration{step: *st, sec: sec})
				}
			} else if !hasExplicitTracking {
				st.StartedAt = nil
			}
			changed = true
		}
	case domain.StatusReview:
		if hasFailedOrGate {
			for i := range steps {
				if steps[i].Status == "running" {
					steps[i].Status = "pending"
					steps[i].StartedAt = nil
					changed = true
				}
			}
		} else if !hasExplicitTracking {
			// Legacy / uninstrumented run that never emitted [REL_STEP] markers and has now completed cleanly into 待验收.
			for i := range steps {
				st := &steps[i]
				if st.Status == "done" || st.Status == "skipped" {
					continue
				}
				st.Status = "done"
				st.StartedAt = nil
				tCopy := now
				st.FinishedAt = &tCopy
				changed = true
			}
		} else {
			// Instrumented run finished a turn cleanly into 待验收: close any still-running step so its timer stops.
			for i := range steps {
				st := &steps[i]
				if st.Status != "running" {
					continue
				}
				st.Status = "done"
				tCopy := now
				st.FinishedAt = &tCopy
				if st.StartedAt != nil && !st.StartedAt.IsZero() {
					sec := int(now.Sub(*st.StartedAt).Seconds())
					if sec >= 5 {
						st.ActualSec = sec
						completedDurs = append(completedDurs, relCompletedDuration{step: *st, sec: sec})
					}
				}
				changed = true
			}
		}
	case domain.StatusFailed:
		hasExplicitFail := false
		for _, st := range steps {
			if st.Status == "failed" {
				hasExplicitFail = true
				break
			}
		}
		for i := range steps {
			if steps[i].Status != "running" {
				continue
			}
			if !hasExplicitFail {
				steps[i].Status = "failed"
				if steps[i].Message == "" && strings.TrimSpace(cur.LastError) != "" {
					steps[i].Message = strings.TrimSpace(cur.LastError)
				}
				hasExplicitFail = true
			} else {
				steps[i].Status = "pending"
			}
			steps[i].StartedAt = nil
			changed = true
		}
	case domain.StatusCancelled:
		for i := range steps {
			if steps[i].Status == "running" {
				steps[i].Status = "pending"
				steps[i].StartedAt = nil
				changed = true
			}
		}
	}

	_, _, estTot, estRem, ovID, _ := computeReleasePipelineETA(steps, now)
	if cur.Status != domain.StatusRunning {
		ovID = ""
	}
	if cur.Status == domain.StatusDone {
		estRem = 0
	}
	if cur.Release.EstTotalSec != estTot || cur.Release.EstRemainingSec != estRem || cur.Release.OverdueStepID != ovID {
		cur.Release.EstTotalSec = estTot
		cur.Release.EstRemainingSec = estRem
		cur.Release.OverdueStepID = ovID
		changed = true
	}
	if changed {
		cur.Release.UpdatedAt = now
	}
	return changed, completedDurs
}

func (s *Scheduler) reconcileReleasePipelineOnTaskIdle(ctx context.Context, taskID string) {
	if s == nil || s.store == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	if cached, ok := s.relTaskModeCache.Load(taskID); ok && cached == "none" {
		return
	}
	now := time.Now().UTC()
	var completedDurs []relCompletedDuration
	_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Release == nil {
			s.relTaskModeCache.Store(taskID, "none")
			return false, nil
		}
		dm := strings.ToLower(strings.TrimSpace(cur.Release.DeployMode))
		if dm != "deploy" && dm != "rollback" {
			s.relTaskModeCache.Store(taskID, "none")
			return false, nil
		}
		s.relTaskModeCache.Store(taskID, dm)
		changed, durs := reconcileReleasePipelineOnTaskIdleLocked(cur, now)
		completedDurs = append(completedDurs, durs...)
		return changed, nil
	})
	if len(completedDurs) > 0 {
		s.recordCompletedStepDurations(ctx, completedDurs)
	}
}

// backfillActiveDeployTasks non-destructively hydrates missing PipelineSteps, VerifyChecklist, and RollbackPlan
// ONCE for already-running deploy tasks started before v0.1.94, and reconciles stale steps once finished,
// with zero-alloc O(N) fast exit when nothing needs backfill/reconcile.
func (s *Scheduler) backfillActiveDeployTasks(ctx context.Context, tasks []domain.Task) {
	if s == nil || s.store == nil || len(tasks) == 0 {
		return
	}
	var candidateIdxs []int
	for i := range tasks {
		t := &tasks[i]
		if t.Release == nil {
			continue
		}
		dm := strings.ToLower(strings.TrimSpace(t.Release.DeployMode))
		if dm != "deploy" && dm != "rollback" {
			continue
		}
		if t.Status == domain.StatusArchived {
			continue
		}
		needSteps := len(t.Release.PipelineSteps) == 0 && t.Status != domain.StatusCancelled
		needChecks := dm == "deploy" && len(t.Release.VerifyChecklist) == 0 && len(t.Release.SourceTaskIDs) > 0 && t.Status != domain.StatusCancelled
		needRollback := dm == "deploy" && len(t.Release.RollbackPlan) == 0 && len(t.Release.SourceTaskIDs) > 0 && t.Status != domain.StatusCancelled
		needReconcile := relNeedsReleaseStepReconcile(t)
		if !needSteps && !needChecks && !needRollback && !needReconcile {
			s.relBackfilledTasks.Store(t.ID, string(t.Status))
			continue
		}
		if cachedSt, ok := s.relBackfilledTasks.Load(t.ID); ok && cachedSt == string(t.Status) && !needReconcile {
			continue
		}
		candidateIdxs = append(candidateIdxs, i)
	}
	if len(candidateIdxs) == 0 {
		return
	}

	stats := s.loadReleaseStepDurations(ctx)
	now := time.Now().UTC()
	taskByID := make(map[string]domain.Task, len(tasks))
	for _, t := range tasks {
		taskByID[t.ID] = t
	}
	for _, idx := range candidateIdxs {
		t := &tasks[idx]
		dm := strings.ToLower(strings.TrimSpace(t.Release.DeployMode))
		needSteps := len(t.Release.PipelineSteps) == 0 && t.Status != domain.StatusCancelled
		needChecks := dm == "deploy" && len(t.Release.VerifyChecklist) == 0 && len(t.Release.SourceTaskIDs) > 0 && t.Status != domain.StatusCancelled
		needRollback := dm == "deploy" && len(t.Release.RollbackPlan) == 0 && len(t.Release.SourceTaskIDs) > 0 && t.Status != domain.StatusCancelled

		var parsedScreen []parsedScreenStep
		if needSteps {
			if scr, err := s.store.GetTaskScreen(ctx, t.ID); err == nil && scr != "" {
				parsedScreen = parseLiveChecklistFromScreen(scr)
			}
		}

		var synthPlan domain.ReleaseAnalysisResult
		if needChecks || needRollback || (needSteps && len(parsedScreen) < 2) {
			var linked []domain.Task
			for _, sid := range t.Release.SourceTaskIDs {
				if st, ok := taskByID[sid]; ok {
					linked = append(linked, st)
				}
			}
			synthPlan = relSynthesizePlanFromTasks(linked)
		}

		var completedDurs []relCompletedDuration
		_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			if cur.Release == nil {
				return false, nil
			}
			changed := false
			if len(parsedScreen) >= 2 {
				if scChanged, durs := syncParsedScreenStepsLocked(cur, parsedScreen, stats, now); scChanged {
					changed = true
					completedDurs = append(completedDurs, durs...)
				}
			} else if len(cur.Release.PipelineSteps) == 0 && len(synthPlan.RepoPlans) > 0 {
				steps := buildDeployPipelineSteps(stats, synthPlan, false)
				if cur.Status == domain.StatusRunning && len(steps) > 0 {
					steps[0].Status = "running"
					if cur.StartedAt != nil && !cur.StartedAt.IsZero() {
						tCopy := *cur.StartedAt
						steps[0].StartedAt = &tCopy
					} else {
						tCopy := now
						steps[0].StartedAt = &tCopy
					}
				}
				cur.Release.PipelineSteps = steps
				changed = true
			}
			if dm == "deploy" && len(cur.Release.VerifyChecklist) == 0 && len(synthPlan.VerifyChecklist) > 0 {
				cur.Release.VerifyChecklist = buildVerifyChecklistItems(synthPlan)
				changed = true
			}
			if dm == "deploy" && len(cur.Release.RollbackPlan) == 0 && (len(synthPlan.RepoPlans) > 0 || len(synthPlan.ConfigDecisions) > 0) {
				cur.Release.RollbackPlan = buildRollbackPlanEntries(tasks, synthPlan)
				changed = true
			}
			if recChanged, recDurs := reconcileReleasePipelineOnTaskIdleLocked(cur, now); recChanged {
				changed = true
				completedDurs = append(completedDurs, recDurs...)
			}
			if changed {
				_, _, estTot, estRem, ovID, _ := computeReleasePipelineETA(cur.Release.PipelineSteps, now)
				if cur.Status != domain.StatusRunning {
					ovID = ""
				}
				if cur.Status == domain.StatusDone {
					estRem = 0
				}
				cur.Release.EstTotalSec = estTot
				cur.Release.EstRemainingSec = estRem
				cur.Release.OverdueStepID = ovID
				cur.Release.UpdatedAt = now
				*t = *cur
			}
			return changed, nil
		})
		if len(completedDurs) > 0 {
			s.recordCompletedStepDurations(ctx, completedDurs)
		}
		s.relBackfilledTasks.Store(t.ID, string(t.Status))
	}
}

func relSynthesizePlanFromTasks(linked []domain.Task) domain.ReleaseAnalysisResult {
	var plan domain.ReleaseAnalysisResult
	repoMap := map[string]*domain.ReleaseRepoPlan{}
	var repoOrder []string
	var cfgs, migs, checks []string
	for _, t := range linked {
		if t.Release == nil {
			continue
		}
		cfgs = append(cfgs, t.Release.Configs...)
		migs = append(migs, t.Release.Migrations...)
		checks = append(checks, t.Release.VerifyPoints...)
		for _, r := range t.Release.Repos {
			rn := strings.TrimSpace(r.Name)
			if rn == "" {
				continue
			}
			k := strings.ToLower(rn)
			rp, ok := repoMap[k]
			if !ok {
				rp = &domain.ReleaseRepoPlan{Repo: rn, Branch: r.Branch, LatestCommit: r.Commit}
				repoMap[k] = rp
				repoOrder = append(repoOrder, k)
			} else {
				if rp.Branch == "" {
					rp.Branch = r.Branch
				}
				if r.Commit != "" {
					rp.LatestCommit = r.Commit
				}
			}
			rp.TaskTitles = append(rp.TaskTitles, t.Title)
		}
	}
	for _, k := range repoOrder {
		plan.RepoPlans = append(plan.RepoPlans, *repoMap[k])
	}
	plan.ConfigDecisions = relDedupeStrings(cfgs, 24)
	plan.MigrationOrder = relDedupeStrings(migs, 24)
	plan.VerifyChecklist = relDedupeStrings(checks, 24)
	return plan
}

// CheckReleaseDrift performs a fast bounded pre-flight Git check comparing staged/verified commit snapshots
// against current branch HEAD / origin/<branch> so unverified late commits are caught before deploying to prod.
func (s *Scheduler) CheckReleaseDrift(ctx context.Context, req domain.CheckReleaseDriftRequest) (domain.CheckReleaseDriftResult, error) {
	res := domain.CheckReleaseDriftResult{CheckedAt: time.Now().UTC()}
	if s == nil || s.store == nil {
		return res, errors.New("调度器未初始化")
	}
	all, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return res, err
	}
	byID := make(map[string]domain.Task, len(all))
	for _, t := range all {
		byID[t.ID] = t
	}

	targetIDs := req.TaskIDs
	if len(targetIDs) == 0 && strings.TrimSpace(req.VerifyTaskID) != "" {
		if vt, ok := byID[strings.TrimSpace(req.VerifyTaskID)]; ok && vt.Release != nil {
			targetIDs = vt.Release.SourceTaskIDs
		}
	}
	if len(targetIDs) == 0 {
		for _, t := range all {
			if t.Release != nil && t.Release.Stage == domain.ReleaseStagePendingProd && !t.Release.Blocked {
				targetIDs = append(targetIDs, t.ID)
			}
		}
	}

	type repoSnap struct {
		name       string
		dir        string
		branch     string
		commit     string
		latestAt   time.Time
		allCommits map[string]bool
	}
	canonicalToLocal := s.loadCanonicalRepoMap(ctx)
	cfg, _ := s.store.LoadSettings(ctx)
	uniqueRepos := map[string]*repoSnap{}
	resolvedRepoNames := map[string]bool{}
	skippedRepoNames := map[string]string{} // lower(name) -> original name
	for _, id := range targetIDs {
		t, ok := byID[strings.TrimSpace(id)]
		if !ok || t.Release == nil {
			continue
		}
		ts := t.Release.UpdatedAt
		if t.Release.VerifiedAt != nil && t.Release.VerifiedAt.After(ts) {
			ts = *t.Release.VerifiedAt
		} else if t.Release.StagedAt != nil && t.Release.StagedAt.After(ts) {
			ts = *t.Release.StagedAt
		}
		for _, r := range t.Release.Repos {
			rn := strings.TrimSpace(r.Name)
			c := strings.TrimSpace(r.Commit)
			if rn == "" || c == "" {
				continue
			}
			dir, exists := resolveReleaseRepoDir(r, t.RepoPath, canonicalToLocal, cfg.Repos)
			if !exists || dir == "" {
				lk := strings.ToLower(rn)
				if _, seen := skippedRepoNames[lk]; !seen {
					skippedRepoNames[lk] = rn
				}
				continue
			}
			resolvedRepoNames[strings.ToLower(rn)] = true
			cleanDir := filepath.Clean(dir)
			key := strings.ToLower(cleanDir)
			cur, exists := uniqueRepos[key]
			if !exists {
				cur = &repoSnap{
					name:       rn,
					dir:        cleanDir,
					branch:     strings.TrimSpace(r.Branch),
					commit:     c,
					latestAt:   ts,
					allCommits: map[string]bool{strings.ToLower(c): true},
				}
				uniqueRepos[key] = cur
			} else {
				cur.allCommits[strings.ToLower(c)] = true
				if ts.After(cur.latestAt) {
					cur.commit = c
					cur.latestAt = ts
					if strings.TrimSpace(r.Branch) != "" {
						cur.branch = strings.TrimSpace(r.Branch)
					}
				}
			}
		}
	}
	for lk := range resolvedRepoNames {
		delete(skippedRepoNames, lk)
	}
	if len(uniqueRepos) == 0 {
		for _, rn := range skippedRepoNames {
			res.SkippedRepos = append(res.SkippedRepos, rn)
		}
		sort.Strings(res.SkippedRepos)
		return res, nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, rs := range uniqueRepos {
		rs := rs
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			if req.FetchRemote {
				_, _ = relRunGitStatus(probeCtx, rs.dir, "fetch", "--no-tags", "--quiet")
			}
			liveBr, liveHead, ok := relGitBranchAndHead(probeCtx, rs.dir)
			if !ok || liveHead == "" {
				mu.Lock()
				lk := strings.ToLower(rs.name)
				if _, seen := skippedRepoNames[lk]; !seen {
					skippedRepoNames[lk] = rs.name
				}
				mu.Unlock()
				return
			}
			mu.Lock()
			res.CheckedCount++
			mu.Unlock()
			// Prefer origin/<branch> when FetchRemote succeeded and branch is known
			targetRef := "HEAD"
			compareHead := liveHead
			if req.FetchRemote && liveBr != "" && liveBr != "HEAD" {
				candRef := "origin/" + liveBr
				if isSafeGitRefToken(candRef) {
					if remHead, okRem := relRunGitStatus(probeCtx, rs.dir, "rev-parse", "--short=8", candRef); okRem && remHead != "" {
						targetRef = candRef
						compareHead = remHead
					}
				}
			}
			// If ANY task in the current release scope is already at live HEAD (exact or >=7-char SHA prefix),
			// this repo has zero unverified drift!
			if releaseCommitMatchesHead(rs.commit, compareHead) {
				return
			}
			for recorded := range rs.allCommits {
				if releaseCommitMatchesHead(recorded, compareHead) {
					return
				}
			}
			if !isSafeGitRefToken(rs.commit) || !isSafeGitRefToken(targetRef) {
				return
			}
			revRange := rs.commit + ".." + targetRef
			if logOut, okLog := relRunGitStatus(probeCtx, rs.dir, "log", "--oneline", "-n", "6", revRange, "--"); okLog {
				var commits []string
				for _, l := range strings.Split(strings.ReplaceAll(logOut, "\r\n", "\n"), "\n") {
					if l = strings.TrimSpace(l); l != "" {
						commits = append(commits, l)
					}
				}
				if len(commits) > 0 {
					cnt := len(commits)
					if cStr, okC := relRunGitStatus(probeCtx, rs.dir, "rev-list", "--count", revRange, "--"); okC {
						if n, pErr := strconv.Atoi(strings.TrimSpace(cStr)); pErr == nil && n > 0 {
							cnt = n
						}
					}
					mu.Lock()
					res.Items = append(res.Items, domain.ReleaseDriftItem{
						Repo:           rs.name,
						Branch:         fallbackStr(liveBr, rs.branch),
						VerifiedCommit: rs.commit,
						LiveCommit:     compareHead,
						AheadCount:     cnt,
						NewCommits:     commits,
						Warning:        fmt.Sprintf("核对后新增 %d 个提交（%s → %s）", cnt, rs.commit, compareHead),
					})
					res.HasDrift = true
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	for _, rn := range skippedRepoNames {
		res.SkippedRepos = append(res.SkippedRepos, rn)
	}
	sort.Strings(res.SkippedRepos)
	sort.Slice(res.Items, func(i, j int) bool { return res.Items[i].Repo < res.Items[j].Repo })
	return res, nil
}

// resolveReleaseFollowupTargetAndRepo preserves cross-host ownership affinity and avoids blindly copying
// foreign-OS RepoPath values when creating resume or rollback follow-up tasks from a remote-owned deploy task.
func (s *Scheduler) resolveReleaseFollowupTargetAndRepo(ctx context.Context, orig *domain.Task) (targetHostID, repoPath string, repos []domain.ReleaseRepoEntry) {
	if orig == nil {
		return "", "", nil
	}
	if s.isOwnedByOtherHost(orig.OwnerHostID) {
		targetHostID = strings.TrimSpace(orig.OwnerHostID)
	} else if s.isTargetedToOtherHost(orig.TargetHostID) {
		targetHostID = strings.TrimSpace(orig.TargetHostID)
	}
	if orig.Release != nil && len(orig.Release.Repos) > 0 {
		repos = make([]domain.ReleaseRepoEntry, len(orig.Release.Repos))
		copy(repos, orig.Release.Repos)
	}
	origRepo := strings.TrimSpace(orig.RepoPath)
	if targetHostID == "" {
		return "", origRepo, repos
	}
	if origRepo != "" {
		if st, err := os.Stat(origRepo); err == nil && st.IsDir() {
			repoPath = filepath.Clean(origRepo)
		}
	}
	canonicalToLocal := s.loadCanonicalRepoMap(ctx)
	cfg, _ := s.store.LoadSettings(ctx)
	for i := range repos {
		if dir, exists := resolveReleaseRepoDir(repos[i], repoPath, canonicalToLocal, cfg.Repos); exists && dir != "" {
			repos[i].Dir = dir
			if repoPath == "" {
				repoPath = dir
			}
		} else {
			// Clear foreign-OS Dir that does not exist locally while keeping RepoCanonicalID & Name intact.
			repos[i].Dir = ""
		}
	}
	return targetHostID, repoPath, repos
}

// UpdateReleaseStep updates a pipeline step status, approves a high-risk gate (optionally notifying the running agent),
// or toggles a post-deploy verification checklist item.
func (s *Scheduler) UpdateReleaseStep(ctx context.Context, req domain.UpdateReleaseStepRequest) (*domain.Task, error) {
	tid := strings.TrimSpace(req.TaskID)
	if tid == "" {
		return nil, errors.New("taskId 不能为空")
	}
	now := time.Now().UTC()
	var approvedStepTitle string
	var taskWasActive bool
	var completedDurs []relCompletedDuration

	updated, err := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
		if cur.Release == nil {
			return false, errors.New("该任务没有发布流水线状态")
		}
		changed := false
		taskWasActive = cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusReview

		if sid := strings.TrimSpace(req.StepID); sid != "" {
			found := false
			for i := range cur.Release.PipelineSteps {
				st := &cur.Release.PipelineSteps[i]
				if st.ID != sid {
					continue
				}
				found = true
				if req.ApproveGate {
					st.GateApproved = true
					st.Status = "running"
					if st.StartedAt == nil {
						tCopy := now
						st.StartedAt = &tCopy
					}
					if msg := strings.TrimSpace(req.Message); msg != "" {
						st.Message = msg
					} else {
						st.Message = "已人工放行"
					}
					approvedStepTitle = st.Title
					changed = true
				} else if nextSt := strings.ToLower(strings.TrimSpace(req.Status)); nextSt != "" {
					switch nextSt {
					case "pending", "waiting_gate", "running", "done", "failed", "skipped":
						st.Status = nextSt
						if st.Source == "screen" {
							st.Source = "manual"
						}
						if nextSt == "running" && st.StartedAt == nil {
							tCopy := now
							st.StartedAt = &tCopy
						}
						if nextSt == "done" {
							tCopy := now
							st.FinishedAt = &tCopy
							if st.StartedAt != nil && !st.StartedAt.IsZero() {
								sec := int(now.Sub(*st.StartedAt).Seconds())
								if sec >= 5 {
									st.ActualSec = sec
									completedDurs = append(completedDurs, relCompletedDuration{step: *st, sec: sec})
								}
							}
						}
						if nextSt == "failed" {
							tCopy := now
							st.FinishedAt = &tCopy
						}
						if msg := strings.TrimSpace(req.Message); msg != "" {
							st.Message = msg
						}
						changed = true
					default:
						return false, fmt.Errorf("不支持的步骤状态：%q", nextSt)
					}
				}
				break
			}
			if !found {
				return false, errors.New("未找到对应发布步骤")
			}
		}

		if cid := strings.TrimSpace(req.CheckID); cid != "" && req.Checked != nil {
			for i := range cur.Release.VerifyChecklist {
				ch := &cur.Release.VerifyChecklist[i]
				if ch.ID != cid {
					continue
				}
				ch.Checked = *req.Checked
				if ev := strings.TrimSpace(req.Evidence); ev != "" {
					ch.Evidence = ev
				}
				if *req.Checked {
					ch.Status = "passed"
					tCopy := now
					ch.CheckedAt = &tCopy
				} else {
					ch.Status = "pending"
					ch.CheckedAt = nil
				}
				changed = true
				break
			}
		}

		if changed {
			_, _, estTot, estRem, ovID, _ := computeReleasePipelineETA(cur.Release.PipelineSteps, now)
			cur.Release.EstTotalSec = estTot
			cur.Release.EstRemainingSec = estRem
			cur.Release.OverdueStepID = ovID
			cur.Release.UpdatedAt = now
			cur.UpdatedAt = now
		}
		return changed, nil
	})
	if err != nil {
		return nil, err
	}
	if len(completedDurs) > 0 {
		s.recordCompletedStepDurations(ctx, completedDurs)
	}

	// If user approved a waiting high-risk gate while the agent is live, steer the agent immediately!
	notify := true
	if req.NotifyAgent != nil {
		notify = *req.NotifyAgent
	}
	if req.ApproveGate && notify && approvedStepTitle != "" && taskWasActive {
		steerMsg := fmt.Sprintf("已确认放行高危步骤「%s」，请继续执行该步骤及后续发布流程。", approvedStepTitle)
		if err := s.SendSteer(ctx, tid, steerMsg); err != nil {
			_, _ = s.SendTerminalInput(ctx, tid, steerMsg, true, false, false)
		}
	}

	s.emit("state:changed", nil)
	return updated, nil
}

// ResumeReleaseDeploy creates a resumed production deploy task starting from the first failed/incomplete step,
// automatically skipping already-completed steps so the user never has to re-deploy finished services.
func (s *Scheduler) ResumeReleaseDeploy(ctx context.Context, req domain.ResumeReleaseDeployRequest) (*domain.Task, error) {
	did := strings.TrimSpace(req.DeployTaskID)
	if did == "" {
		return nil, errors.New("deployTaskId 不能为空")
	}
	orig, err := s.store.GetTask(ctx, did)
	if err != nil {
		return nil, err
	}
	if orig == nil || orig.Release == nil || orig.Release.DeployMode != "deploy" {
		return nil, errors.New("目标任务不是生产发布任务")
	}

	stepsCopy := make([]domain.ReleasePipelineStep, len(orig.Release.PipelineSteps))
	copy(stepsCopy, orig.Release.PipelineSteps)

	fromID := strings.TrimSpace(req.FromStepID)
	fromIdx := -1
	if fromID != "" {
		for i, st := range stepsCopy {
			if st.ID == fromID {
				fromIdx = i
				break
			}
		}
	}
	if fromIdx < 0 {
		for i, st := range stepsCopy {
			if st.Status == "failed" || st.Status == "running" || st.Status == "waiting_gate" || st.Status == "pending" {
				fromIdx = i
				fromID = st.ID
				break
			}
		}
	}

	var doneTitles []string
	var todoLines []string
	for i := range stepsCopy {
		if fromIdx >= 0 && i < fromIdx {
			if stepsCopy[i].Status != "done" && stepsCopy[i].Status != "skipped" {
				stepsCopy[i].Status = "skipped"
			}
			doneTitles = append(doneTitles, stepsCopy[i].Title)
		} else if stepsCopy[i].Status == "done" || stepsCopy[i].Status == "skipped" {
			doneTitles = append(doneTitles, stepsCopy[i].Title)
		} else {
			stepsCopy[i].Status = "pending"
			stepsCopy[i].StartedAt = nil
			stepsCopy[i].FinishedAt = nil
			stepsCopy[i].Message = ""
			todoLines = append(todoLines, fmt.Sprintf("- `%s`：%s", stepsCopy[i].ID, stepsCopy[i].Title))
		}
	}

	now := time.Now().UTC()
	_, _, estTot, estRem, _, _ := computeReleasePipelineETA(stepsCopy, now)

	var sb strings.Builder
	sb.WriteString("这是一次**断点续发**生产发布任务，请严格跳过已完成步骤，从中断点继续执行。\n")
	if len(doneTitles) > 0 {
		sb.WriteString("\n### 已完成（跳过，勿重复执行）\n")
		for _, dt := range doneTitles {
			sb.WriteString("- ✓ " + dt + "\n")
		}
	}
	if len(todoLines) > 0 {
		sb.WriteString("\n### 待继续执行步骤\n")
		sb.WriteString(strings.Join(todoLines, "\n") + "\n")
	}
	if notes := strings.TrimSpace(req.Notes); notes != "" {
		sb.WriteString("\n### 修复与续发说明\n" + notes + "\n")
	}
	origDesc := orig.Description
	if strings.HasPrefix(origDesc, "这是一次**断点续发**") {
		if idx := strings.Index(origDesc, "\n---\n\n"); idx >= 0 {
			origDesc = origDesc[idx+6:]
		}
	}
	sb.WriteString("\n---\n\n")
	sb.WriteString(origDesc)

	targetHostID, resolvedRepoPath, inheritedRepos := s.resolveReleaseFollowupTargetAndRepo(ctx, orig)
	resumeID := "loc_" + uuid.NewString()[:8]
	resumed := domain.Task{
		ID:           resumeID,
		ExternalID:   resumeID,
		Source:       domain.SourceLocal,
		SourceLabel:  "发版任务",
		Title:        "断点续发：" + strings.TrimPrefix(orig.Title, "断点续发："),
		Description:  sb.String(),
		Priority:     4,
		TargetHostID: targetHostID,
		RepoPath:     resolvedRepoPath,
		RepoLabel:    orig.RepoLabel,
		IsCodeTask:   true,
		Tags:         append([]string(nil), orig.Tags...),
		Status:       domain.StatusInbox,
		Phase:        "待派发",
		Release: &domain.ReleaseRecord{
			DeployMode:       "deploy",
			Repos:            inheritedRepos,
			SourceTaskIDs:    append([]string(nil), orig.Release.SourceTaskIDs...),
			Batch:            orig.Release.Batch,
			VerifyTaskID:     orig.Release.VerifyTaskID,
			VerifyRound:      orig.Release.VerifyRound,
			VerifiedSummary:  orig.Release.VerifiedSummary,
			PipelineSteps:    stepsCopy,
			VerifyChecklist:  append([]domain.ReleaseVerifyCheckItem(nil), orig.Release.VerifyChecklist...),
			RollbackPlan:     append([]domain.ReleaseRollbackEntry(nil), orig.Release.RollbackPlan...),
			ResumeFromStepID: fromID,
			GateHighRisk:     orig.Release.GateHighRisk,
			EstTotalSec:      estTot,
			EstRemainingSec:  estRem,
			UpdatedAt:        now,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.SaveTask(ctx, resumed); err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return &resumed, nil
}

// RunReleaseAutoRegression triggers strict read-only automated production verification for unchecked checklist items.
// When the deploy task has a live or resumable session, it steers that session directly (preserving full deploy context);
// otherwise it creates a linked read-only regression task whose [REL_CHECK] markers mirror back to the deploy task.
func (s *Scheduler) RunReleaseAutoRegression(ctx context.Context, req domain.RunReleaseAutoRegressionRequest) (*domain.RunReleaseAutoRegressionResult, error) {
	did := strings.TrimSpace(req.DeployTaskID)
	if did == "" {
		return nil, errors.New("deployTaskId 不能为空")
	}
	orig, err := s.store.GetTask(ctx, did)
	if err != nil {
		return nil, err
	}
	if orig == nil || orig.Release == nil {
		return nil, errors.New("未找到对应的生产发布任务")
	}
	if len(orig.Release.VerifyChecklist) == 0 {
		return nil, errors.New("当前发布单暂无可回归条目")
	}

	wantSet := map[string]bool{}
	for _, cid := range req.CheckIDs {
		if id := strings.TrimSpace(cid); id != "" {
			wantSet[id] = true
		}
	}
	var autoTargets []domain.ReleaseVerifyCheckItem
	var manualSkipped []domain.ReleaseVerifyCheckItem
	for _, ch := range orig.Release.VerifyChecklist {
		if ch.Checked {
			continue
		}
		if len(wantSet) > 0 && !wantSet[ch.ID] {
			continue
		}
		cat := ch.Category
		if cat == "" {
			cat = relClassifyVerifyPoint(ch.Text)
		}
		if len(wantSet) == 0 && cat == "manual_write" {
			manualSkipped = append(manualSkipped, ch)
			continue
		}
		autoTargets = append(autoTargets, ch)
	}
	if len(autoTargets) == 0 {
		if len(manualSkipped) > 0 {
			return nil, fmt.Errorf("剩余 %d 项均涉及生产写操作（新增/修改/删除/上传），为防污染生产数据需人工使用测试账号确认", len(manualSkipped))
		}
		return nil, errors.New("所有可自动验证的回归项均已通过")
	}

	var sb strings.Builder
	sb.WriteString("请对以下生产发布回归项执行**只读自动回归验收**（通过浏览器、生产只读接口、K8s Pod 日志或只读查询逐条验证）：\n\n")
	sb.WriteString("### 安全红线\n")
	sb.WriteString("1. **严禁在生产环境执行新增、修改、删除、上传、写入等变更操作**，不得制造脏数据。\n")
	sb.WriteString("2. 每验证完一项，请单独输出一行标准标记供星舵自动打勾与留证：\n")
	sb.WriteString("   - 通过：`[REL_CHECK:done:<checkId>|简短实测证据]`\n")
	sb.WriteString("   - 异常：`[REL_CHECK:fail:<checkId>|具体报错或异常现象]`\n")
	sb.WriteString("   - 若实测发现必须写数据才能验证：`[REL_CHECK:manual:<checkId>|涉及生产写操作，建议人工确认]`\n\n")
	sb.WriteString(fmt.Sprintf("### 待自动验证清单（共 %d 项）\n", len(autoTargets)))
	for _, ch := range autoTargets {
		sb.WriteString(fmt.Sprintf("- `%s`：%s\n", ch.ID, ch.Text))
	}
	if len(manualSkipped) > 0 {
		sb.WriteString(fmt.Sprintf("\n> 以下 %d 项涉及写操作已自动跳过（请勿在生产执行写入）：", len(manualSkipped)))
		for i, ch := range manualSkipped {
			if i > 0 {
				sb.WriteString("；")
			}
			sb.WriteString(ch.ID)
		}
		sb.WriteString("\n")
	}
	prompt := sb.String()

	origSyncKey := orig.ID
	if sk, sErr := s.store.ResolveSyncKeyByTaskID(ctx, orig.ID); sErr == nil && strings.TrimSpace(sk) != "" {
		origSyncKey = strings.TrimSpace(sk)
	}
	targetCheckIDs := make([]string, 0, len(autoTargets))
	for _, ch := range autoTargets {
		targetCheckIDs = append(targetCheckIDs, strings.TrimSpace(ch.ID))
	}
	sort.Strings(targetCheckIDs)
	regManifestHash := syncShortHash("regression|" + origSyncKey + "|" + strings.Join(targetCheckIDs, ","))
	regSyncKey := "release_deploy:" + regManifestHash
	regWBKey := "release_run:" + regManifestHash
	regCooldownKVKey := "release_reg_cooldown:" + regManifestHash
	cooldown := releaseAutoRegressionCooldown()

	keepLeaseForCooldown := false
	if coord := s.activeSyncCoord(); coord != nil {
		tok, won, lErr := coord.AcquireLease(ctx, regWBKey, orig.ID+":regression", cooldown)
		if !won || lErr != nil {
			return nil, errors.New("其他主机正在触发或刚触发该发布单的线上自动回归，请稍后再试")
		}
		if tok != nil {
			defer func() {
				if keepLeaseForCooldown {
					return
				}
				rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer rCancel()
				_ = coord.ReleaseLease(rCtx, tok)
			}()
		}
	}

	if existingTask := s.findActiveReleaseRegressionTask(ctx, regSyncKey); existingTask != nil {
		return &domain.RunReleaseAutoRegressionResult{
			Mode:          "existing",
			TaskID:        existingTask.ID,
			Task:          existingTask,
			TargetCount:   len(autoTargets),
			ManualSkipped: len(manualSkipped),
			Message:       "检测到进行中的相同线上只读回归任务，已自动去重复用",
		}, nil
	}

	sendToLive := true
	if req.SendToLive != nil {
		sendToLive = *req.SendToLive
	}
	canSteerLive := sendToLive && orig.SessionID != "" &&
		(orig.Status == domain.StatusRunning || orig.Status == domain.StatusReview || orig.Status == domain.StatusNeedsMe || orig.Status == domain.StatusPaused)
	if canSteerLive {
		if rawTS, kvErr := s.store.GetKV(ctx, regCooldownKVKey); kvErr == nil && strings.TrimSpace(rawTS) != "" {
			if lastMs, pErr := strconv.ParseInt(strings.TrimSpace(rawTS), 10, 64); pErr == nil && lastMs > 0 {
				if elapsed := time.Since(time.UnixMilli(lastMs)); elapsed >= 0 && elapsed < cooldown {
					remSec := int((cooldown - elapsed + time.Second - 1) / time.Second)
					if remSec < 1 {
						remSec = 1
					}
					return nil, fmt.Errorf("相同线上只读回归刚已触发，请 %d 秒后再试", remSec)
				}
			}
		}
		if _, tErr := s.SendTerminalInput(ctx, orig.ID, prompt, true, false, false); tErr == nil {
			_ = s.store.SetKV(ctx, regCooldownKVKey, strconv.FormatInt(time.Now().UnixMilli(), 10))
			keepLeaseForCooldown = true
			updated, _ := s.store.GetTask(ctx, orig.ID)
			return &domain.RunReleaseAutoRegressionResult{
				Mode:          "sent",
				TaskID:        orig.ID,
				Task:          updated,
				TargetCount:   len(autoTargets),
				ManualSkipped: len(manualSkipped),
				Message:       fmt.Sprintf("已向当前发布会话发送 %d 项只读自动回归指令（跳过 %d 项写操作）", len(autoTargets), len(manualSkipped)),
			}, nil
		} else if sErr := s.SendSteer(ctx, orig.ID, prompt); sErr == nil {
			_ = s.store.SetKV(ctx, regCooldownKVKey, strconv.FormatInt(time.Now().UnixMilli(), 10))
			keepLeaseForCooldown = true
			updated, _ := s.store.GetTask(ctx, orig.ID)
			return &domain.RunReleaseAutoRegressionResult{
				Mode:          "sent",
				TaskID:        orig.ID,
				Task:          updated,
				TargetCount:   len(autoTargets),
				ManualSkipped: len(manualSkipped),
				Message:       fmt.Sprintf("已向当前发布会话发送 %d 项只读自动回归指令（跳过 %d 项写操作）", len(autoTargets), len(manualSkipped)),
			}, nil
		}
	}

	targetHostID, resolvedRepoPath, inheritedRepos := s.resolveReleaseFollowupTargetAndRepo(ctx, orig)
	now := time.Now().UTC()
	regID := "loc_" + uuid.NewString()[:8]
	taskSyncKey := regSyncKey
	if existingID, rErr := s.store.ResolveTaskIDBySyncKey(ctx, regSyncKey); rErr == nil && existingID != "" {
		taskSyncKey = regSyncKey + ":retry:" + regID
	}
	regTask := domain.Task{
		ID:           regID,
		SyncKey:      taskSyncKey,
		ExternalID:   regID,
		Source:       domain.SourceLocal,
		SourceLabel:  "线上回归",
		Title:        "线上只读回归：" + strings.TrimPrefix(orig.Title, "生产发布："),
		Description:  prompt,
		Priority:     3,
		TargetHostID: targetHostID,
		RepoPath:     resolvedRepoPath,
		RepoLabel:    orig.RepoLabel,
		IsCodeTask:   false,
		Tags:         []string{"线上回归", now.Format("01-02")},
		Status:       domain.StatusInbox,
		Phase:        "待派发",
		Release: &domain.ReleaseRecord{
			DeployMode:      "regression",
			Repos:           inheritedRepos,
			DeployTaskID:    orig.ID,
			SourceTaskIDs:   append([]string(nil), orig.Release.SourceTaskIDs...),
			Batch:           orig.Release.Batch,
			VerifyChecklist: append([]domain.ReleaseVerifyCheckItem(nil), orig.Release.VerifyChecklist...),
			UpdatedAt:       now,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.SaveTask(ctx, regTask); err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return &domain.RunReleaseAutoRegressionResult{
		Mode:          "created",
		TaskID:        regID,
		Task:          &regTask,
		TargetCount:   len(autoTargets),
		ManualSkipped: len(manualSkipped),
		Message:       fmt.Sprintf("已生成只读自动回归任务（%d 项自动测，%d 项写操作留人工）", len(autoTargets), len(manualSkipped)),
	}, nil
}

const defaultReleaseAutoRegressionCooldown = 60 * time.Second

var releaseAutoRegressionCooldownOverride atomic.Int64

func releaseAutoRegressionCooldown() time.Duration {
	if ns := releaseAutoRegressionCooldownOverride.Load(); ns > 0 {
		return time.Duration(ns)
	}
	return defaultReleaseAutoRegressionCooldown
}

func isActiveReleaseRegressionStatus(st domain.TaskStatus) bool {
	switch st {
	case domain.StatusInbox, domain.StatusQueued, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusPaused:
		return true
	default:
		return false
	}
}

func (s *Scheduler) findActiveReleaseRegressionTask(ctx context.Context, regSyncKey string) *domain.Task {
	if s == nil || s.store == nil || strings.TrimSpace(regSyncKey) == "" {
		return nil
	}
	if existingID, err := s.store.ResolveTaskIDBySyncKey(ctx, regSyncKey); err == nil && existingID != "" {
		if existingTask, gErr := s.store.GetTask(ctx, existingID); gErr == nil && existingTask != nil && isActiveReleaseRegressionStatus(existingTask.Status) {
			return existingTask
		}
	}
	retryPrefix := regSyncKey + ":retry:"
	if all, err := s.store.ListTasksLight(ctx); err == nil {
		for _, t := range all {
			if !isActiveReleaseRegressionStatus(t.Status) {
				continue
			}
			if t.SyncKey == regSyncKey || strings.HasPrefix(t.SyncKey, retryPrefix) {
				if full, gErr := s.store.GetTask(ctx, t.ID); gErr == nil && full != nil && isActiveReleaseRegressionStatus(full.Status) {
					return full
				}
			}
		}
	}
	return nil
}

func releaseCommitMatchesHead(commit, compareHead string) bool {
	lowCommit := strings.ToLower(strings.TrimSpace(commit))
	lowCompare := strings.ToLower(strings.TrimSpace(compareHead))
	if lowCommit == "" || lowCompare == "" {
		return false
	}
	if lowCommit == lowCompare {
		return true
	}
	if len(lowCommit) >= 7 && len(lowCompare) >= 7 &&
		(strings.HasPrefix(lowCommit, lowCompare) || strings.HasPrefix(lowCompare, lowCommit)) {
		return true
	}
	return false
}

// CreateReleaseRollback creates a reverse-order rollback task using the deploy task's saved rollback snapshot,
// with a default high-risk preflight gate to confirm real live K8s/Apollo baseline before mutating production.
func (s *Scheduler) CreateReleaseRollback(ctx context.Context, req domain.CreateReleaseRollbackRequest) (*domain.Task, error) {
	did := strings.TrimSpace(req.DeployTaskID)
	if did == "" {
		return nil, errors.New("deployTaskId 不能为空")
	}
	all, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return nil, err
	}
	orig, err := s.store.GetTask(ctx, did)
	if err != nil {
		return nil, err
	}
	if orig == nil || orig.Release == nil {
		return nil, errors.New("未找到对应的生产发布任务")
	}

	rbPlan := orig.Release.RollbackPlan
	if len(rbPlan) == 0 && len(orig.Release.SourceTaskIDs) > 0 {
		byID := make(map[string]domain.Task, len(all))
		for _, t := range all {
			byID[t.ID] = t
		}
		var linked []domain.Task
		for _, sid := range orig.Release.SourceTaskIDs {
			if st, ok := byID[sid]; ok {
				linked = append(linked, st)
			}
		}
		rbPlan = buildRollbackPlanEntries(all, relSynthesizePlanFromTasks(linked))
	}

	includeCfg := true
	if req.IncludeConfig != nil {
		includeCfg = *req.IncludeConfig
	}
	gateBefore := true
	if req.GateBeforeRollback != nil {
		gateBefore = *req.GateBeforeRollback
	}

	includeSet := map[string]bool{}
	for _, r := range req.IncludeRepos {
		if k := strings.ToLower(strings.TrimSpace(r)); k != "" {
			includeSet[k] = true
		}
	}
	var filtered []domain.ReleaseRollbackEntry
	for _, e := range rbPlan {
		if e.Kind == "service" && relIsNoiseRepoName(e.Name) {
			continue
		}
		if e.Kind == "service" {
			if req.HasRepoFilter {
				if !includeSet[strings.ToLower(strings.TrimSpace(e.Name))] {
					continue
				}
			} else if len(includeSet) > 0 && !includeSet[strings.ToLower(strings.TrimSpace(e.Name))] {
				continue
			}
		}
		if !includeCfg && (e.Kind == "config" || e.Kind == "migration") {
			continue
		}
		filtered = append(filtered, e)
	}
	if len(filtered) == 0 && (req.HasRepoFilter || !includeCfg) {
		return nil, errors.New("请至少选择 1 个待回滚服务，或勾选包含配置/SQL 回滚")
	}

	stats := s.loadReleaseStepDurations(ctx)
	now := time.Now().UTC()
	var rbSteps []domain.ReleasePipelineStep
	preEst, preHist := estimateReleaseStepSec(stats, "preflight", "", "核对真实回滚基线与影响范围")
	rbSteps = append(rbSteps, domain.ReleasePipelineStep{
		ID:             "rb_preflight",
		Kind:           "preflight",
		Title:          "核对真实回滚基线与影响范围",
		Detail:         "核验 K8s 当前运行镜像/云效上一成功流水线/Apollo 历史版本与表结构兼容性",
		Status:         "pending",
		RequiresGate:   gateBefore,
		EstDurationSec: preEst,
		EstFromHistory: preHist,
		Source:         "plan",
	})
	for i, e := range filtered {
		est, fromHist := estimateReleaseStepSec(stats, "rollback", e.Name, e.Name)
		reqGate := gateBefore && (e.Kind == "config" || e.Kind == "migration")
		rbSteps = append(rbSteps, domain.ReleasePipelineStep{
			ID:             fmt.Sprintf("rb_%d_%s", i+1, relSafeStepSlug(e.Name)),
			Kind:           "rollback",
			Title:          "回滚 " + e.Name,
			Repo:           e.Name,
			Branch:         e.Branch,
			Commit:         e.PrevCommit,
			Detail:         e.Detail,
			Status:         "pending",
			RequiresGate:   reqGate,
			EstDurationSec: est,
			EstFromHistory: fromHist,
			Source:         "plan",
		})
	}
	vEst, vHist := estimateReleaseStepSec(stats, "verify", "", "回滚后健康检查")
	rbSteps = append(rbSteps, domain.ReleasePipelineStep{
		ID:             "rb_verify",
		Kind:           "verify",
		Title:          "回滚后线上健康检查",
		Status:         "pending",
		EstDurationSec: vEst,
		EstFromHistory: vHist,
		Source:         "plan",
	})
	_, _, estTot, estRem, _, _ := computeReleasePipelineETA(rbSteps, now)

	var sb strings.Builder
	sb.WriteString("请按以下**发布逆序回滚清单**将生产环境安全回退至上线前稳定版本，并完成核心接口健康检查。\n")
	if reason := strings.TrimSpace(req.Reason); reason != "" {
		sb.WriteString("\n### 回滚原因\n" + reason + "\n")
	}
	sb.WriteString("\n### 回滚安全红线\n")
	sb.WriteString("1. **先核实基线再执行**：先在 `rb_preflight` 核验每个服务当前 K8s 镜像、上一稳定版本镜像/云效流水线号以及 Apollo 发布版本；若启用了人工放行卡点，请先输出最终回滚目标清单并暂停等待人工确认。\n")
	sb.WriteString("2. **数据库变更谨慎处理**：对已执行的生产 SQL 迁移，**严禁盲目执行 DROP TABLE / DROP COLUMN / DELETE** 等破坏性逆向操作；优先评估旧代码是否向前兼容新表结构，仅在确认必要且可逆时经人工放行执行。\n")
	sb.WriteString("\n### 逆序回滚明细\n")
	if len(filtered) == 0 {
		sb.WriteString("- 暂无自动记录的历史版本快照，请根据原发布任务记录与 K8s/云效发布历史逐项核对基线并回滚。\n")
	} else {
		for i, e := range filtered {
			var refs []string
			if e.PrevImage != "" {
				refs = append(refs, fmt.Sprintf("发前实机镜像：`%s`", e.PrevImage))
			}
			if e.PrevPipelineRun != "" {
				refs = append(refs, fmt.Sprintf("上一成功流水线：`%s`", e.PrevPipelineRun))
			}
			if e.PrevConfigVer != "" {
				refs = append(refs, fmt.Sprintf("发前配置版本：`%s`", e.PrevConfigVer))
			}
			if e.PrevCommit != "" {
				refs = append(refs, fmt.Sprintf("目标 commit：`%s` ← 本次：`%s`", e.PrevCommit, e.NewCommit))
			} else if len(refs) == 0 && e.NewCommit != "" {
				refs = append(refs, fmt.Sprintf("无历史快照，需从 K8s/云效查 `%s` 的上一稳定版本", e.NewCommit))
			}
			verTxt := ""
			if len(refs) > 0 {
				verTxt = "（" + strings.Join(refs, " · ") + "）"
			}
			sb.WriteString(fmt.Sprintf("%d. **%s**%s — %s\n", i+1, e.Name, verTxt, e.Detail))
		}
	}
	sb.WriteString(buildDeployMarkerInstructions(rbSteps, nil, gateBefore))

	targetHostID, resolvedRepoPath, inheritedRepos := s.resolveReleaseFollowupTargetAndRepo(ctx, orig)
	rbID := "loc_" + uuid.NewString()[:8]
	rbTask := domain.Task{
		ID:           rbID,
		ExternalID:   rbID,
		Source:       domain.SourceLocal,
		SourceLabel:  "发版回滚",
		Title:        "生产回滚：" + strings.TrimPrefix(orig.Title, "生产发布："),
		Description:  sb.String(),
		Priority:     4,
		TargetHostID: targetHostID,
		RepoPath:     resolvedRepoPath,
		RepoLabel:    orig.RepoLabel,
		IsCodeTask:   true,
		Tags:         []string{"生产回滚", now.Format("01-02")},
		Status:       domain.StatusInbox,
		Phase:        "待派发",
		Release: &domain.ReleaseRecord{
			DeployMode:       "rollback",
			Repos:            inheritedRepos,
			SourceTaskIDs:    append([]string(nil), orig.Release.SourceTaskIDs...),
			Batch:            orig.Release.Batch,
			RollbackOfTaskID: orig.ID,
			RollbackPlan:     filtered,
			PipelineSteps:    rbSteps,
			GateHighRisk:     gateBefore,
			EstTotalSec:      estTot,
			EstRemainingSec:  estRem,
			UpdatedAt:        now,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.SaveTask(ctx, rbTask); err != nil {
		return nil, err
	}
	_, _ = s.store.UpdateTask(ctx, orig.ID, func(cur *domain.Task) (bool, error) {
		if cur.Release == nil {
			return false, nil
		}
		cur.Release.RollbackTaskID = rbID
		cur.Release.UpdatedAt = now
		return true, nil
	})
	s.emit("state:changed", nil)
	return &rbTask, nil
}
