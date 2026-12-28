package sources

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	"unicode"
	"unicode/utf8"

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

type dtDirInflightCall struct {
	done chan struct{}
	bin  string
	seq  uint64
	dir  domain.DingTalkDirectory
	err  error
}

var (
	dtDirMu           sync.Mutex
	dtDirCache        domain.DingTalkDirectory
	dtDirCacheAt      time.Time
	dtDirCacheBin     string
	dtDirCacheSeq     uint64
	dtDirSeqCounter   uint64
	dtDirInflight     *dtDirInflightCall
	dtKnownPeople     []domain.DingTalkPersonOption
	dtGroupMembersMap = map[string]dtGroupMembersEntry{}
	dtConvInfoMap     = map[string]dtConvInfoEntry{}
	dtMsgBriefMap     = map[string]dtMsgBriefEntry{}
)

const maxKnownDingTalkPeople = 1024

// ResetKnownDingTalkPeopleForTest clears seeded colleague contacts (for unit tests).
func ResetKnownDingTalkPeopleForTest() {
	dtDirMu.Lock()
	dtKnownPeople = nil
	dtDirMu.Unlock()
}

// SeedKnownDingTalkPeople registers known colleague (openDingTalkId + name) pairs learned from StarHelm's
// own task store so DM lookup and @mention matching work even for colleagues outside the top active groups.
func SeedKnownDingTalkPeople(people []domain.DingTalkPersonOption) {
	if len(people) == 0 {
		return
	}
	dtDirMu.Lock()
	defer dtDirMu.Unlock()
	seen := map[string]bool{}
	merged := make([]domain.DingTalkPersonOption, 0, len(people)+len(dtKnownPeople))
	add := func(p domain.DingTalkPersonOption) {
		if len(merged) >= maxKnownDingTalkPeople {
			return
		}
		oid := strings.TrimSpace(p.OpenDingTalkID)
		if oid == "" || strings.HasPrefix(oid, "cid") || seen[oid] {
			return
		}
		if strings.TrimSpace(p.Name) == "" && strings.TrimSpace(p.DisplayName) == "" {
			return
		}
		seen[oid] = true
		if strings.TrimSpace(p.DisplayName) == "" {
			p.DisplayName = formatDingTalkPersonDisplay(p.Name, p.Nick)
		}
		merged = append(merged, p)
	}
	for _, p := range people {
		add(p)
	}
	for _, p := range dtKnownPeople {
		add(p)
	}
	dtKnownPeople = merged
}

func mergeDingTalkPeopleLists(lists ...[]domain.DingTalkPersonOption) []domain.DingTalkPersonOption {
	seenID := map[string]int{}
	seenName := map[string]int{}
	var out []domain.DingTalkPersonOption
	for _, list := range lists {
		for _, p := range list {
			oid := strings.TrimSpace(p.OpenDingTalkID)
			nameKey := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(p.Name, p.DisplayName)))
			if oid == "" && nameKey == "" {
				continue
			}
			if strings.TrimSpace(p.DisplayName) == "" {
				p.DisplayName = formatDingTalkPersonDisplay(p.Name, p.Nick)
			}
			if oid != "" {
				if _, ok := seenID[oid]; ok {
					continue
				}
				// If an unresolved empty-ID placeholder already exists under the same name, upgrade it in-place!
				if nameKey != "" {
					if idx, ok := seenName[nameKey]; ok && strings.TrimSpace(out[idx].OpenDingTalkID) == "" {
						if p.GroupName == "" {
							p.GroupName = out[idx].GroupName
						}
						out[idx] = p
						seenID[oid] = idx
						continue
					}
				}
				idx := len(out)
				out = append(out, p)
				seenID[oid] = idx
				if nameKey != "" {
					if _, exists := seenName[nameKey]; !exists {
						seenName[nameKey] = idx
					}
				}
				continue
			}
			// Empty-ID entry: skip if we already have any entry (with or without ID) for this name
			if _, ok := seenName[nameKey]; ok {
				continue
			}
			idx := len(out)
			out = append(out, p)
			seenName[nameKey] = idx
		}
	}
	return out
}

// ListDingTalkSingleChats lists recent 1-on-1 DM colleagues via `dws chat +chat-list --types single`.
func ListDingTalkSingleChats(ctx context.Context, cfg domain.AppSettings) []domain.DingTalkPersonOption {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return nil
	}
	sCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := sysutil.RunHiddenCombinedOutput(sCtx, bin, []string{"chat", "+chat-list", "--types", "single", "--page-size", "60", "--sort", "active_time", "-f", "json"}, "", nil)
	if err != nil && len(raw) == 0 {
		return nil
	}
	objs := decodeJSONObjects(string(extractJSONBlob(raw)), "chats", "items", "conversations", "data", "result")
	var out []domain.DingTalkPersonOption
	for _, m := range objs {
		name := strAny(m["name"], m["title"], m["peerName"], m["nick"], m["empName"])
		oid := strAny(m["peerOpenDingtalkId"], m["peerOpenDingTalkId"], m["openDingtalkId"], m["openDingTalkId"], m["peerUserId"])
		if strings.HasPrefix(oid, "cid") {
			oid = ""
		}
		if name == "" || strings.HasPrefix(name, "工作通知:") {
			continue
		}
		out = append(out, domain.DingTalkPersonOption{
			OpenDingTalkID: oid,
			Name:           name,
			DisplayName:    name,
			GroupName:      "近期单聊",
		})
	}
	return out
}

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
// Concurrent cold calls share a single in-flight crawl to avoid spawning duplicate `dws` subprocess waves.
func ListDingTalkDirectory(ctx context.Context, cfg domain.AppSettings, refresh bool) (domain.DingTalkDirectory, error) {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return domain.DingTalkDirectory{}, errors.New("未检测到 dws CLI")
	}
	dtDirMu.Lock()
	if !refresh && !dtDirCacheAt.IsZero() && dtDirCacheBin == bin && time.Since(dtDirCacheAt) < 5*time.Minute && len(dtDirCache.Groups) > 0 {
		dir := domain.DingTalkDirectory{
			Groups: append([]domain.DingTalkGroupOption(nil), dtDirCache.Groups...),
			People: mergeDingTalkPeopleLists(dtDirCache.People, dtKnownPeople),
		}
		dtDirMu.Unlock()
		return dir, nil
	}
	if !refresh && dtDirInflight != nil && dtDirInflight.bin == bin {
		call := dtDirInflight
		dtDirMu.Unlock()
		select {
		case <-call.done:
			if call.err != nil {
				return domain.DingTalkDirectory{}, call.err
			}
			dtDirMu.Lock()
			knownSnap := append([]domain.DingTalkPersonOption(nil), dtKnownPeople...)
			dtDirMu.Unlock()
			return domain.DingTalkDirectory{
				Groups: append([]domain.DingTalkGroupOption(nil), call.dir.Groups...),
				People: mergeDingTalkPeopleLists(call.dir.People, knownSnap),
			}, nil
		case <-ctx.Done():
			return domain.DingTalkDirectory{}, ctx.Err()
		}
	}
	dtDirSeqCounter++
	call := &dtDirInflightCall{done: make(chan struct{}), bin: bin, seq: dtDirSeqCounter}
	dtDirInflight = call
	dtDirMu.Unlock()

	// Run the actual crawl under a decoupled 18s context so one short-timeout waiter (e.g. ResolveDingTalkReplyContext)
	// does not abort the shared directory refresh for the UI dropdown!
	workCtx, workCancel := context.WithTimeout(context.Background(), 18*time.Second)
	go func() {
		defer workCancel()
		defer func() {
			dtDirMu.Lock()
			if dtDirInflight == call {
				dtDirInflight = nil
			}
			dtDirMu.Unlock()
			close(call.done)
		}()

		var (
			groups  []domain.DingTalkGroupOption
			dmPeers []domain.DingTalkPersonOption
			err     error
		)
		dmCtx, dmCancel := context.WithCancel(workCtx)
		defer dmCancel()
		var topWG sync.WaitGroup
		topWG.Add(2)
		go func() {
			defer topWG.Done()
			groups, err = ListDingTalkGroups(workCtx, cfg)
			if err != nil {
				dmCancel()
			}
		}()
		go func() {
			defer topWG.Done()
			dmPeers = ListDingTalkSingleChats(dmCtx, cfg)
		}()
		topWG.Wait()
		if err != nil {
			call.err = err
			return
		}

		// Pick up to 4 candidate groups (top 2 recently active + 2 largest non-system groups) to keep cold latency fast.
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

		if refresh && len(pick) > 0 {
			dtDirMu.Lock()
			for _, grp := range pick {
				delete(dtGroupMembersMap, grp.ID)
				if grp.Name != "" {
					delete(dtGroupMembersMap, "name:"+grp.Name)
				}
			}
			dtDirMu.Unlock()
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
				mCtx, mCancel := context.WithTimeout(workCtx, 7*time.Second)
				defer mCancel()
				mems, _ := ListDingTalkGroupMembers(mCtx, cfg, grp.ID, grp.Name)
				results[idx] = grpRes{members: mems}
			}(i, g)
		}
		wg.Wait()

		var groupPeople []domain.DingTalkPersonOption
		for _, r := range results {
			groupPeople = append(groupPeople, r.members...)
		}

		dtDirMu.Lock()
		knownSnap := append([]domain.DingTalkPersonOption(nil), dtKnownPeople...)
		dtDirMu.Unlock()
		idPool := mergeDingTalkPeopleLists(groupPeople, knownSnap)
		var resolvedDM, unresolvedDM []domain.DingTalkPersonOption
		for _, dp := range dmPeers {
			if dp.OpenDingTalkID == "" {
				if m := matchPersonByName(idPool, dp.Name); m != nil && m.OpenDingTalkID != "" {
					dp.OpenDingTalkID = m.OpenDingTalkID
					if dp.Nick == "" {
						dp.Nick = m.Nick
					}
					dp.DisplayName = formatDingTalkPersonDisplay(firstNonEmptyStr(m.Name, dp.Name), firstNonEmptyStr(m.Nick, dp.Nick))
				}
			}
			if dp.OpenDingTalkID != "" {
				resolvedDM = append(resolvedDM, dp)
			} else {
				unresolvedDM = append(unresolvedDM, dp)
			}
		}

		// Place resolved ID-bearing contacts ahead of unresolved name-only DM entries so real IDs are never shadowed.
		people := mergeDingTalkPeopleLists(resolvedDM, groupPeople, knownSnap, unresolvedDM)
		dir := domain.DingTalkDirectory{Groups: groups, People: people}
		dtDirMu.Lock()
		if call.seq >= dtDirCacheSeq {
			dtDirCache = domain.DingTalkDirectory{
				Groups: append([]domain.DingTalkGroupOption(nil), groups...),
				People: append([]domain.DingTalkPersonOption(nil), people...),
			}
			dtDirCacheAt = time.Now()
			dtDirCacheBin = bin
			dtDirCacheSeq = call.seq
		}
		dtDirMu.Unlock()
		call.dir = dir
	}()

	select {
	case <-call.done:
		if call.err != nil {
			return domain.DingTalkDirectory{}, call.err
		}
		return domain.DingTalkDirectory{
			Groups: append([]domain.DingTalkGroupOption(nil), call.dir.Groups...),
			People: append([]domain.DingTalkPersonOption(nil), call.dir.People...),
		}, nil
	case <-ctx.Done():
		return domain.DingTalkDirectory{}, ctx.Err()
	}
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

func personNameTokens(raw string) []string {
	q := strings.TrimSpace(raw)
	if q == "" {
		return nil
	}
	toks := []string{strings.ToLower(q)}
	if idx := strings.IndexAny(q, "(（"); idx > 0 {
		base := strings.TrimSpace(q[:idx])
		_, sz := utf8.DecodeRuneInString(q[idx:])
		inner := strings.Trim(strings.TrimSpace(q[idx+sz:]), ")）")
		if base != "" {
			toks = append(toks, strings.ToLower(base))
		}
		if inner != "" {
			toks = append(toks, strings.ToLower(inner))
		}
	}
	return toks
}

func matchPersonByName(people []domain.DingTalkPersonOption, rawName string) *domain.DingTalkPersonOption {
	qToks := personNameTokens(rawName)
	if len(qToks) == 0 || len(people) == 0 {
		return nil
	}
	var fallback *domain.DingTalkPersonOption
	for i := range people {
		p := people[i]
		pToks := make([]string, 0, 6)
		pToks = append(pToks, personNameTokens(p.Name)...)
		if k := strings.ToLower(strings.TrimSpace(p.Nick)); k != "" {
			pToks = append(pToks, k)
		}
		pToks = append(pToks, personNameTokens(p.DisplayName)...)
		matched := false
		for _, qt := range qToks {
			for _, pt := range pToks {
				if qt != "" && qt == pt {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			continue
		}
		cp := p
		if strings.TrimSpace(cp.OpenDingTalkID) != "" {
			return &cp
		}
		if fallback == nil {
			fallback = &cp
		}
	}
	return fallback
}

// AgentReplyDraftExtraction captures the agent's latest reply draft and inferred recipient hints.
type AgentReplyDraftExtraction struct {
	Draft             string
	Source            string // reply_block | latest_turn | summary
	SourceNote        string
	Heading           string
	LatestTurn        string
	WantMode          string   // dm | group | ""
	PersonHints       []string // candidate colleague names (e.g. from "发给 @陈念鹏" or "@陈念鹏")
	GroupHints        []string // candidate group names (e.g. from "发到「OONA群」")
	Revision          string
	HadMarkdownTable  bool
	SuggestAutoPolish bool
}

var (
	reDTAnsiSeq             = regexp.MustCompile(`\x1b(?:\[[0-9;?=:]*[A-Za-z]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)
	reDTPromptLine          = regexp.MustCompile(`^[>❯]\s+\S`)
	reDTToolCallLine        = regexp.MustCompile(`^[●○◯◌◐◑◒◓✓✔✗✘▸▾▶▼└╰⎿]\s+(?:Called|Used|Using|Ran|Running|Read|Reading|Edited|Editing|Wrote|Writing|Searched|Searching|Explored|Exploring|Thought|Thinking|Listed|Checked|Created|Updated|Deleted|Agent)\b`)
	reDTDurationLine        = regexp.MustCompile(`^(?:Worked|Churned|Baked|Brewed|Cooked)\s+for\s+\d+`)
	reDTFooterChrome        = regexp.MustCompile(`(?i)^(?:how's the cli experience so far|\[1\]\s*good\s*\[2\]\s*fine|\?\s*for shortcuts|press esc again|press ctrl\+c again|double-tap esc|auto\s*·\s*gemini|plan\s*·\s*gemini|gemini\s+\w+\s*\()`)
	reDTTransientTUI        = regexp.MustCompile(`(?i)^(?:shift\+tab|esc to cancel|esc to interrupt|ctrl\+c to interrupt|allow calling this tool\?|yes,\s*allow\b|no,\s*deny\b|waiting for (?:user|approval|permission)|conversation compacted|context compacted|compacting conversation|compacting context|session resumed|model switched)|\((?:esc to interrupt|ctrl\+c to cancel)\)\s*$`)
	reDTCollapsedActions    = regexp.MustCompile(`(?i)^(?:…|\.{3})\s*(?:\d+\s+more\s+(?:actions?|tools?|steps?|items?|lines?)|\+\d+\s+(?:lines?|more|tools?|actions?))\b`)
	reDTBrailleSpinnerLine  = regexp.MustCompile("^[\u2801-\u28FF]\\s+\\S")
	reDTTipLine             = regexp.MustCompile(`(?i)^(?:[└╰⎿├│]\s*)?(?:Tip|Hint):\s+`)
	reDTAgentSpinnerStatus  = regexp.MustCompile(`(?i)^[✳✶✻✽✢●○◯◌◐◑◒◓·•]\s+(?:Thinking|Working|Running|Loading|Searching|Reading|Editing|Writing|Analyzing|Planning|Checking|Evaluating|Fetching|Calling|Compacting|Connecting|Retrying)\b[^\n]{0,64}(?:\.\.\.|…)\s*$`)
	reDTBoxRuleLine         = regexp.MustCompile(`^[─━═┄┅┈┉╌╍╭╮╰╯├┤┬┴┼_=-]{4,}\s*$`)
	reDTBarePromptLine      = regexp.MustCompile(`^[>❯›│┃|]\s*$`)
	reDTPowerlineBar        = regexp.MustCompile(`[]|(?:\b\d+(?:\.\d+)?[KM]\s*/\s*\d+(?:\.\d+)?[KM]\b.*%\))|(?:剩余\s*[│|]\s*.*重置[:：])`)
	reDTLocalMirrorLine     = regexp.MustCompile(`^\s*(?:[-*•]\s+)?(?:\*\*)?(?:笔记镜像|笔记同步副本|镜像副本|本地镜像|同步副本)(?:\*\*)?[：:]`)
	reDTIndentedDupFileLine = regexp.MustCompile(`^\s{4,}[•*-]\s+(?:正式文档|主文档|笔记镜像|镜像副本|汇报\s*PPT|演讲稿)[：:]`)
	reDTInlineMirrorParen   = regexp.MustCompile(`[（(]\s*(?:同步副本|已同步至|笔记镜像|笔记同步副本)[：:\s][^）)\n]{1,120}[）)]`)
	reDTInlineChecksumParen = regexp.MustCompile(`[（(]\s*(?:与正式文档\s*)?(?:SHA-256|双端\s*SHA-256|无乱码|UTF-8\s*无乱码)[^）)\n]{0,80}[）)]`)
	reDTLocalDocBullet      = regexp.MustCompile(`^\s*(?:[-*•]\s+)?(?:\*\*)?(?:正式文档|主文档|汇报\s*PPT|演讲稿|文档路径|本地文件|文件同步)(?:\*\*)?[：:]\s*[^\n]*(?:\.(?:md|html|docx?|xlsx?|pdf|txt)\b|完全一致|校验一致)`)
	reDTLocalGuideBullet    = regexp.MustCompile(`^\s*(?:[-*•]\s+)?详细配置与回滚步骤见[：:]\s*[^\n]*\.md\b`)
	reDTDeliveryLeadLine    = regexp.MustCompile(`(?:SHA-256|双端.*一致性校验|目录锚点|两侧副本已同步|双侧文件同步完成|两份文件完全一致)`)
	reDTHTMLBr              = regexp.MustCompile(`(?i)<br\s*/?>`)
	reDTTableSepLine        = regexp.MustCompile(`^\s*\|?(?:\s*:?-{2,}:?\s*\|)+\s*:?-{2,}:?\s*\|?\s*$`)
	reDTAgentReportCue      = regexp.MustCompile(`(?:之前版本(?:只|漏)|现已补查|已逐行通读|随时告诉我即可|随时发我即可|本轮(?:深度)?(?:审查|复查|核实)|最终复查清单|###\s*1\.)`)
	reDTHousekeepingPrompt  = regexp.MustCompile(`(?:交给星舵|交由星舵|星舵纳管|星舵管理|adopt_session|sync_desktop_session)`)
	reDTHousekeepingBody    = regexp.MustCompile(`(?:当前会话已交由星舵纳管|已交由星舵纳管|已挂载当前\s*Orca|支持在星舵桌面端/手机端直接查看)`)
	reDTReplyHeaderKw = regexp.MustCompile(`(?:可直接(?:复制)?(?:发群|发钉钉|发给|发送|回复)|建议(?:钉钉)?回复|钉钉回复(?:草稿|正文)?|群内回复|群里回复|私聊回复|单聊回复|沟通草稿|复测通知|群通知|直接发给)`)
	reDTInlineReply   = regexp.MustCompile(`^(?:[-*•]\s+)?(?:\*\*)?(?:可直接(?:复制)?(?:发群里?|发钉钉|发给[^\n：:]{1,24}|发送|回复)|建议(?:钉钉)?回复|钉钉回复(?:草稿|正文)?|群内回复|私聊回复|单聊回复|沟通草稿)(?:\*\*)?[：:]\s*(\S.*)$`)
	reDTStandaloneBld = regexp.MustCompile(`^\*\*([^*\n]{2,64})\*\*[：:]?\s*$`)
	reDTNumListLine   = regexp.MustCompile(`^\d+[.、)）]\s*`)
	reDTAtMention     = regexp.MustCompile(`(?:^|[^A-Za-z0-9._%+-])@([\p{Han}A-Za-z0-9_·-]{2,20})`)
	reDTDirectToName  = regexp.MustCompile(`(?:私聊|单聊|发给|回复给?)\s*@?[` + "`" + `「《]?([\p{Han}]{2,4}|[A-Za-z][\p{Han}A-Za-z0-9_·-]{1,18})[` + "`" + `」》]?(?:的|同学|老师|\s|$|[（(：:,，。])`)
	reDTDirectToGroup = regexp.MustCompile(`(?:发到|发往|发至|回复到?|同步到?)\s*[「《“"']?([^\s「」《》“”"'：:，。]{2,24}群)[」》”"']?`)
	reDTCodeFenceLine = regexp.MustCompile("^\\s*```")
	reDTMermaidBlock  = regexp.MustCompile("(?is)```mermaid[\\s\\S]*?```")
	reDTFileMdLink    = regexp.MustCompile(`\[([^\]]+)\]\((?:<file:///[^>\n]+>|file:///[^)\s]+)\)`)
	reDTWriteGuard    = regexp.MustCompile(`【任务回写约束[^】]*】[^\n]*`)
	reDTHardNoWrite   = regexp.MustCompile(`(?m)^[^\n]*按硬禁写约束[^\n]*$`)
	reDTSuggestCmtHd  = regexp.MustCompile(`(?m)^#{0,6}\s*建议评论草稿[^\n]*$`)
	reDTNonReplyHead  = regexp.MustCompile(`(?:收到.*回复|拍板标准|下一步|后续(?:安排|建议|计划)|风险|回滚|验证结果|变更说明|改动清单|排查过程)`)
)

var dtNonPersonWords = map[string]bool{
	"app": true, "ios": true, "android": true, "web": true, "h5": true, "api": true, "qa": true, "rd": true, "pm": true, "fe": true, "be": true,
	"all": true, "everyone": true, "here": true, "channel": true, "所有人": true, "全体成员": true, "大家": true,
	"群里": true, "群内": true, "群聊": true, "钉钉": true, "钉钉群": true, "客户": true, "用户": true, "对方": true,
	"研发": true, "测试": true, "前端": true, "后端": true, "移动端": true, "客户端": true, "服务端": true, "产品": true, "运营": true, "设计": true, "团队": true, "同事": true, "开发": true, "算法": true, "运维": true,
	"产品经理": true, "项目经理": true, "研发同学": true, "测试同学": true, "业务方": true, "需求方": true, "接口人": true, "负责人": true, "安卓端": true, "苹果端": true, "小程序": true, "管理员": true, "客服": true, "技术支持": true, "运维同学": true,
	"override": true, "service": true, "component": true, "controller": true, "restcontroller": true, "autowired": true, "deprecated": true, "param": true, "return": true, "throws": true, "nullable": true, "nonnull": true, "bean": true, "configuration": true, "transactional": true,
	"http": true, "https": true, "json": true, "yaml": true, "sql": true, "redis": true, "kafka": true, "mysql": true, "docker": true, "git": true, "main": true, "master": true, "prod": true, "test": true, "dev": true, "staging": true,
}

func isPlausiblePersonName(raw string) bool {
	s := strings.TrimSpace(strings.Trim(raw, "@`「」《》()（）:：,，。"))
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	if dtNonPersonWords[low] {
		return false
	}
	runes := []rune(s)
	if len(runes) < 2 || len(runes) > 18 {
		return false
	}
	if strings.ContainsAny(s, "./\\=:+*?[]{}<>") {
		return false
	}
	hasHan := false
	hasLetter := false
	allASCII := true
	for _, r := range runes {
		if r >= 0x4e00 && r <= 0x9fff {
			hasHan = true
			allASCII = false
		} else if unicode.IsLetter(r) {
			hasLetter = true
			if r > 127 {
				allASCII = false
			}
		} else if r > 127 {
			allASCII = false
		}
	}
	if hasHan {
		if len(runes) > 6 {
			return false
		}
		if len(runes) >= 4 && strings.HasSuffix(s, "群") {
			return false
		}
		for _, bad := range []string{"群聊", "群里", "群内", "研发群", "测试群", "项目群", "产品群", "技术群", "工作群", "反馈群", "交流群", "通知群", "运维群", "客服群", "讨论群", "钉钉群", "微信群", "团队", "部门", "系统", "服务", "环境", "项目", "需求", "问题", "接口", "方案", "草稿", "回复", "通知", "文档", "报告", "他们", "你们", "我们", "相关", "同学", "经理", "人员", "端"} {
			if strings.Contains(s, bad) {
				return false
			}
		}
		return true
	}
	// Support English/Latin colleague names (e.g. "Alice", "Kevin", "Tony", "Li-Ming"),
	// requiring at least one letter, starting with a letter, and rejecting ALL_CAPS acronyms or pure code-like tokens.
	if allASCII && hasLetter && len(runes) >= 2 && len(runes) <= 16 {
		first := runes[0]
		if !unicode.IsLetter(first) {
			return false
		}
		allUpper := true
		hasDigit := false
		for _, r := range runes {
			if unicode.IsDigit(r) {
				hasDigit = true
			}
			if unicode.IsLower(r) {
				allUpper = false
			}
		}
		if allUpper || hasDigit {
			return false
		}
		// Prefer TitleCase (Alice) or lowercase-only names if >= 3 chars (alice)
		if unicode.IsUpper(first) || len(runes) >= 3 {
			return true
		}
	}
	return false
}

func tailUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := len(s) - maxBytes
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	// Align to the next newline so we don't start mid-line
	if nl := strings.IndexByte(s[cut:], '\n'); nl >= 0 && nl < 2048 {
		cut += nl + 1
	}
	return s[cut:]
}

func isTUIFooterBoundary(lines []string, idx int) bool {
	tr := strings.TrimSpace(lines[idx])
	if reDTFooterChrome.MatchString(tr) || reDTPowerlineBar.MatchString(tr) {
		return true
	}
	// A long box-drawing separator (e.g. Gemini CLI / Claude Code bottom input box `────...────`)
	// followed within 3 lines by a bare prompt (`>`), another box rule, footer chrome, or Powerline status bar.
	if reDTBoxRuleLine.MatchString(tr) {
		for f := idx + 1; f < len(lines) && f <= idx+4; f++ {
			ftr := strings.TrimSpace(lines[f])
			if ftr == "" {
				continue
			}
			if reDTBarePromptLine.MatchString(ftr) || reDTBoxRuleLine.MatchString(ftr) ||
				reDTFooterChrome.MatchString(ftr) || reDTPowerlineBar.MatchString(ftr) {
				return true
			}
			break
		}
	}
	return false
}

func isStarHelmHousekeepingText(text string) bool {
	return reDTHousekeepingBody.MatchString(text)
}

func isStarHelmHousekeepingTurn(prompt, body string) bool {
	p := strings.TrimSpace(prompt)
	b := strings.TrimSpace(body)
	if utf8.RuneCountInString(b) < 8 {
		return true
	}
	if reDTHousekeepingPrompt.MatchString(p) || reDTHousekeepingBody.MatchString(b) {
		return true
	}
	// Auto-injected source sync notifications acknowledged back to the user ("已收到同步进展…暂无需修改")
	if strings.Contains(p, "【来源更新同步】") &&
		(strings.HasPrefix(b, "已收到同步进展") || strings.HasPrefix(b, "已收到更新") || strings.Contains(b, "暂无需修改")) {
		return true
	}
	return false
}

func splitMarkdownTableRow(ln string) []string {
	tr := strings.TrimSpace(ln)
	if !strings.Contains(tr, "|") {
		return nil
	}
	tr = strings.TrimPrefix(tr, "|")
	tr = strings.TrimSuffix(tr, "|")
	parts := strings.Split(tr, "|")
	cells := make([]string, len(parts))
	for i, p := range parts {
		c := reDTHTMLBr.ReplaceAllString(strings.TrimSpace(p), " ")
		c = strings.Join(strings.Fields(c), " ")
		cells[i] = c
	}
	return cells
}

func stripMarkdownBoldWrap(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	return strings.TrimSpace(s)
}

// convertMarkdownTablesForDingTalk converts GFM tables (which DingTalk Markdown messages cannot render)
// into clean, scannable DingTalk bullet items and normalizes HTML `<br>` tags.
func convertMarkdownTablesForDingTalk(raw string) (string, bool) {
	if !strings.Contains(raw, "|") && !strings.Contains(strings.ToLower(raw), "<br") {
		return raw, false
	}
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	hadTable := false
	inFence := false

	for i := 0; i < len(lines); i++ {
		tr := strings.TrimSpace(lines[i])
		if reDTCodeFenceLine.MatchString(tr) {
			inFence = !inFence
			out = append(out, lines[i])
			continue
		}
		if inFence {
			out = append(out, lines[i])
			continue
		}
		if i+2 < len(lines) && strings.Contains(tr, "|") && reDTTableSepLine.MatchString(strings.TrimSpace(lines[i+1])) {
			headers := splitMarkdownTableRow(lines[i])
			if len(headers) >= 2 {
				var rows [][]string
				k := i + 2
				for ; k < len(lines); k++ {
					rk := strings.TrimSpace(lines[k])
					if rk == "" || !strings.Contains(rk, "|") || reDTTableSepLine.MatchString(rk) {
						break
					}
					cells := splitMarkdownTableRow(lines[k])
					if len(cells) < 2 {
						break
					}
					rows = append(rows, cells)
				}
				if len(rows) > 0 {
					hadTable = true
					for _, cells := range rows {
						c0 := stripMarkdownBoldWrap(cells[0])
						if c0 == "" {
							continue
						}
						switch len(cells) {
						case 2:
							out = append(out, fmt.Sprintf("- **%s**：%s", c0, cells[1]))
						case 3:
							c1Plain := stripMarkdownBoldWrap(cells[1])
							if c1Plain != "" && utf8.RuneCountInString(c1Plain) <= 36 {
								out = append(out, fmt.Sprintf("- **%s**（%s）：%s", c0, c1Plain, cells[2]))
							} else {
								var parts []string
								for ci := 1; ci < len(cells); ci++ {
									if cells[ci] == "" {
										continue
									}
									lbl := ""
									if ci < len(headers) {
										lbl = stripMarkdownBoldWrap(headers[ci])
									}
									if lbl != "" {
										parts = append(parts, lbl+"："+cells[ci])
									} else {
										parts = append(parts, cells[ci])
									}
								}
								out = append(out, fmt.Sprintf("- **%s**：%s", c0, strings.Join(parts, "；")))
							}
						default:
							var parts []string
							for ci := 1; ci < len(cells); ci++ {
								if cells[ci] == "" {
									continue
								}
								lbl := ""
								if ci < len(headers) {
									lbl = stripMarkdownBoldWrap(headers[ci])
								}
								if lbl != "" {
									parts = append(parts, lbl+"："+cells[ci])
								} else {
									parts = append(parts, cells[ci])
								}
							}
							out = append(out, fmt.Sprintf("- **%s**：%s", c0, strings.Join(parts, "；")))
						}
					}
					i = k - 1
					continue
				}
			}
		}
		out = append(out, reDTHTMLBr.ReplaceAllString(lines[i], "\n"))
	}
	return strings.Join(out, "\n"), hadTable
}

func looksLikeAgentReportToUser(draft string) bool {
	return reDTAgentReportCue.MatchString(draft)
}

func cleanDingTalkDraftContent(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")
	if s == "" {
		return ""
	}
	if strings.ContainsRune(s, '\x1b') {
		s = reDTAnsiSeq.ReplaceAllString(s, "")
	}
	s = reDTMermaidBlock.ReplaceAllString(s, "")
	s = reDTWriteGuard.ReplaceAllString(s, "")
	s = reDTHardNoWrite.ReplaceAllString(s, "")
	s = reDTSuggestCmtHd.ReplaceAllString(s, "")
	s = reDTFileMdLink.ReplaceAllString(s, "$1")
	s = reDTInlineMirrorParen.ReplaceAllString(s, "")
	s = reDTInlineChecksumParen.ReplaceAllString(s, "")
	s, _ = convertMarkdownTablesForDingTalk(s)
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	for i, ln := range lines {
		tr := strings.TrimSpace(ln)
		if reDTCodeFenceLine.MatchString(tr) {
			inFence = !inFence
			out = append(out, strings.TrimRight(ln, " \t"))
			continue
		}
		if !inFence {
			if isTUIFooterBoundary(lines, i) {
				break
			}
			if reDTTransientTUI.MatchString(tr) || reDTCollapsedActions.MatchString(tr) ||
				reDTBrailleSpinnerLine.MatchString(tr) ||
				reDTTipLine.MatchString(tr) || reDTAgentSpinnerStatus.MatchString(tr) ||
				reDTBoxRuleLine.MatchString(tr) ||
				reDTLocalMirrorLine.MatchString(ln) || reDTIndentedDupFileLine.MatchString(ln) ||
				reDTLocalDocBullet.MatchString(ln) || reDTLocalGuideBullet.MatchString(ln) {
				continue
			}
		}
		out = append(out, strings.TrimRight(ln, " \t"))
	}
	// Trim trailing blank lines, bare empty prompts (`>`), orphaned box rules, and trailing internal delivery lead-ins
	// (e.g. "报告已更新并完成目录锚点…双端 SHA-256 一致性校验：" whose local doc bullets were just stripped).
	for len(out) > 0 {
		lastTr := strings.TrimSpace(out[len(out)-1])
		if lastTr == "" || reDTBoxRuleLine.MatchString(lastTr) || reDTBarePromptLine.MatchString(lastTr) {
			out = out[:len(out)-1]
			continue
		}
		if reDTDeliveryLeadLine.MatchString(lastTr) &&
			(strings.HasSuffix(lastTr, "：") || strings.HasSuffix(lastTr, ":") || strings.HasSuffix(lastTr, "。")) &&
			utf8.RuneCountInString(lastTr) <= 100 {
			out = out[:len(out)-1]
			continue
		}
		break
	}
	joined := strings.Join(out, "\n")
	joined = dtMdBlankRunRe.ReplaceAllString(joined, "\n\n")
	return strings.TrimSpace(joined)
}

func isLikelyMarkdownBlockquote(lines []string, idx int) bool {
	ln := lines[idx]
	// Real CLI prompts are flush-left; indented `>` is Markdown.
	if strings.HasPrefix(ln, " ") || strings.HasPrefix(ln, "\t") {
		return true
	}
	// Unambiguous CLI prompt glyph `❯ ` is never a Markdown blockquote.
	if strings.HasPrefix(ln, "❯") {
		return false
	}
	// Immediate previous line continuing an existing `>` blockquote is unambiguously part of the same blockquote.
	if idx > 0 {
		prevTr := strings.TrimSpace(lines[idx-1])
		if prevTr == ">" || strings.HasPrefix(prevTr, "> ") {
			return true
		}
	}
	// Forward check: if the next non-blank line (after optional indented wrapped prompt lines) is an actual tool call
	// (NOT an end-of-turn duration footer like "Baked for 42s"), this `> ` line is unambiguously a CLI user prompt
	// (even when the user prompt begins with `@path/to/file` or `@同事`).
	for f := idx + 1; f < len(lines) && f <= idx+8; f++ {
		ftr := strings.TrimSpace(lines[f])
		if ftr == "" {
			continue
		}
		if reDTToolCallLine.MatchString(ftr) {
			return false
		}
		if strings.HasPrefix(lines[f], "  ") {
			continue
		}
		break
	}
	tr := strings.TrimSpace(ln)
	// Classic reply draft lines inside blockquotes start with `> @Name` or `> `@Name``
	if strings.HasPrefix(tr, "> @") || strings.HasPrefix(tr, "> `@") {
		return true
	}
	// Multi-line Markdown `>` blockquote continuation right below (never match TUI `│` lines!)
	if idx+1 < len(lines) {
		nextTr := strings.TrimSpace(lines[idx+1])
		if nextTr == ">" || strings.HasPrefix(nextTr, "> ") {
			return true
		}
	}
	// Directly under a heading/bold/reply-header line
	if idx > 0 {
		prevTr := strings.TrimSpace(lines[idx-1])
		if dtMdHeadingRe.MatchString(prevTr) || reDTStandaloneBld.MatchString(prevTr) || reDTReplyHeaderKw.MatchString(prevTr) {
			return true
		}
	}
	// Standard Markdown allows ONE blank line between a reply/section heading and a `>` blockquote
	if idx >= 2 && strings.TrimSpace(lines[idx-1]) == "" {
		prev2 := strings.TrimSpace(lines[idx-2])
		if dtMdHeadingRe.MatchString(prev2) && reDTReplyHeaderKw.MatchString(prev2) {
			return true
		}
		if reDTStandaloneBld.MatchString(prev2) && reDTReplyHeaderKw.MatchString(prev2) {
			return true
		}
	}
	return false
}

func cleanTurnLines(turnLines []string) string {
	kept := make([]string, 0, len(turnLines))
	for i, ln := range turnLines {
		tr := strings.TrimSpace(ln)
		if isTUIFooterBoundary(turnLines, i) {
			break
		}
		if reDTToolCallLine.MatchString(tr) || reDTDurationLine.MatchString(tr) ||
			reDTTransientTUI.MatchString(tr) || reDTCollapsedActions.MatchString(tr) ||
			reDTBrailleSpinnerLine.MatchString(tr) ||
			reDTTipLine.MatchString(tr) || reDTAgentSpinnerStatus.MatchString(tr) {
			continue
		}
		kept = append(kept, strings.TrimRight(ln, " \t"))
	}
	return cleanDingTalkDraftContent(strings.Join(kept, "\n"))
}

// extractTurnFinalOutput strips intermediate tool-progress narrations ("正在读取…", "等待阶段 5 完成…")
// by preferring the substantive final response after the last tool-call line within the turn.
func extractTurnFinalOutput(turnLines []string) string {
	end := len(turnLines)
	for i := 0; i < len(turnLines); i++ {
		if isTUIFooterBoundary(turnLines, i) {
			end = i
			break
		}
	}
	trimmed := turnLines[:end]
	lastToolIdx := -1
	inFence := false
	for i, ln := range trimmed {
		tr := strings.TrimSpace(ln)
		if reDTCodeFenceLine.MatchString(tr) {
			inFence = !inFence
			continue
		}
		if !inFence && reDTToolCallLine.MatchString(tr) {
			lastToolIdx = i
		}
	}
	if lastToolIdx >= 0 && lastToolIdx+1 < len(trimmed) {
		postTool := cleanTurnLines(trimmed[lastToolIdx+1:])
		if utf8.RuneCountInString(postTool) >= 24 {
			return postTool
		}
	}
	return cleanTurnLines(trimmed)
}

func extractLatestTurnFromLiveScreenWithMeta(liveScreen string) (body string, skippedHousekeeping bool) {
	if strings.TrimSpace(liveScreen) == "" {
		return "", false
	}
	// Bound regex work to the last 96 KB of a potentially 2 MiB live terminal buffer.
	window := tailUTF8Bytes(liveScreen, 96*1024)
	raw := strings.ReplaceAll(window, "\r\n", "\n")
	if strings.ContainsRune(raw, '\x1b') {
		raw = reDTAnsiSeq.ReplaceAllString(raw, "")
	}
	if strings.TrimSpace(raw) == "" {
		return "", false
	}
	lines := strings.Split(raw, "\n")

	type screenTurn struct {
		prompt string
		lines  []string
	}
	var promptIdxs []int
	inFence := false
	for i, ln := range lines {
		tr := strings.TrimSpace(ln)
		if reDTCodeFenceLine.MatchString(tr) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if reDTPromptLine.MatchString(ln) {
			if isLikelyMarkdownBlockquote(lines, i) {
				continue
			}
			promptIdxs = append(promptIdxs, i)
		}
	}

	var turns []screenTurn
	if len(promptIdxs) == 0 {
		turns = append(turns, screenTurn{prompt: "", lines: lines})
	} else {
		for idxPos, pIdx := range promptIdxs {
			endIdx := len(lines)
			if idxPos+1 < len(promptIdxs) {
				endIdx = promptIdxs[idxPos+1]
			}
			promptText := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(lines[pIdx]), ">❯ "))
			startIdx := pIdx + 1
			for startIdx < endIdx {
				tr := strings.TrimSpace(lines[startIdx])
				if tr == "" {
					startIdx++
					break
				}
				if reDTToolCallLine.MatchString(tr) || reDTDurationLine.MatchString(tr) || strings.HasPrefix(tr, "#") || strings.HasPrefix(tr, "│") {
					break
				}
				if strings.HasPrefix(lines[startIdx], "  ") {
					promptText += " " + tr
					startIdx++
					continue
				}
				break
			}
			if startIdx < endIdx {
				turns = append(turns, screenTurn{prompt: promptText, lines: lines[startIdx:endIdx]})
			}
		}
	}

	var fallbackBody string
	for i := len(turns) - 1; i >= 0; i-- {
		cand := extractTurnFinalOutput(turns[i].lines)
		if cand == "" {
			continue
		}
		if fallbackBody == "" {
			fallbackBody = cand
		}
		if isStarHelmHousekeepingTurn(turns[i].prompt, cand) {
			skippedHousekeeping = true
			continue
		}
		return cand, skippedHousekeeping
	}
	if skippedHousekeeping {
		// All visible turns in the screen were StarHelm housekeeping (e.g. session adoption); don't dump adoption boilerplate.
		return "", true
	}
	return fallbackBody, false
}

func extractLatestTurnFromLiveScreen(liveScreen string) string {
	body, _ := extractLatestTurnFromLiveScreenWithMeta(liveScreen)
	return body
}

func extractLatestTurnFromSteps(steps []domain.StepEvent) string {
	if len(steps) == 0 {
		return ""
	}
	lastUserIdx := -1
	for i := len(steps) - 1; i >= 0; i-- {
		k := strings.ToUpper(strings.TrimSpace(steps[i].Kind))
		if k == "USER" && !strings.HasPrefix(strings.TrimSpace(steps[i].Title), "钉钉回复") {
			lastUserIdx = i
			break
		}
	}
	for i := len(steps) - 1; i > lastUserIdx; i-- {
		k := strings.ToUpper(strings.TrimSpace(steps[i].Kind))
		if k != "OUT" {
			continue
		}
		cleaned := cleanDingTalkDraftContent(firstNonEmptyStr(steps[i].Raw, steps[i].Title))
		if len([]rune(cleaned)) >= 8 {
			return cleaned
		}
	}
	return ""
}

func extractLatestCompletedOutStep(steps []domain.StepEvent) string {
	for i := len(steps) - 1; i >= 0; i-- {
		if !strings.EqualFold(strings.TrimSpace(steps[i].Kind), "OUT") {
			continue
		}
		cleaned := cleanDingTalkDraftContent(firstNonEmptyStr(steps[i].Raw, steps[i].Title))
		if len([]rune(cleaned)) >= 8 && !isStarHelmHousekeepingText(cleaned) {
			return cleaned
		}
	}
	return ""
}

func stepsHaveUserTurn(steps []domain.StepEvent) bool {
	for i := len(steps) - 1; i >= 0; i-- {
		k := strings.ToUpper(strings.TrimSpace(steps[i].Kind))
		if k == "USER" && !strings.HasPrefix(strings.TrimSpace(steps[i].Title), "钉钉回复") {
			return true
		}
	}
	return false
}

func isQuoteLine(ln string) (inner string, ok bool) {
	tr := strings.TrimSpace(ln)
	if tr == ">" || tr == "│" {
		return "", true
	}
	if strings.HasPrefix(tr, ">") {
		return strings.TrimPrefix(strings.TrimPrefix(tr, ">"), " "), true
	}
	if strings.HasPrefix(tr, "│") && !strings.Contains(tr[len("│"):], "│") {
		return strings.TrimLeft(tr[len("│"):], " \t"), true
	}
	return "", false
}

// extractExplicitReplyBlock locates the LAST ready-to-send reply draft section inside an agent turn,
// stopping cleanly at the end of its blockquote/code-fence or at the next section heading.
func extractExplicitReplyBlock(text string) (draft string, heading string, ok bool) {
	s := strings.ReplaceAll(strings.TrimSpace(text), "\r\n", "\n")
	if s == "" {
		return "", "", false
	}
	lines := strings.Split(s, "\n")
	type matchCandidate struct {
		heading string
		draft   string
	}
	var best *matchCandidate
	inFence := false

	for i := 0; i < len(lines); i++ {
		tr := strings.TrimSpace(lines[i])
		if reDTCodeFenceLine.MatchString(tr) {
			inFence = !inFence
			continue
		}
		if inFence || tr == "" {
			continue
		}

		if mIn := reDTInlineReply.FindStringSubmatch(tr); len(mIn) == 2 {
			inlineBody := strings.TrimSpace(mIn[1])
			var bodyLines []string
			bodyLines = append(bodyLines, inlineBody)
			endIdx := i
			for j := i + 1; j < len(lines); j++ {
				tj := strings.TrimSpace(lines[j])
				if tj == "" || dtMdHeadingRe.MatchString(tj) || reDTStandaloneBld.MatchString(tj) || reDTInlineReply.MatchString(tj) || dtMdRuleRe.MatchString(tj) || reDTFooterChrome.MatchString(tj) {
					break
				}
				bodyLines = append(bodyLines, strings.TrimRight(lines[j], " \t"))
				endIdx = j
			}
			cand := cleanDingTalkDraftContent(strings.Join(bodyLines, "\n"))
			if len([]rune(cand)) >= 8 {
				hd := tr
				if col := strings.IndexAny(tr, "：:"); col > 0 {
					hd = strings.TrimSpace(tr[:col])
				}
				best = &matchCandidate{heading: hd, draft: cand}
				i = endIdx
			}
			continue
		}

		var candHeading string
		if mH := dtMdHeadingRe.FindStringSubmatch(tr); len(mH) == 2 {
			candHeading = strings.TrimSpace(strings.NewReplacer("**", "", "__", "", "`", "").Replace(mH[1]))
		} else if reDTStandaloneBld.MatchString(tr) {
			candHeading = strings.TrimSpace(strings.TrimRight(strings.Trim(tr, "* "), "：:"))
		} else if len([]rune(tr)) <= 48 &&
			reDTReplyHeaderKw.MatchString(tr) &&
			!strings.HasPrefix(tr, ">") && !strings.HasPrefix(tr, "│") &&
			!strings.HasPrefix(tr, "-") && !strings.HasPrefix(tr, "•") && !strings.HasPrefix(tr, "*") &&
			!reDTNumListLine.MatchString(tr) &&
			!strings.ContainsAny(tr, "，。？！；;") {
			candHeading = strings.TrimSpace(strings.TrimRight(tr, "：:"))
		}
		if candHeading == "" || !reDTReplyHeaderKw.MatchString(candHeading) {
			continue
		}
		if reDTNonReplyHead.MatchString(candHeading) && !strings.Contains(candHeading, "可直接") {
			continue
		}

		j := i + 1
		for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
			j++
		}
		if j >= len(lines) {
			continue
		}
		firstBodyTr := strings.TrimSpace(lines[j])
		// Do not swallow a nested sub-heading (e.g. `## 钉钉回复草稿\n\n### 给 @陈念鹏 的私聊回复` or `**私聊回复 @陈念鹏：**` or inline reply); let the outer loop inspect it!
		if dtMdHeadingRe.MatchString(firstBodyTr) || dtMdRuleRe.MatchString(firstBodyTr) ||
			reDTInlineReply.MatchString(firstBodyTr) ||
			(reDTStandaloneBld.MatchString(firstBodyTr) && reDTReplyHeaderKw.MatchString(firstBodyTr)) {
			continue
		}

		var extracted string
		endIdx := j
		if _, isQ := isQuoteLine(lines[j]); isQ {
			var qLines []string
			for k := j; k < len(lines); k++ {
				if inner, okQ := isQuoteLine(lines[k]); okQ {
					qLines = append(qLines, inner)
					endIdx = k
					continue
				}
				if strings.TrimSpace(lines[k]) == "" && k+1 < len(lines) {
					if _, nextQ := isQuoteLine(lines[k+1]); nextQ {
						qLines = append(qLines, "")
						endIdx = k
						continue
					}
				}
				break
			}
			extracted = cleanDingTalkDraftContent(strings.Join(qLines, "\n"))
		} else if reDTCodeFenceLine.MatchString(firstBodyTr) {
			var cLines []string
			for k := j + 1; k < len(lines); k++ {
				endIdx = k
				if reDTCodeFenceLine.MatchString(strings.TrimSpace(lines[k])) {
					break
				}
				cLines = append(cLines, strings.TrimRight(lines[k], " \t"))
			}
			extracted = cleanDingTalkDraftContent(strings.Join(cLines, "\n"))
		} else {
			var pLines []string
			localInFence := false
			for k := j; k < len(lines); k++ {
				tk := strings.TrimSpace(lines[k])
				if reDTCodeFenceLine.MatchString(tk) {
					localInFence = !localInFence
					pLines = append(pLines, strings.TrimRight(lines[k], " \t"))
					endIdx = k
					continue
				}
				if !localInFence && k > j {
					if dtMdHeadingRe.MatchString(tk) || dtMdRuleRe.MatchString(tk) || reDTInlineReply.MatchString(tk) || reDTFooterChrome.MatchString(tk) {
						break
					}
					if reDTStandaloneBld.MatchString(tk) && (reDTNonReplyHead.MatchString(tk) || reDTReplyHeaderKw.MatchString(tk) || (!strings.HasSuffix(strings.TrimRight(tk, "* "), "：") && !strings.HasSuffix(strings.TrimRight(tk, "* "), ":"))) {
						break
					}
				}
				pLines = append(pLines, strings.TrimRight(lines[k], " \t"))
				endIdx = k
			}
			extracted = cleanDingTalkDraftContent(strings.Join(pLines, "\n"))
		}

		if len([]rune(extracted)) >= 8 {
			best = &matchCandidate{heading: candHeading, draft: extracted}
			i = endIdx
		}
	}

	if best == nil {
		return "", "", false
	}
	return best.draft, best.heading, true
}

func extractRecipientHints(heading, draft string) (wantMode string, personHints []string, groupHints []string) {
	hd := strings.TrimSpace(heading)
	if hd != "" {
		if strings.Contains(hd, "私聊") || strings.Contains(hd, "单聊") {
			wantMode = "dm"
		} else if strings.Contains(hd, "发群") || strings.Contains(hd, "群里") || strings.Contains(hd, "群内") || strings.Contains(hd, "群通知") {
			wantMode = "group"
		}
	}

	seenPerson := map[string]bool{}
	addPerson := func(raw string) {
		name := strings.TrimSpace(strings.Trim(raw, "@`「」《》()（）:：,，。"))
		if !isPlausiblePersonName(name) {
			return
		}
		low := strings.ToLower(name)
		if seenPerson[low] {
			return
		}
		seenPerson[low] = true
		personHints = append(personHints, name)
	}

	seenGroup := map[string]bool{}
	addGroup := func(raw string) {
		g := strings.TrimSpace(strings.Trim(raw, "「」《》“”\"'()（）:：,，。"))
		if len([]rune(g)) < 2 || seenGroup[strings.ToLower(g)] {
			return
		}
		seenGroup[strings.ToLower(g)] = true
		groupHints = append(groupHints, g)
	}

	for _, m := range reDTDirectToGroup.FindAllStringSubmatch(hd, -1) {
		if len(m) >= 2 {
			addGroup(m[1])
			if wantMode == "" {
				wantMode = "group"
			}
		}
	}
	for _, m := range reDTAtMention.FindAllStringSubmatch(hd, -1) {
		if len(m) >= 2 {
			addPerson(m[1])
		}
	}
	for _, m := range reDTDirectToName.FindAllStringSubmatch(hd, -1) {
		if len(m) >= 2 {
			addPerson(m[1])
		}
	}
	for _, m := range reDTAtMention.FindAllStringSubmatch(draft, -1) {
		if len(m) >= 2 {
			addPerson(m[1])
		}
	}
	return wantMode, personHints, groupHints
}

func shortDraftRevision(source, draft string) string {
	if strings.TrimSpace(draft) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(source + "\x00" + draft))
	return hex.EncodeToString(sum[:6])
}

// ExtractLatestAgentReplyDraft extracts the freshest ready-to-send reply draft and recipient hints
// strictly from the agent's latest substantive output turn, preferring structured Steps(OUT)/Summary
// over raw terminal LiveScreen so transient CLI TUI chrome (spinners, compaction banners, collapsed actions,
// permission prompts) can never leak into DingTalk replies.
func ExtractLatestAgentReplyDraft(task *domain.Task) AgentReplyDraftExtraction {
	if task == nil {
		return AgentReplyDraftExtraction{}
	}
	stepTail := extractLatestTurnFromSteps(task.Steps)
	if isStarHelmHousekeepingText(stepTail) {
		stepTail = ""
	}
	completedOutStep := extractLatestCompletedOutStep(task.Steps)
	summaryClean := cleanDingTalkDraftContent(task.Summary)
	if isStarHelmHousekeepingText(summaryClean) {
		summaryClean = ""
	}
	structuredBest := firstNonEmptyStr(stepTail, completedOutStep, summaryClean)
	isMidTurnStatus := task.Status == domain.StatusRunning ||
		task.Status == domain.StatusNeedsMe ||
		task.Status == domain.StatusPaused ||
		task.Status == domain.StatusQueued
	hasStructuredTurnTracking := stepTail != "" && stepsHaveUserTurn(task.Steps)

	// Architectural SSOT guard:
	// 1. While the agent is mid-turn (running/needs_me/paused/queued), raw LiveScreen contains transient
	//    TUI output (spinners, compaction dividers, collapsed actions, permission menus). If structured
	//    completed OUT/Summary exists, NEVER scrape raw LiveScreen.
	// 2. When structured Steps already recorded a completed USER -> OUT turn, trust the parsed OUT step
	//    directly instead of re-scraping raw PTY frames.
	var liveTail string
	var skippedHousekeeping bool
	if !(isMidTurnStatus && structuredBest != "") && !hasStructuredTurnTracking {
		liveTail, skippedHousekeeping = extractLatestTurnFromLiveScreenWithMeta(task.LiveScreen)
	}
	rawHadTable := reDTTableSepLine.MatchString(task.Summary) ||
		(stepTail != "" && reDTTableSepLine.MatchString(stepTail)) ||
		(liveTail != "" && reDTTableSepLine.MatchString(task.LiveScreen))

	var out AgentReplyDraftExtraction
	out.HadMarkdownTable = rawHadTable
	if liveTail != "" {
		if draft, hd, ok := extractExplicitReplyBlock(liveTail); ok {
			out.Draft = draft
			out.Heading = hd
			out.Source = "reply_block"
			out.SourceNote = "已提取最新回复中的「" + truncate(hd, 24) + "」"
			out.LatestTurn = truncate(liveTail, 4000)
			out.WantMode, out.PersonHints, out.GroupHints = extractRecipientHints(out.Heading, out.Draft)
			out.Revision = shortDraftRevision(out.Source, out.Draft)
			out.SuggestAutoPolish = false
			return out
		}
	}

	latestTurn := firstNonEmptyStr(liveTail, stepTail, completedOutStep, summaryClean)
	if liveTail != "" && summaryClean != "" && len([]rune(liveTail)) >= 40 && strings.Contains(summaryClean, liveTail) {
		latestTurn = summaryClean
	}
	out.LatestTurn = truncate(latestTurn, 4000)

	tailSample := ""
	if liveTail != "" {
		liveRunes := []rune(liveTail)
		if len(liveRunes) > 24 {
			tailSample = string(liveRunes[len(liveRunes)-24:])
		} else {
			tailSample = liveTail
		}
	}
	stepCand := firstNonEmptyStr(stepTail, completedOutStep)
	stepSuperseded := tailSample != "" && stepCand != "" && !strings.Contains(stepCand, tailSample)
	if out.Draft == "" && stepCand != "" && !stepSuperseded {
		if draft, hd, ok := extractExplicitReplyBlock(stepCand); ok {
			out.Draft = draft
			out.Heading = hd
			out.Source = "reply_block"
			out.SourceNote = "已提取最新回复中的「" + truncate(hd, 24) + "」"
		}
	}
	summarySuperseded := tailSample != "" && summaryClean != "" && !strings.Contains(summaryClean, tailSample)
	if out.Draft == "" && summaryClean != "" && !summarySuperseded {
		if draft, hd, ok := extractExplicitReplyBlock(summaryClean); ok {
			out.Draft = draft
			out.Heading = hd
			out.Source = "reply_block"
			out.SourceNote = "已提取摘要中的「" + truncate(hd, 24) + "」"
		}
	}

	if out.Draft == "" {
		if liveTail != "" {
			out.Draft = truncate(liveTail, 4000)
			out.Source = "latest_turn"
			if skippedHousekeeping {
				out.SourceNote = "已跳过星舵纳管/同步记录，提取最新业务结论"
			} else {
				out.SourceNote = "已填充智能体最新一轮输出"
			}
		} else if stepTail != "" {
			out.Draft = truncate(stepTail, 4000)
			out.Source = "latest_turn"
			out.SourceNote = "已填充智能体最新一轮输出"
		} else if completedOutStep != "" {
			out.Draft = truncate(completedOutStep, 4000)
			out.Source = "latest_turn"
			out.SourceNote = "当前轮次执行中，已填充上一轮已完成输出"
		} else if summaryClean != "" {
			out.Draft = truncate(summaryClean, 4000)
			out.Source = "summary"
			out.SourceNote = "已填充任务执行摘要"
		}
	}

	out.WantMode, out.PersonHints, out.GroupHints = extractRecipientHints(out.Heading, out.Draft)
	out.Revision = shortDraftRevision(out.Source, out.Draft)
	if out.Source != "reply_block" && strings.TrimSpace(out.Draft) != "" {
		rLen := utf8.RuneCountInString(out.Draft)
		if rLen >= 320 || out.HadMarkdownTable || looksLikeAgentReportToUser(out.Draft) {
			out.SuggestAutoPolish = true
		}
	}
	return out
}

var reDTTitleKeywordASCII = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_-]{2,18}`)

var dtStopProjectTokens = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "api": true, "bug": true, "fix": true,
	"feat": true, "prod": true, "test": true, "dev": true, "http": true, "https": true, "sql": true, "oom": true,
	"ppt": true, "doc": true, "pdf": true, "app": true, "ios": true, "web": true, "ipad": true, "android": true,
}

func inferSuggestedDingTalkTargets(
	cfg domain.AppSettings,
	task *domain.Task,
	extracted AgentReplyDraftExtraction,
	dir domain.DingTalkDirectory,
	allPeople []domain.DingTalkPersonOption,
) []domain.DingTalkTargetSuggestion {
	if task == nil || (len(dir.Groups) == 0 && len(allPeople) == 0) {
		return nil
	}
	dwsProbeMu.Lock()
	dwsSnap := dwsProbeStatus
	dwsProbeMu.Unlock()
	selfSet := map[string]bool{}
	for _, a := range EffectiveDingTalkSelfAliases(cfg, dwsSnap) {
		for _, tok := range personNameTokens(a) {
			selfSet[tok] = true
		}
	}
	isSelf := func(p domain.DingTalkPersonOption) bool {
		for _, tok := range append(personNameTokens(p.Name), personNameTokens(p.DisplayName)...) {
			if selfSet[tok] {
				return true
			}
		}
		return false
	}

	// Collect meaningful keywords from task title/repo/sourceChannel for matching relevant DingTalk groups.
	titleSeed := strings.Join([]string{task.Title, task.RepoLabel, task.SourceChannel}, " ")
	var titleKeywords []string
	seenKW := map[string]bool{}
	for _, m := range reDTTitleKeywordASCII.FindAllString(titleSeed, -1) {
		low := strings.ToLower(m)
		if dtStopProjectTokens[low] || seenKW[low] {
			continue
		}
		seenKW[low] = true
		titleKeywords = append(titleKeywords, low)
	}

	// Find known colleagues mentioned inside the latest turn / draft text (excluding self).
	bodyForScan := extracted.Draft
	if bodyForScan == "" {
		bodyForScan = extracted.LatestTurn
	}
	type personHit struct {
		person domain.DingTalkPersonOption
		count  int
	}
	var mentionedPeople []personHit
	groupMentionBonus := map[string]int{}
	seenPersonID := map[string]bool{}
	for _, p := range allPeople {
		if strings.TrimSpace(p.OpenDingTalkID) == "" || isSelf(p) {
			continue
		}
		if seenPersonID[p.OpenDingTalkID] {
			continue
		}
		baseName := strings.TrimSpace(p.Name)
		if idx := strings.IndexAny(baseName, "(（"); idx > 0 {
			baseName = strings.TrimSpace(baseName[:idx])
		}
		if utf8.RuneCountInString(baseName) < 2 {
			continue
		}
		cnt := strings.Count(bodyForScan, baseName)
		if cnt > 0 {
			seenPersonID[p.OpenDingTalkID] = true
			mentionedPeople = append(mentionedPeople, personHit{person: p, count: cnt})
			if gn := strings.TrimSpace(p.GroupName); gn != "" && gn != "单聊" && gn != "近期单聊" {
				groupMentionBonus[strings.ToLower(gn)] += cnt
			}
		}
	}
	sort.SliceStable(mentionedPeople, func(i, j int) bool { return mentionedPeople[i].count > mentionedPeople[j].count })

	type groupHit struct {
		group  domain.DingTalkGroupOption
		score  int
		reason string
	}
	var matchedGroups []groupHit
	for _, g := range dir.Groups {
		if strings.TrimSpace(g.ID) == "" || strings.TrimSpace(g.Name) == "" || strings.HasPrefix(g.Name, "工作通知:") {
			continue
		}
		gLow := strings.ToLower(g.Name)
		score := 0
		reason := ""
		for _, kw := range titleKeywords {
			if strings.Contains(gLow, kw) {
				score += 30
				if reason == "" {
					reason = "标题相关"
				}
			}
		}
		if bonus := groupMentionBonus[gLow]; bonus > 0 {
			score += bonus * 10
			if reason == "" {
				reason = "成员相关"
			}
		}
		if score > 0 {
			matchedGroups = append(matchedGroups, groupHit{group: g, score: score, reason: reason})
		}
	}
	sort.SliceStable(matchedGroups, func(i, j int) bool {
		if matchedGroups[i].score != matchedGroups[j].score {
			return matchedGroups[i].score > matchedGroups[j].score
		}
		return matchedGroups[i].group.MemberCount > matchedGroups[j].group.MemberCount
	})

	var sugs []domain.DingTalkTargetSuggestion
	for i := 0; i < len(matchedGroups) && i < 2; i++ {
		sugs = append(sugs, domain.DingTalkTargetSuggestion{
			Mode:   "group",
			ID:     matchedGroups[i].group.ID,
			Name:   matchedGroups[i].group.Name,
			Reason: matchedGroups[i].reason,
		})
	}
	for i := 0; i < len(mentionedPeople) && len(sugs) < 4; i++ {
		p := mentionedPeople[i].person
		sugs = append(sugs, domain.DingTalkTargetSuggestion{
			Mode:   "dm",
			ID:     p.OpenDingTalkID,
			Name:   firstNonEmptyStr(p.Name, p.DisplayName),
			Reason: "正文提及",
		})
	}
	return sugs
}

func matchGroupByName(groups []domain.DingTalkGroupOption, rawName string) *domain.DingTalkGroupOption {
	q := strings.ToLower(strings.TrimSpace(rawName))
	if q == "" || len(groups) == 0 {
		return nil
	}
	for i := range groups {
		if strings.ToLower(strings.TrimSpace(groups[i].Name)) == q {
			cp := groups[i]
			return &cp
		}
	}
	var best *domain.DingTalkGroupOption
	for i := range groups {
		nm := strings.ToLower(strings.TrimSpace(groups[i].Name))
		if nm == "" || strings.HasPrefix(nm, "工作通知:") {
			continue
		}
		if strings.Contains(nm, q) || (len([]rune(nm)) >= 3 && strings.Contains(q, nm)) {
			if best == nil || len(groups[i].Name) < len(best.Name) {
				cp := groups[i]
				best = &cp
			}
		}
	}
	return best
}

func parseLinkedContextDingTalkAnchor(lc *domain.LinkedContext) (string, string) {
	if lc == nil {
		return "", ""
	}
	cid := strings.TrimSpace(lc.CID)
	msgID := strings.TrimSpace(lc.MsgID)
	if strings.HasPrefix(msgID, "ts_") || isAllDigits(msgID) {
		msgID = ""
	}
	if cid == "" && lc.SourceRef != "" {
		ref := strings.TrimSpace(lc.SourceRef)
		if !strings.HasPrefix(ref, "dtlog:") {
			anchorStr := ref
			if !strings.HasPrefix(anchorStr, "dingtalk:") {
				anchorStr = "dingtalk:" + anchorStr
			}
			pCid, pMsg := ParseDingTalkAnchor(anchorStr)
			if strings.HasPrefix(pCid, "cid") {
				cid = pCid
				if msgID == "" && pMsg != "" && !strings.HasPrefix(pMsg, "ts_") && !isAllDigits(pMsg) {
					msgID = pMsg
				}
			}
		}
	}
	return cid, msgID
}

func extractLatestUserTurnFromSteps(steps []domain.StepEvent) string {
	for i := len(steps) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(steps[i].Kind), "USER") {
			if txt := strings.TrimSpace(steps[i].Title); txt != "" {
				return txt
			}
		}
	}
	return ""
}

func cleanLinkedContextQuoteText(raw string) string {
	s := strings.TrimSpace(raw)
	for _, pfx := range []string{"【进展】", "【新进展】", "【补充】", "【消息】"} {
		if strings.HasPrefix(s, pfx) {
			s = strings.TrimSpace(strings.TrimPrefix(s, pfx))
		}
	}
	return s
}

func extractTaskOriginalQuoteText(task *domain.Task) string {
	if task == nil {
		return ""
	}
	for _, f := range task.Fields {
		if strings.TrimSpace(f.Key) == "原话" && strings.TrimSpace(f.Value) != "" {
			return strings.TrimSpace(f.Value)
		}
	}
	if desc := strings.TrimSpace(task.Description); desc != "" {
		if idx := strings.Index(desc, "\n原话\n"); idx >= 0 {
			rest := strings.TrimSpace(desc[idx+len("\n原话\n"):])
			if nl := strings.Index(rest, "\n\n"); nl > 0 {
				rest = strings.TrimSpace(rest[:nl])
			}
			if rest != "" {
				return rest
			}
		}
	}
	return strings.TrimSpace(task.Title)
}

func dingTalkSelfAliasTokenSet(cfg domain.AppSettings) map[string]bool {
	dwsProbeMu.Lock()
	dwsSnap := dwsProbeStatus
	dwsProbeMu.Unlock()
	selfSet := map[string]bool{}
	for _, a := range EffectiveDingTalkSelfAliases(cfg, dwsSnap) {
		for _, tok := range personNameTokens(a) {
			selfSet[tok] = true
		}
	}
	return selfSet
}

func isSelfDingTalkAuthor(author string, selfSet map[string]bool) bool {
	if strings.TrimSpace(author) == "" || len(selfSet) == 0 {
		return false
	}
	for _, tok := range personNameTokens(author) {
		if selfSet[tok] {
			return true
		}
	}
	return false
}

// selectActiveDingTalkLinkedContext determines whether the agent's latest turn is directly responding to
// a confirmed follow-up DingTalk LinkedContext (e.g. fed to the agent in the latest turn or explicitly
// referenced in the latest output) instead of the original older task anchor.
func selectActiveDingTalkLinkedContext(cfg domain.AppSettings, task *domain.Task, origCID, origMsgID string, extracted AgentReplyDraftExtraction) (*domain.LinkedContext, string) {
	if task == nil || len(task.LinkedContexts) == 0 {
		return nil, ""
	}
	selfSet := dingTalkSelfAliasTokenSet(cfg)
	latestUserPrompt := extractLatestUserTurnFromSteps(task.Steps)
	replyBody := strings.TrimSpace(extracted.LatestTurn + "\n" + extracted.Draft)

	type scoredLC struct {
		lc         *domain.LinkedContext
		score      int
		fedAt      time.Time
		updatedAt  time.Time
		reason     string
	}
	var best *scoredLC
	for i := range task.LinkedContexts {
		lc := &task.LinkedContexts[i]
		if !strings.EqualFold(strings.TrimSpace(lc.Kind), "dingtalk") {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(lc.State), "confirmed") {
			continue
		}
		cid, msgID := parseLinkedContextDingTalkAnchor(lc)
		if origCID != "" || origMsgID != "" {
			// When the task already has a DingTalk anchor, only switch to a linked context with a distinct real message or conversation.
			if msgID == "" && (cid == "" || cid == origCID) {
				continue
			}
			if msgID != "" && msgID == origMsgID {
				continue
			}
		} else if cid == "" && strings.TrimSpace(lc.Channel) == "" && strings.TrimSpace(lc.Author) == "" {
			continue
		}
		author := strings.TrimSpace(lc.Author)
		if isSelfDingTalkAuthor(author, selfSet) {
			continue
		}
		occ := strings.TrimSpace(lc.OccurredAt)
		detailClean := cleanLinkedContextQuoteText(firstNonEmptyStr(lc.Detail, lc.Summary))
		snippet := ""
		if r := []rune(detailClean); len(r) >= 10 {
			end := len(r)
			if end > 22 {
				end = 22
			}
			snippet = string(r[:end])
		}

		score := 0
		reason := ""
		matchedLatestUser := false
		if latestUserPrompt != "" {
			authorHit := author != "" && strings.Contains(latestUserPrompt, author)
			occHit := occ != "" && strings.Contains(latestUserPrompt, occ)
			snipHit := snippet != "" && strings.Contains(latestUserPrompt, snippet)
			if (authorHit && (occHit || snipHit)) || (occHit && snipHit) {
				score += 1000
				matchedLatestUser = true
				reason = "来自本轮关联消息"
			} else if snipHit {
				score += 800
				matchedLatestUser = true
				reason = "来自本轮关联消息"
			}
		}
		var fedAt time.Time
		if lc.FedToAgentAt != nil && !lc.FedToAgentAt.IsZero() {
			fedAt = *lc.FedToAgentAt
			score += 500
			if reason == "" {
				reason = "来自本轮关联消息"
			}
		}
		if replyBody != "" {
			authorInReply := author != "" && strings.Contains(replyBody, author)
			occInReply := occ != "" && strings.Contains(replyBody, occ)
			if authorInReply && occInReply {
				score += 360
				if reason == "" {
					reason = "回复最新关联进展"
				}
			} else if authorInReply {
				score += 120
			} else if occInReply {
				score += 120
			}
		}
		if msgID != "" {
			score += 60
		}
		if origCID != "" && cid == origCID {
			score += 40
		}

		// When the task ALREADY has a DingTalk anchor, require a strong signal (matched latest USER turn,
		// explicitly fed to agent, or directly cited by author+time in the agent's latest reply) before overriding!
		if (origCID != "" || origMsgID != "") && !matchedLatestUser && fedAt.IsZero() && score < 400 {
			continue
		}
		if reason == "" {
			reason = "来自关联钉钉消息"
		}
		cand := &scoredLC{lc: lc, score: score, fedAt: fedAt, updatedAt: lc.UpdatedAt, reason: reason}
		if best == nil ||
			cand.score > best.score ||
			(cand.score == best.score && cand.fedAt.After(best.fedAt)) ||
			(cand.score == best.score && cand.fedAt.Equal(best.fedAt) && cand.updatedAt.After(best.updatedAt)) {
			best = cand
		}
	}
	if best != nil {
		return best.lc, best.reason
	}
	if origCID == "" && origMsgID == "" {
		if lc := latestConfirmedDingTalkLinkedContext(task); lc != nil {
			return lc, "来自关联钉钉消息"
		}
	}
	return nil, ""
}

func latestConfirmedDingTalkLinkedContext(task *domain.Task) *domain.LinkedContext {
	if task == nil || len(task.LinkedContexts) == 0 {
		return nil
	}
	var best *domain.LinkedContext
	for i := range task.LinkedContexts {
		lc := &task.LinkedContexts[i]
		if !strings.EqualFold(strings.TrimSpace(lc.Kind), "dingtalk") {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(lc.State), "confirmed") {
			continue
		}
		if strings.TrimSpace(lc.CID) == "" && strings.TrimSpace(lc.Channel) == "" && strings.TrimSpace(lc.Author) == "" {
			continue
		}
		if best == nil || lc.UpdatedAt.After(best.UpdatedAt) {
			best = lc
		}
	}
	return best
}

// ResolveDingTalkReplyContext inspects a task and resolves exact DingTalk conversation type (group/dm),
// original message quote details, sender openDingTalkId, smart inferred targets/@mentions, group members,
// and the agent's freshest reply draft.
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

	extracted := ExtractLatestAgentReplyDraft(task)
	out.SuggestedDraft = extracted.Draft
	out.DraftSource = extracted.Source
	out.DraftSourceNote = extracted.SourceNote
	out.DraftRevision = extracted.Revision
	out.LatestAgentText = truncate(extracted.LatestTurn, 2400)
	out.SuggestAutoPolish = extracted.SuggestAutoPolish

	origCID, origMsgID := ParseDingTalkAnchor(task.DingTalkAnchor)
	if origCID == "" {
		origCID, origMsgID = ParseDingTalkAnchor(task.ExternalID)
	}
	if origCID == "" {
		origCID, origMsgID = ParseDingTalkAnchor(task.Description)
	}
	cid, msgID := origCID, origMsgID
	fromLinkedCtx := false
	linkedReason := ""
	var linkedCtx *domain.LinkedContext
	if lc, rsn := selectActiveDingTalkLinkedContext(cfg, task, origCID, origMsgID, extracted); lc != nil {
		lcCID, lcMsgID := parseLinkedContextDingTalkAnchor(lc)
		linkedCtx = lc
		fromLinkedCtx = true
		linkedReason = rsn
		if lcCID != "" {
			cid = lcCID
		}
		msgID = lcMsgID
		// Do not inherit the older original task's sender ID/name when replying to a follow-up linked message.
		out.RefSenderID = ""
		out.RefSenderName = strings.TrimSpace(lc.Author)
	}
	out.RefConvID = cid
	out.RefMsgID = msgID
	if out.DraftRevision != "" && out.RefMsgID != "" {
		out.DraftRevision = shortDraftRevision(out.DraftSource+"|"+out.RefMsgID, out.SuggestedDraft)
	}

	bin := FindDWSBinary(cfg.DWSPath)
	isDingTalkOrigin := task.Source == domain.SourceDingTalkDida || cid != "" || msgID != "" || linkedCtx != nil

	cachedDir := func() domain.DingTalkDirectory {
		dtDirMu.Lock()
		people := mergeDingTalkPeopleLists(dtDirCache.People, dtKnownPeople)
		groups := append([]domain.DingTalkGroupOption(nil), dtDirCache.Groups...)
		dtDirMu.Unlock()
		return domain.DingTalkDirectory{Groups: groups, People: people}
	}

	loadDir := func() domain.DingTalkDirectory {
		snap := cachedDir()
		if bin == "" {
			return snap
		}
		// If cache is already warm, return instantaneously; if cold, join singleflight with a tight 3.5s budget
		// so modal open stays snappy (UI also triggers listDingTalkDirectory in parallel and backfills IDs on finish).
		dCtx, dCancel := context.WithTimeout(ctx, 3500*time.Millisecond)
		defer dCancel()
		if dir, err := ListDingTalkDirectory(dCtx, cfg, false); err == nil {
			return dir
		}
		return cachedDir()
	}

	if isDingTalkOrigin {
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
		} else if linkedCtx != nil && out.RefText == "" {
			out.RefText = truncate(cleanLinkedContextQuoteText(firstNonEmptyStr(linkedCtx.Detail, linkedCtx.Summary)), 1200)
		}

		isDM := false
		if hasConv {
			isDM = singleChat
		} else if (!fromLinkedCtx || (origCID != "" && cid == origCID)) && (strings.EqualFold(task.DingTalkConvType, "dm") || strings.EqualFold(task.DingTalkConvType, "direct")) {
			isDM = true
		} else if (!fromLinkedCtx || (origCID != "" && cid == origCID)) && strings.EqualFold(task.DingTalkConvType, "group") {
			isDM = false
		} else {
			ch := strings.TrimSpace(task.SourceChannel)
			req := strings.TrimSpace(task.SourceRequester)
			if linkedCtx != nil {
				ch = strings.TrimSpace(firstNonEmptyStr(linkedCtx.Channel, ch))
				req = strings.TrimSpace(firstNonEmptyStr(linkedCtx.Author, req))
			}
			if ch == "" || ch == "单聊" || (req != "" && strings.EqualFold(ch, req)) {
				isDM = true
			}
		}

		out.CanQuote = msgID != ""
		if isDM {
			out.SourceMode = "dm"
			out.TargetMode = "dm"
			linkedCh := ""
			if linkedCtx != nil {
				linkedCh = strings.TrimSpace(linkedCtx.Channel)
			}
			out.TargetName = firstNonEmptyStr(out.RefSenderName, convTitle, task.SourceRequester, linkedCh, task.SourceChannel)
			out.TargetID = out.RefSenderID
			if fromLinkedCtx {
				out.TargetReason = firstNonEmptyStr(linkedReason, "来自关联钉钉单聊")
			} else {
				out.TargetReason = "来自原钉钉单聊"
			}
		} else {
			out.SourceMode = "group"
			out.TargetMode = "group"
			linkedCh := ""
			if linkedCtx != nil {
				linkedCh = strings.TrimSpace(linkedCtx.Channel)
			}
			out.TargetName = firstNonEmptyStr(convTitle, linkedCh, task.SourceChannel, cid)
			out.TargetID = cid
			if fromLinkedCtx {
				if out.RefSenderName != "" {
					out.TargetReason = firstNonEmptyStr(linkedReason, "来自关联钉钉群消息") + " · " + out.RefSenderName
				} else {
					out.TargetReason = firstNonEmptyStr(linkedReason, "来自关联钉钉群聊")
				}
			} else {
				out.TargetReason = "来自原钉钉群消息"
			}
			if bin != "" && (cid != "" || out.TargetName != "") {
				mCtx, mCancel := context.WithTimeout(ctx, 7*time.Second)
				members, _ := ListDingTalkGroupMembers(mCtx, cfg, cid, out.TargetName)
				mCancel()
				out.GroupMembers = members
			}
		}
	}

	// Start from instant in-memory cache + known store contacts; only wait on a live directory crawl when needed.
	dir := cachedDir()
	allPeople := mergeDingTalkPeopleLists(out.GroupMembers, dir.People)
	unresolvedPersonHint := false
	for _, ph := range extracted.PersonHints {
		if matchPersonByName(allPeople, ph) == nil {
			unresolvedPersonHint = true
			break
		}
	}
	unresolvedGroupHint := false
	for _, gh := range extracted.GroupHints {
		if matchGroupByName(dir.Groups, gh) == nil {
			unresolvedGroupHint = true
			break
		}
	}
	needLiveDir := unresolvedGroupHint ||
		(unresolvedPersonHint && (extracted.WantMode == "dm" || out.SourceMode != "group" || len(out.GroupMembers) == 0 || (extracted.Heading != "" && extracted.WantMode != "group"))) ||
		(out.SourceMode == "none" && (len(dir.Groups) == 0 || (strings.TrimSpace(task.SourceRequester) != "" && matchPersonByName(allPeople, task.SourceRequester) == nil))) ||
		(out.TargetMode == "dm" && out.TargetID == "" && out.TargetName != "" && matchPersonByName(allPeople, out.TargetName) == nil)
	if needLiveDir {
		dir = loadDir()
		allPeople = mergeDingTalkPeopleLists(out.GroupMembers, dir.People)
	}

	switchedGroup := false
	if len(extracted.GroupHints) > 0 {
		for _, gh := range extracted.GroupHints {
			if mg := matchGroupByName(dir.Groups, gh); mg != nil {
				if mg.ID != out.TargetID {
					switchedGroup = true
					out.TargetMode = "group"
					out.TargetName = mg.Name
					out.TargetID = mg.ID
					out.CanQuote = out.RefMsgID != "" && out.RefConvID != "" && out.RefConvID == mg.ID
					out.TargetReason = "识别自最新回复草稿（群聊）"
					if bin != "" {
						mCtx, mCancel := context.WithTimeout(ctx, 5*time.Second)
						members, _ := ListDingTalkGroupMembers(mCtx, cfg, mg.ID, mg.Name)
						mCancel()
						out.GroupMembers = members
						allPeople = mergeDingTalkPeopleLists(out.GroupMembers, dir.People)
					}
				}
				break
			}
		}
	}

	var unmatchedPersonFallback string
	if len(extracted.PersonHints) > 0 {
		primaryHint := extracted.PersonHints[0]
		matchedInGroup := matchPersonByName(out.GroupMembers, primaryHint)
		matchedAny := matchedInGroup
		if matchedAny == nil {
			matchedAny = matchPersonByName(allPeople, primaryHint)
		}

		shouldSwitchToDM := false
		if extracted.WantMode == "dm" {
			shouldSwitchToDM = true
		} else if out.SourceMode != "group" && extracted.WantMode != "group" {
			if matchedAny != nil {
				shouldSwitchToDM = true
			} else {
				// Defer unmatched hint until after SourceChannel/SourceRequester fallback runs.
				unmatchedPersonFallback = primaryHint
			}
		} else if out.SourceMode == "group" && len(out.GroupMembers) > 0 && extracted.Heading != "" && extracted.WantMode != "group" && matchedInGroup == nil && matchedAny != nil {
			shouldSwitchToDM = true
		}

		if shouldSwitchToDM {
			out.TargetMode = "dm"
			if matchedAny != nil {
				out.TargetName = firstNonEmptyStr(matchedAny.Name, matchedAny.DisplayName, primaryHint)
				out.TargetID = matchedAny.OpenDingTalkID
			} else {
				out.TargetName = primaryHint
				out.TargetID = ""
			}
			origDMName := firstNonEmptyStr(out.RefSenderName, task.SourceRequester)
			isSameDMName := out.SourceMode == "dm" && origDMName != "" && strings.EqualFold(strings.TrimSpace(out.TargetName), origDMName)
			if out.TargetID == "" && isSameDMName && out.RefSenderID != "" {
				out.TargetID = out.RefSenderID
			}
			sameDM := false
			if out.SourceMode == "dm" && out.RefMsgID != "" {
				if out.RefSenderID != "" && out.TargetID != "" {
					sameDM = out.TargetID == out.RefSenderID
				} else if isSameDMName {
					sameDM = true
					if out.RefSenderID == "" && out.TargetID != "" {
						out.RefSenderID = out.TargetID
					}
				}
			}
			out.CanQuote = sameDM
			out.TargetReason = "识别自最新回复草稿（单聊 · " + out.TargetName + "）"
		}
	}

	if out.TargetName == "" && out.SourceMode == "none" {
		if ch := strings.TrimSpace(task.SourceChannel); ch != "" {
			if mg := matchGroupByName(dir.Groups, ch); mg != nil {
				out.TargetMode = "group"
				out.TargetName = mg.Name
				out.TargetID = mg.ID
				out.TargetReason = "匹配来源群聊"
				if bin != "" {
					mCtx, mCancel := context.WithTimeout(ctx, 5*time.Second)
					members, _ := ListDingTalkGroupMembers(mCtx, cfg, mg.ID, mg.Name)
					mCancel()
					out.GroupMembers = members
				}
			}
		}
		if out.TargetName == "" {
			if req := strings.TrimSpace(task.SourceRequester); req != "" {
				if mp := matchPersonByName(allPeople, req); mp != nil {
					out.TargetMode = "dm"
					out.TargetName = firstNonEmptyStr(mp.Name, mp.DisplayName, req)
					out.TargetID = mp.OpenDingTalkID
					out.TargetReason = "匹配任务提出人（单聊）"
				}
			}
		}
		if out.TargetName == "" && unmatchedPersonFallback != "" {
			out.TargetMode = "dm"
			out.TargetName = unmatchedPersonFallback
			out.TargetID = ""
			out.TargetReason = "识别自最新回复草稿（单聊 · " + out.TargetName + "）"
		}
	}

	if out.TargetMode == "dm" && out.TargetID == "" && out.TargetName != "" {
		if mp := matchPersonByName(allPeople, out.TargetName); mp != nil && mp.OpenDingTalkID != "" {
			out.TargetID = mp.OpenDingTalkID
			if strings.TrimSpace(mp.Name) != "" {
				out.TargetName = mp.Name
			}
			if out.SourceMode == "dm" && out.RefSenderID == "" && strings.EqualFold(strings.TrimSpace(out.TargetName), firstNonEmptyStr(out.RefSenderName, task.SourceRequester)) {
				out.RefSenderID = mp.OpenDingTalkID
			}
		}
	}

	if out.TargetMode == "group" {
		var mentions []domain.DingTalkMention
		seenAt := map[string]bool{}
		addMention := func(oid, name string) {
			oid = strings.TrimSpace(oid)
			if oid == "" || seenAt[oid] {
				return
			}
			seenAt[oid] = true
			mentions = append(mentions, domain.DingTalkMention{
				OpenDingTalkID: oid,
				Name:           strings.TrimSpace(name),
			})
		}
		mentionPool := out.GroupMembers
		if len(mentionPool) == 0 {
			mentionPool = allPeople
		}
		for _, hint := range extracted.PersonHints {
			if mp := matchPersonByName(mentionPool, hint); mp != nil {
				addMention(mp.OpenDingTalkID, firstNonEmptyStr(mp.Name, mp.DisplayName, hint))
			}
		}
		sameOrigGroup := !switchedGroup && out.SourceMode == "group" && (out.TargetID == "" || out.RefConvID == "" || out.TargetID == out.RefConvID)
		if sameOrigGroup {
			fallbackName := task.SourceRequester
			if fromLinkedCtx && out.RefSenderName != "" {
				fallbackName = out.RefSenderName
			}
			if out.RefSenderID != "" {
				nm := out.RefSenderName
				for _, m := range out.GroupMembers {
					if m.OpenDingTalkID == out.RefSenderID {
						nm = firstNonEmptyStr(m.Name, m.DisplayName, nm)
						break
					}
				}
				addMention(out.RefSenderID, firstNonEmptyStr(nm, fallbackName))
			} else if matched := matchPersonByName(mentionPool, firstNonEmptyStr(out.RefSenderName, fallbackName)); matched != nil {
				out.RefSenderID = matched.OpenDingTalkID
				addMention(matched.OpenDingTalkID, firstNonEmptyStr(matched.Name, matched.DisplayName))
			}
		}
		if len(mentions) > 0 {
			out.DefaultMentions = mentions
			cp := mentions[0]
			out.DefaultMention = &cp
			if out.TargetReason != "" && len(extracted.PersonHints) > 0 && !strings.Contains(out.TargetReason, "@") {
				out.TargetReason += " · 自动 @" + mentions[0].Name
			}
		}
	}

	// Build selectable quote candidates for multi-round threads in the same conversation (only shown in UI when >=2).
	if out.CanQuote && out.RefMsgID != "" && out.RefConvID != "" {
		selfSet := dingTalkSelfAliasTokenSet(cfg)
		candPool := out.GroupMembers
		if len(candPool) == 0 {
			candPool = allPeople
		}
		seenMsg := map[string]bool{}
		var cands []domain.DingTalkQuoteCandidate
		addCand := func(c domain.DingTalkQuoteCandidate) {
			if c.MsgID == "" || seenMsg[c.MsgID] {
				return
			}
			seenMsg[c.MsgID] = true
			if c.SenderID == "" && c.SenderName != "" {
				if mp := matchPersonByName(candPool, c.SenderName); mp != nil {
					c.SenderID = mp.OpenDingTalkID
				}
			}
			cands = append(cands, c)
		}
		defaultLbl := "原消息"
		defaultOcc := ""
		if fromLinkedCtx && linkedCtx != nil {
			defaultLbl = "本轮追问"
			if linkedReason == "回复最新关联进展" {
				defaultLbl = "关联进展"
			}
			defaultOcc = strings.TrimSpace(linkedCtx.OccurredAt)
		}
		if out.RefSenderName != "" {
			defaultLbl += " · " + out.RefSenderName
		}
		if defaultOcc != "" {
			defaultLbl += " (" + defaultOcc + ")"
		}
		addCand(domain.DingTalkQuoteCandidate{
			ID:         out.RefMsgID,
			ConvID:     out.RefConvID,
			MsgID:      out.RefMsgID,
			SenderID:   out.RefSenderID,
			SenderName: out.RefSenderName,
			Text:       out.RefText,
			OccurredAt: defaultOcc,
			Label:      defaultLbl,
			IsDefault:  true,
		})
		// Add other confirmed non-self DingTalk linked contexts in the same conversation (newest first).
		var otherLCs []*domain.LinkedContext
		for i := range task.LinkedContexts {
			lc := &task.LinkedContexts[i]
			if !strings.EqualFold(strings.TrimSpace(lc.Kind), "dingtalk") || !strings.EqualFold(strings.TrimSpace(lc.State), "confirmed") {
				continue
			}
			lcCID, lcMsg := parseLinkedContextDingTalkAnchor(lc)
			if lcMsg == "" || lcMsg == out.RefMsgID || (lcCID != "" && lcCID != out.RefConvID) {
				continue
			}
			if isSelfDingTalkAuthor(lc.Author, selfSet) {
				continue
			}
			otherLCs = append(otherLCs, lc)
		}
		sort.SliceStable(otherLCs, func(i, j int) bool {
			return otherLCs[i].UpdatedAt.After(otherLCs[j].UpdatedAt)
		})
		for _, lc := range otherLCs {
			if len(cands) >= 4 {
				break
			}
			lcCID, lcMsg := parseLinkedContextDingTalkAnchor(lc)
			if lcCID == "" {
				lcCID = out.RefConvID
			}
			lbl := "关联进展"
			if au := strings.TrimSpace(lc.Author); au != "" {
				lbl += " · " + au
			}
			if occ := strings.TrimSpace(lc.OccurredAt); occ != "" {
				lbl += " (" + occ + ")"
			}
			addCand(domain.DingTalkQuoteCandidate{
				ID:         lcMsg,
				ConvID:     lcCID,
				MsgID:      lcMsg,
				SenderName: strings.TrimSpace(lc.Author),
				Text:       truncate(cleanLinkedContextQuoteText(firstNonEmptyStr(lc.Detail, lc.Summary)), 800),
				OccurredAt: strings.TrimSpace(lc.OccurredAt),
				Label:      lbl,
			})
		}
		// Add original task anchor as fallback option when default switched to a linked follow-up.
		if origMsgID != "" && origMsgID != out.RefMsgID && (origCID == "" || origCID == out.RefConvID) {
			origLbl := "原消息"
			if rq := strings.TrimSpace(task.SourceRequester); rq != "" {
				origLbl += " · " + rq
			}
			addCand(domain.DingTalkQuoteCandidate{
				ID:         origMsgID,
				ConvID:     firstNonEmptyStr(origCID, out.RefConvID),
				MsgID:      origMsgID,
				SenderID:   strings.TrimSpace(task.DingTalkSenderID),
				SenderName: strings.TrimSpace(task.SourceRequester),
				Text:       truncate(extractTaskOriginalQuoteText(task), 800),
				Label:      origLbl,
			})
		}
		if len(cands) >= 2 {
			out.QuoteCandidates = cands
		}
	}

	if out.TargetName == "" {
		out.SuggestedTargets = inferSuggestedDingTalkTargets(cfg, task, extracted, dir, allPeople)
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

func isASCIIIdentOrEmailChar(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
		r == '_' || r == '.' || r == '-' || r == '+' || r == '%'
}

func isMentionBoundaryBefore(s string, pos int) bool {
	if pos <= 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:pos])
	return !isASCIIIdentOrEmailChar(r)
}

func isMentionBoundaryAfter(s string, end int, name string) bool {
	if end >= len(s) {
		return true
	}
	nextR, _ := utf8.DecodeRuneInString(s[end:])
	lastNameR, _ := utf8.DecodeLastRuneInString(name)
	// If the mention name ends with an ASCII letter/digit, only block adjacent ASCII ident chars
	// (so "@Alice请看" matches while "@AliceSmith" does not).
	if lastNameR < 128 {
		return !((nextR >= 'a' && nextR <= 'z') || (nextR >= 'A' && nextR <= 'Z') || (nextR >= '0' && nextR <= '9') || nextR == '_')
	}
	return !(unicode.IsLetter(nextR) || unicode.IsDigit(nextR) || nextR == '_')
}

// matchPrefixFoldRuneAligned checks whether `s` begins with `needle` (case-insensitive via strings.EqualFold)
// and returns the exact byte length consumed in `s`, avoiding byte-offset drift from Unicode case folding (e.g. 'İ').
func matchPrefixFoldRuneAligned(s, needle string) (int, bool) {
	nRunes := []rune(needle)
	off := 0
	for _, nr := range nRunes {
		if off >= len(s) {
			return 0, false
		}
		sr, sz := utf8.DecodeRuneInString(s[off:])
		if sr == utf8.RuneError && sz == 1 {
			return 0, false
		}
		if sr != nr && !strings.EqualFold(string(sr), string(nr)) {
			return 0, false
		}
		off += sz
	}
	return off, true
}

func replaceMentionLiteralInPlace(text, name, tag string) (string, bool) {
	if name == "" {
		return text, false
	}
	// Try backtick-wrapped `@Name` first, then bare @Name, scanning directly over `text` so slice indices stay exact.
	for _, wrapped := range []bool{true, false} {
		var prefix, needle string
		if wrapped {
			prefix = "`@"
			needle = "`@" + name + "`"
		} else {
			prefix = "@"
			needle = "@" + name
		}
		searchFrom := 0
		for searchFrom < len(text) {
			rel := strings.Index(text[searchFrom:], prefix)
			if rel < 0 {
				break
			}
			pos := searchFrom + rel
			if matchLen, ok := matchPrefixFoldRuneAligned(text[pos:], needle); ok {
				end := pos + matchLen
				okBefore := wrapped || isMentionBoundaryBefore(text, pos)
				okAfter := wrapped || isMentionBoundaryAfter(text, end, name)
				if okBefore && okAfter {
					return text[:pos] + tag + text[end:], true
				}
			}
			searchFrom = pos + len(prefix)
		}
	}
	return text, false
}

func ensureMentionPlaceholders(content string, mentions []domain.DingTalkMention) string {
	if len(mentions) == 0 {
		return content
	}
	type mentionItem struct {
		id       string
		tag      string
		variants []string
		matched  bool
	}
	items := make([]*mentionItem, 0, len(mentions))
	seenID := map[string]bool{}
	for _, m := range mentions {
		id := strings.TrimSpace(m.OpenDingTalkID)
		if id == "" || seenID[id] {
			continue
		}
		seenID[id] = true
		tag := "<@" + id + ">"
		it := &mentionItem{
			id:      id,
			tag:     tag,
			matched: strings.Contains(content, tag),
		}
		cand := strings.TrimSpace(m.Name)
		if cand != "" {
			seenV := map[string]bool{}
			addV := func(v string) {
				v = strings.TrimSpace(v)
				if v == "" || seenV[strings.ToLower(v)] {
					return
				}
				seenV[strings.ToLower(v)] = true
				it.variants = append(it.variants, v)
			}
			addV(cand)
			if idx := strings.IndexAny(cand, "(（"); idx > 0 {
				base := strings.TrimSpace(cand[:idx])
				_, sz := utf8.DecodeRuneInString(cand[idx:])
				inner := strings.Trim(strings.TrimSpace(cand[idx+sz:]), ")）")
				if base != "" && inner != "" {
					addV(base + "(" + inner + ")")
					addV(base + "（" + inner + "）")
				}
				addV(base)
				addV(inner)
			}
		}
		items = append(items, it)
	}

	// Replace longest candidate names first across all mentions so "@张三丰" is matched before "@张三".
	type candidate struct {
		item *mentionItem
		name string
		rlen int
	}
	var cands []candidate
	for _, it := range items {
		if it.matched {
			continue
		}
		for _, v := range it.variants {
			cands = append(cands, candidate{item: it, name: v, rlen: utf8.RuneCountInString(v)})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].rlen > cands[j].rlen })

	out := content
	for _, c := range cands {
		if c.item.matched {
			continue
		}
		if next, ok := replaceMentionLiteralInPlace(out, c.name, c.item.tag); ok {
			out = next
			c.item.matched = true
		}
	}

	var missing []string
	for _, it := range items {
		if !it.matched {
			missing = append(missing, it.tag)
		}
	}
	if len(missing) == 0 {
		return out
	}
	return strings.Join(missing, " ") + " " + out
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

func cleanAttachmentExt(name string) string {
	ext := filepath.Ext(strings.TrimSpace(name))
	if idx := strings.IndexAny(ext, "?#"); idx >= 0 {
		ext = ext[:idx]
	}
	return strings.ToLower(ext)
}

func isSVGAttachment(name, mimeType string) bool {
	if strings.Contains(strings.ToLower(strings.TrimSpace(mimeType)), "svg") {
		return true
	}
	ext := cleanAttachmentExt(name)
	return ext == ".svg" || ext == ".svgz"
}

func looksLikeSVGBytes(data []byte) bool {
	head := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if len(head) > 1024 {
		head = head[:1024]
	}
	s := strings.ToLower(strings.TrimSpace(string(head)))
	if strings.HasPrefix(s, "<svg") || strings.HasPrefix(s, "<!doctype svg") {
		return true
	}
	return (strings.HasPrefix(s, "<?xml") || strings.HasPrefix(s, "<!--")) && strings.Contains(s, "<svg")
}

func localFileLooksLikeSVG(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 1024)
	n, _ := f.Read(buf)
	return n > 0 && looksLikeSVGBytes(buf[:n])
}

// IsDingTalkImageFile reports whether a filename or MIME type should be sent as an inline raster image in DingTalk.
// SVG files are treated as regular file attachments because DingTalk's markdown image uploader expects raster formats.
func IsDingTalkImageFile(name, mimeType string) bool {
	if isSVGAttachment(name, mimeType) {
		return false
	}
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if strings.HasPrefix(mt, "image/") {
		return true
	}
	switch cleanAttachmentExt(name) {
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
			cachedPeople := mergeDingTalkPeopleLists(dtDirCache.People, dtKnownPeople)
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
			isImg := !isSVGAttachment(dispName, att.MimeType) && !isSVGAttachment(base, att.MimeType) && (att.IsImage || IsDingTalkImageFile(dispName, att.MimeType) || IsDingTalkImageFile(base, att.MimeType))
			if isImg && localFileLooksLikeSVG(localPath) {
				isImg = false
			}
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

		// Decode base64 bytes (extract MIME from optional data URL prefix)
		effMime := strings.TrimSpace(att.MimeType)
		if idx := strings.Index(rawB64, ","); strings.HasPrefix(rawB64, "data:") && idx > 0 {
			if effMime == "" {
				hdr := rawB64[len("data:"):idx]
				if semi := strings.Index(hdr, ";"); semi >= 0 {
					hdr = hdr[:semi]
				}
				effMime = strings.TrimSpace(hdr)
			}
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
		isSVG := isSVGAttachment(dispName, effMime) || looksLikeSVGBytes(data)
		isImg := !isSVG && (att.IsImage || IsDingTalkImageFile(dispName, effMime))
		defaultExt := ""
		if isSVG && filepath.Ext(dispName) == "" {
			defaultExt = ".svg"
		} else if isImg && filepath.Ext(dispName) == "" {
			switch strings.ToLower(strings.TrimSpace(effMime)) {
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
		textWithAt := ensureMentionPlaceholders(content, req.Mentions)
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
	prompt := buildPolishPrompt(cfg, task, req, styleLabel, styleGuide)

	pref := strings.TrimSpace(req.Engine)
	if pref == "" {
		pref = strings.TrimSpace(cfg.PolishAgentStation)
	}
	if pref == "" {
		pref = strings.TrimSpace(cfg.DingTalkAgentStation)
	}

	sysPrompt := "你是简洁专业的中文职场钉钉回复助手，只输出可直接发送到钉钉的纯文本回复正文，分段清晰易读，严禁使用任何 Markdown 语法。"
	temp := 0.4
	if strings.EqualFold(strings.TrimSpace(req.Style), "my_voice") {
		sysPrompt = "请完全代入用户本人的真实钉钉沟通口吻代拟回复，保持与用户历史发言一致的语气、节奏、长短和习惯用词；只输出可直接发送到钉钉的纯文本正文，注意合理分段换行、便于手机快速阅读，严禁使用任何 Markdown 语法，不要出现 AI 腔或客套模板。"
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

func buildPolishPrompt(cfg domain.AppSettings, task *domain.Task, req domain.PolishReplyRequest, styleLabel, styleGuide string) string {
	var b strings.Builder
	isTechStyle := strings.EqualFold(strings.TrimSpace(req.Style), "tech_report")
	b.WriteString("你是钉钉工作消息润色助手。请根据以下任务上下文和草稿，直接输出一条可直接发送到钉钉的最终中文回复正文。\n")
	b.WriteString("视角要求：如果草稿是 AI 助手向我汇报的排查/复盘长文，请自动转换为「我本人发给同事或群里」的自然口吻，先给明确结论（如能否发版、是否需改动、下一步动作），再补最关键的数据或依据；删除 AI 助手自述（如“之前版本漏查了”“已更新本地文档”“SHA-256 校验”“随时告诉我即可”等对内说明）。\n")
	b.WriteString("忠实与精准要求：若下方提供了「本次正在直接回复的最新消息」，必须直接、正面回应这条最新消息里的核心诉求或待确认事项；严禁答非所问地去回答更早期的历史原问题，也严禁编造最新结论中未提及的判断。\n")
	if isTechStyle {
		b.WriteString("篇幅与颗粒度：技术汇报风格可保留关键指标、版本与核心原因，结构清晰，控制在 200～450 字。\n")
	} else {
		b.WriteString("篇幅与颗粒度：日常群聊/工作沟通控制在 80～240 字（信息密集时不超过 300 字），一屏读完；不要把大量底层错误码、英文状态字或内部排查流水账原样堆砌成超长列表，提炼成同事一眼看懂的结论和关键数字。\n")
	}
	if !strings.EqualFold(strings.TrimSpace(req.Style), "one_liner") {
		b.WriteString("排版与可读性要求（非常重要）：\n")
		b.WriteString("- 必须合理分段换行，严禁把整段话或「1. ... 2. ... 3. ...」全部挤在同一行里造成大段密文。\n")
		b.WriteString("- 当内容超过 2 句或包含多个要点时，优先采用清晰结构：首行单独一句直接给结论 → 空一行后逐条换行列出关键要点（每条独占一行，用 1. / 2. / 3. 或 • 开头，每条只说一个重点） → 如有待确认或下一步动作，再空一行单独收尾。\n")
		b.WriteString("- 如果 1～2 句短话就能说清楚，自然输出即可，不要为凑格式强行分点。\n")
	}
	b.WriteString("要求：只输出最终回复正文，不要加引号、不要写“好的/以下是润色结果”等前后缀；系统会自动挂载钉钉原生 @ 提醒和引用，正文开头无需重复手写 @姓名。\n")
	b.WriteString("格式要求：必须输出纯文本，严禁使用任何 Markdown 语法（不要出现 # 标题、** 加粗、` 反引号、``` 代码块、--- 分隔线、Markdown 表格、HTML <br> 或 [文字](链接) 语法）；分点统一用独立的换行行首 `1. ` / `2. ` 或 `• `。\n\n")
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
	if len(req.Mentions) > 0 {
		var cleanMentions []string
		for _, m := range req.Mentions {
			if s := strings.TrimSpace(m); s != "" {
				cleanMentions = append(cleanMentions, s)
			}
		}
		if len(cleanMentions) > 0 {
			b.WriteString("【群内已自动挂载的 @对象】" + strings.Join(cleanMentions, "、") + "（发送时会自动带原生 @，正文无需重复手写 @）\n")
		}
	}

	var extracted AgentReplyDraftExtraction
	if task != nil {
		extracted = ExtractLatestAgentReplyDraft(task)
	}

	// Determine the exact latest message this turn is replying to (caller-selected quote > active fed LinkedContext > latest USER step).
	replyRefSender := strings.TrimSpace(req.RefSenderName)
	replyRefText := strings.TrimSpace(req.RefText)
	latestUserTurn := ""
	if task != nil {
		latestUserTurn = extractLatestUserTurnFromSteps(task.Steps)
		if replyRefText == "" {
			origCID, origMsgID := ParseDingTalkAnchor(task.DingTalkAnchor)
			if lc, _ := selectActiveDingTalkLinkedContext(cfg, task, origCID, origMsgID, extracted); lc != nil {
				if replyRefSender == "" {
					replyRefSender = strings.TrimSpace(lc.Author)
				}
				replyRefText = cleanLinkedContextQuoteText(firstNonEmptyStr(lc.Detail, lc.Summary))
			}
		}
	}
	if replyRefText != "" || latestUserTurn != "" {
		b.WriteString("\n【本次正在直接回复的最新消息（请正面回应此消息）】\n")
		if replyRefSender != "" {
			b.WriteString("- 对方：" + replyRefSender + "\n")
		}
		if replyRefText != "" {
			b.WriteString("- 消息内容：" + truncate(replyRefText, 500) + "\n")
		}
		if latestUserTurn != "" && !strings.Contains(latestUserTurn, replyRefText) {
			b.WriteString("- 本轮追问上下文：" + truncate(latestUserTurn, 420) + "\n")
		}
	}

	if task != nil {
		b.WriteString("\n【智能体最新一轮结论（本次回复的核心事实依据）】\n")
		if extracted.Draft != "" && extracted.Source == "reply_block" {
			b.WriteString("- 智能体最新起草的回复：" + truncate(extracted.Draft, 1200) + "\n")
			if (isTechStyle || len([]rune(extracted.Draft)) < 120) && strings.TrimSpace(task.Summary) != "" && !strings.Contains(extracted.Draft, strings.TrimSpace(task.Summary)) {
				b.WriteString("- 补充背景摘要：" + truncate(task.Summary, 600) + "\n")
			}
		} else if extracted.LatestTurn != "" {
			b.WriteString("- 智能体最新一轮输出：" + truncate(extracted.LatestTurn, 1600) + "\n")
			if (isTechStyle || len([]rune(extracted.LatestTurn)) < 120) && strings.TrimSpace(task.Summary) != "" && !strings.Contains(extracted.LatestTurn, strings.TrimSpace(task.Summary)) {
				b.WriteString("- 补充背景摘要：" + truncate(task.Summary, 600) + "\n")
			}
		} else if task.Summary != "" {
			b.WriteString("- 执行结果摘要：" + truncate(task.Summary, 1200) + "\n")
		}
		if task.VerifyResult != "" {
			b.WriteString("- 验证结果：" + truncate(task.VerifyResult, 240) + "\n")
		}

		b.WriteString("\n【历史原任务背景（仅作背景参考；若与上方「本次正在直接回复的最新消息」不同，切勿改答早期旧问题）】\n")
		b.WriteString("- 任务标题：" + task.Title + "\n")
		if task.SourceChannel != "" {
			b.WriteString("- 来源群聊/项目：" + task.SourceChannel + "\n")
		}
		if task.SourceRequester != "" && !strings.EqualFold(strings.TrimSpace(task.SourceRequester), replyRefSender) {
			b.WriteString("- 初始建单人：" + task.SourceRequester + "\n")
		}
		if task.Description != "" && replyRefText == "" {
			b.WriteString("- 初始任务内容：" + truncate(task.Description, 360) + "\n")
		}
	}
	if strings.TrimSpace(req.Draft) != "" {
		b.WriteString("\n【待润色草稿】\n" + strings.TrimSpace(req.Draft) + "\n")
	} else {
		b.WriteString("\n【待润色草稿】未提供草稿，请结合上述最新消息与智能体最新结论起草一条恰当的钉钉回复。\n")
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
	s, _ = convertMarkdownTablesForDingTalk(s)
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

var reDTInlineNumberedItem = regexp.MustCompile(`([。！？；：:\s])([1-9])(?:\.\s+|、\s*)(\S)`)

// expandInlineNumberedListForDingTalk splits flattened inline numbered lists (e.g. "结论。1. ... 2. ... 3. ...")
// onto clean individual lines so DingTalk replies never collapse into a dense wall of text.
func expandInlineNumberedListForDingTalk(s string) string {
	lines := strings.Split(s, "\n")
	changed := false
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		hasOne := strings.Contains(ln, "1.") || strings.Contains(ln, "1、")
		hasTwo := strings.Contains(ln, "2.") || strings.Contains(ln, "2、")
		if utf8.RuneCountInString(ln) < 24 || !hasOne || !hasTwo {
			out = append(out, ln)
			continue
		}
		// Locate a strictly sequential inline 1., 2., (3., ...) run starting at col 0 or after sentence/space boundary.
		var cuts []int
		expected := 1
		trimmed := strings.TrimLeft(ln, " \t")
		if strings.HasPrefix(trimmed, "1. ") || strings.HasPrefix(trimmed, "1、") {
			cuts = append(cuts, len(ln)-len(trimmed))
			expected = 2
		}
		matches := reDTInlineNumberedItem.FindAllStringSubmatchIndex(ln, -1)
		for _, m := range matches {
			if len(cuts) > 0 && m[4] <= cuts[len(cuts)-1] {
				continue
			}
			numStr := ln[m[4]:m[5]]
			if expected <= 9 && len(numStr) == 1 && numStr[0] == byte('0'+expected) {
				// Cut right before the digit (preserving preceding sentence punctuation on the prior line).
				cuts = append(cuts, m[4])
				expected++
			}
		}
		if len(cuts) < 2 {
			out = append(out, ln)
			continue
		}
		changed = true
		lead := strings.TrimSpace(ln[:cuts[0]])
		if lead != "" {
			out = append(out, lead, "")
		}
		for i, start := range cuts {
			end := len(ln)
			if i+1 < len(cuts) {
				end = cuts[i+1]
			}
			item := strings.TrimSpace(ln[start:end])
			if item != "" {
				out = append(out, item)
			}
		}
	}
	if !changed {
		return s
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
	return expandInlineNumberedListForDingTalk(StripMarkdownForDingTalk(s))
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
