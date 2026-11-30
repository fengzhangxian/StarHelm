package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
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
	if len(kept) >= 6 {
		bgCLICallTimes = kept
		return false
	}
	bgCLICallTimes = append(kept, now)
	return true
}

// runOfficialAgyPrompt invokes Google Antigravity CLI via its official documented headless stream-json protocol
// (`agy --input-format stream-json --output-format stream-json --mode plan --disable-slash-commands`) and extracts result.response.
func runOfficialAgyPrompt(ctx context.Context, agyPath, prompt string) (string, error) {
	payload, err := json.Marshal(map[string]any{
		"event":   "user",
		"message": map[string]any{"content": prompt},
	})
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, agyPath,
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--mode", "plan",
		"--settings", `{"permissions":{"deny":["write_file(*)","command(*)","mcp(*)"]}}`,
	)
	cmd.Stdin = bytes.NewReader(append(payload, '\n'))
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	var finalResp strings.Builder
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
					if em, _ := resObj["error"].(string); em != "" {
						return "", errors.New(em)
					}
					return "", fmt.Errorf("Antigravity status=%s", st)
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
	CreatedAt     string
	IsBot         bool
	IsSelf        bool
	IsReply       bool
	IsFileOrMedia bool
}

// DingTalkTriageInput is passed to a StarHelm local AI agent to decide whether a DingTalk event
// should create a new todo, update progress, mark complete, or be skipped.
type DingTalkTriageInput struct {
	EventKind      string
	Meta           DingTalkEventMeta
	ContextMsgs    []DingTalkEventMeta
	ExistingTasks  []domain.Task
	SelfAliases    []string
	CurrentTimeStr string
}

// DingTalkTriageDecision is the structured JSON verdict produced by the StarHelm AI agent.
type DingTalkTriageDecision struct {
	Action       string `json:"action"` // create | progress | complete | skip
	Reason       string `json:"reason"`
	TargetTaskID string `json:"targetTaskId,omitempty"`
	Title        string `json:"title,omitempty"`
	Category     string `json:"category,omitempty"`
	Priority     int    `json:"priority,omitempty"`
	Due          string `json:"due,omitempty"`
	TodoSummary  string `json:"todoSummary,omitempty"`
	Acceptance   string `json:"acceptance,omitempty"`
	ProgressNote string `json:"progressNote,omitempty"`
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
	dtSelfReplyKeywords = []string{
		"好了", "搞定", "处理", "改好", "加好", "替换", "提测", "上线", "发了", "已发",
		"是的", "可以", "需要", "不需要", "不用", "确认", "收到", "结论", "方案", "分支",
		"域名", "原因", "排查", "修复", "完成", "配置", "部署", "验证", "没问题", "已解决",
		"发你", "给你", "转给", "找运维", "不改", "先不", "取消", "不是我", "跟进", "同步",
		"文档", "链接", "地址", "已看", "看过了", "不用了", "问下", "对接", "ok", "done", "fixed",
	}
	dtAtMentionStripRe = regexp.MustCompile(`@\S+`)
)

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
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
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
	startMin, ok1 := parseHHMMMinutes(fallbackStr(cfg.DingTalkStartTime, "09:00"))
	endMin, ok2 := parseHHMMMinutes(fallbackStr(cfg.DingTalkEndTime, "22:00"))
	if !ok1 || !ok2 {
		return true
	}
	if startMin == endMin {
		return true // 00:00-00:00 means full 24 hours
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
	st := fallbackStr(cfg.DingTalkStartTime, "09:00")
	et := fallbackStr(cfg.DingTalkEndTime, "22:00")
	suffix := ""
	if cfg.DingTalkAtMeAlways {
		suffix = "（@我全天候）"
	}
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

func pickFirstFromScopes(scopes []map[string]any, keys ...string) string {
	for _, d := range scopes {
		if d == nil {
			continue
		}
		for _, k := range keys {
			if s := strings.TrimSpace(strAny(d[k])); s != "" {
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

	msgID := pickFirstFromScopes(scopes, "messageId", "openMessageId", "msgId", "message_id", "open_message_id")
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
				if t := pickFirstFromScopes([]map[string]any{sub}, "content", "text"); t != "" {
					text = t
					break
				}
			} else if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
				text = strings.TrimSpace(s)
				break
			}
		}
		if text != "" {
			break
		}
	}

	isReply := strings.Contains(text, "@")
	for _, d := range scopes {
		if d == nil {
			continue
		}
		if d["quotedMessage"] != nil || strAny(d["replyMessageId"], d["repliedMessageId"]) != "" {
			isReply = true
			break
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
	isFileOrMedia := false
	for _, d := range scopes {
		if d == nil {
			continue
		}
		if d["resourceRefs"] != nil || strAny(d["fileId"], d["mediaId"]) != "" {
			isFileOrMedia = true
			break
		}
	}
	switch msgType {
	case "file", "image", "picture", "link", "rich_text", "richtext", "markdown", "card", "interactive_card":
		isFileOrMedia = true
	}
	for _, tag := range []string{"[文件]", "[图片]", "[链接]", "fileId:", "mediaId="} {
		if strings.Contains(text, tag) {
			isFileOrMedia = true
			break
		}
	}

	return DingTalkEventMeta{
		MsgID:         msgID,
		CID:           cid,
		ConvName:      convName,
		Sender:        sender,
		SenderID:      senderID,
		Text:          text,
		CreatedAt:     created,
		IsBot:         isBot,
		IsSelf:        isSelf,
		IsReply:       isReply,
		IsFileOrMedia: isFileOrMedia,
	}
}

func isDingTalkIgnored(meta DingTalkEventMeta, cfg domain.AppSettings) bool {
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
		if (meta.ConvName != "" && strings.Contains(meta.ConvName, k)) || (meta.Sender != "" && strings.Contains(meta.Sender, k)) {
			return true
		}
	}
	return false
}

func shouldKeepSelfReply(meta DingTalkEventMeta, inActiveTodo bool) bool {
	if meta.IsFileOrMedia {
		return true
	}
	clean := strings.TrimSpace(dtAtMentionStripRe.ReplaceAllString(meta.Text, ""))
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
	if meta.IsBot {
		return "", false
	}
	ignored := isDingTalkIgnored(meta, cfg)
	inActive := IsDingTalkActiveTime(cfg, now)

	if kind == "at-me" {
		if ignored && cfg.DingTalkBlockAtMeIgnored {
			return "", false
		}
		if !cfg.DingTalkAtMeAlways && !inActive {
			return "", false
		}
		return "at-me", true
	}

	watchGroupSet := map[string]bool{}
	for _, g := range cfg.DingTalkWatchGroups {
		if s := strings.TrimSpace(g); s != "" {
			watchGroupSet[s] = true
		}
	}
	inActiveTodo := activeCIDs[meta.CID] || (strings.TrimSpace(meta.ConvName) != "" && activeCIDs["name:"+strings.TrimSpace(meta.ConvName)]) || watchGroupSet[meta.ConvName]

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

	// Non-self direct & group messages strictly obey configured active weekdays & hours.
	if !inActive {
		return "", false
	}

	if kind == "direct" {
		if !cfg.DingTalkWatchDirect || ignored {
			return "", false
		}
		clean := strings.ToLower(strings.TrimSpace(meta.Text))
		if !meta.IsFileOrMedia && (clean == "" || dtDMOpeners[clean]) {
			return "", false
		}
		return "direct", true
	}

	if kind == "group" {
		if !cfg.DingTalkWatchGroup || ignored {
			return "", false
		}
		if !inActiveTodo {
			return "", false
		}
		clean := strings.TrimSpace(dtAtMentionStripRe.ReplaceAllString(meta.Text, ""))
		if !meta.IsFileOrMedia && (clean == "" || (dtTrivialMsgs[clean] && !meta.IsReply)) {
			return "", false
		}
		return "group", true
	}

	return "", false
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
	cCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cCtx, bin, "chat", "+at-me", "--days", strconv.Itoa(days), "-f", "json")
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("dws chat +at-me 失败: %w", err)
	}
	objs := decodeJSONObjects(string(extractJSONBlob(out)), "messages", "items", "result", "data")
	res := make([]DingTalkEventMeta, 0, len(objs))
	for _, o := range objs {
		m := ExtractDingTalkEventMeta(o, cfg.DingTalkSelfAliases, cfg.DingTalkSelfOpenID)
		if m.MsgID != "" || m.Text != "" {
			res = append(res, m)
		}
	}
	return res, nil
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
	cCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cCtx, bin, "chat", "+recent-conversations",
		"--start", startStr,
		"--limit", "100",
		"--page-limit", "3",
		"--total-timeout", "20",
		"-f", "json",
	)
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("dws chat +recent-conversations 失败: %w", err)
	}
	return ParseDingTalkRecentConversations(out), nil
}

// FetchDingTalkContextMessages fetches the latest messages in a conversation via `dws chat +chat-messages`
// so the StarHelm AI agent can judge intent with real surrounding context (works for both group & direct CIDs).
func FetchDingTalkContextMessages(ctx context.Context, cfg domain.AppSettings, cid, convName string, limit int) []DingTalkEventMeta {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" || (strings.TrimSpace(cid) == "" && strings.TrimSpace(convName) == "") {
		return nil
	}
	if limit <= 0 || limit > 15 {
		limit = 8
	}
	args := []string{"chat", "+chat-messages", "--limit", strconv.Itoa(limit), "-f", "json"}
	if strings.TrimSpace(cid) != "" {
		args = append(args, "--open-conversation-id", strings.TrimSpace(cid))
	} else {
		args = append(args, "--group", strings.TrimSpace(convName))
	}
	cCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cCtx, bin, args...)
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil
	}
	objs := decodeJSONObjects(string(extractJSONBlob(out)), "messages", "items", "result", "data")
	res := make([]DingTalkEventMeta, 0, len(objs))
	for _, o := range objs {
		m := ExtractDingTalkEventMeta(o, cfg.DingTalkSelfAliases, cfg.DingTalkSelfOpenID)
		if m.Text != "" || m.IsFileOrMedia {
			res = append(res, m)
		}
	}
	return res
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
	b.WriteString(fmt.Sprintf("【触发消息】会话=%s (cid=%s) | 发送人=%s (isSelf=%v) | 时间=%s\n内容：%s\n",
		fallbackStr(in.Meta.ConvName, "单聊"), in.Meta.CID, fallbackStr(in.Meta.Sender, "未知"), in.Meta.IsSelf, in.Meta.CreatedAt, truncate(in.Meta.Text, 500)))

	if len(in.ContextMsgs) > 0 {
		b.WriteString("\n【最近会话上下文（新到旧）】\n")
		for i, cm := range in.ContextMsgs {
			if i >= 8 {
				break
			}
			b.WriteString(fmt.Sprintf("- [%s] %s: %s\n", cm.CreatedAt, fallbackStr(cm.Sender, "?"), truncate(cm.Text, 220)))
		}
	}

	if len(in.ExistingTasks) > 0 {
		b.WriteString("\n【该会话当前未完成待办】\n")
		for i, t := range in.ExistingTasks {
			if i >= 5 {
				break
			}
			b.WriteString(fmt.Sprintf("- taskId=%s | 标题=%s | 状态=%s | 提出人=%s\n", t.ID, t.Title, t.Status, t.SourceRequester))
		}
	}

	b.WriteString(`
【判定规则】
1. 建新待办（action="create"）须同时满足：① 明确要求本人做具体动作（排查/修复/确认/评估/部署/提供/跟进等）或发异常/报错并 @我；② 目前没人接手且需要本人处理；③ 上下文中尚未做完/未给最终答复。
2. 跳过不建（action="skip"）：纯通报进度/知会/闲聊/表扬、主要 @别人处理且不需要本人动、或上下文中本人已实质答复/做完/转交他人。（注意：本人只回复“我看下/好的/收到/稍等”不算完成，仍需建单）
3. 更新进展（action="progress"）：该会话已有同主题未完成待办，新消息是补充细节、报错线索或阶段进展 → 填入 targetTaskId 和 progressNote（以“【进展】”开头）。
4. 标记完成（action="complete"）：该会话已有同主题未完成待办，且本人/对方已明确答复结论、发完文件、修复上线或取消 → 填入 targetTaskId 和 progressNote（以“【完成】”开头）。
5. 分类 category 仅选：问题排查 | 需求分析 | 服务 | 任务 | 后续跟踪 | 收集箱。
6. 紧急度 priority 仅选：5（今明到期/线上故障/对方在催/卡住别人）、3（常规明确要做）、1（低优先级/备查）。

请严格返回如下 JSON 格式：
{"action":"create|progress|complete|skip","reason":"一句话说明判定理由","targetTaskId":"","title":"≤30字动词开头标题","category":"问题排查","priority":3,"due":"YYYY-MM-DD HH:MM 或留空","todoSummary":"一句话写清要做和期望结果（≤60字）","acceptance":"怎么算做完（≤40字，可留空）","progressNote":"【进展】或【完成】说明"}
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
			return dec, engine, nil
		}
	}

	// Deterministic safe fallback so explicit @me / direct messages aren't silently lost if LLM CLI times out.
	return fallbackDingTalkTriage(in), "内置规则兜底", err
}

func runDingTalkTriageEngine(ctx context.Context, cfg domain.AppSettings, stations []domain.StationProbe, pref, prompt string) (string, string, error) {
	var claudePath, codexPath, agyPath string
	for _, st := range stations {
		if !st.Ready || strings.TrimSpace(st.EffectivePath) == "" {
			continue
		}
		switch st.ID {
		case domain.StationClaude:
			claudePath = st.EffectivePath
		case domain.StationAgy:
			agyPath = st.EffectivePath
		}
	}
	if p, err := exec.LookPath("codex"); err == nil && p != "" {
		codexPath = p
	}

	runClaude := func() (string, string, error) {
		if claudePath == "" {
			return "", "", errors.New("Claude Code 未就绪")
		}
		if !allowBackgroundCLICall() {
			return "", "", errors.New("后台自动调用频控已触发（保护账号安全），转规则兜底")
		}
		cCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cCtx, claudePath, "-p", "--output-format", "text", "--tools", "")
		cmd.Stdin = strings.NewReader(prompt)
		sysutil.ConfigureCmdLifecycle(cmd)
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) == "" {
			return "", "", fmt.Errorf("Claude Code 调用失败: %w", err)
		}
		return string(out), "Claude Code", nil
	}
	runCodex := func() (string, string, error) {
		if codexPath == "" {
			return "", "", errors.New("Codex CLI 未就绪")
		}
		if !allowBackgroundCLICall() {
			return "", "", errors.New("后台自动调用频控已触发（保护账号安全），转规则兜底")
		}
		cCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cCtx, codexPath, "exec", "--skip-git-repo-check", "-")
		cmd.Stdin = strings.NewReader(prompt)
		sysutil.ConfigureCmdLifecycle(cmd)
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) == "" {
			return "", "", fmt.Errorf("Codex CLI 调用失败: %w", err)
		}
		return string(out), "Codex CLI", nil
	}
	runAgy := func() (string, string, error) {
		if agyPath == "" {
			return "", "", errors.New("Antigravity CLI 未就绪")
		}
		if !allowBackgroundCLICall() {
			return "", "", errors.New("后台自动调用频控已触发（保护账号安全），转规则兜底")
		}
		cCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		out, err := runOfficialAgyPrompt(cCtx, agyPath, prompt)
		if err != nil || strings.TrimSpace(out) == "" {
			return "", "", fmt.Errorf("Antigravity CLI 调用失败: %w", err)
		}
		return out, "Antigravity", nil
	}
	runAPI := func() (string, string, error) {
		if strings.TrimSpace(cfg.PolishBaseURL) == "" || strings.TrimSpace(cfg.PolishAPIKey) == "" {
			return "", "", errors.New("未配置自定义 API")
		}
		out, model, err := callOpenAICompatPolish(ctx, cfg, prompt)
		if err != nil {
			return "", "", err
		}
		return out, "API (" + model + ")", nil
	}

	switch pref {
	case "claude":
		return runClaude()
	case "codex":
		return runCodex()
	case "agy":
		return runAgy()
	case "api":
		return runAPI()
	}

	// Auto order: prefer user's explicit API key for automated background triage first (zero subscription CLI load),
	// then fall back to official local CLIs (Claude Code -> Codex CLI -> Antigravity) with rate-limit protection.
	for _, fn := range []func() (string, string, error){runAPI, runClaude, runCodex, runAgy} {
		if out, eng, err := fn(); err == nil && strings.TrimSpace(out) != "" {
			return out, eng, nil
		}
	}
	return "", "", errors.New("本机暂无可用的智能体工位")
}

func parseDingTalkTriageJSON(raw string) (DingTalkTriageDecision, error) {
	cleaned := cleanPolishedOutput(raw)
	blob := extractJSONBlob([]byte(cleaned))
	if idx := bytes.LastIndexByte(blob, '}'); idx >= 0 {
		blob = blob[:idx+1]
	}
	var dec DingTalkTriageDecision
	if err := json.Unmarshal(blob, &dec); err != nil {
		return DingTalkTriageDecision{}, err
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
	clean := strings.TrimSpace(dtAtMentionStripRe.ReplaceAllString(in.Meta.Text, ""))
	if clean == "" {
		clean = "查看钉钉附件或图片消息"
	}
	if in.EventKind == "self-reply" {
		if len(in.ExistingTasks) > 0 {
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
		return DingTalkTriageDecision{Action: "skip", Reason: "本人回复无关联未完成待办"}
	}
	if in.EventKind == "group" {
		if len(in.ExistingTasks) > 0 {
			return DingTalkTriageDecision{
				Action:       "progress",
				TargetTaskID: in.ExistingTasks[0].ID,
				Reason:       "活跃待办群新动态",
				ProgressNote: fmt.Sprintf("【进展】%s：%s", fallbackStr(in.Meta.Sender, "群成员"), truncate(clean, 100)),
			}
		}
		return DingTalkTriageDecision{Action: "skip", Reason: "群消息且智能体离线，保守跳过"}
	}
	// Explicit at-me or direct message: create structured task safely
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

// FormatDingTalkTaskBody formats a clean, standardized 3-section DingTalk task body with anchor metadata.
func FormatDingTalkTaskBody(meta DingTalkEventMeta, dec DingTalkTriageDecision) string {
	ch := fallbackStr(meta.ConvName, "单聊")
	tm := meta.CreatedAt
	if rs := []rune(tm); len(rs) >= 16 {
		tm = string(rs[5:16])
	} else if tm == "" {
		tm = time.Now().Local().Format("01-02 15:04")
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("钉钉 · %s\n", ch))
	b.WriteString(fmt.Sprintf("%s · %s\n\n", fallbackStr(meta.Sender, "同事"), tm))
	b.WriteString("要做\n")
	b.WriteString(fallbackStr(strings.TrimSpace(dec.TodoSummary), truncate(meta.Text, 80)) + "\n")
	if strings.TrimSpace(dec.Acceptance) != "" {
		b.WriteString("验收：" + strings.TrimSpace(dec.Acceptance) + "\n")
	}
	b.WriteString("\n原话\n")
	b.WriteString(truncate(strings.TrimSpace(meta.Text), 240))
	if meta.CID != "" && meta.MsgID != "" {
		b.WriteString(fmt.Sprintf("\n\ndingtalk:%s:%s", meta.CID, meta.MsgID))
	}
	return b.String()
}
