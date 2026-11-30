package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

var (
	dwsProbeMu     sync.Mutex
	dwsProbeStatus domain.DWSStatus
	dwsProbeAt     time.Time
	dwsProbeTTL    time.Duration
	dwsProbePath   string
)

// DingTalkGroupCandidate represents a group returned by `dws chat +chat-search`.
type DingTalkGroupCandidate struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MemberCount int    `json:"memberCount,omitempty"`
}

// FindDWSBinary locates the DingTalk Workspace CLI (dws.exe) in priority order:
// 1) custom setting, 2) bundled sibling tools/dws.exe or dws.exe, 3) StarHelm managed bin/dws.exe,
// 4) PATH, 5) ~/.local/bin/dws.exe or ~/bin/dws.exe.
func FindDWSBinary(customPath string) string {
	if p := strings.TrimSpace(customPath); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, c := range BundledDWSCandidates() {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	if managed := ManagedDWSPath(""); managed != "" {
		if _, err := os.Stat(managed); err == nil {
			return managed
		}
	}
	if p, err := exec.LookPath("dws"); err == nil && p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates := []string{
			filepath.Join(home, ".local", "bin", "dws.EXE"),
			filepath.Join(home, ".local", "bin", "dws.exe"),
			filepath.Join(home, "bin", "dws.exe"),
			filepath.Join(home, ".local", "bin", "dws"),
			filepath.Join(home, "bin", "dws"),
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
	}
	return ""
}

// GetCachedDWSStatus returns the latest cached DWS status immediately without spawning dws.exe.
// The second return value reports whether the cache is still fresh; stale callers can refresh asynchronously.
func GetCachedDWSStatus(cfg domain.AppSettings) (domain.DWSStatus, bool) {
	wantPath := strings.TrimSpace(cfg.DWSPath)
	dwsProbeMu.Lock()
	ttl := dwsProbeTTL
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	if !dwsProbeAt.IsZero() && dwsProbePath == wantPath {
		st := dwsProbeStatus
		fresh := time.Since(dwsProbeAt) < ttl
		dwsProbeMu.Unlock()
		return st, fresh
	}
	dwsProbeMu.Unlock()

	bin := FindDWSBinary(wantPath)
	if bin == "" {
		return domain.DWSStatus{
			Ready:  false,
			Reason: "未检测到本机 dws CLI（可在「设置 → 钉钉」一键下载安装）",
		}, false
	}
	return domain.DWSStatus{
		Path:   bin,
		Ready:  false,
		Reason: "正在后台检测 dws 登录状态…",
	}, false
}

// ProbeDWSCached returns a cached DWS probe result (60s for normal results, 15s for transient errors) to avoid spawning dws.exe repeatedly.
func ProbeDWSCached(ctx context.Context, cfg domain.AppSettings) domain.DWSStatus {
	dwsProbeMu.Lock()
	ttl := dwsProbeTTL
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	if !dwsProbeAt.IsZero() && time.Since(dwsProbeAt) < ttl && dwsProbePath == strings.TrimSpace(cfg.DWSPath) {
		st := dwsProbeStatus
		dwsProbeMu.Unlock()
		return st
	}
	dwsProbeMu.Unlock()
	return ProbeDWS(ctx, cfg)
}

func storeDWSProbeCache(st domain.DWSStatus, cfgPath string, ttl time.Duration) {
	dwsProbeMu.Lock()
	dwsProbeStatus = st
	dwsProbeAt = time.Now()
	dwsProbeTTL = ttl
	dwsProbePath = strings.TrimSpace(cfgPath)
	dwsProbeMu.Unlock()
}

// ProbeDWS checks whether `dws` is installed and authenticated for direct DingTalk messaging.
func ProbeDWS(ctx context.Context, cfg domain.AppSettings) domain.DWSStatus {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		st := domain.DWSStatus{
			Ready:  false,
			Reason: "未检测到本机 dws CLI（发送时将自动复制回复并打开钉钉）",
		}
		storeDWSProbeCache(st, cfg.DWSPath, 60*time.Second)
		return st
	}
	pCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	cmd := exec.CommandContext(pCtx, bin, "auth", "status", "-f", "json")
	sysutil.ConfigureCmdLifecycle(cmd)
	raw, err := cmd.CombinedOutput()
	st := domain.DWSStatus{Path: bin}
	if err != nil && len(raw) == 0 {
		st.Reason = "dws 状态检查失败：" + err.Error()
		storeDWSProbeCache(st, cfg.DWSPath, 15*time.Second)
		return st
	}
	var obj map[string]any
	if json.Unmarshal(extractJSONBlob(raw), &obj) != nil {
		st.Reason = "dws 返回结果无法解析，将回退为复制并打开钉钉"
		storeDWSProbeCache(st, cfg.DWSPath, 15*time.Second)
		return st
	}
	if vc, ok := obj["version_check"].(map[string]any); ok {
		st.Version = strAny(vc["current"])
	}
	auth, _ := obj["authenticated"].(bool)
	tokValid, _ := obj["token_valid"].(bool)
	st.Authenticated = auth
	st.CorpName = strAny(obj["corp_name"])
	if auth && tokValid {
		st.Ready = true
	} else if auth {
		st.Reason = "dws 登录令牌已过期，请先运行 dws auth login"
	} else {
		st.Reason = "dws 尚未登录钉钉账号（发送时将自动复制回复并打开钉钉）"
	}
	storeDWSProbeCache(st, cfg.DWSPath, 60*time.Second)
	return st
}

// SearchDingTalkGroups queries `dws chat +chat-search` to help users resolve or pick a target group chat.
func SearchDingTalkGroups(ctx context.Context, cfg domain.AppSettings, query string) ([]DingTalkGroupCandidate, error) {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return nil, errors.New("未检测到 dws CLI")
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	sCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(sCtx, bin, "chat", "+chat-search", "--query", q, "--limit", "15", "-f", "json")
	sysutil.ConfigureCmdLifecycle(cmd)
	raw, err := cmd.CombinedOutput()
	if err != nil && len(raw) == 0 {
		return nil, fmt.Errorf("搜索钉钉群聊失败: %w", err)
	}
	objs := decodeJSONObjects(string(extractJSONBlob(raw)), "chats", "items", "conversations", "groups", "data", "result")
	var out []DingTalkGroupCandidate
	seen := map[string]bool{}
	for _, m := range objs {
		id := strAny(m["openConversationId"], m["open_conversation_id"], m["conversationId"], m["id"])
		name := strAny(m["title"], m["name"], m["groupName"])
		if name == "" || seen[id+name] {
			continue
		}
		seen[id+name] = true
		out = append(out, DingTalkGroupCandidate{
			ID:          id,
			Name:        name,
			MemberCount: intAny(m["memberCount"]),
		})
	}
	return out, nil
}

// BuildDWSReplyArgs constructs exact CLI arguments for `dws chat +send-to-group` or `dws chat +dm`.
// Only called after explicit user confirmation in the UI.
func BuildDWSReplyArgs(req domain.DingTalkReplyRequest) ([]string, string, error) {
	target := strings.TrimSpace(req.Target)
	content := strings.TrimSpace(req.Content)
	if content == "" {
		return nil, "", errors.New("回复内容不能为空")
	}
	if target == "" {
		return nil, "", errors.New("请指定回复目标（群名称或联系人姓名）")
	}
	aiTagFlag := "--ai-tag=false"
	if req.AITag {
		aiTagFlag = "--ai-tag=true"
	}
	if strings.EqualFold(req.TargetMode, "dm") {
		return []string{"chat", "+dm", "--to", target, "--content", content, aiTagFlag, "-f", "json", "--yes"}, "dws_dm", nil
	}
	return []string{"chat", "+send-to-group", "--group", target, "--content", content, aiTagFlag, "-f", "json", "--yes"}, "dws_group", nil
}

// SendDingTalkReply delivers a user-confirmed DingTalk reply via `dws`, or falls back to copying text + launching DingTalk.
func SendDingTalkReply(ctx context.Context, cfg domain.AppSettings, req domain.DingTalkReplyRequest, copyAndOpen func(text string) error) (domain.DingTalkReplyResult, error) {
	req.Content = strings.TrimSpace(req.Content)
	req.Target = strings.TrimSpace(req.Target)
	if req.Content == "" {
		return domain.DingTalkReplyResult{}, errors.New("回复内容不能为空")
	}

	fallback := func(reason string) (domain.DingTalkReplyResult, error) {
		if copyAndOpen != nil {
			if err := copyAndOpen(req.Content); err != nil {
				return domain.DingTalkReplyResult{}, fmt.Errorf("dws 不可用（%s），且复制/打开钉钉失败：%w", reason, err)
			}
		}
		targetHint := "目标会话"
		if req.Target != "" {
			targetHint = fmt.Sprintf("「%s」", req.Target)
		}
		return domain.DingTalkReplyResult{
			Sent:    false,
			Method:  "fallback_clipboard",
			Target:  req.Target,
			Message: fmt.Sprintf("已复制回复内容并打开钉钉，请定位 %s 后直接 Ctrl+V 发送（%s）", targetHint, reason),
		}, nil
	}

	st := ProbeDWS(ctx, cfg)
	if !st.Ready {
		return fallback(fallbackStr(st.Reason, "dws 通道未就绪"))
	}
	args, method, err := BuildDWSReplyArgs(req)
	if err != nil {
		return fallback(err.Error())
	}

	sCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(sCtx, st.Path, args...)
	sysutil.ConfigureCmdLifecycle(cmd)
	raw, execErr := cmd.CombinedOutput()
	rawText := strings.TrimSpace(string(raw))

	if execErr != nil {
		errHint := parseDWSErrorHint(rawText, execErr)
		return fallback("dws 直发未完成：" + errHint)
	}
	// Check structured JSON error field even on exit 0
	var obj map[string]any
	if json.Unmarshal(extractJSONBlob(raw), &obj) == nil {
		if errObj, ok := obj["error"].(map[string]any); ok {
			msg := strAny(errObj["message"], errObj["hint"], errObj["reason"])
			if msg != "" {
				return fallback("dws 提示：" + msg)
			}
		}
		if okVal, exists := obj["success"].(bool); exists && !okVal {
			msg := strAny(obj["message"], obj["error"])
			return fallback("dws 返回未成功：" + fallbackStr(msg, "请改用手动粘贴"))
		}
	}

	modeLabel := "群聊"
	if method == "dws_dm" {
		modeLabel = "单聊"
	}
	return domain.DingTalkReplyResult{
		Sent:    true,
		Method:  method,
		Target:  req.Target,
		Message: fmt.Sprintf("已通过 dws 发送到钉钉%s「%s」", modeLabel, req.Target),
		Raw:     truncate(rawText, 600),
	}, nil
}

// StyleLabelFor returns the human-readable Chinese label and prompt guidance for each DingTalk reply style.
func StyleLabelFor(style string) (label string, guide string) {
	switch strings.ToLower(strings.TrimSpace(style)) {
	case "tech_report":
		return "技术排查结论", "写成清晰的技术排查反馈：先给结论，再分点简要写明根因、修复方案/影响范围和验证状态，专业克制，不要使用 Markdown 标题符号 #。"
	case "sync_progress":
		return "温和同步进度", "语气礼貌自然、同事间日常沟通风格：先告知已收到/正在跟进，同步当前进展，并礼貌说明预计时间或下一步。"
	case "schedule":
		return "礼貌排期/澄清", "语气礼貌坦诚：说明当前排期或需要对方补充确认的 1-2 个关键信息，给出明确的预计反馈时间，不生硬。"
	case "one_liner":
		return "一句话速回", "极简回复，控制在 30 字以内，一句直给结果，自然像真人打字。"
	case "custom":
		return "自定义风格", "严格按照用户给出的自定义润色要求改写，自然、可直接发送到钉钉。"
	default:
		return "专业简明", "专业、简明、结论先行，适合钉钉工作群直接发送，避免套话与长篇大论，不超过 120 字。"
	}
}

// PolishDingTalkReply polishes or drafts a DingTalk reply using:
// 1. Custom OpenAI-compatible API if configured in Settings
// 2. Locally ready agent CLI (Claude Code / Antigravity) lightweight single-turn text generation
// 3. Clean deterministic local fallback so the user always gets an editable draft
func PolishDingTalkReply(ctx context.Context, cfg domain.AppSettings, task *domain.Task, req domain.PolishReplyRequest, stations []domain.StationProbe) (domain.PolishReplyResult, error) {
	styleLabel, styleGuide := StyleLabelFor(req.Style)
	prompt := buildPolishPrompt(task, req, styleLabel, styleGuide)

	// 1. Custom OpenAI-compatible model API if user explicitly configured it
	if strings.TrimSpace(cfg.PolishBaseURL) != "" && strings.TrimSpace(cfg.PolishAPIKey) != "" {
		reply, modelName, err := callOpenAICompatPolish(ctx, cfg, prompt)
		if err == nil && strings.TrimSpace(reply) != "" {
			return domain.PolishReplyResult{
				Reply:      cleanPolishedOutput(reply),
				Engine:     "自定义模型 · " + modelName,
				StyleLabel: styleLabel,
			}, nil
		}
	}

	// 2. Reuse locally ready Claude Code or Antigravity CLI for fast lightweight polish
	if reply, engine, err := callLocalAgentPolish(ctx, stations, prompt); err == nil && strings.TrimSpace(reply) != "" {
		return domain.PolishReplyResult{
			Reply:      cleanPolishedOutput(reply),
			Engine:     engine,
			StyleLabel: styleLabel,
		}, nil
	}

	// 3. Offline deterministic fallback
	return domain.PolishReplyResult{
		Reply:      localFallbackPolish(task, req),
		Engine:     "本地规则模板（未连到 AI 引擎）",
		StyleLabel: styleLabel,
	}, nil
}

func buildPolishPrompt(task *domain.Task, req domain.PolishReplyRequest, styleLabel, styleGuide string) string {
	var b strings.Builder
	b.WriteString("你是钉钉工作消息润色助手。请根据以下任务上下文和草稿，直接输出一条可直接发送到钉钉的最终中文回复正文。\n")
	b.WriteString("要求：只输出最终回复正文，不要加引号、不要写“好的/以下是润色结果”等前后缀。\n\n")
	b.WriteString("【润色风格】" + styleLabel + "：" + styleGuide + "\n")
	if strings.TrimSpace(req.CustomPrompt) != "" {
		b.WriteString("【用户补充要求】" + strings.TrimSpace(req.CustomPrompt) + "\n")
	}
	if strings.TrimSpace(req.Target) != "" {
		b.WriteString("【回复目标】" + strings.TrimSpace(req.Target) + "\n")
	}
	if task != nil {
		b.WriteString("\n【任务上下文】\n")
		b.WriteString("- 标题：" + task.Title + "\n")
		if task.SourceChannel != "" {
			b.WriteString("- 来源群聊/项目：" + task.SourceChannel + "\n")
		}
		if task.SourceRequester != "" {
			b.WriteString("- 提出人：" + task.SourceRequester + "\n")
		}
		if task.Description != "" {
			b.WriteString("- 任务内容：" + truncate(task.Description, 420) + "\n")
		}
		if task.Summary != "" {
			b.WriteString("- 执行结果摘要：" + truncate(task.Summary, 420) + "\n")
		}
		if task.VerifyResult != "" {
			b.WriteString("- 验证结果：" + truncate(task.VerifyResult, 220) + "\n")
		}
	}
	if strings.TrimSpace(req.Draft) != "" {
		b.WriteString("\n【用户草稿】\n" + strings.TrimSpace(req.Draft) + "\n")
	} else {
		b.WriteString("\n【用户草稿】未提供草稿，请结合上述任务上下文和当前状态起草一条恰当的钉钉回复。\n")
	}
	return b.String()
}

func callOpenAICompatPolish(ctx context.Context, cfg domain.AppSettings, prompt string) (string, string, error) {
	return callOpenAICompatChat(ctx, cfg, "你是简洁专业的中文职场钉钉回复助手，只输出最终回复正文。", prompt, 0.4)
}

func callOpenAICompatChat(ctx context.Context, cfg domain.AppSettings, systemPrompt, userPrompt string, temperature float64) (string, string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.PolishBaseURL), "/")
	endpoint := base
	if !strings.HasSuffix(strings.ToLower(endpoint), "/chat/completions") {
		endpoint = base + "/chat/completions"
	}
	model := strings.TrimSpace(cfg.PolishModel)
	if model == "" {
		model = "gpt-4o-mini"
	}
	bodyObj := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		},
		"temperature": temperature,
	}
	payload, _ := json.Marshal(bodyObj)
	hCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(hCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", model, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.PolishAPIKey))

	cli := &http.Client{Timeout: 30 * time.Second}
	resp, err := cli.Do(httpReq)
	if err != nil {
		return "", model, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode >= 300 {
		return "", model, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", model, errors.New("响应解析失败")
	}
	return parsed.Choices[0].Message.Content, model, nil
}

func callLocalAgentPolish(ctx context.Context, stations []domain.StationProbe, prompt string) (string, string, error) {
	// Prefer Claude Code (fast `-p --output-format text --tools ""`), then Antigravity CLI, then Codex CLI if on PATH
	var claudePath, agyPath string
	for _, st := range stations {
		if !st.Ready || strings.TrimSpace(st.EffectivePath) == "" {
			continue
		}
		if st.ID == domain.StationClaude {
			claudePath = st.EffectivePath
		} else if st.ID == domain.StationAgy {
			agyPath = st.EffectivePath
		}
	}
	if claudePath != "" {
		cCtx, cancel := context.WithTimeout(ctx, 28*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cCtx, claudePath, "-p", "--output-format", "text", "--tools", "")
		cmd.Stdin = strings.NewReader(prompt)
		sysutil.ConfigureCmdLifecycle(cmd)
		out, err := cmd.Output()
		if err == nil && strings.TrimSpace(string(out)) != "" {
			return string(out), "本机 Claude Code", nil
		}
	}
	if codexPath, err := exec.LookPath("codex"); err == nil && codexPath != "" {
		cCtx, cancel := context.WithTimeout(ctx, 28*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cCtx, codexPath, "exec", "--skip-git-repo-check", "-")
		cmd.Stdin = strings.NewReader(prompt)
		sysutil.ConfigureCmdLifecycle(cmd)
		out, err := cmd.Output()
		if err == nil && strings.TrimSpace(string(out)) != "" {
			return string(out), "本机 Codex CLI", nil
		}
	}
	if agyPath != "" {
		cCtx, cancel := context.WithTimeout(ctx, 28*time.Second)
		defer cancel()
		if out, err := runOfficialAgyPrompt(cCtx, agyPath, prompt); err == nil && strings.TrimSpace(out) != "" {
			return out, "本机 Antigravity", nil
		}
	}
	return "", "", errors.New("未找到可用的本机 AI 润色引擎")
}

func localFallbackPolish(task *domain.Task, req domain.PolishReplyRequest) string {
	draft := strings.TrimSpace(req.Draft)
	title := ""
	summary := ""
	requester := ""
	if task != nil {
		title = task.Title
		summary = strings.TrimSpace(task.Summary)
		requester = strings.TrimSpace(task.SourceRequester)
	}
	salutation := ""
	if requester != "" {
		salutation = requester + "你好，"
	}
	core := draft
	if core == "" {
		if summary != "" {
			core = summary
		} else if title != "" {
			core = fmt.Sprintf("「%s」已收到，正在处理中", title)
		} else {
			core = "收到，正在处理中"
		}
	}
	switch req.Style {
	case "one_liner":
		return truncate(core, 40)
	case "tech_report":
		return fmt.Sprintf("关于「%s」的排查结论：\n1. 当前进展：%s\n2. 后续安排：已同步记录，如有异常随时反馈。", fallbackStr(title, "该问题"), core)
	case "sync_progress":
		return fmt.Sprintf("%s关于「%s」同步下进度：%s。有新进展我第一时间在群里更新。", salutation, fallbackStr(title, "这个事项"), core)
	case "schedule":
		return fmt.Sprintf("%s「%s」已收到并纳入排期：%s。稍后确认具体时间点后同步给你。", salutation, fallbackStr(title, "这个事项"), core)
	default:
		if salutation != "" && !strings.HasPrefix(core, requester) {
			return fmt.Sprintf("%s%s。", salutation, strings.TrimRight(core, "。！!"))
		}
		return core
	}
}

func cleanPolishedOutput(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```markdown")
	s = strings.TrimPrefix(s, "```text")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}

func extractJSONBlob(raw []byte) []byte {
	s := bytes.TrimSpace(raw)
	objIdx := bytes.IndexByte(s, '{')
	arrIdx := bytes.IndexByte(s, '[')
	switch {
	case objIdx >= 0 && arrIdx >= 0:
		if arrIdx < objIdx {
			return s[arrIdx:]
		}
		return s[objIdx:]
	case objIdx >= 0:
		return s[objIdx:]
	case arrIdx >= 0:
		return s[arrIdx:]
	default:
		return s
	}
}

func parseDWSErrorHint(raw string, err error) string {
	var obj map[string]any
	if json.Unmarshal(extractJSONBlob([]byte(raw)), &obj) == nil {
		if errObj, ok := obj["error"].(map[string]any); ok {
			if msg := strAny(errObj["message"], errObj["hint"]); msg != "" {
				return msg
			}
		}
	}
	if err != nil {
		return err.Error()
	}
	return "未知错误"
}
