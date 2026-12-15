package codereview

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"starhelm/internal/domain"
)

// ReviewPromptInput holds all context needed to construct a grounded, natural Code Review prompt.
type ReviewPromptInput struct {
	MR                 CodeupMR
	AnnotatedDiff      string
	IncrementalDiff    string
	FileStats          []domain.CodeReviewDiffFileStat
	TotalAdded         int
	TotalDeleted       int
	DiffTruncated      bool
	LocalRepoPath      string
	LocalRepoName      string
	GlobalRules        string
	RepoRules          string
	PreviousRound      *domain.CodeReviewRoundRecord
	PassCommentHint    string
	ExtraInstruction   string
	LinkedWorkitemInfo string
	BatchIndex         int
	BatchTotal         int
	BatchFiles         []string
}

// ParsedReviewFinding is the normalized finding parsed from AI JSON output.
type ParsedReviewFinding struct {
	Severity   string
	FilePath   string
	Line       int
	LineEnd    int
	Title      string
	Detail     string
	Suggestion string
}

// ParsedReviewOutput is the structured review verdict parsed from AI JSON output.
type ParsedReviewOutput struct {
	Verdict            string // pass | issues
	Summary            string
	Findings           []ParsedReviewFinding
	InspectedLocalRepo string
}

// BuildReviewPrompt builds the system prompt, user prompt, and whether read-only local repo tools should be enabled.
func BuildReviewPrompt(in ReviewPromptInput) (sysPrompt, userPrompt string, allowReadOnlyTools bool) {
	// Tiered depth: when the full annotated diff fits in prompt (!DiffTruncated), run 1-shot for
	// fast, deterministic review (~15-45s); when a massive MR diff is truncated and a local repo exists,
	// enable bounded read-only codebase inspection (max 2 rounds).
	allowReadOnlyTools = strings.TrimSpace(in.LocalRepoPath) != "" && in.DiffTruncated

	sysPrompt = "你是一位务实、经验丰富的后端/全栈技术负责人，正在以本人身份评审同事提交的云效代码合并请求（MR）。只输出严格合法的 JSON 对象，不输出 Markdown 代码块说明或多余文字。"

	var b strings.Builder
	b.WriteString("请评审下面这个云效代码合并请求（MR），并只输出严格合法的 JSON 对象。\n\n")

	b.WriteString("【评审原则与自然表达要求】\n")
	b.WriteString("1. 只抓真问题、高信噪比：重点检查逻辑缺陷、空指针/边界条件、并发/事务一致性、SQL 性能与索引、接口/字段向后兼容性、错误处理与安全权限隐患。严禁吹毛求疵——不要报告纯命名偏好、排版缩进、注释风格或与本次改动无关的旧代码。\n")
	b.WriteString("2. 像真人同事一样说话：评审意见会直接以我的名义发到云效。要求简短、自然、直接说清问题与改法；严禁客套话和 AI 套话（不要写「总体实现良好」「整体代码结构清晰」「从架构层面看」「建议考虑进一步优化」「形成闭环」「赋能」「综上」等）。\n")
	b.WriteString("3. 无实质问题直接通过：如果改动清晰、没有发现需要修改的实质问题，`verdict` 填 `\"pass\"`，`findings` 填 `[]`，`summary` 给一句简短自然的通过确认（例如「改动清晰，逻辑和边界都没看出问题，已通过。」）。\n")
	if tpl := strings.TrimSpace(in.PassCommentHint); tpl != "" {
		b.WriteString("   若判定通过，可参考我的常用通过口吻：" + tpl + "\n")
	}
	b.WriteString("4. 有问题精准定位：如果发现实质问题，`verdict` 填 `\"issues\"`。每条问题区分 `severity`：`blocker`（必须修改，会影响正确性/稳定性/数据安全/兼容性）或 `suggestion`（有价值的改进建议，不强制阻塞）。\n")
	b.WriteString("5. 精确引用行号：下方 Diff 每一行已预先标注新文件行号（如 `L142: + ...`）。`filePath` 必须使用 Diff 中的相对路径，`line` 必须直接填 `L` 后面的整数行号（如 `142`），不要自己重算偏移。\n")

	if allowReadOnlyTools {
		b.WriteString("6. 【本地仓库只读查证预算（必须严格遵守）】本地已存在该仓库只读副本（" + in.LocalRepoPath + "），你最多只能执行 **2 轮只读检索（总计不超过 4 次 rg/read_file）**：\n")
		b.WriteString("   - 仅在需要核实上下游调用方、DTO/协议定义或边界逻辑时查证 1~3 个关联源码文件（跳过 AGENTS.md / CLAUDE.md / codex-steering / 无关文档）；\n")
		b.WriteString("   - 严禁修改任何文件、严禁执行 git checkout/commit/push、严禁调用 subagent/swarm/workflow/schedule；查证完立刻输出 JSON。\n")
	}

	b.WriteString("\n严格 JSON 输出格式：\n")
	b.WriteString(`{"verdict":"pass|issues","summary":"简短自然的整体评审意见（1~3句）","inspectedLocalRepo":"可选：若查了本地仓库填仓库名","findings":[{"severity":"blocker|suggestion","filePath":"相对文件路径","line":142,"title":"一句话问题标题","detail":"直接说明问题原因与可能后果（1~2句）","suggestion":"具体改法（简明，可留空）"}]}` + "\n\n")

	b.WriteString("【MR 基本信息】\n")
	b.WriteString(fmt.Sprintf("- 仓库：%s\n", fallbackStr(in.MR.RepoName, in.MR.RepoID)))
	b.WriteString(fmt.Sprintf("- 编号：#%s\n", in.MR.LocalID))
	b.WriteString(fmt.Sprintf("- 标题：%s\n", in.MR.Title))
	if in.MR.AuthorName != "" {
		b.WriteString(fmt.Sprintf("- 提交人：%s\n", in.MR.AuthorName))
	}
	if in.MR.SourceBranch != "" || in.MR.TargetBranch != "" {
		b.WriteString(fmt.Sprintf("- 分支：%s -> %s\n", in.MR.SourceBranch, in.MR.TargetBranch))
	}
	b.WriteString(fmt.Sprintf("- 变更规模：%d 个文件，+%d / -%d 行\n", len(in.FileStats), in.TotalAdded, in.TotalDeleted))
	if desc := strings.TrimSpace(in.MR.Description); desc != "" {
		b.WriteString("- MR 说明：\n" + truncateRunes(desc, 1500) + "\n")
	}
	if info := strings.TrimSpace(in.LinkedWorkitemInfo); info != "" {
		b.WriteString("- 关联需求/缺陷上下文：\n" + truncateRunes(info, 1200) + "\n")
	}

	if rules := strings.TrimSpace(in.GlobalRules); rules != "" {
		b.WriteString("\n【全局评审偏好与忽略规则（必须遵守）】\n")
		b.WriteString(truncateRunes(rules, 1600) + "\n")
	}
	if rRules := strings.TrimSpace(in.RepoRules); rRules != "" {
		b.WriteString("\n【当前仓库专项评审规则（必须遵守）】\n")
		b.WriteString(truncateRunes(rRules, 1600) + "\n")
	}

	if in.PreviousRound != nil {
		b.WriteString(fmt.Sprintf("\n【上一轮评审记录（第 %d 轮 · 增量复审重点）】\n", in.PreviousRound.Round))
		if in.PreviousRound.Summary != "" {
			b.WriteString("上一轮结论：" + truncateRunes(in.PreviousRound.Summary, 400) + "\n")
		}
		if len(in.PreviousRound.Findings) > 0 {
			b.WriteString("上一轮提出的问题（请逐条核对本轮新提交是否已修好，修好的不要再报，未修好的继续指出）：\n")
			for i, f := range in.PreviousRound.Findings {
				loc := f.FilePath
				if f.Line > 0 {
					loc = fmt.Sprintf("%s:%d", f.FilePath, f.Line)
				}
				b.WriteString(fmt.Sprintf("%d. [%s] %s - %s：%s\n", i+1, f.Severity, loc, f.Title, truncateRunes(f.Detail, 180)))
			}
		}
		if inc := strings.TrimSpace(in.IncrementalDiff); inc != "" {
			b.WriteString("\n【本次新推送的增量 Diff（相对于上一轮评审版本）】\n")
			b.WriteString(truncateRunes(inc, 12000) + "\n")
		}
	}

	if extra := strings.TrimSpace(in.ExtraInstruction); extra != "" {
		b.WriteString("\n【本次评审补充重点】\n" + truncateRunes(extra, 800) + "\n")
	}

	if len(in.FileStats) > 0 {
		b.WriteString("\n【变更文件清单】\n")
		maxList := len(in.FileStats)
		if maxList > 40 {
			maxList = 40
		}
		for _, fs := range in.FileStats[:maxList] {
			b.WriteString(fmt.Sprintf("- %s (+%d / -%d)\n", fs.Path, fs.Added, fs.DeletedLn))
		}
		if len(in.FileStats) > maxList {
			b.WriteString(fmt.Sprintf("... 其余 %d 个文件略\n", len(in.FileStats)-maxList))
		}
	}

	if in.BatchTotal > 1 {
		truncLabel := "无截断"
		if in.DiffTruncated {
			truncLabel = "部分超长文件已节选"
		}
		b.WriteString(fmt.Sprintf("\n【本批次审查范围：第 %d / %d 批（共 %d 个文件，%s）】\n", in.BatchIndex, in.BatchTotal, len(in.BatchFiles), truncLabel))
		b.WriteString("其余变更文件由其他并行批次审查并自动汇总。请专注审查本批次文件，不要因为其他批次的文件不在这里而写「未完整覆核」。\n")
		for _, bf := range in.BatchFiles {
			b.WriteString("- " + bf + "\n")
		}
	}

	b.WriteString("\n【带精确行号的完整变更 Diff】\n")
	if strings.TrimSpace(in.AnnotatedDiff) != "" {
		b.WriteString(in.AnnotatedDiff)
	} else {
		b.WriteString("（未获取到文本 Diff，请据实说明无法完整核验。）")
	}
	b.WriteByte('\n')

	return sysPrompt, b.String(), allowReadOnlyTools
}

var (
	codeFenceJSONRe    = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")
	reviewOutsourceRe  = regexp.MustCompile(`外包(?:同事|人员|研发|同学|团队|后端|前端|测试)?`)
	reviewLineDigitsRe = regexp.MustCompile(`\d+`)
)

// stripJSONTrailingCommas removes trailing commas before '}' or ']' ONLY outside quoted JSON strings,
// preventing corruption of legitimate commas inside code suggestions.
func stripJSONTrailingCommas(raw string) string {
	var out strings.Builder
	out.Grow(len(raw))
	inStr := false
	esc := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inStr {
			out.WriteByte(ch)
			if esc {
				esc = false
			} else if ch == '\\' {
				esc = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			out.WriteByte(ch)
			continue
		}
		if ch == ',' {
			j := i + 1
			for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\n' || raw[j] == '\r') {
				j++
			}
			if j < len(raw) && (raw[j] == '}' || raw[j] == ']') {
				continue
			}
		}
		out.WriteByte(ch)
	}
	return out.String()
}

// SanitizeReviewComment strips forbidden labels and obvious AI boilerplate before posting to Yunxiao.
func SanitizeReviewComment(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")
	if s == "" {
		return ""
	}
	s = reviewOutsourceRe.ReplaceAllString(s, "协作研发")
	return strings.TrimSpace(s)
}

// ParseReviewAIJSON resiliently extracts and parses the structured JSON review output from LLM responses.
func ParseReviewAIJSON(raw string) (ParsedReviewOutput, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedReviewOutput{}, false
	}
	candidates := extractReviewJSONCandidates(s)
	for _, cand := range candidates {
		cleaned := stripJSONTrailingCommas(strings.TrimSpace(cand))
		if parsed, ok := tryUnmarshalReviewJSON(cleaned); ok {
			return parsed, true
		}
	}
	return ParsedReviewOutput{}, false
}

// MergeBatchReviewOutputs deterministically merges parallel batch review results into one
// cohesive, natural single-reviewer verdict without duplicate findings or "分批/截断" noise.
func MergeBatchReviewOutputs(outputs []ParsedReviewOutput) ParsedReviewOutput {
	if len(outputs) == 0 {
		return ParsedReviewOutput{Verdict: "pass", Summary: "改动清晰，逻辑和边界都没看出问题，已通过。"}
	}
	if len(outputs) == 1 {
		return outputs[0]
	}

	seen := map[string]bool{}
	var mergedFindings []ParsedReviewFinding
	var issueSummaries []string
	var passSummaries []string
	inspectedRepo := ""
	anyIssues := false

	for _, out := range outputs {
		if inspectedRepo == "" && strings.TrimSpace(out.InspectedLocalRepo) != "" {
			inspectedRepo = strings.TrimSpace(out.InspectedLocalRepo)
		}
		if out.Verdict == "issues" || len(out.Findings) > 0 {
			anyIssues = true
			if s := strings.TrimSpace(out.Summary); s != "" {
				issueSummaries = append(issueSummaries, s)
			}
		} else if s := strings.TrimSpace(out.Summary); s != "" {
			passSummaries = append(passSummaries, s)
		}
		for _, f := range out.Findings {
			fp := strings.ToLower(NormalizeDiffPath(f.FilePath))
			title := strings.ToLower(strings.TrimSpace(f.Title))
			k := fmt.Sprintf("%s:%d:%s", fp, f.Line, title)
			if seen[k] {
				continue
			}
			seen[k] = true
			mergedFindings = append(mergedFindings, f)
		}
	}

	sort.SliceStable(mergedFindings, func(i, j int) bool {
		bi := mergedFindings[i].Severity == "blocker"
		bj := mergedFindings[j].Severity == "blocker"
		if bi != bj {
			return bi
		}
		if mergedFindings[i].FilePath != mergedFindings[j].FilePath {
			return mergedFindings[i].FilePath < mergedFindings[j].FilePath
		}
		return mergedFindings[i].Line < mergedFindings[j].Line
	})

	res := ParsedReviewOutput{
		Verdict:            "pass",
		Findings:           mergedFindings,
		InspectedLocalRepo: inspectedRepo,
	}
	if anyIssues || len(mergedFindings) > 0 {
		res.Verdict = "issues"
		if len(issueSummaries) == 1 {
			res.Summary = issueSummaries[0]
		} else if len(issueSummaries) > 1 {
			var uniq []string
			seenSum := map[string]bool{}
			for _, s := range issueSummaries {
				if seenSum[s] {
					continue
				}
				seenSum[s] = true
				uniq = append(uniq, s)
				if len(uniq) >= 3 {
					break
				}
			}
			res.Summary = strings.Join(uniq, " ")
		} else {
			res.Summary = fmt.Sprintf("全量核查了所有变更文件，发现 %d 处需要关注的问题，请看具体意见。", len(mergedFindings))
		}
	} else {
		if len(passSummaries) > 0 {
			res.Summary = passSummaries[0]
		} else {
			res.Summary = "全量改动已核对，逻辑和边界都没看出问题，已通过。"
		}
	}
	return res
}

func extractReviewJSONCandidates(s string) []string {
	var cands []string
	seen := map[string]bool{}
	add := func(c string) {
		c = strings.TrimSpace(c)
		if c == "" || seen[c] {
			return
		}
		seen[c] = true
		cands = append(cands, c)
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		add(s)
	}
	for _, m := range codeFenceJSONRe.FindAllStringSubmatch(s, -1) {
		if len(m) >= 2 {
			add(m[1])
		}
	}
	// Scan balanced top-level JSON objects from last to first (final JSON answer is usually at the end).
	spans := scanBalancedObjects(s)
	for i := len(spans) - 1; i >= 0; i-- {
		add(spans[i])
	}
	return cands
}

func scanBalancedObjects(s string) []string {
	var out []string
	inStr := false
	esc := false
	depth := 0
	start := -1
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr {
			if esc {
				esc = false
			} else if ch == '\\' {
				esc = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		switch ch {
		case '"':
			inStr = true
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					out = append(out, s[start:i+1])
					start = -1
				}
			}
		}
	}
	return out
}

type flexInt int

func (fi *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*fi = 0
		return nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		*fi = flexInt(n)
		return nil
	}
	var str string
	if json.Unmarshal(b, &str) == nil {
		str = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(str, "L"), "l"))
		if n, err := strconv.Atoi(str); err == nil {
			*fi = flexInt(n)
			return nil
		}
		// Handle range strings like "L142-L150" or "142~150" by extracting the first positive integer.
		if m := reviewLineDigitsRe.FindString(str); m != "" {
			if n, err := strconv.Atoi(m); err == nil {
				*fi = flexInt(n)
				return nil
			}
		}
	}
	return nil
}

func tryUnmarshalReviewJSON(raw string) (ParsedReviewOutput, bool) {
	var payload struct {
		Verdict            string `json:"verdict"`
		Summary            string `json:"summary"`
		InspectedLocalRepo string `json:"inspectedLocalRepo"`
		Findings           []struct {
			Severity   string  `json:"severity"`
			FilePath   string  `json:"filePath"`
			File       string  `json:"file"`
			Line       flexInt `json:"line"`
			LineEnd    flexInt `json:"lineEnd"`
			Title      string  `json:"title"`
			Detail     string  `json:"detail"`
			Message    string  `json:"message"`
			Suggestion string  `json:"suggestion"`
		} `json:"findings"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return ParsedReviewOutput{}, false
	}
	vLow := strings.ToLower(strings.TrimSpace(payload.Verdict))
	if vLow == "" && strings.TrimSpace(payload.Summary) == "" && len(payload.Findings) == 0 {
		return ParsedReviewOutput{}, false
	}
	out := ParsedReviewOutput{
		Summary:            strings.TrimSpace(payload.Summary),
		InspectedLocalRepo: strings.TrimSpace(payload.InspectedLocalRepo),
	}
	for _, f := range payload.Findings {
		title := strings.TrimSpace(f.Title)
		detail := strings.TrimSpace(f.Detail)
		if detail == "" {
			detail = strings.TrimSpace(f.Message)
		}
		if title == "" && detail == "" {
			continue
		}
		if title == "" {
			title = truncateRunes(detail, 48)
		}
		sev := strings.ToLower(strings.TrimSpace(f.Severity))
		if sev == "high" || sev == "critical" || sev == "error" || sev == "must" || sev == "p0" || sev == "p1" || sev == "blocker" {
			sev = "blocker"
		} else {
			sev = "suggestion"
		}
		fp := NormalizeDiffPath(fallbackStr(f.FilePath, f.File))
		out.Findings = append(out.Findings, ParsedReviewFinding{
			Severity:   sev,
			FilePath:   fp,
			Line:       int(f.Line),
			LineEnd:    int(f.LineEnd),
			Title:      title,
			Detail:     detail,
			Suggestion: strings.TrimSpace(f.Suggestion),
		})
	}
	if vLow == "pass" || vLow == "approved" || vLow == "ok" || vLow == "lgtm" {
		if len(out.Findings) > 0 {
			// Consistent with multi-batch merge: whenever concrete findings exist, keep verdict "issues"
			// so unattended auto-PASS never silently approves while posting findings.
			out.Verdict = "issues"
		} else {
			out.Verdict = "pass"
		}
	} else if vLow == "issues" || vLow == "not_pass" || vLow == "changes_requested" || vLow == "comment" || len(out.Findings) > 0 {
		out.Verdict = "issues"
	} else {
		out.Verdict = "pass"
	}
	if out.Summary == "" {
		if out.Verdict == "pass" {
			out.Summary = "改动清晰，未发现明显问题，已通过。"
		} else {
			out.Summary = fmt.Sprintf("评审发现 %d 处建议关注的点，详见具体说明。", len(out.Findings))
		}
	}
	return out, true
}

func fallbackStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if max <= 0 || len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "…"
}
