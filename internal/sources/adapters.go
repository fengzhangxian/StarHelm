package sources

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/probe"
)

// FetchResult holds tasks plus per-project completeness metadata so partial sync errors
// or excluded lists never falsely mark live tasks as closed at source (§4.2).
type FetchResult struct {
	Tasks           []domain.Task
	FetchedProjects map[string]bool // project IDs successfully fetched in full
	Complete        bool            // true when every eligible project succeeded
}

// SourceAdapter abstracts fetching tasks, verified writebacks, and two-way create/update for one external source.
type SourceAdapter interface {
	ID() string
	Name() string
	FetchOpen(ctx context.Context, cfg domain.AppSettings) (FetchResult, error)
	Writeback(ctx context.Context, cfg domain.AppSettings, task domain.Task, note string) (manualHint string, err error)
	CreateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.Task, error)
	UpdateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) error
}

// TaskManagerAdapter provides direct comment, workflow/member metadata, and remote close operations so users
// can inspect, comment, edit, and close tasks directly inside StarHelm without switching platforms.
type TaskManagerAdapter interface {
	FetchComments(ctx context.Context, cfg domain.AppSettings, task domain.Task) ([]domain.TaskComment, error)
	AddComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, content string) (domain.TaskComment, error)
	FetchTaskMeta(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.TaskRemoteMeta, error)
	CloseRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task, note, targetStatusID, targetStatusName string) (resolvedID, resolvedName string, err error)
}

// StatusAwareWritebackAdapter is implemented by adapters that support selecting a specific target workflow status during review writeback.
type StatusAwareWritebackAdapter interface {
	WritebackWithStatus(ctx context.Context, cfg domain.AppSettings, task domain.Task, note, targetStatusID, targetStatusName string) (resolvedID, resolvedName, manualHint string, err error)
}

// CommentMutatorAdapter is optionally implemented by adapters that support editing or deleting comments.
type CommentMutatorAdapter interface {
	UpdateComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, commentID, newContent string) (updated domain.TaskComment, remoteSynced bool, notice string, err error)
	DeleteComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, commentID string) (remoteSynced bool, notice string, err error)
}

// RemoteTaskStateKind classifies the verified remote state of a task that was absent from FetchOpen.
type RemoteTaskStateKind string

const (
	RemoteStateUnknown    RemoteTaskStateKind = "unknown"    // Network/API error during single-item lookup
	RemoteStateCompleted  RemoteTaskStateKind = "completed"  // Verified closed/completed/fixed/cancelled at source
	RemoteStateDeleted    RemoteTaskStateKind = "deleted"    // Verified deleted / recycled / 404 not found
	RemoteStateReassigned RemoteTaskStateKind = "reassigned" // Still open, but reassigned to another user
	RemoteStateFiltered   RemoteTaskStateKind = "filtered"   // Still open & mine, excluded by current Settings filter
	RemoteStateOpen       RemoteTaskStateKind = "open"       // Still open & matches filter (transient list miss)
)

// RemoteTaskInspection carries the exact verified remote truth for a missing task.
type RemoteTaskInspection struct {
	Kind       RemoteTaskStateKind
	StatusID   string
	StatusName string
	Assignee   string
	AssigneeID string
	Reason     string
}

// MissingTaskInspector is optionally implemented by adapters that can verify a single task's exact remote state
// before archiving or notifying the user, preventing vague guesses like "completed or deleted".
type MissingTaskInspector interface {
	InspectMissingTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) RemoteTaskInspection
}

// decodeJSONObjects decodes ANY JSON shape returned by MCP servers:
// 1. Concatenated multi-object stream ("{...}\n{...}") — used by mcp.dida365.com!
// 2. Standard JSON array ("[{...}, {...}]")
// 3. Wrapped object ("{\"projects\":[...]}", "{\"tasks\":[...]}", "{\"items\":[...]}", "{\"data\":[...]}")
func decodeJSONObjects(raw string, wrapKeys ...string) []map[string]any {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	var out []map[string]any
	dec := json.NewDecoder(strings.NewReader(s))
	for {
		var val any
		if err := dec.Decode(&val); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			break
		}
		switch v := val.(type) {
		case []any:
			for _, e := range v {
				if m, ok := e.(map[string]any); ok {
					out = append(out, m)
				}
			}
		case map[string]any:
			unwrapped := false
			for _, k := range wrapKeys {
				val, ok := v[k]
				if !ok || val == nil {
					continue
				}
				switch sub := val.(type) {
				case []any:
					for _, e := range sub {
						if m, ok := e.(map[string]any); ok {
							out = append(out, m)
						}
					}
					unwrapped = true
				case map[string]any:
					// Also unwrap nested items/workitems array inside data/result wrapper, else append single object!
					nestedArr := false
					for _, nk := range []string{"items", "workitems", "workitemTypes", "workItemTypes", "fields", "fieldConfigs", "data"} {
						if arr, ok := sub[nk].([]any); ok {
							for _, e := range arr {
								if m, ok := e.(map[string]any); ok {
									out = append(out, m)
								}
							}
							nestedArr = true
							break
						}
					}
					if !nestedArr {
						out = append(out, sub)
					}
					unwrapped = true
				}
				if unwrapped {
					break
				}
			}
			if !unwrapped {
				out = append(out, v)
			}
		}
	}
	return out
}

func resolveDidaEndpoint(cfg domain.AppSettings) string {
	if ep := strings.TrimSpace(cfg.DidaEndpoint); ep != "" {
		return ep
	}
	if strings.TrimSpace(cfg.DidaToken) != "" || strings.TrimSpace(cfg.DidaMCPHeaders) != "" {
		return "https://mcp.dida365.com"
	}
	didaURL, _ := probe.DiscoverLocalMCPEndpoints()
	return strings.TrimSpace(didaURL)
}

func isOfficialYunxiaoEndpoint(ep string) bool {
	low := strings.ToLower(strings.TrimSpace(ep))
	return strings.HasPrefix(low, "https://openapi-rdc.aliyuncs.com/ai/mcp") ||
		(strings.Contains(low, ".devops.aliyuncs.com/ai/mcp") && strings.HasPrefix(low, "https://"))
}

func resolveYunxiaoEndpoint(cfg domain.AppSettings) string {
	if ep := strings.TrimSpace(cfg.YunxiaoEndpoint); ep != "" {
		return ep
	}
	if strings.TrimSpace(cfg.YunxiaoToken) != "" {
		return domain.OfficialYunxiaoMCPEndpoint
	}
	_, yxURL := probe.DiscoverLocalMCPEndpoints()
	return strings.TrimSpace(yxURL)
}

// newYunxiaoMCPClient creates an MCPClient compatible with BOTH Magpie local hub (yunxiao__ prefixed tools)
// and Alibaba Cloud Yunxiao's official hosted MCP / standalone alibabacloud-devops-mcp-server (unprefixed tools + PAT).
func newYunxiaoMCPClient(endpoint, token string, timeout time.Duration) *MCPClient {
	ep := strings.TrimSpace(endpoint)
	tok := strings.TrimSpace(token)
	c := NewMCPClient(ep, tok, timeout)
	if tok != "" {
		c.WithHeaders(map[string]string{"X-Yunxiao-Token": tok})
	}
	if !strings.Contains(strings.ToLower(ep), "/magpie/") {
		c.WithStripToolPrefix("yunxiao__")
	}
	return c
}

// NewYunxiaoMCPClientForSettings creates a configured Yunxiao MCP client from AppSettings.
func NewYunxiaoMCPClientForSettings(cfg domain.AppSettings, timeout time.Duration) (*MCPClient, error) {
	ep := resolveYunxiaoEndpoint(cfg)
	if ep == "" {
		return nil, errors.New("未配置云效 MCP 地址或令牌")
	}
	return newYunxiaoMCPClient(ep, cfg.YunxiaoToken, timeout), nil
}

// IsSourceConfigured reports whether the user actually configured (or has local auto-discovered) credentials/endpoints
// for an optional external source so virgin machines without Dida365/Yunxiao never spam background network errors.
func IsSourceConfigured(cfg domain.AppSettings, adapterID string) bool {
	switch adapterID {
	case "dida365":
		if !cfg.EffectiveFeatures().Dida365 {
			return false
		}
		ep := resolveDidaEndpoint(cfg)
		if ep == "" {
			return false
		}
		if strings.HasPrefix(ep, "https://mcp.dida365.com") {
			return strings.TrimSpace(cfg.DidaToken) != "" || strings.TrimSpace(cfg.DidaMCPHeaders) != ""
		}
		return true
	case "yunxiao":
		if !cfg.EffectiveFeatures().YunxiaoSource {
			return false
		}
		ep := resolveYunxiaoEndpoint(cfg)
		if ep == "" {
			return false
		}
		if isOfficialYunxiaoEndpoint(ep) {
			return strings.TrimSpace(cfg.YunxiaoToken) != ""
		}
		return true
	default:
		return true
	}
}

func computeDateWindow(preset, customStart, customEnd string) (startISO, endISO, startDay, endDay string) {
	now := time.Now()
	loc := now.Location()
	startOfToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	endOfToday := startOfToday.Add(24*time.Hour - time.Second)

	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "today":
		return startOfToday.Format(time.RFC3339), endOfToday.Format(time.RFC3339), startOfToday.Format("2006-01-02"), endOfToday.Format("2006-01-02")
	case "7d":
		st := startOfToday.AddDate(0, 0, -7)
		en := startOfToday.AddDate(0, 0, 7)
		return st.Format(time.RFC3339), en.Format(time.RFC3339), st.Format("2006-01-02"), en.Format("2006-01-02")
	case "14d":
		st := startOfToday.AddDate(0, 0, -14)
		en := startOfToday.AddDate(0, 0, 14)
		return st.Format(time.RFC3339), en.Format(time.RFC3339), st.Format("2006-01-02"), en.Format("2006-01-02")
	case "30d":
		st := startOfToday.AddDate(0, 0, -30)
		en := startOfToday.AddDate(0, 0, 30)
		return st.Format(time.RFC3339), en.Format(time.RFC3339), st.Format("2006-01-02"), en.Format("2006-01-02")
	case "90d":
		st := startOfToday.AddDate(0, 0, -90)
		en := startOfToday.AddDate(0, 0, 90)
		return st.Format(time.RFC3339), en.Format(time.RFC3339), st.Format("2006-01-02"), en.Format("2006-01-02")
	case "custom":
		sDay := strings.TrimSpace(customStart)
		eDay := strings.TrimSpace(customEnd)
		if sDay != "" {
			if t, err := time.ParseInLocation("2006-01-02", sDay, loc); err == nil {
				startISO = t.Format(time.RFC3339)
				startDay = sDay
			}
		}
		if eDay != "" {
			if t, err := time.ParseInLocation("2006-01-02", eDay, loc); err == nil {
				endISO = t.Add(24*time.Hour - time.Second).Format(time.RFC3339)
				endDay = eDay
			}
		}
		return startISO, endISO, startDay, endDay
	default:
		return "", "", "", ""
	}
}

// =========================================================================
// 1. Dida365 Adapter (Full filter_tasks + completed + DingTalk comments + Two-Way Sync)
// =========================================================================

const (
	didaProjectCacheTTL     = 10 * time.Minute
	didaCommentCacheTTL     = 150 * time.Second
	didaInspectCacheTTL     = 2 * time.Minute
	didaMaxCommentsPerCycle = 4
	didaDefaultRetryAfter   = 120 * time.Second
	didaMinRetryAfter       = 30 * time.Second
	didaMaxRetryAfter       = 15 * time.Minute
)

var didaRetryAfterRe = regexp.MustCompile(`(?i)retry[-_\s]?after\s*[:=]\s*(\d+)`)

// RateLimitError signals that a remote source returned a rate-limit error and entered automatic cooldown.
type RateLimitError struct {
	Until      time.Time
	RetryAfter time.Duration
	Raw        string
}

func (e *RateLimitError) Error() string {
	if e == nil {
		return "接口限流冷却中"
	}
	secs := int(e.RetryAfter.Round(time.Second).Seconds())
	if secs < 1 {
		secs = 1
	}
	return fmt.Sprintf("接口限流冷却中（约 %d 秒后自动恢复）：%s", secs, e.Raw)
}

func parseDidaRateLimit(err error) (bool, time.Duration) {
	if err == nil {
		return false, 0
	}
	var rl *RateLimitError
	if errors.As(err, &rl) {
		return true, rl.RetryAfter
	}
	raw := err.Error()
	low := strings.ToLower(raw)
	isRL := strings.Contains(low, "rate_limit_exceeded") ||
		strings.Contains(low, "rate limit") ||
		strings.Contains(low, "too many requests") ||
		strings.Contains(low, "http 429") ||
		strings.Contains(low, "status 429")
	if !isRL {
		return false, 0
	}
	wait := didaDefaultRetryAfter
	if m := didaRetryAfterRe.FindStringSubmatch(raw); len(m) > 1 {
		if secs, convErr := strconv.Atoi(m[1]); convErr == nil && secs > 0 {
			wait = time.Duration(secs) * time.Second
		}
	}
	if wait < didaMinRetryAfter {
		wait = didaMinRetryAfter
	}
	if wait > didaMaxRetryAfter {
		wait = didaMaxRetryAfter
	}
	return true, wait
}

// DidaSyncHints carries optional caller hints (manual force-refresh & local active-task set) into DidaAdapter
// so 15s real-time polling avoids redundant list_projects and inactive-task get_comment fan-out.
type DidaSyncHints struct {
	ForceRefresh      bool
	HasLocalSnapshot  bool
	ActiveExternalIDs map[string]bool
	KnownExternalIDs  map[string]bool
}

type didaSyncHintsKey struct{}

// WithDidaSyncHints attaches Dida365 sync hints to ctx.
func WithDidaSyncHints(ctx context.Context, hints DidaSyncHints) context.Context {
	return context.WithValue(ctx, didaSyncHintsKey{}, hints)
}

// WithForceDidaRefresh marks ctx as a user-triggered / settings-triggered sync that bypasses caches & cooldown.
func WithForceDidaRefresh(ctx context.Context) context.Context {
	h := getDidaSyncHints(ctx)
	h.ForceRefresh = true
	return context.WithValue(ctx, didaSyncHintsKey{}, h)
}

func getDidaSyncHints(ctx context.Context) DidaSyncHints {
	if ctx == nil {
		return DidaSyncHints{}
	}
	if h, ok := ctx.Value(didaSyncHintsKey{}).(DidaSyncHints); ok {
		return h
	}
	return DidaSyncHints{}
}

type didaProjectCacheEntry struct {
	key       string
	projMaps  []map[string]any
	fetchedAt time.Time
}

type didaCommentCacheEntry struct {
	comments     []string
	modifiedTime string
	fetchedAt    time.Time
}

type didaInspectCacheEntry struct {
	key       string
	info      RemoteTaskInspection
	fetchedAt time.Time
}

type DidaAdapter struct {
	mu               sync.Mutex
	projCache        didaProjectCacheEntry
	commentCacheKey  string
	commentCache     map[string]didaCommentCacheEntry
	inspectCache     map[string]didaInspectCacheEntry
	rateLimitKey     string
	rateLimitedUntil time.Time
	rateLimitReason  string
	nowFn            func() time.Time
}

func (d *DidaAdapter) now() time.Time {
	if d != nil && d.nowFn != nil {
		return d.nowFn()
	}
	return time.Now()
}

// InvalidateCache clears cached project lists, comments, inspection snapshots, and rate-limit cooldown.
func (d *DidaAdapter) InvalidateCache() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.projCache = didaProjectCacheEntry{}
	d.commentCacheKey = ""
	d.commentCache = nil
	d.inspectCache = nil
	d.rateLimitKey = ""
	d.rateLimitedUntil = time.Time{}
	d.rateLimitReason = ""
	d.mu.Unlock()
}

func (d *DidaAdapter) activeCooldown(credKey string, now time.Time) *RateLimitError {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rateLimitKey != credKey || d.rateLimitedUntil.IsZero() {
		return nil
	}
	if !now.Before(d.rateLimitedUntil) {
		d.rateLimitKey = ""
		d.rateLimitedUntil = time.Time{}
		d.rateLimitReason = ""
		return nil
	}
	return &RateLimitError{
		Until:      d.rateLimitedUntil,
		RetryAfter: d.rateLimitedUntil.Sub(now),
		Raw:        d.rateLimitReason,
	}
}

func (d *DidaAdapter) recordRateLimit(credKey string, err error) *RateLimitError {
	isRL, wait := parseDidaRateLimit(err)
	if !isRL {
		return nil
	}
	now := d.now()
	until := now.Add(wait)
	raw := err.Error()
	d.mu.Lock()
	if d.rateLimitKey == credKey && d.rateLimitedUntil.After(until) {
		until = d.rateLimitedUntil
	} else {
		d.rateLimitKey = credKey
		d.rateLimitedUntil = until
		d.rateLimitReason = raw
	}
	d.mu.Unlock()
	return &RateLimitError{
		Until:      until,
		RetryAfter: until.Sub(now),
		Raw:        raw,
	}
}

func (d *DidaAdapter) clearCooldown(credKey string) {
	d.mu.Lock()
	if d.rateLimitKey == credKey {
		d.rateLimitKey = ""
		d.rateLimitedUntil = time.Time{}
		d.rateLimitReason = ""
	}
	d.mu.Unlock()
}

func (d *DidaAdapter) getProjectsCached(ctx context.Context, client *MCPClient, credKey string, forceRefresh bool) ([]map[string]any, bool, error) {
	now := d.now()
	if !forceRefresh {
		d.mu.Lock()
		if d.projCache.key == credKey && len(d.projCache.projMaps) > 0 && now.Sub(d.projCache.fetchedAt) < didaProjectCacheTTL {
			cached := d.projCache.projMaps
			d.mu.Unlock()
			return cached, true, nil
		}
		d.mu.Unlock()
	}
	rawProj, err := client.CallTool(ctx, "list_projects", map[string]any{})
	if err != nil {
		if rl := d.recordRateLimit(credKey, err); rl != nil {
			return nil, false, rl
		}
		return nil, false, err
	}
	projMaps := decodeJSONObjects(rawProj, "projects", "data", "items")
	d.mu.Lock()
	d.projCache = didaProjectCacheEntry{
		key:       credKey,
		projMaps:  projMaps,
		fetchedAt: d.now(),
	}
	d.mu.Unlock()
	return projMaps, false, nil
}

func buildDidaProjectFilter(projMaps []map[string]any, cfg domain.AppSettings) (map[string]string, []string, map[string]bool) {
	projNames := map[string]string{}
	includeSet := toTrimmedSet(cfg.DidaIncludeLists)
	excludeSet := toTrimmedSet(cfg.ExcludedDidaLists)

	var allowedProjectIDs []string
	fetchedProjs := map[string]bool{}
	for _, m := range projMaps {
		id := strAny(m["id"])
		name := strAny(m["name"])
		if id == "" {
			continue
		}
		if name == "" {
			name = id
		}
		projNames[id] = name
		isInbox := strings.EqualFold(id, "inbox") || strings.HasPrefix(strings.ToLower(id), "inbox") || strings.EqualFold(name, "inbox") || strings.Contains(name, "收集箱")
		if isInbox && !cfg.DidaIncludeInbox {
			continue
		}
		if excludeSet[name] || excludeSet[id] {
			continue
		}
		if len(includeSet) > 0 && !includeSet[name] && !includeSet[id] {
			continue
		}
		allowedProjectIDs = append(allowedProjectIDs, id)
		fetchedProjs[id] = true
	}
	return projNames, allowedProjectIDs, fetchedProjs
}

func (d *DidaAdapter) ID() string   { return "dida365" }
func (d *DidaAdapter) Name() string { return "滴答清单" }

func (d *DidaAdapter) FetchOpen(ctx context.Context, cfg domain.AppSettings) (FetchResult, error) {
	ep := resolveDidaEndpoint(cfg)
	if ep == "" {
		return FetchResult{}, errors.New("未配置滴答清单 MCP 端点")
	}
	hdrs := ParseCustomHeaders(cfg.DidaMCPHeaders)
	if strings.TrimSpace(cfg.DidaToken) == "" && hdrs["Authorization"] == "" && strings.HasPrefix(ep, "https://mcp.dida365.com") {
		return FetchResult{}, errors.New("滴答清单未授权：请打开「设置 → 滴答清单」点击浏览器授权登录或填入访问令牌")
	}
	hints := getDidaSyncHints(ctx)
	credKey := mcpSessionCacheKey(ep, cfg.DidaToken, hdrs)
	if !hints.ForceRefresh {
		if rl := d.activeCooldown(credKey, d.now()); rl != nil {
			return FetchResult{}, rl
		}
	}
	client := NewMCPClient(ep, cfg.DidaToken, 20*time.Second).WithHeaders(hdrs)

	// 1. Fetch ALL projects using 10-minute in-memory cache (eliminates 19 redundant list_projects calls / 5min).
	projMaps, usedProjCache, err := d.getProjectsCached(ctx, client, credKey, hints.ForceRefresh)
	if err != nil {
		return FetchResult{}, err
	}
	includeSet := toTrimmedSet(cfg.DidaIncludeLists)
	excludeSet := toTrimmedSet(cfg.ExcludedDidaLists)
	projNames, allowedProjectIDs, fetchedProjs := buildDidaProjectFilter(projMaps, cfg)

	// Build status filter list: 0=undone, 2=completed, -1=abandoned
	wantUndone := len(cfg.DidaStatuses) == 0 || slices.Contains(cfg.DidaStatuses, "undone")
	wantCompleted := slices.Contains(cfg.DidaStatuses, "completed")
	wantAbandoned := slices.Contains(cfg.DidaStatuses, "abandoned")

	var statusInts []int
	if wantUndone {
		statusInts = append(statusInts, 0)
	}
	if wantCompleted {
		statusInts = append(statusInts, 2)
	}
	if wantAbandoned {
		statusInts = append(statusInts, -1)
	}
	if len(statusInts) == 0 {
		statusInts = []int{0}
	}

	startISO, endISO, _, _ := computeDateWindow(cfg.DidaTimeRange, cfg.DidaStartDate, cfg.DidaEndDate)

	// 2. Query via filter_tasks (fast single call across ALL lists including inbox<userId>!)
	filterObj := map[string]any{"status": statusInts}
	if startISO != "" {
		filterObj["startDate"] = startISO
	}
	if endISO != "" {
		filterObj["endDate"] = endISO
	}
	if len(cfg.DidaPriorities) > 0 {
		filterObj["priority"] = cfg.DidaPriorities
	}
	if len(cfg.DidaTags) > 0 {
		filterObj["tag"] = cfg.DidaTags
	}
	// Note: Do NOT pass `kind` to Dida365 server-side filter_tasks — Dida365's backend index stores `kind=null`
	// for tasks created via MCP `create_task`, causing server-side `kind=["TEXT","CHECKLIST"]` to silently drop them!
	// Client-side `kind` filtering at L368 cleanly enforces `cfg.DidaKinds` (excluding NOTE while keeping TEXT/CHECKLIST/empty).
	// Only pass projectIds if user explicitly narrowed lists (passing empty lets filter_tasks return inbox<userId> too!)
	if len(includeSet) > 0 && len(allowedProjectIDs) > 0 {
		filterObj["projectIds"] = allowedProjectIDs
	}

	rawFiltered, fErr := client.CallTool(ctx, "filter_tasks", map[string]any{
		"filter":          filterObj,
		"client_timezone": "Asia/Shanghai",
	})
	var rawTaskMaps []map[string]any
	if fErr == nil {
		d.clearCooldown(credKey)
		rawTaskMaps = decodeJSONObjects(rawFiltered, "tasks", "items", "data")
	} else {
		if rl := d.recordRateLimit(credKey, fErr); rl != nil {
			// Never fan out per-project fallback calls when already rate-limited!
			return FetchResult{}, rl
		}
		// Fallback to per-project get_project_with_undone_tasks when server lacks filter_tasks
		for _, pid := range allowedProjectIDs {
			rt, pErr := client.CallTool(ctx, "get_project_with_undone_tasks", map[string]any{"project_id": pid})
			if pErr != nil {
				if rl := d.recordRateLimit(credKey, pErr); rl != nil {
					return FetchResult{}, rl
				}
				delete(fetchedProjs, pid)
				continue
			}
			for _, tm := range decodeJSONObjects(rt, "tasks", "items", "data") {
				if strAny(tm["projectId"]) == "" {
					tm["projectId"] = pid
				}
				rawTaskMaps = append(rawTaskMaps, tm)
			}
		}
		if len(fetchedProjs) == 0 && len(rawTaskMaps) == 0 {
			return FetchResult{}, fmt.Errorf("滴答任务拉取失败: %w", fErr)
		}
	}

	// If list_projects came from cache and filter_tasks returned a task in a newly created list,
	// refresh list_projects once immediately so new lists show their real name with zero delay.
	if usedProjCache {
		hasUnknownProj := false
		for _, m := range rawTaskMaps {
			pid := strAny(m["projectId"])
			if pid != "" && !strings.HasPrefix(strings.ToLower(pid), "inbox") && projNames[pid] == "" {
				hasUnknownProj = true
				break
			}
		}
		if hasUnknownProj {
			if freshProjs, _, rErr := d.getProjectsCached(ctx, client, credKey, true); rErr == nil {
				projNames, allowedProjectIDs, fetchedProjs = buildDidaProjectFilter(freshProjs, cfg)
			}
		}
	}

	// 3. When user enabled completed status, also call list_completed_tasks_by_date to guarantee completed coverage
	if wantCompleted {
		cStart, cEnd := startISO, endISO
		if cStart == "" {
			now := time.Now()
			cStart = now.AddDate(0, 0, -30).Format(time.RFC3339)
			cEnd = now.Add(24 * time.Hour).Format(time.RFC3339)
		}
		searchObj := map[string]any{"startDate": cStart}
		if cEnd != "" {
			searchObj["endDate"] = cEnd
		}
		if len(includeSet) > 0 && len(allowedProjectIDs) > 0 {
			searchObj["projectIds"] = allowedProjectIDs
		}
		if rawComp, cErr := client.CallTool(ctx, "list_completed_tasks_by_date", map[string]any{
			"search":          searchObj,
			"client_timezone": "Asia/Shanghai",
		}); cErr == nil {
			rawTaskMaps = append(rawTaskMaps, decodeJSONObjects(rawComp, "tasks", "items", "data")...)
		} else {
			d.recordRateLimit(credKey, cErr)
		}
	}

	// Deduplicate raw tasks & apply local list/inbox/kind/priority filters cleanly
	type didaItem struct {
		ID           string
		ProjectID    string
		ProjName     string
		Title        string
		Content      string
		Desc         string
		StartDate    string
		DueDate      string
		CreatedTime  string
		ModifiedTime string
		Creator      string
		Assignee     string
		AssigneeID   string
		Progress     int
		Priority     int
		Status       int
		Kind         string
		Tags         []string
		Media        []domain.SourceMedia
	}
	seenID := map[string]bool{}
	var items []didaItem
	for _, m := range rawTaskMaps {
		id := strAny(m["id"])
		title := strAny(m["title"])
		if id == "" || title == "" || seenID[id] {
			continue
		}
		pid := strAny(m["projectId"])
		isInbox := strings.HasPrefix(strings.ToLower(pid), "inbox") || pid == ""
		pName := projNames[pid]
		if pName == "" {
			if isInbox {
				pName = "收集箱"
			} else {
				pName = "滴答清单"
			}
		}
		if isInbox && !cfg.DidaIncludeInbox {
			continue
		}
		if excludeSet[pName] || excludeSet[pid] {
			continue
		}
		if len(includeSet) > 0 && !includeSet[pName] && !includeSet[pid] && !(isInbox && (includeSet["收集箱"] || includeSet["Inbox"] || includeSet["inbox"])) {
			continue
		}
		kind := strAny(m["kind"])
		if len(cfg.DidaKinds) > 0 && kind != "" && !slices.Contains(cfg.DidaKinds, kind) {
			continue
		}
		stInt := intAny(m["status"])
		if !slices.Contains(statusInts, stInt) {
			continue
		}
		prio := intAny(m["priority"])
		if len(cfg.DidaPriorities) > 0 && !slices.Contains(cfg.DidaPriorities, prio) {
			continue
		}
		tags := strSliceAny(m["tags"])
		if len(cfg.DidaTags) > 0 {
			matchedTag := false
			for _, tg := range tags {
				if slices.Contains(cfg.DidaTags, tg) {
					matchedTag = true
					break
				}
			}
			if !matchedTag {
				continue
			}
		}
		// Local client-side date-window guard: guarantees DidaTimeRange is strictly enforced even on fallback or loose API matching
		rawStart := strAny(m["startDate"])
		rawDue := strAny(m["dueDate"])
		if (startISO != "" || endISO != "") && !didaTaskMatchesWindow(rawStart, rawDue, startISO, endISO) {
			continue
		}
		seenID[id] = true
		if pid != "" {
			fetchedProjs[pid] = true
		}
		creator := extractPersonName(m["creatorName"], m["creator"], m["author"])
		assignee := extractPersonName(m["assigneeName"], m["assigneeUsername"], m["assignee"])
		assigneeID := strAny(m["assigneeUsername"], m["assignee"])
		rawContent := strAny(m["content"])
		rawDesc := strAny(m["desc"])
		media := MergeSourceMedia(extractDidaAttachments(m["attachments"], pid, id), ExtractEmbeddedMedia(rawContent+"\n"+rawDesc, "dida365"))
		items = append(items, didaItem{
			ID:           id,
			ProjectID:    pid,
			ProjName:     pName,
			Title:        title,
			Content:      rawContent,
			Desc:         rawDesc,
			StartDate:    strAny(m["startDate"]),
			DueDate:      strAny(m["dueDate"]),
			CreatedTime:  strAny(m["createdTime"], m["modifiedTime"]),
			ModifiedTime: strAny(m["modifiedTime"]),
			Creator:      creator,
			Assignee:     assignee,
			AssigneeID:   assigneeID,
			Progress:     intAny(m["progress"]),
			Priority:     prio,
			Status:       stInt,
			Kind:         kind,
			Tags:         tags,
			Media:        media,
		})
	}

	// Fetch comments for DingTalk-origin open tasks with smart caching + active-only throttling:
	// - Skip tasks already completed/cancelled/archived locally (they never display progress banners).
	// - Reuse cached comments for 150s unless the task's modifiedTime changed or manual ForceRefresh was requested.
	// - Cap non-forced cycles to at most didaMaxCommentsPerCycle (4) stalest tasks so 15s polling stays well under Dida365's 300 req/5min limit.
	commentsByTask := map[string][]string{}
	type commentFetchCandidate struct {
		projID       string
		taskID       string
		modifiedTime string
		lastFetched  time.Time
		neverFetched bool
	}
	var toFetch []commentFetchCandidate
	nowFetch := d.now()
	d.mu.Lock()
	if d.commentCacheKey != credKey {
		d.commentCache = map[string]didaCommentCacheEntry{}
		d.commentCacheKey = credKey
	} else if d.commentCache == nil {
		d.commentCache = map[string]didaCommentCacheEntry{}
	}
	for _, it := range items {
		if it.Status != 0 {
			continue
		}
		combined := strings.TrimSpace(it.Content + "\n" + it.Desc)
		prelim := ParseDingTalkFromDida(it.ProjName, it.Title, combined, it.Tags, nil)
		if !prelim.IsDingTalk || it.ProjectID == "" {
			continue
		}
		ce, hasCached := d.commentCache[credKey+"\x00"+it.ID]
		if hasCached && len(ce.comments) > 0 {
			commentsByTask[it.ID] = ce.comments
		}
		// Skip live comment polling for tasks already in terminal/archived local state unless ForceRefresh.
		if !hints.ForceRefresh && hints.HasLocalSnapshot && hints.KnownExternalIDs[it.ID] && !hints.ActiveExternalIDs[it.ID] {
			continue
		}
		modChanged := it.ModifiedTime != "" && hasCached && ce.modifiedTime != "" && it.ModifiedTime != ce.modifiedTime
		expired := !hasCached || nowFetch.Sub(ce.fetchedAt) >= didaCommentCacheTTL
		if hints.ForceRefresh || expired || modChanged {
			toFetch = append(toFetch, commentFetchCandidate{
				projID:       it.ProjectID,
				taskID:       it.ID,
				modifiedTime: it.ModifiedTime,
				lastFetched:  ce.fetchedAt,
				neverFetched: !hasCached,
			})
		}
	}
	d.mu.Unlock()

	if len(toFetch) > 1 {
		sort.SliceStable(toFetch, func(i, j int) bool {
			if toFetch[i].neverFetched != toFetch[j].neverFetched {
				return toFetch[i].neverFetched
			}
			return toFetch[i].lastFetched.Before(toFetch[j].lastFetched)
		})
	}
	if !hints.ForceRefresh && len(toFetch) > didaMaxCommentsPerCycle {
		toFetch = toFetch[:didaMaxCommentsPerCycle]
	}

	var cmu sync.Mutex
	sem := make(chan struct{}, 4)
	var cwg sync.WaitGroup
	var hitRateLimit bool
	for _, cand := range toFetch {
		cmu.Lock()
		rlStopped := hitRateLimit
		cmu.Unlock()
		if rlStopped || d.activeCooldown(credKey, d.now()) != nil {
			break
		}
		cwg.Add(1)
		go func(c commentFetchCandidate) {
			defer cwg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if d.activeCooldown(credKey, d.now()) != nil {
				return
			}
			cCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			rawC, cErr := client.CallTool(cCtx, "get_comment", map[string]any{"project_id": c.projID, "task_id": c.taskID})
			if cErr != nil {
				if d.recordRateLimit(credKey, cErr) != nil {
					cmu.Lock()
					hitRateLimit = true
					cmu.Unlock()
				}
				return
			}
			texts := extractDidaComments(rawC)
			fetchedAt := d.now()
			d.mu.Lock()
			if d.commentCacheKey == credKey {
				if d.commentCache == nil {
					d.commentCache = map[string]didaCommentCacheEntry{}
				}
				d.commentCache[credKey+"\x00"+c.taskID] = didaCommentCacheEntry{
					comments:     texts,
					modifiedTime: c.modifiedTime,
					fetchedAt:    fetchedAt,
				}
			}
			d.mu.Unlock()
			cmu.Lock()
			if len(texts) > 0 {
				commentsByTask[c.taskID] = texts
			} else {
				delete(commentsByTask, c.taskID)
			}
			cmu.Unlock()
		}(cand)
	}
	cwg.Wait()

	// Prune commentCache entries for tasks no longer returned in a complete open sync so memory stays bounded.
	if fErr == nil {
		prefix := credKey + "\x00"
		d.mu.Lock()
		if d.commentCacheKey == credKey {
			for ck := range d.commentCache {
				tid, ok := strings.CutPrefix(ck, prefix)
				if !ok || !seenID[tid] {
					delete(d.commentCache, ck)
				}
			}
		}
		d.mu.Unlock()
	}

	res := FetchResult{FetchedProjects: fetchedProjs, Complete: fErr == nil}
	now := time.Now().UTC()
	for _, it := range items {
		combined := strings.TrimSpace(it.Content + "\n" + it.Desc)
		parsed := ParseDingTalkFromDida(it.ProjName, it.Title, combined, it.Tags, commentsByTask[it.ID])
		src := domain.SourceDida
		srcLbl := fmt.Sprintf("滴答 · %s", it.ProjName)
		fields := []domain.TaskField{}
		srcChannel := it.ProjName
		srcRequester := it.Creator
		srcCreated := formatShortTimestamp(it.CreatedTime)
		srcCategory := didaKindLabel(it.Kind)
		if parsed.IsDingTalk {
			src = domain.SourceDingTalkDida
			srcLbl = fmt.Sprintf("钉钉→滴答 · %s", parsed.Category)
			fields = parsed.Fields
			if parsed.Channel != "" {
				srcChannel = parsed.Channel
			}
			if parsed.Requester != "" {
				srcRequester = parsed.Requester
			}
			if parsed.CreatedAt != "" {
				srcCreated = parsed.CreatedAt
			}
			srcCategory = parsed.Category
		} else {
			if srcChannel != "" {
				fields = append(fields, domain.TaskField{Key: "来源清单", Value: srcChannel})
			}
			if srcRequester != "" {
				fields = append(fields, domain.TaskField{Key: "创建人", Value: srcRequester})
			}
			if it.Assignee != "" {
				fields = append(fields, domain.TaskField{Key: "处理人", Value: it.Assignee})
			}
			if srcCreated != "" {
				fields = append(fields, domain.TaskField{Key: "创建时间", Value: srcCreated})
			}
			if strings.TrimSpace(it.Content) != "" {
				fields = append(fields, domain.TaskField{Key: "描述", Value: truncate(strings.TrimSpace(it.Content), 400)})
			}
		}
		taskStatus := domain.StatusInbox
		srcStatusID := "undone"
		srcStatus := "未完成"
		if it.Status == 2 {
			taskStatus = domain.StatusDone
			srcStatusID = "completed"
			srcStatus = "已完成"
		} else if it.Status == -1 {
			taskStatus = domain.StatusCancelled
			srcStatusID = "abandoned"
			srcStatus = "已放弃"
		}
		synced := now
		var completedAt *time.Time
		if taskStatus == domain.StatusDone {
			c := now
			completedAt = &c
		}
		var remoteModAt time.Time
		if rawMod := fallbackStr(it.ModifiedTime, it.CreatedTime); rawMod != "" {
			if parsedMod, ok := parseSourceTime(rawMod); ok {
				remoteModAt = parsedMod.UTC()
			}
		}
		res.Tasks = append(res.Tasks, domain.Task{
			Source:           src,
			ExternalID:       it.ID,
			SourceProjectID:  it.ProjectID,
			SourceProject:    it.ProjName,
			SourceLabel:      srcLbl,
			SourceURL:        fmt.Sprintf("https://dida365.com/webapp/#p/%s/tasks/%s", it.ProjectID, it.ID),
			SourceStatus:     srcStatus,
			SourceStatusID:   srcStatusID,
			SourceRequester:  srcRequester,
			SourceChannel:    srcChannel,
			SourceAssignee:   it.Assignee,
			SourceAssigneeID: it.AssigneeID,
			SourceCreatedAt:  srcCreated,
			SourceCategory:   srcCategory,
			DingTalkAnchor:   parsed.Anchor,
			DingTalkCat:      parsed.Category,
			Title:            it.Title,
			Description:      fallbackStr(it.Content, it.Desc),
			Priority:         it.Priority,
			StartAt:          formatShortDue(it.StartDate),
			DueAt:            formatShortDue(it.DueDate),
			Tags:             it.Tags,
			Progress:         it.Progress,
			Fields:           fields,
			SourceMedia:      it.Media,
			LatestProgress:   parsed.LatestProgress,
			Status:           taskStatus,
			WritebackStatus:  domain.WritebackNone,
			CompletedAt:      completedAt,
			UpdatedAt:        remoteModAt,
			LastSyncedAt:     &synced,
		})
	}
	return res, nil
}

func extractDidaComments(raw string) []string {
	objs := decodeJSONObjects(raw, "comments", "items", "data")
	type cmtItem struct {
		text string
		ts   int64
		idx  int
	}
	items := make([]cmtItem, 0, len(objs))
	for i, m := range objs {
		if t := strAny(m["title"], m["content"], m["text"]); t != "" {
			var ts int64
			if rawT := strAny(m["createdTime"], m["createTime"], m["createdAt"]); rawT != "" {
				if parsed, ok := ParseDingTalkTime(rawT); ok {
					ts = parsed.UnixMilli()
				}
			}
			items = append(items, cmtItem{text: t, ts: ts, idx: i})
		}
	}
	// Sort ascending (oldest -> newest) so ParseDingTalkFromDida backwards scan always picks the newest 【进展】
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].ts > 0 && items[j].ts > 0 && items[i].ts != items[j].ts {
			return items[i].ts < items[j].ts
		}
		return items[i].idx < items[j].idx
	})
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.text)
	}
	return out
}

// NormalizeDingTalkDue validates a DingTalk triage due string against Dida365's ISO parser;
// empty, relative ("今日"/"今天"), or unparseable strings safely default to today 23:59 so Dida365 never drops them.
func NormalizeDingTalkDue(raw string) string {
	return NormalizeDingTalkDueAt(raw, time.Now())
}

// NormalizeDingTalkDueAt validates a DingTalk triage due string anchored to ref (typically the message's
// original timestamp), so historical offline catch-up tasks preserve their original due date instead of
// being re-stamped as "today".
func NormalizeDingTalkDueAt(raw string, ref time.Time) string {
	if ref.IsZero() {
		ref = time.Now()
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return ref.Local().Format("2006-01-02") + " 23:59"
	}
	if isRelativeDueLabel(s) {
		if dt, _, ok := parseDidaLocalTime(s, ref); ok {
			return dt.Local().Format("2006-01-02 15:04")
		}
		return ref.Local().Format("2006-01-02") + " 23:59"
	}
	if toDidaISO(s) == "" {
		return ref.Local().Format("2006-01-02") + " 23:59"
	}
	return s
}

// CreateRemoteTask creates a new task directly inside Dida365 for two-way sync.
func (d *DidaAdapter) CreateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.Task, error) {
	ep := resolveDidaEndpoint(cfg)
	if ep == "" {
		return task, errors.New("未配置滴答清单 MCP 端点")
	}
	hdrs := ParseCustomHeaders(cfg.DidaMCPHeaders)
	client := NewMCPClient(ep, cfg.DidaToken, 15*time.Second).WithHeaders(hdrs)
	// Resolve matching Dida365 projectId by list name (e.g. "问题排查", "任务", "需求分析") when SourceProjectID wasn't provided.
	if strings.TrimSpace(task.SourceProjectID) == "" && strings.TrimSpace(task.SourceProject) != "" {
		wantProj := strings.TrimSpace(task.SourceProject)
		if !strings.EqualFold(wantProj, "inbox") && wantProj != "收集箱" {
			credKey := mcpSessionCacheKey(ep, cfg.DidaToken, hdrs)
			if projMaps, _, pErr := d.getProjectsCached(ctx, client, credKey, false); pErr == nil {
				for _, m := range projMaps {
					pid := strAny(m["id"])
					pname := strings.TrimSpace(strAny(m["name"]))
					if pid != "" && strings.EqualFold(pname, wantProj) {
						task.SourceProjectID = pid
						break
					}
				}
			}
		}
	}
	inp := map[string]any{
		"title":    task.Title,
		"priority": task.Priority,
		"kind":     "TEXT",
	}
	if strings.TrimSpace(task.Description) != "" {
		inp["content"] = task.Description
	}
	if strings.TrimSpace(task.SourceProjectID) != "" {
		inp["projectId"] = task.SourceProjectID
	}
	if len(task.Tags) > 0 {
		inp["tags"] = task.Tags
	}
	dueISO, dueAllDay, dueOK := parseDidaDateInput(task.DueAt)
	startISO, startAllDay, startOK := parseDidaDateInput(task.StartAt)
	if dueOK {
		inp["dueDate"] = dueISO
	}
	if startOK {
		inp["startDate"] = startISO
	} else if dueOK {
		// Dida365 Today / Next 7 Days views anchor on startDate; mirror dueDate when startAt wasn't separately specified.
		inp["startDate"] = dueISO
		startAllDay = dueAllDay
		startOK = true
	}
	if startOK || dueOK {
		inp["timeZone"] = "Asia/Shanghai"
		inp["isAllDay"] = (!startOK || startAllDay) && (!dueOK || dueAllDay)
	}
	// Cross-device pre-create guard: when mirroring a DingTalk-origin task to Dida365, first check if
	// another StarHelm device already created a Dida365 task for the same message or tight burst within 90s.
	// If found, bind directly to that remote task instead of creating a duplicate!
	if task.Source == domain.SourceDingTalkDida && strings.TrimSpace(task.DingTalkAnchor) != "" {
		credKey := mcpSessionCacheKey(ep, cfg.DidaToken, hdrs)
		if existingRemote := d.findExistingRemoteDingTalkDuplicate(ctx, client, credKey, task); existingRemote != nil {
			task.ExternalID = existingRemote.ExternalID
			if existingRemote.SourceProjectID != "" {
				task.SourceProjectID = existingRemote.SourceProjectID
			}
			task.Source = domain.SourceDingTalkDida
			task.SourceURL = fmt.Sprintf("https://dida365.com/webapp/#p/%s/tasks/%s", task.SourceProjectID, task.ExternalID)
			task.SourceStatusID = "undone"
			task.SourceStatus = "未完成"
			return task, nil
		}
	}
	raw, err := client.CallTool(ctx, "create_task", map[string]any{
		"task":            inp,
		"client_timezone": "Asia/Shanghai",
	})
	if err != nil {
		return task, fmt.Errorf("双向同步创建滴答任务失败: %w", err)
	}
	objs := decodeJSONObjects(raw, "task", "data")
	if len(objs) > 0 {
		if id := strAny(objs[0]["id"]); id != "" {
			task.ExternalID = id
		}
		if pid := strAny(objs[0]["projectId"]); pid != "" {
			task.SourceProjectID = pid
		}
	}
	if task.ExternalID != "" {
		task.Source = domain.SourceDida
		task.SourceLabel = "滴答 · " + fallbackStr(task.SourceProject, "收集箱")
		task.SourceURL = fmt.Sprintf("https://dida365.com/webapp/#p/%s/tasks/%s", task.SourceProjectID, task.ExternalID)
		task.SourceStatusID = "undone"
		task.SourceStatus = "未完成"
	}
	return task, nil
}

// findExistingRemoteDingTalkDuplicate performs a fast, bounded pre-create lookup on Dida365 to see whether
// another StarHelm instance on another computer has already created a Dida365 task for the same DingTalk
// message anchor or near-simultaneous conversation burst.
func (d *DidaAdapter) findExistingRemoteDingTalkDuplicate(ctx context.Context, client *MCPClient, credKey string, localTask domain.Task) *domain.Task {
	if d.activeCooldown(credKey, d.now()) != nil {
		return nil
	}
	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var rawMaps []map[string]any
	rawFiltered, err := client.CallTool(qCtx, "filter_tasks", map[string]any{
		"filter": map[string]any{
			"status": 0,
			"tags":   []string{"钉钉待办"},
		},
		"client_timezone": "Asia/Shanghai",
	})
	if err == nil {
		rawMaps = decodeJSONObjects(rawFiltered, "tasks", "items", "data")
	} else {
		if d.recordRateLimit(credKey, err) != nil {
			return nil
		}
		if pid := strings.TrimSpace(localTask.SourceProjectID); pid != "" {
			if rt, pErr := client.CallTool(qCtx, "get_project_with_undone_tasks", map[string]any{"project_id": pid}); pErr == nil {
				for _, tm := range decodeJSONObjects(rt, "tasks", "items", "data") {
					if strAny(tm["projectId"]) == "" {
						tm["projectId"] = pid
					}
					rawMaps = append(rawMaps, tm)
				}
			}
		}
	}
	if len(rawMaps) == 0 {
		return nil
	}
	candidates := make([]domain.Task, 0, len(rawMaps))
	for _, m := range rawMaps {
		id := strAny(m["id"])
		if id == "" || intAny(m["status"]) != 0 {
			continue
		}
		pid := strAny(m["projectId"])
		title := strAny(m["title"])
		rawContent := strAny(m["content"])
		rawDesc := strAny(m["desc"])
		combined := strings.TrimSpace(rawContent + "\n" + rawDesc)
		var tags []string
		if arr, ok := m["tags"].([]any); ok {
			for _, v := range arr {
				if s := strAny(v); s != "" {
					tags = append(tags, s)
				}
			}
		}
		parsed := ParseDingTalkFromDida(fallbackStr(strAny(m["projectName"]), localTask.SourceProject), title, combined, tags, nil)
		if !parsed.IsDingTalk {
			continue
		}
		var createdAt time.Time
		if ts, ok := ParseDidaObjectIDTime(id); ok {
			createdAt = ts
		} else if ts, ok := ParseDingTalkTime(strAny(m["createdTime"])); ok {
			createdAt = ts.UTC()
		}
		candidates = append(candidates, domain.Task{
			Source:          domain.SourceDingTalkDida,
			ExternalID:      id,
			SourceProjectID: pid,
			SourceRequester: parsed.Requester,
			SourceChannel:   parsed.Channel,
			SourceCreatedAt: parsed.CreatedAt,
			DingTalkAnchor:  parsed.Anchor,
			Title:           title,
			Description:     fallbackStr(rawContent, rawDesc),
			CreatedAt:       createdAt,
		})
	}
	matched, _ := FindCrossDeviceDingTalkMatch(localTask, candidates)
	return matched
}

// UpdateRemoteTask pushes title/description/startDate/dueDate/priority/tags/assignee/progress/status edits back to Dida365.
func (d *DidaAdapter) UpdateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) error {
	if task.ExternalID == "" {
		return nil
	}
	ep := resolveDidaEndpoint(cfg)
	if ep == "" {
		return errors.New("未配置滴答清单 MCP 端点")
	}
	client := NewMCPClient(ep, cfg.DidaToken, 15*time.Second).WithHeaders(ParseCustomHeaders(cfg.DidaMCPHeaders))
	inp := map[string]any{
		"id":       task.ExternalID,
		"title":    task.Title,
		"content":  task.Description,
		"priority": task.Priority,
	}
	if task.SourceProjectID != "" {
		inp["projectId"] = task.SourceProjectID
	}
	rawStart := strings.TrimSpace(task.StartAt)
	rawDue := strings.TrimSpace(task.DueAt)
	startISO, startAllDay, startOK := parseDidaDateInput(rawStart)
	dueISO, dueAllDay, dueOK := parseDidaDateInput(rawDue)
	if rawDue == "" {
		// Dida365 update_task preserves omitted fields and requires explicit null to clear dueDate/startDate.
		inp["dueDate"] = nil
		if rawStart == "" {
			inp["startDate"] = nil
		} else if startOK {
			inp["startDate"] = startISO
		}
	} else {
		if dueOK {
			inp["dueDate"] = dueISO
		}
		if startOK {
			inp["startDate"] = startISO
		} else if dueOK {
			// When startAt is empty (or unparseable) while dueDate is set, keep startDate aligned so Dida365
			// does not retain an earlier overdue startDate under "已过期".
			inp["startDate"] = dueISO
			startAllDay = dueAllDay
			startOK = true
		}
	}
	if startOK || dueOK {
		inp["timeZone"] = "Asia/Shanghai"
		inp["isAllDay"] = (!startOK || startAllDay) && (!dueOK || dueAllDay)
	}
	if task.Tags != nil {
		inp["tags"] = task.Tags
	}
	if task.Progress >= 0 && task.Progress <= 100 {
		inp["progress"] = task.Progress
	}
	if strings.TrimSpace(task.SourceAssigneeID) != "" {
		inp["assigneeUsername"] = strings.TrimSpace(task.SourceAssigneeID)
	}
	stKey := strings.ToLower(strings.TrimSpace(task.SourceStatusID))
	if stKey == "" {
		stKey = strings.ToLower(strings.TrimSpace(task.SourceStatus))
	}
	wantComplete := false
	switch stKey {
	case "completed", "已完成":
		wantComplete = true
	case "abandoned", "已放弃":
		inp["status"] = -1
	case "undone", "未完成":
		inp["status"] = 0
	}
	_, err := client.CallTool(ctx, "update_task", map[string]any{
		"task_id":         task.ExternalID,
		"task":            inp,
		"client_timezone": "Asia/Shanghai",
	})
	if err != nil {
		return fmt.Errorf("双向同步更新滴答任务失败: %w", err)
	}
	if wantComplete {
		projID := strings.TrimSpace(task.SourceProjectID)
		if projID == "" {
			if rawT, gErr := client.CallTool(ctx, "get_task_by_id", map[string]any{"task_id": task.ExternalID}); gErr == nil {
				if objs := decodeJSONObjects(rawT, "task", "data", "result"); len(objs) > 0 {
					projID = strings.TrimSpace(strAny(objs[0]["projectId"]))
				}
			}
		}
		if projID != "" {
			if _, cErr := client.CallTool(ctx, "complete_task", map[string]any{
				"project_id": projID,
				"task_id":    task.ExternalID,
			}); cErr != nil {
				return fmt.Errorf("双向同步完成滴答任务失败: %w", cErr)
			}
		} else {
			if _, cErr := client.CallTool(ctx, "update_task", map[string]any{
				"task_id":         task.ExternalID,
				"task":            map[string]any{"id": task.ExternalID, "status": 2},
				"client_timezone": "Asia/Shanghai",
			}); cErr != nil {
				return fmt.Errorf("双向同步完成滴答任务失败: %w", cErr)
			}
		}
	}
	return nil
}

// FetchComments retrieves full comment history for a Dida365 task.
func (d *DidaAdapter) FetchComments(ctx context.Context, cfg domain.AppSettings, task domain.Task) ([]domain.TaskComment, error) {
	ep := resolveDidaEndpoint(cfg)
	if ep == "" || task.SourceProjectID == "" || task.ExternalID == "" {
		return nil, nil
	}
	client := NewMCPClient(ep, cfg.DidaToken, 12*time.Second).WithHeaders(ParseCustomHeaders(cfg.DidaMCPHeaders))
	raw, err := client.CallTool(ctx, "get_comment", map[string]any{
		"project_id": task.SourceProjectID,
		"task_id":    task.ExternalID,
	})
	if err != nil {
		return nil, fmt.Errorf("获取滴答评论历史失败: %w", err)
	}
	objs := decodeJSONObjects(raw, "comments", "items", "data")
	type stampedCmt struct {
		c  domain.TaskComment
		ts int64
	}
	stamped := make([]stampedCmt, 0, len(objs))
	for i, m := range objs {
		txt := strAny(m["title"], m["content"], m["text"])
		if txt == "" {
			continue
		}
		id := strAny(m["id"])
		if id == "" {
			id = fmt.Sprintf("dida_c_%d", i+1)
		}
		author := extractPersonName(m["userProfile"], m["author"], m["creator"], m["username"])
		created := formatShortTimestamp(m["createdTime"], m["createdAt"])
		isMine := author == "" || author == "我" || boolAny(m["isSelf"]) || (task.SourceAssignee != "" && author == task.SourceAssignee)
		tsMs := parseTimestampMs(m["createdTime"], m["createdAt"])
		stamped = append(stamped, stampedCmt{
			c: domain.TaskComment{
				ID:          id,
				Author:      fallbackStr(author, "我"),
				Content:     txt,
				CreatedAt:   created,
				CreatedAtMs: tsMs,
				Source:      "dida365",
				IsMine:      isMine,
			},
			ts: tsMs,
		})
	}
	sort.SliceStable(stamped, func(i, j int) bool {
		if stamped[i].ts != stamped[j].ts {
			return stamped[i].ts > stamped[j].ts
		}
		return false
	})
	out := make([]domain.TaskComment, len(stamped))
	for i, s := range stamped {
		out[i] = s.c
	}
	return out, nil
}

// AddComment posts a plain-text comment directly to a Dida365 task.
func (d *DidaAdapter) AddComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, content string) (domain.TaskComment, error) {
	return d.addComment(ctx, cfg, task, content, false)
}

func (d *DidaAdapter) addComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, content string, skipDedup bool) (domain.TaskComment, error) {
	ep := resolveDidaEndpoint(cfg)
	if ep == "" {
		return domain.TaskComment{}, errors.New("未配置滴答清单 MCP 端点")
	}
	if task.SourceProjectID == "" || task.ExternalID == "" {
		return domain.TaskComment{}, errors.New("缺少滴答清单 project_id 或 task_id")
	}
	client := NewMCPClient(ep, cfg.DidaToken, 12*time.Second).WithHeaders(ParseCustomHeaders(cfg.DidaMCPHeaders))
	clean := truncate(StripInternalStationTag(content), 1020)
	// Cross-device progress/completion comment dedup: if another StarHelm device already posted an equivalent
	// 【进展】/【完成】 note to this Dida365 task, skip duplicating it remotely.
	if !skipDedup && task.Source == domain.SourceDingTalkDida && (strings.HasPrefix(clean, "【进展】") || strings.HasPrefix(clean, "【完成】")) {
		chkCtx, chkCancel := context.WithTimeout(ctx, 3*time.Second)
		rawC, cErr := client.CallTool(chkCtx, "get_comment", map[string]any{
			"project_id": task.SourceProjectID,
			"task_id":    task.ExternalID,
		})
		chkCancel()
		if cErr == nil {
			for _, exTxt := range extractDidaComments(rawC) {
				if DingTalkNoteSimilarity(exTxt, clean) >= 0.72 {
					return domain.TaskComment{
						ID:        fmt.Sprintf("dida_dup_%d", time.Now().UnixNano()),
						Author:    "我",
						Content:   clean,
						CreatedAt: time.Now().Local().Format("01-02 15:04"),
						Source:    "dida365",
						IsMine:    true,
					}, nil
				}
			}
		}
	}
	raw, err := client.CallTool(ctx, "add_comment", map[string]any{
		"project_id": task.SourceProjectID,
		"task_id":    task.ExternalID,
		"title":      clean,
	})
	if err != nil {
		return domain.TaskComment{}, fmt.Errorf("添加滴答评论失败: %w", err)
	}
	cid := fmt.Sprintf("dida_c_%d", time.Now().UnixNano())
	if objs := decodeJSONObjects(raw, "comment", "data", "result"); len(objs) > 0 {
		if rid := strAny(objs[0]["id"], objs[0]["commentId"]); rid != "" {
			cid = rid
		}
	}
	return domain.TaskComment{
		ID:        cid,
		Author:    "我",
		Content:   clean,
		CreatedAt: time.Now().Local().Format("01-02 15:04"),
		Source:    "dida365",
		IsMine:    true,
	}, nil
}

// DeleteComment removes a comment directly on Dida365 via delete_comment.
func (d *DidaAdapter) DeleteComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, commentID string) (bool, string, error) {
	ep := resolveDidaEndpoint(cfg)
	if ep == "" || task.SourceProjectID == "" || task.ExternalID == "" || strings.TrimSpace(commentID) == "" {
		return false, "缺少滴答清单评论标识，仅已从本地移除", nil
	}
	client := NewMCPClient(ep, cfg.DidaToken, 12*time.Second).WithHeaders(ParseCustomHeaders(cfg.DidaMCPHeaders))
	if _, err := client.CallTool(ctx, "delete_comment", map[string]any{
		"project_id": task.SourceProjectID,
		"task_id":    task.ExternalID,
		"id":         strings.TrimSpace(commentID),
	}); err != nil {
		return false, "", fmt.Errorf("删除滴答评论失败: %w", err)
	}
	return true, "", nil
}

// UpdateComment replaces a Dida365 comment (add new first, then delete old so a network failure never loses the existing comment).
func (d *DidaAdapter) UpdateComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, commentID, newContent string) (domain.TaskComment, bool, string, error) {
	clean := truncate(strings.TrimSpace(newContent), 1020)
	if clean == "" {
		return domain.TaskComment{}, false, "", errors.New("评论内容不能为空")
	}
	added, err := d.addComment(ctx, cfg, task, clean, true)
	if err != nil {
		return domain.TaskComment{}, false, "", err
	}
	if strings.TrimSpace(added.ID) == "" || strings.HasPrefix(added.ID, "dida_dup_") {
		return domain.TaskComment{}, false, "", errors.New("新评论未返回有效远端标识，已取消删除旧评论以防数据丢失")
	}
	added.Edited = true
	if strings.TrimSpace(commentID) != "" {
		if _, _, delErr := d.DeleteComment(ctx, cfg, task, commentID); delErr != nil {
			return added, true, fmt.Sprintf("新评论已保存，但清理滴答旧评论失败: %v", delErr), nil
		}
	}
	return added, true, "", nil
}

// FetchTaskMeta loads Dida365 comments, attachments, standard statuses, and shared-list members concurrently.
func (d *DidaAdapter) FetchTaskMeta(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.TaskRemoteMeta, error) {
	meta := domain.TaskRemoteMeta{
		TaskID:           task.ID,
		Source:           task.Source,
		SupportsStartDue: true,
		SupportsTags:     true,
		SupportsProgress: true,
		SupportsPriority: true,
		SupportsStatus:   true,
		Statuses: []domain.TaskStatusOption{
			{ID: "undone", Name: "未完成"},
			{ID: "completed", Name: "已完成", Final: true},
			{ID: "abandoned", Name: "已放弃", Final: true},
		},
	}
	ep := resolveDidaEndpoint(cfg)
	var (
		wg          sync.WaitGroup
		mu          sync.Mutex
		remoteMedia []domain.SourceMedia
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if comments, err := d.FetchComments(ctx, cfg, task); err == nil {
			mu.Lock()
			meta.Comments = comments
			mu.Unlock()
		} else {
			mu.Lock()
			meta.Notice = err.Error()
			mu.Unlock()
		}
	}()
	if ep != "" && task.ExternalID != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client := NewMCPClient(ep, cfg.DidaToken, 10*time.Second).WithHeaders(ParseCustomHeaders(cfg.DidaMCPHeaders))
			if rawT, err := client.CallTool(ctx, "get_task_by_id", map[string]any{"task_id": task.ExternalID}); err == nil {
				if objs := decodeJSONObjects(rawT, "task", "data"); len(objs) > 0 {
					m := objs[0]
					pid := fallbackStr(strAny(m["projectId"]), task.SourceProjectID)
					found := MergeSourceMedia(extractDidaAttachments(m["attachments"], pid, task.ExternalID), ExtractEmbeddedMedia(strAny(m["content"])+"\n"+strAny(m["desc"]), "dida365"))
					mu.Lock()
					remoteMedia = MergeSourceMedia(remoteMedia, found)
					mu.Unlock()
				}
			}
		}()
		if task.SourceProjectID != "" && !strings.HasPrefix(strings.ToLower(task.SourceProjectID), "inbox") {
			wg.Add(1)
			go func() {
				defer wg.Done()
				client := NewMCPClient(ep, cfg.DidaToken, 8*time.Second).WithHeaders(ParseCustomHeaders(cfg.DidaMCPHeaders))
				if raw, err := client.CallTool(ctx, "list_project_members", map[string]any{"project_id": task.SourceProjectID}); err == nil {
					var members []domain.TaskMemberOption
					for _, m := range decodeJSONObjects(raw, "members", "users", "items", "data") {
						uname := strAny(m["username"], m["userName"], m["id"])
						name := strAny(m["name"], m["displayName"], m["nickname"], uname)
						if name != "" {
							members = append(members, domain.TaskMemberOption{ID: uname, Name: name, Username: uname})
						}
					}
					if len(members) > 0 {
						mu.Lock()
						meta.Members = members
						meta.SupportsAssignee = true
						mu.Unlock()
					}
				}
			}()
		}
	}
	wg.Wait()
	media := MergeSourceMedia(task.SourceMedia, ExtractEmbeddedMedia(task.Description, "dida365"))
	meta.SourceMedia = MergeSourceMedia(media, remoteMedia)
	return meta, nil
}

func extractDidaAttachments(v any, projectID, taskID string) []domain.SourceMedia {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	var out []domain.SourceMedia
	for i, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		attID := strAny(m["id"])
		pathRef := strAny(m["path"], attID)
		name := strAny(m["fileName"], m["name"], pathRef)
		if name == "" {
			name = fmt.Sprintf("dida-attachment-%d", i+1)
		}
		ft := strAny(m["fileType"], m["mimeType"])
		if ft != "" && !strings.Contains(ft, "/") && !strings.Contains(name, ".") {
			name = name + "." + strings.TrimPrefix(ft, ".")
		}
		rawURL := strAny(m["url"], m["downloadUrl"])
		if rawURL == "" && projectID != "" && taskID != "" && pathRef != "" {
			rawURL = fmt.Sprintf("https://api.dida365.com/api/v1/attachment/%s/%s/%s", projectID, taskID, pathRef)
		}
		kind := "file"
		if IsImageMedia(name, ft) {
			kind = "image"
		}
		out = append(out, domain.SourceMedia{
			ID:        fallbackStr(attID, fmt.Sprintf("dida_att_%d", i+1)),
			Name:      name,
			Kind:      kind,
			MimeType:  ft,
			SizeBytes: int64(intAny(m["size"])),
			Source:    "dida365",
			RemoteID:  attID,
			RemoteURL: rawURL,
		})
	}
	return out
}

// CloseRemoteTask optionally appends a closing note and marks the Dida365 task completed or abandoned.
func (d *DidaAdapter) CloseRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task, note, targetStatusID, targetStatusName string) (string, string, error) {
	ep := resolveDidaEndpoint(cfg)
	if ep == "" {
		return "", "", errors.New("未配置滴答清单 MCP 端点")
	}
	projID := strings.TrimSpace(task.SourceProjectID)
	client := NewMCPClient(ep, cfg.DidaToken, 15*time.Second).WithHeaders(ParseCustomHeaders(cfg.DidaMCPHeaders))
	if projID == "" && strings.TrimSpace(task.ExternalID) != "" {
		if rawT, gErr := client.CallTool(ctx, "get_task_by_id", map[string]any{"task_id": task.ExternalID}); gErr == nil {
			if objs := decodeJSONObjects(rawT, "task", "data", "result"); len(objs) > 0 {
				projID = strings.TrimSpace(strAny(objs[0]["projectId"]))
			}
		}
	}
	if projID == "" || strings.TrimSpace(task.ExternalID) == "" {
		return "", "", errors.New("缺少滴答清单 project_id 或 task_id")
	}
	task.SourceProjectID = projID
	if cleanNote := StripInternalStationTag(note); cleanNote != "" {
		if _, err := client.CallTool(ctx, "add_comment", map[string]any{
			"project_id": task.SourceProjectID,
			"task_id":    task.ExternalID,
			"title":      truncate(cleanNote, 1020),
		}); err != nil {
			return "", "", fmt.Errorf("关闭前追加滴答备注失败: %w", err)
		}
	}
	stKey := strings.ToLower(strings.TrimSpace(targetStatusID))
	if stKey == "abandoned" || strings.TrimSpace(targetStatusName) == "已放弃" {
		if _, err := client.CallTool(ctx, "update_task", map[string]any{
			"task_id": task.ExternalID,
			"task": map[string]any{
				"id":        task.ExternalID,
				"projectId": task.SourceProjectID,
				"status":    -1,
			},
			"client_timezone": "Asia/Shanghai",
		}); err != nil {
			return "", "", fmt.Errorf("将滴答任务标记为放弃失败: %w", err)
		}
		return "abandoned", "已放弃", nil
	}
	if _, err := client.CallTool(ctx, "complete_task", map[string]any{
		"project_id": task.SourceProjectID,
		"task_id":    task.ExternalID,
	}); err != nil {
		return "", "", fmt.Errorf("关闭滴答任务失败: %w", err)
	}
	return "completed", "已完成", nil
}

// Writeback appends the compliant 【完成】 comment first (preserving anchors & history) and then completes the Dida task (§4.7 / F3).
func (d *DidaAdapter) Writeback(ctx context.Context, cfg domain.AppSettings, task domain.Task, note string) (string, error) {
	ep := resolveDidaEndpoint(cfg)
	if ep == "" {
		return "", errors.New("未配置滴答清单 MCP 端点")
	}
	if task.SourceProjectID == "" || task.ExternalID == "" {
		return "", errors.New("缺少滴答清单 project_id 或 task_id")
	}
	client := NewMCPClient(ep, cfg.DidaToken, 15*time.Second).WithHeaders(ParseCustomHeaders(cfg.DidaMCPHeaders))
	formatted := FormatDidaCompletionNote(time.Now(), note)
	if _, err := client.CallTool(ctx, "add_comment", map[string]any{
		"project_id": task.SourceProjectID,
		"task_id":    task.ExternalID,
		"title":      truncate(formatted, 1000),
	}); err != nil {
		return "", fmt.Errorf("追加滴答完成备注失败: %w", err)
	}
	if _, err := client.CallTool(ctx, "complete_task", map[string]any{
		"project_id": task.SourceProjectID,
		"task_id":    task.ExternalID,
	}); err != nil {
		return "", fmt.Errorf("滴答任务置完成失败（备注已追加）: %w", err)
	}
	return "", nil
}

// DeleteRemoteTask permanently deletes the matching Dida365 task via MCP delete_task.
// Missing/already-deleted tasks are treated as idempotent success.
func (d *DidaAdapter) DeleteRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) error {
	ep := resolveDidaEndpoint(cfg)
	if ep == "" {
		return errors.New("未配置滴答清单 MCP 端点")
	}
	if strings.TrimSpace(task.SourceProjectID) == "" || strings.TrimSpace(task.ExternalID) == "" {
		return errors.New("缺少滴答清单 project_id 或 task_id")
	}
	dCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := NewMCPClient(ep, cfg.DidaToken, 10*time.Second).WithHeaders(ParseCustomHeaders(cfg.DidaMCPHeaders))
	if _, err := client.CallTool(dCtx, "delete_task", map[string]any{
		"project_id": task.SourceProjectID,
		"task_id":    task.ExternalID,
	}); err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "404") || strings.Contains(low, "not found") || strings.Contains(low, "not_found") ||
			strings.Contains(low, "不存在") || strings.Contains(low, "已删除") || strings.Contains(low, "deleted") {
			return nil
		}
		return fmt.Errorf("删除滴答清单原任务失败: %w", err)
	}
	return nil
}

func normalizeSortedStringList(items []string) string {
	set := toTrimmedSet(items)
	if len(set) == 0 {
		return ""
	}
	list := make([]string, 0, len(set))
	for k := range set {
		list = append(list, k)
	}
	sort.Strings(list)
	return strings.Join(list, "\x1f")
}

func didaInspectCacheKey(credKey string, cfg domain.AppSettings, task domain.Task) string {
	var b strings.Builder
	b.WriteString(credKey)
	b.WriteByte(0)
	b.WriteString(strconv.FormatBool(cfg.DidaIncludeInbox))
	b.WriteByte(0)
	b.WriteString(strings.ToLower(strings.TrimSpace(cfg.DidaTimeRange)))
	b.WriteByte(0)
	b.WriteString(strings.TrimSpace(cfg.DidaStartDate))
	b.WriteByte(0)
	b.WriteString(strings.TrimSpace(cfg.DidaEndDate))
	b.WriteByte(0)
	b.WriteString(normalizeSortedStringList(cfg.ExcludedDidaLists))
	b.WriteByte(0)
	b.WriteString(normalizeSortedStringList(cfg.DidaIncludeLists))
	b.WriteByte(0)
	b.WriteString(string(task.Source))
	b.WriteByte(0)
	b.WriteString(strconv.FormatBool(strings.TrimSpace(task.DingTalkAnchor) != ""))
	return b.String()
}

// InspectMissingTask queries Dida365 directly by task_id to verify whether a task absent from FetchOpen
// was actually completed, abandoned, deleted, or merely filtered out by local Settings.
func (d *DidaAdapter) InspectMissingTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) RemoteTaskInspection {
	ep := resolveDidaEndpoint(cfg)
	if ep == "" || strings.TrimSpace(task.ExternalID) == "" {
		return RemoteTaskInspection{Kind: RemoteStateUnknown}
	}
	hdrs := ParseCustomHeaders(cfg.DidaMCPHeaders)
	credKey := mcpSessionCacheKey(ep, cfg.DidaToken, hdrs)
	inspectKey := didaInspectCacheKey(credKey, cfg, task)
	hints := getDidaSyncHints(ctx)
	now := d.now()
	if !hints.ForceRefresh {
		if d.activeCooldown(credKey, now) != nil {
			return RemoteTaskInspection{Kind: RemoteStateUnknown}
		}
		d.mu.Lock()
		if ce, ok := d.inspectCache[task.ExternalID]; ok && ce.key == inspectKey && now.Sub(ce.fetchedAt) < didaInspectCacheTTL {
			cached := ce.info
			d.mu.Unlock()
			return cached
		}
		d.mu.Unlock()
	}
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	client := NewMCPClient(ep, cfg.DidaToken, 8*time.Second).WithHeaders(hdrs)
	rawT, err := client.CallTool(qCtx, "get_task_by_id", map[string]any{"task_id": task.ExternalID})
	if err != nil {
		if d.recordRateLimit(credKey, err) != nil {
			return RemoteTaskInspection{Kind: RemoteStateUnknown}
		}
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "404") || strings.Contains(low, "not found") || strings.Contains(low, "not_found") ||
			strings.Contains(low, "不存在") || strings.Contains(low, "已删除") || strings.Contains(low, "deleted") {
			return RemoteTaskInspection{Kind: RemoteStateDeleted, StatusID: "deleted", StatusName: "已删除"}
		}
		return RemoteTaskInspection{Kind: RemoteStateUnknown}
	}
	objs := decodeJSONObjects(rawT, "task", "data", "result")
	if len(objs) == 0 {
		low := strings.ToLower(strings.TrimSpace(rawT))
		if low == "" || low == "null" || low == "{}" || strings.Contains(low, "not found") || strings.Contains(low, "不存在") {
			return RemoteTaskInspection{Kind: RemoteStateDeleted, StatusID: "deleted", StatusName: "已删除"}
		}
		return RemoteTaskInspection{Kind: RemoteStateUnknown}
	}
	m := objs[0]
	if boolAny(m["deleted"]) || intAny(m["deleted"]) == 1 || boolAny(m["isDeleted"]) {
		return RemoteTaskInspection{Kind: RemoteStateDeleted, StatusID: "deleted", StatusName: "已删除"}
	}
	st := intAny(m["status"])
	compTime := strings.TrimSpace(strAny(m["completedTime"]))
	if st == 2 || compTime != "" {
		return RemoteTaskInspection{Kind: RemoteStateCompleted, StatusID: "completed", StatusName: "已完成"}
	}
	if st == -1 {
		return RemoteTaskInspection{Kind: RemoteStateCompleted, StatusID: "abandoned", StatusName: "已放弃"}
	}
	// Still open (status == 0): determine whether local Settings filters excluded it vs. transient list miss
	pid := fallbackStr(strAny(m["projectId"]), task.SourceProjectID)
	pName := fallbackStr(strAny(m["projectName"]), task.SourceProject)
	isInbox := strings.HasPrefix(strings.ToLower(pid), "inbox") || pid == ""
	var result RemoteTaskInspection
	if task.Source == domain.SourceDingTalkDida && strings.TrimSpace(task.DingTalkAnchor) != "" {
		// DingTalk-originated todos still open in Dida365 (status == 0) must stay open even if their due date
		// or category list falls outside Dida365's local sync filter, while completed/deleted ones above are always closed.
		result = RemoteTaskInspection{Kind: RemoteStateOpen, StatusID: "undone", StatusName: "未完成"}
	} else if isInbox && !cfg.DidaIncludeInbox {
		result = RemoteTaskInspection{Kind: RemoteStateFiltered, StatusID: "undone", StatusName: "未完成", Reason: "已关闭同步「收集箱」"}
	} else {
		startISO, endISO, _, _ := computeDateWindow(cfg.DidaTimeRange, cfg.DidaStartDate, cfg.DidaEndDate)
		excludeSet := toTrimmedSet(cfg.ExcludedDidaLists)
		includeSet := toTrimmedSet(cfg.DidaIncludeLists)
		if (startISO != "" || endISO != "") && !didaTaskMatchesWindow(strAny(m["startDate"]), strAny(m["dueDate"]), startISO, endISO) {
			result = RemoteTaskInspection{Kind: RemoteStateFiltered, StatusID: "undone", StatusName: "未完成", Reason: "截止时间超出当前同步时间范围"}
		} else if excludeSet[pid] || (pName != "" && excludeSet[pName]) ||
			(len(includeSet) > 0 && !includeSet[pid] && (pName == "" || !includeSet[pName])) {
			result = RemoteTaskInspection{Kind: RemoteStateFiltered, StatusID: "undone", StatusName: "未完成", Reason: "所属清单不在当前同步范围内"}
		} else {
			result = RemoteTaskInspection{Kind: RemoteStateOpen, StatusID: "undone", StatusName: "未完成"}
		}
	}
	d.mu.Lock()
	if d.inspectCache == nil {
		d.inspectCache = map[string]didaInspectCacheEntry{}
	}
	nowSave := d.now()
	if len(d.inspectCache) >= 64 {
		for k, v := range d.inspectCache {
			if nowSave.Sub(v.fetchedAt) >= didaInspectCacheTTL {
				delete(d.inspectCache, k)
			}
		}
	}
	d.inspectCache[task.ExternalID] = didaInspectCacheEntry{
		key:       inspectKey,
		info:      result,
		fetchedAt: nowSave,
	}
	d.mu.Unlock()
	return result
}

// =========================================================================
// 2. Yunxiao Adapter (Rich Filters + Parallel Fetch + Two-Way Create/Update/Writeback)
// =========================================================================
type yxMemberCacheEntry struct {
	members   []domain.TaskMemberOption
	fetchedAt time.Time
}

type yxSplitTypeCacheEntry struct {
	types             []domain.YunxiaoWorkitemTypeOption
	defaultTaskTypeID string
	defaultReqTypeID  string
	defaultBugTypeID  string
	fetchedAt         time.Time
}

type yxSplitSubTypeCacheEntry struct {
	types     []domain.YunxiaoWorkitemTypeOption
	fetchedAt time.Time
}

type yxProjectListCacheEntry struct {
	projects  []domain.YunxiaoProjectOption
	fetchedAt time.Time
}

type yxSplitMetaCacheEntry struct {
	sprints   []domain.YunxiaoSprintOption
	versions  []domain.YunxiaoVersionOption
	fetchedAt time.Time
}

type yxFieldOption struct {
	ID           string
	Value        string
	DisplayValue string
}

type yxFieldConfig struct {
	ID           string
	Name         string
	Type         string
	Format       string
	DefaultValue string
	Required     bool
	Options      []yxFieldOption
}

type yxFieldConfigCacheEntry struct {
	fields    []yxFieldConfig
	fetchedAt time.Time
}

type yxFetchProjCacheEntry struct {
	projects  []yxProject
	fetchedAt time.Time
}

const yxCacheMaxEntries = 128

func pruneYXCacheMap[V any](m map[string]V, fetchedAt func(V) time.Time, ttl time.Duration, now time.Time) {
	if len(m) == 0 {
		return
	}
	for k, v := range m {
		if ttl > 0 && now.Sub(fetchedAt(v)) >= ttl {
			delete(m, k)
		}
	}
	for len(m) > yxCacheMaxEntries {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range m {
			at := fetchedAt(v)
			if oldestKey == "" || at.Before(oldestAt) {
				oldestKey = k
				oldestAt = at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m, oldestKey)
	}
}

type YunxiaoAdapter struct {
	openAPIBaseURL    string
	memberMu          sync.Mutex
	memberCache       map[string]yxMemberCacheEntry
	memberFetchMu     [32]sync.Mutex
	splitTypeCache    map[string]yxSplitTypeCacheEntry
	splitSubTypeCache map[string]yxSplitSubTypeCacheEntry
	splitMetaCache    map[string]yxSplitMetaCacheEntry
	projListCache     map[string]yxProjectListCacheEntry
	fieldConfigCache  map[string]yxFieldConfigCacheEntry
	fetchProjCache    map[string]yxFetchProjCacheEntry
	orgCacheKey      string
	orgIDCache       string
	orgIDCacheAt     time.Time
	statusCacheKey   string
	statusCache      []domain.TaskStatusOption
	statusCacheAt    time.Time
	curUserKey       string
	curUserID        string
	curUserName      string
	curUserAt        time.Time
}

func yunxiaoCredScope(cfg domain.AppSettings) string {
	return resolveYunxiaoEndpoint(cfg) + "\x00" + strings.TrimSpace(cfg.YunxiaoToken)
}

func yunxiaoClientCredScope(client *MCPClient) string {
	if client == nil {
		return ""
	}
	return strings.TrimSpace(client.endpoint) + "\x00" + strings.TrimSpace(client.bearer)
}

// InvalidateCache clears all cached Yunxiao metadata, project/member lists, org/user identity, and status options.
func (y *YunxiaoAdapter) InvalidateCache() {
	if y == nil {
		return
	}
	y.memberMu.Lock()
	y.memberCache = nil
	y.splitTypeCache = nil
	y.splitSubTypeCache = nil
	y.splitMetaCache = nil
	y.projListCache = nil
	y.fieldConfigCache = nil
	y.fetchProjCache = nil
	y.orgCacheKey = ""
	y.orgIDCache = ""
	y.orgIDCacheAt = time.Time{}
	y.statusCacheKey = ""
	y.statusCache = nil
	y.statusCacheAt = time.Time{}
	y.curUserKey = ""
	y.curUserID = ""
	y.curUserName = ""
	y.curUserAt = time.Time{}
	y.memberMu.Unlock()
}

func (y *YunxiaoAdapter) memberFetchStripe(orgID, projectID string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.TrimSpace(orgID)))
	_, _ = h.Write([]byte{'|'})
	_, _ = h.Write([]byte(strings.TrimSpace(projectID)))
	return &y.memberFetchMu[h.Sum32()%uint32(len(y.memberFetchMu))]
}

func (y *YunxiaoAdapter) cachedCurrentUser() (string, string) {
	y.memberMu.Lock()
	defer y.memberMu.Unlock()
	return y.curUserID, y.curUserName
}

func (y *YunxiaoAdapter) cachedCurrentUserFor(cfg domain.AppSettings) (string, string) {
	ep := resolveYunxiaoEndpoint(cfg)
	userKey := ep + "\x00" + strings.TrimSpace(cfg.YunxiaoToken)
	y.memberMu.Lock()
	defer y.memberMu.Unlock()
	if y.curUserKey != userKey || time.Since(y.curUserAt) >= 30*time.Minute {
		return "", ""
	}
	return y.curUserID, y.curUserName
}

func (y *YunxiaoAdapter) currentUser(ctx context.Context, cfg domain.AppSettings) (string, string) {
	ep := resolveYunxiaoEndpoint(cfg)
	userKey := ep + "\x00" + strings.TrimSpace(cfg.YunxiaoToken)
	y.memberMu.Lock()
	if y.curUserKey == userKey && y.curUserID != "" && time.Since(y.curUserAt) < 30*time.Minute {
		id, name := y.curUserID, y.curUserName
		y.memberMu.Unlock()
		return id, name
	}
	if y.curUserKey != "" && y.curUserKey != userKey {
		y.curUserKey = ""
		y.curUserID = ""
		y.curUserName = ""
		y.curUserAt = time.Time{}
	}
	y.memberMu.Unlock()

	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 8*time.Second)
	raw, err := client.CallTool(ctx, "yunxiao__get_current_user", map[string]any{})
	if err != nil {
		return "", ""
	}
	var id, name string
	if objs := decodeJSONObjects(raw, "user", "data", "result"); len(objs) > 0 {
		id = strings.TrimSpace(fallbackStr(strAny(objs[0]["id"]), fallbackStr(strAny(objs[0]["userId"]), strAny(objs[0]["identifier"]))))
		name = strings.TrimSpace(fallbackStr(strAny(objs[0]["name"]), fallbackStr(strAny(objs[0]["displayName"]), strAny(objs[0]["nickName"]))))
	}
	if id == "" {
		id = strings.TrimSpace(extractJSONField(raw, "id", "userId", "identifier"))
	}
	if name == "" {
		name = strings.TrimSpace(extractJSONField(raw, "name", "displayName", "nickName"))
	}
	if id != "" || name != "" {
		y.memberMu.Lock()
		y.curUserKey = userKey
		y.curUserID = id
		y.curUserName = name
		y.curUserAt = time.Now()
		y.memberMu.Unlock()
	}
	return id, name
}

func (y *YunxiaoAdapter) ID() string   { return "yunxiao" }
func (y *YunxiaoAdapter) Name() string { return "云效工作项" }

func (y *YunxiaoAdapter) FetchOpen(ctx context.Context, cfg domain.AppSettings) (FetchResult, error) {
	ep := resolveYunxiaoEndpoint(cfg)
	if ep == "" {
		return FetchResult{}, errors.New("云效 MCP 尚未配置（可选，可在「设置 → 云效」填写端点）")
	}
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 20*time.Second)

	orgID := strings.TrimSpace(cfg.YunxiaoOrgID)
	if orgID == "" {
		orgKey := ep + "\x00" + strings.TrimSpace(cfg.YunxiaoToken)
		y.memberMu.Lock()
		if y.orgCacheKey == orgKey && y.orgIDCache != "" && time.Since(y.orgIDCacheAt) < 30*time.Minute {
			orgID = y.orgIDCache
		}
		y.memberMu.Unlock()
		if orgID == "" {
			orgRaw, err := client.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{})
			if err != nil {
				return FetchResult{}, fmt.Errorf("云效组织识别失败: %w", err)
			}
			orgID = extractJSONField(orgRaw, "lastOrganization", "organizationId", "id")
			if orgID != "" {
				y.memberMu.Lock()
				y.orgCacheKey = orgKey
				y.orgIDCache = orgID
				y.orgIDCacheAt = time.Now()
				y.memberMu.Unlock()
			}
		}
	}
	if orgID == "" {
		return FetchResult{}, errors.New("云效未返回 organizationId（可在设置 → 云效中手工填写）")
	}

	projCacheKey := ep + "\x00" + strings.TrimSpace(cfg.YunxiaoToken) + "\x00" + orgID
	var projects []yxProject
	projectsIncomplete := false
	y.memberMu.Lock()
	if ent, ok := y.fetchProjCache[projCacheKey]; ok && time.Since(ent.fetchedAt) < 5*time.Minute {
		projects = append([]yxProject(nil), ent.projects...)
	}
	y.memberMu.Unlock()
	if projects == nil {
		const (
			projPerPage  = 30
			maxProjPages = 20
		)
		var parsed []yxProject
		seenProj := map[string]bool{}
		for page := 1; page <= maxProjPages; page++ {
			projRaw, err := client.CallTool(ctx, "yunxiao__search_projects", map[string]any{
				"organizationId": orgID,
				"perPage":        projPerPage,
				"page":           page,
			})
			if err != nil {
				if page == 1 {
					return FetchResult{}, fmt.Errorf("获取云效项目列表失败: %w", err)
				}
				projectsIncomplete = true
				break
			}
			batch := parseYunxiaoProjects(projRaw)
			addedInPage := 0
			for _, p := range batch {
				key := p.ID
				if key == "" {
					key = p.Name
				}
				if key != "" && seenProj[key] {
					continue
				}
				if key != "" {
					seenProj[key] = true
				}
				parsed = append(parsed, p)
				addedInPage++
			}
			if len(batch) < projPerPage {
				break
			}
			if page > 1 && addedInPage == 0 {
				projectsIncomplete = true
				break
			}
			if page == maxProjPages {
				projectsIncomplete = true
			}
		}
		if !projectsIncomplete && len(parsed) > 0 {
			now := time.Now()
			y.memberMu.Lock()
			if y.fetchProjCache == nil {
				y.fetchProjCache = map[string]yxFetchProjCacheEntry{}
			}
			y.fetchProjCache[projCacheKey] = yxFetchProjCacheEntry{
				projects:  append([]yxProject(nil), parsed...),
				fetchedAt: now,
			}
			pruneYXCacheMap(y.fetchProjCache, func(v yxFetchProjCacheEntry) time.Time { return v.fetchedAt }, 5*time.Minute, now)
			y.memberMu.Unlock()
		}
		projects = parsed
	}
	if len(cfg.IncludedYXProjects) > 0 {
		allow := toTrimmedSet(cfg.IncludedYXProjects)
		var filtered []yxProject
		for _, p := range projects {
			if allow[p.ID] || allow[p.Name] {
				filtered = append(filtered, p)
			}
		}
		projects = filtered
	}

	cats := strings.Join(cfg.YunxiaoCategories, ",")
	if strings.TrimSpace(cats) == "" {
		cats = "Req,Task,Bug"
	}
	perPage := cfg.YunxiaoPerPage
	if perPage < 1 || perPage > 200 {
		perPage = 100
	}
	orderBy := cfg.YunxiaoOrderBy
	if orderBy == "" {
		orderBy = "gmtCreate"
	}
	_, _, startDay, endDay := computeDateWindow(cfg.YunxiaoTimeRange, cfg.YunxiaoStartDate, cfg.YunxiaoEndDate)
	statusScope := cfg.YunxiaoStatusScope
	if statusScope == "" {
		statusScope = "open"
	}

	res := FetchResult{FetchedProjects: map[string]bool{}, Complete: !projectsIncomplete}
	now := time.Now().UTC()
	var rmu sync.Mutex
	sem := make(chan struct{}, 5)
	var wg sync.WaitGroup
	for _, proj := range projects {
		wg.Add(1)
		go func(p yxProject) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			buildArgs := func(scopeMode string, page int) map[string]any {
				a := map[string]any{
					"organizationId": orgID,
					"spaceId":        p.ID,
					"spaceType":      "Project",
					"category":       cats,
					"includeDetails": true,
					"perPage":        perPage,
					"page":           page,
					"orderBy":        orderBy,
					"sort":           "desc",
				}
				switch scopeMode {
				case "created_self":
					a["creator"] = "self"
				case "all":
					// No user filter
				default:
					a["assignedTo"] = "self"
				}
				if startDay != "" {
					a["updatedAfter"] = startDay
				}
				if endDay != "" {
					// For historical presets (7d/14d/30d/90d), cap Yunxiao updatedBefore at today
					yxEnd := endDay
					if cfg.YunxiaoTimeRange != "custom" && cfg.YunxiaoTimeRange != "today" {
						yxEnd = time.Now().Format("2006-01-02")
					}
					a["updatedBefore"] = yxEnd
				}
				if len(cfg.YunxiaoPriorities) > 0 {
					a["priority"] = strings.Join(cfg.YunxiaoPriorities, ",")
				}
				if statusScope == "custom" && len(cfg.YunxiaoSelectedStatuses) == 0 && strings.TrimSpace(cfg.YunxiaoCustomStatus) != "" {
					a["status"] = strings.TrimSpace(cfg.YunxiaoCustomStatus)
				}
				return a
			}

			fetchScopePages := func(scopeMode string) ([]yxWorkitem, bool, error) {
				const maxWorkitemPages = 20
				var items []yxWorkitem
				seenPageIDs := map[string]bool{}
				complete := true
				for page := 1; page <= maxWorkitemPages; page++ {
					raw, err := client.CallTool(ctx, "yunxiao__search_workitems", buildArgs(scopeMode, page))
					if err != nil {
						if page == 1 {
							return nil, false, err
						}
						return items, false, nil
					}
					batch := parseYunxiaoWorkitems(raw)
					addedInPage := 0
					for _, wi := range batch {
						if wi.ID != "" && seenPageIDs[wi.ID] {
							continue
						}
						if wi.ID != "" {
							seenPageIDs[wi.ID] = true
						}
						items = append(items, wi)
						addedInPage++
					}
					if len(batch) < perPage {
						break
					}
					if page > 1 && addedInPage == 0 {
						complete = false
						break
					}
					if page == maxWorkitemPages {
						complete = false
					}
				}
				return items, complete, nil
			}

			var workitems []yxWorkitem
			partialProject := false
			if cfg.YunxiaoScope == "both" {
				w1, c1, e1 := fetchScopePages("assigned_self")
				w2, c2, e2 := fetchScopePages("created_self")
				if e1 != nil || e2 != nil || !c1 || !c2 {
					partialProject = true
					rmu.Lock()
					res.Complete = false
					rmu.Unlock()
					if e1 != nil && e2 != nil {
						return
					}
				}
				if e1 == nil {
					workitems = append(workitems, w1...)
				}
				if e2 == nil {
					workitems = append(workitems, w2...)
				}
			} else {
				w1, c1, e1 := fetchScopePages(cfg.YunxiaoScope)
				if e1 != nil {
					rmu.Lock()
					res.Complete = false
					rmu.Unlock()
					return
				}
				if !c1 {
					partialProject = true
					rmu.Lock()
					res.Complete = false
					rmu.Unlock()
				}
				workitems = append(workitems, w1...)
			}

			seenLocal := map[string]bool{}
			var localTasks []domain.Task
			for _, wi := range workitems {
				if seenLocal[wi.ID] {
					continue
				}
				seenLocal[wi.ID] = true
				isClosed := isYunxiaoClosedStatus(wi.StatusName)
				if !matchesYunxiaoStatusFilter(statusScope, cfg.YunxiaoSelectedStatuses, cfg.YunxiaoCustomStatus, wi.StatusName, wi.StatusID) {
					continue
				}
				synced := now
				fields := []domain.TaskField{
					{Key: "来源项目", Value: p.Name},
					{Key: "来源状态", Value: wi.StatusName},
				}
				if wi.CategoryName != "" {
					fields = append(fields, domain.TaskField{Key: "工作项类型", Value: wi.CategoryName})
				}
				if wi.Creator != "" {
					fields = append(fields, domain.TaskField{Key: "提出人", Value: wi.Creator})
				}
				if wi.Assignee != "" {
					fields = append(fields, domain.TaskField{Key: "处理人", Value: wi.Assignee})
				}
				if wi.SprintName != "" {
					fields = append(fields, domain.TaskField{Key: "所属迭代", Value: wi.SprintName})
				}
				if wi.CreatedAt != "" {
					fields = append(fields, domain.TaskField{Key: "提出时间", Value: wi.CreatedAt})
				}
				if wi.Description != "" {
					fields = append(fields, domain.TaskField{Key: "描述", Value: truncate(wi.Description, 4000)})
				}
				codeLbl := wi.SerialNumber
				if codeLbl == "" {
					codeLbl = p.Name
				}
				srcChannel := p.Name
				if wi.SprintName != "" {
					srcChannel = p.Name + " · " + wi.SprintName
				}
				tStatus := domain.StatusInbox
				var completedAt *time.Time
				if isClosed {
					tStatus = domain.StatusDone
					c := synced
					completedAt = &c
				}
				localTasks = append(localTasks, domain.Task{
					Source:               domain.SourceYunxiao,
					ExternalID:           wi.ID,
					SourceOrgID:          orgID,
					SourceProjectID:      p.ID,
					SourceProject:        p.Name,
					SourceLabel:          fmt.Sprintf("云效 · %s", codeLbl),
					SourceURL:            fmt.Sprintf("https://devops.aliyun.com/projex/project/%s/workitem/%s", p.ID, wi.ID),
					SourceStatus:         wi.StatusName,
					SourceStatusID:       wi.StatusID,
					SourceWorkItemTypeID: wi.WorkItemTypeID,
					SourceRequester:      wi.Creator,
					SourceChannel:        srcChannel,
					SourceAssignee:       wi.Assignee,
					SourceAssigneeID:     wi.AssigneeID,
					SourceCreatedAt:      wi.CreatedAt,
					SourceCategory:       wi.CategoryName,
					Title:                wi.Subject,
					Description:          wi.Description,
					IsCodeTask:           true,
					Fields:               fields,
					SourceMedia:          wi.Media,
					Status:               tStatus,
					WritebackStatus:      domain.WritebackNone,
					CompletedAt:          completedAt,
					UpdatedAt:            wi.GmtModified,
					LastSyncedAt:         &synced,
				})
			}
			rmu.Lock()
			if !partialProject {
				res.FetchedProjects[p.ID] = true
			}
			res.Tasks = append(res.Tasks, localTasks...)
			rmu.Unlock()
		}(proj)
	}
	wg.Wait()
	return res, nil
}

// CreateRemoteTask creates a work item in Yunxiao for two-way sync.
func (y *YunxiaoAdapter) CreateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.Task, error) {
	ep := resolveYunxiaoEndpoint(cfg)
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 20*time.Second)

	orgRaw, err := client.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{})
	if err != nil {
		return task, fmt.Errorf("云效组织识别失败: %w", err)
	}
	orgID := strings.TrimSpace(cfg.YunxiaoOrgID)
	if orgID == "" {
		orgID = extractJSONField(orgRaw, "lastOrganization", "organizationId", "id")
	}
	userID := extractJSONField(orgRaw, "userId", "id")
	if orgID == "" || userID == "" {
		return task, errors.New("无法解析云效组织或当前用户 ID")
	}

	spaceID := strings.TrimSpace(task.SourceProjectID)
	spaceName := task.SourceProject
	if spaceID == "" {
		projRaw, pErr := client.CallTool(ctx, "yunxiao__search_projects", map[string]any{"organizationId": orgID, "perPage": 10})
		if pErr == nil {
			projs := parseYunxiaoProjects(projRaw)
			if len(cfg.IncludedYXProjects) > 0 {
				allow := toTrimmedSet(cfg.IncludedYXProjects)
				for _, p := range projs {
					if allow[p.ID] || allow[p.Name] {
						spaceID, spaceName = p.ID, p.Name
						break
					}
				}
			}
			if spaceID == "" && len(projs) > 0 {
				spaceID, spaceName = projs[0].ID, projs[0].Name
			}
		}
	}
	if spaceID == "" {
		return task, errors.New("未找到可写入的云效项目，请先在设置 → 云效指定项目")
	}

	// Discover first valid Task/Req workitemTypeId in project
	wtID := ""
	if wtRaw, wErr := client.CallTool(ctx, "yunxiao__list_work_item_types", map[string]any{
		"organizationId": orgID,
		"projectId":      spaceID,
		"category":       "Task",
	}); wErr == nil {
		if objs := decodeJSONObjects(wtRaw, "workitemTypes", "items", "data"); len(objs) > 0 {
			wtID = strAny(objs[0]["id"])
		}
	}
	if wtID == "" {
		return task, errors.New("无法获取云效工作项类型 ID")
	}

	args := map[string]any{
		"organizationId": orgID,
		"spaceId":        spaceID,
		"subject":        task.Title,
		"workitemTypeId": wtID,
		"assignedTo":     userID,
		"formatType":     "MARKDOWN",
	}
	if strings.TrimSpace(task.Description) != "" {
		args["description"] = task.Description
	}
	reqCF, dateEndIDs := y.resolveRequiredCustomFieldValues(ctx, client, orgID, spaceID, wtID, userID, task.Title, task.DueAt)
	raw, err := callYunxiaoCreateWorkItemWithRetry(ctx, client, args, reqCF, dateEndIDs)
	if err != nil {
		return task, fmt.Errorf("双向同步创建云效工作项失败: %w", err)
	}
	objs := decodeJSONObjects(raw, "workitem", "data")
	if len(objs) > 0 {
		if id := strAny(objs[0]["id"]); id != "" {
			task.ExternalID = id
		}
		if sn := strAny(objs[0]["serialNumber"]); sn != "" {
			task.SourceLabel = "云效 · " + sn
		}
	}
	if task.ExternalID != "" {
		task.Source = domain.SourceYunxiao
		task.SourceOrgID = orgID
		task.SourceProjectID = spaceID
		task.SourceProject = spaceName
		if task.SourceLabel == "" {
			task.SourceLabel = "云效 · " + fallbackStr(spaceName, "工作项")
		}
		task.SourceURL = fmt.Sprintf("https://devops.aliyun.com/projex/project/%s/workitem/%s", spaceID, task.ExternalID)
		task.SourceStatus = "待处理"
		task.IsCodeTask = true
	}
	return task, nil
}

// YunxiaoSplitContext provides project members, current user, and valid Task/Req/Bug work item types for splitting.
type YunxiaoSplitContext struct {
	CanCreate         bool
	OrgID             string
	ProjectID         string
	ProjectName       string
	Projects          []domain.YunxiaoProjectOption
	CurrentUserID     string
	CurrentUserName   string
	Members           []domain.TaskMemberOption
	WorkitemTypes     []domain.YunxiaoWorkitemTypeOption
	DefaultTaskTypeID string
	DefaultReqTypeID  string
	DefaultBugTypeID  string
	Sprints           []domain.YunxiaoSprintOption
	DefaultSprintID   string
	Versions          []domain.YunxiaoVersionOption
}

// CreateLinkedWorkItemRequest describes a child work item to materialize on Yunxiao (linked when parent is Yunxiao, or standalone in target project).
type CreateLinkedWorkItemRequest struct {
	ProjectID        string // optional override target Yunxiao spaceId (used for non-Yunxiao tasks)
	Title            string
	Description      string
	AssigneeID       string
	AssigneeName     string // optional human name fallback used to auto-resolve valid Yunxiao accountId
	WorkitemCategory string // "Task" (default) | "Req" | "Bug"
	WorkitemTypeID   string
	SprintID         string
	VersionIDs       []string
	ParticipantIDs   []string
	TrackerIDs       []string
	VerifierID       string
	Attachments      []domain.SplitRefFile
}

// CreateLinkedWorkItemResult returns the created Yunxiao work item identity and link mode.
type CreateLinkedWorkItemResult struct {
	OrgID            string
	ProjectID        string
	ProjectName      string
	WorkitemID       string
	SerialNumber     string
	URL              string
	Status           string
	WorkitemTypeID   string
	WorkitemTypeName string
	WorkitemCategory string
	RelationType     string // "PARENT_CHILD" | "ASSOCIATED"
	RelationWarning  string
	AssignedToID     string
	AssignedToName   string
	FellBackToSelf   bool
}

// SplitChildStatusUpdate carries refreshed remote status/serial/assignee for a tracked Yunxiao child work item.
type SplitChildStatusUpdate struct {
	YunxiaoID    string
	SerialNumber string
	Status       string
	AssigneeID   string
	AssigneeName string
	SprintID     string
	SprintName   string
}

// YunxiaoSubWorkItem describes an existing Yunxiao child/bound work item fetched read-only for split tracking.
type YunxiaoSubWorkItem struct {
	OrgID            string
	ProjectID        string
	ID               string
	SerialNumber     string
	Title            string
	Description      string
	Status           string
	Category         string
	WorkitemTypeID   string
	WorkitemTypeName string
	AssigneeID       string
	AssigneeName     string
	SprintID         string
	SprintName       string
	URL              string
	RelationType     string
	DependsOnYXIDs   []string
	CreatedAt        time.Time
}

// ExistingSplitChildrenResult bundles fetched Yunxiao sub work items with org/current-user metadata for owner inference.
type ExistingSplitChildrenResult struct {
	OrgID           string
	CurrentUserID   string
	CurrentUserName string
	Items           []YunxiaoSubWorkItem
}

// ExistingSplitChildrenFetcher is optionally implemented by RequirementSplitAdapter to read existing Yunxiao SUB/bound children.
type ExistingSplitChildrenFetcher interface {
	FetchExistingSubWorkItems(ctx context.Context, cfg domain.AppSettings, parent domain.Task, explicitWorkItemIDs []string) (ExistingSplitChildrenResult, error)
}

// RequirementSplitAdapter is optionally implemented by adapters supporting linked child work item decomposition (Yunxiao).
type RequirementSplitAdapter interface {
	FetchSplitContext(ctx context.Context, cfg domain.AppSettings, parent domain.Task) YunxiaoSplitContext
	CreateLinkedSubWorkItem(ctx context.Context, cfg domain.AppSettings, parent domain.Task, req CreateLinkedWorkItemRequest) (CreateLinkedWorkItemResult, error)
	LinkWorkItemDependency(ctx context.Context, cfg domain.AppSettings, orgID, dependentID, prerequisiteID string) error
	RefreshSplitChildrenStatuses(ctx context.Context, cfg domain.AppSettings, orgID string, children []domain.SplitChildRecord) map[string]SplitChildStatusUpdate
}

// FetchSplitContext loads project members, current user, and legal Task/Req child work item types on Yunxiao.
func (y *YunxiaoAdapter) FetchSplitContext(ctx context.Context, cfg domain.AppSettings, parent domain.Task) YunxiaoSplitContext {
	var out YunxiaoSplitContext
	ep := resolveYunxiaoEndpoint(cfg)
	if ep == "" {
		return out
	}
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)

	orgID := strings.TrimSpace(parent.SourceOrgID)
	if orgID == "" {
		orgID = strings.TrimSpace(cfg.YunxiaoOrgID)
	}
	curUID, curUName := y.currentUser(ctx, cfg)
	if orgID == "" {
		if orgRaw, err := client.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{}); err == nil {
			orgID = strings.TrimSpace(extractJSONField(orgRaw, "lastOrganization", "organizationId", "id"))
			if curUID == "" {
				// Only extract explicit userId from org info — NEVER extract org "id" into curUID!
				curUID = strings.TrimSpace(extractJSONField(orgRaw, "userId"))
			}
		}
	}
	if orgID == "" {
		return out
	}
	out.OrgID = orgID
	out.CurrentUserID = curUID
	out.CurrentUserName = curUName

	// Fetch available Yunxiao projects (15m cached per credential scope + org) so non-Yunxiao tasks can freely select target project.
	credScope := yunxiaoCredScope(cfg)
	projListKey := credScope + "\x00" + orgID
	var cachedProjs []domain.YunxiaoProjectOption
	y.memberMu.Lock()
	if y.projListCache != nil {
		if ce, ok := y.projListCache[projListKey]; ok && time.Since(ce.fetchedAt) < 15*time.Minute && len(ce.projects) > 0 {
			cachedProjs = append([]domain.YunxiaoProjectOption(nil), ce.projects...)
		}
	}
	y.memberMu.Unlock()
	if len(cachedProjs) == 0 {
		if projRaw, pErr := client.CallTool(ctx, "yunxiao__search_projects", map[string]any{"organizationId": orgID, "perPage": 50}); pErr == nil {
			projs := parseYunxiaoProjects(projRaw)
			for _, p := range projs {
				if strings.TrimSpace(p.ID) != "" {
					cachedProjs = append(cachedProjs, domain.YunxiaoProjectOption{ID: p.ID, Name: fallbackStr(p.Name, p.ID)})
				}
			}
			if len(cachedProjs) > 0 {
				now := time.Now()
				y.memberMu.Lock()
				if y.projListCache == nil {
					y.projListCache = map[string]yxProjectListCacheEntry{}
				}
				y.projListCache[projListKey] = yxProjectListCacheEntry{
					projects:  append([]domain.YunxiaoProjectOption(nil), cachedProjs...),
					fetchedAt: now,
				}
				pruneYXCacheMap(y.projListCache, func(v yxProjectListCacheEntry) time.Time { return v.fetchedAt }, 15*time.Minute, now)
				y.memberMu.Unlock()
			}
		}
	}
	out.Projects = cachedProjs

	// Only trust parent.SourceProjectID if the parent is a Yunxiao task OR if the ID explicitly matches a known Yunxiao project
	// (e.g. an explicit user project override passed by PrepareTaskSplitWithProject / SplitTaskProposalWithOptions).
	// This prevents Dida365 / DingTalk-Dida list IDs (stored in SourceProjectID) from leaking into Yunxiao API calls!
	rawSpaceID := strings.TrimSpace(parent.SourceProjectID)
	spaceID := ""
	spaceName := ""
	if parent.Source == domain.SourceYunxiao && rawSpaceID != "" {
		spaceID = rawSpaceID
		spaceName = strings.TrimSpace(parent.SourceProject)
	} else if rawSpaceID != "" {
		for _, p := range cachedProjs {
			if p.ID == rawSpaceID {
				spaceID = p.ID
				spaceName = p.Name
				break
			}
		}
	}
	if spaceID != "" && spaceName == "" {
		for _, p := range cachedProjs {
			if p.ID == spaceID {
				spaceName = p.Name
				break
			}
		}
	}
	if spaceID == "" {
		if len(cfg.IncludedYXProjects) > 0 {
			allow := toTrimmedSet(cfg.IncludedYXProjects)
			for _, p := range cachedProjs {
				if allow[p.ID] || allow[p.Name] {
					spaceID, spaceName = p.ID, p.Name
					break
				}
			}
		}
		if spaceID == "" && len(cachedProjs) > 0 {
			spaceID, spaceName = cachedProjs[0].ID, cachedProjs[0].Name
		}
	}
	if spaceID == "" {
		return out
	}
	out.ProjectID = spaceID
	out.ProjectName = spaceName
	out.CanCreate = true

	// Lazily discover parent's workitemTypeId & sprintId in parallel with metadata/members/types!
	// Only inherit parent workitemType/sprint/SUB relation when targeting the parent's own Yunxiao project.
	sameYunxiaoParentProject := parent.Source == domain.SourceYunxiao &&
		strings.TrimSpace(parent.ExternalID) != "" &&
		(strings.TrimSpace(parent.SourceProjectID) == "" || spaceID == strings.TrimSpace(parent.SourceProjectID))
	parentWtID := ""
	if sameYunxiaoParentProject {
		parentWtID = strings.TrimSpace(parent.SourceWorkItemTypeID)
	}
	parentSprintID := ""
	discoveredWtID := ""

	var wg sync.WaitGroup
	var members []domain.TaskMemberOption
	var subTypes, taskTypes, reqTypes, bugTypes []domain.YunxiaoWorkitemTypeOption
	var sprints []domain.YunxiaoSprintOption
	var versions []domain.YunxiaoVersionOption

	typeCacheSuffix := parentWtID
	if !sameYunxiaoParentProject {
		typeCacheSuffix = "non_yx"
	}
	typeCacheKey := credScope + "\x00" + orgID + ":" + spaceID + ":" + typeCacheSuffix
	var cachedTypes yxSplitTypeCacheEntry
	hasCachedTypes := false
	metaCacheKey := credScope + "\x00" + orgID + ":" + spaceID
	var cachedMeta yxSplitMetaCacheEntry
	hasCachedMeta := false
	y.memberMu.Lock()
	// For Yunxiao parents whose workitemTypeId hasn't been discovered yet, skip splitTypeCache so SUB types are discovered cleanly.
	if y.splitTypeCache != nil && (!sameYunxiaoParentProject || parentWtID != "") {
		if ce, ok := y.splitTypeCache[typeCacheKey]; ok && time.Since(ce.fetchedAt) < 15*time.Minute && len(ce.types) > 0 {
			cachedTypes = ce
			hasCachedTypes = true
		}
	}
	if y.splitMetaCache != nil {
		if ce, ok := y.splitMetaCache[metaCacheKey]; ok && time.Since(ce.fetchedAt) < 10*time.Minute {
			cachedMeta = ce
			hasCachedMeta = true
		}
	}
	y.memberMu.Unlock()

	if sameYunxiaoParentProject {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rawWI, err := client.CallTool(ctx, "yunxiao__get_work_item", map[string]any{
				"organizationId": orgID,
				"workItemId":     strings.TrimSpace(parent.ExternalID),
			}); err == nil {
				if objs := decodeJSONObjects(rawWI, "workitem", "data", "result"); len(objs) > 0 {
					if parentWtID == "" {
						discoveredWtID = extractObjectID(objs[0]["workitemType"], objs[0]["workitemTypeId"], objs[0]["workItemTypeId"])
					}
					parentSprintID = extractObjectID(objs[0]["sprint"], objs[0]["sprintId"])
				}
			}
			// If parentWtID was initially missing and just discovered, fetch SUB relation types here in parallel.
			if parentWtID == "" && discoveredWtID != "" && !hasCachedTypes {
				if rawSub, err := client.CallTool(ctx, "yunxiao__list_work_item_relation_work_item_types", map[string]any{
					"organizationId": orgID,
					"workItemTypeId": discoveredWtID,
					"relationType":   "SUB",
				}); err == nil {
					subTypes = parseYunxiaoRelationSubTypes(rawSub)
				}
			}
		}()
	}

	if !hasCachedMeta {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if rawSp, err := client.CallTool(ctx, "yunxiao__list_sprints", map[string]any{
				"organizationId": orgID,
				"id":             spaceID,
				"status":         []string{"DOING", "TODO"},
				"perPage":        100,
			}); err == nil {
				sprints = parseYunxiaoSprints(rawSp)
			}
		}()
		go func() {
			defer wg.Done()
			if rawVer, err := client.CallTool(ctx, "yunxiao__list_versions", map[string]any{
				"organizationId": orgID,
				"id":             spaceID,
				"status":         []string{"DOING", "TODO"},
				"perPage":        50,
			}); err == nil {
				versions = parseYunxiaoVersions(rawVer)
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		projMembers := y.fetchProjectMembers(ctx, cfg, orgID, spaceID)
		var all []domain.TaskMemberOption
		if curUID != "" || curUName != "" {
			// Avoid passing literal "我" as Name because MergeMemberOptions strips generic "我".
			all = append(all, domain.TaskMemberOption{
				ID:   fallbackStr(curUID, curUName),
				Name: fallbackStr(curUName, curUID),
				Role: "我",
			})
		}
		if sameYunxiaoParentProject && (parent.SourceAssignee != "" || parent.SourceAssigneeID != "") &&
			(strings.TrimSpace(parent.SourceAssigneeID) == "" || IsLikelyYunxiaoAccountID(parent.SourceAssigneeID)) {
			all = append(all, domain.TaskMemberOption{
				ID:   fallbackStr(parent.SourceAssigneeID, parent.SourceAssignee),
				Name: fallbackStr(parent.SourceAssignee, parent.SourceAssigneeID),
				Role: "原需求处理人",
			})
		}
		all = append(all, projMembers...)
		members = MergeMemberOptions(all)
	}()

	if !hasCachedTypes {
		wg.Add(3)
		go func() {
			defer wg.Done()
			if parentWtID != "" {
				if rawSub, err := client.CallTool(ctx, "yunxiao__list_work_item_relation_work_item_types", map[string]any{
					"organizationId": orgID,
					"workItemTypeId": parentWtID,
					"relationType":   "SUB",
				}); err == nil {
					subTypes = parseYunxiaoRelationSubTypes(rawSub)
				}
			}
			if rawT, err := client.CallTool(ctx, "yunxiao__list_work_item_types", map[string]any{
				"organizationId": orgID,
				"projectId":      spaceID,
				"category":       "Task",
			}); err == nil {
				taskTypes = parseYunxiaoCategoryWorkitemTypes(rawT, "Task", "任务")
			}
		}()

		go func() {
			defer wg.Done()
			if rawR, err := client.CallTool(ctx, "yunxiao__list_work_item_types", map[string]any{
				"organizationId": orgID,
				"projectId":      spaceID,
				"category":       "Req",
			}); err == nil {
				reqTypes = parseYunxiaoCategoryWorkitemTypes(rawR, "Req", "需求")
			}
		}()

		go func() {
			defer wg.Done()
			if rawB, err := client.CallTool(ctx, "yunxiao__list_work_item_types", map[string]any{
				"organizationId": orgID,
				"projectId":      spaceID,
				"category":       "Bug",
			}); err == nil {
				bugTypes = parseYunxiaoCategoryWorkitemTypes(rawB, "Bug", "缺陷")
			}
		}()
	}
	wg.Wait()
	if parentWtID == "" && discoveredWtID != "" {
		parentWtID = discoveredWtID
		typeCacheKey = credScope + "\x00" + orgID + ":" + spaceID + ":" + parentWtID
	}

	out.Members = members
	if hasCachedMeta {
		out.Sprints = append([]domain.YunxiaoSprintOption(nil), cachedMeta.sprints...)
		out.Versions = append([]domain.YunxiaoVersionOption(nil), cachedMeta.versions...)
	} else {
		out.Sprints = sprints
		out.Versions = versions
		// Never poison the 10m cache with empty results on transient RPC failures.
		if len(sprints) > 0 || len(versions) > 0 {
			now := time.Now()
			y.memberMu.Lock()
			if y.splitMetaCache == nil {
				y.splitMetaCache = map[string]yxSplitMetaCacheEntry{}
			}
			y.splitMetaCache[metaCacheKey] = yxSplitMetaCacheEntry{
				sprints:   append([]domain.YunxiaoSprintOption(nil), sprints...),
				versions:  append([]domain.YunxiaoVersionOption(nil), versions...),
				fetchedAt: now,
			}
			pruneYXCacheMap(y.splitMetaCache, func(v yxSplitMetaCacheEntry) time.Time { return v.fetchedAt }, 10*time.Minute, now)
			y.memberMu.Unlock()
		}
	}
	out.DefaultSprintID = resolveDefaultYunxiaoSprintID(parentSprintID, out.Sprints, time.Now())
	if hasCachedTypes {
		out.WorkitemTypes = append([]domain.YunxiaoWorkitemTypeOption(nil), cachedTypes.types...)
		out.DefaultTaskTypeID = cachedTypes.defaultTaskTypeID
		out.DefaultReqTypeID = cachedTypes.defaultReqTypeID
		out.DefaultBugTypeID = cachedTypes.defaultBugTypeID
		return out
	}

	if len(subTypes) > 0 {
		subIDSet := make(map[string]bool, len(subTypes))
		for _, opt := range subTypes {
			if opt.ID != "" {
				subIDSet[opt.ID] = true
			}
		}
		sysDefIDSet := make(map[string]bool)
		markSysDef := func(list []domain.YunxiaoWorkitemTypeOption) {
			for _, opt := range list {
				if opt.ID != "" && opt.SystemDefault {
					sysDefIDSet[opt.ID] = true
				}
			}
		}
		markSysDef(subTypes)
		markSysDef(taskTypes)
		markSysDef(reqTypes)
		markSysDef(bugTypes)
		applyFlags := func(list []domain.YunxiaoWorkitemTypeOption) {
			for i := range list {
				if subIDSet[list[i].ID] {
					list[i].SubCompatible = true
				}
				if sysDefIDSet[list[i].ID] {
					list[i].SystemDefault = true
				}
			}
			sortYunxiaoWorkitemTypes(list)
		}
		applyFlags(subTypes)
		applyFlags(taskTypes)
		applyFlags(reqTypes)
		applyFlags(bugTypes)
	} else {
		sortYunxiaoWorkitemTypes(taskTypes)
		sortYunxiaoWorkitemTypes(reqTypes)
		sortYunxiaoWorkitemTypes(bugTypes)
	}

	seenType := map[string]bool{}
	addType := func(opt domain.YunxiaoWorkitemTypeOption) {
		if opt.ID == "" || seenType[opt.ID] {
			return
		}
		seenType[opt.ID] = true
		out.WorkitemTypes = append(out.WorkitemTypes, opt)
		if opt.Category == "Task" && out.DefaultTaskTypeID == "" {
			out.DefaultTaskTypeID = opt.ID
		}
		if opt.Category == "Req" && out.DefaultReqTypeID == "" {
			out.DefaultReqTypeID = opt.ID
		}
		if opt.Category == "Bug" && out.DefaultBugTypeID == "" {
			out.DefaultBugTypeID = opt.ID
		}
	}
	// Prefer parent-compatible SUB workitem types first (Task, then Req, then Bug), then project-wide Task/Req/Bug types.
	for _, opt := range subTypes {
		if opt.Category == "Task" {
			addType(opt)
		}
	}
	for _, opt := range taskTypes {
		addType(opt)
	}
	for _, opt := range subTypes {
		if opt.Category == "Req" {
			addType(opt)
		}
	}
	for _, opt := range reqTypes {
		addType(opt)
	}
	for _, opt := range subTypes {
		if opt.Category == "Bug" {
			addType(opt)
		}
	}
	for _, opt := range bugTypes {
		addType(opt)
	}
	if len(out.WorkitemTypes) > 0 {
		now := time.Now()
		y.memberMu.Lock()
		if y.splitTypeCache == nil {
			y.splitTypeCache = map[string]yxSplitTypeCacheEntry{}
		}
		y.splitTypeCache[typeCacheKey] = yxSplitTypeCacheEntry{
			types:             append([]domain.YunxiaoWorkitemTypeOption(nil), out.WorkitemTypes...),
			defaultTaskTypeID: out.DefaultTaskTypeID,
			defaultReqTypeID:  out.DefaultReqTypeID,
			defaultBugTypeID:  out.DefaultBugTypeID,
			fetchedAt:         now,
		}
		pruneYXCacheMap(y.splitTypeCache, func(v yxSplitTypeCacheEntry) time.Time { return v.fetchedAt }, 15*time.Minute, now)
		if len(subTypes) > 0 && parentWtID != "" {
			if y.splitSubTypeCache == nil {
				y.splitSubTypeCache = map[string]yxSplitSubTypeCacheEntry{}
			}
			y.splitSubTypeCache[credScope+"\x00"+orgID+":"+parentWtID] = yxSplitSubTypeCacheEntry{
				types:     append([]domain.YunxiaoWorkitemTypeOption(nil), subTypes...),
				fetchedAt: now,
			}
			pruneYXCacheMap(y.splitSubTypeCache, func(v yxSplitSubTypeCacheEntry) time.Time { return v.fetchedAt }, 15*time.Minute, now)
		}
		y.memberMu.Unlock()
	}
	return out
}

func parseYunxiaoSprints(raw string) []domain.YunxiaoSprintOption {
	objs := decodeJSONObjects(raw, "sprints", "items", "data", "result")
	if len(objs) == 0 {
		return nil
	}
	var doing, todo, other []domain.YunxiaoSprintOption
	seen := map[string]bool{}
	for _, obj := range objs {
		id := fallbackStr(strAny(obj["id"]), strAny(obj["identifier"]))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		st := strings.ToUpper(strings.TrimSpace(strAny(obj["status"])))
		opt := domain.YunxiaoSprintOption{
			ID:        id,
			Name:      fallbackStr(strAny(obj["name"]), id),
			Status:    st,
			StartDate: strAny(obj["startDate"]),
			EndDate:   strAny(obj["endDate"]),
		}
		switch st {
		case "DOING":
			doing = append(doing, opt)
		case "TODO":
			todo = append(todo, opt)
		default:
			other = append(other, opt)
		}
	}
	sortYunxiaoSprintsNewestFirst(doing)
	sortYunxiaoSprintsNewestFirst(other)
	out := make([]domain.YunxiaoSprintOption, 0, len(doing)+len(todo)+len(other))
	out = append(out, doing...)
	out = append(out, todo...)
	out = append(out, other...)
	return out
}

var yxSprintVersionRe = regexp.MustCompile(`(\d+)(?:\.(\d+))?(?:\.(\d+))?`)

func parseYunxiaoSprintTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		if n > 1e12 {
			return time.UnixMilli(n).UTC(), true
		}
		if n > 1e9 {
			return time.Unix(n, 0).UTC(), true
		}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func yunxiaoSprintVersionTuple(name string) (int, int, int, bool) {
	m := yxSprintVersionRe.FindStringSubmatch(name)
	if len(m) < 2 {
		return 0, 0, 0, false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	c, _ := strconv.Atoi(m[3])
	return a, b, c, true
}

func sortYunxiaoSprintsNewestFirst(list []domain.YunxiaoSprintOption) {
	sort.SliceStable(list, func(i, j int) bool {
		ei, okEi := parseYunxiaoSprintTime(list[i].EndDate)
		ej, okEj := parseYunxiaoSprintTime(list[j].EndDate)
		if okEi && okEj && !ei.Equal(ej) {
			return ei.After(ej)
		}
		si, okSi := parseYunxiaoSprintTime(list[i].StartDate)
		sj, okSj := parseYunxiaoSprintTime(list[j].StartDate)
		if okSi && okSj && !si.Equal(sj) {
			return si.After(sj)
		}
		a1, b1, c1, okV1 := yunxiaoSprintVersionTuple(list[i].Name)
		a2, b2, c2, okV2 := yunxiaoSprintVersionTuple(list[j].Name)
		if okV1 && okV2 {
			if a1 != a2 {
				return a1 > a2
			}
			if b1 != b2 {
				return b1 > b2
			}
			if c1 != c2 {
				return c1 > c2
			}
		}
		if okEi != okEj {
			return okEi
		}
		return strings.ToLower(list[i].Name) > strings.ToLower(list[j].Name)
	})
}

func resolveDefaultYunxiaoSprintID(parentSprintID string, sprints []domain.YunxiaoSprintOption, now time.Time) string {
	parentSprintID = strings.TrimSpace(parentSprintID)
	if len(sprints) == 0 {
		return parentSprintID
	}
	// Identify the newest active DOING sprint (sprints is already sorted DOING newest-first, then TODO).
	newestDoingID := ""
	hasFreshDoing := false
	for _, sp := range sprints {
		if sp.Status == "DOING" {
			if newestDoingID == "" {
				newestDoingID = sp.ID
			}
			if endT, ok := parseYunxiaoSprintTime(sp.EndDate); !ok || !endT.Before(now.AddDate(0, 0, -7)) {
				hasFreshDoing = true
			}
		}
	}
	if parentSprintID != "" {
		for _, sp := range sprints {
			if sp.ID == parentSprintID {
				// Keep parent sprint if it is still open and not clearly expired past a newer active DOING sprint.
				if sp.Status == "DOING" || sp.Status == "TODO" {
					if endT, ok := parseYunxiaoSprintTime(sp.EndDate); ok && endT.Before(now.AddDate(0, 0, -7)) && hasFreshDoing && newestDoingID != "" && newestDoingID != sp.ID {
						return newestDoingID
					}
					return sp.ID
				}
				break
			}
		}
	}
	if newestDoingID != "" {
		return newestDoingID
	}
	return sprints[0].ID
}

func parseYunxiaoVersions(raw string) []domain.YunxiaoVersionOption {
	objs := decodeJSONObjects(raw, "versions", "items", "data", "result")
	if len(objs) == 0 {
		return nil
	}
	var doing, todo, other []domain.YunxiaoVersionOption
	seen := map[string]bool{}
	for _, obj := range objs {
		id := fallbackStr(strAny(obj["id"]), strAny(obj["identifier"]))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		st := strings.ToUpper(strings.TrimSpace(strAny(obj["status"])))
		opt := domain.YunxiaoVersionOption{
			ID:     id,
			Name:   fallbackStr(strAny(obj["name"]), id),
			Status: st,
		}
		switch st {
		case "DOING":
			doing = append(doing, opt)
		case "TODO":
			todo = append(todo, opt)
		default:
			other = append(other, opt)
		}
	}
	out := make([]domain.YunxiaoVersionOption, 0, len(doing)+len(todo)+len(other))
	out = append(out, doing...)
	out = append(out, todo...)
	out = append(out, other...)
	return out
}

func trimNonEmptyIDs(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		v := strings.TrimSpace(s)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func normalizeYunxiaoTypeCat(catID, cat, name string) string {
	s := strings.ToLower(strings.TrimSpace(catID + " " + cat + " " + name))
	switch {
	case strings.Contains(s, "task") || strings.Contains(s, "任务"):
		return "Task"
	case strings.Contains(s, "req") || strings.Contains(s, "需求") || strings.Contains(s, "story") || strings.Contains(s, "feature"):
		return "Req"
	case strings.Contains(s, "bug") || strings.Contains(s, "缺陷"):
		return "Bug"
	default:
		return "Task"
	}
}

func yunxiaoCanonicalWorkitemTypeRank(cat, name string) int {
	n := strings.TrimSpace(name)
	switch cat {
	case "Task":
		if n == "任务" {
			return 0
		}
	case "Req":
		if n == "产品类需求" {
			return 0
		}
		if n == "需求" {
			return 1
		}
	case "Bug":
		if n == "缺陷" {
			return 0
		}
	}
	return 2
}

func sortYunxiaoWorkitemTypes(list []domain.YunxiaoWorkitemTypeOption) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.SubCompatible != b.SubCompatible {
			return a.SubCompatible
		}
		if a.SystemDefault != b.SystemDefault {
			return a.SystemDefault
		}
		ra := yunxiaoCanonicalWorkitemTypeRank(a.Category, a.Name)
		rb := yunxiaoCanonicalWorkitemTypeRank(b.Category, b.Name)
		if ra != rb {
			return ra < rb
		}
		return false
	})
}

func parseYunxiaoRelationSubTypes(raw string) []domain.YunxiaoWorkitemTypeOption {
	objs := decodeJSONObjects(raw, "workitemTypes", "workItemTypes", "items", "data", "result")
	if len(objs) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []domain.YunxiaoWorkitemTypeOption
	appendItem := func(item map[string]any) {
		id := fallbackStr(strAny(item["id"]), strAny(item["identifier"]))
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		cat := normalizeYunxiaoTypeCat(strAny(item["categoryId"]), strAny(item["category"]), strAny(item["name"]))
		out = append(out, domain.YunxiaoWorkitemTypeOption{
			ID:            id,
			Name:          fallbackStr(strAny(item["name"]), cat),
			Category:      cat,
			SubCompatible: true,
			SystemDefault: boolAny(item["systemDefault"]) || boolAny(item["defaultType"]),
		})
	}
	for _, obj := range objs {
		relType := strings.TrimSpace(strAny(obj["relationType"]))
		if relType != "" && !strings.EqualFold(relType, "SUB") {
			continue
		}
		var rawList any
		hasList := false
		if v, ok := obj["workitemTypeList"]; ok {
			rawList, hasList = v, true
		} else if v, ok := obj["workItemTypeList"]; ok {
			rawList, hasList = v, true
		}
		if hasList {
			if arr, ok := rawList.([]any); ok {
				for _, e := range arr {
					if m, ok := e.(map[string]any); ok {
						appendItem(m)
					}
				}
			}
			continue
		}
		appendItem(obj)
	}
	sortYunxiaoWorkitemTypes(out)
	return out
}

func parseYunxiaoCategoryWorkitemTypes(raw, category, fallbackName string) []domain.YunxiaoWorkitemTypeOption {
	objs := decodeJSONObjects(raw, "workitemTypes", "workItemTypes", "items", "data", "result")
	if len(objs) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []domain.YunxiaoWorkitemTypeOption
	for _, obj := range objs {
		id := fallbackStr(strAny(obj["id"]), strAny(obj["identifier"]))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, domain.YunxiaoWorkitemTypeOption{
			ID:            id,
			Name:          fallbackStr(strAny(obj["name"]), fallbackName),
			Category:      category,
			SystemDefault: boolAny(obj["systemDefault"]) || boolAny(obj["defaultType"]),
		})
	}
	sortYunxiaoWorkitemTypes(out)
	return out
}

func (y *YunxiaoAdapter) fetchParentSubWorkitemTypes(ctx context.Context, cfg domain.AppSettings, client *MCPClient, orgID string, parent domain.Task) []domain.YunxiaoWorkitemTypeOption {
	if y == nil || client == nil || strings.TrimSpace(orgID) == "" {
		return nil
	}
	parentWtID := strings.TrimSpace(parent.SourceWorkItemTypeID)
	if parentWtID == "" && parent.Source == domain.SourceYunxiao && strings.TrimSpace(parent.ExternalID) != "" {
		if rawWI, err := client.CallTool(ctx, "yunxiao__get_work_item", map[string]any{
			"organizationId": orgID,
			"workItemId":     strings.TrimSpace(parent.ExternalID),
		}); err == nil {
			if objs := decodeJSONObjects(rawWI, "workitem", "data", "result"); len(objs) > 0 {
				parentWtID = extractObjectID(objs[0]["workitemType"], objs[0]["workitemTypeId"], objs[0]["workItemTypeId"])
			}
		}
	}
	if parentWtID == "" {
		return nil
	}
	cacheKey := yunxiaoCredScope(cfg) + "\x00" + orgID + ":" + parentWtID
	y.memberMu.Lock()
	if y.splitSubTypeCache != nil {
		if ce, ok := y.splitSubTypeCache[cacheKey]; ok && time.Since(ce.fetchedAt) < 15*time.Minute && len(ce.types) > 0 {
			out := append([]domain.YunxiaoWorkitemTypeOption(nil), ce.types...)
			y.memberMu.Unlock()
			return out
		}
	}
	y.memberMu.Unlock()

	rawSub, err := client.CallTool(ctx, "yunxiao__list_work_item_relation_work_item_types", map[string]any{
		"organizationId": orgID,
		"workItemTypeId": parentWtID,
		"relationType":   "SUB",
	})
	if err != nil {
		return nil
	}
	types := parseYunxiaoRelationSubTypes(rawSub)
	if len(types) > 0 {
		now := time.Now()
		y.memberMu.Lock()
		if y.splitSubTypeCache == nil {
			y.splitSubTypeCache = map[string]yxSplitSubTypeCacheEntry{}
		}
		y.splitSubTypeCache[cacheKey] = yxSplitSubTypeCacheEntry{
			types:     append([]domain.YunxiaoWorkitemTypeOption(nil), types...),
			fetchedAt: now,
		}
		pruneYXCacheMap(y.splitSubTypeCache, func(v yxSplitSubTypeCacheEntry) time.Time { return v.fetchedAt }, 15*time.Minute, now)
		y.memberMu.Unlock()
	}
	return types
}

// CreateLinkedSubWorkItem creates a Yunxiao work item in the same project and guarantees visibility on the original
// requirement via parentId (子工作项) with automatic fallback to create_workitem_relation_record(ASSOCIATED).
func (y *YunxiaoAdapter) CreateLinkedSubWorkItem(ctx context.Context, cfg domain.AppSettings, parent domain.Task, req CreateLinkedWorkItemRequest) (CreateLinkedWorkItemResult, error) {
	ep := resolveYunxiaoEndpoint(cfg)
	if ep == "" {
		return CreateLinkedWorkItemResult{}, errors.New("未配置云效 MCP")
	}
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 20*time.Second)

	orgID := strings.TrimSpace(parent.SourceOrgID)
	if orgID == "" {
		orgID = strings.TrimSpace(cfg.YunxiaoOrgID)
	}
	curUID, curUName := y.currentUser(ctx, cfg)
	if orgID == "" {
		orgRaw, err := client.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{})
		if err != nil {
			return CreateLinkedWorkItemResult{}, fmt.Errorf("获取云效组织失败: %w", err)
		}
		orgID = strings.TrimSpace(extractJSONField(orgRaw, "lastOrganization", "organizationId", "id"))
		if curUID == "" {
			curUID = strings.TrimSpace(extractJSONField(orgRaw, "userId"))
		}
	}
	if orgID == "" {
		return CreateLinkedWorkItemResult{}, errors.New("无法解析云效组织 ID")
	}

	spaceID := strings.TrimSpace(req.ProjectID)
	spaceName := ""
	if spaceID != "" {
		// Resolve friendly project name from cache (or matching Yunxiao parent).
		projListKey := yunxiaoCredScope(cfg) + "\x00" + orgID
		y.memberMu.Lock()
		if y.projListCache != nil {
			if ce, ok := y.projListCache[projListKey]; ok {
				for _, p := range ce.projects {
					if p.ID == spaceID {
						spaceName = p.Name
						break
					}
				}
			}
		}
		y.memberMu.Unlock()
		if spaceName == "" && parent.Source == domain.SourceYunxiao && strings.TrimSpace(parent.SourceProjectID) == spaceID {
			spaceName = strings.TrimSpace(parent.SourceProject)
		}
	}
	if spaceID == "" && parent.Source == domain.SourceYunxiao {
		spaceID = strings.TrimSpace(parent.SourceProjectID)
		spaceName = strings.TrimSpace(parent.SourceProject)
	}
	if spaceID == "" || spaceName == "" {
		if projRaw, pErr := client.CallTool(ctx, "yunxiao__search_projects", map[string]any{"organizationId": orgID, "perPage": 50}); pErr == nil {
			projs := parseYunxiaoProjects(projRaw)
			if spaceID != "" {
				for _, p := range projs {
					if p.ID == spaceID {
						spaceName = p.Name
						break
					}
				}
			} else {
				if len(cfg.IncludedYXProjects) > 0 {
					allow := toTrimmedSet(cfg.IncludedYXProjects)
					for _, p := range projs {
						if allow[p.ID] || allow[p.Name] {
							spaceID, spaceName = p.ID, p.Name
							break
						}
					}
				}
				if spaceID == "" && len(projs) > 0 {
					spaceID, spaceName = projs[0].ID, projs[0].Name
				}
			}
		}
	}
	if spaceID == "" {
		return CreateLinkedWorkItemResult{}, errors.New("未找到目标云效项目，请检查「设置 → 云效」中的目标项目配置")
	}

	parentExtID := ""
	if parent.Source == domain.SourceYunxiao && strings.TrimSpace(parent.ExternalID) != "" {
		parentExtID = strings.TrimSpace(parent.ExternalID)
	}

	cat := strings.TrimSpace(req.WorkitemCategory)
	switch strings.ToLower(cat) {
	case "req":
		cat = "Req"
	case "bug":
		cat = "Bug"
	default:
		cat = "Task"
	}
	wtID := strings.TrimSpace(req.WorkitemTypeID)
	wtName := ""

	var parentSubTypes []domain.YunxiaoWorkitemTypeOption
	if parentExtID != "" && (strings.TrimSpace(parent.SourceProjectID) == "" || spaceID == strings.TrimSpace(parent.SourceProjectID)) {
		parentSubTypes = y.fetchParentSubWorkitemTypes(ctx, cfg, client, orgID, parent)
		if len(parentSubTypes) > 0 && strings.TrimSpace(req.WorkitemTypeID) == "" && strings.TrimSpace(req.WorkitemCategory) == "" {
			picked := parentSubTypes[0]
			for _, st := range parentSubTypes {
				if st.Category == "Task" {
					picked = st
					break
				}
			}
			wtID = picked.ID
			wtName = picked.Name
			cat = picked.Category
		} else if len(parentSubTypes) > 0 && wtID == "" {
			for _, st := range parentSubTypes {
				if st.Category == cat {
					wtID = st.ID
					wtName = st.Name
					break
				}
			}
		}
	}

	if wtID == "" {
		if wtRaw, wErr := client.CallTool(ctx, "yunxiao__list_work_item_types", map[string]any{
			"organizationId": orgID,
			"projectId":      spaceID,
			"category":       cat,
		}); wErr == nil {
			if opts := parseYunxiaoCategoryWorkitemTypes(wtRaw, cat, map[string]string{"Task": "任务", "Req": "需求", "Bug": "缺陷"}[cat]); len(opts) > 0 {
				wtID = opts[0].ID
				wtName = opts[0].Name
			}
		}
		if wtID == "" && cat != "Task" {
			if wtRaw, wErr := client.CallTool(ctx, "yunxiao__list_work_item_types", map[string]any{
				"organizationId": orgID,
				"projectId":      spaceID,
				"category":       "Task",
			}); wErr == nil {
				if opts := parseYunxiaoCategoryWorkitemTypes(wtRaw, "Task", "任务"); len(opts) > 0 {
					wtID = opts[0].ID
					wtName = opts[0].Name
					cat = "Task"
				}
			}
		}
	}
	if len(parentSubTypes) > 0 && wtID != "" {
		inSub := false
		for _, st := range parentSubTypes {
			if st.ID == wtID {
				inSub = true
				if wtName == "" {
					wtName = st.Name
				}
				break
			}
		}
		if !inSub {
			for _, st := range parentSubTypes {
				if st.Category == cat {
					wtID = st.ID
					wtName = st.Name
					break
				}
			}
		}
	}
	if wtID == "" {
		return CreateLinkedWorkItemResult{}, errors.New("无法获取云效工作项类型 ID")
	}

	assignedTo := strings.TrimSpace(req.AssigneeID)
	assignedName := strings.TrimSpace(req.AssigneeName)
	fellBackToSelf := false
	// Guard against stale/non-accountId strings (e.g. Chinese display name "梁子实" or synthesized ASCII name
	// where assignedTo == assignedName): auto-resolve via currentUser or project/org member list before calling Yunxiao API.
	if (assignedTo == "" && assignedName != "") || (assignedTo != "" && (!IsLikelyYunxiaoAccountID(assignedTo) || (assignedName != "" && strings.EqualFold(assignedTo, assignedName)))) {
		lookupName := assignedName
		if lookupName == "" {
			lookupName = assignedTo
		}
		resolved := ""
		if lookupName != "" {
			if curUID != "" && curUName != "" && strings.EqualFold(curUName, lookupName) {
				resolved = curUID
				assignedName = curUName
			} else {
				for _, m := range y.fetchProjectMembers(ctx, cfg, orgID, spaceID) {
					if !IsLikelyYunxiaoAccountID(m.ID) {
						continue
					}
					if strings.EqualFold(strings.TrimSpace(m.Name), lookupName) || (m.Username != "" && strings.EqualFold(strings.TrimSpace(m.Username), lookupName)) {
						resolved = strings.TrimSpace(m.ID)
						assignedName = fallbackStr(strings.TrimSpace(m.Name), lookupName)
						break
					}
				}
			}
		}
		if resolved != "" {
			assignedTo = resolved
		} else if lookupName != "" && !IsLikelyYunxiaoAccountID(assignedTo) {
			return CreateLinkedWorkItemResult{}, fmt.Errorf("未找到成员「%s」的有效云效账号 ID，请确认云效 PAT 或环境变量 YUNXIAO_ACCESS_TOKEN 已配置，并在「成员分工」重新绑定", lookupName)
		}
	}
	if assignedTo == "" {
		assignedTo = curUID
		fellBackToSelf = curUID != ""
	}
	if assignedTo == "" {
		return CreateLinkedWorkItemResult{}, errors.New("未指定负责人且无法获取当前云效用户 ID")
	}

	baseArgs := map[string]any{
		"organizationId": orgID,
		"spaceId":        spaceID,
		"subject":        strings.TrimSpace(req.Title),
		"workitemTypeId": wtID,
		"assignedTo":     assignedTo,
		"formatType":     "MARKDOWN",
	}
	if strings.TrimSpace(req.Description) != "" {
		baseArgs["description"] = req.Description
	}
	if sp := strings.TrimSpace(req.SprintID); sp != "" {
		baseArgs["sprint"] = sp
	}
	if vers := trimNonEmptyIDs(req.VersionIDs); len(vers) > 0 {
		baseArgs["versions"] = vers
	}
	if parts := trimNonEmptyIDs(req.ParticipantIDs); len(parts) > 0 {
		baseArgs["participants"] = parts
	}
	if trks := trimNonEmptyIDs(req.TrackerIDs); len(trks) > 0 {
		baseArgs["trackers"] = trks
	}
	if verif := strings.TrimSpace(req.VerifierID); verif != "" {
		baseArgs["verifier"] = verif
	}

	reqCF, dateEndIDs := y.resolveRequiredCustomFieldValues(ctx, client, orgID, spaceID, wtID, assignedTo, req.Title, parent.DueAt)

	var raw string
	var err error
	relType := ""
	if parentExtID != "" {
		argsWithParent := make(map[string]any, len(baseArgs)+1)
		for k, v := range baseArgs {
			argsWithParent[k] = v
		}
		argsWithParent["parentId"] = parentExtID
		raw, err = callYunxiaoCreateWorkItemWithRetry(ctx, client, argsWithParent, reqCF, dateEndIDs)
		if err == nil {
			relType = "PARENT_CHILD"
		} else if shouldFallbackYunxiaoParentID(ctx, err) {
			// Only fall back without parentId on hierarchy/parent validation errors, NEVER on timeout/auth/network/500 errors (prevents duplicate creation!)
			raw, err = callYunxiaoCreateWorkItemWithRetry(ctx, client, baseArgs, reqCF, dateEndIDs)
		}
	} else {
		raw, err = callYunxiaoCreateWorkItemWithRetry(ctx, client, baseArgs, reqCF, dateEndIDs)
	}
	if err != nil {
		return CreateLinkedWorkItemResult{}, fmt.Errorf("创建云效子工作项失败: %w", err)
	}

	out := CreateLinkedWorkItemResult{
		OrgID:            orgID,
		ProjectID:        spaceID,
		ProjectName:      spaceName,
		Status:           "待处理",
		WorkitemTypeID:   wtID,
		WorkitemTypeName: fallbackStr(wtName, map[string]string{"Task": "任务", "Req": "需求", "Bug": "缺陷"}[cat]),
		WorkitemCategory: cat,
		RelationType:     relType,
		AssignedToID:     assignedTo,
		FellBackToSelf:   fellBackToSelf,
	}
	if fellBackToSelf && curUName != "" {
		out.AssignedToName = curUName
	} else if assignedName != "" {
		out.AssignedToName = assignedName
	}
	objs := decodeJSONObjects(raw, "workitem", "data", "result")
	if len(objs) > 0 {
		out.WorkitemID = fallbackStr(strAny(objs[0]["id"]), fallbackStr(strAny(objs[0]["workitemId"]), strAny(objs[0]["identifier"])))
		out.SerialNumber = fallbackStr(strAny(objs[0]["serialNumber"]), strAny(objs[0]["identifier"]))
		if st := extractObjectName(objs[0]["status"], objs[0]["statusName"]); st != "" {
			out.Status = st
		}
		if tn := extractObjectName(objs[0]["workitemType"], objs[0]["workitemTypeName"]); tn != "" {
			out.WorkitemTypeName = tn
		}
		if an := extractObjectName(objs[0]["assignedTo"], objs[0]["assignee"]); an != "" {
			out.AssignedToName = an
		}
	}
	if out.WorkitemID == "" {
		out.WorkitemID = strings.TrimSpace(extractJSONField(raw, "id", "workitemId", "identifier"))
	}
	if out.WorkitemID == "" {
		return out, errors.New("云效未返回新建工作项 ID")
	}
	out.URL = fmt.Sprintf("https://devops.aliyun.com/projex/project/%s/workitem/%s", spaceID, out.WorkitemID)

	// Verify Yunxiao actually persisted parentId (Yunxiao returns HTTP 200 with "parentId": null when
	// parent/child workitem types are incompatible or cross-project). Never falsely claim PARENT_CHILD.
	if parentExtID != "" && out.RelationType == "PARENT_CHILD" {
		var actualParentID string
		var hasExplicitParentKey bool
		if len(objs) > 0 {
			actualParentID = extractObjectID(objs[0]["parentId"], objs[0]["parentIdentifier"], objs[0]["parent"])
			if _, ok := objs[0]["parentId"]; ok {
				hasExplicitParentKey = true
			} else if _, ok := objs[0]["parentIdentifier"]; ok {
				hasExplicitParentKey = true
			} else if _, ok := objs[0]["parent"]; ok {
				hasExplicitParentKey = true
			}
		}
		if actualParentID != parentExtID {
			confirmedDropped := false
			if actualParentID != "" {
				confirmedDropped = true
			} else {
				verified := false
				if rawWI, gErr := client.CallTool(ctx, "yunxiao__get_work_item", map[string]any{
					"organizationId": orgID,
					"workItemId":     out.WorkitemID,
				}); gErr == nil {
					if wiObjs := decodeJSONObjects(rawWI, "workitem", "data", "result"); len(wiObjs) > 0 {
						wiObj := wiObjs[0]
						_, hasPID := wiObj["parentId"]
						_, hasPIdent := wiObj["parentIdentifier"]
						_, hasPObj := wiObj["parent"]
						if strAny(wiObj["id"]) != "" || strAny(wiObj["identifier"]) != "" || strAny(wiObj["subject"]) != "" || strAny(wiObj["serialNumber"]) != "" || hasPID || hasPIdent || hasPObj {
							verified = true
							verifiedParentID := extractObjectID(wiObj["parentId"], wiObj["parentIdentifier"], wiObj["parent"])
							if verifiedParentID != parentExtID {
								confirmedDropped = true
							}
						}
					}
				}
				if !verified && hasExplicitParentKey {
					confirmedDropped = true
				}
			}
			if confirmedDropped {
				out.RelationType = ""
			}
		}
	}

	appendWarning := func(msg string) {
		if msg == "" {
			return
		}
		if out.RelationWarning != "" {
			out.RelationWarning += "；" + msg
		} else {
			out.RelationWarning = msg
		}
	}

	// Upload any attached images / files via yunxiao__create_workitem_attachment (3-step embed workflow for images).
	if len(req.Attachments) > 0 {
		if attWarn := uploadYunxiaoWorkitemAttachments(ctx, client, orgID, out.WorkitemID, req.Description, req.Attachments); attWarn != "" {
			appendWarning(attWarn)
		}
	}

	// If parentId fallback occurred or Yunxiao silently dropped parentId, first try establishing a real SUB
	// relation; if Yunxiao rejects that hierarchy (or cross-project parent-child), fall back to ASSOCIATED.
	if parentExtID != "" && out.RelationType == "" {
		if _, subErr := client.CallTool(ctx, "yunxiao__create_workitem_relation_record", map[string]any{
			"organizationId":    orgID,
			"workItemId":        parentExtID,
			"relatedWorkItemId": out.WorkitemID,
			"relationType":      "SUB",
		}); subErr == nil {
			out.RelationType = "PARENT_CHILD"
		}
		if out.RelationType == "" {
			if _, relErr := client.CallTool(ctx, "yunxiao__create_workitem_relation_record", map[string]any{
				"organizationId":    orgID,
				"workItemId":        parentExtID,
				"relatedWorkItemId": out.WorkitemID,
				"relationType":      "ASSOCIATED",
			}); relErr == nil {
				out.RelationType = "ASSOCIATED"
				appendWarning("云效父项类型不支持将该子项挂为「子项」，已自动建立「关联项」关系")
			} else {
				appendWarning(fmt.Sprintf("工作项已建但自动关联原需求失败: %v", relErr))
			}
		}
	}
	return out, nil
}

func shouldFallbackYunxiaoParentID(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	low := strings.ToLower(err.Error())
	// Never retry creation without parentId on timeout, auth, rate-limit, 5xx, or transport failure (risks duplicate work items!)
	for _, block := range []string{"deadline", "timeout", "timed out", "canceled", "cancelled", "401", "403", "unauthorized", "forbidden", "connection refused", "reset by peer", "broken pipe", "eof", "500", "internal server error", "502", "503", "504", "rate limit", "too many"} {
		if strings.Contains(low, block) {
			return false
		}
	}
	return true
}

func (y *YunxiaoAdapter) fetchWorkitemTypeFieldConfigs(ctx context.Context, client *MCPClient, orgID, spaceID, wtID string) []yxFieldConfig {
	if client == nil || orgID == "" || spaceID == "" || wtID == "" {
		return nil
	}
	cacheKey := yunxiaoClientCredScope(client) + "\x00" + orgID + "|" + spaceID + "|" + wtID
	y.memberMu.Lock()
	if ent, ok := y.fieldConfigCache[cacheKey]; ok && time.Since(ent.fetchedAt) < 10*time.Minute {
		out := append([]yxFieldConfig(nil), ent.fields...)
		y.memberMu.Unlock()
		return out
	}
	y.memberMu.Unlock()

	raw, err := client.CallTool(ctx, "yunxiao__get_work_item_type_field_config", map[string]any{
		"organizationId": orgID,
		"projectId":      spaceID,
		"workItemTypeId": wtID,
	})
	if err != nil {
		return nil
	}
	fields := parseYunxiaoFieldConfigs(raw)
	if len(fields) > 0 {
		now := time.Now()
		y.memberMu.Lock()
		if y.fieldConfigCache == nil {
			y.fieldConfigCache = make(map[string]yxFieldConfigCacheEntry)
		}
		y.fieldConfigCache[cacheKey] = yxFieldConfigCacheEntry{
			fields:    fields,
			fetchedAt: now,
		}
		pruneYXCacheMap(y.fieldConfigCache, func(v yxFieldConfigCacheEntry) time.Time { return v.fetchedAt }, 10*time.Minute, now)
		y.memberMu.Unlock()
	}
	return fields
}

func parseYunxiaoFieldConfigs(raw string) []yxFieldConfig {
	objs := decodeJSONObjects(raw, "fields", "fieldConfigs", "data", "items", "result")
	if len(objs) == 0 {
		return nil
	}
	out := make([]yxFieldConfig, 0, len(objs))
	for _, obj := range objs {
		id := strings.TrimSpace(fallbackStr(strAny(obj["id"]), strAny(obj["fieldId"])))
		if id == "" {
			continue
		}
		reqVal := false
		switch v := obj["required"].(type) {
		case bool:
			reqVal = v
		case string:
			reqVal = strings.EqualFold(strings.TrimSpace(v), "true")
		}
		fc := yxFieldConfig{
			ID:           id,
			Name:         strings.TrimSpace(fallbackStr(strAny(obj["name"]), strAny(obj["fieldName"]))),
			Type:         strings.TrimSpace(strAny(obj["type"])),
			Format:       strings.TrimSpace(fallbackStr(strAny(obj["format"]), strAny(obj["fieldFormat"]))),
			DefaultValue: strings.TrimSpace(strAny(obj["defaultValue"])),
			Required:     reqVal,
		}
		if rawOpts, ok := obj["options"].([]any); ok && len(rawOpts) > 0 {
			for _, ro := range rawOpts {
				om, ok := ro.(map[string]any)
				if !ok {
					continue
				}
				opt := yxFieldOption{
					ID:           strings.TrimSpace(fallbackStr(strAny(om["id"]), strAny(om["identifier"]))),
					Value:        strings.TrimSpace(strAny(om["value"])),
					DisplayValue: strings.TrimSpace(strAny(om["displayValue"])),
				}
				if opt.ID != "" || opt.Value != "" {
					fc.Options = append(fc.Options, opt)
				}
			}
		}
		out = append(out, fc)
	}
	return out
}

func parseYunxiaoDateHint(hint string, now time.Time) (string, bool) {
	s := strings.TrimSpace(hint)
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, "今日") || strings.HasPrefix(s, "今天") {
		return now.Format("2006-01-02"), true
	}
	if strings.HasPrefix(s, "明日") || strings.HasPrefix(s, "明天") {
		return now.AddDate(0, 0, 1).Format("2006-01-02"), true
	}
	if strings.HasPrefix(s, "后天") {
		return now.AddDate(0, 0, 2).Format("2006-01-02"), true
	}
	if t, ok := parseSourceTime(s); ok {
		return t.Format("2006-01-02"), true
	}
	// Handle short "MM-DD" or "MM-DD HH:mm" badges produced by StarHelm
	parts := strings.Fields(s)
	if len(parts) > 0 && len(parts[0]) == 5 && parts[0][2] == '-' {
		if t, err := time.ParseInLocation("2006-01-02", fmt.Sprintf("%04d-%s", now.Year(), parts[0]), now.Location()); err == nil {
			return t.Format("2006-01-02"), true
		}
	}
	return "", false
}

func pickYunxiaoDefaultOption(opts []yxFieldOption) string {
	if len(opts) == 0 {
		return ""
	}
	for _, want := range []string{"中", "一般", "普通", "normal", "medium", "b", "c", "待处理", "默认"} {
		for _, o := range opts {
			v := strings.ToLower(strings.TrimSpace(fallbackStr(o.DisplayValue, o.Value)))
			if v == want {
				return fallbackStr(o.ID, o.Value)
			}
		}
	}
	return fallbackStr(opts[0].ID, opts[0].Value)
}

func buildRequiredCustomFieldValues(fields []yxFieldConfig, assignedTo, title, parentDue string, now time.Time) (map[string]string, map[string]bool) {
	if len(fields) == 0 {
		return nil, nil
	}
	nativeFields := map[string]bool{
		"subject": true, "description": true, "assignedto": true, "sprint": true,
		"versions": true, "participants": true, "trackers": true, "verifier": true,
		"labels": true, "parentid": true, "spaceid": true, "workitemtypeid": true,
		"status": true, "category": true,
	}
	today := now.Format("2006-01-02")
	endDate := now.AddDate(0, 0, 1).Format("2006-01-02")
	if parsedDue, ok := parseYunxiaoDateHint(parentDue, now); ok && parsedDue >= today {
		endDate = parsedDue
	}

	cf := make(map[string]string)
	dateEndIDs := make(map[string]bool) // maps date fieldID -> true if end-of-day (finish/due), false if start-of-day

	for _, f := range fields {
		if !f.Required {
			continue
		}
		idLow := strings.ToLower(strings.TrimSpace(f.ID))
		fmtLow := strings.ToLower(strings.TrimSpace(f.Format))
		if idLow == "" || nativeFields[idLow] || fmtLow == "auto" || idLow == "101587" {
			continue
		}
		def := strings.TrimSpace(f.DefaultValue)
		if def != "" && def != "[]" && !strings.EqualFold(def, "null") {
			cf[f.ID] = def
			continue
		}
		nameLow := strings.ToLower(f.Name)
		isEndField := f.ID == "80" || strings.Contains(nameLow, "完成") || strings.Contains(nameLow, "结束") || strings.Contains(nameLow, "截止") || strings.Contains(nameLow, "end") || strings.Contains(nameLow, "due")
		switch fmtLow {
		case "date":
			if isEndField {
				cf[f.ID] = endDate
				dateEndIDs[f.ID] = true
			} else {
				cf[f.ID] = today
				dateEndIDs[f.ID] = false
			}
		case "datetime":
			if isEndField {
				cf[f.ID] = endDate + " 18:00:00"
			} else {
				cf[f.ID] = today + " 09:00:00"
			}
		case "float", "int", "integer", "number", "decimal":
			if f.ID == "101587" || strings.Contains(nameLow, "实际工时") {
				// Yunxiao blocks controlled actual-effort field 101587 in create_work_item customFieldValues.
				continue
			}
			if f.ID == "101586" || strings.Contains(nameLow, "工时") {
				cf[f.ID] = "4"
			} else {
				cf[f.ID] = "1"
			}
		case "list", "multilist", "radio", "checkbox", "select":
			if optVal := pickYunxiaoDefaultOption(f.Options); optVal != "" {
				cf[f.ID] = optVal
			}
		case "user", "multiuser":
			if strings.TrimSpace(assignedTo) != "" {
				cf[f.ID] = strings.TrimSpace(assignedTo)
			}
		case "string", "text", "textarea":
			cf[f.ID] = fallbackStr(truncate(strings.TrimSpace(title), 64), "-")
		}
	}
	if len(cf) == 0 {
		return nil, nil
	}
	return cf, dateEndIDs
}

func (y *YunxiaoAdapter) resolveRequiredCustomFieldValues(ctx context.Context, client *MCPClient, orgID, spaceID, wtID, assignedTo, title, parentDue string) (map[string]string, map[string]bool) {
	fields := y.fetchWorkitemTypeFieldConfigs(ctx, client, orgID, spaceID, wtID)
	return buildRequiredCustomFieldValues(fields, assignedTo, title, parentDue, time.Now())
}

func cloneArgsWithCustomFields(base map[string]any, cf map[string]string) map[string]any {
	out := make(map[string]any, len(base)+1)
	for k, v := range base {
		out[k] = v
	}
	if len(cf) > 0 {
		cp := make(map[string]string, len(cf))
		for k, v := range cf {
			cp[k] = v
		}
		out["customFieldValues"] = cp
	}
	return out
}

// callYunxiaoCreateWorkItemWithRetry calls yunxiao__create_work_item with auto-populated required customFieldValues
// and performs at most 2 targeted 400 validation adaptations (date format YYYY-MM-DD -> YYYY-MM-DD HH:mm:ss, or stripping
// controlled effort field 101586 if rejected). Never retries on 5xx/timeout/network errors.
func callYunxiaoCreateWorkItemWithRetry(ctx context.Context, client *MCPClient, baseArgs map[string]any, customFields map[string]string, dateEndIDs map[string]bool) (string, error) {
	curCF := make(map[string]string, len(customFields))
	for k, v := range customFields {
		curCF[k] = v
	}
	curDateEnds := make(map[string]bool, len(dateEndIDs))
	for k, v := range dateEndIDs {
		curDateEnds[k] = v
	}
	raw, err := client.CallTool(ctx, "yunxiao__create_work_item", cloneArgsWithCustomFields(baseArgs, curCF))
	if err == nil || !shouldFallbackYunxiaoParentID(ctx, err) {
		return raw, err
	}

	triedFullDate := false
	triedStripEffort := false
	triedBackfillPlanDates := false
	for attempt := 0; attempt < 3 && err != nil; attempt++ {
		low := strings.ToLower(err.Error())
		if !strings.Contains(low, "400") && !strings.Contains(low, "invalid") && !strings.Contains(low, "invaild") && !strings.Contains(low, "格式") && !strings.Contains(low, "受控") && !strings.Contains(low, "不能为空") {
			break
		}
		changed := false
		if !triedStripEffort && (curCF["101586"] != "" || curCF["101587"] != "") && (strings.Contains(low, "101586") || strings.Contains(low, "101587") || strings.Contains(low, "工时") || strings.Contains(low, "受控")) {
			delete(curCF, "101586")
			delete(curCF, "101587")
			triedStripEffort = true
			changed = true
		} else if !triedBackfillPlanDates && (strings.Contains(low, "计划开始时间") || strings.Contains(low, "计划完成时间")) && (strings.Contains(low, "不能为空") || strings.Contains(low, "required") || strings.Contains(low, "missing")) {
			now := time.Now()
			if curCF["79"] == "" && strings.Contains(low, "计划开始时间") {
				curCF["79"] = now.Format("2006-01-02")
				curDateEnds["79"] = false
				changed = true
			}
			if curCF["80"] == "" && (strings.Contains(low, "计划完成时间") || curCF["79"] != "") {
				curCF["80"] = now.AddDate(0, 0, 1).Format("2006-01-02")
				curDateEnds["80"] = true
				changed = true
			}
			triedBackfillPlanDates = true
		} else if !triedFullDate && len(curDateEnds) > 0 && (strings.Contains(low, "时间") || strings.Contains(low, "日期") || strings.Contains(low, "date") || strings.Contains(low, "format")) {
			for fid, isEnd := range curDateEnds {
				if v, ok := curCF[fid]; ok && len(v) == 10 {
					if isEnd {
						curCF[fid] = v + " 23:59:59"
					} else {
						curCF[fid] = v + " 00:00:00"
					}
					changed = true
				}
			}
			triedFullDate = true
		}
		if !changed {
			break
		}
		raw, err = client.CallTool(ctx, "yunxiao__create_work_item", cloneArgsWithCustomFields(baseArgs, curCF))
	}
	return raw, err
}

func uploadYunxiaoWorkitemAttachments(ctx context.Context, client *MCPClient, orgID, workItemID, baseDesc string, attachments []domain.SplitRefFile) string {
	if client == nil || orgID == "" || workItemID == "" || len(attachments) == 0 {
		return ""
	}
	const maxAttachBytes = 10 * 1024 * 1024
	seen := make(map[string]bool, len(attachments))
	var embedLines []string
	var warnings []string
	uploadedCount := 0

	for _, att := range attachments {
		if uploadedCount >= 12 {
			break
		}
		p := strings.TrimSpace(att.StoredPath)
		if p == "" {
			continue
		}
		key := strings.ToLower(filepath.Clean(p))
		if seen[key] {
			continue
		}
		seen[key] = true

		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() <= 0 {
			continue
		}
		fileName := strings.TrimSpace(att.Name)
		if fileName == "" {
			fileName = filepath.Base(p)
		}
		ext := strings.ToLower(filepath.Ext(fileName))
		if ext == "" {
			ext = strings.ToLower(filepath.Ext(p))
			if ext != "" {
				fileName += ext
			}
		}
		if ext == ".svg" || ext == ".tiff" || ext == ".tif" {
			warnings = append(warnings, fmt.Sprintf("云效不支持上传 %s 格式附件(%s)", ext, fileName))
			continue
		}
		if fi.Size() > maxAttachBytes {
			warnings = append(warnings, fmt.Sprintf("附件 %s 超过 10MB 上限，已跳过", fileName))
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("读取附件 %s 失败", fileName))
			continue
		}
		raw, err := client.CallTool(ctx, "yunxiao__create_workitem_attachment", map[string]any{
			"organizationId": orgID,
			"workItemId":     workItemID,
			"fileName":       fileName,
			"fileContent":    base64.StdEncoding.EncodeToString(data),
		})
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("上传附件 %s 失败: %v", fileName, err))
			continue
		}
		uploadedCount++
		isImg := att.IsImage || ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".gif" || ext == ".bmp"
		if isImg {
			embedMd := strings.TrimSpace(extractJSONField(raw, "embedMarkdown"))
			if embedMd == "" {
				if embedURL := strings.TrimSpace(extractJSONField(raw, "embedUrl")); embedURL != "" {
					embedMd = fmt.Sprintf("![%s](%s)", fileName, embedURL)
				}
			}
			if embedMd != "" {
				embedLines = append(embedLines, embedMd)
			}
		}
	}

	if len(embedLines) > 0 {
		merged := strings.TrimSpace(baseDesc)
		block := strings.Join(embedLines, "\n\n")
		if merged != "" {
			merged += "\n\n" + block
		} else {
			merged = block
		}
		if _, err := client.CallTool(ctx, "yunxiao__update_work_item", map[string]any{
			"organizationId": orgID,
			"workItemId":     workItemID,
			"updateWorkItemFields": map[string]any{
				"description": merged,
				"formatType":  "MARKDOWN",
			},
		}); err != nil {
			warnings = append(warnings, fmt.Sprintf("图片已上传为附件，但写入描述失败: %v", err))
		}
	}
	return strings.Join(warnings, "；")
}

// LinkWorkItemDependency records a DEPEND_ON relation between two Yunxiao subtasks.
func (y *YunxiaoAdapter) LinkWorkItemDependency(ctx context.Context, cfg domain.AppSettings, orgID, dependentID, prerequisiteID string) error {
	ep := resolveYunxiaoEndpoint(cfg)
	if ep == "" || orgID == "" || dependentID == "" || prerequisiteID == "" || dependentID == prerequisiteID {
		return nil
	}
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 12*time.Second)
	_, err := client.CallTool(ctx, "yunxiao__create_workitem_relation_record", map[string]any{
		"organizationId":    orgID,
		"workItemId":        dependentID,
		"relatedWorkItemId": prerequisiteID,
		"relationType":      "DEPEND_ON",
	})
	return err
}

// RefreshSplitChildrenStatuses fetches live Yunxiao status and assignee for tracked split subtasks.
func (y *YunxiaoAdapter) RefreshSplitChildrenStatuses(ctx context.Context, cfg domain.AppSettings, orgID string, children []domain.SplitChildRecord) map[string]SplitChildStatusUpdate {
	res := make(map[string]SplitChildStatusUpdate)
	ep := resolveYunxiaoEndpoint(cfg)
	if ep == "" || len(children) == 0 {
		return res
	}
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 12*time.Second)
	if orgID == "" {
		for _, ch := range children {
			if strings.TrimSpace(ch.YunxiaoOrgID) != "" {
				orgID = strings.TrimSpace(ch.YunxiaoOrgID)
				break
			}
		}
	}
	if orgID == "" {
		orgID = strings.TrimSpace(cfg.YunxiaoOrgID)
	}
	if orgID == "" {
		if orgRaw, err := client.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{}); err == nil {
			orgID = strings.TrimSpace(extractJSONField(orgRaw, "lastOrganization", "organizationId", "id"))
		}
	}
	if orgID == "" {
		return res
	}
	var mu sync.Mutex
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, ch := range children {
		yxID := strings.TrimSpace(ch.YunxiaoID)
		if yxID == "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(id string) {
			defer wg.Done()
			defer func() { <-sem }()
			rawWI, err := client.CallTool(ctx, "yunxiao__get_work_item", map[string]any{
				"organizationId": orgID,
				"workItemId":     id,
			})
			if err != nil {
				return
			}
			objs := decodeJSONObjects(rawWI, "workitem", "data", "result")
			if len(objs) == 0 {
				return
			}
			wi := objs[0]
			statusStr := extractObjectName(wi["status"], wi["statusName"])
			if isYunxiaoWorkitemDeleted(wi) {
				statusStr = "已删除"
			}
			upd := SplitChildStatusUpdate{
				YunxiaoID:    id,
				SerialNumber: fallbackStr(strAny(wi["serialNumber"]), strAny(wi["identifier"])),
				Status:       statusStr,
				AssigneeID:   extractObjectID(wi["assignedTo"], wi["assignee"]),
				AssigneeName: extractObjectName(wi["assignedTo"], wi["assignee"]),
				SprintID:     extractObjectID(wi["sprint"]),
				SprintName:   extractObjectName(wi["sprint"]),
			}
			mu.Lock()
			res[id] = upd
			mu.Unlock()
		}(yxID)
	}
	wg.Wait()
	return res
}

func parseYunxiaoTimeAny(v any) time.Time {
	switch tv := v.(type) {
	case float64:
		if tv > 1e12 {
			return time.UnixMilli(int64(tv)).UTC()
		}
		if tv > 1e9 {
			return time.Unix(int64(tv), 0).UTC()
		}
	case int64:
		if tv > 1e12 {
			return time.UnixMilli(tv).UTC()
		}
		if tv > 1e9 {
			return time.Unix(tv, 0).UTC()
		}
	case json.Number:
		if iv, err := tv.Int64(); err == nil {
			if iv > 1e12 {
				return time.UnixMilli(iv).UTC()
			}
			if iv > 1e9 {
				return time.Unix(iv, 0).UTC()
			}
		}
	case string:
		s := strings.TrimSpace(tv)
		if s == "" {
			return time.Time{}
		}
		if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
			return parseYunxiaoTimeAny(iv)
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
			if ts, err := time.Parse(layout, s); err == nil {
				return ts.UTC()
			}
		}
	}
	return time.Time{}
}

func extractYunxiaoRelationTargetID(rec map[string]any) string {
	for _, k := range []string{"resourceId", "relatedWorkItemId", "workItemId"} {
		if v := strings.TrimSpace(strAny(rec[k])); v != "" {
			return v
		}
	}
	return ""
}

// FetchExistingSubWorkItems reads existing Yunxiao SUB child work items of parent (or explicitly specified work item
// IDs/serial numbers) along with their details and DEPEND_ON relations. Strictly read-only — never creates work items.
func (y *YunxiaoAdapter) FetchExistingSubWorkItems(ctx context.Context, cfg domain.AppSettings, parent domain.Task, explicitWorkItemIDs []string) (ExistingSplitChildrenResult, error) {
	var out ExistingSplitChildrenResult
	ep := resolveYunxiaoEndpoint(cfg)
	if ep == "" {
		return out, errors.New("未配置云效访问地址，无法同步云效子单")
	}
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)

	orgID := strings.TrimSpace(parent.SourceOrgID)
	if orgID == "" {
		orgID = strings.TrimSpace(cfg.YunxiaoOrgID)
	}
	curUID, curUName := y.currentUser(ctx, cfg)
	if orgID == "" {
		if orgRaw, err := client.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{}); err == nil {
			orgID = strings.TrimSpace(extractJSONField(orgRaw, "lastOrganization", "organizationId", "id"))
			if curUID == "" {
				curUID = strings.TrimSpace(extractJSONField(orgRaw, "userId"))
			}
			if curUName == "" {
				curUName = strings.TrimSpace(extractJSONField(orgRaw, "userName", "name"))
			}
		}
	}
	if orgID == "" {
		return out, errors.New("未能解析云效组织 ID，请检查云效 Token 或组织配置")
	}
	out.OrgID = orgID
	out.CurrentUserID = curUID
	out.CurrentUserName = curUName

	parentYXID := strings.TrimSpace(parent.ExternalID)
	if parentYXID == "" && parent.Source == domain.SourceYunxiao {
		if keys := ExtractIssueKeys(parent.SourceLabel + " " + parent.Title); len(keys) > 0 {
			parentYXID = keys[0]
		}
	}

	explicitMode := len(explicitWorkItemIDs) > 0
	var targetLookups []string
	seenLookup := map[string]bool{}
	if explicitMode {
		for _, rawID := range explicitWorkItemIDs {
			tok := strings.TrimSpace(rawID)
			if tok == "" {
				continue
			}
			if parentYXID != "" && strings.EqualFold(tok, parentYXID) {
				continue
			}
			normKey := strings.ToLower(tok)
			if seenLookup[normKey] {
				continue
			}
			seenLookup[normKey] = true
			targetLookups = append(targetLookups, tok)
		}
		if len(targetLookups) == 0 {
			return out, errors.New("请提供有效的云效子单 ID 或单号")
		}
	} else {
		if parentYXID == "" {
			return out, errors.New("当前任务未关联云效工作项，无法自动拉取 SUB 子单；可传入指定的云效单号进行绑定")
		}
		rawRel, err := client.CallTool(ctx, "yunxiao__list_workitem_relation_records", map[string]any{
			"organizationId": orgID,
			"workItemId":     parentYXID,
			"relationType":   "SUB",
		})
		if err != nil {
			return out, fmt.Errorf("查询云效 SUB 子单关系失败: %w", err)
		}
		recs := decodeJSONObjects(rawRel, "records", "data", "result")
		for _, rec := range recs {
			if rt := strings.TrimSpace(strAny(rec["relationType"])); rt != "" && !strings.EqualFold(rt, "SUB") {
				continue
			}
			resID := extractYunxiaoRelationTargetID(rec)
			if resID == "" || strings.EqualFold(resID, parentYXID) {
				continue
			}
			normKey := strings.ToLower(resID)
			if seenLookup[normKey] {
				continue
			}
			seenLookup[normKey] = true
			targetLookups = append(targetLookups, resID)
		}
		if len(targetLookups) == 0 {
			return out, nil
		}
	}

	type fetchedEntry struct {
		order int
		item  YunxiaoSubWorkItem
		ok    bool
		err   error
	}
	results := make([]fetchedEntry, len(targetLookups))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for idx, lookup := range targetLookups {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, qid string) {
			defer wg.Done()
			defer func() { <-sem }()
			rawWI, err := client.CallTool(ctx, "yunxiao__get_work_item", map[string]any{
				"organizationId": orgID,
				"workItemId":     qid,
			})
			if err != nil {
				results[i] = fetchedEntry{order: i, err: err}
				return
			}
			objs := decodeJSONObjects(rawWI, "workitem", "data", "result")
			if len(objs) == 0 {
				results[i] = fetchedEntry{order: i, err: fmt.Errorf("未查到工作项 %s", qid)}
				return
			}
			wi := objs[0]
			if isYunxiaoWorkitemDeleted(wi) {
				return
			}
			id := strings.TrimSpace(fallbackStr(strAny(wi["id"]), strAny(wi["identifier"])))
			if id == "" || (parentYXID != "" && strings.EqualFold(id, parentYXID)) {
				return
			}
			serial := strings.ToUpper(strings.TrimSpace(fallbackStr(strAny(wi["serialNumber"]), strAny(wi["serial"]))))
			title := strings.TrimSpace(fallbackStr(fallbackStr(strAny(wi["subject"]), strAny(wi["title"])), fallbackStr(serial, id)))
			desc := cleanRichDescription(fallbackStr(strAny(wi["description"]), strAny(wi["content"])))
			status := extractObjectName(wi["status"], wi["statusName"])
			cat := fallbackStr(fallbackStr(strings.TrimSpace(strAny(wi["categoryId"])), extractObjectID(wi["category"])), "Task")
			wtID := extractObjectID(wi["workitemType"])
			wtName := extractObjectName(wi["workitemType"])
			assigneeID := extractObjectID(wi["assignedTo"], wi["assignee"])
			assigneeName := extractObjectName(wi["assignedTo"], wi["assignee"])
			sprintID := extractObjectID(wi["sprint"])
			sprintName := extractObjectName(wi["sprint"])
			projID := fallbackStr(fallbackStr(extractObjectID(wi["space"]), strings.TrimSpace(strAny(wi["spaceId"]))), strings.TrimSpace(parent.SourceProjectID))
			webURL := strings.TrimSpace(fallbackStr(strAny(wi["url"]), strAny(wi["webUrl"])))
			if webURL == "" {
				if projID != "" {
					webURL = fmt.Sprintf("https://devops.aliyun.com/projex/project/%s/workitem/%s", projID, id)
				} else {
					webURL = fmt.Sprintf("https://devops.aliyun.com/projex/req/%s", id)
				}
			}
			relType := "ASSOCIATED"
			wiParentID := strings.TrimSpace(strAny(wi["parentId"]))
			if !explicitMode || (parentYXID != "" && strings.EqualFold(wiParentID, parentYXID)) {
				relType = "PARENT_CHILD"
			}
			createdAt := parseYunxiaoTimeAny(wi["gmtCreate"])
			if createdAt.IsZero() {
				createdAt = parseYunxiaoTimeAny(wi["createdAt"])
			}

			var deps []string
			if rawDep, dErr := client.CallTool(ctx, "yunxiao__list_workitem_relation_records", map[string]any{
				"organizationId": orgID,
				"workItemId":     id,
				"relationType":   "DEPEND_ON",
			}); dErr == nil {
				depRecs := decodeJSONObjects(rawDep, "records", "data", "result")
				depSeen := map[string]bool{}
				for _, dr := range depRecs {
					if rt := strings.TrimSpace(strAny(dr["relationType"])); rt != "" && !strings.EqualFold(rt, "DEPEND_ON") {
						continue
					}
					depID := extractYunxiaoRelationTargetID(dr)
					if depID == "" || strings.EqualFold(depID, id) || depSeen[depID] {
						continue
					}
					depSeen[depID] = true
					deps = append(deps, depID)
				}
			}

			results[i] = fetchedEntry{
				order: i,
				ok:    true,
				item: YunxiaoSubWorkItem{
					OrgID:            orgID,
					ProjectID:        projID,
					ID:               id,
					SerialNumber:     serial,
					Title:            title,
					Description:      desc,
					Status:           status,
					Category:         cat,
					WorkitemTypeID:   wtID,
					WorkitemTypeName: wtName,
					AssigneeID:       assigneeID,
					AssigneeName:     assigneeName,
					SprintID:         sprintID,
					SprintName:       sprintName,
					URL:              webURL,
					RelationType:     relType,
					DependsOnYXIDs:   deps,
					CreatedAt:        createdAt,
				},
			}
		}(idx, lookup)
	}
	wg.Wait()

	seenCanon := map[string]bool{}
	var firstErr error
	for _, r := range results {
		if !r.ok {
			if firstErr == nil && r.err != nil {
				firstErr = r.err
			}
			continue
		}
		if seenCanon[r.item.ID] {
			continue
		}
		seenCanon[r.item.ID] = true
		out.Items = append(out.Items, r.item)
	}
	if len(out.Items) == 0 && firstErr != nil {
		return out, fmt.Errorf("拉取云效子单详情失败: %w", firstErr)
	}
	if !explicitMode && len(out.Items) > 1 {
		sort.SliceStable(out.Items, func(i, j int) bool {
			ti, tj := out.Items[i].CreatedAt, out.Items[j].CreatedAt
			if !ti.IsZero() && !tj.IsZero() && !ti.Equal(tj) {
				return ti.Before(tj)
			}
			if out.Items[i].SerialNumber != "" && out.Items[j].SerialNumber != "" && out.Items[i].SerialNumber != out.Items[j].SerialNumber {
				return out.Items[i].SerialNumber < out.Items[j].SerialNumber
			}
			return out.Items[i].ID < out.Items[j].ID
		})
	}
	return out, nil
}

// UpdateRemoteTask pushes subject/description/status/assignedTo edits back to Yunxiao for two-way sync.
func (y *YunxiaoAdapter) UpdateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) error {
	orgID := fallbackStr(strings.TrimSpace(task.SourceOrgID), strings.TrimSpace(cfg.YunxiaoOrgID))
	if orgID == "" || strings.TrimSpace(task.ExternalID) == "" {
		return errors.New("缺少云效组织 ID 或工作项 ID，无法同步更新云效")
	}
	ep := resolveYunxiaoEndpoint(cfg)
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 18*time.Second)
	fields := map[string]any{
		"subject":     task.Title,
		"description": task.Description,
		"formatType":  "MARKDOWN",
	}
	if strings.TrimSpace(task.SourceStatusID) != "" {
		fields["status"] = strings.TrimSpace(task.SourceStatusID)
	}
	if strings.TrimSpace(task.SourceAssigneeID) != "" {
		fields["assignedTo"] = strings.TrimSpace(task.SourceAssigneeID)
	}
	_, err := client.CallTool(ctx, "yunxiao__update_work_item", map[string]any{
		"organizationId":       orgID,
		"workItemId":           task.ExternalID,
		"updateWorkItemFields": fields,
	})
	if err != nil {
		return fmt.Errorf("双向同步更新云效工作项失败: %w", err)
	}
	return nil
}

// ResolveOrgID returns the configured or cached Yunxiao organization ID, discovering it once via MCP if needed.
func (y *YunxiaoAdapter) ResolveOrgID(ctx context.Context, cfg domain.AppSettings) string {
	if orgID := strings.TrimSpace(cfg.YunxiaoOrgID); orgID != "" {
		return orgID
	}
	ep := resolveYunxiaoEndpoint(cfg)
	if ep == "" {
		return ""
	}
	orgKey := ep + "\x00" + strings.TrimSpace(cfg.YunxiaoToken)
	y.memberMu.Lock()
	if y.orgCacheKey == orgKey && y.orgIDCache != "" && time.Since(y.orgIDCacheAt) < 30*time.Minute {
		id := y.orgIDCache
		y.memberMu.Unlock()
		return id
	}
	y.memberMu.Unlock()
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 8*time.Second)
	orgRaw, err := client.CallTool(qCtx, "yunxiao__get_current_organization_info", map[string]any{})
	if err != nil {
		return ""
	}
	orgID := extractJSONField(orgRaw, "lastOrganization", "organizationId", "id")
	if orgID != "" {
		y.memberMu.Lock()
		y.orgCacheKey = orgKey
		y.orgIDCache = orgID
		y.orgIDCacheAt = time.Now()
		y.memberMu.Unlock()
	}
	return orgID
}

// FetchWorkItemForLink fetches a single Yunxiao work item by serial number (e.g. WTFP-2041) or UUID
// for manual or automatic cross-source task linking.
func (y *YunxiaoAdapter) FetchWorkItemForLink(ctx context.Context, cfg domain.AppSettings, serialOrID string) (domain.LinkedContext, bool) {
	q := strings.TrimSpace(serialOrID)
	if q == "" {
		return domain.LinkedContext{}, false
	}
	items := y.SearchWorkItemsForLink(ctx, cfg, q)
	if len(items) == 0 {
		return domain.LinkedContext{}, false
	}
	upQ := strings.ToUpper(q)
	for _, it := range items {
		if strings.EqualFold(it.SourceRef, upQ) || strings.EqualFold(it.ExternalID, q) {
			return it, true
		}
	}
	return items[0], true
}

// SearchWorkItemsForLink queries Yunxiao Projex via MCP (direct get_work_item + search_workitems)
// and returns normalized LinkedContext candidates.
func (y *YunxiaoAdapter) SearchWorkItemsForLink(ctx context.Context, cfg domain.AppSettings, query string) []domain.LinkedContext {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	ep := resolveYunxiaoEndpoint(cfg)
	if ep == "" {
		return nil
	}
	qCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 7*time.Second)

	orgID := y.ResolveOrgID(qCtx, cfg)
	if orgID == "" {
		return nil
	}

	parseObj := func(m map[string]any) (domain.LinkedContext, bool) {
		id := strAny(m["id"], m["identifier"])
		serial := strings.ToUpper(strings.TrimSpace(strAny(m["serialNumber"], m["serial"])))
		title := strings.TrimSpace(strAny(m["subject"], m["title"], m["name"]))
		if title == "" && serial == "" {
			return domain.LinkedContext{}, false
		}
		desc := cleanRichDescription(strAny(m["description"], m["content"], m["body"]))
		statusName := strAny(m["statusName"])
		if statusName == "" {
			if sm, ok := m["status"].(map[string]any); ok {
				statusName = strAny(sm["displayName"], sm["name"])
			} else {
				statusName = strAny(m["status"])
			}
		}
		assignee := strAny(m["assignedToName"], m["assigneeName"])
		if assignee == "" {
			if am, ok := m["assignedTo"].(map[string]any); ok {
				assignee = strAny(am["name"], am["displayName"])
			}
		}
		projName := strAny(m["spaceName"], m["projectName"])
		if projName == "" {
			if pm, ok := m["space"].(map[string]any); ok {
				projName = strAny(pm["name"])
			}
		}
		url := strAny(m["url"], m["webUrl"])
		if url == "" && id != "" {
			url = fmt.Sprintf("https://devops.aliyun.com/projex/req/%s", id)
		}
		ref := serial
		if ref == "" {
			ref = id
		}
		now := time.Now().UTC()
		return domain.LinkedContext{
			ID:           StableLinkedContextID("yunxiao", ref),
			Kind:         "yunxiao",
			State:        "confirmed",
			MatchType:    "manual",
			Confidence:   1.0,
			Title:        title,
			Summary:      truncate(desc, 140),
			Detail:       truncate(desc, 1800),
			Author:       assignee,
			Channel:      projName,
			SourceRef:    ref,
			ExternalID:   id,
			RemoteURL:    url,
			RemoteStatus: func() string { if isYunxiaoWorkitemDeleted(m) { return "已删除" }; return statusName }(),
			OccurredAt:   strAny(m["gmtCreate"], m["createdAt"]),
			LinkedAt:     now,
			UpdatedAt:    now,
		}, true
	}

	var out []domain.LinkedContext
	seen := map[string]bool{}
	addObj := func(m map[string]any) {
		lc, ok := parseObj(m)
		if !ok {
			return
		}
		key := strings.ToUpper(fallbackStr(lc.SourceRef, lc.ExternalID))
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, lc)
	}

	// 1. Direct get_work_item when query looks like a serial (WTFP-2041) or UUID
	keys := ExtractIssueKeys(q)
	if len(keys) > 0 || (len(q) >= 16 && !strings.ContainsAny(q, " \t")) {
		lookup := q
		if len(keys) > 0 {
			lookup = keys[0]
		}
		if raw, err := client.CallTool(qCtx, "yunxiao__get_work_item", map[string]any{
			"organizationId": orgID,
			"workItemId":     lookup,
		}); err == nil {
			for _, m := range decodeJSONObjects(raw, "workitem", "data", "result") {
				addObj(m)
			}
		}
		// Exact serial lookup hit -> return immediately without fanning out keyword searches!
		if len(keys) > 0 && len(out) > 0 {
			return out
		}
	}

	// 2. Search across cached/configured projects concurrently when more results are needed
	if len(out) < 6 {
		var spaceIDs []string
		seenSpace := map[string]bool{}
		addSpace := func(id string) {
			id = strings.TrimSpace(id)
			if id != "" && !seenSpace[id] && len(spaceIDs) < 3 {
				seenSpace[id] = true
				spaceIDs = append(spaceIDs, id)
			}
		}
		y.memberMu.Lock()
		for _, ent := range y.fetchProjCache {
			for _, p := range ent.projects {
				addSpace(p.ID)
			}
			if len(spaceIDs) > 0 {
				break
			}
		}
		y.memberMu.Unlock()
		if len(spaceIDs) == 0 {
			for _, pid := range cfg.IncludedYXProjects {
				addSpace(pid)
			}
		}
		if len(spaceIDs) == 0 {
			if projRaw, err := client.CallTool(qCtx, "yunxiao__search_projects", map[string]any{
				"organizationId": orgID,
				"perPage":        10,
				"page":           1,
			}); err == nil {
				for _, p := range parseYunxiaoProjects(projRaw) {
					addSpace(p.ID)
				}
			}
		}
		type searchJob struct{ sid, cat string }
		var jobs []searchJob
		for _, sid := range spaceIDs {
			for _, cat := range []string{"Req", "Bug", "Task"} {
				jobs = append(jobs, searchJob{sid: sid, cat: cat})
			}
		}
		if len(jobs) > 0 {
			var resMu sync.Mutex
			sem := make(chan struct{}, 4)
			var wg sync.WaitGroup
			for _, jb := range jobs {
				wg.Add(1)
				sem <- struct{}{}
				go func(j searchJob) {
					defer wg.Done()
					defer func() { <-sem }()
					raw, err := client.CallTool(qCtx, "yunxiao__search_workitems", map[string]any{
						"organizationId": orgID,
						"spaceId":        j.sid,
						"category":       j.cat,
						"subject":        q,
						"perPage":        5,
						"page":           1,
					})
					if err != nil {
						return
					}
					objs := decodeJSONObjects(raw, "workitems", "items", "data", "result")
					if len(objs) == 0 {
						return
					}
					resMu.Lock()
					for _, m := range objs {
						if len(out) >= 12 {
							break
						}
						addObj(m)
					}
					resMu.Unlock()
				}(jb)
			}
			wg.Wait()
		}
	}
	return out
}

// FetchComments retrieves comment history for a Yunxiao work item and marks comments authored by the current user.
func (y *YunxiaoAdapter) FetchComments(ctx context.Context, cfg domain.AppSettings, task domain.Task) ([]domain.TaskComment, error) {
	if task.SourceOrgID == "" || task.ExternalID == "" {
		return nil, nil
	}
	ep := resolveYunxiaoEndpoint(cfg)
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)
	curID, curName := y.currentUser(ctx, cfg)
	const (
		commentPerPage  = 50
		maxCommentPages = 20
	)
	var objs []map[string]any
	seenCmtKey := map[string]bool{}
	for page := 1; page <= maxCommentPages; page++ {
		raw, err := client.CallTool(ctx, "yunxiao__list_work_item_comments", map[string]any{
			"organizationId": task.SourceOrgID,
			"workItemId":     task.ExternalID,
			"page":           page,
			"perPage":        commentPerPage,
		})
		if err != nil {
			if page == 1 {
				return nil, fmt.Errorf("获取云效评论历史失败: %w", err)
			}
			break
		}
		batch := decodeJSONObjects(raw, "comments", "items", "data", "result")
		addedInPage := 0
		for _, m := range batch {
			key := strAny(m["id"])
			if key == "" {
				key = strAny(m["createTime"], m["gmtCreate"], m["createdAt"]) + "|" + strAny(m["content"], m["body"], m["text"])
			}
			if key != "" && seenCmtKey[key] {
				continue
			}
			if key != "" {
				seenCmtKey[key] = true
			}
			objs = append(objs, m)
			addedInPage++
		}
		if len(batch) < commentPerPage || (page > 1 && addedInPage == 0) {
			break
		}
	}
	type stampedCmt struct {
		c  domain.TaskComment
		ts int64
	}
	stamped := make([]stampedCmt, 0, len(objs))
	for i, m := range objs {
		content := cleanRichDescription(strAny(m["content"], m["body"], m["text"]))
		if content == "" {
			continue
		}
		id := strAny(m["id"])
		if id == "" {
			id = fmt.Sprintf("yx_c_%d", i+1)
		}
		author := extractPersonName(m["user"], m["creator"], m["author"], m["userName"])
		authorID := extractObjectID(m["user"], m["creator"], m["author"])
		created := formatShortTimestamp(m["createTime"], m["gmtCreate"], m["createdAt"])
		parentID := strAny(m["parentId"])
		isMine := (curID != "" && authorID != "" && authorID == curID) ||
			(curName != "" && author != "" && strings.EqualFold(author, curName)) ||
			(curID == "" && curName == "" && task.SourceAssignee != "" && author == task.SourceAssignee)
		tsMs := parseTimestampMs(m["createTime"], m["gmtCreate"], m["createdAt"])
		stamped = append(stamped, stampedCmt{
			c: domain.TaskComment{
				ID:          id,
				Author:      author,
				AuthorID:    authorID,
				Content:     content,
				CreatedAt:   created,
				CreatedAtMs: tsMs,
				Source:      "yunxiao",
				IsMine:      isMine,
				ReplyToID:   parentID,
			},
			ts: tsMs,
		})
	}
	sort.SliceStable(stamped, func(i, j int) bool {
		if stamped[i].ts != stamped[j].ts {
			return stamped[i].ts > stamped[j].ts
		}
		return false
	})
	out := make([]domain.TaskComment, len(stamped))
	for i, s := range stamped {
		out[i] = s.c
	}
	return out, nil
}

// AddComment posts a Markdown comment directly to a Yunxiao work item.
func (y *YunxiaoAdapter) AddComment(ctx context.Context, cfg domain.AppSettings, task domain.Task, content string) (domain.TaskComment, error) {
	orgID := fallbackStr(strings.TrimSpace(task.SourceOrgID), strings.TrimSpace(cfg.YunxiaoOrgID))
	if orgID == "" {
		orgID = strings.TrimSpace(y.ResolveOrgID(ctx, cfg))
	}
	if orgID == "" || strings.TrimSpace(task.ExternalID) == "" {
		return domain.TaskComment{}, errors.New("缺少云效 organizationId 或 workItemId")
	}
	ep := resolveYunxiaoEndpoint(cfg)
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)
	curID, curName := y.currentUser(ctx, cfg)
	clean := strings.TrimSpace(content)
	raw, err := client.CallTool(ctx, "yunxiao__create_work_item_comment", map[string]any{
		"organizationId": orgID,
		"workItemId":     task.ExternalID,
		"formatType":     "MARKDOWN",
		"content":        clean,
	})
	if err != nil {
		return domain.TaskComment{}, fmt.Errorf("添加云效评论失败: %w", err)
	}
	cid := fmt.Sprintf("yx_c_%d", time.Now().UnixNano())
	if objs := decodeJSONObjects(raw, "comment", "data", "result"); len(objs) > 0 {
		if rid := strAny(objs[0]["id"], objs[0]["commentId"]); rid != "" {
			cid = rid
		}
	}
	return domain.TaskComment{
		ID:        cid,
		Author:    fallbackStr(curName, "我"),
		AuthorID:  curID,
		Content:   clean,
		CreatedAt: time.Now().Local().Format("01-02 15:04"),
		Source:    "yunxiao",
		IsMine:    true,
	}, nil
}

// UpdateComment reports that Yunxiao PAT / MCP API currently does not expose in-place comment editing.
// Returning an error prevents silent local-only drift or duplicate revision comments.
func (y *YunxiaoAdapter) UpdateComment(_ context.Context, _ domain.AppSettings, _ domain.Task, _ string, _ string) (domain.TaskComment, bool, string, error) {
	return domain.TaskComment{}, false, "", errors.New("云效个人令牌暂未开放原位修改历史评论接口，请点击「复制并去云效修改」在云效网页保存")
}

// DeleteComment reports that Yunxiao PAT / MCP API currently does not expose in-place comment deletion.
func (y *YunxiaoAdapter) DeleteComment(_ context.Context, _ domain.AppSettings, _ domain.Task, _ string) (bool, string, error) {
	return false, "", errors.New("云效个人令牌暂未开放删除历史评论接口，请前往云效网页删除")
}

// FetchTaskMeta loads Yunxiao comments, attachments, embedded screenshots, and workflow statuses concurrently.
func (y *YunxiaoAdapter) FetchTaskMeta(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.TaskRemoteMeta, error) {
	meta := domain.TaskRemoteMeta{
		TaskID:           task.ID,
		Source:           task.Source,
		SupportsAssignee: true,
		SupportsStatus:   true,
	}
	if task.SourceOrgID == "" || task.ExternalID == "" {
		return meta, nil
	}
	ep := resolveYunxiaoEndpoint(cfg)
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		attMedia  []domain.SourceMedia
		descMedia []domain.SourceMedia
		wtID      = strings.TrimSpace(task.SourceWorkItemTypeID)
		wfLoaded  bool
	)

	// 0. Warm cached current Yunxiao user in parallel when cold so assignee handoff & reclaim work at 0ms.
	if cid, cname := y.cachedCurrentUserFor(cfg); cid == "" && cname == "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			uCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_, _ = y.currentUser(uCtx, cfg)
		}()
	}

	// 1. Comments (parallel)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if comments, err := y.FetchComments(ctx, cfg, task); err == nil {
			mu.Lock()
			meta.Comments = comments
			mu.Unlock()
		} else {
			mu.Lock()
			meta.Notice = err.Error()
			mu.Unlock()
		}
	}()

	// 2. Attachments list (parallel)
	wg.Add(1)
	go func() {
		defer wg.Done()
		client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)
		if rawAtt, err := client.CallTool(ctx, "yunxiao__list_workitem_attachments", map[string]any{
			"organizationId": task.SourceOrgID,
			"workItemId":     task.ExternalID,
		}); err == nil {
			var found []domain.SourceMedia
			for i, a := range decodeJSONObjects(rawAtt, "attachments", "items", "files", "data", "result") {
				aid := strAny(a["id"], a["fileId"], a["attachmentId"])
				name := strAny(a["fileName"], a["name"], a["originName"])
				suffix := strings.TrimPrefix(strAny(a["fileSuffix"], a["suffix"]), ".")
				if name != "" && suffix != "" && !strings.Contains(name, ".") {
					name = name + "." + suffix
				}
				if name == "" {
					name = fmt.Sprintf("yunxiao-file-%d", i+1)
					if suffix != "" {
						name += "." + suffix
					}
				}
				u := strAny(a["url"], a["downloadUrl"], a["downloadURL"])
				kind := "file"
				if IsImageMedia(name, "") {
					kind = "image"
				}
				found = append(found, domain.SourceMedia{
					ID:        fallbackStr(aid, fmt.Sprintf("yx_att_%d", i+1)),
					Name:      name,
					Kind:      kind,
					SizeBytes: int64(intAny(a["size"])),
					Source:    "yunxiao",
					RemoteID:  aid,
					RemoteURL: u,
				})
			}
			mu.Lock()
			attMedia = found
			mu.Unlock()
		}
	}()

	// 3. Full workitem detail (inline images, workitemTypeId, and task-level members in parallel)
	var restoredDesc string
	var taskPeople []domain.TaskMemberOption
	wg.Add(1)
	go func() {
		defer wg.Done()
		client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)
		if rawWI, err := client.CallTool(ctx, "yunxiao__get_work_item", map[string]any{
			"organizationId": task.SourceOrgID,
			"workItemId":     task.ExternalID,
		}); err == nil {
			if objs := decodeJSONObjects(rawWI, "workitem", "data", "result"); len(objs) > 0 {
				wiObj := objs[0]
				foundWt := extractObjectID(wiObj["workitemType"], wiObj["workitemTypeId"], wiObj["workItemTypeId"])
				liveStName := strAny(wiObj["statusName"])
				liveStID := strAny(wiObj["statusId"])
				if stObj, ok := wiObj["status"].(map[string]any); ok {
					if liveStName == "" {
						liveStName = strAny(stObj["name"], stObj["displayName"])
					}
					if liveStID == "" {
						liveStID = strAny(stObj["id"], stObj["identifier"])
					}
				} else if liveStID == "" {
					liveStID = strAny(wiObj["status"])
				}
				if isYunxiaoWorkitemDeleted(wiObj) {
					liveStName = "已删除"
					liveStID = "deleted"
				}
				liveAssignee := extractPersonName(wiObj["assignedTo"], wiObj["assignee"], wiObj["assignedToName"])
				var dm []domain.SourceMedia
				var cleaned string
				if rawDesc := strAny(wiObj["description"]); rawDesc != "" {
					dm = ExtractEmbeddedMedia(rawDesc, "yunxiao")
					cleaned = cleanRichDescription(rawDesc)
				}
				people := extractYunxiaoWorkitemMembers(wiObj)
				mu.Lock()
				if wtID == "" && foundWt != "" {
					wtID = foundWt
				}
				if liveStName != "" {
					meta.CurrentStatus = liveStName
				}
				if liveStID != "" {
					meta.CurrentStatusID = liveStID
				}
				if liveAssignee != "" {
					meta.CurrentAssignee = liveAssignee
				}
				descMedia = dm
				if cleaned != "" {
					restoredDesc = cleaned
				}
				taskPeople = people
				mu.Unlock()
			}
		}
	}()

	// 4. Project member directory (10-min cached, fetched in parallel)
	var projectMembers []domain.TaskMemberOption
	if task.SourceProjectID != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pm := y.fetchProjectMembers(ctx, cfg, task.SourceOrgID, task.SourceProjectID)
			if len(pm) > 0 {
				mu.Lock()
				projectMembers = pm
				mu.Unlock()
			}
		}()
	}

	// 5. Workflow statuses (parallel when wtID is already known!)
	fetchWF := func(workItemTypeID string) {
		if workItemTypeID == "" || task.SourceProjectID == "" {
			return
		}
		client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)
		if rawWF, err := client.CallTool(ctx, "yunxiao__get_work_item_workflow", map[string]any{
			"organizationId": task.SourceOrgID,
			"projectId":      task.SourceProjectID,
			"workItemTypeId": workItemTypeID,
		}); err == nil {
			seenSt := map[string]bool{}
			var sts []domain.TaskStatusOption
			for _, obj := range decodeJSONObjects(rawWF, "statuses", "workflowStatuses", "nodes", "data", "result") {
				sid := strAny(obj["id"], obj["statusId"], obj["identifier"])
				sname := strAny(obj["name"], obj["displayName"])
				if sid != "" && sname != "" && !seenSt[sid] {
					seenSt[sid] = true
					sl := strings.ToLower(sname)
					isFinal := strings.Contains(sl, "完成") || strings.Contains(sl, "关闭") || strings.Contains(sl, "已解决") || strings.Contains(sl, "done") || strings.Contains(sl, "closed")
					sts = append(sts, domain.TaskStatusOption{ID: sid, Name: sname, Final: isFinal})
				}
			}
			mu.Lock()
			meta.Statuses = sts
			mu.Unlock()
		}
	}
	if wtID != "" && task.SourceProjectID != "" {
		wfLoaded = true
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			fetchWF(id)
		}(wtID)
	}

	wg.Wait()
	if !wfLoaded && wtID != "" && task.SourceProjectID != "" {
		fetchWF(wtID)
	}

	// Normalize existing media (backfill RemoteID from fileIdentifier= URLs so duplicates collapse cleanly!)
	inlineIDs := map[string]bool{}
	for _, m := range descMedia {
		if m.RemoteID != "" {
			inlineIDs[m.RemoteID] = true
		}
	}
	normExisting := make([]domain.SourceMedia, 0, len(task.SourceMedia))
	for _, m := range task.SourceMedia {
		if m.RemoteID == "" && m.RemoteURL != "" {
			m.RemoteID = ExtractYunxiaoFileID(m.RemoteURL)
		}
		if IsYunxiaoAuthGateURL(m.RemoteURL) || (m.RemoteID != "" && inlineIDs[m.RemoteID]) {
			m.Inline = true
		}
		normExisting = append(normExisting, m)
	}
	for i := range attMedia {
		if attMedia[i].RemoteID != "" && inlineIDs[attMedia[i].RemoteID] {
			attMedia[i].Inline = true
		}
	}
	media := MergeSourceMedia(normExisting, descMedia)
	media = MergeSourceMedia(media, attMedia)
	for _, c := range meta.Comments {
		if cm := ExtractEmbeddedMedia(c.Content, "yunxiao"); len(cm) > 0 {
			media = MergeSourceMedia(media, cm)
		}
	}
	meta.SourceMedia = media
	if restoredDesc != "" {
		meta.Description = restoredDesc
	}

	// Build prioritized, deduplicated member directory:
	// 1. Current task participants (处理人 / 提出人 / 验证者 / 参与者 / 抄送 / 修改人)
	// 2. Comment authors on this task
	// 3. Project members harvested across recent project workitems
	var allMembers []domain.TaskMemberOption
	allMembers = append(allMembers, taskPeople...)
	if task.SourceAssignee != "" || task.SourceAssigneeID != "" {
		allMembers = append(allMembers, domain.TaskMemberOption{
			ID:   fallbackStr(task.SourceAssigneeID, task.SourceAssignee),
			Name: fallbackStr(task.SourceAssignee, task.SourceAssigneeID),
			Role: "处理人",
		})
	}
	if task.SourceRequester != "" {
		allMembers = append(allMembers, domain.TaskMemberOption{
			ID:   task.SourceRequester,
			Name: task.SourceRequester,
			Role: "提出人",
		})
	}
	for _, c := range meta.Comments {
		if n := strings.TrimSpace(c.Author); n != "" && n != "我" && n != "记录" {
			allMembers = append(allMembers, domain.TaskMemberOption{ID: n, Name: n, Role: "评论参与"})
		}
	}
	allMembers = append(allMembers, projectMembers...)
	meta.Members = MergeMemberOptions(allMembers)
	return meta, nil
}

// IsLikelyYunxiaoAccountID reports whether raw looks like a genuine Yunxiao user/account identifier
// (ASCII alphanumeric / hex / id token, never a Chinese display name or whitespace-delimited label).
func IsLikelyYunxiaoAccountID(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) < 2 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' || c == '@') {
			return false
		}
	}
	return true
}

func resolveYunxiaoOpenAPIToken(cfg domain.AppSettings) string {
	if tok := strings.TrimSpace(cfg.YunxiaoToken); tok != "" {
		return tok
	}
	if tok := strings.TrimSpace(os.Getenv("YUNXIAO_ACCESS_TOKEN")); tok != "" {
		return tok
	}
	return strings.TrimSpace(os.Getenv("YUNXIAO_TOKEN"))
}

func isLocalhostEndpoint(ep string) bool {
	low := strings.ToLower(strings.TrimSpace(ep))
	return strings.HasPrefix(low, "http://127.0.0.1") ||
		strings.HasPrefix(low, "https://127.0.0.1") ||
		strings.HasPrefix(low, "http://localhost") ||
		strings.HasPrefix(low, "https://localhost") ||
		strings.HasPrefix(low, "http://[::1]")
}

func (y *YunxiaoAdapter) resolveYunxiaoOpenAPIBaseURL() string {
	if y != nil && strings.TrimSpace(y.openAPIBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(y.openAPIBaseURL), "/")
	}
	return "https://openapi-rdc.aliyuncs.com"
}

func (y *YunxiaoAdapter) canUseYunxiaoOpenAPI(cfg domain.AppSettings) (string, bool) {
	if y != nil && strings.TrimSpace(y.openAPIBaseURL) != "" {
		tok := resolveYunxiaoOpenAPIToken(cfg)
		if tok == "" {
			tok = "test-token"
		}
		return tok, true
	}
	ep := strings.TrimSpace(resolveYunxiaoEndpoint(cfg))
	if ep != "" && !isOfficialYunxiaoEndpoint(ep) && !strings.Contains(strings.ToLower(ep), "aliyuncs.com") {
		if !isLocalhostEndpoint(ep) || strings.TrimSpace(cfg.YunxiaoToken) == "" {
			return "", false
		}
	}
	tok := resolveYunxiaoOpenAPIToken(cfg)
	if tok == "" {
		return "", false
	}
	return tok, true
}

// fetchYunxiaoProjectMembersOpenAPI queries Yunxiao's official OpenAPI project member list
// (/oapi/v1/projex/organizations/{orgId}/projects/{projectId}/members), returning deduplicated
// project members (a user may hold multiple project roles and appear multiple times in raw output).
func (y *YunxiaoAdapter) fetchYunxiaoProjectMembersOpenAPI(ctx context.Context, cfg domain.AppSettings, orgID, projectID string) []domain.TaskMemberOption {
	if strings.TrimSpace(orgID) == "" || strings.TrimSpace(projectID) == "" {
		return nil
	}
	tok, ok := y.canUseYunxiaoOpenAPI(cfg)
	if !ok {
		return nil
	}
	apiURL := fmt.Sprintf("%s/oapi/v1/projex/organizations/%s/projects/%s/members",
		y.resolveYunxiaoOpenAPIBaseURL(),
		url.PathEscape(strings.TrimSpace(orgID)),
		url.PathEscape(strings.TrimSpace(projectID)),
	)
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("x-yunxiao-token", tok)
	req.Header.Set("Accept", "application/json")
	httpCli := &http.Client{Timeout: 8 * time.Second, Transport: sharedMCPTransport}
	resp, err := httpCli.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil
	}
	body, rErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if rErr != nil || len(body) == 0 {
		return nil
	}
	var out []domain.TaskMemberOption
	seen := map[string]struct{}{}
	for _, m := range decodeJSONObjects(string(body), "members", "items", "data", "result") {
		name := strings.TrimSpace(strAny(m["userName"], m["name"], m["displayName"], m["nickName"], m["username"]))
		id := strings.TrimSpace(strAny(m["userId"], m["id"], m["identifier"]))
		if name == "" || !IsLikelyYunxiaoAccountID(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, domain.TaskMemberOption{
			ID:       id,
			Name:     name,
			Username: strings.TrimSpace(strAny(m["username"], m["nickName"])),
			Role:     "本项目成员",
		})
	}
	return out
}

// fetchYunxiaoOrgMembersOpenAPI queries Yunxiao's official OpenAPI organization member list (paginated across
// all pages, since Yunxiao OpenAPI caps perPage at 100) using cfg.YunxiaoToken or env YUNXIAO_ACCESS_TOKEN,
// capturing every organization member including brand-new teammates who have not touched a work item yet.
func (y *YunxiaoAdapter) fetchYunxiaoOrgMembersOpenAPI(ctx context.Context, cfg domain.AppSettings, orgID string) []domain.TaskMemberOption {
	if strings.TrimSpace(orgID) == "" {
		return nil
	}
	tok, ok := y.canUseYunxiaoOpenAPI(cfg)
	if !ok {
		return nil
	}
	baseURL := y.resolveYunxiaoOpenAPIBaseURL()
	httpCli := &http.Client{Timeout: 8 * time.Second, Transport: sharedMCPTransport}
	var out []domain.TaskMemberOption
	const pageSize = 100
	for page := 1; page <= 10; page++ {
		apiURL := fmt.Sprintf("%s/oapi/v1/platform/organizations/%s/members?perPage=%d&page=%d", baseURL, url.PathEscape(strings.TrimSpace(orgID)), pageSize, page)
		reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
		if err != nil {
			cancel()
			break
		}
		req.Header.Set("x-yunxiao-token", tok)
		req.Header.Set("Accept", "application/json")
		resp, err := httpCli.Do(req)
		if err != nil {
			cancel()
			break
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			cancel()
			break
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		_ = resp.Body.Close()
		cancel()
		if rErr != nil || len(body) == 0 {
			break
		}
		pageObjs := decodeJSONObjects(string(body), "members", "items", "data", "result")
		for _, m := range pageObjs {
			name := strings.TrimSpace(strAny(m["name"], m["displayName"], m["nickName"], m["username"]))
			id := strings.TrimSpace(strAny(m["userId"], m["id"], m["identifier"]))
			if name == "" || !IsLikelyYunxiaoAccountID(id) {
				continue
			}
			out = append(out, domain.TaskMemberOption{
				ID:       id,
				Name:     name,
				Username: strings.TrimSpace(strAny(m["username"], m["nickName"])),
				Role:     "组织成员",
			})
		}
		if len(pageObjs) < pageSize {
			break
		}
	}
	return out
}

// fetchProjectMembers harvests full project/org members via OpenAPI + 200-item workitem scans (gmtCreate & gmtModified)
// with per-key singleflight deduplication so concurrent PrepareTaskSplit + FetchTaskMeta calls never double-fetch.
func (y *YunxiaoAdapter) fetchProjectMembers(ctx context.Context, cfg domain.AppSettings, orgID, projectID string) []domain.TaskMemberOption {
	if orgID == "" || projectID == "" {
		return nil
	}
	cacheKey := yunxiaoCredScope(cfg) + "\x00" + orgID + ":" + projectID
	y.memberMu.Lock()
	if y.memberCache == nil {
		y.memberCache = map[string]yxMemberCacheEntry{}
	}
	if entry, ok := y.memberCache[cacheKey]; ok && time.Since(entry.fetchedAt) < 10*time.Minute && len(entry.members) > 0 {
		out := append([]domain.TaskMemberOption(nil), entry.members...)
		y.memberMu.Unlock()
		return out
	}
	y.memberMu.Unlock()

	// Serialize concurrent cold-cache member fetches per org|project stripe (eliminates 2x thundering herd without unbounded mutex map).
	keyMu := y.memberFetchStripe(orgID, projectID)
	keyMu.Lock()
	defer keyMu.Unlock()

	var prevCached []domain.TaskMemberOption
	y.memberMu.Lock()
	if entry, ok := y.memberCache[cacheKey]; ok {
		prevCached = append([]domain.TaskMemberOption(nil), entry.members...)
		if time.Since(entry.fetchedAt) < 10*time.Minute && len(entry.members) > 0 {
			y.memberMu.Unlock()
			return prevCached
		}
	}
	y.memberMu.Unlock()

	ep := resolveYunxiaoEndpoint(cfg)
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)

	var (
		wg          sync.WaitGroup
		projMembers []domain.TaskMemberOption
		orgMembers  []domain.TaskMemberOption
		byCreate    []domain.TaskMemberOption
		byModified  []domain.TaskMemberOption
	)
	harvestWorkitems := func(orderBy string) []domain.TaskMemberOption {
		raw, err := client.CallTool(ctx, "yunxiao__search_workitems", map[string]any{
			"organizationId": orgID,
			"spaceId":        projectID,
			"spaceType":      "Project",
			"category":       "Bug,Req,Task",
			"perPage":        200,
			"orderBy":        orderBy,
			"sort":           "desc",
		})
		if err != nil {
			return nil
		}
		var out []domain.TaskMemberOption
		for _, obj := range decodeJSONObjects(raw, "workitems", "items", "data", "result") {
			for _, m := range extractYunxiaoWorkitemMembers(obj) {
				m.Role = "本项目成员"
				out = append(out, m)
			}
		}
		return out
	}

	wg.Add(4)
	go func() {
		defer wg.Done()
		projMembers = y.fetchYunxiaoProjectMembersOpenAPI(ctx, cfg, orgID, projectID)
	}()
	go func() {
		defer wg.Done()
		orgMembers = y.fetchYunxiaoOrgMembersOpenAPI(ctx, cfg, orgID)
	}()
	go func() {
		defer wg.Done()
		byCreate = harvestWorkitems("gmtCreate")
	}()
	go func() {
		defer wg.Done()
		byModified = harvestWorkitems("gmtModified")
	}()
	wg.Wait()

	merged := MergeMemberOptions(projMembers, byCreate, byModified, orgMembers, prevCached)
	sort.Slice(merged, func(i, j int) bool {
		iOrg := merged[i].Role == "组织成员"
		jOrg := merged[j].Role == "组织成员"
		if iOrg != jOrg {
			return !iOrg
		}
		return merged[i].Name < merged[j].Name
	})
	if len(merged) > 0 {
		now := time.Now()
		y.memberMu.Lock()
		if y.memberCache == nil {
			y.memberCache = map[string]yxMemberCacheEntry{}
		}
		y.memberCache[cacheKey] = yxMemberCacheEntry{members: merged, fetchedAt: now}
		pruneYXCacheMap(y.memberCache, func(v yxMemberCacheEntry) time.Time { return v.fetchedAt }, 10*time.Minute, now)
		y.memberMu.Unlock()
	}
	return merged
}

func extractYunxiaoWorkitemMembers(obj map[string]any) []domain.TaskMemberOption {
	if obj == nil {
		return nil
	}
	var out []domain.TaskMemberOption
	addOne := func(raw any, role string) {
		m, ok := raw.(map[string]any)
		if !ok {
			return
		}
		name := strings.TrimSpace(strAny(m["name"], m["displayName"], m["nickName"], m["username"]))
		id := strings.TrimSpace(strAny(m["id"], m["identifier"], m["userId"], name))
		if name == "" {
			return
		}
		out = append(out, domain.TaskMemberOption{
			ID:       id,
			Name:     name,
			Username: strings.TrimSpace(strAny(m["username"], m["nickName"])),
			Role:     role,
		})
	}
	addList := func(raw any, role string) {
		arr, ok := raw.([]any)
		if !ok {
			return
		}
		for _, item := range arr {
			addOne(item, role)
		}
	}
	addOne(obj["assignedTo"], "处理人")
	addOne(obj["creator"], "提出人")
	addOne(obj["verifier"], "验证者")
	addList(obj["participants"], "参与者")
	addList(obj["trackers"], "抄送")
	addOne(obj["modifier"], "最近修改")
	return out
}

// MergeMemberOptions deduplicates members by ID and lowercase name while keeping priority order
// and upgrading bare-name IDs with real remote user IDs when available.
func MergeMemberOptions(lists ...[]domain.TaskMemberOption) []domain.TaskMemberOption {
	var out []domain.TaskMemberOption
	byName := map[string]int{}
	byID := map[string]int{}
	for _, list := range lists {
		for _, m := range list {
			name := strings.TrimSpace(m.Name)
			if name == "" || name == "我" || name == "记录" {
				continue
			}
			id := strings.TrimSpace(m.ID)
			if id == "" {
				id = name
			}
			nk := strings.ToLower(name)
			if idx, ok := byName[nk]; ok {
				if (out[idx].ID == "" || out[idx].ID == out[idx].Name) && id != name {
					out[idx].ID = id
					byID[id] = idx
				}
				if out[idx].Username == "" && m.Username != "" {
					out[idx].Username = m.Username
				}
				if (out[idx].Role == "" || (out[idx].Role == "组织成员" && m.Role != "组织成员")) && m.Role != "" {
					out[idx].Role = m.Role
				}
				continue
			}
			if id != name {
				if idx, ok := byID[id]; ok {
					if (out[idx].Role == "" || (out[idx].Role == "组织成员" && m.Role != "组织成员")) && m.Role != "" {
						out[idx].Role = m.Role
					}
					continue
				}
			}
			idx := len(out)
			out = append(out, domain.TaskMemberOption{
				ID:       id,
				Name:     name,
				Username: strings.TrimSpace(m.Username),
				Role:     strings.TrimSpace(m.Role),
			})
			byName[nk] = idx
			if id != name {
				byID[id] = idx
			}
		}
	}
	return out
}

// resolveTargetStatus resolves a Yunxiao workflow status ID/name, defaulting to 已修复 for defects
// and 已完成/开发完成 for tasks/reqs instead of blindly forcing 已关闭 or a hardcoded status ID.
// It also reports alreadyAtTarget=true when the work item's live (or cached) status already matches
// the resolved target so callers skip redundant yunxiao__update_work_item requests.
func (y *YunxiaoAdapter) resolveTargetStatus(ctx context.Context, cfg domain.AppSettings, task domain.Task, targetStatusID, targetStatusName string) (string, string, bool) {
	statusID := strings.TrimSpace(targetStatusID)
	statusName := strings.TrimSpace(targetStatusName)
	liveStatusID := ""
	liveStatusName := ""
	if meta, err := y.FetchTaskMeta(ctx, cfg, task); err == nil {
		liveStatusID = strings.TrimSpace(meta.CurrentStatusID)
		liveStatusName = strings.TrimSpace(meta.CurrentStatus)
		if len(meta.Statuses) > 0 {
			matchedByID := false
			if statusID != "" {
				for _, st := range meta.Statuses {
					if st.ID == statusID {
						statusName = st.Name
						matchedByID = true
						break
					}
				}
			}
			if !matchedByID && statusName != "" {
				// Match by requested status name in this work item's actual workflow (handles cross-type batch transitions)
				for _, st := range meta.Statuses {
					if strings.TrimSpace(st.Name) == statusName {
						statusID = st.ID
						statusName = st.Name
						matchedByID = true
						break
					}
				}
			}
			if !matchedByID {
				statusID = ""
				isBug := strings.Contains(strings.ToLower(task.SourceLabel+" "+task.Title+" "+strings.Join(task.Tags, " ")), "bug") ||
					strings.Contains(task.SourceLabel+" "+task.Title+" "+strings.Join(task.Tags, " "), "缺陷")
				for _, st := range meta.Statuses {
					if st.Name == "已修复" {
						isBug = true
						break
					}
				}
				prefs := []string{"已完成", "开发完成", "已修复", "待验收", "已解决", "已关闭"}
				if isBug {
					prefs = []string{"已修复", "待验证", "已解决", "已完成", "开发完成", "已关闭"}
				}
				for _, want := range prefs {
					for _, st := range meta.Statuses {
						if strings.TrimSpace(st.Name) == want {
							statusID = st.ID
							statusName = st.Name
							break
						}
					}
					if statusID != "" {
						break
					}
				}
				if statusID == "" {
					for _, st := range meta.Statuses {
						if st.Final {
							statusID = st.ID
							statusName = st.Name
							break
						}
					}
				}
			}
		}
	}
	if statusID == "" {
		if strings.Contains(task.SourceLabel+" "+task.Title, "缺陷") || strings.Contains(strings.ToLower(task.SourceLabel+" "+task.Title), "bug") {
			statusID = "29"
			if statusName == "" {
				statusName = "已修复"
			}
		} else {
			statusID = "100014"
			if statusName == "" {
				statusName = "已完成"
			}
		}
	}
	if statusName == "" {
		statusName = statusID
	}
	curID := strings.TrimSpace(fallbackStr(liveStatusID, task.SourceStatusID))
	curName := strings.TrimSpace(fallbackStr(liveStatusName, task.SourceStatus))
	alreadyAtTarget := (curID != "" && statusID != "" && strings.EqualFold(curID, statusID)) ||
		(curName != "" && statusName != "" && strings.EqualFold(curName, statusName))
	return statusID, statusName, alreadyAtTarget
}

// isYunxiaoWorkitemDeleted returns true when a Yunxiao work item JSON object represents a deleted or
// recycled (Recycle Bin) item. Yunxiao Projex returns logicalStatus="RECYCLED" for items in the
// Recycle Bin (and "DELETED" / deleted=true / isDeleted=true in other endpoints) while keeping the
// original workflow statusName (e.g. "待处理").
func isYunxiaoWorkitemDeleted(m map[string]any) bool {
	if len(m) == 0 {
		return false
	}
	if boolAny(m["deleted"]) || boolAny(m["isDeleted"]) || intAny(m["deleted"]) == 1 {
		return true
	}
	ls := strings.ToUpper(strings.TrimSpace(strAny(m["logicalStatus"])))
	return ls == "DELETED" || ls == "RECYCLED" || ls == "RECYCLE" || ls == "TRASH" || ls == "TRASHED"
}

// isYunxiaoRecycledOrDeletedErr detects when a Yunxiao work item was already moved to the Recycle Bin or
// deleted remotely, so closing/archiving it locally (or inside a batch) completes cleanly instead of failing forever.
func isYunxiaoRecycledOrDeletedErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "已进回收站") ||
		strings.Contains(msg, "回收站") ||
		strings.Contains(msg, "已删除") ||
		strings.Contains(msg, "工作项不存在") ||
		strings.Contains(msg, "work item not found") ||
		strings.Contains(msg, "workitem not found") ||
		strings.Contains(msg, "not_found")
}

// humanizeYunxiaoErr strips raw MCP/API/errorCode/Suggestion boilerplate from Yunxiao tool errors
// so user-facing notices stay concise and readable instead of dumping internal stack/code text.
func humanizeYunxiaoErr(err error) string {
	if err == nil {
		return ""
	}
	raw := strings.TrimSpace(err.Error())
	low := strings.ToLower(raw)
	switch {
	case isYunxiaoRecycledOrDeletedErr(err):
		return "原平台工作项已进回收站或已被删除"
	case strings.Contains(low, "context deadline exceeded") || strings.Contains(low, "timeout") || strings.Contains(low, "timed out"):
		return "云效接口请求超时，请稍后重试"
	case strings.Contains(low, "connection refused") || strings.Contains(low, "no such host") || strings.Contains(low, "dial tcp") || strings.Contains(low, "eof"):
		return "云效网络连接异常，请检查网络后重试"
	case strings.Contains(low, "401") || strings.Contains(low, "unauthorized") || strings.Contains(low, "invalid token"):
		return "云效授权凭证已失效，请在设置中更新 Token"
	case strings.Contains(low, "403") || strings.Contains(low, "forbidden") || strings.Contains(raw, "无权限"):
		return "当前账号无权操作该云效工作项"
	case strings.Contains(low, "429") || strings.Contains(low, "rate limit"):
		return "云效请求过于频繁，请稍后重试"
	}
	// Extract the human-readable Chinese/API reason if present, stripping errorCode & Suggestion tails.
	s := raw
	for _, marker := range []string{"Yunxiao API error", "API error"} {
		if idx := strings.LastIndex(s, marker); idx >= 0 {
			rest := s[idx+len(marker):]
			if colon := strings.Index(rest, ":"); colon >= 0 {
				s = strings.TrimSpace(rest[colon+1:])
			}
		}
	}
	for _, cut := range []string{"\nerrorCode:", " errorCode:", "\nSuggestion:", " Suggestion:"} {
		if idx := strings.Index(s, cut); idx >= 0 {
			s = strings.TrimSpace(s[:idx])
		}
	}
	s = strings.TrimPrefix(s, "操作失败，")
	s = strings.TrimSpace(s)
	if s == "" || strings.Contains(strings.ToLower(s), "mcp tool ") || strings.Contains(strings.ToLower(s), "couldn't run") {
		return "云效同步暂时失败，请稍后重试"
	}
	return truncate(s, 120)
}

// CloseRemoteTask transitions a Yunxiao work item to the chosen workflow status BEFORE posting an optional
// closing comment so a rejected workflow jump or validation error never spams duplicate comments on retry.
func (y *YunxiaoAdapter) CloseRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task, note, targetStatusID, targetStatusName string) (string, string, error) {
	if task.SourceOrgID == "" || task.ExternalID == "" {
		return "", "", errors.New("缺少云效组织或工作项信息，请重新同步任务后再试")
	}
	ep := resolveYunxiaoEndpoint(cfg)
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 18*time.Second)
	closeStatusID, closeStatusName, alreadyAtTarget := y.resolveTargetStatus(ctx, cfg, task, targetStatusID, targetStatusName)
	if !alreadyAtTarget {
		if _, err := client.CallTool(ctx, "yunxiao__update_work_item", map[string]any{
			"organizationId": task.SourceOrgID,
			"workItemId":     task.ExternalID,
			"updateWorkItemFields": map[string]any{
				"status": closeStatusID,
			},
		}); err != nil {
			if isYunxiaoRecycledOrDeletedErr(err) {
				return "recycled", "原平台已进回收站", nil
			}
			return "", "", fmt.Errorf("流转「%s」失败（%s）", closeStatusName, humanizeYunxiaoErr(err))
		}
	}
	if cleanNote := StripInternalStationTag(note); cleanNote != "" {
		if _, err := client.CallTool(ctx, "yunxiao__create_work_item_comment", map[string]any{
			"organizationId": task.SourceOrgID,
			"workItemId":     task.ExternalID,
			"formatType":     "MARKDOWN",
			"content":        cleanNote,
		}); err != nil {
			if isYunxiaoRecycledOrDeletedErr(err) {
				return "recycled", "原平台已进回收站", nil
			}
			return "", "", fmt.Errorf("发表云效评论失败（%s）", humanizeYunxiaoErr(err))
		}
	}
	return closeStatusID, closeStatusName, nil
}

// WritebackWithStatus posts a Yunxiao comment and transitions the work item to the chosen (or smart-default) status.
func (y *YunxiaoAdapter) WritebackWithStatus(ctx context.Context, cfg domain.AppSettings, task domain.Task, note, targetStatusID, targetStatusName string) (string, string, string, error) {
	ep := resolveYunxiaoEndpoint(cfg)
	if task.SourceOrgID == "" || task.ExternalID == "" {
		return "", "", "", errors.New("缺少云效组织或工作项信息，请重新同步任务后再试")
	}
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 18*time.Second)

	cleanNote := StripInternalStationTag(note)
	commented := cleanNote != ""
	if commented {
		if _, err := client.CallTool(ctx, "yunxiao__create_work_item_comment", map[string]any{
			"organizationId": task.SourceOrgID,
			"workItemId":     task.ExternalID,
			"formatType":     "MARKDOWN",
			"content":        cleanNote,
		}); err != nil {
			if isYunxiaoRecycledOrDeletedErr(err) {
				return "recycled", "原平台已进回收站", "原平台工作项已进回收站，已跳过远端回写并完成本地归档。", nil
			}
			return "", "", "", fmt.Errorf("发表云效评论失败（%s）", humanizeYunxiaoErr(err))
		}
	}

	nextStatusID, nextStatusName, alreadyAtTarget := y.resolveTargetStatus(ctx, cfg, task, targetStatusID, targetStatusName)
	if !alreadyAtTarget {
		if _, err := client.CallTool(ctx, "yunxiao__update_work_item", map[string]any{
			"organizationId": task.SourceOrgID,
			"workItemId":     task.ExternalID,
			"updateWorkItemFields": map[string]any{
				"status": nextStatusID,
			},
		}); err != nil {
			if isYunxiaoRecycledOrDeletedErr(err) {
				return "recycled", "原平台已进回收站", "原平台工作项已进回收站，已跳过远端回写并完成本地归档。", nil
			}
			if !commented {
				return "", "", "", fmt.Errorf("流转「%s」失败（%s）", nextStatusName, humanizeYunxiaoErr(err))
			}
			return "", "", fmt.Sprintf("已发表云效评论，但自动流转「%s」失败，请按需在云效手工流转。", nextStatusName), nil
		}
	}
	return nextStatusID, nextStatusName, "", nil
}

// Writeback posts a Yunxiao comment and attempts a workflow-safe status transition (§4.7 / F3).
func (y *YunxiaoAdapter) Writeback(ctx context.Context, cfg domain.AppSettings, task domain.Task, note string) (string, error) {
	_, _, hint, err := y.WritebackWithStatus(ctx, cfg, task, note, "", "")
	return hint, err
}

// InspectMissingTask queries Yunxiao directly by workItemId to verify the exact reason a work item
// disappeared from FetchOpen: exact closed status name, deleted/recycled, reassigned to someone else,
// excluded by current status/project filter, or transient search miss.
func (y *YunxiaoAdapter) InspectMissingTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) RemoteTaskInspection {
	ep := resolveYunxiaoEndpoint(cfg)
	orgID := fallbackStr(strings.TrimSpace(task.SourceOrgID), strings.TrimSpace(cfg.YunxiaoOrgID))
	if ep == "" || orgID == "" || strings.TrimSpace(task.ExternalID) == "" {
		return RemoteTaskInspection{Kind: RemoteStateUnknown}
	}
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 8*time.Second)
	rawWI, err := client.CallTool(qCtx, "yunxiao__get_work_item", map[string]any{
		"organizationId": orgID,
		"workItemId":     task.ExternalID,
	})
	if err != nil {
		low := strings.ToLower(err.Error())
		if isYunxiaoRecycledOrDeletedErr(err) || strings.Contains(low, "404") || strings.Contains(low, "not found") {
			return RemoteTaskInspection{Kind: RemoteStateDeleted, StatusID: "deleted", StatusName: "已删除"}
		}
		return RemoteTaskInspection{Kind: RemoteStateUnknown}
	}
	objs := decodeJSONObjects(rawWI, "workitem", "data", "result")
	if len(objs) == 0 {
		return RemoteTaskInspection{Kind: RemoteStateUnknown}
	}
	m := objs[0]
	if isYunxiaoWorkitemDeleted(m) {
		return RemoteTaskInspection{Kind: RemoteStateDeleted, StatusID: "deleted", StatusName: "已删除"}
	}
	stName := strAny(m["statusName"])
	stID := strAny(m["statusId"])
	if stObj, ok := m["status"].(map[string]any); ok {
		if stName == "" {
			stName = strAny(stObj["name"], stObj["displayName"])
		}
		if stID == "" {
			stID = strAny(stObj["id"], stObj["identifier"])
		}
	} else if stID == "" {
		stID = strAny(m["status"])
	}
	assignee := extractPersonName(m["assignedTo"], m["assignee"], m["assignedToName"])
	assigneeID := extractObjectID(m["assignedTo"], m["assignee"])

	// 1. Confirmed closed/completed/fixed/cancelled workflow status
	if isYunxiaoClosedStatus(stName) || stID == "29" || stID == "31" || stID == "100011" || stID == "100014" || stID == "141230" {
		return RemoteTaskInspection{
			Kind:       RemoteStateCompleted,
			StatusID:   stID,
			StatusName: fallbackStr(stName, "已完成"),
			Assignee:   assignee,
			AssigneeID: assigneeID,
		}
	}
	// 2. Confirmed reassigned to another person (when YunxiaoScope targets assigned_self, or both when user isn't creator)
	scope := strings.ToLower(strings.TrimSpace(cfg.YunxiaoScope))
	if scope == "" || scope == "assigned_self" || scope == "both" {
		myUID, myName := y.currentUser(qCtx, cfg)
		reassigned := false
		if myUID != "" && assigneeID != "" && !strings.EqualFold(myUID, assigneeID) {
			reassigned = true
		} else if myName != "" && assignee != "" && !strings.EqualFold(myName, assignee) && (myUID == "" || assigneeID == "") {
			reassigned = true
		} else if myUID == "" && myName == "" && assignee != "" && task.SourceAssignee != "" && !strings.EqualFold(assignee, task.SourceAssignee) {
			reassigned = true
		}
		if reassigned && scope == "both" {
			creatorID := extractObjectID(m["creator"], m["creatorId"])
			creatorName := extractPersonName(m["creator"], m["creatorName"])
			if (myUID != "" && creatorID != "" && strings.EqualFold(myUID, creatorID)) ||
				(myName != "" && creatorName != "" && strings.EqualFold(myName, creatorName)) {
				reassigned = false
			}
		}
		if reassigned {
			return RemoteTaskInspection{
				Kind:       RemoteStateReassigned,
				StatusID:   stID,
				StatusName: fallbackStr(stName, task.SourceStatus),
				Assignee:   fallbackStr(assignee, assigneeID),
				AssigneeID: assigneeID,
			}
		}
	}
	// 3. Excluded by user's current status/project filter
	statusScope := strings.TrimSpace(cfg.YunxiaoStatusScope)
	if statusScope == "" {
		statusScope = "open"
	}
	if stName != "" && !matchesYunxiaoStatusFilter(statusScope, cfg.YunxiaoSelectedStatuses, cfg.YunxiaoCustomStatus, stName, stID) {
		return RemoteTaskInspection{
			Kind:       RemoteStateFiltered,
			StatusID:   stID,
			StatusName: stName,
			Assignee:   assignee,
			AssigneeID: assigneeID,
			Reason:     fmt.Sprintf("当前同步筛选范围不含「%s」", stName),
		}
	}
	if len(cfg.IncludedYXProjects) > 0 {
		projName := fallbackStr(extractObjectName(m["space"], m["project"], m["spaceName"], m["projectName"]), task.SourceProject)
		projID := fallbackStr(extractObjectID(m["space"], m["project"], m["spaceId"], m["projectId"]), task.SourceProjectID)
		inSet := toTrimmedSet(cfg.IncludedYXProjects)
		if !inSet[projName] && !inSet[projID] {
			return RemoteTaskInspection{
				Kind:       RemoteStateFiltered,
				StatusID:   stID,
				StatusName: fallbackStr(stName, task.SourceStatus),
				Reason:     "所属项目不在当前同步筛选范围内",
			}
		}
	}
	// 4. Still open, still mine, matches filters -> transient list/pagination miss!
	return RemoteTaskInspection{
		Kind:       RemoteStateOpen,
		StatusID:   stID,
		StatusName: stName,
		Assignee:   assignee,
		AssigneeID: assigneeID,
	}
}

type yxProject struct{ ID, Name string }
type yxWorkitem struct {
	ID             string
	SerialNumber   string
	Subject        string
	Description    string
	StatusName     string
	StatusID       string
	WorkItemTypeID string
	CategoryName   string
	Creator        string
	Assignee       string
	AssigneeID     string
	SprintName     string
	CreatedAt      string
	GmtModified    time.Time
	Media          []domain.SourceMedia
}

func parseYunxiaoProjects(raw string) []yxProject {
	objs := decodeJSONObjects(raw, "projects", "items", "data", "result")
	var out []yxProject
	for _, m := range objs {
		id := strAny(m["id"], m["identifier"])
		name := strAny(m["name"], m["title"])
		if id != "" && name != "" {
			out = append(out, yxProject{ID: id, Name: name})
		}
	}
	return out
}

func parseYunxiaoWorkitems(raw string) []yxWorkitem {
	objs := decodeJSONObjects(raw, "workitems", "items", "data", "result")
	var out []yxWorkitem
	for _, m := range objs {
		if isYunxiaoWorkitemDeleted(m) {
			continue
		}
		id := strAny(m["id"], m["identifier"])
		subj := strAny(m["subject"], m["title"])
		if id == "" || subj == "" {
			continue
		}
		stName := strAny(m["statusName"])
		stID := strAny(m["statusId"])
		if stObj, ok := m["status"].(map[string]any); ok {
			if stName == "" {
				stName = strAny(stObj["name"], stObj["displayName"])
			}
			if stID == "" {
				stID = strAny(stObj["id"], stObj["identifier"])
			}
		} else if stID == "" {
			stID = strAny(m["status"])
		}
		wtID := extractObjectID(m["workitemType"], m["workitemTypeId"], m["workItemTypeId"])
		catName := extractObjectName(m["workitemType"], m["categoryId"], m["category"])
		switch strings.ToLower(catName) {
		case "bug":
			catName = "缺陷"
		case "req", "requirement":
			catName = "需求"
		case "task":
			catName = "任务"
		}
		creator := extractPersonName(m["creator"], m["creatorName"], m["author"])
		assignee := extractPersonName(m["assignedTo"], m["assignee"], m["assignedToName"])
		assigneeID := extractObjectID(m["assignedTo"], m["assignee"])
		sprint := extractObjectName(m["sprint"], m["sprintName"])
		created := formatShortTimestamp(m["gmtCreate"], m["createTime"], m["createdAt"])
		var gmtModified time.Time
		if modMs := parseTimestampMs(m["gmtModified"], m["updateTime"], m["modifiedTime"], m["updatedAt"], m["gmtCreate"], m["createTime"], m["createdAt"]); modMs > 0 {
			gmtModified = time.UnixMilli(modMs).UTC()
		}
		rawDesc := strAny(m["description"])
		media := ExtractEmbeddedMedia(rawDesc, "yunxiao")
		out = append(out, yxWorkitem{
			ID:             id,
			SerialNumber:   strAny(m["serialNumber"]),
			Subject:        subj,
			Description:    cleanRichDescription(rawDesc),
			StatusName:     stName,
			StatusID:       stID,
			WorkItemTypeID: wtID,
			CategoryName:   catName,
			Creator:        creator,
			Assignee:       assignee,
			AssigneeID:     assigneeID,
			SprintName:     sprint,
			CreatedAt:      created,
			GmtModified:    gmtModified,
			Media:          media,
		})
	}
	return out
}

var (
	htmlBlockBreakRe = regexp.MustCompile(`(?i)</?(?:p|div|br|li|tr|h[1-6]|article|section)[^>]*>`)
	htmlTagRe        = regexp.MustCompile(`</?[a-zA-Z!][a-zA-Z0-9:-]*(?:\s[^>]*)?/?>`)
	multiSpaceRe     = regexp.MustCompile(`[ \t]{2,}`)
	multiNewlineRe   = regexp.MustCompile(`\n{3,}`)
)

func extractJSONField(raw string, keys ...string) string {
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return ""
	}
	for _, k := range keys {
		if v := strAny(obj[k]); v != "" {
			return v
		}
	}
	return ""
}

func strAny(vals ...any) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func intAny(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return 0
}

func boolAny(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func strSliceAny(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, e := range arr {
		if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func toTrimmedSet(items []string) map[string]bool {
	m := map[string]bool{}
	for _, it := range items {
		if s := strings.TrimSpace(it); s != "" {
			m[s] = true
		}
	}
	return m
}

func fallbackStr(v, def string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func toDidaISO(due string) string {
	iso, _, ok := parseDidaDateInput(due)
	if !ok {
		return ""
	}
	return iso
}

// parseDidaDateInput parses all StarHelm / Dida365 date strings (including short display formats like
// "今日 23:59", "明日 18:00", "12-04 23:59", "12-04", "2026-12-04 23:59", "2026-12-04", and RFC3339)
// into a local Dida365 ISO timestamp plus an isAllDay flag.
func parseDidaDateInput(raw string) (iso string, isAllDay bool, ok bool) {
	t, allDay, parsed := parseDidaLocalTime(raw, time.Now().Local())
	if !parsed {
		return "", false, false
	}
	return t.Local().Format("2006-01-02T15:04:05-0700"), allDay, true
}

func parseDidaLocalTime(raw string, now time.Time) (time.Time, bool, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, false
	}
	now = now.Local()
	low := strings.ToLower(s)
	// Relative Chinese / English dates, with optional "HH:MM" clock time (e.g. "今日", "今日 23:59", "明日 18:00")
	relDays := map[string]int{
		"今日": 0, "今天": 0, "today": 0,
		"明日": 1, "明天": 1, "tomorrow": 1,
		"后天": 2,
		"昨日": -1, "昨天": -1, "yesterday": -1,
	}
	for prefix, delta := range relDays {
		if low == prefix || strings.HasPrefix(low, prefix+" ") || strings.HasPrefix(low, prefix+"\t") {
			day := now.AddDate(0, 0, delta)
			rest := strings.TrimSpace(s[len(prefix):])
			if rest == "" {
				return time.Date(day.Year(), day.Month(), day.Day(), 23, 59, 0, 0, time.Local), false, true
			}
			if hm, err := time.Parse("15:04", rest); err == nil {
				return time.Date(day.Year(), day.Month(), day.Day(), hm.Hour(), hm.Minute(), 0, 0, time.Local), false, true
			}
			if hms, err := time.Parse("15:04:05", rest); err == nil {
				return time.Date(day.Year(), day.Month(), day.Day(), hms.Hour(), hms.Minute(), hms.Second(), 0, time.Local), false, true
			}
		}
	}
	// Full date-only formats -> all-day
	for _, layout := range []string{"2006-01-02", "2006/01/02"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true, true
		}
	}
	// Full date + time formats -> timed (not all-day)
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05", "2006/01/02 15:04", "2006/01/02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, false, true
		}
	}
	// Short "MM-DD" or "MM-DD HH:MM" produced by formatShortDue (infer year closest to now)
	if t, err := time.ParseInLocation("01-02 15:04", s, time.Local); err == nil {
		return inferShortDateYear(now, t.Month(), t.Day(), t.Hour(), t.Minute()), false, true
	}
	if t, err := time.ParseInLocation("01-02", s, time.Local); err == nil {
		return inferShortDateYear(now, t.Month(), t.Day(), 0, 0), true, true
	}
	// ISO / RFC3339 timestamps
	if t, ok := parseSourceTime(s); ok {
		return t.Local(), false, true
	}
	return time.Time{}, false, false
}

func inferShortDateYear(now time.Time, month time.Month, day, hour, minute int) time.Time {
	cand := time.Date(now.Year(), month, day, hour, minute, 0, 0, time.Local)
	if now.Sub(cand) > 180*24*time.Hour {
		cand = time.Date(now.Year()+1, month, day, hour, minute, 0, 0, time.Local)
	} else if cand.Sub(now) > 180*24*time.Hour {
		cand = time.Date(now.Year()-1, month, day, hour, minute, 0, 0, time.Local)
	}
	return cand
}

// AlignDidaStartWithDue keeps Dida365's startDate in sync when a user edits only the due time
// (e.g. via Quick Due Picker, Batch Reschedule, or Edit Modal due-only change), preventing Dida365
// from retaining yesterday's startDate and continuing to display the task under "已过期".
func AlignDidaStartWithDue(prevStart, prevDue, nextStart, nextDue string) string {
	prevStart = strings.TrimSpace(prevStart)
	prevDue = strings.TrimSpace(prevDue)
	nextStart = strings.TrimSpace(nextStart)
	nextDue = strings.TrimSpace(nextDue)
	if nextStart != prevStart || nextDue == prevDue {
		return nextStart
	}
	now := time.Now().Local()
	oldStartT, _, hasOldStart := parseDidaLocalTime(prevStart, now)
	oldDueT, _, hasOldDue := parseDidaLocalTime(prevDue, now)
	samePoint := prevStart == "" || prevStart == prevDue || (hasOldStart && hasOldDue && oldStartT.Equal(oldDueT))
	if nextDue == "" {
		if samePoint {
			return ""
		}
		return nextStart
	}
	if samePoint {
		return nextDue
	}
	newDueT, newDueAllDay, hasNewDue := parseDidaLocalTime(nextDue, now)
	if !hasOldStart || !hasNewDue {
		return nextDue
	}
	// If new due is earlier than old start, snap start to new due so Dida365 does not reject startDate > dueDate.
	if newDueT.Before(oldStartT) {
		return nextDue
	}
	// If old start & old due were on the same calendar day (e.g. 12-03 10:00 ~ 12-03 18:00) and due moved to
	// another day, shift start onto the new day preserving its start clock time (clamped <= newDue).
	if hasOldDue && oldStartT.Year() == oldDueT.Year() && oldStartT.YearDay() == oldDueT.YearDay() &&
		(newDueT.Year() != oldDueT.Year() || newDueT.YearDay() != oldDueT.YearDay()) {
		if newDueAllDay {
			return nextDue
		}
		shifted := time.Date(newDueT.Year(), newDueT.Month(), newDueT.Day(), oldStartT.Hour(), oldStartT.Minute(), 0, 0, time.Local)
		if shifted.After(newDueT) {
			return nextDue
		}
		return shifted.Format("2006-01-02 15:04")
	}
	return nextStart
}

func parseSourceTime(iso string) (time.Time, bool) {
	iso = strings.TrimSpace(iso)
	if iso == "" {
		return time.Time{}, false
	}
	// Note: Go's timezone offset reference is -0700 (NOT +0800 — literal +0800 parses as UTC and adds +8h on .Local()!)
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.000-0700",
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05.000Z0700",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if layout == "2006-01-02" || layout == "2006-01-02 15:04:05" {
			if t, err := time.ParseInLocation(layout, iso, time.Local); err == nil {
				return t, true
			}
			continue
		}
		if t, err := time.Parse(layout, iso); err == nil {
			return t.Local(), true
		}
	}
	return time.Time{}, false
}

func didaTaskMatchesWindow(rawStart, rawDue, startISO, endISO string) bool {
	var winStart, winEnd time.Time
	var hasWinStart, hasWinEnd bool
	if startISO != "" {
		winStart, hasWinStart = parseSourceTime(startISO)
	}
	if endISO != "" {
		winEnd, hasWinEnd = parseSourceTime(endISO)
	}
	if !hasWinStart && !hasWinEnd {
		return true
	}
	tStart, okStart := parseSourceTime(rawStart)
	tDue, okDue := parseSourceTime(rawDue)
	if !okStart && !okDue {
		return false
	}
	// Treat single-date tasks as a point interval [t, t]; multi-day tasks as [tStart, tDue].
	itemStart := tStart
	itemEnd := tDue
	if !okStart {
		itemStart = tDue
	}
	if !okDue {
		itemEnd = tStart
	}
	if itemEnd.Before(itemStart) {
		itemEnd = itemStart
	}
	if hasWinStart && itemEnd.Before(winStart) {
		return false
	}
	if hasWinEnd && itemStart.After(winEnd) {
		return false
	}
	return true
}

func isYunxiaoClosedStatus(statusName string) bool {
	sl := strings.ToLower(strings.TrimSpace(statusName))
	if sl == "" {
		return false
	}
	for _, kw := range []string{
		"已完成", "已关闭", "已修复", "已解决", "开发完成", "研发完成",
		"无需修复", "暂不修复", "重复缺陷", "无法重现", "已拒绝", "已取消",
		"done", "closed", "fixed", "resolved", "development completed",
		"won't fix", "wontfix", "duplicate", "unable to reproduce", "rejected", "cancelled", "canceled",
	} {
		if strings.Contains(sl, kw) {
			return true
		}
	}
	return false
}

func matchesYunxiaoStatusFilter(scope string, selected []string, customIDs, statusName, statusID string) bool {
	if len(selected) > 0 {
		sn := strings.ToLower(strings.TrimSpace(statusName))
		sid := strings.ToLower(strings.TrimSpace(statusID))
		for _, want := range selected {
			w := strings.ToLower(strings.TrimSpace(want))
			if w == "" {
				continue
			}
			if (sn != "" && sn == w) || (sid != "" && sid == w) {
				return true
			}
		}
		return false
	}
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "all":
		return true
	case "custom":
		if strings.TrimSpace(customIDs) == "" {
			return true
		}
		sn := strings.ToLower(strings.TrimSpace(statusName))
		sid := strings.ToLower(strings.TrimSpace(statusID))
		for _, part := range strings.Split(customIDs, ",") {
			w := strings.ToLower(strings.TrimSpace(part))
			if w != "" && ((sn != "" && sn == w) || (sid != "" && sid == w)) {
				return true
			}
		}
		return false
	default: // "open"
		return !isYunxiaoClosedStatus(statusName)
	}
}

func defaultYunxiaoStatuses() []domain.TaskStatusOption {
	return []domain.TaskStatusOption{
		{ID: "28", Name: "待确认", Category: "缺陷"},
		{ID: "100005", Name: "待处理", Category: "需求/任务"},
		{ID: "32", Name: "已确认", Category: "需求"},
		{ID: "bdbafdec6b4827e6e558b760ca", Name: "待排期", Category: "需求"},
		{ID: "156603", Name: "设计中", Category: "需求"},
		{ID: "882cf49efccb7eb3bf209cab1e", Name: "待开发", Category: "需求"},
		{ID: "100010", Name: "处理中", Category: "缺陷/任务"},
		{ID: "142838", Name: "开发中", Category: "需求"},
		{ID: "30", Name: "再次打开", Category: "缺陷"},
		{ID: "100012", Name: "测试中", Category: "需求"},
		{ID: "ea400319a0d45a52ffe53d47a6", Name: "待验收", Category: "需求"},
		{ID: "29", Name: "已修复", Category: "缺陷", Final: true},
		{ID: "100011", Name: "开发完成", Category: "需求", Final: true},
		{ID: "100014", Name: "已完成", Category: "通用", Final: true},
		{ID: "141230", Name: "已取消", Category: "需求/任务", Final: true},
		{ID: "31", Name: "暂不修复", Category: "缺陷", Final: true},
		{ID: "c54528171a62883a109da85d19", Name: "无需修复", Category: "缺陷", Final: true},
		{ID: "626216", Name: "重复缺陷", Category: "缺陷", Final: true},
		{ID: "a3b8a981c6846aaba83c05fb", Name: "无法重现", Category: "缺陷", Final: true},
	}
}

func normalizeYunxiaoIncludedProjectsKey(projects []string) string {
	if len(projects) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(projects))
	norm := make([]string, 0, len(projects))
	for _, p := range projects {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		norm = append(norm, p)
	}
	sort.Strings(norm)
	return strings.Join(norm, "\x1f")
}

// FetchWorkflowStatuses fetches and merges all real Yunxiao workflow statuses across Bug/Req/Task for Settings multi-select.
func (y *YunxiaoAdapter) FetchWorkflowStatuses(ctx context.Context, cfg domain.AppSettings, force bool) []domain.TaskStatusOption {
	ep := resolveYunxiaoEndpoint(cfg)
	statusKey := ep + "\x00" + strings.TrimSpace(cfg.YunxiaoToken) + "\x00" + strings.TrimSpace(cfg.YunxiaoOrgID) + "\x00" + normalizeYunxiaoIncludedProjectsKey(cfg.IncludedYXProjects)
	y.memberMu.Lock()
	if !force && y.statusCacheKey == statusKey && len(y.statusCache) > 0 && time.Since(y.statusCacheAt) < 10*time.Minute {
		out := append([]domain.TaskStatusOption(nil), y.statusCache...)
		y.memberMu.Unlock()
		return out
	}
	if y.statusCacheKey != "" && y.statusCacheKey != statusKey {
		y.statusCacheKey = ""
		y.statusCache = nil
		y.statusCacheAt = time.Time{}
	}
	y.memberMu.Unlock()

	if !IsSourceConfigured(cfg, "yunxiao") {
		return defaultYunxiaoStatuses()
	}
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)
	orgID := strings.TrimSpace(cfg.YunxiaoOrgID)
	if orgID == "" {
		if orgRaw, err := client.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{}); err == nil {
			orgID = extractJSONField(orgRaw, "lastOrganization", "organizationId", "id")
		}
	}
	if orgID == "" {
		return defaultYunxiaoStatuses()
	}
	projRaw, err := client.CallTool(ctx, "yunxiao__search_projects", map[string]any{"organizationId": orgID, "perPage": 20})
	if err != nil {
		return defaultYunxiaoStatuses()
	}
	projs := parseYunxiaoProjects(projRaw)
	if len(cfg.IncludedYXProjects) > 0 {
		allow := toTrimmedSet(cfg.IncludedYXProjects)
		var filt []yxProject
		for _, p := range projs {
			if allow[p.ID] || allow[p.Name] {
				filt = append(filt, p)
			}
		}
		if len(filt) > 0 {
			projs = filt
		}
	}
	if len(projs) == 0 {
		return defaultYunxiaoStatuses()
	}
	projID := projs[0].ID
	cats := []struct{ key, lbl string }{
		{"Bug", "缺陷"},
		{"Req", "需求"},
		{"Task", "任务"},
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	collected := make([][]domain.TaskStatusOption, len(cats))
	for i, c := range cats {
		wg.Add(1)
		go func(idx int, catKey, catLbl string) {
			defer wg.Done()
			cli := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 12*time.Second)
			wtRaw, wErr := cli.CallTool(ctx, "yunxiao__list_work_item_types", map[string]any{
				"organizationId": orgID,
				"projectId":      projID,
				"category":       catKey,
			})
			if wErr != nil {
				return
			}
			objs := decodeJSONObjects(wtRaw, "workitemTypes", "items", "data")
			if len(objs) == 0 {
				return
			}
			wtID := ""
			for _, o := range objs {
				if boolAny(o["defaultType"]) {
					wtID = strAny(o["id"])
					break
				}
			}
			if wtID == "" {
				wtID = strAny(objs[0]["id"])
			}
			if wtID == "" {
				return
			}
			wfRaw, wfErr := cli.CallTool(ctx, "yunxiao__get_work_item_workflow", map[string]any{
				"organizationId": orgID,
				"projectId":      projID,
				"workItemTypeId": wtID,
			})
			if wfErr != nil {
				return
			}
			var list []domain.TaskStatusOption
			for _, st := range decodeJSONObjects(wfRaw, "statuses", "workflowStatuses", "nodes", "data", "result") {
				sid := strAny(st["id"], st["statusId"], st["identifier"])
				sname := strAny(st["name"], st["displayName"])
				if sname == "" {
					continue
				}
				list = append(list, domain.TaskStatusOption{
					ID:       sid,
					Name:     sname,
					Category: catLbl,
					Final:    isYunxiaoClosedStatus(sname),
				})
			}
			mu.Lock()
			collected[idx] = list
			mu.Unlock()
		}(i, c.key, c.lbl)
	}
	wg.Wait()

	var openList, finalList []domain.TaskStatusOption
	byName := map[string]int{}
	allMerged := []domain.TaskStatusOption{}
	for _, batch := range collected {
		for _, st := range batch {
			k := strings.ToLower(strings.TrimSpace(st.Name))
			if idx, ok := byName[k]; ok {
				if st.Category != "" && !strings.Contains(allMerged[idx].Category, st.Category) {
					allMerged[idx].Category = allMerged[idx].Category + "/" + st.Category
				}
				continue
			}
			byName[k] = len(allMerged)
			allMerged = append(allMerged, st)
		}
	}
	if len(allMerged) == 0 {
		return defaultYunxiaoStatuses()
	}
	for _, st := range allMerged {
		if st.Final {
			finalList = append(finalList, st)
		} else {
			openList = append(openList, st)
		}
	}
	result := append(openList, finalList...)
	y.memberMu.Lock()
	y.statusCacheKey = statusKey
	y.statusCache = result
	y.statusCacheAt = time.Now()
	y.memberMu.Unlock()
	return result
}

func formatShortDue(iso string) string {
	if iso == "" {
		return ""
	}
	if lt, ok := parseSourceTime(iso); ok {
		if lt.Hour() == 0 && lt.Minute() == 0 {
			return lt.Format("2006-01-02")
		}
		return lt.Format("2006-01-02 15:04")
	}
	if rs := []rune(iso); len(rs) >= 10 {
		return string(rs[:10])
	}
	return iso
}

func didaKindLabel(kind string) string {
	switch strings.ToUpper(strings.TrimSpace(kind)) {
	case "CHECKLIST":
		return "清单"
	case "NOTE":
		return "笔记"
	default:
		return "待办"
	}
}

func extractPersonName(vals ...any) string {
	for _, v := range vals {
		switch x := v.(type) {
		case string:
			s := strings.TrimSpace(x)
			if s != "" {
				return s
			}
		case map[string]any:
			if name := strAny(x["name"], x["displayName"], x["nickName"], x["nickname"], x["realName"], x["username"], x["userName"], x["id"]); name != "" {
				return name
			}
		}
	}
	return ""
}

func extractObjectName(vals ...any) string {
	for _, v := range vals {
		switch x := v.(type) {
		case string:
			if s := strings.TrimSpace(x); s != "" {
				return s
			}
		case map[string]any:
			if name := strAny(x["name"], x["displayName"], x["title"]); name != "" {
				return name
			}
		}
	}
	return ""
}

func extractObjectID(vals ...any) string {
	for _, v := range vals {
		switch x := v.(type) {
		case string:
			if s := strings.TrimSpace(x); s != "" {
				return s
			}
		case map[string]any:
			if id := strAny(x["id"], x["identifier"], x["userId"], x["username"]); id != "" {
				return id
			}
		}
	}
	return ""
}

func formatShortTimestamp(vals ...any) string {
	for _, v := range vals {
		switch x := v.(type) {
		case float64:
			if x > 1e12 {
				return time.UnixMilli(int64(x)).Local().Format("01-02 15:04")
			}
			if x > 1e9 {
				return time.Unix(int64(x), 0).Local().Format("01-02 15:04")
			}
		case int64:
			if x > 1e12 {
				return time.UnixMilli(x).Local().Format("01-02 15:04")
			}
			if x > 1e9 {
				return time.Unix(x, 0).Local().Format("01-02 15:04")
			}
		case int:
			if int64(x) > 1e12 {
				return time.UnixMilli(int64(x)).Local().Format("01-02 15:04")
			}
			if int64(x) > 1e9 {
				return time.Unix(int64(x), 0).Local().Format("01-02 15:04")
			}
		case string:
			if s := strings.TrimSpace(x); s != "" {
				if n, err := strconv.ParseInt(s, 10, 64); err == nil {
					if n > 1e12 {
						return time.UnixMilli(n).Local().Format("01-02 15:04")
					}
					if n > 1e9 {
						return time.Unix(n, 0).Local().Format("01-02 15:04")
					}
				}
				return formatShortDue(s)
			}
		}
	}
	return ""
}

func parseTimestampMs(vals ...any) int64 {
	for _, v := range vals {
		switch x := v.(type) {
		case float64:
			if x > 1e12 {
				return int64(x)
			}
			if x > 1e9 {
				return int64(x) * 1000
			}
		case int64:
			if x > 1e12 {
				return x
			}
			if x > 1e9 {
				return x * 1000
			}
		case int:
			if int64(x) > 1e12 {
				return int64(x)
			}
			if int64(x) > 1e9 {
				return int64(x) * 1000
			}
		case string:
			s := strings.TrimSpace(x)
			if s == "" {
				continue
			}
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				if n > 1e12 {
					return n
				}
				if n > 1e9 {
					return n * 1000
				}
			}
			if t, ok := parseSourceTime(s); ok {
				return t.UnixMilli()
			}
			if len(s) == 11 && s[2] == '-' && s[5] == ' ' && s[8] == ':' {
				now := time.Now()
				if t, err := time.ParseInLocation("2006-01-02 15:04", fmt.Sprintf("%d-%s", now.Year(), s), time.Local); err == nil {
					if t.After(now.Add(24 * time.Hour)) {
						t = t.AddDate(-1, 0, 0)
					}
					return t.UnixMilli()
				}
			}
		}
	}
	return 0
}
