package sources

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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

	// Shared HTTP client for OpenAI-compatible chat completions: clones http.DefaultTransport
	// (preserving ProxyFromEnvironment, 30s DialContext, 10s TLSHandshakeTimeout) while bounding
	// response-header stalls and idle keep-alive sockets. Client.Timeout stays 0 so valid long
	// streaming/reasoning requests honor caller ctx cancellation/deadlines.
	openAICompatHTTPClient = func() *http.Client {
		var tr *http.Transport
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			tr = base.Clone()
		} else {
			tr = &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				DialContext: (&net.Dialer{
					Timeout:   30 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout: 10 * time.Second,
			}
		}
		tr.ResponseHeaderTimeout = 90 * time.Second
		tr.IdleConnTimeout = 30 * time.Second
		return &http.Client{Transport: tr}
	}()
)

// DingTalkGroupCandidate represents a group returned by `dws chat +chat-search`.
type DingTalkGroupCandidate struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MemberCount int    `json:"memberCount,omitempty"`
}

// FindDWSBinary locates the DingTalk Workspace CLI (dws / dws.exe) across Windows, macOS, and Linux.
func FindDWSBinary(customPath string) string {
	return sysutil.FindDWSBinary(customPath)
}

// GetCachedDWSStatus returns the latest cached DWS status immediately without spawning dws.exe.
// The second return value reports whether the cache is still fresh; stale callers can refresh asynchronously.
func GetCachedDWSStatus(cfg domain.AppSettings) (domain.DWSStatus, bool) {
	wantPath := strings.TrimSpace(cfg.DWSPath)
	dwsProbeMu.Lock()
	ttl := dwsProbeTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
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

// ProbeDWSCached returns a cached DWS probe result (5m for healthy results, 45s for transient errors) to avoid spawning dws.exe repeatedly.
func ProbeDWSCached(ctx context.Context, cfg domain.AppSettings) domain.DWSStatus {
	dwsProbeMu.Lock()
	ttl := dwsProbeTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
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

func parseDWSAuthStatusJSON(bin string, raw []byte) (domain.DWSStatus, bool) {
	st := domain.DWSStatus{Path: bin}
	var obj map[string]any
	if json.Unmarshal(extractJSONBlob(raw), &obj) != nil || len(obj) == 0 {
		return st, false
	}
	if vc, ok := obj["version_check"].(map[string]any); ok {
		cur := strAny(vc["current"])
		if cur != "" && !strings.HasPrefix(strings.ToLower(cur), "v") {
			cur = "v" + cur
		}
		st.Version = cur
		latest := strAny(vc["latest"])
		if latest != "" && !strings.HasPrefix(strings.ToLower(latest), "v") {
			latest = "v" + latest
		}
		st.LatestVersion = latest
		st.UpdateAvailable = strings.EqualFold(strAny(vc["status"]), "update_available") && latest != "" && !strings.EqualFold(latest, cur)
	}
	auth, hasAuth := obj["authenticated"].(bool)
	tokValid, _ := obj["token_valid"].(bool)
	refreshValid, _ := obj["refresh_token_valid"].(bool)
	if !hasAuth {
		return st, false
	}
	st.Authenticated = auth
	st.CorpName = strAny(obj["corp_name"], obj["corpName"])
	st.UserName = strAny(obj["user_name"], obj["userName"], obj["nick"])
	st.UserID = strAny(obj["user_id"], obj["userId"])
	// dws access_token expires every ~2h and auto-refreshes transparently whenever refresh_token_valid is true!
	if auth && (tokValid || refreshValid) {
		st.Ready = true
		st.NeedsAuth = false
	} else if auth {
		st.NeedsAuth = true
		st.Reason = "dws 登录令牌已过期，请先运行 dws auth login"
	} else {
		st.NeedsAuth = true
		st.Reason = "dws 尚未登录钉钉账号（发送时将自动复制回复并打开钉钉）"
	}
	return st, true
}

// EffectiveDingTalkSelfAliases merges user-configured self aliases with the authenticated DingTalk user's
// real display name reported by `dws auth status` so self-reply detection works out of the box cross-platform.
func EffectiveDingTalkSelfAliases(cfg domain.AppSettings, dwsSt domain.DWSStatus) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return
		}
		key := strings.ToLower(s)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, s)
	}
	for _, a := range cfg.DingTalkSelfAliases {
		add(a)
	}
	if dwsSt.UserName != "" {
		add(dwsSt.UserName)
	}
	return out
}

func preserveOrMarkTransientDWS(bin, cfgPath, reason string) domain.DWSStatus {
	wantPath := strings.TrimSpace(cfgPath)
	dwsProbeMu.Lock()
	prev := dwsProbeStatus
	hadPrev := !dwsProbeAt.IsZero() && dwsProbePath == wantPath
	dwsProbeMu.Unlock()

	// If dws was already confirmed Ready and the binary is still on disk, a single timeout / transient error
	// MUST NOT kick the user to a false "钉钉尚未扫码授权" popup! Keep Ready=true and retry quietly in 45s.
	if hadPrev && prev.Ready && bin != "" {
		if _, err := os.Stat(bin); err == nil {
			prev.Path = bin
			prev.Checking = false
			prev.NeedsAuth = false
			prev.TransientError = false
			storeDWSProbeCache(prev, cfgPath, 45*time.Second)
			return prev
		}
	}
	st := domain.DWSStatus{
		Path:           bin,
		Ready:          false,
		NeedsAuth:      false,
		TransientError: true,
		Reason:         reason,
	}
	storeDWSProbeCache(st, cfgPath, 20*time.Second)
	return st
}

// ProbeDWS checks whether `dws` is installed and authenticated for direct DingTalk messaging.
func ProbeDWS(ctx context.Context, cfg domain.AppSettings) domain.DWSStatus {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		st := domain.DWSStatus{
			Ready:     false,
			NeedsAuth: true,
			Reason:    "未检测到本机 dws CLI（发送时将自动复制回复并打开钉钉）",
		}
		storeDWSProbeCache(st, cfg.DWSPath, 60*time.Second)
		return st
	}
	// `dws auth status` routinely takes 4-6s even when idle; give it an 18s budget so load spikes don't trigger false timeouts.
	pCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()

	raw, err := sysutil.RunHiddenCombinedOutput(pCtx, bin, []string{"auth", "status", "-f", "json"}, "", nil)
	if err != nil && len(raw) == 0 {
		reason := "dws 状态检查超时，稍后自动重试"
		if pCtx.Err() != context.DeadlineExceeded {
			reason = "dws 状态检查暂时失败：" + err.Error()
		}
		return preserveOrMarkTransientDWS(bin, cfg.DWSPath, reason)
	}
	st, ok := parseDWSAuthStatusJSON(bin, raw)
	if !ok {
		return preserveOrMarkTransientDWS(bin, cfg.DWSPath, "dws 状态响应暂时无法解析，稍后自动重试")
	}
	ttl := 5 * time.Minute
	if !st.Ready {
		ttl = 60 * time.Second
	}
	storeDWSProbeCache(st, cfg.DWSPath, ttl)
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

const dtMetaCacheMaxEntries = 256

func pruneDTGroupMembersLocked(now time.Time) {
	if len(dtGroupMembersMap) <= dtMetaCacheMaxEntries {
		return
	}
	for k, ent := range dtGroupMembersMap {
		if now.Sub(ent.FetchedAt) >= 3*time.Minute {
			delete(dtGroupMembersMap, k)
		}
	}
	for len(dtGroupMembersMap) > dtMetaCacheMaxEntries {
		var oldestKey string
		var oldestAt time.Time
		for k, ent := range dtGroupMembersMap {
			if oldestKey == "" || ent.FetchedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = ent.FetchedAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(dtGroupMembersMap, oldestKey)
	}
}

func pruneDTConvInfoLocked(now time.Time) {
	if len(dtConvInfoMap) <= dtMetaCacheMaxEntries {
		return
	}
	for k, ent := range dtConvInfoMap {
		if now.Sub(ent.FetchedAt) >= 30*time.Minute {
			delete(dtConvInfoMap, k)
		}
	}
	for len(dtConvInfoMap) > dtMetaCacheMaxEntries {
		var oldestKey string
		var oldestAt time.Time
		for k, ent := range dtConvInfoMap {
			if oldestKey == "" || ent.FetchedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = ent.FetchedAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(dtConvInfoMap, oldestKey)
	}
}

func pruneDTMsgBriefLocked(now time.Time) {
	if len(dtMsgBriefMap) <= dtMetaCacheMaxEntries {
		return
	}
	for k, ent := range dtMsgBriefMap {
		if now.Sub(ent.FetchedAt) >= 30*time.Minute {
			delete(dtMsgBriefMap, k)
		}
	}
	for len(dtMsgBriefMap) > dtMetaCacheMaxEntries {
		var oldestKey string
		var oldestAt time.Time
		for k, ent := range dtMsgBriefMap {
			if oldestKey == "" || ent.FetchedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = ent.FetchedAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(dtMsgBriefMap, oldestKey)
	}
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
	raw, err := sysutil.RunHiddenCombinedOutput(sCtx, bin, []string{"chat", "+chat-list", "--types", "group", "--page-size", "100", "--sort", "active_time", "-f", "json"}, "", nil)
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
	raw, err := sysutil.RunHiddenCombinedOutput(sCtx, bin, args, "", nil)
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
	nowCache := time.Now()
	dtGroupMembersMap[cacheKey] = dtGroupMembersEntry{
		Members:   append([]domain.DingTalkPersonOption(nil), out...),
		FetchedAt: nowCache,
	}
	pruneDTGroupMembersLocked(nowCache)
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
	raw, err := sysutil.RunHiddenCombinedOutput(cCtx, bin, []string{"chat", "+conversation-info", "--group", cid, "-f", "json"}, "", nil)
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
	nowConv := time.Now()
	dtConvInfoMap[cid] = dtConvInfoEntry{Title: title, SingleChat: singleChat, FetchedAt: nowConv}
	pruneDTConvInfoLocked(nowConv)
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
	raw, err := sysutil.RunHiddenCombinedOutput(cCtx, bin, []string{"chat", "+messages-mget", "--msg-ids", msgID, "--no-reactions", "--no-threads", "-f", "json"}, "", nil)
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
	nowMsg := time.Now()
	dtMsgBriefMap[msgID] = dtMsgBriefEntry{
		ConvID: convID, SenderID: senderID, SenderName: senderName, Text: text, FetchedAt: nowMsg,
	}
	pruneDTMsgBriefLocked(nowMsg)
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
		out.RefText = truncate(strings.TrimSpace(mText), 4000)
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
	// Check cached directory groups first to avoid spawning `dws chat +chat-list` on every keystroke;
	// fall back to live `+chat-list` only when the directory cache is cold or stale.
	var baseGroups []domain.DingTalkGroupOption
	dtDirMu.Lock()
	if !dtDirCacheAt.IsZero() && dtDirCacheBin == bin && time.Since(dtDirCacheAt) < 5*time.Minute && len(dtDirCache.Groups) > 0 {
		baseGroups = append([]domain.DingTalkGroupOption(nil), dtDirCache.Groups...)
	}
	dtDirMu.Unlock()
	if len(baseGroups) == 0 {
		if groups, err := ListDingTalkGroups(ctx, cfg); err == nil {
			baseGroups = groups
		}
	}
	if len(baseGroups) > 0 {
		qLow := strings.ToLower(q)
		for _, g := range baseGroups {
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
	raw, err := sysutil.RunHiddenCombinedOutput(sCtx, bin, []string{"chat", "+chat-search", "--query", q, "--limit", "15", "-f", "json"}, "", nil)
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

var (
	reDTReplyMdHeading    = regexp.MustCompile(`(?m)^#{1,6}\s+\S`)
	reDTReplyMdBold       = regexp.MustCompile(`\*\*[^*\n]+\*\*|__[^_\n]+__`)
	reDTReplyMdCodeInline = regexp.MustCompile("`[^`\n]+`")
	reDTReplyMdLink       = regexp.MustCompile(`\[[^\]]+\]\(https?://[^)\s]+\)`)
	reDTReplyMdQuote      = regexp.MustCompile(`(?m)^>\s+\S`)
	reDTReplyMdBullet     = regexp.MustCompile(`(?m)^[-*]\s+\S`)
)

func looksLikeMarkdown(s string) bool {
	if s == "" {
		return false
	}
	if strings.Contains(s, "```") {
		return true
	}
	return reDTReplyMdHeading.MatchString(s) ||
		reDTReplyMdBold.MatchString(s) ||
		reDTReplyMdCodeInline.MatchString(s) ||
		reDTReplyMdLink.MatchString(s) ||
		reDTReplyMdQuote.MatchString(s) ||
		reDTReplyMdBullet.MatchString(s)
}

// IsDingTalkImageFile reports whether a filename or MIME type should be sent as an inline raster image in DingTalk.
// SVG files are treated as regular file attachments because DingTalk's markdown image uploader expects raster formats.
func IsDingTalkImageFile(name, mimeType string) bool {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if strings.HasPrefix(mt, "image/") {
		return !strings.Contains(mt, "svg")
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp":
		return true
	default:
		return false
	}
}

func sanitizeDWSFileName(raw string, fallbackBase string) string {
	base := strings.TrimSpace(filepath.Base(strings.ReplaceAll(raw, "\\", "/")))
	if base == "" || base == "." || base == ".." {
		base = fallbackBase
	}
	var b strings.Builder
	for _, r := range base {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\r', '\n', '\t':
			b.WriteRune('_')
		default:
			if r >= 0x20 {
				b.WriteRune(r)
			}
		}
	}
	out := strings.Trim(strings.TrimSpace(b.String()), ".")
	if out == "" {
		out = fallbackBase
	}
	return out
}

func needsMarkdownImagePathCopy(base string) bool {
	return strings.ContainsAny(base, " \t()[]<>\"'`#?&%")
}

func allowDingTalkRefFallback(req domain.DingTalkReplyRequest) bool {
	return strings.TrimSpace(req.Target) == "" || (req.Quote && strings.TrimSpace(req.RefMsgID) != "")
}

func resolveMissingDingTalkTargetID(req *domain.DingTalkReplyRequest) {
	if req == nil || strings.TrimSpace(req.TargetID) != "" {
		return
	}
	target := strings.TrimSpace(req.Target)
	allowRefFallback := allowDingTalkRefFallback(*req)
	if strings.EqualFold(req.TargetMode, "dm") {
		if target != "" {
			dtDirMu.Lock()
			cachedPeople := append([]domain.DingTalkPersonOption(nil), dtDirCache.People...)
			dtDirMu.Unlock()
			if p := matchPersonByName(cachedPeople, target); p != nil {
				req.TargetID = p.OpenDingTalkID
			}
		}
		refSenderID := strings.TrimSpace(req.RefSenderID)
		if req.TargetID == "" && allowRefFallback && refSenderID != "" && !strings.HasPrefix(refSenderID, "cid") {
			req.TargetID = refSenderID
		}
		return
	}
	if target != "" {
		dtDirMu.Lock()
		cachedGroups := append([]domain.DingTalkGroupOption(nil), dtDirCache.Groups...)
		dtDirMu.Unlock()
		for _, g := range cachedGroups {
			if strings.EqualFold(strings.TrimSpace(g.Name), target) {
				req.TargetID = g.ID
				break
			}
		}
	}
	refConvID := strings.TrimSpace(req.RefConvID)
	if req.TargetID == "" && allowRefFallback && strings.HasPrefix(refConvID, "cid") {
		req.TargetID = refConvID
	}
}

// BuildDWSAttachmentArgs builds the `dws chat +messages-send` arguments for sending a single local image or file
// relative to the command's working directory (`./<relFileName>`).
func BuildDWSAttachmentArgs(req domain.DingTalkReplyRequest, relFileName string, isImage bool) ([]string, string, error) {
	cleanBase := strings.TrimSpace(relFileName)
	if cleanBase == "" || cleanBase == "." || cleanBase == ".." || strings.ContainsAny(cleanBase, `/\`) {
		return nil, "", errors.New("附件文件名不合法")
	}
	aiTagFlag := "--ai-tag=false"
	if req.AITag {
		aiTagFlag = "--ai-tag=true"
	}
	target := strings.TrimSpace(req.Target)
	targetID := strings.TrimSpace(req.TargetID)
	refConvID := strings.TrimSpace(req.RefConvID)
	refSenderID := strings.TrimSpace(req.RefSenderID)
	isDM := strings.EqualFold(req.TargetMode, "dm")
	allowRefFallback := allowDingTalkRefFallback(req)

	args := []string{"chat", "+messages-send", "--as", "user"}
	if isDM {
		dmID := targetID
		if dmID == "" || strings.HasPrefix(dmID, "cid") {
			if allowRefFallback && refSenderID != "" && !strings.HasPrefix(refSenderID, "cid") {
				dmID = refSenderID
			}
		}
		if dmID == "" || strings.HasPrefix(dmID, "cid") {
			return nil, "", errors.New("单聊发送文件/图片需先从人员列表选择对方（缺少 openDingTalkId）")
		}
		args = append(args, "--open-dingtalk-id", dmID)
	} else {
		groupCID := ""
		switch {
		case strings.HasPrefix(targetID, "cid"):
			groupCID = targetID
		case strings.HasPrefix(target, "cid"):
			groupCID = target
		case allowRefFallback && strings.HasPrefix(refConvID, "cid"):
			groupCID = refConvID
		}
		if groupCID != "" {
			args = append(args, "--group", groupCID)
		} else if target != "" {
			args = append(args, "--chat-query", target)
		} else {
			return nil, "", errors.New("请指定回复目标（群聊或单聊人员）")
		}
	}

	relArg := "./" + cleanBase
	if isImage {
		alt := strings.TrimSuffix(cleanBase, filepath.Ext(cleanBase))
		alt = strings.NewReplacer("[", "", "]", "", "\r", "", "\n", "").Replace(strings.TrimSpace(alt))
		if alt == "" {
			alt = "image"
		}
		args = append(args, "--markdown", fmt.Sprintf("![%s](%s)", alt, relArg), aiTagFlag, "-f", "json", "--yes")
		if isDM {
			return args, "dws_dm_image", nil
		}
		return args, "dws_group_image", nil
	}

	args = append(args, "--msg-type", "file", "--file", relArg, aiTagFlag, "-f", "json", "--yes")
	if isDM {
		return args, "dws_dm_file", nil
	}
	return args, "dws_group_file", nil
}

type preparedDTAttachment struct {
	DisplayName string
	WorkDir     string
	RelFileName string
	IsImage     bool
}

const (
	maxDingTalkReplyAttachments      = 10
	maxDingTalkReplyAttachmentBytes  = 50 * 1024 * 1024
)

func prepareDingTalkAttachments(atts []domain.DingTalkReplyAttachment) ([]preparedDTAttachment, func(), error) {
	if len(atts) == 0 {
		return nil, func() {}, nil
	}
	if len(atts) > maxDingTalkReplyAttachments {
		return nil, func() {}, fmt.Errorf("单次最多发送 %d 个文件或图片", maxDingTalkReplyAttachments)
	}
	var tmpDir string
	usedNames := map[string]int{}
	ensureTmpDir := func() (string, error) {
		if tmpDir != "" {
			return tmpDir, nil
		}
		dir, err := os.MkdirTemp("", "starhelm-dt-att-*")
		if err != nil {
			return "", fmt.Errorf("创建临时附件目录失败：%w", err)
		}
		tmpDir = dir
		return tmpDir, nil
	}
	cleanup := func() {
		if tmpDir != "" {
			_ = os.RemoveAll(tmpDir)
		}
	}
	uniqueName := func(base string) string {
		low := strings.ToLower(base)
		cnt := usedNames[low]
		usedNames[low] = cnt + 1
		if cnt == 0 {
			return base
		}
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		return fmt.Sprintf("%s_%d%s", stem, cnt+1, ext)
	}

	out := make([]preparedDTAttachment, 0, len(atts))
	for i, att := range atts {
		dispName := strings.TrimSpace(att.Name)
		localPath := strings.TrimSpace(att.Path)
		rawB64 := strings.TrimSpace(att.DataBase64)
		if localPath == "" && rawB64 == "" {
			cleanup()
			return nil, func() {}, fmt.Errorf("第 %d 个附件缺少本地路径或文件内容", i+1)
		}

		if localPath != "" {
			fi, err := os.Stat(localPath)
			if err != nil || fi.IsDir() {
				cleanup()
				return nil, func() {}, fmt.Errorf("附件不存在或不可读取：%s", fallbackStr(dispName, filepath.Base(localPath)))
			}
			if fi.Size() > maxDingTalkReplyAttachmentBytes {
				cleanup()
				return nil, func() {}, fmt.Errorf("附件超过 50MB 上限：%s", fallbackStr(dispName, filepath.Base(localPath)))
			}
			base := filepath.Base(localPath)
			if dispName == "" {
				dispName = base
			}
			isImg := att.IsImage || IsDingTalkImageFile(dispName, att.MimeType) || IsDingTalkImageFile(base, att.MimeType)
			if isImg && needsMarkdownImagePathCopy(base) {
				dir, err := ensureTmpDir()
				if err != nil {
					cleanup()
					return nil, func() {}, err
				}
				ext := strings.ToLower(filepath.Ext(base))
				if ext == "" {
					ext = ".png"
				}
				safeBase := uniqueName(fmt.Sprintf("img_%d%s", i+1, ext))
				dst := filepath.Join(dir, safeBase)
				data, err := os.ReadFile(localPath)
				if err != nil {
					cleanup()
					return nil, func() {}, fmt.Errorf("读取图片失败：%s", dispName)
				}
				if err := os.WriteFile(dst, data, 0o600); err != nil {
					cleanup()
					return nil, func() {}, fmt.Errorf("暂存图片失败：%w", err)
				}
				out = append(out, preparedDTAttachment{
					DisplayName: dispName,
					WorkDir:     dir,
					RelFileName: safeBase,
					IsImage:     true,
				})
				continue
			}
			out = append(out, preparedDTAttachment{
				DisplayName: dispName,
				WorkDir:     filepath.Dir(localPath),
				RelFileName: base,
				IsImage:     isImg,
			})
			continue
		}

		// Decode base64 bytes (strip optional data URL prefix)
		if idx := strings.Index(rawB64, ","); strings.HasPrefix(rawB64, "data:") && idx > 0 {
			rawB64 = rawB64[idx+1:]
		}
		if int64(len(rawB64))*3/4 > maxDingTalkReplyAttachmentBytes+1024 {
			cleanup()
			return nil, func() {}, fmt.Errorf("附件超过 50MB 上限：%s", fallbackStr(dispName, fmt.Sprintf("附件%d", i+1)))
		}
		data, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			data, err = base64.RawStdEncoding.DecodeString(rawB64)
		}
		if err != nil {
			cleanup()
			return nil, func() {}, fmt.Errorf("解析附件数据失败：%s", fallbackStr(dispName, fmt.Sprintf("附件%d", i+1)))
		}
		if int64(len(data)) > maxDingTalkReplyAttachmentBytes {
			cleanup()
			return nil, func() {}, fmt.Errorf("附件超过 50MB 上限：%s", fallbackStr(dispName, fmt.Sprintf("附件%d", i+1)))
		}
		dir, err := ensureTmpDir()
		if err != nil {
			cleanup()
			return nil, func() {}, err
		}
		isImg := att.IsImage || IsDingTalkImageFile(dispName, att.MimeType)
		defaultExt := ""
		if isImg && filepath.Ext(dispName) == "" {
			switch strings.ToLower(strings.TrimSpace(att.MimeType)) {
			case "image/jpeg", "image/jpg":
				defaultExt = ".jpg"
			case "image/webp":
				defaultExt = ".webp"
			case "image/gif":
				defaultExt = ".gif"
			default:
				defaultExt = ".png"
			}
		}
		fallbackName := fmt.Sprintf("attachment_%d%s", i+1, defaultExt)
		if dispName == "" {
			dispName = fallbackName
		}
		safeBase := sanitizeDWSFileName(dispName, fallbackName)
		if defaultExt != "" && filepath.Ext(safeBase) == "" {
			safeBase += defaultExt
		}
		if isImg && needsMarkdownImagePathCopy(safeBase) {
			ext := filepath.Ext(safeBase)
			if ext == "" {
				ext = ".png"
			}
			safeBase = fmt.Sprintf("img_%d%s", i+1, ext)
		}
		safeBase = uniqueName(safeBase)
		dst := filepath.Join(dir, safeBase)
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			cleanup()
			return nil, func() {}, fmt.Errorf("写入临时附件失败：%w", err)
		}
		out = append(out, preparedDTAttachment{
			DisplayName: dispName,
			WorkDir:     dir,
			RelFileName: safeBase,
			IsImage:     isImg,
		})
	}
	return out, cleanup, nil
}

func inspectDWSJSONResult(raw []byte) (sentMsgID string, errMsg string) {
	var obj map[string]any
	if json.Unmarshal(extractJSONBlob(raw), &obj) != nil {
		return "", ""
	}
	if errObj, ok := obj["error"].(map[string]any); ok {
		msg := strAny(errObj["message"], errObj["hint"], errObj["reason"])
		if msg != "" {
			return "", "dws 提示：" + msg
		}
	} else if errStr, ok := obj["error"].(string); ok && strings.TrimSpace(errStr) != "" {
		return "", "dws 提示：" + strings.TrimSpace(errStr)
	}
	if okVal, exists := obj["ok"].(bool); exists && !okVal {
		msg := strAny(obj["message"], obj["error"], obj["hint"], obj["reason"])
		return "", "dws 返回未成功：" + fallbackStr(msg, "请稍后重试")
	}
	if okVal, exists := obj["success"].(bool); exists && !okVal {
		msg := strAny(obj["message"], obj["error"])
		return "", "dws 返回未成功：" + fallbackStr(msg, "请稍后重试")
	}
	sentMsgID = strAny(obj["openMessageId"], obj["messageId"], obj["msgId"], obj["processQueryKey"])
	if sentMsgID == "" {
		for _, subKey := range []string{"data", "result"} {
			if sub, ok := obj[subKey].(map[string]any); ok {
				if id := strAny(sub["openMessageId"], sub["messageId"], sub["msgId"], sub["processQueryKey"]); id != "" {
					sentMsgID = id
					break
				}
			}
		}
	}
	return sentMsgID, ""
}

// BuildDWSReplyArgs constructs exact CLI arguments for `dws chat +messages-reply` (native quote + @mention),
// `dws chat +messages-send` (group @mention, Markdown, or direct openDingTalkId DM), `+send-to-group`, or `+dm`.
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
	isMD := looksLikeMarkdown(content)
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
	// Note: `+messages-reply --as user` renders plain text only, so strip Markdown markers cleanly when present.
	if req.Quote && refMsgID != "" {
		plainContent := content
		if isMD {
			if stripped := StripMarkdownForDingTalk(content); stripped != "" {
				plainContent = stripped
			}
		}
		if isDM {
			args := []string{"chat", "+messages-reply", "--message-id", refMsgID}
			dmID := targetID
			if dmID == "" {
				dmID = strings.TrimSpace(req.RefSenderID)
			}
			if dmID != "" && !strings.HasPrefix(dmID, "cid") {
				args = append(args, "--open-dingtalk-id", dmID)
			}
			args = append(args, "--content", plainContent, aiTagFlag, "-f", "json", "--yes")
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
			args = append(args, "--content", plainContent, aiTagFlag, "-f", "json", "--yes")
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
			bodyFlag := "--text"
			if isMD {
				bodyFlag = "--markdown"
			}
			return []string{
				"chat", "+messages-send", "--as", "user",
				"--open-dingtalk-id", targetID,
				bodyFlag, content, aiTagFlag, "-f", "json", "--yes",
			}, "dws_dm", nil
		}
		plainContent := content
		if isMD {
			if stripped := StripMarkdownForDingTalk(content); stripped != "" {
				plainContent = stripped
			}
		}
		return []string{"chat", "+dm", "--to", target, "--content", plainContent, aiTagFlag, "-f", "json", "--yes"}, "dws_dm", nil
	}

	// 3. Group message with @mentions, Markdown, or explicit openConversationId (`+messages-send` renders real blue `@` mentions and native Markdown)
	if len(atIDs) > 0 || req.AtAll || strings.HasPrefix(targetID, "cid") || isMD {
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
		bodyFlag := "--text"
		if isMD {
			bodyFlag = "--markdown"
		}
		args = append(args, bodyFlag, textWithAt, aiTagFlag, "-f", "json", "--yes")
		method := "dws_group"
		if req.Quote && refMsgID != "" && (len(atIDs) > 0 || req.AtAll) {
			method = "dws_group_at_send"
		}
		return args, method, nil
	}

	return []string{"chat", "+send-to-group", "--group", target, "--content", content, aiTagFlag, "-f", "json", "--yes"}, "dws_group", nil
}

// SendDingTalkReply delivers a user-confirmed DingTalk reply (text, files/images, or both) via `dws`,
// or falls back to copying text + launching DingTalk when text-only and `dws` is unavailable.
func SendDingTalkReply(ctx context.Context, cfg domain.AppSettings, req domain.DingTalkReplyRequest, copyAndOpen func(text string) error) (domain.DingTalkReplyResult, error) {
	req.Content = strings.TrimSpace(req.Content)
	req.Target = strings.TrimSpace(req.Target)
	req.TargetID = strings.TrimSpace(req.TargetID)
	hasAttachments := len(req.Attachments) > 0
	if req.Content == "" && !hasAttachments {
		return domain.DingTalkReplyResult{}, errors.New("回复内容和附件不能同时为空")
	}

	fallback := func(reason string) (domain.DingTalkReplyResult, error) {
		if req.Content == "" {
			return domain.DingTalkReplyResult{}, fmt.Errorf("发送文件/图片需要本机 dws 通道就绪：%s", reason)
		}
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
		attNotice := ""
		if hasAttachments {
			attNotice = fmt.Sprintf("；另有 %d 个文件/图片请在钉钉手动发送", len(req.Attachments))
		}
		if copyAndOpen == nil {
			return domain.DingTalkReplyResult{
				Sent:          false,
				Method:        "fallback_clipboard",
				Target:        req.Target,
				ClipboardText: clipText,
				Message:       fmt.Sprintf("钉钉直发暂不可用（%s），请复制或转发内容发送至 %s%s", reason, targetHint, attNotice),
			}, nil
		}
		pasteShortcut := "Ctrl+V"
		if runtime.GOOS == "darwin" {
			pasteShortcut = "Cmd+V"
		}
		return domain.DingTalkReplyResult{
			Sent:          false,
			Method:        "fallback_clipboard",
			Target:        req.Target,
			ClipboardText: clipText,
			Message:       fmt.Sprintf("已复制回复内容并打开钉钉，请定位 %s 后直接 %s 发送（%s）%s", targetHint, pasteShortcut, reason, attNotice),
		}, nil
	}

	st := ProbeDWSCached(ctx, cfg)
	if !st.Ready {
		return fallback(fallbackStr(st.Reason, "dws 通道未就绪"))
	}

	// Best-effort resolve missing TargetID from cached DingTalk directory or original message context
	// so DM avoids PAT-blocked contact search and group replies/attachments target the exact openConversationId.
	resolveMissingDingTalkTargetID(&req)

	preparedAtts, cleanupAtts, prepErr := prepareDingTalkAttachments(req.Attachments)
	if prepErr != nil {
		return domain.DingTalkReplyResult{}, prepErr
	}
	defer cleanupAtts()

	var (
		method     string
		sentMsgID  string
		rawText    string
		textSent   bool
	)
	if req.Content != "" {
		args, m, err := BuildDWSReplyArgs(req)
		if err != nil {
			return fallback(err.Error())
		}
		method = m
		sCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		raw, execErr := sysutil.RunHiddenCombinedOutput(sCtx, st.Path, args, "", nil)
		cancel()
		rawText = strings.TrimSpace(string(raw))
		if execErr != nil {
			errHint := parseDWSErrorHint(rawText, execErr)
			return fallback("dws 直发未完成：" + errHint)
		}
		id, jsonErr := inspectDWSJSONResult(raw)
		if jsonErr != "" {
			return fallback(jsonErr)
		}
		sentMsgID = id
		textSent = true
	}

	sentAttCount := 0
	var attErrors []string
	for _, pa := range preparedAtts {
		attArgs, attMethod, argErr := BuildDWSAttachmentArgs(req, pa.RelFileName, pa.IsImage)
		if argErr != nil {
			attErrors = append(attErrors, fmt.Sprintf("%s：%s", pa.DisplayName, argErr.Error()))
			continue
		}
		if method == "" {
			method = attMethod
		}
		aCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		aRaw, aErr := sysutil.RunHiddenCombinedOutput(aCtx, st.Path, attArgs, pa.WorkDir, nil)
		cancel()
		aRawText := strings.TrimSpace(string(aRaw))
		if rawText == "" {
			rawText = aRawText
		}
		if aErr != nil {
			attErrors = append(attErrors, fmt.Sprintf("%s：%s", pa.DisplayName, parseDWSErrorHint(aRawText, aErr)))
			continue
		}
		aMsgID, aJSONErr := inspectDWSJSONResult(aRaw)
		if aJSONErr != "" {
			attErrors = append(attErrors, fmt.Sprintf("%s：%s", pa.DisplayName, aJSONErr))
			continue
		}
		if sentMsgID == "" {
			sentMsgID = aMsgID
		}
		sentAttCount++
	}

	if !textSent && sentAttCount == 0 {
		if len(attErrors) > 0 {
			return domain.DingTalkReplyResult{}, errors.New("附件发送失败：" + strings.Join(attErrors, "；"))
		}
		return domain.DingTalkReplyResult{}, errors.New("未发送任何内容或附件")
	}

	targetDisp := firstNonEmptyStr(req.Target, req.TargetID)
	isDM := strings.EqualFold(req.TargetMode, "dm")
	var msg string
	if !textSent {
		chatLabel := "钉钉群聊"
		if isDM {
			chatLabel = "钉钉单聊"
		}
		msg = fmt.Sprintf("已通过 dws 发送 %d 个文件/图片到%s「%s」", sentAttCount, chatLabel, targetDisp)
	} else {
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
		if !isDM && (req.AtAll || len(req.Mentions) > 0) {
			atTxt := strings.TrimSpace(formatClipboardMentionPrefix(req.Mentions, req.AtAll))
			if atTxt != "" {
				msg += "（" + atTxt + "）"
			}
		}
		if sentAttCount > 0 {
			msg += fmt.Sprintf("，并附发 %d 个文件/图片", sentAttCount)
		}
	}
	if len(attErrors) > 0 {
		msg += fmt.Sprintf("（%d 个附件发送失败：%s）", len(attErrors), strings.Join(attErrors, "；"))
	}

	return domain.DingTalkReplyResult{
		Sent:             true,
		Method:           method,
		Target:           targetDisp,
		Message:          msg,
		MessageID:        sentMsgID,
		SentAttachments:  sentAttCount,
		AttachmentErrors: attErrors,
		Raw:              truncate(rawText, 600),
	}, nil
}

// StyleLabelFor returns the human-readable Chinese label and prompt guidance for each DingTalk reply style.
func StyleLabelFor(style string) (label string, guide string) {
	switch strings.ToLower(strings.TrimSpace(style)) {
	case "my_voice":
		return "我的口吻", "严格模仿「我本人」平时在钉钉跟同事沟通的真实口吻、句式长短、标点节奏与常用表达，自然得像我亲手打字，不要像 AI 助手或官方客服模板。"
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
// PolishDingTalkReply runs multi-style AI reply polishing via any configured StarHelm station
// (per-request choice, PolishAgentStation, DingTalkAgentStation, Custom Agents, built-in CLIs, or legacy API).
func PolishDingTalkReply(ctx context.Context, cfg domain.AppSettings, task *domain.Task, req domain.PolishReplyRequest, stations []domain.StationProbe) (domain.PolishReplyResult, error) {
	styleLabel, styleGuide := StyleLabelFor(req.Style)
	prompt := buildPolishPrompt(task, req, styleLabel, styleGuide)

	pref := strings.TrimSpace(req.Engine)
	if pref == "" {
		pref = strings.TrimSpace(cfg.PolishAgentStation)
	}
	if pref == "" {
		pref = strings.TrimSpace(cfg.DingTalkAgentStation)
	}

	sysPrompt := "你是简洁专业的中文职场钉钉回复助手，只输出可直接发送到钉钉的纯文本回复正文，严禁使用任何 Markdown 语法。"
	temp := 0.4
	if strings.EqualFold(strings.TrimSpace(req.Style), "my_voice") {
		sysPrompt = "请完全代入用户本人的真实钉钉沟通口吻代拟回复，保持与用户历史发言一致的语气、节奏、长短和习惯用词；只输出可直接发送到钉钉的纯文本正文，严禁使用任何 Markdown 语法，不要出现 AI 腔或客套模板。"
		temp = 0.45
	}

	reply, engine, err := RunUnifiedHelperAI(ctx, cfg, stations, HelperAIOptions{
		PreferredEngine:  pref,
		SystemPrompt:     sysPrompt,
		UserPrompt:       prompt,
		Temperature:      temp,
		Timeout:          50 * time.Second,
		BackgroundBudget: false,
	})
	if err == nil && strings.TrimSpace(reply) != "" {
		return domain.PolishReplyResult{
			Reply:      cleanPolishedOutput(reply),
			Engine:     engine,
			StyleLabel: styleLabel,
		}, nil
	}

	errDetail := ""
	if err != nil {
		errDetail = err.Error()
	}
	// Offline deterministic fallback
	return domain.PolishReplyResult{
		Reply:       localFallbackPolish(task, req),
		Engine:      "本地规则模板（未连到 AI 引擎）",
		StyleLabel:  styleLabel,
		Fallback:    true,
		ErrorDetail: errDetail,
	}, nil
}

func CloseCommentStyleLabelFor(style string) (string, string) {
	switch strings.ToLower(strings.TrimSpace(style)) {
	case "bugfix":
		return "缺陷修复说明", "说明问题根因、修复方案和验证结果，简洁明确，便于测试快速复测确认。"
	case "qa_handoff":
		return "提测 / 待验证说明", "重点交代已部署环境、核心验证路径及关注边界，方便测试同学直接开展验收。"
	case "detailed":
		return "详细排查与交付", "条理清晰地列出处理内容、涉及模块、验证情况与注意事项，专业详实但不冗长。"
	case "custom":
		return "自定义生成", "严格按照用户补充要求生成任务完结/流转评论。"
	default:
		return "简明结论", "一到三句直接给出最终处理结论与当前状态，干脆利落，适合云效/滴答直接回填。"
	}
}

func stripLegacyAutoCompletionPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	wasLegacyStub := false
	if strings.HasPrefix(s, "【完成】") {
		if idx := strings.Index(s, "依据："); idx > 0 && idx < 40 {
			s = strings.TrimSpace(s[idx+len("依据："):])
			wasLegacyStub = true
		}
	}
	// Discard truncated stubs like "已全部处理完毕并核验确认：" or broken list index "1"
	if strings.HasSuffix(s, "：") || strings.HasSuffix(s, ":") || (wasLegacyStub && len([]rune(s)) <= 2) {
		return ""
	}
	return s
}

// GenerateCloseComment drafts or polishes a completion/transition comment for closeTaskModal using the unified Helper AI chain.
func GenerateCloseComment(ctx context.Context, cfg domain.AppSettings, task *domain.Task, req domain.GenerateCloseCommentRequest, stations []domain.StationProbe) (domain.GenerateCloseCommentResult, error) {
	styleLabel, styleGuide := CloseCommentStyleLabelFor(req.Style)
	cleanDraft := stripLegacyAutoCompletionPrefix(req.Draft)
	var b strings.Builder
	b.WriteString("请以当前处理人（「我」）直接跟产品、测试或同事同步进展的口吻，根据任务上下文与处理结果，起草一条可直接发到云效/任务评论里的中文正文。\n")
	b.WriteString("写作要求：\n")
	b.WriteString("1. 自然、简明、清晰，说人话；只写对方关心的结论、已做的处理/环境状态，以及需要配合确认的事。\n")
	b.WriteString("2. 严禁输出「【完成】MM-DD HH:mm 依据：」这类机器模板，严禁堆砌文件路径、内部记录 ID、原始时间戳或排查流水账。\n")
	b.WriteString("3. 只输出最终评论正文，不要加引号、不要写“好的/以下是评论”等前后缀，避免花哨 Markdown（可用简明 1. 2. 分点）。\n\n")
	b.WriteString("【评论风格】" + styleLabel + "：" + styleGuide + "\n")
	if strings.TrimSpace(req.CustomPrompt) != "" {
		b.WriteString("【用户补充要求】" + strings.TrimSpace(req.CustomPrompt) + "\n")
	}
	if task != nil {
		b.WriteString("\n【任务上下文】\n")
		b.WriteString("- 标题：" + task.Title + "\n")
		if task.SourceStatus != "" {
			b.WriteString("- 当前来源状态：" + task.SourceStatus + "\n")
		}
		if len(task.Subtasks) > 0 {
			b.WriteString("- 批处理子项：\n")
			selSet := map[string]bool{}
			for _, id := range req.SubtaskIDs {
				selSet[strings.TrimSpace(id)] = true
			}
			selectedTotal := 0
			for _, sub := range task.Subtasks {
				if len(selSet) == 0 || selSet[sub.TaskID] {
					selectedTotal++
				}
			}
			included := 0
			for _, sub := range task.Subtasks {
				if len(selSet) > 0 && !selSet[sub.TaskID] {
					continue
				}
				if included >= 12 {
					b.WriteString(fmt.Sprintf("  ... 等共 %d 项\n", selectedTotal))
					break
				}
				included++
				b.WriteString(fmt.Sprintf("  %d. %s\n", included, sub.Title))
			}
		}
		if task.Description != "" {
			b.WriteString("- 任务描述：" + truncate(task.Description, 480) + "\n")
		}
		if task.Summary != "" {
			b.WriteString("- 智能体交付摘要：" + truncate(task.Summary, 680) + "\n")
		}
		if task.VerifyResult != "" {
			b.WriteString("- 验证结果：" + truncate(task.VerifyResult, 300) + "\n")
		}
		if len(task.Files) > 0 {
			names := make([]string, 0, min(len(task.Files), 6))
			for _, f := range task.Files {
				if len(names) >= 6 {
					break
				}
				names = append(names, f.Path)
			}
			b.WriteString("- 涉及文件：" + strings.Join(names, ", ") + "\n")
		}
	}
	if cleanDraft != "" {
		b.WriteString("\n【用户已有备注草稿（请在此基础上润色完善）】\n" + cleanDraft + "\n")
	} else {
		b.WriteString("\n【用户草稿】未提供草稿，请结合上述任务上下文与交付摘要直接以我的口吻起草一条自然简明的完结/流转评论。\n")
	}

	pref := strings.TrimSpace(req.Engine)
	if pref == "" {
		pref = strings.TrimSpace(cfg.PolishAgentStation)
	}
	if pref == "" {
		pref = strings.TrimSpace(cfg.DingTalkAgentStation)
	}

	reply, engine, err := RunUnifiedHelperAI(ctx, cfg, stations, HelperAIOptions{
		PreferredEngine:  pref,
		SystemPrompt:     "请以研发处理人本人的自然口吻，直接输出可直接提交到云效或任务平台的简明纯文本中文评论正文，不要套用【完成】/依据模板。",
		UserPrompt:       b.String(),
		Temperature:      0.35,
		Timeout:          50 * time.Second,
		BackgroundBudget: false,
	})
	if err == nil && strings.TrimSpace(reply) != "" {
		return domain.GenerateCloseCommentResult{
			Comment:    cleanPolishedOutput(reply),
			Engine:     engine,
			StyleLabel: styleLabel,
		}, nil
	}

	errDetail := ""
	if err != nil {
		errDetail = err.Error()
	}
	fallback := cleanDraft
	if fallback == "" && task != nil {
		if s := strings.TrimSpace(task.Summary); s != "" {
			fallback = truncate(cleanPolishedOutput(s), 260)
		} else {
			fallback = fmt.Sprintf("「%s」已处理完成，麻烦复测确认下。", task.Title)
		}
	}
	return domain.GenerateCloseCommentResult{
		Comment:     fallback,
		Engine:      "本地规则模板（未连到 AI 引擎）",
		StyleLabel:  styleLabel,
		Fallback:    true,
		ErrorDetail: errDetail,
	}, nil
}

func buildPolishPrompt(task *domain.Task, req domain.PolishReplyRequest, styleLabel, styleGuide string) string {
	var b strings.Builder
	b.WriteString("你是钉钉工作消息润色助手。请根据以下任务上下文和草稿，直接输出一条可直接发送到钉钉的最终中文回复正文。\n")
	b.WriteString("要求：只输出最终回复正文，不要加引号、不要写“好的/以下是润色结果”等前后缀。\n")
	b.WriteString("格式要求：必须输出纯文本，严禁使用任何 Markdown 语法（不要出现 # 标题、** 加粗、` 反引号、``` 代码块、--- 分隔线、表格或 [文字](链接) 语法）；如需分点请用 1. / 2. 或 •。\n\n")
	b.WriteString("【润色风格】" + styleLabel + "：" + styleGuide + "\n")
	if strings.EqualFold(strings.TrimSpace(req.Style), "my_voice") {
		if vb := FormatDingTalkVoicePromptBlock(req.VoiceProfile); vb != "" {
			b.WriteString(vb)
		} else {
			b.WriteString("【提示】暂未采集到足够的历史发言样本，请用自然、平实、像真人打字的中文日常职场口吻改写，去客套、去 AI 味。\n")
		}
	}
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
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", model, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey := strings.TrimSpace(cfg.PolishAPIKey); apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}

	// Honor caller ctx deadline/cancellation directly so NoTimeout split runs are not cut off at 45s/50s,
	// while openAICompatHTTPClient's ResponseHeaderTimeout bounds hung upstreams.
	resp, err := openAICompatHTTPClient.Do(httpReq)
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
	case "my_voice":
		return core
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
