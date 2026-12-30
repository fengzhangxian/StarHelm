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
	GlobalRules           string
	RepoRules             string
	PreviousRound         *domain.CodeReviewRoundRecord
	PriorRounds           []domain.CodeReviewRoundRecord
	ActivePrevFindings    []domain.CodeReviewFinding
	DismissedFindings     []domain.CodeReviewFinding
	IncrementalScoped     bool
	SkippedUnchangedCount int
	HasPrevChangeBrief    bool
	PassCommentHint       string
	ExtraInstruction   string
	LinkedWorkitemInfo string
	AlibabaP3CEnabled  bool
	BatchIndex         int
	BatchTotal         int
	BatchFiles         []string
}

func hasJavaReviewScope(in ReviewPromptInput) bool {
	checkPath := func(p string) bool {
		low := strings.ToLower(strings.TrimSpace(p))
		if strings.HasSuffix(low, ".java") {
			return true
		}
		if strings.HasSuffix(low, ".xml") && (strings.Contains(low, "mapper") || strings.Contains(low, "mybatis")) {
			return true
		}
		return false
	}
	if len(in.BatchFiles) > 0 {
		for _, bf := range in.BatchFiles {
			if checkPath(bf) {
				return true
			}
		}
		return false
	}
	for _, fs := range in.FileStats {
		if checkPath(fs.Path) {
			return true
		}
	}
	return strings.Contains(in.AnnotatedDiff, ".java")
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
	ChangeBrief        string // Reviewer-facing Markdown (+ optional Mermaid flowchart) change overview (never posted to Yunxiao)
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
	b.WriteString("1. 只抓真问题、高信噪比：重点检查逻辑缺陷、空指针/边界条件、并发/事务一致性、SQL 性能与索引、接口/字段向后兼容性、错误处理与安全权限隐患，以及**可配置项硬编码**（如把业务应用 ID、路由白名单、环境参数写死在代码里导致后续漏维护）、**生产/发布 MR 夹带无关文档或临时文件**等明确会带来维护或上线隐患的编码规范问题。严禁吹毛求疵——不要报告纯命名偏好、排版缩进、注释风格或与本次改动无关的旧代码。**同类问题同批一次扫清**：若在审查范围内发现共性规范或缺陷（如 catch 仅打印异常类名未保留堆栈、同类入口漏校验、相同硬编码模式），请在当前审查范围内一次性查全并按文件合并成一条（在 detail 中注明所有行号），避免首轮只提一两处、后续轮次反复补报。\n")
	b.WriteString("2. 像真人同事一样说话：评审意见会直接以我的名义发到云效。要求简短、自然、直接说清问题与改法；严禁客套话和 AI 套话（不要写「总体实现良好」「整体代码结构清晰」「从架构层面看」「建议考虑进一步优化」「形成闭环」「赋能」「综上」等）。\n")
	b.WriteString("3. 无实质问题直接通过：如果改动清晰、没有发现需要修改的实质问题，`verdict` 填 `\"pass\"`，`findings` 填 `[]`，`summary` 给一句简短自然的通过确认（例如「改动清晰，逻辑和边界都没看出问题，已通过。」）。\n")
	if tpl := strings.TrimSpace(in.PassCommentHint); tpl != "" {
		b.WriteString("   若判定通过，可参考我的常用通过口吻：" + tpl + "\n")
	}
	b.WriteString("4. 有问题精准定位：如果发现实质问题，`verdict` 填 `\"issues\"`。每条问题区分 `severity`：`blocker`（必须修改，会影响正确性/稳定性/数据安全/兼容性）或 `suggestion`（有价值的改进/规范建议，如硬编码抽配置、生产 MR 剥离无关文档、增强健壮性等，不强制阻塞）。\n")
	b.WriteString("5. 精确引用行号：下方 Diff 每一行已预先标注新文件行号（如 `L142: + ...`）。`filePath` 必须使用 Diff 中的相对路径，`line` 必须直接填 `L` 后面的整数行号（如 `142`），不要自己重算偏移。\n")
	if in.IncrementalScoped && in.HasPrevChangeBrief {
		b.WriteString("6. 同步输出 `changeBrief`（仅展示给评审人本人，**不会**发到云效）：\n")
		b.WriteString("   - 本轮为增量复审，完整的 MR 改动解读已从上一轮保留。`changeBrief` 只需输出精炼的 `### 本轮新增改动`（1~3 句概括本轮新推送修复了什么或新增了什么改动，带关键文件名反引号；无需重写整个 MR 的改动解读）。\n")
	} else {
		b.WriteString("6. 同步输出 `changeBrief`（仅展示给评审人本人帮助快速看懂本次提交，**不会**发到云效，因此与简短的 `summary` 分开）：\n")
		b.WriteString("   - 使用清晰、自然、直白的中文 Markdown（禁用空话和 AI 套话），控制在 300~900 字内，让评审人快速判断改动目的、设计优劣、业务逻辑以及上线风险和依赖：\n")
		b.WriteString("   - `### 改动目的`：结合关联需求/缺陷、MR 说明与代码改动，1~2 句说清这次提交要解决什么问题；若未关联需求，也根据代码如实说明。\n")
		b.WriteString("   - `### 核心改动点`：按功能/模块归类列出实际改动（带上关键相对文件名，用反引号包裹，如 `` `FooService.java` ``，不要流水账罗列文件名）。\n")
		b.WriteString("   - `### 设计方案要点`：提炼实现思路、接口/数据结构/表结构/配置/缓存/事务/并发/向后兼容等关键决策；若改动很简短可精炼为一两条。\n")
		b.WriteString("   - `### 业务逻辑与流转`：用业务语言讲清主流程、关键判断分支和边界行为。**仅当涉及多步流转、状态变化或跨模块链路时**，可附一段简洁的 ` ```mermaid ` 流程图（严格使用 `flowchart LR` 或 `flowchart TD`，节点不超过 10 个，节点文案简短且不写 HTML 标签）；简单改动不要强行画图。\n")
		b.WriteString("   - `### 设计方案评审`：站在技术负责人视角客观评价本次设计方案的优缺点，分成两小点：\n")
		b.WriteString("     - **优点**：具体指出设计合理、复用得当、解耦清晰、性能/并发/安全/兼容性做得好的地方（禁止空泛夸奖）。\n")
		b.WriteString("     - **缺点与权衡**：客观指出潜在局限、隐含假设、边界风险、维护或扩展成本，以及是否存在更稳妥的替代方案；若是小修小补，直接评估是否治本、有无副作用。**凡是能定位到具体变更文件的缺点，必须用反引号附上带扩展名的文件名及行号（如 `` `TraceIdFilter.java:42` `` 或 `` `TraceIdFilter.java` ``）**，方便评审人一键跳转到对应 Diff 查看。\n")
		b.WriteString("   - `### 上线风险与方案依赖`：帮助评审人把控上线窗口与发布协同，分成两小点：\n")
		b.WriteString("     - **上线风险**：标明风险等级（低/中/高）并聚焦发布与灰度期的真实隐患，如存量数据或旧客户端兼容、缓存/索引切换抖动、配置缺失或热更新边界、SQL 锁表或慢查询、回滚难度及上线后需盯防的关键指标；涉及具体文件时同样用反引号标注文件名/行号；低风险改动简短说明即可，不危言耸听。\n")
		b.WriteString("     - **方案依赖**：列明上线前后的前置条件或跨端协同项（如 SQL/索引迁移、Apollo 配置新增或修改、上下游服务/前端/App 配套发布顺序、历史数据回刷或索引重建等）；若无外部依赖，直接写「无外部依赖」。\n")
		if in.PreviousRound != nil {
			b.WriteString("   - **【评审意见与改动解读一致性校验（重要）】**：复审轮次严格以【复审收敛原则】为准——仅对上一轮未修好的问题、本轮新增增量改动引入的问题、或新发现的严重 `blocker` 输出 `findings`，**严禁**借改动解读把未改动旧代码的非阻塞 `suggestion` 或已放行项重新塞回 `findings`。\n")
			b.WriteString("   - `### 本轮新增改动`：简要说明相对上一轮评审后新推送了哪些修改。\n")
		} else {
			b.WriteString("   - **【评审意见与改动解读一致性校验（重要）】**：凡是在「缺点与权衡」或「上线风险」中指出的、**属于具体代码实现或工程规范层面的可改问题**（例如硬编码路由/应用 ID 清单、缺少判空导致埋点异常、生产 MR 混入无关流程文档、状态丢失/并发隐患等），**必须同步在 `findings` 中输出对应的 `blocker` 或 `suggestion` 条目并精确定位到 `filePath` 和 `line`**，绝不能只在改动解读里提到而漏掉 `findings`！只有纯背景说明或短期合理取舍才无需放进 `findings`。\n")
		}
	}

	if allowReadOnlyTools {
		b.WriteString("7. 【本地仓库只读查证预算（必须严格遵守）】本地已存在该仓库只读副本（" + in.LocalRepoPath + "），你最多只能执行 **2 轮只读查看（总计不超过 4 次 read_file/Grep/Glob）**：\n")
		b.WriteString("   - 仅在需要核实上下游调用方、DTO/协议定义或边界逻辑时直接读取 1~3 个关联源码文件（跳过 AGENTS.md / CLAUDE.md / codex-steering / 无关文档）；\n")
		b.WriteString("   - 严禁执行任何终端 shell 命令、严禁修改文件、严禁调用 subagent/swarm/workflow/schedule；查证完立刻输出 JSON。\n")
	}

	b.WriteString("\n严格 JSON 输出格式：\n")
	b.WriteString(`{"verdict":"pass|issues","summary":"简短自然的整体评审意见（1~3句，直接发往云效）","changeBrief":"给评审人看的 Markdown 改动解读（含改动目的、核心改动点、设计方案要点、业务逻辑与流转、设计方案评审[优缺点与权衡]、上线风险与方案依赖，必要时含 flowchart mermaid）","inspectedLocalRepo":"可选：若查了本地仓库填仓库名","findings":[{"severity":"blocker|suggestion","filePath":"相对文件路径","line":142,"title":"一句话问题标题","detail":"直接说明问题原因与可能后果（1~2句）","suggestion":"具体改法（简明，可留空）"}]}` + "\n\n")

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

	if in.AlibabaP3CEnabled && hasJavaReviewScope(in) {
		b.WriteString("\n【阿里巴巴 Java 开发手册（P3C）核心规约（本次涉及 Java / MyBatis 变更，须重点核查）】\n")
		b.WriteString("- 集合与空指针：包装类（Integer/Long 等）严禁 `==` 比较（须用 `Objects.equals`）；`Arrays.asList`/`List.subList` 返回视图禁止做 `add`/`remove`/`clear` 或强转 `ArrayList`；`foreach` 内禁止直接增删元素（改用 `Iterator` 或 `removeIf`）；`Collectors.toMap` 须指定 mergeFunction 防重复 key 异常并注意 null value 抛 NPE；避免未判空直接自动拆箱或对外返回 `null` 集合。\n")
		b.WriteString("- 并发与线程池：严禁使用 `Executors.newFixedThreadPool`/`newCachedThreadPool`/`newSingleThreadExecutor`（须显式用 `ThreadPoolExecutor` 指定有界队列、拒绝策略与有意义的线程名）；`ThreadLocal` 须在 `try/finally` 中调用 `remove()` 防内存泄漏和上下文串扰；禁止将非线程安全的 `SimpleDateFormat` 声明为 `static` 共享（改用 `DateTimeFormatter` 或 `ThreadLocal`）；双检锁变量须加 `volatile`，锁内避免 DB/RPC 慢 IO，`Lock`/`CountDownLatch` 须在 `finally` 中释放。\n")
		b.WriteString("- 异常与日志：禁止空 `catch` 吞异常或仅 `e.printStackTrace()`；`finally` 块中禁止 `return` 吞异常；日志统一用 `{}` 占位符禁止字符串拼接，异常日志须将 `e` 作为最后参数保留堆栈；避免高频循环无节制刷日志或打印密码/Token/手机号等敏感信息。\n")
		b.WriteString("- 数值、字符串与常量：金额与精确计算严禁使用 `float`/`double` 或 `new BigDecimal(double)`（须用 `BigDecimal.valueOf` 或字符串构造）；循环内避免 `+` 拼字符串（用 `StringBuilder`）；`String.split` 注意正则转义（`.`/`|`）及末尾空串；可变业务 ID、路由白名单与魔法值避免硬编码散落。\n")
		b.WriteString("- MySQL 与 MyBatis：禁止 `SELECT *`、缺条件或无索引的 `UPDATE`/`DELETE`、MyBatis `${}` 拼接防 SQL 注入（须用 `#{}`）；`IN` 列表须判空并控制批量上限；避免循环内 N+1 查库/写库；`@Transactional` 注意同类自调用失效、合理指定 `rollbackFor` 且避免事务内包含外部 RPC/MQ 慢调用。\n")
		b.WriteString("- 高信噪比边界：仅针对上述真正会导致线上故障、性能退化或明显维护隐患的 P3C 违规项输出 `findings`（可简明注明对应规约要点），**严禁**报缺少 `@author`/Javadoc、注释空格、import 顺序等纯格式细枝末节。\n")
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
		b.WriteString(fmt.Sprintf("\n【上一轮评审记录（第 %d 轮 · 复审收敛原则，必须严格遵守）】\n", in.PreviousRound.Round))
		b.WriteString("- 复审核心目标只有两件：(1) 逐条核对下方「待核验问题」是否已修复（已修好的不要再报，确实未修或修歪的继续指出）；(2) 审查「本次新推送的增量 Diff」是否引入了新缺陷或回归。\n")
		b.WriteString("- **严禁翻旧账 / 挤牙膏**：对于上一轮已审过且本轮未改动的代码，**禁止新增 `suggestion` 级别意见**；只有当本次增量改动本身有问题，或在旧代码中发现会导致线上故障、数据损坏或安全漏洞的严重 `blocker` 时才允许新增。\n")
		b.WriteString("- **严禁锚定扩散**：不要因为上一轮提过某条小建议（如异常日志格式、局部命名或风格），就顺藤摸瓜去翻扫未改动的老代码补提同类 `suggestion`。\n")
		if in.PreviousRound.Summary != "" {
			b.WriteString("上一轮结论：" + truncateRunes(in.PreviousRound.Summary, 400) + "\n")
		}
		activeList := in.ActivePrevFindings
		if len(activeList) == 0 && len(in.DismissedFindings) == 0 && len(in.PreviousRound.Findings) > 0 {
			// Backwards-compatible fallback when caller only populates PreviousRound.
			activeList = in.PreviousRound.Findings
		}
		if len(activeList) > 0 {
			b.WriteString("上一轮待核验的问题（请逐条核对本轮新提交是否已修好，修好的不要再报，未修好的继续指出）：\n")
			for i, f := range activeList {
				loc := f.FilePath
				if f.Line > 0 {
					loc = fmt.Sprintf("%s:%d", f.FilePath, f.Line)
				}
				b.WriteString(fmt.Sprintf("%d. [%s] %s - %s：%s\n", i+1, f.Severity, loc, f.Title, truncateRunes(f.Detail, 180)))
			}
		} else {
			b.WriteString("上一轮无待修复的未决问题。\n")
		}
		if len(in.DismissedFindings) > 0 {
			b.WriteString("评审人已忽略或上一轮 PASS 已放行的问题（**严禁再次提出**）：\n")
			for i, f := range in.DismissedFindings {
				loc := f.FilePath
				if f.Line > 0 {
					loc = fmt.Sprintf("%s:%d", f.FilePath, f.Line)
				}
				b.WriteString(fmt.Sprintf("%d. [%s] %s - %s\n", i+1, f.Severity, loc, f.Title))
			}
		}
		if len(in.PriorRounds) > 0 {
			b.WriteString("更早轮次简要记录（仅供连贯记忆，已解决的勿重复提及）：\n")
			for _, pr := range in.PriorRounds {
				b.WriteString(fmt.Sprintf("- 第 %d 轮（%s，提交：%s，问题数：%d）：%s\n", pr.Round, fallbackStr(pr.Verdict, "-"), fallbackStr(pr.SubmittedAs, "未提交"), len(pr.Findings), truncateRunes(pr.Summary, 140)))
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

	if in.IncrementalScoped {
		b.WriteString(fmt.Sprintf("\n【本轮增量复审范围（已跳过 %d 个上一轮已审且本轮未改动的文件）】\n", in.SkippedUnchangedCount))
		b.WriteString("下方仅提供本轮新改动或上一轮存在待核验问题的文件 Diff。请专注核验上述问题与本次增量改动，不要因为其他未改动文件未展示而写「未完整核验」。\n")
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

	if in.IncrementalScoped {
		b.WriteString("\n【本次复审涉及文件的带精确行号 Diff】\n")
	} else {
		b.WriteString("\n【带精确行号的完整变更 Diff】\n")
	}
	if strings.TrimSpace(in.AnnotatedDiff) != "" {
		b.WriteString(in.AnnotatedDiff)
	} else if in.IncrementalScoped && strings.TrimSpace(in.IncrementalDiff) != "" {
		b.WriteString("（本轮增量涉及的文件已回退至基线或无剩余 MR 差异，请结合上方增量 Diff 核验上一轮问题是否已解决。）")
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

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// sanitizeLLMJSON repairs common non-strict LLM JSON glitches in one string-aware pass:
// 1. Removes trailing commas before '}' or ']' outside strings.
// 2. Escapes raw literal newlines/tabs/control chars inside JSON strings (e.g. multi-line Markdown in changeBrief).
// 3. Escapes invalid lone backslashes inside JSON strings (e.g. Java regex `\s`/`\d` or Windows paths `C:\src`).
func sanitizeLLMJSON(raw string) string {
	var out strings.Builder
	out.Grow(len(raw) + 32)
	inStr := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inStr {
			if ch == '\\' {
				if i+1 >= len(raw) {
					out.WriteString(`\\`)
					continue
				}
				nx := raw[i+1]
				switch nx {
				case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
					out.WriteByte('\\')
					out.WriteByte(nx)
					i++
				case 'u':
					if i+5 < len(raw) && isHexByte(raw[i+2]) && isHexByte(raw[i+3]) && isHexByte(raw[i+4]) && isHexByte(raw[i+5]) {
						out.WriteString(raw[i : i+6])
						i += 5
					} else {
						out.WriteString(`\\u`)
						i++
					}
				case '\r':
					if i+2 < len(raw) && raw[i+2] == '\n' {
						i += 2
					} else {
						i++
					}
					out.WriteString(`\n`)
				case '\n':
					i++
					out.WriteString(`\n`)
				default:
					// Invalid JSON escape such as \s, \d, \., \' -> double-escape backslash so json.Unmarshal succeeds.
					out.WriteString(`\\`)
				}
				continue
			}
			switch ch {
			case '"':
				inStr = false
				out.WriteByte(ch)
			case '\n':
				out.WriteString(`\n`)
			case '\r':
				out.WriteString(`\r`)
			case '\t':
				out.WriteString(`\t`)
			default:
				if ch < 0x20 {
					fmt.Fprintf(&out, `\u%04x`, ch)
				} else {
					out.WriteByte(ch)
				}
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

// repairTruncatedReviewJSON attempts to close an unclosed top-level review JSON object that was cut off
// mid-stream (e.g. after verdict+summary while writing a long changeBrief). Returns "" if not safely repairable.
func repairTruncatedReviewJSON(raw string) string {
	idx := strings.Index(raw, `{"verdict"`)
	if idx < 0 {
		idx = strings.Index(raw, "{")
	}
	if idx < 0 {
		return ""
	}
	sub := strings.TrimSpace(raw[idx:])
	// Strip a trailing incomplete markdown fence if present.
	sub = strings.TrimRight(sub, "` \t\r\n")
	if sub == "" || !strings.HasPrefix(sub, "{") {
		return ""
	}
	sanitized := sanitizeLLMJSON(sub)
	var stack []byte
	inStr := false
	esc := false
	for i := 0; i < len(sanitized); i++ {
		ch := sanitized[i]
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
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) > 0 && stack[len(stack)-1] == ch {
				stack = stack[:len(stack)-1]
			}
		}
	}
	if !inStr && len(stack) == 0 {
		return sanitized
	}
	var b strings.Builder
	b.WriteString(sanitized)
	if inStr {
		if esc {
			b.WriteByte('\\')
		}
		b.WriteByte('"')
	}
	cur := strings.TrimRight(b.String(), " \t\r\n,:")
	cur = stripJSONTrailingCommas(cur)
	var out strings.Builder
	out.WriteString(cur)
	for i := len(stack) - 1; i >= 0; i-- {
		out.WriteByte(stack[i])
	}
	return stripJSONTrailingCommas(out.String())
}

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
	parsed, reason := ParseReviewAIJSONWithReason(raw)
	return parsed, reason == ""
}

// ParseReviewAIJSONWithReason extracts and parses the structured JSON review output, returning a concrete
// diagnostic reason string on failure (empty string means success).
func ParseReviewAIJSONWithReason(raw string) (ParsedReviewOutput, string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedReviewOutput{}, "输出为空"
	}
	var lastReason string
	candidates := extractReviewJSONCandidates(s)
	for _, cand := range candidates {
		cleaned := sanitizeLLMJSON(strings.TrimSpace(cand))
		if parsed, reason := tryUnmarshalReviewJSONWithReason(cleaned); reason == "" {
			return parsed, ""
		} else if lastReason == "" {
			lastReason = reason
		}
	}
	// Fallback for stream-truncated JSON objects: recover only when verdict & summary are intact
	// and a non-empty findings array wasn't silently cut off into a false pass.
	if repaired := repairTruncatedReviewJSON(s); repaired != "" {
		if parsed, reason := tryUnmarshalReviewJSONWithReason(repaired); reason == "" && strings.TrimSpace(parsed.Summary) != "" {
			hasPartialFindingObj := strings.Contains(s, `"findings"`) && strings.Contains(s[strings.Index(s, `"findings"`):], "{")
			if !(parsed.Verdict == "pass" && hasPartialFindingObj && len(parsed.Findings) == 0) {
				return parsed, ""
			}
		} else if lastReason == "" && reason != "" {
			lastReason = reason
		}
	}
	if lastReason == "" {
		lastReason = "未找到合法 JSON 对象"
	}
	return ParsedReviewOutput{}, lastReason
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
	var briefs []string
	inspectedRepo := ""
	anyIssues := false

	for _, out := range outputs {
		if inspectedRepo == "" && strings.TrimSpace(out.InspectedLocalRepo) != "" {
			inspectedRepo = strings.TrimSpace(out.InspectedLocalRepo)
		}
		if cb := strings.TrimSpace(out.ChangeBrief); cb != "" {
			briefs = append(briefs, cb)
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
		ChangeBrief:        mergeBatchChangeBriefs(briefs),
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

type flexString string

func (fs *flexString) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*fs = ""
		return nil
	}
	var str string
	if json.Unmarshal(b, &str) == nil {
		*fs = flexString(str)
		return nil
	}
	var bv bool
	if json.Unmarshal(b, &bv) == nil {
		if bv {
			*fs = "true"
		} else {
			*fs = ""
		}
		return nil
	}
	var arr []string
	if json.Unmarshal(b, &arr) == nil {
		*fs = flexString(strings.Join(arr, ", "))
		return nil
	}
	var num json.Number
	if json.Unmarshal(b, &num) == nil {
		*fs = flexString(num.String())
		return nil
	}
	*fs = flexString(s)
	return nil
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

var (
	labeledBriefBulletRe = regexp.MustCompile(`^[-*•]\s*\*\*(优点|缺点与权衡|缺点|上线风险|风险评估|方案依赖)\*\*\s*[:：]\s*(.+)$`)
)

func canonicalBriefBulletLabel(raw string) string {
	switch strings.TrimSpace(raw) {
	case "缺点":
		return "缺点与权衡"
	case "风险评估":
		return "上线风险"
	default:
		return strings.TrimSpace(raw)
	}
}

func isNoExternalDepText(s string) bool {
	t := strings.TrimSpace(strings.TrimRight(s, "。.!！"))
	return strings.HasPrefix(t, "无外部依赖") || strings.HasPrefix(t, "无明显外部依赖") || t == "无依赖" || t == "无"
}

func isTestOnlyBatchRiskText(s string) bool {
	return strings.Contains(s, "本批次仅涉及测试") ||
		strings.Contains(s, "纯单测改动") ||
		strings.Contains(s, "仅涉及测试代码") ||
		strings.Contains(s, "仅包含测试代码")
}

func mergeBatchChangeBriefs(briefs []string) string {
	if len(briefs) == 0 {
		return ""
	}
	if len(briefs) == 1 {
		return strings.TrimSpace(briefs[0])
	}
	// Merge same-named Markdown sections across parallel batches so large MRs stay cohesive without repeating headings
	// or stacking duplicate labeled bullets (优点 / 缺点与权衡 / 上线风险 / 方案依赖).
	type sec struct {
		heading     string
		lines       []string
		labelOrder  []string
		labelValues map[string][]string
	}
	var order []string
	secMap := map[string]*sec{}
	ensureSec := func(h string) *sec {
		key := strings.TrimSpace(h)
		s, ok := secMap[key]
		if !ok {
			s = &sec{heading: key, labelValues: map[string][]string{}}
			secMap[key] = s
			order = append(order, key)
		}
		return s
	}
	addToSec := func(h, line string) {
		s := ensureSec(h)
		s.lines = append(s.lines, line)
	}
	addLabeledToSec := func(h, label, val string) {
		s := ensureSec(h)
		val = strings.TrimSpace(val)
		if val == "" {
			return
		}
		if _, exists := s.labelValues[label]; !exists {
			s.labelOrder = append(s.labelOrder, label)
		}
		for _, prev := range s.labelValues[label] {
			if prev == val || strings.Contains(prev, val) {
				return
			}
		}
		s.labelValues[label] = append(s.labelValues[label], val)
	}

	seenBullet := map[string]bool{}
	hasMermaid := false
	for _, b := range briefs {
		curHeading := ""
		inFence := false
		isMermaidFence := false
		skipFence := false
		for _, rawLn := range strings.Split(strings.ReplaceAll(strings.TrimSpace(b), "\r\n", "\n"), "\n") {
			tr := strings.TrimSpace(rawLn)
			if strings.HasPrefix(tr, "```") {
				if !inFence {
					inFence = true
					isMermaidFence = strings.HasPrefix(strings.ToLower(tr), "```mermaid")
					skipFence = isMermaidFence && hasMermaid
					if isMermaidFence && !hasMermaid {
						hasMermaid = true
					}
					if !skipFence {
						addToSec(curHeading, rawLn)
					}
				} else {
					if !skipFence {
						addToSec(curHeading, rawLn)
					}
					inFence = false
					isMermaidFence = false
					skipFence = false
				}
				continue
			}
			if inFence {
				if !skipFence {
					addToSec(curHeading, rawLn)
				}
				continue
			}
			if strings.HasPrefix(tr, "### ") || strings.HasPrefix(tr, "## ") {
				curHeading = tr
				ensureSec(curHeading)
				continue
			}
			if tr == "" {
				continue
			}
			if m := labeledBriefBulletRe.FindStringSubmatch(tr); len(m) == 3 {
				addLabeledToSec(curHeading, canonicalBriefBulletLabel(m[1]), m[2])
				continue
			}
			dedupKey := curHeading + "|" + tr
			if seenBullet[dedupKey] {
				continue
			}
			seenBullet[dedupKey] = true
			// Avoid duplicating the opening purpose prose across every batch.
			if strings.Contains(curHeading, "改动目的") && secMap[curHeading] != nil && len(secMap[curHeading].lines) >= 1 {
				continue
			}
			addToSec(curHeading, rawLn)
		}
	}
	var sb strings.Builder
	for _, h := range order {
		s := secMap[h]
		if s == nil || (len(s.lines) == 0 && len(s.labelOrder) == 0) {
			continue
		}
		var outLines []string
		outLines = append(outLines, s.lines...)
		for _, lbl := range s.labelOrder {
			vals := s.labelValues[lbl]
			if len(vals) == 0 {
				continue
			}
			filtered := vals
			if lbl == "方案依赖" {
				var realDeps []string
				for _, v := range vals {
					if !isNoExternalDepText(v) {
						realDeps = append(realDeps, v)
					}
				}
				if len(realDeps) > 0 {
					filtered = realDeps
				} else {
					filtered = vals[:1]
				}
			} else if lbl == "上线风险" {
				var realRisks []string
				for _, v := range vals {
					if !isTestOnlyBatchRiskText(v) {
						realRisks = append(realRisks, v)
					}
				}
				if len(realRisks) > 0 {
					filtered = realRisks
				}
			}
			trimmed := make([]string, 0, len(filtered))
			for _, v := range filtered {
				v = strings.TrimSpace(strings.TrimRight(v, "；;"))
				if v != "" {
					trimmed = append(trimmed, v)
				}
			}
			if len(trimmed) > 0 {
				outLines = append(outLines, fmt.Sprintf("- **%s**：%s", lbl, strings.Join(trimmed, "；")))
			}
		}
		if len(outLines) == 0 {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		if s.heading != "" {
			sb.WriteString(s.heading)
			sb.WriteByte('\n')
		}
		sb.WriteString(strings.Join(outLines, "\n"))
	}
	return strings.TrimSpace(sb.String())
}

func tryUnmarshalReviewJSON(raw string) (ParsedReviewOutput, bool) {
	out, reason := tryUnmarshalReviewJSONWithReason(raw)
	return out, reason == ""
}

func tryUnmarshalReviewJSONWithReason(raw string) (ParsedReviewOutput, string) {
	var payload struct {
		Verdict            flexString `json:"verdict"`
		Summary            flexString `json:"summary"`
		ChangeBrief        flexString `json:"changeBrief"`
		ChangeBriefSnake   flexString `json:"change_brief"`
		Overview           flexString `json:"overview"`
		InspectedLocalRepo flexString `json:"inspectedLocalRepo"`
		Findings           []struct {
			Severity   flexString `json:"severity"`
			FilePath   flexString `json:"filePath"`
			File       flexString `json:"file"`
			Line       flexInt    `json:"line"`
			LineEnd    flexInt    `json:"lineEnd"`
			Title      flexString `json:"title"`
			Detail     flexString `json:"detail"`
			Message    flexString `json:"message"`
			Suggestion flexString `json:"suggestion"`
		} `json:"findings"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return ParsedReviewOutput{}, err.Error()
	}
	vLow := strings.ToLower(strings.TrimSpace(string(payload.Verdict)))
	brief := SanitizeReviewComment(fallbackStr(fallbackStr(string(payload.ChangeBrief), string(payload.ChangeBriefSnake)), string(payload.Overview)))
	if vLow == "" && strings.TrimSpace(string(payload.Summary)) == "" && brief == "" && len(payload.Findings) == 0 {
		return ParsedReviewOutput{}, "JSON 缺少 verdict/summary/findings 字段"
	}
	inspRepo := strings.TrimSpace(string(payload.InspectedLocalRepo))
	if strings.EqualFold(inspRepo, "false") || strings.EqualFold(inspRepo, "none") {
		inspRepo = ""
	}
	out := ParsedReviewOutput{
		Summary:            strings.TrimSpace(string(payload.Summary)),
		ChangeBrief:        brief,
		InspectedLocalRepo: inspRepo,
	}
	for _, f := range payload.Findings {
		title := strings.TrimSpace(string(f.Title))
		detail := strings.TrimSpace(string(f.Detail))
		if detail == "" {
			detail = strings.TrimSpace(string(f.Message))
		}
		if title == "" && detail == "" {
			continue
		}
		if title == "" {
			title = truncateRunes(detail, 48)
		}
		sev := strings.ToLower(strings.TrimSpace(string(f.Severity)))
		if sev == "high" || sev == "critical" || sev == "error" || sev == "must" || sev == "p0" || sev == "p1" || sev == "blocker" {
			sev = "blocker"
		} else {
			sev = "suggestion"
		}
		fp := NormalizeDiffPath(fallbackStr(string(f.FilePath), string(f.File)))
		out.Findings = append(out.Findings, ParsedReviewFinding{
			Severity:   sev,
			FilePath:   fp,
			Line:       int(f.Line),
			LineEnd:    int(f.LineEnd),
			Title:      title,
			Detail:     detail,
			Suggestion: strings.TrimSpace(string(f.Suggestion)),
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
	return out, ""
}

// BuildChangeBriefPrompt builds a focused prompt to generate only the reviewer-facing ChangeBrief
// (useful for backfilling historical / already-submitted MRs without altering their review verdict or status).
func BuildChangeBriefPrompt(in ReviewPromptInput) (sysPrompt, userPrompt string) {
	sysPrompt = "你是一位务实、经验丰富的技术负责人助手。请根据提供的云效 MR 信息、关联需求上下文与代码变更，输出清晰、自然、直白的中文 Markdown 改动解读，帮助评审人快速判断改动目的、设计方案和业务逻辑是否合理。直接输出 Markdown 正文（禁止 AI 套话和空泛评价）。"

	var b strings.Builder
	b.WriteString("请为下面这个云效代码合并请求（MR）生成「改动解读」，控制在 300~900 字，按以下结构输出：\n")
	b.WriteString("- `### 改动目的`：结合关联需求/缺陷、MR 说明与代码改动，1~2 句说清这次提交解决什么问题；未关联需求时据代码如实说明。\n")
	b.WriteString("- `### 核心改动点`：按功能/模块归类列出具体改动，带关键相对文件名（用反引号包裹，如 `` `FooService.java` ``），不要平铺文件名流水账。\n")
	b.WriteString("- `### 设计方案要点`：提炼接口、数据结构、表结构、配置、缓存、事务、并发或兼容性等关键设计思路。\n")
	b.WriteString("- `### 业务逻辑与流转`：用直白的业务语言说明主流程、关键判断分支和边界行为；仅当涉及多步流转、状态变化或跨模块链路时，附一段简洁的 ` ```mermaid ` 流程图（严格用 `flowchart LR` 或 `flowchart TD`，节点不超过 10 个，文案简短且不写 HTML 标签）；简单改动不强行画图。\n")
	b.WriteString("- `### 设计方案评审`：站在技术负责人视角客观评价本次设计方案的优缺点，分成两小点：\n")
	b.WriteString("  - **优点**：具体指出设计合理、复用得当、解耦清晰、性能/并发/安全/兼容性做得好的地方（禁止空泛夸奖）。\n")
	b.WriteString("  - **缺点与权衡**：客观指出潜在局限、隐含假设、边界风险、维护或扩展成本，以及是否存在更稳妥的替代方案；若是小修小补，直接评估是否治本、有无副作用。**凡能定位到具体变更文件的缺点，必须用反引号标注带扩展名的文件名及行号（如 `` `TraceIdFilter.java:42` `` 或 `` `TraceIdFilter.java` ``）**，方便评审人点击跳转到 Diff。\n")
	b.WriteString("- `### 上线风险与方案依赖`：帮助评审人把控上线窗口与发布协同，分成两小点：\n")
	b.WriteString("  - **上线风险**：标明风险等级（低/中/高）并聚焦发布与灰度期的真实隐患，如存量数据或旧客户端兼容、缓存/索引切换抖动、配置缺失或热更新边界、SQL 锁表或慢查询、回滚难度及上线后需盯防的关键指标；涉及具体文件时用反引号标注文件名/行号；低风险改动简短说明即可，不危言耸听。\n")
	b.WriteString("  - **方案依赖**：列明上线前后的前置条件或跨端协同项（如 SQL/索引迁移、Apollo 配置新增或修改、上下游服务/前端/App 配套发布顺序、历史数据回刷或索引重建等）；若无外部依赖，直接写「无外部依赖」。\n\n")

	b.WriteString("【MR 基本信息】\n")
	b.WriteString(fmt.Sprintf("- 仓库：%s #%s\n", fallbackStr(in.MR.RepoName, in.MR.RepoID), in.MR.LocalID))
	b.WriteString(fmt.Sprintf("- 标题：%s\n", in.MR.Title))
	if in.MR.AuthorName != "" {
		b.WriteString(fmt.Sprintf("- 提交人：%s\n", in.MR.AuthorName))
	}
	if in.MR.SourceBranch != "" || in.MR.TargetBranch != "" {
		b.WriteString(fmt.Sprintf("- 分支：%s -> %s\n", in.MR.SourceBranch, in.MR.TargetBranch))
	}
	if len(in.FileStats) > 0 || in.TotalAdded > 0 || in.TotalDeleted > 0 {
		b.WriteString(fmt.Sprintf("- 变更规模：%d 个文件，+%d / -%d 行\n", len(in.FileStats), in.TotalAdded, in.TotalDeleted))
	}
	if desc := strings.TrimSpace(in.MR.Description); desc != "" {
		b.WriteString("- MR 说明：\n" + truncateRunes(desc, 1500) + "\n")
	}
	if info := strings.TrimSpace(in.LinkedWorkitemInfo); info != "" {
		b.WriteString("- 关联需求/缺陷上下文：\n" + truncateRunes(info, 1200) + "\n")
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
	b.WriteString("\n【代码变更 Diff】\n")
	if strings.TrimSpace(in.AnnotatedDiff) != "" {
		b.WriteString(truncateRunes(in.AnnotatedDiff, 48000))
	} else {
		b.WriteString("（未获取到完整 Diff，请结合 MR 标题、说明、文件清单与关联需求如实概括。）")
	}
	b.WriteByte('\n')
	return sysPrompt, b.String()
}

// BuildSynthesizeChangeBriefPrompt consolidates multiple parallel batch ChangeBrief drafts
// into one unified, deduplicated, MR-level ChangeBrief without per-batch repetition or contradictions.
func BuildSynthesizeChangeBriefPrompt(in ReviewPromptInput, batchBriefs []string) (sysPrompt, userPrompt string) {
	sysPrompt = "你是一位务实的技术负责人助手。请将多批次并行评审生成的零散改动解读草稿，整合成一份完整、统一、无重复、无自相矛盾的中文 Markdown 改动解读。直接输出最终 Markdown 正文，不加任何开场白或外层说明。"

	var b strings.Builder
	b.WriteString("下面是对同一个大型云效 MR 分批审查后得到的各批次改动解读草稿。请站在**整个 MR 全局视角**把它们合并提炼成一份精炼、清晰、无重复的「改动解读」（300~900 字）：\n\n")
	b.WriteString("【整合硬性要求】\n")
	b.WriteString("1. 每个二级/三级章节和子项在全文只能出现**一次**：\n")
	b.WriteString("   - `### 改动目的`（1~2 句概括整个 MR 的目标）\n")
	b.WriteString("   - `### 核心改动点`（按功能/模块合并归类，带关键相对文件名反引号，去重）\n")
	b.WriteString("   - `### 设计方案要点`（提炼全局设计决策，合并重复表述）\n")
	b.WriteString("   - `### 业务逻辑与流转`（串联完整端到端链路；如需流程图，全文最多保留 1 段最清晰的 ` ```mermaid ` `flowchart LR/TD`，节点 ≤ 10）\n")
	b.WriteString("   - `### 设计方案评审`（严格只输出 **1 条 `- **优点**：...`** 与 **1 条 `- **缺点与权衡**：...`**，把各批次相同优缺点合并去重；凡能定位到具体文件的缺点，保留或补齐反引号文件名/行号引用如 `` `TraceIdFilter.java:42` ``）\n")
	b.WriteString("   - `### 上线风险与方案依赖`（严格只输出 **1 条 `- **上线风险**：...`** 与 **1 条 `- **方案依赖**：...`**）\n")
	b.WriteString("2. **消除批次割裂与矛盾**：\n")
	b.WriteString("   - 严禁出现「本批次」「第 N 批」「该批次仅涉及测试代码」等分批视角表述；\n")
	b.WriteString("   - 上线风险按整个 MR 的最高真实风险综合评估；\n")
	b.WriteString("   - 只要任一批次存在真实外部依赖（如网关透传、Kafka 消息头、SQL/索引、Apollo 配置、跨端发布顺序），统一汇总在唯一的「方案依赖」中，**严禁**再写「无外部依赖」。\n\n")

	b.WriteString("【MR 基本信息】\n")
	b.WriteString(fmt.Sprintf("- 仓库：%s #%s\n", fallbackStr(in.MR.RepoName, in.MR.RepoID), in.MR.LocalID))
	b.WriteString(fmt.Sprintf("- 标题：%s\n", in.MR.Title))
	b.WriteString(fmt.Sprintf("- 变更规模：%d 个文件，+%d / -%d 行\n", len(in.FileStats), in.TotalAdded, in.TotalDeleted))
	if info := strings.TrimSpace(in.LinkedWorkitemInfo); info != "" {
		b.WriteString("- 关联需求/缺陷上下文：\n" + truncateRunes(info, 800) + "\n")
	}
	b.WriteString("\n【待整合的各批次草稿】\n")
	for i, draft := range batchBriefs {
		d := strings.TrimSpace(draft)
		if d == "" {
			continue
		}
		b.WriteString(fmt.Sprintf("\n--- 批次 %d 草稿 ---\n%s\n", i+1, truncateRunes(d, 2200)))
	}
	return sysPrompt, b.String()
}

// ParseChangeBriefOutput accepts either raw Markdown or JSON containing changeBrief/overview.
func ParseChangeBriefOutput(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if parsed, ok := ParseReviewAIJSON(s); ok && strings.TrimSpace(parsed.ChangeBrief) != "" {
		return SanitizeReviewComment(parsed.ChangeBrief)
	}
	// Strip outer ```markdown ... ``` wrapper if the model wrapped the whole answer.
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl > 0 {
			head := strings.ToLower(strings.TrimSpace(s[3:nl]))
			if (head == "" || head == "markdown" || head == "md") && strings.HasSuffix(s, "```") {
				s = strings.TrimSpace(s[nl+1 : len(s)-3])
			}
		}
	}
	return SanitizeReviewComment(s)
}

// MergeFollowUpChangeBrief preserves the complete MR-level ChangeBrief from the previous round
// and refreshes its "### 本轮新增改动" section with the latest incremental review delta.
func MergeFollowUpChangeBrief(prevBrief, deltaBrief string) string {
	prev := strings.TrimSpace(strings.ReplaceAll(prevBrief, "\r\n", "\n"))
	delta := strings.TrimSpace(strings.ReplaceAll(deltaBrief, "\r\n", "\n"))
	if prev == "" {
		return delta
	}
	if delta == "" {
		return prev
	}
	// Strip any stale "### 本轮新增改动" section from prev before appending the latest delta.
	prevLines := strings.Split(prev, "\n")
	cleanedPrev := make([]string, 0, len(prevLines))
	skipping := false
	for _, ln := range prevLines {
		tr := strings.TrimSpace(ln)
		if strings.HasPrefix(tr, "### ") || strings.HasPrefix(tr, "## ") {
			skipping = strings.Contains(tr, "本轮新增改动")
		}
		if !skipping {
			cleanedPrev = append(cleanedPrev, ln)
		}
	}
	base := strings.TrimSpace(strings.Join(cleanedPrev, "\n"))

	// Extract the "### 本轮新增改动" body from delta if present, or wrap a short delta directly.
	var deltaBody []string
	foundDeltaHeading := false
	hasFullSections := strings.Contains(delta, "### 改动目的")
	for _, ln := range strings.Split(delta, "\n") {
		tr := strings.TrimSpace(ln)
		if strings.HasPrefix(tr, "### ") || strings.HasPrefix(tr, "## ") {
			if strings.Contains(tr, "本轮新增改动") {
				foundDeltaHeading = true
				continue
			}
			if foundDeltaHeading {
				break
			}
			continue
		}
		if foundDeltaHeading {
			deltaBody = append(deltaBody, ln)
		}
	}
	var deltaText string
	if foundDeltaHeading {
		deltaText = strings.TrimSpace(strings.Join(deltaBody, "\n"))
	} else if !hasFullSections {
		deltaText = delta
	}
	if deltaText == "" {
		return base
	}
	if base == "" {
		return "### 本轮新增改动\n" + deltaText
	}
	return base + "\n\n### 本轮新增改动\n" + deltaText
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
