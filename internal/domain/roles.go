package domain

import (
	"strings"
	"time"
)

// RoleProfile selects a colleague-friendly default workspace capability bundle.
type RoleProfile string

const (
	RoleDev    RoleProfile = "dev"    // 研发全能（完整代码/终端/Git/云效/DevOps）
	RoleQA     RoleProfile = "qa"     // 测试质量（云端 AI + 云效缺陷流转 + 批量验收）
	RolePM     RoleProfile = "pm"     // 产品经理（云端 AI + 云效需求 + 钉钉/滴答）
	RoleOps    RoleProfile = "ops"    // 运营 / 综合办公（云端 AI + 钉钉/滴答/本地待办）
	RoleCustom RoleProfile = "custom" // 自定义组合
)

// NormalizeRoleProfile coerces unknown strings to RoleDev.
func NormalizeRoleProfile(raw string) RoleProfile {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(RoleDev):
		return RoleDev
	case string(RoleQA):
		return RoleQA
	case string(RolePM):
		return RolePM
	case string(RoleOps):
		return RoleOps
	case string(RoleCustom):
		return RoleCustom
	default:
		return RoleDev
	}
}

// FeatureFlags controls orthogonal capabilities so one StarHelm binary cleanly serves
// developers, QA engineers, product managers, and operations colleagues.
type FeatureFlags struct {
	CloudAIStation bool `json:"cloudAiStation"` // Zero-dependency Cloud AI Assistant station
	CLIStations    bool `json:"cliStations"`    // Local CLI / Desktop stations (Orca/Claude/Codex/AGY/Cursor)
	CodeWorkspace  bool `json:"codeWorkspace"`  // Local code repo / workspace selector (off => default __noncode__)
	TerminalView   bool `json:"terminalView"`   // Live terminal screen view (off => default conversation flow)
	GitWorkbench   bool `json:"gitWorkbench"`   // Worktree cleanup, inline Diff, rollback, cross-review
	YunxiaoSource  bool `json:"yunxiaoSource"`  // Yunxiao workitems sync & writeback
	DevOpsPipeline bool `json:"devopsPipeline"` // Codeup MR & Flow pipeline panel
	CodeReview     bool `json:"codeReview"`     // Optional plugin-style Yunxiao MR Code Review (default OFF even in RoleDev)
	Dida365        bool `json:"dida365"`        // Optional Dida365 / TickTick two-way sync plugin (default OFF)
	MatrixView     bool `json:"matrixView"`     // Optional multi-pane live monitor view in left nav rail (default OFF)
	SwimlaneView   bool `json:"swimlaneView"`   // Optional global stage swimlane view in left nav rail (default OFF)
}

// FeaturesForRole returns the recommended capability bundle for a role profile.
func FeaturesForRole(role RoleProfile) FeatureFlags {
	switch NormalizeRoleProfile(string(role)) {
	case RoleQA:
		return FeatureFlags{
			CloudAIStation: true,
			CLIStations:    false,
			CodeWorkspace:  false,
			TerminalView:   false,
			GitWorkbench:   false,
			YunxiaoSource:  true,
			DevOpsPipeline: false,
		}
	case RolePM:
		return FeatureFlags{
			CloudAIStation: true,
			CLIStations:    false,
			CodeWorkspace:  false,
			TerminalView:   false,
			GitWorkbench:   false,
			YunxiaoSource:  true,
			DevOpsPipeline: false,
		}
	case RoleOps:
		return FeatureFlags{
			CloudAIStation: true,
			CLIStations:    false,
			CodeWorkspace:  false,
			TerminalView:   false,
			GitWorkbench:   false,
			YunxiaoSource:  false,
			DevOpsPipeline: false,
		}
	default: // RoleDev & RoleCustom fallback
		return FeatureFlags{
			CloudAIStation: true,
			CLIStations:    true,
			CodeWorkspace:  true,
			TerminalView:   true,
			GitWorkbench:   true,
			YunxiaoSource:  true,
			DevOpsPipeline: true,
		}
	}
}

// EffectiveRoleProfile returns the active profile, defaulting to RoleDev for backward compatibility.
func (cfg AppSettings) EffectiveRoleProfile() RoleProfile {
	if strings.TrimSpace(string(cfg.RoleProfile)) == "" {
		return RoleDev
	}
	return NormalizeRoleProfile(string(cfg.RoleProfile))
}

func hasLegacyDidaSetup(cfg AppSettings) bool {
	didaEP := strings.TrimSpace(cfg.DidaEndpoint)
	return strings.TrimSpace(cfg.DidaToken) != "" ||
		strings.TrimSpace(cfg.DidaMCPHeaders) != "" ||
		(didaEP != "" && !strings.HasPrefix(didaEP, "https://mcp.dida365.com"))
}

// EffectiveFeatures returns the resolved feature flags, falling back to the role preset if unset.
func (cfg AppSettings) EffectiveFeatures() FeatureFlags {
	if cfg.Features != nil {
		f := *cfg.Features
		// One-time upgrade migration: preserve Dida365 for existing users who already configured Dida credentials
		// before Features.Dida365 existed; once DidaFeatureMigrated is persisted, explicit user toggles always win.
		if !f.Dida365 && !cfg.DidaFeatureMigrated && hasLegacyDidaSetup(cfg) {
			f.Dida365 = true
		}
		return f
	}
	f := FeaturesForRole(cfg.EffectiveRoleProfile())
	if !cfg.DidaFeatureMigrated && hasLegacyDidaSetup(cfg) {
		f.Dida365 = true
	}
	return f
}

// NormalizeStreamViewMode coerces unknown strings to "auto".
func NormalizeStreamViewMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "term":
		return "term"
	case "steps":
		return "steps"
	case "raw":
		return "raw"
	default:
		return "auto"
	}
}

// DefaultStreamViewForRole returns the recommended initial stream view for a role profile.
func DefaultStreamViewForRole(role RoleProfile) string {
	switch NormalizeRoleProfile(string(role)) {
	case RoleQA, RolePM, RoleOps:
		return "steps"
	default: // RoleDev & RoleCustom fallback
		return "term"
	}
}

// EffectiveDefaultStreamView resolves the default output stream view ("term" | "steps" | "raw").
func (cfg AppSettings) EffectiveDefaultStreamView() string {
	mode := NormalizeStreamViewMode(cfg.DefaultStreamView)
	if mode == "term" || mode == "steps" || mode == "raw" {
		return mode
	}
	if cfg.EffectiveFeatures().TerminalView {
		return "term"
	}
	return "steps"
}

// DefaultPromptTemplatesForRole provides starter quick-action prompt chips tailored to each role.
func DefaultPromptTemplatesForRole(role RoleProfile) []PromptTemplate {
	switch NormalizeRoleProfile(string(role)) {
	case RolePM:
		return []PromptTemplate{
			{Label: "提炼需求与验收", Slash: "req", Category: "需求", Pinned: true, Text: "请从以上背景中提炼：1）核心业务目标与用户痛点；2）具体功能需求清单；3）清晰可验证的验收标准；4）待确认的边界问题。"},
			{Label: "输出 PRD 大纲", Slash: "prd", Category: "文档", Pinned: true, Text: "请基于当前任务内容整理一份结构化 PRD 方案大纲，包含背景目标、用户流程、核心交互与异常场景、数据埋点及里程碑建议。"},
			{Label: "整理同步回复", Slash: "sync", Category: "沟通", Pinned: true, Text: "请将当前讨论与结论提炼成一段简洁、重点突出的钉钉同步消息，方便直接发给相关同事对齐。"},
		}
	case RoleQA:
		return []PromptTemplate{
			{Label: "生成测试用例", Slash: "case", Category: "测试", Pinned: true, Text: "请根据当前需求与描述生成结构化测试用例清单，覆盖核心主流程、边界值、异常回退与权限/兼容性检查点。"},
			{Label: "整理复现与回归", Slash: "bug", Category: "排障", Pinned: true, Text: "请帮我把当前问题描述整理成规范的缺陷报告：复现步骤、实际结果、预期结果、影响范围及回归验证清单。"},
			{Label: "起草验收结论", Slash: "accept", Category: "验收", Pinned: true, Text: "请根据当前验证情况起草一段简洁清晰的提测/验收结论回复，标明通过项、遗留风险与后续建议。"},
		}
	case RoleOps:
		return []PromptTemplate{
			{Label: "提取待办清单", Slash: "todo", Category: "协作", Pinned: true, Text: "请把以上消息和内容拆解成可执行的待办事项清单，标明优先级、关键时间节点和需要跟进的对接人。"},
			{Label: "起草通知 / 回复", Slash: "notice", Category: "沟通", Pinned: true, Text: "请帮我起草一版语气专业、清晰友好的对外通知或群回复文案，重点突出行动指引与时间点。"},
			{Label: "汇总工作日报", Slash: "report", Category: "汇报", Pinned: true, Text: "请将当前任务要点提炼为简洁的工作进展汇报（已完成、进行中、待协调风险），便于直接发群或填日志。"},
		}
	default:
		return []PromptTemplate{
			{Label: "先查根因再改", Slash: "rootcause", Category: "排障", Pinned: true, Text: "请先定位根本原因并说明影响范围，给出最小修改方案后再实施改动并补充回归验证。"},
			{Label: "补单测并验证", Slash: "test", Category: "研发", Pinned: true, Text: "完成实现后请补充对应单元测试或端到端验证，并输出真实命令结果与关键结论。"},
			{Label: "仅排查不改代码", Slash: "readonly", Category: "排障", Pinned: true, Text: "请只读排查并给出根因证据、代码位置与修复建议，暂不修改文件。"},
		}
	}
}

// DefaultCloudAISystemPromptForRole returns a clean, role-aware default system prompt for StationCloudAI.
func DefaultCloudAISystemPromptForRole(role RoleProfile) string {
	switch NormalizeRoleProfile(string(role)) {
	case RolePM:
		return "你是星舵内置的资深产品协作助手。请用清晰、结构化、易懂的中文直接输出结论、需求要点、验收标准或沟通草稿，避免空话与堆砌技术黑话。"
	case RoleQA:
		return "你是星舵内置的资深质量与测试协作助手。请围绕可验证性，用清晰条理的中文输出测试用例、复现步骤、回归检查项与验收结论。"
	case RoleOps:
		return "你是星舵内置的高效办公与运营协作助手。请用简洁、自然、可直接发送的中文整理待办拆解、文案草稿、活动/客诉处理建议与工作汇报。"
	default:
		return "你是星舵内置的云端 AI 协作助手。请直接围绕任务目标输出结构清晰、可落地的中文结论、方案或回复草稿。"
	}
}

// EffectiveCloudAgentConfig synthesizes a zero-dependency CustomAgentConfig for StationCloudAI,
// preferring explicit CloudAI* fields and falling back to legacy Polish* OpenAI-compatible API settings.
func (cfg AppSettings) EffectiveCloudAgentConfig() (CustomAgentConfig, bool) {
	proto := strings.ToLower(strings.TrimSpace(cfg.CloudAIProtocol))
	if proto != "anthropic" {
		proto = "openai"
	}
	baseURL := strings.TrimSpace(cfg.CloudAIBaseURL)
	apiKey := strings.TrimSpace(cfg.CloudAIAPIKey)
	hasKey := apiKey != "" || cfg.HasCloudAIAPIKey
	model := strings.TrimSpace(cfg.CloudAIModel)

	if baseURL == "" && strings.TrimSpace(cfg.PolishBaseURL) != "" {
		baseURL = strings.TrimSpace(cfg.PolishBaseURL)
		if !hasKey {
			apiKey = strings.TrimSpace(cfg.PolishAPIKey)
			hasKey = apiKey != "" || cfg.HasPolishAPIKey
		}
		if model == "" {
			model = strings.TrimSpace(cfg.PolishModel)
		}
	}
	if model == "" && baseURL != "" {
		model = "gpt-4o-mini"
	}
	sysPrompt := strings.TrimSpace(cfg.CloudAISystemPrompt)
	if sysPrompt == "" {
		sysPrompt = DefaultCloudAISystemPromptForRole(cfg.EffectiveRoleProfile())
	}

	ca := CustomAgentConfig{
		ID:           "cloud_ai",
		Name:         "AI 助手（云端）",
		Role:         "零依赖云端协作助手（写文档 / 理需求 / 拆待办 / 拟回复）",
		Protocol:     proto,
		BaseURL:      baseURL,
		APIKey:       apiKey,
		HasAPIKey:    hasKey,
		Model:        model,
		SystemPrompt: sysPrompt,
		ToolsEnabled: false,
		DefaultMode:  PermReadOnly,
		Enabled:      true,
		ShowInDock:   true,
	}
	ready := baseURL != "" && model != "" && (hasKey || isLocalURLHost(baseURL))
	return ca, ready
}

func isLocalURLHost(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.Contains(s, "://localhost") ||
		strings.Contains(s, "://127.0.0.1") ||
		strings.Contains(s, "://[::1]") ||
		strings.Contains(s, "://0.0.0.0")
}

// TeamPreset is a sanitized, shareable configuration template (.starhelm-preset.json) for onboarding teammates.
// Personal credentials (Dida/Yunxiao/DingTalk tokens) and machine-local paths are NEVER included.
type TeamPreset struct {
	SchemaVersion          int              `json:"schemaVersion"`
	PresetName             string           `json:"presetName"`
	ExportedAt             string           `json:"exportedAt"`
	DefaultRole            RoleProfile      `json:"defaultRole,omitempty"`
	Features               *FeatureFlags    `json:"features,omitempty"`
	DefaultStreamView      string           `json:"defaultStreamView,omitempty"`
	CloudAIProtocol        string           `json:"cloudAiProtocol,omitempty"`
	CloudAIBaseURL         string           `json:"cloudAiBaseUrl,omitempty"`
	CloudAIModel           string           `json:"cloudAiModel,omitempty"`
	CloudAISystemPrompt    string           `json:"cloudAiSystemPrompt,omitempty"`
	IncludeSharedAPIKey    bool             `json:"includeSharedApiKey,omitempty"`
	SharedCloudAIAPIKey    string           `json:"sharedCloudAiApiKey,omitempty"`
	YunxiaoEndpoint        string           `json:"yunxiaoEndpoint,omitempty"`
	YunxiaoOrgID           string           `json:"yunxiaoOrgId,omitempty"`
	IncludedYXProjects     []string         `json:"includedYunxiaoProjects,omitempty"`
	DingTalkMode           string           `json:"dingTalkMode,omitempty"`
	DingTalkIgnoreGroups   []string         `json:"dingTalkIgnoreGroups,omitempty"`
	DingTalkIgnoreKeywords []string         `json:"dingTalkIgnoreKeywords,omitempty"`
	PromptTemplates        []PromptTemplate `json:"promptTemplates,omitempty"`
	ThemeID                string           `json:"themeId,omitempty"`
	ColorMode              string           `json:"colorMode,omitempty"`
}

// BuildSanitizedTeamPreset creates a safe team preset from AppSettings with all personal secrets & local paths stripped.
func BuildSanitizedTeamPreset(cfg AppSettings, presetName string, defaultRole RoleProfile, includeSharedKey bool) TeamPreset {
	role := NormalizeRoleProfile(string(defaultRole))
	if strings.TrimSpace(string(defaultRole)) == "" {
		role = cfg.EffectiveRoleProfile()
	}
	name := strings.TrimSpace(presetName)
	if name == "" {
		name = "星舵团队预设配置"
	}
	feats := FeaturesForRole(role)
	if cfg.Features != nil && role == cfg.EffectiveRoleProfile() {
		feats = *cfg.Features
	}

	ca, _ := cfg.EffectiveCloudAgentConfig()
	p := TeamPreset{
		SchemaVersion:          1,
		PresetName:             name,
		ExportedAt:             time.Now().UTC().Format(time.RFC3339),
		DefaultRole:            role,
		Features:               &feats,
		DefaultStreamView:      NormalizeStreamViewMode(cfg.DefaultStreamView),
		CloudAIProtocol:        ca.Protocol,
		CloudAIBaseURL:         ca.BaseURL,
		CloudAIModel:           ca.Model,
		CloudAISystemPrompt:    strings.TrimSpace(cfg.CloudAISystemPrompt),
		YunxiaoOrgID:           strings.TrimSpace(cfg.YunxiaoOrgID),
		IncludedYXProjects:     append([]string(nil), cfg.IncludedYXProjects...),
		DingTalkMode:           strings.TrimSpace(cfg.DingTalkMode),
		DingTalkIgnoreGroups:   append([]string(nil), cfg.DingTalkIgnoreGroups...),
		DingTalkIgnoreKeywords: append([]string(nil), cfg.DingTalkIgnoreKeywords...),
		PromptTemplates:        append([]PromptTemplate(nil), cfg.PromptTemplates...),
		ThemeID:                strings.TrimSpace(cfg.ThemeID),
		ColorMode:              strings.TrimSpace(cfg.ColorMode),
	}
	// Only export YunxiaoEndpoint if it is NOT a localhost personal proxy URL
	if ep := strings.TrimSpace(cfg.YunxiaoEndpoint); ep != "" && !isLocalURLHost(ep) {
		p.YunxiaoEndpoint = ep
	}
	if includeSharedKey && strings.TrimSpace(ca.APIKey) != "" {
		p.IncludeSharedAPIKey = true
		p.SharedCloudAIAPIKey = strings.TrimSpace(ca.APIKey)
	}
	return p
}

// ApplyTeamPreset merges a validated TeamPreset into cur without wiping existing personal tokens or repos.
func ApplyTeamPreset(cur *AppSettings, p TeamPreset, roleOverride RoleProfile) {
	if cur == nil {
		return
	}
	role := p.DefaultRole
	if strings.TrimSpace(string(roleOverride)) != "" {
		role = NormalizeRoleProfile(string(roleOverride))
	} else if strings.TrimSpace(string(role)) != "" {
		role = NormalizeRoleProfile(string(role))
	} else {
		role = cur.EffectiveRoleProfile()
	}
	cur.RoleProfile = role
	prevOptIn := cur.EffectiveFeatures()
	if p.Features != nil && strings.TrimSpace(string(roleOverride)) == "" {
		f := *p.Features
		f.CodeReview = f.CodeReview || prevOptIn.CodeReview
		f.Dida365 = f.Dida365 || prevOptIn.Dida365
		f.MatrixView = f.MatrixView || prevOptIn.MatrixView
		f.SwimlaneView = f.SwimlaneView || prevOptIn.SwimlaneView
		cur.Features = &f
	} else {
		f := FeaturesForRole(role)
		f.CodeReview = prevOptIn.CodeReview
		f.Dida365 = prevOptIn.Dida365
		f.MatrixView = prevOptIn.MatrixView
		f.SwimlaneView = prevOptIn.SwimlaneView
		cur.Features = &f
	}
	if !cur.EffectiveFeatures().CodeWorkspace && strings.TrimSpace(cur.DefaultWorkspace) == "" {
		cur.DefaultWorkspace = "__noncode__"
	}
	if strings.TrimSpace(p.DefaultStreamView) != "" {
		cur.DefaultStreamView = NormalizeStreamViewMode(p.DefaultStreamView)
	}
	if proto := strings.ToLower(strings.TrimSpace(p.CloudAIProtocol)); proto == "openai" || proto == "anthropic" {
		cur.CloudAIProtocol = proto
	}
	if u := strings.TrimSpace(p.CloudAIBaseURL); u != "" {
		cur.CloudAIBaseURL = u
	}
	if m := strings.TrimSpace(p.CloudAIModel); m != "" {
		cur.CloudAIModel = m
	}
	if sp := strings.TrimSpace(p.CloudAISystemPrompt); sp != "" {
		cur.CloudAISystemPrompt = sp
	}
	if p.IncludeSharedAPIKey && strings.TrimSpace(p.SharedCloudAIAPIKey) != "" {
		cur.CloudAIAPIKey = strings.TrimSpace(p.SharedCloudAIAPIKey)
		cur.HasCloudAIAPIKey = true
	}
	if ep := strings.TrimSpace(p.YunxiaoEndpoint); ep != "" {
		cur.YunxiaoEndpoint = ep
	}
	if org := strings.TrimSpace(p.YunxiaoOrgID); org != "" {
		cur.YunxiaoOrgID = org
	}
	if len(p.IncludedYXProjects) > 0 && len(cur.IncludedYXProjects) == 0 {
		cur.IncludedYXProjects = append([]string(nil), p.IncludedYXProjects...)
	}
	if dm := strings.TrimSpace(p.DingTalkMode); dm != "" {
		cur.DingTalkMode = dm
	}
	if len(p.DingTalkIgnoreGroups) > 0 && len(cur.DingTalkIgnoreGroups) == 0 {
		cur.DingTalkIgnoreGroups = append([]string(nil), p.DingTalkIgnoreGroups...)
	}
	if len(p.DingTalkIgnoreKeywords) > 0 && len(cur.DingTalkIgnoreKeywords) == 0 {
		cur.DingTalkIgnoreKeywords = append([]string(nil), p.DingTalkIgnoreKeywords...)
	}
	if len(p.PromptTemplates) > 0 {
		cur.PromptTemplates = append([]PromptTemplate(nil), p.PromptTemplates...)
	} else if len(cur.PromptTemplates) == 0 {
		cur.PromptTemplates = DefaultPromptTemplatesForRole(role)
	}
	if th := strings.TrimSpace(p.ThemeID); th != "" {
		cur.ThemeID = th
	}
	if cm := strings.TrimSpace(p.ColorMode); cm == "dark" || cm == "light" || cm == "system" {
		cur.ColorMode = cm
	}
}

// SampleTaskForRole creates a friendly one-click starter task shown once when a brand-new teammate
// finishes onboarding with an empty inbox, letting them experience the full AI workflow in 30 seconds.
func SampleTaskForRole(role RoleProfile) Task {
	now := time.Now().UTC()
	r := NormalizeRoleProfile(string(role))
	title := "试一试：整理一段群聊消息，提炼待办并起草群回复"
	desc := "这是一条体验示例任务（可一键交给 AI 试试效果，看完点右上角「··· → 移除此示例任务」即可清理）：\n\n" +
		"【群聊原话】\n" +
		"“@所有人 周五下午 3 点前要把圣诞季活动专题页的文案和主视觉海报定稿，运营这边今天下班前先汇总 3 版标题候选发群里投票，设计明早 10 点给初稿，测试周四下午走查链接。”\n\n" +
		"【希望 AI 帮我做】\n" +
		"1. 拆解出按时间排序的待办事项与负责人；\n" +
		"2. 起草一段简洁友好的群确认回复。"
	switch r {
	case RolePM:
		title = "试一试：把一句话需求扩展成 PRD 大纲与验收标准"
		desc = "这是一条体验示例任务（可一键交给 AI 试试效果，看完点右上角「··· → 移除此示例任务」即可清理）：\n\n" +
			"【背景想法】\n" +
			"用户反馈在社区发帖选标签时经常找不到对应款式，希望增加「最近常用标签」和「搜索联想」，并在无匹配时允许反馈新标签。\n\n" +
			"【希望 AI 帮我做】\n" +
			"1. 输出简洁的 PRD 结构大纲（目标、交互流程、异常边界）；\n" +
			"2. 列出 4~6 条清晰可测的验收标准。"
	case RoleQA:
		title = "试一试：根据功能说明生成结构化测试用例清单"
		desc = "这是一条体验示例任务（可一键交给 AI 试试效果，看完点右上角「··· → 移除此示例任务」即可清理）：\n\n" +
			"【待测功能】\n" +
			"管理后台支持批量导入素材图片：前端单次选择超过 10 张时自动按每批 10 张分批提交，单张超过 5MB 或非 PNG/JPG 格式需给出明确错误提示且不阻塞其余有效图片。\n\n" +
			"【希望 AI 帮我做】\n" +
			"生成覆盖主流程、边界值（10/11/25 张）、异常格式与弱网重试的测试用例清单。"
	case RoleDev:
		title = "试一试：快速体验星舵待办派发与智能拆解"
		desc = "这是一条体验示例任务（可点底部输入框直接派发，或点右上角「··· → 移除此示例任务」清理）：\n\n" +
			"你可以直接新建本地任务，或按需在设置中接入外部待办来源；在下方输入框敲指令回车即可交给 AI 处理，完成后可一键查看 Diff 与独立复审。"
	}
	return Task{
		ID:          "tsk_sample_" + string(r),
		Source:      SourceLocal,
		ExternalID:  "sample_" + string(r),
		SourceLabel: "新手示例",
		Title:       title,
		Description: desc,
		Status:      StatusInbox,
		Tags:        []string{"示例任务"},
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}
