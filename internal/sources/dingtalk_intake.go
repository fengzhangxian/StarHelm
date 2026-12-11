package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

// bgCLIRateMu enforces a conservative anti-abuse rate limit (<= 6 automated background CLI calls/minute)
// so noisy DingTalk groups can never spam personal Claude/Antigravity/Codex CLI accounts.
var (
	bgCLIRateMu    sync.Mutex
	bgCLICallTimes []time.Time
)

func allowBackgroundCLICall() bool {
	bgCLIRateMu.Lock()
	defer bgCLIRateMu.Unlock()
	now := time.Now()
	cutoff := now.Add(-1 * time.Minute)
	kept := bgCLICallTimes[:0]
	for _, ts := range bgCLICallTimes {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= 12 {
		bgCLICallTimes = kept
		return false
	}
	bgCLICallTimes = append(kept, now)
	return true
}

// runOfficialAgyPrompt invokes Google Antigravity CLI via its official documented headless stream-json protocol
// (`agy --input-format stream-json --output-format stream-json --mode plan --disable-slash-commands`) and extracts result.response.
// agyModelHasExplicitEffort reports whether an Antigravity model ID already encodes an effort tier
// (e.g. "gemini-4-neon-high", "claude-opus-5-5-xhigh"); passing --effort alongside such models causes agy to exit 1.
func agyModelHasExplicitEffort(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	for _, suf := range []string{"-none", "-minimal", "-low", "-medium", "-high", "-xhigh", "-max"} {
		if strings.HasSuffix(m, suf) {
			return true
		}
	}
	return false
}

func buildOfficialAgyArgs(opts HelperAIOptions) ([]string, string) {
	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--disable-slash-commands",
		"--settings", `{"allowNonWorkspaceAccess":true,"permissions":{"deny":["write_file(*)","edit_file(*)","command(*)","mcp(*)"]}}`,
	}
	model := strings.TrimSpace(opts.Model)
	if model != "" {
		args = append(args, "--model", model)
	}
	effort := strings.ToLower(strings.TrimSpace(opts.Effort))
	if !agyModelHasExplicitEffort(model) {
		if effort == "low" || effort == "medium" || effort == "high" || effort == "xhigh" || effort == "max" {
			args = append(args, "--effort", effort)
		} else if model == "" && !opts.AllowReadOnlyTools {
			args = append(args, "--effort", "low")
		}
	}
	wd := strings.TrimSpace(opts.WorkDir)
	if wd == "" && opts.AllowReadOnlyTools && len(opts.AddDirs) > 0 {
		wd = strings.TrimSpace(opts.AddDirs[0])
	}
	validWorkDir := ""
	if wd != "" {
		if fi, stErr := os.Stat(wd); stErr == nil && fi.IsDir() {
			validWorkDir = wd
		}
	}
	if opts.AllowReadOnlyTools && len(opts.AddDirs) > 0 {
		seenDir := map[string]bool{}
		if validWorkDir != "" {
			seenDir[strings.ToLower(validWorkDir)] = true
		}
		for _, d := range opts.AddDirs {
			d = strings.TrimSpace(d)
			if d == "" || seenDir[strings.ToLower(d)] {
				continue
			}
			if fi, stErr := os.Stat(d); stErr == nil && fi.IsDir() {
				seenDir[strings.ToLower(d)] = true
				args = append(args, "--add-dir", d)
			}
		}
	}
	return args, validWorkDir
}

func runOfficialAgyPrompt(ctx context.Context, agyPath, prompt string) (string, error) {
	return runOfficialAgyPromptWithOptions(ctx, agyPath, prompt, HelperAIOptions{})
}

// agyIsolatedMCPEnv returns a child environment with USERPROFILE/HOME pointed to a temporary directory
// so headless `agy` helper calls authenticate via the OS keyring without loading slow/hanging user MCP
// servers (e.g. dbx/obsidian taking 60s+) or polluting the user's Antigravity conversation history.
func agyIsolatedMCPEnv() ([]string, func()) {
	tmpHome, err := os.MkdirTemp("", "starhelm-agy-iso-*")
	if err != nil {
		return nil, func() {}
	}
	env := os.Environ()
	out := make([]string, 0, len(env)+2)
	hasUserProfile := false
	hasHome := false
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			out = append(out, kv)
			continue
		}
		k := kv[:eq]
		if strings.EqualFold(k, "USERPROFILE") {
			out = append(out, k+"="+tmpHome)
			hasUserProfile = true
		} else if strings.EqualFold(k, "HOME") {
			out = append(out, k+"="+tmpHome)
			hasHome = true
		} else {
			out = append(out, kv)
		}
	}
	if !hasUserProfile {
		out = append(out, "USERPROFILE="+tmpHome)
	}
	if !hasHome {
		out = append(out, "HOME="+tmpHome)
	}
	return out, func() { _ = os.RemoveAll(tmpHome) }
}

func runOfficialAgyPromptWithOptions(ctx context.Context, agyPath, prompt string, opts HelperAIOptions) (string, error) {
	payload, err := json.Marshal(map[string]any{
		"event":   "user",
		"message": map[string]any{"content": prompt},
	})
	if err != nil {
		return "", err
	}
	args, validWorkDir := buildOfficialAgyArgs(opts)
	cmd := exec.CommandContext(ctx, agyPath, args...)
	if validWorkDir != "" {
		cmd.Dir = validWorkDir
	}
	if isoEnv, cleanup := agyIsolatedMCPEnv(); len(isoEnv) > 0 {
		cmd.Env = isoEnv
		defer cleanup()
	}
	cmd.Stdin = bytes.NewReader(append(payload, '\n'))
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.Output()
	var finalResp strings.Builder
	var streamErr string
	for _, rawLine := range bytes.Split(out, []byte{'\n'}) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		var env map[string]any
		if json.Unmarshal(line, &env) != nil {
			continue
		}
		switch env["event"] {
		case "result":
			if resObj, ok := env["result"].(map[string]any); ok {
				if st, _ := resObj["status"].(string); st != "" && !strings.EqualFold(st, "SUCCESS") {
					if em, _ := resObj["error"].(string); strings.TrimSpace(em) != "" {
						streamErr = strings.TrimSpace(em)
					} else {
						streamErr = fmt.Sprintf("Antigravity status=%s", st)
					}
					continue
				}
				if resp, _ := resObj["response"].(string); strings.TrimSpace(resp) != "" {
					return strings.TrimSpace(resp), nil
				}
			}
		case "step_update":
			if su, ok := env["step_update"].(map[string]any); ok {
				if su["step_type"] == "agent_response" {
					if delta, _ := su["text_delta"].(string); delta != "" {
						finalResp.WriteString(delta)
					}
				}
			}
		}
	}
	if streamErr != "" {
		return "", errors.New(streamErr)
	}
	if err != nil {
		if msg := strings.TrimSpace(stderrBuf.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	if s := strings.TrimSpace(finalResp.String()); s != "" {
		return s, nil
	}
	return "", errors.New("Antigravity 未返回有效响应")
}

// DingTalkEventMeta holds normalized fields extracted from any dws event / chat message JSON object.
type DingTalkEventMeta struct {
	MsgID         string
	CID           string
	ConvName      string
	Sender        string
	SenderID      string
	Text          string
	QuotedText    string
	CreatedAt     string
	IsBot         bool
	IsSelf        bool
	IsReply       bool
	IsAtAll       bool
	IsFileOrMedia bool
	MediaOwners   map[string]string // resourceId -> true owning messageId (from resourceRefs.download.arguments.message-id or burst source msg)
	MergedMsgIDs  []string          // earlier message IDs already coalesced into Text so context burst never repeats them
}

// DingTalkTriageInput is passed to a StarHelm local AI agent to decide whether a DingTalk event
// should create a new todo, update progress, mark complete, or be skipped.
type DingTalkTriageInput struct {
	EventKind         string
	Meta              DingTalkEventMeta
	ContextMsgs       []DingTalkEventMeta
	ExistingTasks     []domain.Task
	RecentClosedTasks []domain.Task
	SelfAliases       []string
	CurrentTimeStr    string
}

// DingTalkTriageDecision is the structured JSON verdict produced by the StarHelm AI agent.
type DingTalkTriageDecision struct {
	Action              string   `json:"action"` // create | progress | complete | skip
	Reason              string   `json:"reason"`
	TargetTaskID        string   `json:"targetTaskId,omitempty"`
	Title               string   `json:"title,omitempty"`
	Category            string   `json:"category,omitempty"`
	Priority            int      `json:"priority,omitempty"`
	Due                 string   `json:"due,omitempty"`
	TodoSummary         string   `json:"todoSummary,omitempty"`
	Acceptance          string   `json:"acceptance,omitempty"`
	ProgressNote        string   `json:"progressNote,omitempty"`
	ContextIndices      []string `json:"contextIndices,omitempty"` // e.g. ["C3"] or [] — only messages belonging to THIS same task
	HasContextSelection bool     `json:"-"`                        // true when AI explicitly provided "contextIndices" in JSON
}

var (
	dtTrivialMsgs = map[string]bool{
		"嗯": true, "嗯嗯": true, "哦": true, "哦哦": true, "哈哈": true, "哈哈哈": true,
		"1": true, "+1": true, "?": true, "？": true, "谢谢": true, "感谢": true, "辛苦": true,
	}
	dtSelfTrivialMsgs = map[string]bool{
		"嗯": true, "嗯嗯": true, "哦": true, "哦哦": true, "哈哈": true, "哈哈哈": true,
		"1": true, "+1": true, "?": true, "？": true, "谢谢": true, "感谢": true, "辛苦": true,
		"好": true, "好的": true, "收到": true, "ok": true, "OK": true, "我看下": true,
		"我看看": true, "我确认下": true, "稍等": true, "先看下": true,
	}
	dtDMOpeners = map[string]bool{
		"在吗": true, "在不": true, "在吗？": true, "在不？": true, "方便吗": true,
		"有空吗": true, "打扰一下": true, "你好": true, "您好": true, "hi": true, "hello": true,
	}
	dtDMAckMsgs = map[string]bool{
		"ok": true, "okay": true, "好": true, "好的": true, "好哒": true, "好滴": true, "好嘞": true,
		"收到": true, "嗯": true, "嗯嗯": true, "哦": true, "哦哦": true, "哈哈": true, "哈哈哈": true,
		"谢谢": true, "感谢": true, "辛苦": true, "辛苦了": true, "没事": true, "没关系": true, "不客气": true,
		"知道": true, "知道了": true, "我知道": true, "我知道了": true, "了解": true, "明白": true, "明白了": true,
		"行": true, "行吧": true, "可以": true, "没问题": true, "不用了": true, "算了": true,
		"我先看看": true, "我看看": true, "我看下": true, "先看看": true, "我再看看": true, "稍等": true, "等下": true,
		"对": true, "对呀": true, "对的": true, "是的": true, "确实": true, "赞": true, "666": true, "+1": true, "1": true,
	}
	dtSelfReplyKeywords = []string{
		"好了", "搞定", "处理", "改好", "加好", "替换", "提测", "上线", "发了", "已发",
		"是的", "可以", "需要", "不需要", "不用", "确认", "收到", "结论", "方案", "分支",
		"域名", "原因", "排查", "修复", "完成", "配置", "部署", "验证", "没问题", "已解决",
		"发你", "给你", "转给", "找运维", "不改", "先不", "取消", "不是我", "跟进", "同步",
		"文档", "链接", "地址", "已看", "看过了", "不用了", "问下", "对接", "ok", "done", "fixed",
	}
	dtAtMentionStripRe = regexp.MustCompile(`(?m)(^|[\s，。！？,;:；：(\[【])@[^\s()\]】]+`)
	dtAtAllRe          = regexp.MustCompile(`(?i)(?:^|[\s，。！？,;:；：(\[【])@(?:所有人|all)(?:$|[\s，。！？,;:；：)\]】])`)
	dtHTTPURLRe          = regexp.MustCompile(`https?://[^\s\)\]>\"']+`)
	dtLinkWrapRe         = regexp.MustCompile(`dingtalk://[^\s\)\]>\"']+`)
	dtAlidocsIconRe      = regexp.MustCompile(`!\[[^\]]*\]\(https?://img\.alicdn\.com/imgextra/[^)\s]*-(?:96-96|64-64|48-48)\.[^)\s]+\)`)
	dtEmptyMdLinkRe      = regexp.MustCompile(`\[[^\]]*\]\(\s*\)`)
	dtSelfMdLinkRe       = regexp.MustCompile(`\[(https?://[^\]\s]+)\]\((https?://[^)\s]+)\)`)
	dtAlidocsNodeRe      = regexp.MustCompile(`(?i)alidocs\.dingtalk\.com/i/nodes/([A-Za-z0-9_-]+)`)
	dtAlidocsApplyPermRe = regexp.MustCompile(`(?i)alidocs\.dingtalk\.com/i/u/apply-permission/dentry/([A-Za-z0-9_-]+)`)
	dtTruncMediaTokRe    = regexp.MustCompile(`\[[^\]]{1,40}\]\((mediaId|fileId)=([A-Za-z0-9@$_=+/\-.]{12,})(?:\.\.\.|…)[ \t]*`)
)

// IsTrivialDMMessage reports whether a DM message is purely a casual acknowledgement, greeting, or short filler
// (e.g. "ok", "好的哈", "我先看看", "收到~") that should never trigger creating a standalone todo.
func IsTrivialDMMessage(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(stripMediaTokensForTitle(raw)))
	if s == "" {
		return true
	}
	if dtDMOpeners[s] || dtDMAckMsgs[s] || dtTrivialMsgs[s] {
		return true
	}
	trimmed := strings.TrimRight(s, " ~～!！?？.。,，、哈呀啊哦吧啦嘛咯呢了")
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" {
		return true
	}
	return dtDMOpeners[trimmed] || dtDMAckMsgs[trimmed] || dtTrivialMsgs[trimmed]
}

// isActionableDMFallback checks whether a DM message clearly expresses a concrete request, question, or issue
// worth creating a task for when the AI triage engine is offline or rate-limited.
func isActionableDMFallback(clean string, isFileOrMedia bool) bool {
	if isFileOrMedia {
		return true
	}
	s := strings.TrimSpace(clean)
	if s == "" || IsTrivialDMMessage(s) {
		return false
	}
	low := strings.ToLower(s)
	// Peer explicitly saying they will handle/check it themselves or making casual remarks without asking us
	if !strings.ContainsAny(s, "?？") && !strings.Contains(s, "麻烦") && !strings.Contains(s, "帮我") && !strings.Contains(s, "请你") {
		for _, selfPhrase := range []string{"我知道", "没事", "我先看", "我再看", "我看看", "我自己看", "对呀", "确实", "不用了", "算了"} {
			if strings.HasPrefix(s, selfPhrase) {
				return false
			}
		}
	}
	if strings.ContainsAny(s, "?？") || dtHTTPURLRe.MatchString(s) {
		return true
	}
	for _, kw := range []string{
		"麻烦", "帮我", "帮看", "帮忙", "请看", "看下", "看一下", "查下", "查一下", "核实", "核对", "确认",
		"排查", "修复", "改下", "改一下", "更新", "升级", "部署", "发布", "提测", "发包", "上线",
		"报错", "异常", "故障", "失败", "超时", "不生效", "加载不出", "无法", "没有返回", "bug", "500", "504", "422",
		"什么时候", "啥时候", "多久", "怎么", "咋", "哪个", "哪里", "能否", "能不能", "需要你", "给我", "发我", "提供",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// stripAtMentionsSafe removes @mentions without ever corrupting DingTalk `(mediaId=@lQLP...)` tokens.
func stripAtMentionsSafe(s string) string {
	return strings.TrimSpace(dtAtMentionStripRe.ReplaceAllString(s, "$1"))
}

// ExtractDingTalkAtMentions extracts human @mentions from a DingTalk message text after stripping
// media/file tokens (so `(mediaId=@lQDP...)` is never misread as a mention, while `@李立龙(李立龙)`
// immediately following `)` IS cleanly detected). Email addresses like `user@example.com` are ignored.
func ExtractDingTalkAtMentions(raw string) []string {
	clean := dtMediaRefRe.ReplaceAllString(raw, " ")
	clean = dtPlainFileRefRe.ReplaceAllString(clean, " ")
	clean = dtPlainMediaRefRe.ReplaceAllString(clean, " ")
	runes := []rune(clean)
	var out []string
	seen := map[string]bool{}
	isEmailPrev := func(r rune) bool {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
	}
	isMentionStop := func(r rune) bool {
		switch r {
		case ' ', '\t', '\r', '\n', '，', '。', '！', '？', ',', ';', ':', '；', '：', '[', ']', '【', '】', '"', '\'':
			return true
		}
		return false
	}
	for i := 0; i < len(runes); i++ {
		if runes[i] != '@' {
			continue
		}
		if i > 0 && isEmailPrev(runes[i-1]) {
			continue
		}
		j := i + 1
		parenDepth := 0
		for j < len(runes) {
			r := runes[j]
			if r == '(' || r == '（' {
				parenDepth++
				j++
				continue
			}
			if (r == ')' || r == '）') && parenDepth > 0 {
				parenDepth--
				j++
				continue
			}
			if parenDepth == 0 && (isMentionStop(r) || r == ')' || r == '）' || r == '@') {
				break
			}
			j++
		}
		tok := strings.TrimSpace(string(runes[i+1 : j]))
		if tok != "" && !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
		i = j - 1
	}
	return out
}

// GroupMentionsOnlyOthers reports whether a group message explicitly @mentions other colleague(s)
// without mentioning the current user (any of selfAliases) or @所有人/@all.
func GroupMentionsOnlyOthers(meta DingTalkEventMeta, selfAliases []string) (bool, []string) {
	if meta.IsSelf || meta.IsAtAll {
		return false, nil
	}
	mentions := ExtractDingTalkAtMentions(meta.Text)
	if len(mentions) == 0 {
		return false, nil
	}
	for _, m := range mentions {
		low := strings.ToLower(strings.TrimSpace(m))
		if low == "所有人" || low == "all" || strings.HasPrefix(low, "所有人(") || strings.HasPrefix(low, "all(") {
			return false, nil
		}
		for _, alias := range selfAliases {
			a := strings.ToLower(strings.TrimSpace(alias))
			if a != "" && strings.Contains(low, a) {
				return false, nil
			}
		}
	}
	return true, mentions
}

// EnforceDingTalkTriageGuard applies deterministic safety rules on top of AI/fallback triage decisions
// so non-@me group messages that explicitly @other colleagues (or unaddressed normal group chatter)
// can NEVER falsely create a new todo for the user.
func EnforceDingTalkTriageGuard(in DingTalkTriageInput, dec DingTalkTriageDecision, cfg domain.AppSettings) DingTalkTriageDecision {
	if dec.Action != "create" || in.EventKind != "group" || in.Meta.IsAtAll || in.Meta.IsSelf {
		return dec
	}
	aliases := in.SelfAliases
	if len(aliases) == 0 {
		aliases = cfg.DingTalkSelfAliases
	}
	if onlyOthers, targets := GroupMentionsOnlyOthers(in.Meta, aliases); onlyOthers {
		dec.Action = "skip"
		dec.Title = ""
		dec.TodoSummary = ""
		dec.Acceptance = ""
		dec.Reason = fmt.Sprintf("群消息仅 @%s 处理且未 @本人，已拦截自动建单", strings.Join(targets, "/"))
		return dec
	}
	// For ordinary groups (not explicitly configured in DingTalkWatchGroups) that only entered triage
	// because another active todo exists in the group, require explicit self-alias mention to create a brand-new todo.
	inWatchGroup := false
	convName := strings.TrimSpace(in.Meta.ConvName)
	for _, g := range cfg.DingTalkWatchGroups {
		if strings.TrimSpace(g) != "" && strings.EqualFold(strings.TrimSpace(g), convName) {
			inWatchGroup = true
			break
		}
	}
	if !inWatchGroup {
		lowText := strings.ToLower(stripMediaTokensForTitle(in.Meta.Text))
		mentionsSelf := false
		for _, alias := range aliases {
			a := strings.ToLower(strings.TrimSpace(alias))
			if a != "" && strings.Contains(lowText, a) {
				mentionsSelf = true
				break
			}
		}
		if !mentionsSelf {
			dec.Action = "skip"
			dec.Title = ""
			dec.TodoSummary = ""
			dec.Acceptance = ""
			dec.Reason = "普通群聊未 @本人且未点名本人，仅用于已有待办进展跟踪，不新建待办"
			return dec
		}
	}
	return dec
}

// stripMediaTokensForTitle removes `[label](mediaId=...)` / `[文件] name fileId: ...` tokens when building human-readable titles.
func stripMediaTokensForTitle(s string) string {
	out := dtMediaRefRe.ReplaceAllString(s, " ")
	out = dtPlainFileRefRe.ReplaceAllString(out, " $1 ")
	out = dtPlainMediaRefRe.ReplaceAllString(out, " ")
	out = stripAtMentionsSafe(out)
	return strings.TrimSpace(strings.Join(strings.Fields(out), " "))
}

// DefaultDingTalkIgnoreKeywords returns sensible defaults that suppress noisy bot/alert feeds.
func DefaultDingTalkIgnoreKeywords() []string {
	return []string{"告警", "监控", "通知", "机器人", "助手", "审批", "应用中心", "播报", "推送"}
}

func parseHHMMMinutes(s string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || m < 0 || m > 59 {
		return 0, false
	}
	if h == 24 && m == 0 {
		return 24 * 60, true
	}
	if h < 0 || h > 23 {
		return 0, false
	}
	return h*60 + m, true
}

// IsDingTalkAllDayWindow reports whether the configured start/end time represents a full 24-hour window.
// Supports default ("00:00"-"24:00"), empty values, equal start/end ("00:00"-"00:00"), and legacy "00:00"-"23:59".
func IsDingTalkAllDayWindow(start, end string) bool {
	st := strings.TrimSpace(start)
	et := strings.TrimSpace(end)
	if st == "" && et == "" {
		return true
	}
	startMin, ok1 := parseHHMMMinutes(fallbackStr(st, "00:00"))
	endMin, ok2 := parseHHMMMinutes(fallbackStr(et, "24:00"))
	if !ok1 || !ok2 {
		return true
	}
	if startMin == endMin {
		return true
	}
	if startMin == 0 && (endMin == 24*60 || endMin == 23*60+59) {
		return true
	}
	return false
}

// IsDingTalkActiveTime evaluates whether `now` falls inside the user-configured DingTalk active weekdays and hours.
func IsDingTalkActiveTime(cfg domain.AppSettings, now time.Time) bool {
	local := now.Local()
	days := cfg.DingTalkActiveDays
	if len(days) == 0 {
		days = []int{1, 2, 3, 4, 5}
	}
	// Go Weekday: Sunday=0, Monday=1..Saturday=6 -> map to 1..7 (Mon..Sun)
	wd := int(local.Weekday())
	if wd == 0 {
		wd = 7
	}
	dayMatch := false
	for _, d := range days {
		if d == wd {
			dayMatch = true
			break
		}
	}
	if !dayMatch {
		return false
	}
	if IsDingTalkAllDayWindow(cfg.DingTalkStartTime, cfg.DingTalkEndTime) {
		return true
	}
	startMin, ok1 := parseHHMMMinutes(fallbackStr(cfg.DingTalkStartTime, "00:00"))
	endMin, ok2 := parseHHMMMinutes(fallbackStr(cfg.DingTalkEndTime, "24:00"))
	if !ok1 || !ok2 {
		return true
	}
	cur := local.Hour()*60 + local.Minute()
	if startMin < endMin {
		return cur >= startMin && cur < endMin
	}
	// Overnight window (e.g. 20:00-08:00)
	return cur >= startMin || cur < endMin
}

// FormatDingTalkScheduleSummary renders a short human-readable Chinese description of the configured schedule.
func FormatDingTalkScheduleSummary(cfg domain.AppSettings) string {
	days := cfg.DingTalkActiveDays
	if len(days) == 0 {
		days = []int{1, 2, 3, 4, 5}
	}
	daySet := map[int]bool{}
	for _, d := range days {
		daySet[d] = true
	}
	var dayLabel string
	if len(daySet) == 7 {
		dayLabel = "每天"
	} else if len(daySet) == 5 && daySet[1] && daySet[2] && daySet[3] && daySet[4] && daySet[5] {
		dayLabel = "周一至周五"
	} else {
		names := []string{"", "周一", "周二", "周三", "周四", "周五", "周六", "周日"}
		var parts []string
		for d := 1; d <= 7; d++ {
			if daySet[d] {
				parts = append(parts, names[d])
			}
		}
		dayLabel = strings.Join(parts, "、")
	}
	suffix := ""
	if cfg.DingTalkAtMeAlways {
		suffix = "（@我全天候）"
	}
	if IsDingTalkAllDayWindow(cfg.DingTalkStartTime, cfg.DingTalkEndTime) {
		if len(daySet) == 7 {
			return "每天 全天"
		}
		return fmt.Sprintf("%s 全天%s", dayLabel, suffix)
	}
	st := fallbackStr(cfg.DingTalkStartTime, "00:00")
	et := fallbackStr(cfg.DingTalkEndTime, "24:00")
	return fmt.Sprintf("%s %s–%s%s", dayLabel, st, et, suffix)
}

func asMap(v any) map[string]any {
	if v == nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			var m map[string]any
			if json.Unmarshal([]byte(s), &m) == nil {
				return m
			}
		}
	}
	return nil
}

func anyToTrimmedString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return strings.TrimSpace(x.String())
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		return strings.TrimSpace(strAny(v))
	}
}

func pickFirstFromScopes(scopes []map[string]any, keys ...string) string {
	for _, d := range scopes {
		if d == nil {
			continue
		}
		for _, k := range keys {
			if s := anyToTrimmedString(d[k]); s != "" {
				return s
			}
		}
	}
	return ""
}

// ExtractDingTalkEventMeta normalizes a dws event or chat message object into DingTalkEventMeta.
func ExtractDingTalkEventMeta(ev map[string]any, selfAliases []string, selfOpenID string) DingTalkEventMeta {
	payload := asMap(ev["payload"])
	data := asMap(ev["data"])
	payloadData := asMap(nil)
	if payload != nil {
		payloadData = asMap(payload["data"])
	}
	var body map[string]any
	if payload != nil {
		body = asMap(payload["body"])
	}
	if body == nil && data != nil {
		body = asMap(data["body"])
	}
	conv := asMap(ev["conversation"])
	if conv == nil && payload != nil {
		conv = asMap(payload["conversation"])
	}
	if conv == nil && data != nil {
		conv = asMap(data["conversation"])
	}
	scopes := []map[string]any{ev, payload, payloadData, data, body, conv}

	msgID := pickFirstFromScopes(scopes, "messageId", "openMessageId", "msgId", "message_id", "open_message_id", "msg_id", "id")
	cid := pickFirstFromScopes(scopes, "openConversationId", "conversationId", "open_conversation_id", "conversation_id", "chatId", "chat_id")
	convName := pickFirstFromScopes([]map[string]any{conv, ev, payload, data, body}, "name", "conversationTitle", "conversation_title", "conversationName", "conversation_name", "groupName", "group_name", "chatName", "chat_name", "title")
	sender := pickFirstFromScopes(scopes, "senderNick", "sender_nick", "senderName", "sender_name", "sender")
	senderID := pickFirstFromScopes(scopes, "senderOpenDingTalkId", "sender_open_dingtalk_id", "openDingTalkId", "open_dingtalk_id", "senderId", "sender_id", "senderStaffId")
	created := pickFirstFromScopes(scopes, "createTime", "create_time", "createdAt", "created_at", "sendTime", "send_time", "time", "timestamp")

	isBot := strings.HasPrefix(cid, "cidDIkIon")
	for _, d := range scopes {
		if d == nil {
			continue
		}
		for _, k := range []string{"isBot", "is_bot", "aiTag", "ai_tag"} {
			if b, ok := d[k].(bool); ok && b {
				isBot = true
			}
		}
		if strings.EqualFold(strAny(d["senderType"], d["sender_type"]), "bot") {
			isBot = true
		}
	}

	text := ""
	var synthTokens []string
	seenSynth := map[string]bool{}
	addSynthToken := func(lbl, idType, resID string) {
		resID = strings.TrimSpace(resID)
		if resID == "" || seenSynth[resID] {
			return
		}
		seenSynth[resID] = true
		lbl = strings.TrimSpace(lbl)
		if lbl == "" {
			if idType == "fileId" {
				lbl = "文件消息"
			} else {
				lbl = "图片消息"
			}
		}
		synthTokens = append(synthTokens, fmt.Sprintf("[%s](%s=%s)", lbl, idType, resID))
	}

	for _, d := range scopes {
		if d == nil {
			continue
		}
		for _, k := range []string{"text", "content", "msgContent"} {
			raw := d[k]
			if raw == nil {
				continue
			}
			if sub := asMap(raw); sub != nil {
				if t := pickFirstFromScopes([]map[string]any{sub}, "content", "text"); t != "" && text == "" {
					text = t
				}
				// Extract structured richText / file / image / video / audio / link card fields
				if rt, ok := sub["richText"].([]any); ok && len(rt) > 0 {
					var parts []string
					for _, item := range rt {
						im := asMap(item)
						if im == nil {
							continue
						}
						if t := strings.TrimSpace(strAny(im["text"], im["content"])); t != "" {
							parts = append(parts, t)
						}
						if mid := strings.TrimSpace(strAny(im["mediaId"], im["downloadCode"], im["pictureDownloadCode"])); mid != "" {
							addSynthToken("图片消息", "mediaId", mid)
						}
						if fid := strings.TrimSpace(strAny(im["fileId"])); fid != "" {
							addSynthToken(fallbackStr(strAny(im["fileName"], im["name"]), "文件消息"), "fileId", fid)
						}
					}
					if text == "" && len(parts) > 0 {
						text = strings.Join(parts, "")
					}
				}
				if fid := strings.TrimSpace(strAny(sub["fileId"])); fid != "" {
					addSynthToken(fallbackStr(strAny(sub["fileName"], sub["name"], sub["title"]), "文件消息"), "fileId", fid)
				}
				if vid := strings.TrimSpace(strAny(sub["videoMediaId"])); vid != "" {
					addSynthToken(fallbackStr(strAny(sub["fileName"], sub["name"]), "视频消息"), "mediaId", vid)
				}
				if mid := strings.TrimSpace(strAny(sub["mediaId"], sub["audioMediaId"])); mid != "" {
					lbl := "图片消息"
					if strAny(sub["audioMediaId"]) != "" {
						lbl = "语音消息"
					}
					addSynthToken(fallbackStr(strAny(sub["fileName"], sub["name"]), lbl), "mediaId", mid)
				}
				if linkURL := strings.TrimSpace(strAny(sub["messageUrl"], sub["url"])); linkURL != "" {
					title := strings.TrimSpace(strAny(sub["title"]))
					if text == "" {
						if title != "" {
							text = fmt.Sprintf("[%s](%s)", title, linkURL)
						} else {
							text = linkURL
						}
					} else if !strings.Contains(text, linkURL) {
						text += "\n" + linkURL
					}
				}
			} else if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" && text == "" {
				text = strings.TrimSpace(s)
			}
		}
	}

	// Extract structured resourceRefs and bare top-level fileId/mediaId so media tokens are NEVER missing from meta.Text,
	// and preserve each resource's true owning messageId from resourceRefs[].download.arguments["message-id"].
	hasResourceRefs := false
	mediaOwners := map[string]string{}
	recordOwner := func(rid, ownerMID string) {
		rid = strings.TrimSpace(rid)
		ownerMID = strings.TrimSpace(ownerMID)
		if rid == "" || ownerMID == "" {
			return
		}
		if _, exists := mediaOwners[rid]; !exists {
			mediaOwners[rid] = ownerMID
		}
	}
	for _, d := range scopes {
		if d == nil {
			continue
		}
		if arr, ok := d["resourceRefs"].([]any); ok && len(arr) > 0 {
			hasResourceRefs = true
			for _, item := range arr {
				rm := asMap(item)
				if rm == nil {
					continue
				}
				rid := strings.TrimSpace(strAny(rm["resourceId"], rm["id"], rm["mediaId"], rm["fileId"]))
				rType := strings.TrimSpace(strAny(rm["resourceIdType"], rm["type"]))
				if rType != "fileId" && rType != "mediaId" {
					if strAny(rm["fileId"]) != "" || strings.EqualFold(rType, "file") {
						rType = "fileId"
					} else {
						rType = "mediaId"
					}
				}
				ownerMID := msgID
				if dl := asMap(rm["download"]); dl != nil {
					if argsMap := asMap(dl["arguments"]); argsMap != nil {
						if m := strings.TrimSpace(strAny(argsMap["message-id"], argsMap["messageId"])); m != "" {
							ownerMID = m
						}
					}
				}
				recordOwner(rid, ownerMID)
				lbl := strings.TrimSpace(strAny(rm["fileName"], rm["name"], rm["title"]))
				if lbl == "" {
					kindHint := strings.ToLower(strAny(rm["kind"], rm["mediaType"], rm["type"]))
					switch {
					case strings.Contains(kindHint, "video"):
						lbl = "视频消息"
					case strings.Contains(kindHint, "audio") || strings.Contains(kindHint, "voice"):
						lbl = "语音消息"
					case rType == "fileId" || strings.Contains(kindHint, "file"):
						lbl = "文件消息"
					default:
						lbl = "图片消息"
					}
				}
				addSynthToken(lbl, rType, rid)
			}
		}
		if fid := strings.TrimSpace(strAny(d["fileId"])); fid != "" {
			hasResourceRefs = true
			recordOwner(fid, msgID)
			addSynthToken(fallbackStr(strAny(d["fileName"], d["name"]), "文件消息"), "fileId", fid)
		}
		if mid := strings.TrimSpace(strAny(d["mediaId"], d["videoMediaId"])); mid != "" {
			hasResourceRefs = true
			recordOwner(mid, msgID)
			lbl := "图片消息"
			if strAny(d["videoMediaId"]) != "" {
				lbl = "视频消息"
			}
			addSynthToken(fallbackStr(strAny(d["fileName"], d["name"]), lbl), "mediaId", mid)
		}
	}
	for _, tok := range synthTokens {
		// Append synthesized token only if its resourceId isn't already embedded in text
		refs := ExtractDingTalkMediaRefs(tok)
		if len(refs) > 0 && strings.Contains(text, refs[0].ResourceID) {
			continue
		}
		if text == "" {
			text = tok
		} else {
			text += "\n" + tok
		}
	}

	isReply := strings.Contains(text, "@")
	quotedText := ""
	for _, d := range scopes {
		if d == nil {
			continue
		}
		if qm := asMap(d["quotedMessage"]); qm != nil {
			isReply = true
			if quotedText == "" {
				qSender := strings.TrimSpace(strAny(qm["senderName"], qm["senderNick"], qm["sender"]))
				qBody := strings.TrimSpace(strAny(qm["text"], qm["content"]))
				if qBody != "" {
					if qSender != "" {
						quotedText = qSender + "：" + qBody
					} else {
						quotedText = qBody
					}
				}
			}
		} else if d["quotedMessage"] != nil || strAny(d["replyMessageId"], d["repliedMessageId"]) != "" {
			isReply = true
		}
	}

	isSelf := false
	if selfOpenID != "" && senderID != "" && senderID == selfOpenID {
		isSelf = true
	}
	if !isSelf && sender != "" {
		for _, alias := range selfAliases {
			a := strings.TrimSpace(alias)
			if a != "" && strings.Contains(sender, a) {
				isSelf = true
				break
			}
		}
	}

	msgType := strings.ToLower(pickFirstFromScopes(scopes, "msgType", "msg_type", "messageType", "type"))
	isFileOrMedia := hasResourceRefs || len(ExtractDingTalkMediaRefs(text)) > 0
	switch msgType {
	case "file", "image", "picture", "video", "shortvideo", "short_video", "audio", "voice", "link", "rich_text", "richtext", "markdown", "card", "interactive_card":
		isFileOrMedia = true
	}
	for _, tag := range []string{"[文件", "[图片", "[视频", "[语音", "[附件", "[链接", "fileId:", "fileId=", "mediaId="} {
		if strings.Contains(text, tag) {
			isFileOrMedia = true
			break
		}
	}

	isAtAll := dtAtAllRe.MatchString(text)
	if !isAtAll {
		for _, d := range scopes {
			if d == nil {
				continue
			}
			for _, k := range []string{"isAtAll", "is_at_all", "atAll", "at_all", "isMentionAll", "mentionAll"} {
				if b, ok := d[k].(bool); ok && b {
					isAtAll = true
					break
				}
			}
			if !isAtAll && strings.EqualFold(strAny(d["atType"], d["at_type"]), "all") {
				isAtAll = true
			}
			if isAtAll {
				break
			}
		}
	}

	if len(mediaOwners) == 0 {
		mediaOwners = nil
	}
	return DingTalkEventMeta{
		MsgID:         msgID,
		CID:           cid,
		ConvName:      convName,
		Sender:        sender,
		SenderID:      senderID,
		Text:          text,
		QuotedText:    quotedText,
		CreatedAt:     created,
		IsBot:         isBot,
		IsSelf:        isSelf,
		IsReply:       isReply,
		IsAtAll:       isAtAll,
		IsFileOrMedia: isFileOrMedia,
		MediaOwners:   mediaOwners,
	}
}

func isDingTalkIgnored(meta DingTalkEventMeta, cfg domain.AppSettings, exemptWatchGroup bool) bool {
	for _, g := range cfg.DingTalkIgnoreGroups {
		if strings.TrimSpace(g) != "" && meta.ConvName == strings.TrimSpace(g) {
			return true
		}
	}
	for _, u := range cfg.DingTalkIgnoreUsers {
		if strings.TrimSpace(u) != "" && meta.Sender == strings.TrimSpace(u) {
			return true
		}
	}
	kws := cfg.DingTalkIgnoreKeywords
	if len(kws) == 0 {
		kws = DefaultDingTalkIgnoreKeywords()
	}
	for _, kw := range kws {
		k := strings.TrimSpace(kw)
		if k == "" {
			continue
		}
		if meta.Sender != "" && strings.Contains(meta.Sender, k) {
			return true
		}
		if !exemptWatchGroup && meta.ConvName != "" && strings.Contains(meta.ConvName, k) {
			return true
		}
	}
	return false
}

func shouldKeepSelfReply(meta DingTalkEventMeta, inActiveTodo bool) bool {
	if meta.IsFileOrMedia {
		return true
	}
	clean := stripAtMentionsSafe(meta.Text)
	if clean == "" {
		return false
	}
	if dtSelfTrivialMsgs[clean] && !meta.IsReply {
		return false
	}
	if inActiveTodo {
		return true
	}
	low := strings.ToLower(clean)
	for _, kw := range dtSelfReplyKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return meta.IsReply || len([]rune(clean)) >= 2
}

// ShouldAcceptDingTalkEvent applies fast pre-filtering and user-configured active schedule rules
// before handing an event to the StarHelm AI agent for semantic judgment.
func ShouldAcceptDingTalkEvent(kind string, meta DingTalkEventMeta, cfg domain.AppSettings, activeCIDs map[string]bool, recentInbound bool, now time.Time) (string, bool) {
	return ShouldAcceptDingTalkEventWithOptions(kind, meta, cfg, activeCIDs, recentInbound, now, false)
}

// ShouldAcceptDingTalkEventWithOptions extends ShouldAcceptDingTalkEvent with bypassSchedule (for manual catch-up sync).
func ShouldAcceptDingTalkEventWithOptions(kind string, meta DingTalkEventMeta, cfg domain.AppSettings, activeCIDs map[string]bool, recentInbound bool, now time.Time, bypassSchedule bool) (string, bool) {
	if meta.IsBot {
		return "", false
	}
	watchGroupSet := map[string]bool{}
	for _, g := range cfg.DingTalkWatchGroups {
		if s := strings.TrimSpace(g); s != "" {
			watchGroupSet[s] = true
		}
	}
	inActiveTodo := activeCIDs[meta.CID] || (strings.TrimSpace(meta.ConvName) != "" && activeCIDs["name:"+strings.TrimSpace(meta.ConvName)]) || watchGroupSet[meta.ConvName]
	// Explicitly watched groups or groups with active todos are exempt from ConvName keyword blacklisting
	// (e.g. a group named "推送服务开发群" or "监控平台联调群" explicitly added by the user).
	ignored := isDingTalkIgnored(meta, cfg, watchGroupSet[meta.ConvName] || activeCIDs[meta.CID])
	inActive := bypassSchedule || IsDingTalkActiveTime(cfg, now)

	if kind == "at-me" {
		if ignored && cfg.DingTalkBlockAtMeIgnored {
			return "", false
		}
		if !cfg.DingTalkAtMeAlways && !inActive {
			return "", false
		}
		return "at-me", true
	}

	// Self-replies in active todos are allowed 24/7 when enabled so user's late/weekend replies still log progress/closure.
	if kind == "self-reply" || ((kind == "direct" || kind == "group") && meta.IsSelf) {
		if !cfg.DingTalkWatchSelfReply || ignored {
			return "", false
		}
		if meta.CID != "" && !inActiveTodo && !recentInbound {
			return "", false
		}
		if !shouldKeepSelfReply(meta, inActiveTodo) {
			return "", false
		}
		return "self-reply", true
	}

	// Non-self direct & group messages obey configured active weekdays & hours (unless manual sync requested).
	if !inActive {
		return "", false
	}

	if kind == "direct" {
		if !cfg.DingTalkWatchDirect || ignored {
			return "", false
		}
		clean := strings.ToLower(strings.TrimSpace(meta.Text))
		if !meta.IsFileOrMedia && (clean == "" || dtDMOpeners[clean] || (!inActiveTodo && IsTrivialDMMessage(meta.Text))) {
			return "", false
		}
		return "direct", true
	}

	if kind == "group" {
		if !cfg.DingTalkWatchGroup || ignored {
			return "", false
		}
		if !inActiveTodo && !meta.IsAtAll {
			return "", false
		}
		clean := stripAtMentionsSafe(meta.Text)
		if !meta.IsFileOrMedia && (clean == "" || (dtTrivialMsgs[clean] && !meta.IsReply)) {
			return "", false
		}
		if meta.IsAtAll {
			return "at-all", true
		}
		return "group", true
	}

	return "", false
}

// decodeDingTalkObjects parses dws JSON output, checking `ok: false` errors and unwrapping 2-level data/result envelopes.
func decodeDingTalkObjects(raw []byte, cmdErr error, keys ...string) ([]map[string]any, error) {
	blob := extractJSONBlob(raw)
	if len(blob) == 0 {
		if cmdErr != nil {
			detail := truncate(strings.TrimSpace(string(raw)), 180)
			if detail != "" {
				return nil, fmt.Errorf("%w (%s)", cmdErr, detail)
			}
			return nil, cmdErr
		}
		return nil, nil
	}
	var rootAny any
	if err := json.Unmarshal(blob, &rootAny); err != nil {
		if cmdErr != nil {
			return nil, cmdErr
		}
		return nil, err
	}
	if arr, ok := rootAny.([]any); ok {
		var out []map[string]any
		for _, it := range arr {
			if m := asMap(it); m != nil {
				out = append(out, m)
			}
		}
		return out, nil
	}
	root := asMap(rootAny)
	if root == nil {
		return nil, cmdErr
	}
	if okVal, hasOK := root["ok"].(bool); hasOK && !okVal {
		errMsg := ""
		if em := asMap(root["error"]); em != nil {
			errMsg = strAny(em["message"], em["msg"], em["detail"])
		}
		if errMsg == "" {
			errMsg = strAny(root["message"], root["msg"], root["error"])
		}
		if errMsg == "" {
			errMsg = "dws 返回 ok=false"
		}
		return nil, errors.New(errMsg)
	}
	if cmdErr != nil {
		// If command exited non-zero and root has an explicit error object, treat as error
		if root["error"] != nil {
			errMsg := ""
			if em := asMap(root["error"]); em != nil {
				errMsg = strAny(em["message"], em["msg"])
			}
			if errMsg == "" {
				errMsg = truncate(strings.TrimSpace(string(raw)), 180)
			}
			return nil, fmt.Errorf("%w (%s)", cmdErr, errMsg)
		}
	}
	// Check 2-level envelopes (root[k] and root["data"][k] / root["result"][k])
	containers := []map[string]any{root}
	for _, wrapKey := range []string{"data", "result"} {
		if sub := asMap(root[wrapKey]); sub != nil {
			containers = append(containers, sub)
		}
	}
	for _, c := range containers {
		for _, k := range keys {
			if arr, ok := c[k].([]any); ok {
				out := make([]map[string]any, 0, len(arr))
				for _, it := range arr {
					if m := asMap(it); m != nil {
						out = append(out, m)
					}
				}
				return out, nil
			}
		}
	}
	if cmdErr != nil {
		return nil, fmt.Errorf("%w (%s)", cmdErr, truncate(strings.TrimSpace(string(raw)), 160))
	}
	return nil, nil
}

func isTransientDWSCmdErr(cCtx context.Context, out []byte, err error) bool {
	if err == nil {
		return false
	}
	if cCtx != nil && cCtx.Err() == context.DeadlineExceeded {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(string(out)) + " " + err.Error())
	// Never treat explicit auth/login/permission errors as transient!
	for _, authTok := range []string{"unauthorized", "401", "forbidden", "403", "token", "login", "not logged", "未登录", "登录失效", "无权限", "invalid_grant"} {
		if strings.Contains(low, authTok) {
			return false
		}
	}
	for _, tok := range []string{"timeout", "timed out", "deadline exceeded", "exit status 1", "connection reset", "eof", "temporarily unavailable", "broken pipe", "i/o timeout"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func formatDWSCmdErr(cmdLabel string, cCtx context.Context, decErr error) error {
	if cCtx != nil && cCtx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("%s 超时（本机高负载或网络波动，稍后将自动重试）", cmdLabel)
	}
	return fmt.Errorf("%s 失败: %w", cmdLabel, decErr)
}

// FetchDingTalkAtMeRecent fetches recent @me messages from the last N days via `dws chat +at-me`.
func FetchDingTalkAtMeRecent(ctx context.Context, cfg domain.AppSettings, days int) ([]DingTalkEventMeta, error) {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return nil, errors.New("未检测到本机 dws CLI")
	}
	if days < 1 {
		days = 1
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, lastErr
			case <-time.After(2 * time.Second):
			}
		}
		cCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		cmd := exec.CommandContext(cCtx, bin, "chat", "+at-me", "--days", strconv.Itoa(days), "-f", "json")
		sysutil.ConfigureCmdLifecycle(cmd)
		out, err := cmd.CombinedOutput()
		objs, decErr := decodeDingTalkObjects(out, err, "messages", "items", "list", "result", "data")
		if decErr == nil {
			cancel()
			res := make([]DingTalkEventMeta, 0, len(objs))
			for _, o := range objs {
				m := ExtractDingTalkEventMeta(o, cfg.DingTalkSelfAliases, cfg.DingTalkSelfOpenID)
				if m.MsgID != "" || m.Text != "" || m.IsFileOrMedia {
					res = append(res, m)
				}
			}
			return res, nil
		}
		lastErr = formatDWSCmdErr("dws chat +at-me", cCtx, decErr)
		retryable := attempt == 0 && ctx.Err() == nil && isTransientDWSCmdErr(cCtx, out, decErr)
		cancel()
		if !retryable {
			break
		}
	}
	return nil, lastErr
}

// DingTalkConversationSummary represents a conversation returned by `dws chat +recent-conversations`.
type DingTalkConversationSummary struct {
	CID               string
	Name              string
	Type              string // "direct" | "group"
	LatestMessageTime string
}

// ParseDingTalkTime parses common DingTalk CLI timestamps (local YYYY-MM-DD HH:mm:ss, RFC3339, Unix ms/s).
func ParseDingTalkTime(ts string) (time.Time, bool) {
	ts = strings.TrimSpace(ts)
	if ts == "" {
		return time.Time{}, false
	}
	if n, err := strconv.ParseInt(ts, 10, 64); err == nil && n > 0 {
		if n > 1e12 {
			return time.UnixMilli(n).Local(), true
		}
		if n > 1e9 {
			return time.Unix(n, 0).Local(), true
		}
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05+08:00",
		"2006-01-02 15:04",
	} {
		if strings.Contains(layout, "Z07") || strings.Contains(layout, "+08") {
			if parsed, err := time.Parse(layout, ts); err == nil {
				return parsed.Local(), true
			}
		} else {
			if parsed, err := time.ParseInLocation(layout, ts, time.Local); err == nil {
				return parsed, true
			}
		}
	}
	return time.Time{}, false
}

// ParseDingTalkRecentConversations decodes the JSON output of `dws chat +recent-conversations -f json`.
func ParseDingTalkRecentConversations(raw []byte) []DingTalkConversationSummary {
	blob := extractJSONBlob(raw)
	if len(blob) == 0 {
		return nil
	}
	var objs []map[string]any
	var root map[string]any
	if json.Unmarshal(blob, &root) == nil && root != nil {
		// Check nested envelopes first (real `dws chat +recent-conversations` returns `{"ok":true,"data":{"conversations":[...]}}`)
		containers := []map[string]any{root}
		if d := asMap(root["data"]); d != nil {
			containers = append([]map[string]any{d}, containers...)
		}
		if r := asMap(root["result"]); r != nil {
			containers = append([]map[string]any{r}, containers...)
		}
		for _, c := range containers {
			for _, k := range []string{"conversations", "items", "list"} {
				if arr, ok := c[k].([]any); ok {
					for _, e := range arr {
						if m, ok := e.(map[string]any); ok {
							objs = append(objs, m)
						}
					}
					break
				}
			}
			if len(objs) > 0 {
				break
			}
		}
	}
	if len(objs) == 0 {
		objs = decodeJSONObjects(string(blob), "conversations", "items", "result", "data")
	}
	res := make([]DingTalkConversationSummary, 0, len(objs))
	seen := map[string]bool{}
	for _, o := range objs {
		cid := strings.TrimSpace(strAny(o["conversationId"], o["openConversationId"], o["conversation_id"], o["id"]))
		if cid == "" || seen[cid] {
			continue
		}
		seen[cid] = true
		convType := strings.ToLower(strings.TrimSpace(strAny(o["type"], o["conversationType"], o["chatType"])))
		if convType == "single" || convType == "private" || convType == "dm" || convType == "1on1" {
			convType = "direct"
		}
		res = append(res, DingTalkConversationSummary{
			CID:               cid,
			Name:              strings.TrimSpace(strAny(o["name"], o["title"], o["conversationTitle"])),
			Type:              convType,
			LatestMessageTime: strings.TrimSpace(strAny(o["latestMessageTime"], o["latest_message_time"], o["lastMessageTime"])),
		})
	}
	return res
}

// FetchDingTalkRecentConversations lists direct & group conversations that received messages since `since`
// via `dws chat +recent-conversations --start ... -f json`.
func FetchDingTalkRecentConversations(ctx context.Context, cfg domain.AppSettings, since time.Time) ([]DingTalkConversationSummary, error) {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return nil, errors.New("未检测到本机 dws CLI")
	}
	if since.IsZero() {
		since = time.Now().Add(-4 * time.Hour)
	}
	startStr := since.Local().Truncate(time.Second).Format("2006-01-02 15:04:05")
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, lastErr
			case <-time.After(2 * time.Second):
			}
		}
		cCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		cmd := exec.CommandContext(cCtx, bin, "chat", "+recent-conversations",
			"--start", startStr,
			"--limit", "100",
			"--page-limit", "3",
			"--total-timeout", "30",
			"-f", "json",
		)
		sysutil.ConfigureCmdLifecycle(cmd)
		out, err := cmd.CombinedOutput()
		if _, decErr := decodeDingTalkObjects(out, err, "conversations", "items", "list", "result", "data"); decErr == nil {
			cancel()
			return ParseDingTalkRecentConversations(out), nil
		} else {
			lastErr = formatDWSCmdErr("dws chat +recent-conversations", cCtx, decErr)
			retryable := attempt == 0 && ctx.Err() == nil && isTransientDWSCmdErr(cCtx, out, decErr)
			cancel()
			if !retryable {
				break
			}
		}
	}
	return nil, lastErr
}

// FetchDingTalkContextMessages fetches the latest messages in a conversation via `dws chat +chat-messages`
// so the StarHelm AI agent can judge intent with real surrounding context (works for both group & direct CIDs).
func FetchDingTalkContextMessages(ctx context.Context, cfg domain.AppSettings, cid, convName string, limit int) []DingTalkEventMeta {
	msgs, _ := FetchDingTalkContextMessagesErr(ctx, cfg, cid, convName, limit, time.Time{})
	return msgs
}

// FetchDingTalkContextMessagesErr fetches messages in a conversation (optionally starting from `since`) and propagates dws errors.
func FetchDingTalkContextMessagesErr(ctx context.Context, cfg domain.AppSettings, cid, convName string, limit int, since time.Time) ([]DingTalkEventMeta, error) {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" || (strings.TrimSpace(cid) == "" && strings.TrimSpace(convName) == "") {
		return nil, errors.New("未检测到本机 dws CLI 或缺少会话标识")
	}
	if limit <= 0 || limit > 30 {
		limit = 12
	}
	args := []string{"chat", "+chat-messages", "--limit", strconv.Itoa(limit), "-f", "json"}
	if strings.TrimSpace(cid) != "" {
		args = append(args, "--open-conversation-id", strings.TrimSpace(cid))
	} else {
		args = append(args, "--group", strings.TrimSpace(convName))
	}
	if !since.IsZero() {
		args = append(args, "--start", since.Local().Format("2006-01-02 15:04:05"))
	}
	cCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cCtx, bin, args...)
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.CombinedOutput()
	objs, decErr := decodeDingTalkObjects(out, err, "messages", "items", "list", "result", "data")
	if decErr != nil {
		return nil, fmt.Errorf("dws chat +chat-messages 失败: %w", decErr)
	}
	res := make([]DingTalkEventMeta, 0, len(objs))
	for _, o := range objs {
		m := ExtractDingTalkEventMeta(o, cfg.DingTalkSelfAliases, cfg.DingTalkSelfOpenID)
		if m.Text != "" || m.IsFileOrMedia {
			res = append(res, m)
		}
	}
	return res, nil
}

// sortDingTalkMsgsAsc returns a copy of msgs sorted chronologically (oldest -> newest).
func sortDingTalkMsgsAsc(msgs []DingTalkEventMeta) []DingTalkEventMeta {
	if len(msgs) <= 1 {
		return append([]DingTalkEventMeta(nil), msgs...)
	}
	type item struct {
		m   DingTalkEventMeta
		ts  int64
		idx int
	}
	arr := make([]item, len(msgs))
	for i, m := range msgs {
		var ts int64
		if t, ok := ParseDingTalkTime(m.CreatedAt); ok {
			ts = t.UnixMilli()
		}
		arr[i] = item{m: m, ts: ts, idx: i}
	}
	sort.SliceStable(arr, func(i, j int) bool {
		if arr[i].ts > 0 && arr[j].ts > 0 && arr[i].ts != arr[j].ts {
			return arr[i].ts < arr[j].ts
		}
		// dws typically returns newest-first when timestamps tie or are missing; reverse original order
		return arr[i].idx > arr[j].idx
	})
	out := make([]DingTalkEventMeta, len(arr))
	for i, it := range arr {
		out[i] = it.m
	}
	return out
}

// BuildDingTalkTriagePrompt constructs the structured Chinese judgment prompt for StarHelm's AI agent.
func BuildDingTalkTriagePrompt(in DingTalkTriageInput) string {
	var b strings.Builder
	b.WriteString("你是星舵（StarHelm）的钉钉待办智能判定与闭环引擎。请根据触发消息、会话上下文和已有未完成待办，严格输出单个 JSON 对象（不要输出任何额外解释或代码块以外的文字）。\n\n")
	b.WriteString("【当前时间】" + fallbackStr(in.CurrentTimeStr, time.Now().Local().Format("2006-01-02 15:04 (Mon)")) + "\n")
	if len(in.SelfAliases) > 0 {
		b.WriteString("【本人称呼】" + strings.Join(in.SelfAliases, " / ") + "\n")
	}
	b.WriteString("【触发类型】" + in.EventKind + "\n")
	b.WriteString(fmt.Sprintf("【触发消息】会话=%s (cid=%s) | 发送人=%s (isSelf=%v, isAtAll=%v) | 时间=%s | msgId=%s\n内容：%s\n",
		fallbackStr(in.Meta.ConvName, "单聊"), in.Meta.CID, fallbackStr(in.Meta.Sender, "未知"), in.Meta.IsSelf, in.Meta.IsAtAll, in.Meta.CreatedAt, in.Meta.MsgID, truncate(in.Meta.Text, 800)))
	if strings.TrimSpace(in.Meta.QuotedText) != "" {
		b.WriteString("【引用原消息】" + truncate(in.Meta.QuotedText, 300) + "\n")
	}

	if len(in.ContextMsgs) > 0 {
		asc := preparePromptContextWindow(in.ContextMsgs)
		b.WriteString("\n【最近会话上下文（按时间旧到新，C1..Cn 为编号）】\n")
		for idx, cm := range asc {
			selfTag := ""
			if cm.IsSelf {
				selfTag = "（本人）"
			}
			trigTag := ""
			if (in.Meta.MsgID != "" && cm.MsgID == in.Meta.MsgID) || sliceContainsStr(in.Meta.MergedMsgIDs, cm.MsgID) {
				trigTag = " [触发消息]"
			}
			b.WriteString(fmt.Sprintf("- [C%d | %s] %s%s%s: %s\n", idx+1, cm.CreatedAt, fallbackStr(cm.Sender, "?"), selfTag, trigTag, truncate(CleanDingTalkTextLinks(cm.Text), 360)))
		}
	}

	if len(in.ExistingTasks) > 0 {
		b.WriteString("\n【该会话当前未完成待办】\n")
		for i, t := range in.ExistingTasks {
			if i >= 10 {
				break
			}
			todoHint := ""
			for _, f := range t.Fields {
				if f.Key == "要做" && strings.TrimSpace(f.Value) != "" {
					todoHint = " | 要做=" + truncate(f.Value, 60)
					break
				}
			}
			progHint := ""
			if strings.TrimSpace(t.LatestProgress) != "" {
				progHint = " | 最新进展=" + truncate(t.LatestProgress, 60)
			}
			b.WriteString(fmt.Sprintf("- taskId=%s | 标题=%s | 状态=%s | 提出人=%s%s%s\n", t.ID, t.Title, t.Status, t.SourceRequester, todoHint, progHint))
		}
	}

	if len(in.RecentClosedTasks) > 0 {
		b.WriteString("\n【该会话近期已完结待办（仅供防重复参考，不可作为 targetTaskId）】\n")
		for i, t := range in.RecentClosedTasks {
			if i >= 5 {
				break
			}
			b.WriteString(fmt.Sprintf("- [已完结] 标题=%s | 提出人=%s\n", t.Title, t.SourceRequester))
		}
	}

	b.WriteString(`
【判定规则】
1. 建新待办（action="create"）须同时满足：① 明确要求本人做具体动作（排查/修复/确认/评估/部署/提供/跟进等）或发来需要本人处理的异常/报错/文件/截图；② 目前没人接手且需要本人处理；③ 上下文中尚未做完/未给最终答复。
2. 私聊（触发类型为 direct）从严防噪与防重复规则：
   - 私聊里大量消息是日常附和、感叹、背景铺垫或对方自己要做的事（例如“对呀，很慢，也更消耗 token”“我知道哈，没事，先看看接口咋用的，我再看看怎么处理哈”“我先看看”“因为之前在测试环境嘛”“ok/好的/收到/谢谢”）。只要没有明确要求**本人**执行具体动作或回答具体问题，一律 action="skip"，绝不建单！
   - **禁止由纯确认语反推建单**：像“ok / 好的 / 收到 / 嗯 / 我先看看 / 没事”这类纯回应，绝不可拿上文反推出一条新待办（仅当它明确表示某条已有未完成待办已完结时选 complete，否则一律 skip）。
   - **同主题强合并**：私聊中对方常把同一件事拆成多句连发，或围绕已有待办继续补充背景/追问细节。只要与【该会话当前未完成待办】属于同一主题或同一业务模块排查，优先选 action="progress" 并入对应待办，严禁拆成多条重复待办！只有明确开启了完全不同的新需求/新故障，才允许 create。
   - 若话题与【近期已完结待办】一致且仅是收尾致谢/随口讨论，选 skip；只有对方明确提出新的后续动作或重新报障时才建新单。
3. 本人发言（触发类型为 self-reply）：主要用于给已有未完成待办记录 progress 或 complete。本人顺口解释“我没时间/我要处理某某事/先忙别的”等推脱或闲聊，一律 skip，绝不给自己建新待办；仅当对方刚刚明确提了需求、且本人在回复中明确承诺“我来处理/今天给/我改下”且尚无对应待办时，才可 create。
4. 群内 @所有人（触发类型为 at-all 或 isAtAll=true）：仅当消息明确要求全员或研发/本人执行具体行动（如填写表格、确认排期、提交周报、自查/修复问题、配合发版/升级、按截止时间反馈等）且尚未完成时建单（action="create"）；纯行政公告、放假/活动通知、纯进度播报、表扬祝贺等不需要本人动手的 @所有人 一律 skip。
5. 群内普通消息（触发类型为 group，既非 at-me 也非 at-all）：主要用于跟进【该会话当前未完成待办】的 progress/complete。**若消息明确 @了其他人（例如 @李立龙）且没有 @本人或 @所有人，即使涉及本人熟悉的模块，也绝对禁止 action="create"**；普通群里未 @本人且未点名本人的新话题一律 skip，不要越权给本人建新待办！
6. 跳过不建（action="skip"）：纯通报进度/知会/闲聊/情绪附和/表扬、主要 @别人处理且不需要本人动、或上下文中本人已实质答复/做完/转交他人。（注意：本人只回复“我看下/好的/收到/稍等”不算完成，仍需建单）
7. 更新进展（action="progress"）：当与已有未完成待办属于同一具体事项或同一主题跟进时，选 progress 并填入对应 targetTaskId 和 progressNote（以“【进展】”开头）；严禁把无关的新事项塞进旧待办。
8. 标记完成（action="complete"）：当与已有未完成待办属于同一具体事项且本人/对方已明确答复结论、发完文件、修复上线或取消 → 填入 targetTaskId 和 progressNote（以“【完成】”开头）。
9. 分类 category 仅选：问题排查 | 需求分析 | 服务 | 任务 | 后续跟踪 | 收集箱。
10. 紧急度 priority 仅选：5（今明到期/线上故障/对方在催/卡住别人）、3（常规明确要做）、1（低优先级/备查）。
11. 关联上下文 contextIndices（仅 action="create" 时填写，数组，如 ["C3"] 或 []）：只填写**与本条新待办属于同一具体事项**且为理解或执行本待办所必需的上文编号（如紧邻配图、文件、报错日志或前置铺垫）。**严禁**把同一人前面聊的另一件无关事项、已归属【该会话当前未完成待办】的消息、@其他人 处理的消息、或“好的/都没有/收到”等无关短句选入！若触发消息本身已说清楚，直接返回 []。

请严格返回如下 JSON 格式：
{"action":"create|progress|complete|skip","reason":"一句话说明判定理由","targetTaskId":"","title":"≤30字动词开头标题","category":"问题排查","priority":3,"due":"YYYY-MM-DD HH:MM 或留空","todoSummary":"一句话写清要做和期望结果（≤60字）","acceptance":"怎么算做完（≤40字，可留空）","progressNote":"【进展】或【完成】说明","contextIndices":[]}
`)
	return b.String()
}

// TriageDingTalkWithAgent invokes the user's configured StarHelm station (Claude Code / Codex / Antigravity / API)
// to judge a DingTalk message, with a safe deterministic fallback when no local AI engine is reachable.
func TriageDingTalkWithAgent(ctx context.Context, cfg domain.AppSettings, stations []domain.StationProbe, in DingTalkTriageInput) (DingTalkTriageDecision, string, error) {
	prompt := BuildDingTalkTriagePrompt(in)
	pref := strings.ToLower(strings.TrimSpace(cfg.DingTalkAgentStation))

	raw, engine, err := runDingTalkTriageEngine(ctx, cfg, stations, pref, prompt)
	if err == nil && strings.TrimSpace(raw) != "" {
		dec, parseErr := parseDingTalkTriageJSON(raw)
		if parseErr == nil {
			return EnforceDingTalkTriageGuard(in, dec, cfg), engine, nil
		}
		err = parseErr
	}

	// Deterministic safe fallback so explicit @me / direct messages aren't silently lost if LLM CLI times out.
	return EnforceDingTalkTriageGuard(in, fallbackDingTalkTriage(in), cfg), "内置规则兜底", err
}

func runDingTalkTriageEngine(ctx context.Context, cfg domain.AppSettings, stations []domain.StationProbe, pref, prompt string) (string, string, error) {
	return RunUnifiedHelperAI(ctx, cfg, stations, HelperAIOptions{
		PreferredEngine:  pref,
		SystemPrompt:     "你是星舵任务研判引擎，只输出单个合法 JSON 对象，不要输出 Markdown 代码块或任何解释文字。",
		UserPrompt:       prompt,
		Temperature:      0.1,
		Timeout:          40 * time.Second,
		BackgroundBudget: true,
	})
}

// runClaudeHeadlessPrompt executes a single-turn headless `claude -p` call with all user hooks and MCP servers
// disabled and low reasoning effort so background DingTalk triage / reply polish responds fast (~4-8s)
// without booting bash/PowerShell/MCP subprocess trees or flashing windows.
func runClaudeHeadlessPrompt(ctx context.Context, claudePath, prompt string) (string, error) {
	return runClaudeHeadlessPromptWithOptions(ctx, claudePath, prompt, HelperAIOptions{})
}

func runClaudeHeadlessPromptWithOptions(ctx context.Context, claudePath, prompt string, opts HelperAIOptions) (string, error) {
	effort := strings.ToLower(strings.TrimSpace(opts.Effort))
	if effort != "low" && effort != "medium" && effort != "high" {
		if opts.AllowReadOnlyTools {
			effort = "medium"
		} else {
			effort = "low"
		}
	}
	args := []string{
		"-p",
		"--output-format", "text",
		"--effort", effort,
		"--strict-mcp-config",
		"--mcp-config", `{"mcpServers":{}}`,
		"--settings", `{"disableAllHooks":true}`,
		"--no-session-persistence",
		"--disable-slash-commands",
	}
	if m := strings.TrimSpace(opts.Model); m != "" {
		args = append(args, "--model", m)
	}
	if opts.AllowReadOnlyTools {
		args = append(args,
			"--permission-mode", "plan",
			"--tools", "Read,Grep,Glob",
			"--allowedTools", "Read,Grep,Glob",
		)
		seenDir := map[string]bool{}
		for _, d := range opts.AddDirs {
			d = strings.TrimSpace(d)
			if d == "" || seenDir[strings.ToLower(d)] {
				continue
			}
			if fi, err := os.Stat(d); err == nil && fi.IsDir() {
				seenDir[strings.ToLower(d)] = true
				args = append(args, "--add-dir", d)
			}
		}
	} else {
		args = append(args, "--tools", "")
	}
	cmd := exec.CommandContext(ctx, claudePath, args...)
	wd := strings.TrimSpace(opts.WorkDir)
	if wd == "" && opts.AllowReadOnlyTools && len(opts.AddDirs) > 0 {
		wd = strings.TrimSpace(opts.AddDirs[0])
	}
	if wd != "" {
		if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
			cmd.Dir = wd
		}
	}
	cmd.Stdin = strings.NewReader(prompt)
	sysutil.ConfigureCmdLifecycle(cmd)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	out, err := cmd.Output()
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return string(out), nil
	}
	// Backward compatibility: older Claude Code CLIs may reject newer isolation / effort flags.
	errLow := strings.ToLower(stderrBuf.String())
	if err != nil && (strings.Contains(errLow, "unknown option") || strings.Contains(errLow, "unrecognized")) && !strings.Contains(errLow, "unrecognized_model") {
		legacyArgs := []string{"-p", "--output-format", "text"}
		if m := strings.TrimSpace(opts.Model); m != "" {
			legacyArgs = append(legacyArgs, "--model", m)
		}
		if opts.AllowReadOnlyTools {
			legacyArgs = append(legacyArgs, "--tools", "Read,Grep,Glob")
		} else {
			legacyArgs = append(legacyArgs, "--tools", "")
		}
		legacy := exec.CommandContext(ctx, claudePath, legacyArgs...)
		if cmd.Dir != "" {
			legacy.Dir = cmd.Dir
		}
		legacy.Stdin = strings.NewReader(prompt)
		sysutil.ConfigureCmdLifecycle(legacy)
		out2, err2 := legacy.Output()
		if err2 == nil && strings.TrimSpace(string(out2)) != "" {
			return string(out2), nil
		}
		if err2 != nil {
			return "", err2
		}
	}
	if err != nil {
		if msg := strings.TrimSpace(stderrBuf.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return string(out), nil
}

func extractBalancedJSONObject(b []byte) []byte {
	start := bytes.IndexByte(b, '{')
	if start < 0 {
		return nil
	}
	depth := 0
	inStr := false
	escaped := false
	for i := start; i < len(b); i++ {
		c := b[i]
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return b[start : i+1]
			}
		}
	}
	return b[start:]
}

func parseDingTalkTriageJSON(raw string) (DingTalkTriageDecision, error) {
	cleaned := cleanPolishedOutput(raw)
	blob := extractBalancedJSONObject([]byte(cleaned))
	if len(blob) == 0 {
		return DingTalkTriageDecision{}, errors.New("未在 AI 输出中找到 JSON 对象")
	}
	var dec DingTalkTriageDecision
	if err := json.Unmarshal(blob, &dec); err != nil {
		return DingTalkTriageDecision{}, err
	}
	var rawMap map[string]json.RawMessage
	if json.Unmarshal(blob, &rawMap) == nil {
		for k := range rawMap {
			if strings.EqualFold(k, "contextIndices") {
				dec.HasContextSelection = true
				break
			}
		}
	}
	dec.Action = strings.ToLower(strings.TrimSpace(dec.Action))
	switch dec.Action {
	case "create", "progress", "complete", "skip":
	default:
		return DingTalkTriageDecision{}, fmt.Errorf("未知判定 action: %q", dec.Action)
	}
	if dec.Priority != 5 && dec.Priority != 3 && dec.Priority != 1 {
		dec.Priority = 3
	}
	return dec, nil
}

func fallbackDingTalkTriage(in DingTalkTriageInput) DingTalkTriageDecision {
	clean := stripMediaTokensForTitle(in.Meta.Text)
	if clean == "" && in.Meta.IsFileOrMedia {
		clean = "查看钉钉附件或图片消息"
	}
	// If trigger message is short/trivial (e.g. "ok", "@我 看下"), inspect recent same-sender context burst for real intent
	isTrivialAck := !in.Meta.IsFileOrMedia && (clean == "" || dtTrivialMsgs[clean] || dtSelfTrivialMsgs[clean] || dtSelfTrivialMsgs[strings.ToLower(clean)])
	if isTrivialAck {
		burst := SelectRelevantContextBurst(in.Meta, in.ContextMsgs)
		var ctxParts []string
		for _, bm := range burst {
			if bm.MsgID != "" && bm.MsgID == in.Meta.MsgID {
				continue
			}
			if t := stripMediaTokensForTitle(bm.Text); t != "" && !dtTrivialMsgs[t] && !dtSelfTrivialMsgs[strings.ToLower(t)] {
				ctxParts = append(ctxParts, t)
			}
		}
		if len(ctxParts) > 0 {
			clean = strings.Join(ctxParts, "；")
			isTrivialAck = false
		}
	}
	if in.EventKind == "self-reply" {
		if len(in.ExistingTasks) == 1 {
			low := strings.ToLower(clean)
			for _, kw := range []string{"好了", "搞定", "已修复", "已解决", "上线", "完成", "改好", "fixed", "done"} {
				if strings.Contains(low, kw) {
					return DingTalkTriageDecision{
						Action:       "complete",
						TargetTaskID: in.ExistingTasks[0].ID,
						Reason:       "检测到本人完成回复关键词",
						ProgressNote: "【完成】" + truncate(clean, 100),
					}
				}
			}
			return DingTalkTriageDecision{
				Action:       "progress",
				TargetTaskID: in.ExistingTasks[0].ID,
				Reason:       "检测到本人跟进回复",
				ProgressNote: "【进展】" + truncate(clean, 100),
			}
		}
		return DingTalkTriageDecision{Action: "skip", Reason: "本人回复无唯一关联未完成待办"}
	}
	if in.EventKind == "at-all" {
		// Offline fallback for @所有人: only create when clear action words are present (avoid creating todos for pure announcements)
		actionable := false
		for _, kw := range []string{"填写", "填下", "填一下", "确认", "提交", "反馈", "排查", "修复", "更新", "升级", "自查", "统计", "核对", "配合", "截止", "之前", "报备", "同步", "处理", "安排", "周报", "排期"} {
			if strings.Contains(clean, kw) {
				actionable = true
				break
			}
		}
		if !actionable {
			return DingTalkTriageDecision{Action: "skip", Reason: "@所有人 偏通知公告且智能体离线，保守跳过"}
		}
	}
	if in.EventKind == "group" {
		if len(in.ExistingTasks) == 1 && !isTrivialAck {
			return DingTalkTriageDecision{
				Action:       "progress",
				TargetTaskID: in.ExistingTasks[0].ID,
				Reason:       "活跃待办群新动态",
				ProgressNote: fmt.Sprintf("【进展】%s：%s", fallbackStr(in.Meta.Sender, "群成员"), truncate(clean, 100)),
			}
		}
		return DingTalkTriageDecision{Action: "skip", Reason: "群消息且智能体离线，保守跳过"}
	}
	// Direct message offline fallback: strictly filter chitchat/acknowledgements and avoid creating duplicate cards!
	if in.EventKind == "direct" {
		if isTrivialAck || IsTrivialDMMessage(clean) {
			return DingTalkTriageDecision{Action: "skip", Reason: "私聊简短确认或闲聊，无需建单"}
		}
		if len(in.ExistingTasks) > 0 {
			if len(in.ExistingTasks) == 1 && isActionableDMFallback(clean, in.Meta.IsFileOrMedia) {
				return DingTalkTriageDecision{
					Action:       "progress",
					TargetTaskID: in.ExistingTasks[0].ID,
					Reason:       "私聊已有活跃待办且智能体离线，保守归并进展避免重复建单",
					ProgressNote: fmt.Sprintf("【进展】%s：%s", fallbackStr(in.Meta.Sender, "对方"), truncate(clean, 100)),
				}
			}
			return DingTalkTriageDecision{Action: "skip", Reason: "私聊已有未完成待办且智能体离线，保守跳过避免重复建单"}
		}
		if !isActionableDMFallback(clean, in.Meta.IsFileOrMedia) {
			return DingTalkTriageDecision{Action: "skip", Reason: "私聊消息偏讨论/自述且无明确待办动作，智能体离线保守跳过"}
		}
	}
	if clean == "" {
		clean = "查看钉钉附件或图片消息"
	}
	// Explicit at-me or actionable direct message: create structured task safely
	title := "处理：" + truncate(clean, 24)
	cat := "任务"
	prio := 3
	for _, kw := range []string{"报错", "异常", "故障", "bug", "失败", "超时", "排查", "500", "504"} {
		if strings.Contains(strings.ToLower(clean), kw) {
			cat = "问题排查"
			prio = 5
			break
		}
	}
	return DingTalkTriageDecision{
		Action:      "create",
		Reason:      "收到明确钉钉消息（智能体离线兜底建单）",
		Title:       title,
		Category:    cat,
		Priority:    prio,
		TodoSummary: truncate(clean, 60),
	}
}

func sliceContainsStr(list []string, target string) bool {
	if target == "" {
		return false
	}
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func isNoisyDingTalkIconURL(u string) bool {
	low := strings.ToLower(u)
	return strings.Contains(low, "img.alicdn.com/imgextra/") &&
		(strings.Contains(low, "-96-96.") || strings.Contains(low, "-64-64.") || strings.Contains(low, "-48-48."))
}

// isRedundantAlidocsApplyPermURL reports whether u is an Alidocs "apply-permission" card button link
// whose actual document URL (`/i/nodes/<docId>`) is already present in nodeIDs.
func isRedundantAlidocsApplyPermURL(u string, nodeIDs map[string]bool) bool {
	if len(nodeIDs) == 0 {
		return false
	}
	if m := dtAlidocsApplyPermRe.FindStringSubmatch(u); len(m) == 2 && nodeIDs[strings.ToLower(m[1])] {
		return true
	}
	return false
}

// CleanDingTalkTextLinks unwraps `dingtalk://.../page/link?url=...` links into clean `https://...` URLs,
// strips noisy duplicate dingtalk:// hybrid panel URLs, redundant Alidocs apply-permission button URLs,
// decorative 96x96 alicdn icon thumbnails, self-linked `[url](url)` wrappers, and duplicate/truncated URL lines.
func CleanDingTalkTextLinks(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Remove decorative 96x96 Alidocs card icons (`![image](https://img.alicdn.com/imgextra/...-96-96.png)`)
	s = dtAlidocsIconRe.ReplaceAllString(s, "")
	// Unwrap dingtalk:// link cards containing a target `url=` or `redirect_url=`
	var extractedURLs []string
	s = dtLinkWrapRe.ReplaceAllStringFunc(s, func(tok string) string {
		if u, err := url.Parse(tok); err == nil {
			q := u.Query()
			for _, k := range []string{"url", "redirect_url", "pageUrl"} {
				if val := strings.TrimSpace(q.Get(k)); strings.HasPrefix(val, "http://") || strings.HasPrefix(val, "https://") {
					if !isNoisyDingTalkIconURL(val) {
						extractedURLs = append(extractedURLs, val)
					}
					return ""
				}
			}
		}
		return ""
	})
	// Clean empty markdown links left behind after stripping `dingtalk://` (`[...]()`)
	s = dtEmptyMdLinkRe.ReplaceAllString(s, "")
	// Simplify self-linked markdown `[https://foo](https://foo)` into clean `https://foo` so it doesn't waste budget or double-render
	s = dtSelfMdLinkRe.ReplaceAllStringFunc(s, func(tok string) string {
		m := dtSelfMdLinkRe.FindStringSubmatch(tok)
		if len(m) == 3 && m[1] == m[2] {
			return m[1]
		}
		return tok
	})

	// Remove dangling truncated `[图片消息](mediaId=xxx...` tokens when the complete token with the same prefix already exists!
	if strings.Contains(s, "mediaId=") || strings.Contains(s, "fileId=") {
		fullRefs := ExtractDingTalkMediaRefs(s)
		if len(fullRefs) > 0 {
			s = dtTruncMediaTokRe.ReplaceAllStringFunc(s, func(tok string) string {
				m := dtTruncMediaTokRe.FindStringSubmatch(tok)
				if len(m) == 3 {
					prefix := m[2]
					for _, fr := range fullRefs {
						if len(fr.ResourceID) > len(prefix) && strings.HasPrefix(fr.ResourceID, prefix) {
							return ""
						}
					}
				}
				return tok
			})
		}
	}

	// Collect all Alidocs node document IDs across text + extracted URLs so redundant apply-permission button links can be dropped.
	nodeIDs := map[string]bool{}
	collectNodes := func(src string) {
		for _, m := range dtAlidocsNodeRe.FindAllStringSubmatch(src, -1) {
			if len(m) == 2 {
				nodeIDs[strings.ToLower(m[1])] = true
			}
		}
	}
	collectNodes(s)
	for _, eu := range extractedURLs {
		collectNodes(eu)
	}

	seenExtracted := map[string]bool{}
	for _, eu := range extractedURLs {
		eu = strings.TrimRight(strings.TrimSpace(eu), ".,;。，；")
		if eu == "" || seenExtracted[eu] || isNoisyDingTalkIconURL(eu) || isRedundantAlidocsApplyPermURL(eu, nodeIDs) {
			continue
		}
		seenExtracted[eu] = true
		if !strings.Contains(s, eu) {
			s = strings.TrimSpace(s) + "\n" + eu
		}
	}

	rawLines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	// Pre-collect all complete (non-truncated) URLs so any half-truncated duplicate URL line (`https://...?foo...`) can be removed.
	var completeURLs []string
	for _, ln := range rawLines {
		tr := strings.TrimSpace(ln)
		if tr == "" {
			continue
		}
		for _, u := range dtHTTPURLRe.FindAllString(tr, -1) {
			u = strings.TrimRight(u, ".,;。，；")
			if strings.HasSuffix(u, "...") || strings.HasSuffix(u, "…") {
				continue
			}
			completeURLs = append(completeURLs, u)
		}
	}
	isTruncatedDupOfComplete := func(candidate string) bool {
		cand := strings.TrimPrefix(strings.TrimSpace(candidate), "[")
		var prefix string
		if strings.HasSuffix(cand, "...") {
			prefix = strings.TrimSuffix(cand, "...")
		} else if strings.HasSuffix(cand, "…") {
			prefix = strings.TrimSuffix(cand, "…")
		} else {
			return false
		}
		if len(prefix) < 16 || (!strings.HasPrefix(prefix, "http://") && !strings.HasPrefix(prefix, "https://")) {
			return false
		}
		for _, full := range completeURLs {
			if len(full) > len(prefix) && strings.HasPrefix(full, prefix) {
				return true
			}
		}
		return false
	}

	var out []string
	seenStandaloneURL := map[string]bool{}
	prevEmpty := false
	prevNonEmpty := ""
	for _, ln := range rawLines {
		tr := strings.TrimSpace(ln)
		if tr == "" {
			if !prevEmpty && len(out) > 0 {
				out = append(out, "")
				prevEmpty = true
			}
			continue
		}
		// Strip dangling unclosed truncated markdown link line (`[https://...?if...`)
		if strings.HasPrefix(tr, "[http") && !strings.Contains(tr, "]") && (strings.HasSuffix(tr, "...") || strings.HasSuffix(tr, "…")) {
			if isTruncatedDupOfComplete(tr) {
				continue
			}
			tr = strings.TrimPrefix(tr, "[")
		}
		// Standalone URL line deduplication & noise filtering
		if strings.HasPrefix(tr, "http://") || strings.HasPrefix(tr, "https://") {
			if !strings.ContainsAny(tr, " \t") {
				u := strings.TrimRight(tr, ".,;。，；")
				if isNoisyDingTalkIconURL(u) || isRedundantAlidocsApplyPermURL(u, nodeIDs) || isTruncatedDupOfComplete(u) {
					continue
				}
				if seenStandaloneURL[u] {
					continue
				}
				seenStandaloneURL[u] = true
			}
		}
		if tr == prevNonEmpty {
			continue
		}
		out = append(out, tr)
		prevNonEmpty = tr
		prevEmpty = false
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// truncatePreservingTokens truncates s to at most maxRunes without leaving a half-chopped HTTP URL
// or unclosed Markdown link (`[label](url`) at the cut boundary.
func truncatePreservingTokens(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes || maxRunes <= 0 {
		return s
	}
	cut := string(runes[:maxRunes])
	// If truncation split a URL or `[http...` token mid-word, trim back to before that token
	nextRune := runes[maxRunes]
	if nextRune != ' ' && nextRune != '\t' && nextRune != '\n' && nextRune != '\r' {
		if idx := strings.LastIndexAny(cut, " \t\n\r"); idx >= 0 {
			tail := cut[idx+1:]
			if strings.HasPrefix(tail, "http://") || strings.HasPrefix(tail, "https://") ||
				strings.HasPrefix(tail, "[http://") || strings.HasPrefix(tail, "[https://") {
				cut = cut[:idx]
			}
		} else if strings.HasPrefix(cut, "http://") || strings.HasPrefix(cut, "https://") {
			// Single giant URL line — keep intact prefix via fallback below
			return truncate(s, maxRunes)
		}
	}
	// If truncation left an unclosed markdown link `[...` or `[...](...`, trim back before `[`
	if lastOpen := strings.LastIndex(cut, "["); lastOpen >= 0 {
		after := cut[lastOpen:]
		if !strings.Contains(after, ")") && (strings.Contains(after, "http://") || strings.Contains(after, "https://") || strings.Contains(after, "](")) {
			cut = cut[:lastOpen]
		}
	}
	cut = strings.TrimRight(cut, " \t\n\r")
	if cut == "" {
		return truncate(s, maxRunes)
	}
	return cut + "..."
}

// isDingTalkTextCoveredBy reports whether every substantive line of candidate already appears in container
// (preventing burst-merged messages in `原话` from being duplicated again under `上下文`).
func isDingTalkTextCoveredBy(candidate, container string) bool {
	cand := strings.TrimSpace(candidate)
	cont := strings.TrimSpace(container)
	if cand == "" {
		return true
	}
	if cont == "" {
		return false
	}
	if cand == cont {
		return true
	}
	var contLines []string
	for _, ln := range strings.Split(strings.ReplaceAll(cont, "\r\n", "\n"), "\n") {
		if tr := strings.TrimSpace(ln); tr != "" {
			contLines = append(contLines, tr)
		}
	}
	if len(contLines) == 0 {
		return false
	}
	checked := 0
	for _, ln := range strings.Split(strings.ReplaceAll(cand, "\r\n", "\n"), "\n") {
		tr := strings.TrimSpace(ln)
		if tr == "" {
			continue
		}
		checked++
		norm := strings.TrimPrefix(tr, "[")
		truncatedLine := false
		if strings.HasSuffix(norm, "...") {
			norm = strings.TrimSuffix(norm, "...")
			truncatedLine = true
		} else if strings.HasSuffix(norm, "…") {
			norm = strings.TrimSuffix(norm, "…")
			truncatedLine = true
		}
		matched := false
		for _, cl := range contLines {
			if cl == tr || cl == norm {
				matched = true
				break
			}
			if truncatedLine && len([]rune(norm)) >= 12 && strings.HasPrefix(cl, norm) {
				matched = true
				break
			}
			if len([]rune(tr)) >= 12 && strings.Contains(cl, tr) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return checked > 0
}

func preparePromptContextWindow(ctxMsgs []DingTalkEventMeta) []DingTalkEventMeta {
	asc := sortDingTalkMsgsAsc(ctxMsgs)
	if len(asc) > 12 {
		asc = asc[len(asc)-12:]
	}
	return asc
}

var (
	dtAtTargetRe        = regexp.MustCompile(`@([^\s@，,。！？!?：:；;]+)`)
	dtMediaTokenStripRe = regexp.MustCompile(`\[[^\]]*\]\((?:mediaId|fileId|videoId|downloadCode)=[^)]+\)`)
)

// isDingTalkDirectedAtOtherOnly reports whether text explicitly @mentions someone else (e.g. `@陈念鹏`)
// without mentioning any of the current user's aliases or `@所有人`.
func isDingTalkDirectedAtOtherOnly(text string, selfAliases []string) bool {
	// Strip media/file tokens (`[图片消息](mediaId=@lQLP...)`) so `@` inside resource IDs never false-triggers!
	clean := dtMediaTokenStripRe.ReplaceAllString(CleanDingTalkTextLinks(text), " ")
	matches := dtAtTargetRe.FindAllStringSubmatchIndex(clean, -1)
	if len(matches) == 0 {
		return false
	}
	normAliases := make([]string, 0, len(selfAliases))
	for _, a := range selfAliases {
		if s := strings.ToLower(strings.TrimSpace(a)); s != "" {
			normAliases = append(normAliases, s)
		}
	}
	if len(normAliases) == 0 {
		return false
	}
	validMentions := 0
	for _, loc := range matches {
		if len(loc) < 4 {
			continue
		}
		// Ignore `@` preceded by ASCII word char or `=` (e.g. email@domain or mediaId=@lQLP...)
		if loc[0] > 0 {
			prev := clean[loc[0]-1]
			if prev == '=' || (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' || prev == '.' {
				continue
			}
		}
		target := strings.ToLower(strings.TrimSpace(clean[loc[2]:loc[3]]))
		if target == "" {
			continue
		}
		validMentions++
		if strings.Contains(target, "所有人") || target == "all" {
			return false
		}
		for _, alias := range normAliases {
			if strings.Contains(target, alias) || strings.Contains(alias, target) {
				return false
			}
		}
	}
	return validMentions > 0
}

func isTrivialContextChatter(text string) bool {
	plain := strings.TrimSpace(stripMediaTokensForTitle(CleanDingTalkTextLinks(text)))
	if plain == "" {
		return false
	}
	low := strings.ToLower(strings.TrimRight(plain, "。！!？?~～哈啊呀哦啦咯"))
	if dtDMAckMsgs[low] || dtTrivialMsgs[low] {
		return true
	}
	switch low {
	case "都没有", "没有", "都没", "不是", "是的", "对", "对的", "可以", "行", "行吧", "没问题", "还没", "还没有":
		return true
	}
	return false
}

func collectOccupiedDingTalkMsgIDs(tasks ...[]domain.Task) map[string]bool {
	out := map[string]bool{}
	addAnchor := func(raw string) {
		raw = strings.TrimSpace(raw)
		if !strings.HasPrefix(raw, "dingtalk:") {
			return
		}
		parts := strings.SplitN(raw, ":", 3)
		if len(parts) == 3 && strings.TrimSpace(parts[2]) != "" {
			out[strings.TrimSpace(parts[2])] = true
		}
	}
	for _, list := range tasks {
		for _, t := range list {
			addAnchor(t.DingTalkAnchor)
			addAnchor(t.ExternalID)
			for _, f := range t.Fields {
				if f.Key == "会话锚点" || f.Key == "锚点" {
					addAnchor(f.Value)
				}
			}
		}
	}
	return out
}

func dingTalkMetaNeedsPrecedingContext(meta DingTalkEventMeta) bool {
	metaText := strings.TrimSpace(meta.Text)
	plain := strings.TrimSpace(stripMediaTokensForTitle(CleanDingTalkTextLinks(metaText)))
	// Strip trailing @mentions so `@冯彰显(冯彰显(黄芥子))` does not inflate rune count of short messages.
	plainNoAt := strings.TrimSpace(dtAtTargetRe.ReplaceAllString(plain, ""))
	if meta.IsReply || len([]rune(plainNoAt)) <= 24 {
		return true
	}
	for _, kw := range []string{"图", "截图", "文件", "文档", "视频", "附件", "链接", "这个", "这几个", "上面", "上方", "这条", "那版", "那一版", "结合", "看下", "帮看", "详见"} {
		if strings.Contains(plainNoAt, kw) {
			return true
		}
	}
	return false
}

// ResolveSelectedContextMsgs chooses ONLY the context messages that genuinely belong to the same task:
//  1. When the AI triage agent explicitly returned `contextIndices` (even `[]`), honor its semantic selection
//     while still guarding against trigger duplicates, bot messages, and messages already anchored to another task.
//  2. Otherwise (offline fallback / legacy callers), apply tightened deterministic burst rules that refuse to
//     pull unrelated earlier topics, messages owned by other tasks, `@other` messages, or trivial chatter.
func ResolveSelectedContextMsgs(meta DingTalkEventMeta, dec DingTalkTriageDecision, ctxMsgs []DingTalkEventMeta, existingTasks, recentClosedTasks []domain.Task, selfAliases []string) []DingTalkEventMeta {
	if len(ctxMsgs) == 0 {
		return nil
	}
	occupied := collectOccupiedDingTalkMsgIDs(existingTasks, recentClosedTasks)
	if !dec.HasContextSelection {
		return selectRelevantContextBurstFiltered(meta, ctxMsgs, occupied, selfAliases)
	}
	if len(dec.ContextIndices) == 0 {
		return nil
	}
	asc := preparePromptContextWindow(ctxMsgs)
	excluded := map[string]bool{}
	if meta.MsgID != "" {
		excluded[meta.MsgID] = true
	}
	for _, mid := range meta.MergedMsgIDs {
		if mid = strings.TrimSpace(mid); mid != "" {
			excluded[mid] = true
		}
	}
	for mid := range occupied {
		excluded[mid] = true
	}

	pickedIdx := map[int]bool{}
	for _, rawTok := range dec.ContextIndices {
		tok := strings.TrimSpace(rawTok)
		if tok == "" {
			continue
		}
		tokClean := strings.TrimPrefix(strings.TrimPrefix(strings.ToUpper(tok), "C"), "#")
		if n, err := strconv.Atoi(tokClean); err == nil && n >= 1 && n <= len(asc) {
			pickedIdx[n-1] = true
			continue
		}
		for i, cm := range asc {
			if cm.MsgID != "" && cm.MsgID == tok {
				pickedIdx[i] = true
				break
			}
		}
	}
	var out []DingTalkEventMeta
	for i, cm := range asc {
		if !pickedIdx[i] {
			continue
		}
		if cm.IsBot || (cm.MsgID != "" && excluded[cm.MsgID]) {
			continue
		}
		if isDingTalkDirectedAtOtherOnly(cm.Text, selfAliases) {
			continue
		}
		out = append(out, cm)
		if len(out) >= 4 {
			break
		}
	}
	return out
}

// SelectRelevantContextBurst picks the immediately relevant surrounding context messages (ordered oldest -> newest)
// before the triggering message when AI semantic selection is unavailable.
func SelectRelevantContextBurst(meta DingTalkEventMeta, ctxMsgs []DingTalkEventMeta) []DingTalkEventMeta {
	return selectRelevantContextBurstFiltered(meta, ctxMsgs, nil, nil)
}

func selectRelevantContextBurstFiltered(meta DingTalkEventMeta, ctxMsgs []DingTalkEventMeta, occupiedMsgIDs map[string]bool, selfAliases []string) []DingTalkEventMeta {
	if len(ctxMsgs) == 0 {
		return nil
	}
	if !dingTalkMetaNeedsPrecedingContext(meta) {
		return nil
	}
	asc := sortDingTalkMsgsAsc(ctxMsgs)
	metaTS, hasMetaTS := ParseDingTalkTime(meta.CreatedAt)

	excludedIDs := map[string]bool{}
	if meta.MsgID != "" {
		excludedIDs[meta.MsgID] = true
	}
	for _, mid := range meta.MergedMsgIDs {
		if mid = strings.TrimSpace(mid); mid != "" {
			excludedIDs[mid] = true
		}
	}

	// Anchor at the earliest message in asc belonging to this trigger/burst so context only picks strictly earlier messages.
	trigIdx := len(asc)
	for i, cm := range asc {
		if cm.MsgID != "" && excludedIDs[cm.MsgID] {
			trigIdx = i
			break
		}
	}
	var picked []DingTalkEventMeta
	for i := trigIdx - 1; i >= 0 && len(picked) < 4; i-- {
		cm := asc[i]
		if cm.IsBot || (cm.MsgID != "" && excludedIDs[cm.MsgID]) {
			continue
		}
		// Never cross a message that already owns another task!
		if cm.MsgID != "" && occupiedMsgIDs[cm.MsgID] {
			break
		}
		// Skip unrelated messages directed exclusively at someone else (`@陈念鹏 ...`)
		if isDingTalkDirectedAtOtherOnly(cm.Text, selfAliases) {
			continue
		}
		cmTS, hasCmTS := ParseDingTalkTime(cm.CreatedAt)
		if hasMetaTS && hasCmTS {
			diff := metaTS.Sub(cmTS)
			if diff < -30*time.Second || diff > 10*time.Minute {
				continue
			}
		}
		hasRichAsset := cm.IsFileOrMedia || len(ExtractDingTalkMediaRefs(cm.Text)) > 0 || dtHTTPURLRe.MatchString(cm.Text)
		if !hasRichAsset && isTrivialContextChatter(cm.Text) {
			continue
		}
		sameSender := meta.Sender != "" && cm.Sender == meta.Sender
		if sameSender {
			picked = append(picked, cm)
			continue
		}
		if hasRichAsset {
			if !hasMetaTS || !hasCmTS || metaTS.Sub(cmTS) <= 5*time.Minute {
				picked = append(picked, cm)
			}
		}
	}
	// Reverse back to oldest -> newest
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return picked
}

// FormatDingTalkTaskBody formats a clean, standardized DingTalk task body with anchor metadata,
// preserving relevant preceding context messages, embedded media/file/video tokens, and actionable URLs.
func FormatDingTalkTaskBody(meta DingTalkEventMeta, dec DingTalkTriageDecision, ctxMsgsOpt ...[]DingTalkEventMeta) string {
	var ctxMsgs []DingTalkEventMeta
	if len(ctxMsgsOpt) > 0 {
		ctxMsgs = ctxMsgsOpt[0]
	}
	burst := ResolveSelectedContextMsgs(meta, dec, ctxMsgs, nil, nil, nil)
	return FormatDingTalkTaskBodyWithContext(meta, dec, burst)
}

// FormatDingTalkTaskBodyWithContext formats a DingTalk task body using an already-filtered relevant context slice.
func FormatDingTalkTaskBodyWithContext(meta DingTalkEventMeta, dec DingTalkTriageDecision, burst []DingTalkEventMeta) string {
	ch := fallbackStr(meta.ConvName, "单聊")
	var tm string
	if parsed, ok := ParseDingTalkTime(meta.CreatedAt); ok {
		tm = parsed.Local().Format("01-02 15:04")
	} else if s := strings.TrimSpace(meta.CreatedAt); s != "" {
		tm = s
	} else {
		tm = time.Now().Local().Format("01-02 15:04")
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("钉钉 · %s\n", ch))
	b.WriteString(fmt.Sprintf("%s · %s\n\n", fallbackStr(meta.Sender, "同事"), tm))
	b.WriteString("要做\n")
	rawText := CleanDingTalkTextLinks(meta.Text)
	b.WriteString(fallbackStr(strings.TrimSpace(dec.TodoSummary), truncate(rawText, 100)) + "\n")
	if strings.TrimSpace(dec.Acceptance) != "" {
		b.WriteString("验收：" + strings.TrimSpace(dec.Acceptance) + "\n")
	}

	b.WriteString("\n原话\n")
	origQuote := truncatePreservingTokens(rawText, 1200)
	// Rescue any media/file/video tokens or actionable HTTP URLs truncated past 1200 runes (deduplicated!)
	for _, ref := range ExtractDingTalkMediaRefs(rawText) {
		if !strings.Contains(origQuote, ref.ResourceID) {
			lbl := fallbackStr(ref.Label, "附件消息")
			origQuote += fmt.Sprintf("\n[%s](%s=%s)", lbl, ref.IDType, ref.ResourceID)
		}
	}
	seenRescuedURL := map[string]bool{}
	for _, rawURL := range dtHTTPURLRe.FindAllString(rawText, -1) {
		u := strings.TrimRight(rawURL, ".,;。，；")
		if u == "" || seenRescuedURL[u] || strings.Contains(origQuote, u) {
			continue
		}
		seenRescuedURL[u] = true
		origQuote += "\n" + u
	}
	b.WriteString(origQuote)

	// Include quoted message or relevant preceding burst messages (excluding anything already covered by 原话) in 上下文
	var ctxLines []string
	if q := CleanDingTalkTextLinks(meta.QuotedText); q != "" && !isDingTalkTextCoveredBy(q, rawText) {
		ctxLines = append(ctxLines, "引用："+truncatePreservingTokens(q, 300))
	}
	for _, bm := range burst {
		cleanBm := CleanDingTalkTextLinks(bm.Text)
		if cleanBm == "" || isDingTalkTextCoveredBy(cleanBm, rawText) {
			continue
		}
		line := fmt.Sprintf("%s：%s", fallbackStr(bm.Sender, "同事"), truncatePreservingTokens(cleanBm, 360))
		// Rescue any media/file tokens from burst message if truncated
		for _, ref := range ExtractDingTalkMediaRefs(cleanBm) {
			if !strings.Contains(line, ref.ResourceID) {
				line += fmt.Sprintf(" [%s](%s=%s)", fallbackStr(ref.Label, "附件消息"), ref.IDType, ref.ResourceID)
			}
		}
		ctxLines = append(ctxLines, line)
	}
	if len(ctxLines) > 0 {
		b.WriteString("\n\n上下文\n")
		b.WriteString(strings.Join(ctxLines, "\n"))
	}

	if meta.CID != "" && meta.MsgID != "" {
		b.WriteString(fmt.Sprintf("\n\ndingtalk:%s:%s", meta.CID, meta.MsgID))
	}
	return b.String()
}
