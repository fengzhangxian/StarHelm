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
	"regexp"
	"sort"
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
		Path:     bin,
		Ready:    false,
		Checking: true,
		Reason:   "正在检测本机 dws 登录状态…",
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

type dtConvInfoEntry struct {
	Title      string
	SingleChat bool
	FetchedAt  time.Time
}

type dtMsgBriefEntry struct {
	ConvID     string
	SenderID   string
	SenderName string
	Text       string
	FetchedAt  time.Time
}

type dtGroupMembersEntry struct {
	Members   []domain.DingTalkPersonOption
	FetchedAt time.Time
}

var (
	dtDirMu           sync.Mutex
	dtDirCache        domain.DingTalkDirectory
	dtDirCacheAt      time.Time
	dtDirCacheBin     string
	dtGroupMembersMap = map[string]dtGroupMembersEntry{}
	dtConvInfoMap     = map[string]dtConvInfoEntry{}
	dtMsgBriefMap     = map[string]dtMsgBriefEntry{}
)

// ParseDingTalkAnchor extracts (openConversationId, openMessageId) from "dingtalk:<cid>:<msgId>".
func ParseDingTalkAnchor(raw string) (cid string, msgID string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	idx := strings.Index(s, "dingtalk:")
	if idx < 0 {
		return "", ""
	}
	rest := s[idx+len("dingtalk:"):]
	if sp := strings.IndexAny(rest, " \t\r\n)]\"'，。"); sp >= 0 {
		rest = rest[:sp]
	}
	parts := strings.SplitN(rest, ":", 2)
	cid = strings.TrimSpace(parts[0])
	if len(parts) == 2 {
		msgID = strings.TrimSpace(parts[1])
		// Legacy synthetic unix-second fallback IDs (all digits) are not real DingTalk openMessageIds
		if msgID != "" && isAllDigits(msgID) {
			msgID = ""
		}
	}
	return cid, msgID
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func formatDingTalkPersonDisplay(name, nick string) string {
	name = strings.TrimSpace(name)
	nick = strings.TrimSpace(nick)
	if name == "" {
		return nick
	}
	if nick == "" || strings.EqualFold(name, nick) || strings.Contains(name, nick) {
		return name
	}
	if strings.Contains(nick, name) {
		return nick
	}
	return fmt.Sprintf("%s (%s)", name, nick)
}

// ListDingTalkGroups lists the user's DingTalk group chats sorted by recent activity via `dws chat +chat-list`.
func ListDingTalkGroups(ctx context.Context, cfg domain.AppSettings) ([]domain.DingTalkGroupOption, error) {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return nil, errors.New("未检测到 dws CLI")
	}
	sCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(sCtx, bin, "chat", "+chat-list", "--types", "group", "--page-size", "100", "--sort", "active_time", "-f", "json")
	sysutil.ConfigureCmdLifecycle(cmd)
	raw, err := cmd.CombinedOutput()
	if err != nil && len(raw) == 0 {
		return nil, fmt.Errorf("获取钉钉群列表失败: %w", err)
	}
	objs := decodeJSONObjects(string(extractJSONBlob(raw)), "chats", "items", "conversations", "groups", "data", "result")
	var out []domain.DingTalkGroupOption
	seen := map[string]bool{}
	for _, m := range objs {
		id := strAny(m["openConversationId"], m["open_conversation_id"], m["conversationId"], m["id"])
		name := strAny(m["name"], m["title"], m["groupName"])
		if id == "" || name == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, domain.DingTalkGroupOption{
			ID:          id,
			Name:        name,
			MemberCount: intAny(m["memberCount"]),
			LastMsgAt:   strAny(m["lastMsgCreateAt"], m["lastActiveAt"]),
		})
	}
	// Keep normal work groups ahead of system notice pseudo-groups like "工作通知:..."
	sort.SliceStable(out, func(i, j int) bool {
		ni := strings.HasPrefix(out[i].Name, "工作通知:")
		nj := strings.HasPrefix(out[j].Name, "工作通知:")
		if ni != nj {
			return !ni
		}
		return false
	})
	return out, nil
}

// ListDingTalkGroupMembers lists real user members (with openDingTalkId) of a DingTalk group via `dws chat +chat-members-list`.
func ListDingTalkGroupMembers(ctx context.Context, cfg domain.AppSettings, groupID, groupName string) ([]domain.DingTalkPersonOption, error) {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return nil, errors.New("未检测到 dws CLI")
	}
	groupID = strings.TrimSpace(groupID)
	groupName = strings.TrimSpace(groupName)
	if groupID == "" && groupName == "" {
		return nil, nil
	}
	cacheKey := groupID
	if cacheKey == "" {
		cacheKey = "name:" + groupName
	}
	dtDirMu.Lock()
	if ent, ok := dtGroupMembersMap[cacheKey]; ok && time.Since(ent.FetchedAt) < 3*time.Minute {
		res := append([]domain.DingTalkPersonOption(nil), ent.Members...)
		dtDirMu.Unlock()
		return res, nil
	}
	dtDirMu.Unlock()

	args := []string{"chat", "+chat-members-list", "--member-types", "user", "--single-page", "-f", "json"}
	if groupID != "" {
		args = append(args, "--conversation-id", groupID)
	} else {
		args = append(args, "--group", groupName)
	}
	sCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(sCtx, bin, args...)
	sysutil.ConfigureCmdLifecycle(cmd)
	raw, err := cmd.CombinedOutput()
	if err != nil && len(raw) == 0 {
		return nil, fmt.Errorf("获取群成员失败: %w", err)
	}
	objs := decodeJSONObjects(string(extractJSONBlob(raw)), "users", "members", "items", "data", "result")
	var out []domain.DingTalkPersonOption
	seen := map[string]bool{}
	for _, m := range objs {
		oid := strAny(m["openDingtalkId"], m["openDingTalkId"], m["open_dingtalk_id"], m["senderId"])
		if oid == "" || seen[oid] {
			continue
		}
		seen[oid] = true
		empName := strAny(m["memberEmpName"], m["name"])
		nick := strAny(m["memberNick"], m["nick"], m["memberGroupNick"])
		name := empName
		if name == "" {
			name = nick
		}
		out = append(out, domain.DingTalkPersonOption{
			OpenDingTalkID: oid,
			Name:           name,
			Nick:           nick,
			DisplayName:    formatDingTalkPersonDisplay(name, nick),
			Role:           strAny(m["role"], m["memberRoleDesc"]),
			GroupName:      groupName,
		})
	}
	dtDirMu.Lock()
	dtGroupMembersMap[cacheKey] = dtGroupMembersEntry{
		Members:   append([]domain.DingTalkPersonOption(nil), out...),
		FetchedAt: time.Now(),
	}
	dtDirMu.Unlock()
	return out, nil
}

// ListDingTalkDirectory returns selectable groups and a PAT-safe colleague directory (aggregated from joined groups).
func ListDingTalkDirectory(ctx context.Context, cfg domain.AppSettings, refresh bool) (domain.DingTalkDirectory, error) {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return domain.DingTalkDirectory{}, errors.New("未检测到 dws CLI")
	}
	if !refresh {
		dtDirMu.Lock()
		if !dtDirCacheAt.IsZero() && dtDirCacheBin == bin && time.Since(dtDirCacheAt) < 5*time.Minute && len(dtDirCache.Groups) > 0 {
			dir := domain.DingTalkDirectory{
				Groups: append([]domain.DingTalkGroupOption(nil), dtDirCache.Groups...),
				People: append([]domain.DingTalkPersonOption(nil), dtDirCache.People...),
			}
			dtDirMu.Unlock()
			return dir, nil
		}
		dtDirMu.Unlock()
	}

	groups, err := ListDingTalkGroups(ctx, cfg)
	if err != nil {
		return domain.DingTalkDirectory{}, err
	}

	// Pick up to 4 candidate groups (top recently active + largest non-system groups) to build a rich PAT-safe colleague list.
	var pick []domain.DingTalkGroupOption
	pickedID := map[string]bool{}
	for _, g := range groups {
		if strings.HasPrefix(g.Name, "工作通知:") {
			continue
		}
		if len(pick) < 2 {
			pick = append(pick, g)
			pickedID[g.ID] = true
		}
	}
	bySize := append([]domain.DingTalkGroupOption(nil), groups...)
	sort.SliceStable(bySize, func(i, j int) bool { return bySize[i].MemberCount > bySize[j].MemberCount })
	for _, g := range bySize {
		if strings.HasPrefix(g.Name, "工作通知:") || pickedID[g.ID] {
			continue
		}
		if len(pick) < 4 {
			pick = append(pick, g)
			pickedID[g.ID] = true
		}
	}

	type grpRes struct {
		members []domain.DingTalkPersonOption
	}
	results := make([]grpRes, len(pick))
	var wg sync.WaitGroup
	for i, g := range pick {
		wg.Add(1)
		go func(idx int, grp domain.DingTalkGroupOption) {
			defer wg.Done()
			mCtx, mCancel := context.WithTimeout(ctx, 7*time.Second)
			defer mCancel()
			mems, _ := ListDingTalkGroupMembers(mCtx, cfg, grp.ID, grp.Name)
			results[idx] = grpRes{members: mems}
		}(i, g)
	}
	wg.Wait()

	var people []domain.DingTalkPersonOption
	seenPeople := map[string]bool{}
	for _, r := range results {
		for _, p := range r.members {
			if p.OpenDingTalkID == "" || seenPeople[p.OpenDingTalkID] {
				continue
			}
			seenPeople[p.OpenDingTalkID] = true
			people = append(people, p)
		}
	}

	dir := domain.DingTalkDirectory{Groups: groups, People: people}
	dtDirMu.Lock()
	dtDirCache = domain.DingTalkDirectory{
		Groups: append([]domain.DingTalkGroupOption(nil), groups...),
		People: append([]domain.DingTalkPersonOption(nil), people...),
	}
	dtDirCacheAt = time.Now()
	dtDirCacheBin = bin
	dtDirMu.Unlock()
	return dir, nil
}

func fetchDingTalkConversationInfo(ctx context.Context, bin, cid string) (title string, singleChat bool, ok bool) {
	cid = strings.TrimSpace(cid)
	if bin == "" || cid == "" {
		return "", false, false
	}
	dtDirMu.Lock()
	if ent, hit := dtConvInfoMap[cid]; hit && time.Since(ent.FetchedAt) < 30*time.Minute {
		dtDirMu.Unlock()
		return ent.Title, ent.SingleChat, true
	}
	dtDirMu.Unlock()

	cCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cCtx, bin, "chat", "+conversation-info", "--group", cid, "-f", "json")
	sysutil.ConfigureCmdLifecycle(cmd)
	raw, err := cmd.CombinedOutput()
	if err != nil && len(raw) == 0 {
		return "", false, false
	}
	var obj map[string]any
	if json.Unmarshal(extractJSONBlob(raw), &obj) != nil {
		return "", false, false
	}
	var ci map[string]any
	if res, okRes := obj["result"].(map[string]any); okRes {
		if m, okM := res["conversationInfo"].(map[string]any); okM {
			ci = m
		}
	}
	if ci == nil {
		if m, okM := obj["conversationInfo"].(map[string]any); okM {
			ci = m
		}
	}
	if ci == nil {
		return "", false, false
	}
	title = strAny(ci["title"], ci["name"])
	singleChat, _ = ci["singleChat"].(bool)
	dtDirMu.Lock()
	dtConvInfoMap[cid] = dtConvInfoEntry{Title: title, SingleChat: singleChat, FetchedAt: time.Now()}
	dtDirMu.Unlock()
	return title, singleChat, true
}

func fetchDingTalkMessageBrief(ctx context.Context, bin, msgID string) (convID, senderID, senderName, text string, ok bool) {
	msgID = strings.TrimSpace(msgID)
	if bin == "" || msgID == "" {
		return "", "", "", "", false
	}
	dtDirMu.Lock()
	if ent, hit := dtMsgBriefMap[msgID]; hit && time.Since(ent.FetchedAt) < 30*time.Minute {
		dtDirMu.Unlock()
		return ent.ConvID, ent.SenderID, ent.SenderName, ent.Text, true
	}
	dtDirMu.Unlock()

	cCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cCtx, bin, "chat", "+messages-mget", "--msg-ids", msgID, "--no-reactions", "--no-threads", "-f", "json")
	sysutil.ConfigureCmdLifecycle(cmd)
	raw, err := cmd.CombinedOutput()
	if err != nil && len(raw) == 0 {
		return "", "", "", "", false
	}
	objs := decodeJSONObjects(string(extractJSONBlob(raw)), "messages", "items", "data", "result")
	if len(objs) == 0 {
		return "", "", "", "", false
	}
	m := objs[0]
	convID = strAny(m["conversationId"], m["openConversationId"])
	senderID = strAny(m["senderId"], m["senderOpenDingTalkId"], m["openDingtalkId"])
	senderName = strAny(m["sender"], m["senderName"], m["senderNick"])
	text = strAny(m["text"], m["content"])
	if convID == "" && senderID == "" && text == "" {
		return "", "", "", "", false
	}
	dtDirMu.Lock()
	dtMsgBriefMap[msgID] = dtMsgBriefEntry{
		ConvID: convID, SenderID: senderID, SenderName: senderName, Text: text, FetchedAt: time.Now(),
	}
	dtDirMu.Unlock()
	return convID, senderID, senderName, text, true
}

func matchPersonByName(people []domain.DingTalkPersonOption, rawName string) *domain.DingTalkPersonOption {
	q := strings.TrimSpace(rawName)
	if q == "" || len(people) == 0 {
		return nil
	}
	// Strip parenthetical alias like "冯彰显(黄芥子)" into base + inner tokens
	qLow := strings.ToLower(q)
	var toks []string
	toks = append(toks, qLow)
	if idx := strings.IndexAny(q, "(（"); idx > 0 {
		base := strings.TrimSpace(q[:idx])
		inner := strings.Trim(strings.TrimSpace(q[idx+1:]), ")）")
		if base != "" {
			toks = append(toks, strings.ToLower(base))
		}
		if inner != "" {
			toks = append(toks, strings.ToLower(inner))
		}
	}
	for i := range people {
		p := people[i]
		nLow := strings.ToLower(strings.TrimSpace(p.Name))
		kLow := strings.ToLower(strings.TrimSpace(p.Nick))
		dLow := strings.ToLower(strings.TrimSpace(p.DisplayName))
		for _, tok := range toks {
			if tok != "" && (tok == nLow || tok == kLow || tok == dLow) {
				cp := p
				return &cp
			}
		}
	}
	return nil
}

// ResolveDingTalkReplyContext inspects a task and resolves exact DingTalk conversation type (group/dm),
// original message quote details, sender openDingTalkId, default @requester, and group members.
func ResolveDingTalkReplyContext(ctx context.Context, cfg domain.AppSettings, task *domain.Task) (domain.DingTalkReplyContext, error) {
	if task == nil {
		return domain.DingTalkReplyContext{SourceMode: "none", TargetMode: "group"}, nil
	}
	out := domain.DingTalkReplyContext{
		TaskID:        task.ID,
		SourceMode:    "none",
		TargetMode:    "group",
		RefSenderID:   strings.TrimSpace(task.DingTalkSenderID),
		RefSenderName: strings.TrimSpace(task.SourceRequester),
	}

	cid, msgID := ParseDingTalkAnchor(task.DingTalkAnchor)
	if cid == "" {
		cid, msgID = ParseDingTalkAnchor(task.ExternalID)
	}
	if cid == "" {
		cid, msgID = ParseDingTalkAnchor(task.Description)
	}
	out.RefConvID = cid
	out.RefMsgID = msgID

	isDingTalkOrigin := task.Source == domain.SourceDingTalkDida || cid != "" || msgID != ""
	if !isDingTalkOrigin {
		return out, nil
	}

	bin := FindDWSBinary(cfg.DWSPath)
	var (
		convTitle  string
		singleChat bool
		hasConv    bool
		mConvID    string
		mSenderID  string
		mSenderNm  string
		mText      string
		hasMsg     bool
	)
	if bin != "" && (cid != "" || msgID != "") {
		var wg sync.WaitGroup
		if cid != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				convTitle, singleChat, hasConv = fetchDingTalkConversationInfo(ctx, bin, cid)
			}()
		}
		if msgID != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				mConvID, mSenderID, mSenderNm, mText, hasMsg = fetchDingTalkMessageBrief(ctx, bin, msgID)
			}()
		}
		wg.Wait()
	}

	if hasMsg {
		if cid == "" && mConvID != "" {
			cid = mConvID
			out.RefConvID = cid
			if bin != "" && !hasConv {
				convTitle, singleChat, hasConv = fetchDingTalkConversationInfo(ctx, bin, cid)
			}
		}
		if mSenderID != "" {
			out.RefSenderID = mSenderID
		}
		if mSenderNm != "" {
			out.RefSenderName = mSenderNm
		}
		out.RefText = truncate(strings.TrimSpace(mText), 180)
	}

	// Determine authoritative conversation type: DingTalk conversationInfo > persisted DingTalkConvType > heuristic.
	isDM := false
	if hasConv {
		isDM = singleChat
	} else if strings.EqualFold(task.DingTalkConvType, "dm") || strings.EqualFold(task.DingTalkConvType, "direct") {
		isDM = true
	} else if strings.EqualFold(task.DingTalkConvType, "group") {
		isDM = false
	} else {
		ch := strings.TrimSpace(task.SourceChannel)
		req := strings.TrimSpace(task.SourceRequester)
		if ch == "" || ch == "单聊" || (req != "" && strings.EqualFold(ch, req)) {
			isDM = true
		}
	}

	out.CanQuote = msgID != ""
	if isDM {
		out.SourceMode = "dm"
		out.TargetMode = "dm"
		out.TargetName = firstNonEmptyStr(out.RefSenderName, convTitle, task.SourceRequester, task.SourceChannel)
		out.TargetID = out.RefSenderID
		return out, nil
	}

	out.SourceMode = "group"
	out.TargetMode = "group"
	out.TargetName = firstNonEmptyStr(convTitle, task.SourceChannel, cid)
	out.TargetID = cid

	if bin != "" && (cid != "" || out.TargetName != "") {
		mCtx, mCancel := context.WithTimeout(ctx, 7*time.Second)
		members, _ := ListDingTalkGroupMembers(mCtx, cfg, cid, out.TargetName)
		mCancel()
		out.GroupMembers = members
	}

	// Resolve default @requester for group replies
	if out.RefSenderID != "" {
		nm := out.RefSenderName
		for _, m := range out.GroupMembers {
			if m.OpenDingTalkID == out.RefSenderID {
				nm = firstNonEmptyStr(m.DisplayName, m.Name, nm)
				break
			}
		}
		out.DefaultMention = &domain.DingTalkMention{
			OpenDingTalkID: out.RefSenderID,
			Name:           firstNonEmptyStr(nm, task.SourceRequester),
		}
	} else if matched := matchPersonByName(out.GroupMembers, firstNonEmptyStr(out.RefSenderName, task.SourceRequester)); matched != nil {
		out.RefSenderID = matched.OpenDingTalkID
		out.DefaultMention = &domain.DingTalkMention{
			OpenDingTalkID: matched.OpenDingTalkID,
			Name:           firstNonEmptyStr(matched.DisplayName, matched.Name),
		}
	}
	return out, nil
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// SearchDingTalkGroups queries cached `+chat-list` groups and `dws chat +chat-search` to help users pick a group chat.
func SearchDingTalkGroups(ctx context.Context, cfg domain.AppSettings, query string) ([]DingTalkGroupCandidate, error) {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return nil, errors.New("未检测到 dws CLI")
	}
	q := strings.TrimSpace(query)
	var out []DingTalkGroupCandidate
	seen := map[string]bool{}
	add := func(id, name string, members int) {
		if name == "" || seen[id+name] {
			return
		}
		seen[id+name] = true
		out = append(out, DingTalkGroupCandidate{ID: id, Name: name, MemberCount: members})
	}
	// Check live joined group list first (works even when query is empty)
	if groups, err := ListDingTalkGroups(ctx, cfg); err == nil {
		qLow := strings.ToLower(q)
		for _, g := range groups {
			if qLow == "" || strings.Contains(strings.ToLower(g.Name), qLow) || strings.Contains(strings.ToLower(g.ID), qLow) {
				add(g.ID, g.Name, g.MemberCount)
			}
		}
	}
	if q == "" || len(out) >= 15 {
		return out, nil
	}
	sCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(sCtx, bin, "chat", "+chat-search", "--query", q, "--limit", "15", "-f", "json")
	sysutil.ConfigureCmdLifecycle(cmd)
	raw, err := cmd.CombinedOutput()
	if err != nil && len(raw) == 0 {
		if len(out) > 0 {
			return out, nil
		}
		return nil, fmt.Errorf("搜索钉钉群聊失败: %w", err)
	}
	objs := decodeJSONObjects(string(extractJSONBlob(raw)), "chats", "items", "conversations", "groups", "data", "result")
	for _, m := range objs {
		id := strAny(m["openConversationId"], m["open_conversation_id"], m["conversationId"], m["id"])
		name := strAny(m["title"], m["name"], m["groupName"])
		add(id, name, intAny(m["memberCount"]))
	}
	return out, nil
}

func ensureMentionPlaceholders(content string, atIDs []string) string {
	if len(atIDs) == 0 {
		return content
	}
	var missing []string
	for _, id := range atIDs {
		tag := "<@" + id + ">"
		if !strings.Contains(content, tag) {
			missing = append(missing, tag)
		}
	}
	if len(missing) == 0 {
		return content
	}
	return strings.Join(missing, " ") + " " + content
}

func formatClipboardMentionPrefix(mentions []domain.DingTalkMention, atAll bool) string {
	var parts []string
	if atAll {
		parts = append(parts, "@所有人")
	}
	for _, m := range mentions {
		nm := strings.TrimSpace(m.Name)
		if nm != "" {
			parts = append(parts, "@"+nm)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ") + " "
}

// BuildDWSReplyArgs constructs exact CLI arguments for `dws chat +messages-reply` (native quote + @mention),
// `dws chat +messages-send` (group @mention or direct openDingTalkId DM), `+send-to-group`, or `+dm`.
// Only called after explicit user confirmation in the UI.
func BuildDWSReplyArgs(req domain.DingTalkReplyRequest) ([]string, string, error) {
	target := strings.TrimSpace(req.Target)
	targetID := strings.TrimSpace(req.TargetID)
	content := strings.TrimSpace(req.Content)
	refMsgID := strings.TrimSpace(req.RefMsgID)
	refConvID := strings.TrimSpace(req.RefConvID)
	if content == "" {
		return nil, "", errors.New("回复内容不能为空")
	}
	aiTagFlag := "--ai-tag=false"
	if req.AITag {
		aiTagFlag = "--ai-tag=true"
	}

	var atIDs []string
	seenAt := map[string]bool{}
	for _, m := range req.Mentions {
		id := strings.TrimSpace(m.OpenDingTalkID)
		if id != "" && !seenAt[id] {
			seenAt[id] = true
			atIDs = append(atIDs, id)
		}
	}

	isDM := strings.EqualFold(req.TargetMode, "dm")

	// 1. Native quote reply (`dws chat +messages-reply`) when enabled and source openMessageId is available.
	if req.Quote && refMsgID != "" {
		if isDM {
			args := []string{"chat", "+messages-reply", "--message-id", refMsgID}
			dmID := targetID
			if dmID == "" {
				dmID = strings.TrimSpace(req.RefSenderID)
			}
			if dmID != "" && !strings.HasPrefix(dmID, "cid") {
				args = append(args, "--open-dingtalk-id", dmID)
			}
			args = append(args, "--content", content, aiTagFlag, "-f", "json", "--yes")
			return args, "dws_dm_reply", nil
		}
		// Group quote reply:
		// Upstream dws bug (#1610, v1.0.66-v1.0.70): passing `--at-open-dingtalk-ids` or `--at-all` to
		// `+messages-reply` renders raw literal `<@openDingTalkId>` / `<@all>` text in DingTalk clients
		// without notifying members. However, `+messages-reply` WITHOUT `--at-*` natively quotes the message
		// AND automatically notifies/mentions the original quoted sender!
		// Therefore:
		// - If user only mentions the quoted sender (or nobody), use clean `+messages-reply` without `--at-*`.
		// - If user explicitly requests `@all` or extra `@member` beyond the quoted sender, fall through to
		//   `+messages-send` where DingTalk renders real blue `@` mentions and sends real notifications.
		refSenderID := strings.TrimSpace(req.RefSenderID)
		hasExtraMentions := false
		for _, id := range atIDs {
			if refSenderID == "" || id != refSenderID {
				hasExtraMentions = true
				break
			}
		}
		groupCID := targetID
		if groupCID == "" || !strings.HasPrefix(groupCID, "cid") {
			if strings.HasPrefix(refConvID, "cid") {
				groupCID = refConvID
			} else if strings.HasPrefix(target, "cid") {
				groupCID = target
			}
		}
		if !req.AtAll && !hasExtraMentions {
			args := []string{"chat", "+messages-reply", "--message-id", refMsgID}
			if groupCID != "" {
				args = append(args, "--group", groupCID)
			}
			args = append(args, "--content", content, aiTagFlag, "-f", "json", "--yes")
			return args, "dws_group_reply", nil
		}
		// Fall through to `+messages-send` for genuine group `@` mentions; ensure targetID carries groupCID.
		if !strings.HasPrefix(targetID, "cid") && strings.HasPrefix(groupCID, "cid") {
			targetID = groupCID
		}
	}

	if target == "" && targetID == "" {
		return nil, "", errors.New("请指定回复目标（群聊或单聊人员）")
	}

	// 2. Direct message (`+messages-send --open-dingtalk-id` bypasses PAT-restricted contact search; fallback to `+dm --to`)
	if isDM {
		if targetID != "" && !strings.HasPrefix(targetID, "cid") {
			return []string{
				"chat", "+messages-send", "--as", "user",
				"--open-dingtalk-id", targetID,
				"--text", content, aiTagFlag, "-f", "json", "--yes",
			}, "dws_dm", nil
		}
		return []string{"chat", "+dm", "--to", target, "--content", content, aiTagFlag, "-f", "json", "--yes"}, "dws_dm", nil
	}

	// 3. Group message with @mentions or explicit openConversationId (`+messages-send` renders real blue `@` mentions)
	if len(atIDs) > 0 || req.AtAll || strings.HasPrefix(targetID, "cid") {
		args := []string{"chat", "+messages-send", "--as", "user"}
		if strings.HasPrefix(targetID, "cid") {
			args = append(args, "--group", targetID)
		} else if strings.HasPrefix(target, "cid") {
			args = append(args, "--group", target)
		} else {
			args = append(args, "--chat-query", target)
		}
		if len(atIDs) > 0 {
			args = append(args, "--at-open-dingtalk-ids", strings.Join(atIDs, ","))
		}
		if req.AtAll {
			args = append(args, "--at-all")
		}
		textWithAt := ensureMentionPlaceholders(content, atIDs)
		args = append(args, "--text", textWithAt, aiTagFlag, "-f", "json", "--yes")
		method := "dws_group"
		if req.Quote && refMsgID != "" && (len(atIDs) > 0 || req.AtAll) {
			method = "dws_group_at_send"
		}
		return args, method, nil
	}

	return []string{"chat", "+send-to-group", "--group", target, "--content", content, aiTagFlag, "-f", "json", "--yes"}, "dws_group", nil
}

// SendDingTalkReply delivers a user-confirmed DingTalk reply via `dws`, or falls back to copying text + launching DingTalk.
func SendDingTalkReply(ctx context.Context, cfg domain.AppSettings, req domain.DingTalkReplyRequest, copyAndOpen func(text string) error) (domain.DingTalkReplyResult, error) {
	req.Content = strings.TrimSpace(req.Content)
	req.Target = strings.TrimSpace(req.Target)
	req.TargetID = strings.TrimSpace(req.TargetID)
	if req.Content == "" {
		return domain.DingTalkReplyResult{}, errors.New("回复内容不能为空")
	}

	fallback := func(reason string) (domain.DingTalkReplyResult, error) {
		clipText := req.Content
		if !strings.EqualFold(req.TargetMode, "dm") {
			if prefix := formatClipboardMentionPrefix(req.Mentions, req.AtAll); prefix != "" && !strings.HasPrefix(clipText, "@") {
				clipText = prefix + clipText
			}
		}
		if copyAndOpen != nil {
			if err := copyAndOpen(clipText); err != nil {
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

	// Best-effort resolve missing TargetID from cached DingTalk directory so DM avoids PAT-blocked contact search
	// and group @mentions resolve to exact openConversationId.
	if req.TargetID == "" && req.Target != "" {
		dtDirMu.Lock()
		cachedGroups := append([]domain.DingTalkGroupOption(nil), dtDirCache.Groups...)
		cachedPeople := append([]domain.DingTalkPersonOption(nil), dtDirCache.People...)
		dtDirMu.Unlock()
		if strings.EqualFold(req.TargetMode, "dm") {
			if p := matchPersonByName(cachedPeople, req.Target); p != nil {
				req.TargetID = p.OpenDingTalkID
			}
		} else {
			for _, g := range cachedGroups {
				if strings.EqualFold(strings.TrimSpace(g.Name), req.Target) {
					req.TargetID = g.ID
					break
				}
			}
		}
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

	targetDisp := firstNonEmptyStr(req.Target, req.TargetID)
	var msg string
	switch method {
	case "dws_group_reply":
		msg = fmt.Sprintf("已通过 dws 引用回复钉钉群聊「%s」", targetDisp)
	case "dws_group_at_send":
		msg = fmt.Sprintf("已通过 dws 在钉钉群聊「%s」直接 @发送（规避引用 @ 显示异常）", targetDisp)
	case "dws_dm_reply":
		msg = fmt.Sprintf("已通过 dws 引用回复钉钉单聊「%s」", targetDisp)
	case "dws_dm":
		msg = fmt.Sprintf("已通过 dws 发送到钉钉单聊「%s」", targetDisp)
	default:
		msg = fmt.Sprintf("已通过 dws 发送到钉钉群聊「%s」", targetDisp)
	}
	if !strings.EqualFold(req.TargetMode, "dm") && (req.AtAll || len(req.Mentions) > 0) {
		atTxt := strings.TrimSpace(formatClipboardMentionPrefix(req.Mentions, req.AtAll))
		if atTxt != "" {
			msg += "（" + atTxt + "）"
		}
	}
	return domain.DingTalkReplyResult{
		Sent:    true,
		Method:  method,
		Target:  targetDisp,
		Message: msg,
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

	var errDetails []string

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
		if err != nil {
			errDetails = append(errDetails, "自定义API: "+err.Error())
		}
	}

	// 2. Reuse locally ready Claude Code / Codex / Antigravity CLI with low effort & generous timeout
	reply, engine, err := callLocalAgentPolish(ctx, cfg, stations, prompt)
	if err == nil && strings.TrimSpace(reply) != "" {
		return domain.PolishReplyResult{
			Reply:      cleanPolishedOutput(reply),
			Engine:     engine,
			StyleLabel: styleLabel,
		}, nil
	}
	if err != nil {
		errDetails = append(errDetails, err.Error())
	}

	// 3. Offline deterministic fallback
	return domain.PolishReplyResult{
		Reply:       localFallbackPolish(task, req),
		Engine:      "本地规则模板（未连到 AI 引擎）",
		StyleLabel:  styleLabel,
		Fallback:    true,
		ErrorDetail: strings.Join(errDetails, "；"),
	}, nil
}

func buildPolishPrompt(task *domain.Task, req domain.PolishReplyRequest, styleLabel, styleGuide string) string {
	var b strings.Builder
	b.WriteString("你是钉钉工作消息润色助手。请根据以下任务上下文和草稿，直接输出一条可直接发送到钉钉的最终中文回复正文。\n")
	b.WriteString("要求：只输出最终回复正文，不要加引号、不要写“好的/以下是润色结果”等前后缀。\n")
	b.WriteString("格式要求：必须输出纯文本，严禁使用任何 Markdown 语法（不要出现 # 标题、** 加粗、` 反引号、``` 代码块、--- 分隔线、表格或 [文字](链接) 语法）；如需分点请用 1. / 2. 或 •。\n\n")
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
	return callOpenAICompatChat(ctx, cfg, "你是简洁专业的中文职场钉钉回复助手，只输出可直接发送到钉钉的纯文本回复正文，严禁使用任何 Markdown 语法。", prompt, 0.4)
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
	hCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(hCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", model, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.PolishAPIKey))

	cli := &http.Client{Timeout: 50 * time.Second}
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

func callLocalAgentPolish(ctx context.Context, cfg domain.AppSettings, stations []domain.StationProbe, prompt string) (string, string, error) {
	var claudePath, codexPath, agyPath string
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
	if p, err := exec.LookPath("codex"); err == nil && p != "" {
		codexPath = p
	}

	type polishEngine struct {
		key  string
		name string
		path string
		run  func(context.Context) (string, error)
	}
	engines := []polishEngine{
		{
			key:  "claude",
			name: "本机 Claude Code",
			path: claudePath,
			run: func(cCtx context.Context) (string, error) {
				return runClaudeHeadlessPrompt(cCtx, claudePath, prompt)
			},
		},
		{
			key:  "codex",
			name: "本机 Codex CLI",
			path: codexPath,
			run: func(cCtx context.Context) (string, error) {
				cmd := exec.CommandContext(cCtx, codexPath, "exec", "--skip-git-repo-check", "-")
				cmd.Stdin = strings.NewReader(prompt)
				sysutil.ConfigureCmdLifecycle(cmd)
				out, err := cmd.Output()
				return string(out), err
			},
		},
		{
			key:  "agy",
			name: "本机 Antigravity",
			path: agyPath,
			run: func(cCtx context.Context) (string, error) {
				return runOfficialAgyPrompt(cCtx, agyPath, prompt)
			},
		},
	}

	pref := strings.ToLower(strings.TrimSpace(cfg.DingTalkAgentStation))
	if pref != "" && pref != "api" {
		ordered := make([]polishEngine, 0, len(engines))
		for _, e := range engines {
			if e.key == pref {
				ordered = append(ordered, e)
			}
		}
		for _, e := range engines {
			if e.key != pref {
				ordered = append(ordered, e)
			}
		}
		engines = ordered
	}

	var errs []string
	for _, eng := range engines {
		if eng.path == "" {
			continue
		}
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		cCtx, cancel := context.WithTimeout(ctx, 50*time.Second)
		out, err := eng.run(cCtx)
		timedOut := cCtx.Err() == context.DeadlineExceeded
		cancel()
		if err == nil && strings.TrimSpace(out) != "" {
			return out, eng.name, nil
		}
		if timedOut {
			errs = append(errs, eng.name+" 超时(>50s)")
		} else if err != nil {
			errs = append(errs, eng.name+" 失败")
		}
	}
	if len(errs) > 0 {
		return "", "", errors.New(strings.Join(errs, "，"))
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
	core := StripMarkdownForDingTalk(draft)
	if core == "" {
		if summary != "" {
			core = StripMarkdownForDingTalk(summary)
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

var (
	dtMdRuleRe       = regexp.MustCompile(`^[-*_─━═]{3,}$`)
	dtMdFenceRe      = regexp.MustCompile("^```[A-Za-z0-9_+-]*$")
	dtMdHeadingRe    = regexp.MustCompile(`^#{1,6}\s+(.+)$`)
	dtMdMetaHeadRe   = regexp.MustCompile(`^(?:可直接发|钉钉回复|回复正文|复测通知|群内通知|纯文本)`)
	dtMdNoticeSecRe  = regexp.MustCompile(`(?m)(?:^|\n)#{1,6}\s*[^\n]*(?:可直接发(?:群|钉钉)|钉钉回复|群内回复|复测通知|群通知)[^\n]*\n+`)
	dtMdLinkRe       = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
	dtMdBoldStarRe   = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	dtMdBoldUnderRe  = regexp.MustCompile(`__([^_\n]+)__`)
	dtMdStrikeRe     = regexp.MustCompile(`~~([^~\n]+)~~`)
	dtMdInlineCodeRe = regexp.MustCompile("`([^`\n]+)`")
	dtMdBulletRe     = regexp.MustCompile(`^(\s*)[-*]\s+(\S.*)$`)
	dtMdBlankRunRe   = regexp.MustCompile(`\n{3,}`)
)

// StripMarkdownForDingTalk converts Markdown-formatted agent summaries or AI polish output into clean
// DingTalk-ready plain text (since DingTalk normal messages & quote replies do not render Markdown).
func StripMarkdownForDingTalk(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")
	if s == "" {
		return ""
	}
	if loc := dtMdNoticeSecRe.FindStringIndex(s); loc != nil {
		tail := strings.TrimSpace(s[loc[1]:])
		if len([]rune(tail)) >= 12 {
			s = tail
		}
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, rawLn := range lines {
		ln := strings.TrimRight(rawLn, " \t")
		tr := strings.TrimSpace(ln)
		if dtMdRuleRe.MatchString(tr) || dtMdFenceRe.MatchString(tr) {
			continue
		}
		if m := dtMdHeadingRe.FindStringSubmatch(tr); len(m) == 2 {
			hTxt := strings.TrimSpace(strings.NewReplacer("**", "", "__", "", "`", "").Replace(m[1]))
			if dtMdMetaHeadRe.MatchString(hTxt) {
				continue
			}
			ln = hTxt
		}
		ln = strings.TrimPrefix(ln, "> ")
		ln = dtMdLinkRe.ReplaceAllStringFunc(ln, func(seg string) string {
			m := dtMdLinkRe.FindStringSubmatch(seg)
			if len(m) != 3 {
				return seg
			}
			lbl, href := m[1], m[2]
			if strings.HasPrefix(strings.ToLower(href), "file:///") || strings.TrimSpace(lbl) == strings.TrimSpace(href) {
				return lbl
			}
			if strings.HasPrefix(strings.ToLower(href), "http://") || strings.HasPrefix(strings.ToLower(href), "https://") {
				return lbl + " (" + href + ")"
			}
			return lbl
		})
		ln = dtMdBoldStarRe.ReplaceAllString(ln, "$1")
		ln = dtMdBoldUnderRe.ReplaceAllString(ln, "$1")
		ln = dtMdStrikeRe.ReplaceAllString(ln, "$1")
		ln = dtMdInlineCodeRe.ReplaceAllString(ln, "$1")
		ln = dtMdBulletRe.ReplaceAllString(ln, "${1}• ${2}")
		out = append(out, ln)
	}
	joined := strings.Join(out, "\n")
	joined = dtMdBlankRunRe.ReplaceAllString(joined, "\n\n")
	return strings.TrimSpace(joined)
}

func cleanPolishedOutput(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```markdown")
	s = strings.TrimPrefix(s, "```text")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return StripMarkdownForDingTalk(s)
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
