package codereview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

// CodeupIdentity holds the resolved Yunxiao organization and current user IDs.
type CodeupIdentity struct {
	OrgID    string
	UserID   string
	UserName string
}

// CodeupRepo represents a Yunxiao Codeup repository entry.
type CodeupRepo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	PathWithNS    string `json:"pathWithNamespace"`
	WebURL        string `json:"webUrl,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
}

// CodeupReviewer represents one reviewer entry on a Change Request.
type CodeupReviewer struct {
	ID             string
	Name           string
	Status         string // PASS | NOT_PASS | PENDING | ...
	HasReviewed    bool
	HasCommented   bool
	ReviewOpinion  string
}

// CodeupMR is the normalized representation of a Yunxiao Codeup Change Request (MR).
type CodeupMR struct {
	OrgID        string
	RepoID       string
	RepoName     string
	RepoPath     string
	LocalID      string
	Title        string
	Description  string
	WebURL       string
	State        string // opened | merged | closed
	AuthorID     string
	AuthorName   string
	SourceBranch string
	TargetBranch string
	Reviewers    []CodeupReviewer
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// CodeupPatchSet represents one version (push revision) of an MR.
type CodeupPatchSet struct {
	BizID          string
	VersionNo      int
	RefType        string // MERGE_SOURCE | MERGE_TARGET
	CommitID       string
	ShortID        string
	CreatedAt      time.Time
}

// CodeupComment represents an existing comment on an MR.
type CodeupComment struct {
	BizID     string
	AuthorID  string
	Author    string
	Content   string
	State     string // OPENED | DRAFT
	FilePath  string
	Line      int
	Resolved  bool
	CreatedAt time.Time
}

// CodeupDiffFile holds one changed file's unified diff from Codeup compare.
type CodeupDiffFile struct {
	OldPath     string
	NewPath     string
	NewFile     bool
	DeletedFile bool
	RenamedFile bool
	Diff        string
	AddedLines  int
	DeletedLines int
}

// CodeupCommentCreateReq creates a global or inline comment on an MR.
type CodeupCommentCreateReq struct {
	OrgID             string
	RepoID            string
	LocalID           string
	CommentType       string // GLOBAL_COMMENT | INLINE_COMMENT
	Content           string
	Draft             bool
	PatchSetBizID     string
	FromPatchSetBizID string
	ToPatchSetBizID   string
	FilePath          string
	LineNumber        int
}

// CodeupReviewSubmitReq submits an MR review opinion (PASS / NOT_PASS) and optional comment/drafts.
type CodeupReviewSubmitReq struct {
	OrgID                 string
	RepoID                string
	LocalID               string
	ReviewOpinion         string // PASS | NOT_PASS | ""
	ReviewComment         string
	SubmitDraftCommentIDs []string
}

// LinkedWorkitemContext holds requirement/task metadata resolved from local tasks or Yunxiao Projex
// so reviewers and AI immediately know what business goal or defect an MR solves.
type LinkedWorkitemContext struct {
	TaskID      string
	Serial      string
	WorkitemID  string
	Title       string
	Category    string
	StatusName  string
	Assignee    string
	Description string
	URL         string
}

// WorkitemLookupClient is an optional CodeupClient capability for fetching Yunxiao Projex workitem details
// when an MR references a colleague's workitem (e.g. WTFP-1987) not present in local StarHelm tasks.
type WorkitemLookupClient interface {
	LookupWorkitem(ctx context.Context, cfg domain.AppSettings, orgID, serialOrID string) (LinkedWorkitemContext, bool)
}

// CodeupClient abstracts Yunxiao Codeup MCP operations for clean testability and plugin isolation.
type CodeupClient interface {
	ResolveIdentity(ctx context.Context, cfg domain.AppSettings) (CodeupIdentity, error)
	ListRepositories(ctx context.Context, cfg domain.AppSettings, orgID, search string) ([]CodeupRepo, error)
	ListAssignedOpenMRs(ctx context.Context, cfg domain.AppSettings, orgID, reviewerID string, projectIDs []string) ([]CodeupMR, error)
	GetMRDetail(ctx context.Context, cfg domain.AppSettings, orgID, repoID, localID string) (CodeupMR, error)
	ListPatchSets(ctx context.Context, cfg domain.AppSettings, orgID, repoID, localID string) ([]CodeupPatchSet, error)
	ListComments(ctx context.Context, cfg domain.AppSettings, orgID, repoID, localID string) ([]CodeupComment, error)
	CompareDiff(ctx context.Context, cfg domain.AppSettings, orgID, repoID, fromRef, toRef string) ([]CodeupDiffFile, error)
	CreateComment(ctx context.Context, cfg domain.AppSettings, req CodeupCommentCreateReq) (string, error)
	SubmitReview(ctx context.Context, cfg domain.AppSettings, req CodeupReviewSubmitReq) error
}

const codeupIdentityCacheTTL = 10 * time.Minute

type cachedCodeupIdentity struct {
	ident     CodeupIdentity
	fetchedAt time.Time
}

type cachedWorkitemLookup struct {
	ctx       LinkedWorkitemContext
	found     bool
	fetchedAt time.Time
}

// YunxiaoCodeupClient is the production MCP-backed CodeupClient implementation.
type YunxiaoCodeupClient struct {
	identMu     sync.RWMutex
	identCache  map[string]cachedCodeupIdentity
	wiMu        sync.RWMutex
	wiCache     map[string]cachedWorkitemLookup
	projIDs     []string
	projFetched time.Time
}

func NewYunxiaoCodeupClient() *YunxiaoCodeupClient {
	return &YunxiaoCodeupClient{
		identCache: make(map[string]cachedCodeupIdentity),
		wiCache:    make(map[string]cachedWorkitemLookup),
	}
}

func codeupIdentityCacheKey(cfg domain.AppSettings) string {
	ep := strings.TrimSpace(cfg.YunxiaoEndpoint)
	tokSum := sha256.Sum256([]byte(strings.TrimSpace(cfg.YunxiaoToken)))
	return ep + "\x00" + hex.EncodeToString(tokSum[:]) + "\x00" + strings.TrimSpace(cfg.YunxiaoOrgID)
}

func (c *YunxiaoCodeupClient) ResolveIdentity(ctx context.Context, cfg domain.AppSettings) (CodeupIdentity, error) {
	cacheKey := codeupIdentityCacheKey(cfg)
	c.identMu.RLock()
	if ent, ok := c.identCache[cacheKey]; ok && time.Since(ent.fetchedAt) < codeupIdentityCacheTTL {
		c.identMu.RUnlock()
		return ent.ident, nil
	}
	c.identMu.RUnlock()

	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 12*time.Second)
	if err != nil {
		return CodeupIdentity{}, err
	}
	var id CodeupIdentity
	id.OrgID = strings.TrimSpace(cfg.YunxiaoOrgID)
	if uRaw, uErr := cli.CallTool(ctx, "yunxiao__get_current_user", map[string]any{}); uErr == nil {
		id.UserID = firstJSONString(uRaw, "id", "userId", "accountId", "uid")
		id.UserName = firstJSONString(uRaw, "name", "displayName", "nickName", "username")
		if id.OrgID == "" {
			id.OrgID = firstJSONString(uRaw, "lastOrganization", "organizationId")
		}
	}
	if id.OrgID == "" || id.UserID == "" {
		orgRaw, oErr := cli.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{})
		if oErr != nil && id.OrgID == "" {
			return id, fmt.Errorf("获取云效组织信息失败: %w", oErr)
		}
		if oErr == nil {
			if id.OrgID == "" {
				id.OrgID = firstJSONString(orgRaw, "lastOrganization", "organizationId", "id")
			}
			if id.UserID == "" {
				id.UserID = firstJSONString(orgRaw, "userId", "accountId")
			}
		}
	}
	if id.OrgID == "" {
		return id, errors.New("无法解析云效组织 ID，请检查云效连接配置")
	}
	if id.UserID != "" {
		c.identMu.Lock()
		if c.identCache == nil || len(c.identCache) > 32 {
			c.identCache = make(map[string]cachedCodeupIdentity)
		}
		c.identCache[cacheKey] = cachedCodeupIdentity{
			ident:     id,
			fetchedAt: time.Now(),
		}
		c.identMu.Unlock()
	}
	return id, nil
}

func (c *YunxiaoCodeupClient) ListRepositories(ctx context.Context, cfg domain.AppSettings, orgID, search string) ([]CodeupRepo, error) {
	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 18*time.Second)
	if err != nil {
		return nil, err
	}
	const perPage = 50
	var all []CodeupRepo
	seen := map[string]bool{}
	for page := 1; page <= 4; page++ {
		if ctx.Err() != nil {
			break
		}
		args := map[string]any{
			"organizationId": strings.TrimSpace(orgID),
			"archived":       false,
			"orderBy":        "last_activity_at",
			"sort":           "desc",
			"perPage":        perPage,
			"page":           page,
		}
		if s := strings.TrimSpace(search); s != "" {
			args["search"] = s
		}
		raw, err := cli.CallTool(ctx, "yunxiao__list_repositories", args)
		if err != nil {
			if page == 1 {
				return nil, err
			}
			break
		}
		batch := ParseCodeupRepositories(raw)
		for _, r := range batch {
			k := strings.ToLower(fallbackStr(r.ID, r.PathWithNS))
			if k != "" && seen[k] {
				continue
			}
			if k != "" {
				seen[k] = true
			}
			all = append(all, r)
		}
		if len(batch) < perPage {
			break
		}
	}
	return all, nil
}

func (c *YunxiaoCodeupClient) ListAssignedOpenMRs(ctx context.Context, cfg domain.AppSettings, orgID, reviewerID string, projectIDs []string) ([]CodeupMR, error) {
	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 20*time.Second)
	if err != nil {
		return nil, err
	}
	const perPage = 50
	var all []CodeupMR
	seen := map[string]bool{}
	var encProj string
	if len(projectIDs) > 0 {
		enc := make([]string, 0, len(projectIDs))
		for _, pid := range projectIDs {
			pid = strings.TrimSpace(pid)
			if pid != "" {
				enc = append(enc, encodeCodeupRepoID(pid))
			}
		}
		encProj = strings.Join(enc, ",")
	}
	for page := 1; page <= 4; page++ {
		if ctx.Err() != nil {
			break
		}
		args := map[string]any{
			"organizationId": strings.TrimSpace(orgID),
			"state":          "opened",
			"orderBy":        "updated_at",
			"sort":           "desc",
			"perPage":        perPage,
			"page":           page,
		}
		if strings.TrimSpace(reviewerID) != "" {
			args["reviewerIds"] = strings.TrimSpace(reviewerID)
		}
		if encProj != "" {
			args["projectIds"] = encProj
		}
		raw, err := cli.CallTool(ctx, "yunxiao__list_change_requests", args)
		if err != nil {
			if page == 1 {
				return nil, err
			}
			break
		}
		batch := ParseCodeupMRList(raw, orgID)
		for _, mr := range batch {
			k := strings.ToLower(fallbackStr(mr.RepoID, mr.RepoName)) + "#" + mr.LocalID
			if seen[k] {
				continue
			}
			seen[k] = true
			all = append(all, mr)
		}
		if len(batch) < perPage {
			break
		}
	}
	return all, nil
}

func (c *YunxiaoCodeupClient) GetMRDetail(ctx context.Context, cfg domain.AppSettings, orgID, repoID, localID string) (CodeupMR, error) {
	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 18*time.Second)
	if err != nil {
		return CodeupMR{}, err
	}
	raw, err := cli.CallTool(ctx, "yunxiao__get_change_request", map[string]any{
		"organizationId": strings.TrimSpace(orgID),
		"repositoryId":   encodeCodeupRepoID(repoID),
		"localId":        strings.TrimSpace(localID),
	})
	if err != nil {
		return CodeupMR{}, err
	}
	mr, ok := ParseCodeupMRSingle(raw, orgID)
	if !ok {
		return CodeupMR{}, fmt.Errorf("无法解析 MR #%s 详情", localID)
	}
	if mr.RepoID == "" {
		mr.RepoID = strings.TrimSpace(repoID)
	}
	if mr.LocalID == "" {
		mr.LocalID = strings.TrimSpace(localID)
	}
	return mr, nil
}

func (c *YunxiaoCodeupClient) ListPatchSets(ctx context.Context, cfg domain.AppSettings, orgID, repoID, localID string) ([]CodeupPatchSet, error) {
	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 18*time.Second)
	if err != nil {
		return nil, err
	}
	raw, err := cli.CallTool(ctx, "yunxiao__list_change_request_patch_sets", map[string]any{
		"organizationId": strings.TrimSpace(orgID),
		"repositoryId":   encodeCodeupRepoID(repoID),
		"localId":        strings.TrimSpace(localID),
	})
	if err != nil {
		return nil, err
	}
	return ParseCodeupPatchSets(raw), nil
}

func (c *YunxiaoCodeupClient) ListComments(ctx context.Context, cfg domain.AppSettings, orgID, repoID, localID string) ([]CodeupComment, error) {
	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 18*time.Second)
	if err != nil {
		return nil, err
	}
	type commentQuery struct {
		commentType string
		state       string
	}
	queries := [4]commentQuery{
		{commentType: "GLOBAL_COMMENT", state: "OPENED"},
		{commentType: "GLOBAL_COMMENT", state: "DRAFT"},
		{commentType: "INLINE_COMMENT", state: "OPENED"},
		{commentType: "INLINE_COMMENT", state: "DRAFT"},
	}
	type queryResult struct {
		comments []CodeupComment
		err      error
	}
	var results [4]queryResult
	var wg sync.WaitGroup
	trimOrg := strings.TrimSpace(orgID)
	encRepo := encodeCodeupRepoID(repoID)
	trimLocal := strings.TrimSpace(localID)
	for i, q := range queries {
		wg.Add(1)
		go func(idx int, cq commentQuery) {
			defer wg.Done()
			raw, callErr := cli.CallTool(ctx, "yunxiao__list_change_request_comments", map[string]any{
				"organizationId": trimOrg,
				"repositoryId":   encRepo,
				"localId":        trimLocal,
				"commentType":    cq.commentType,
				"state":          cq.state,
				"resolved":       false,
			})
			if callErr != nil {
				results[idx].err = callErr
				return
			}
			results[idx].comments = ParseCodeupComments(raw)
		}(i, q)
	}
	wg.Wait()

	var all []CodeupComment
	seen := map[string]bool{}
	var firstErr error
	anyOK := false
	for _, r := range results {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			continue
		}
		anyOK = true
		for _, cm := range r.comments {
			key := cm.BizID
			if key == "" {
				key = cm.AuthorID + "|" + cm.FilePath + "|" + strconv.Itoa(cm.Line) + "|" + cm.Content
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			all = append(all, cm)
		}
	}
	if !anyOK && firstErr != nil {
		return nil, firstErr
	}
	return all, nil
}

func (c *YunxiaoCodeupClient) CompareDiff(ctx context.Context, cfg domain.AppSettings, orgID, repoID, fromRef, toRef string) ([]CodeupDiffFile, error) {
	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 25*time.Second)
	if err != nil {
		return nil, err
	}
	raw, err := cli.CallTool(ctx, "yunxiao__compare", map[string]any{
		"organizationId": strings.TrimSpace(orgID),
		"repositoryId":   encodeCodeupRepoID(repoID),
		"from":           strings.TrimSpace(fromRef),
		"to":             strings.TrimSpace(toRef),
		"straight":       "false",
	})
	if err != nil {
		return nil, err
	}
	return ParseCodeupCompareDiffs(raw), nil
}

func (c *YunxiaoCodeupClient) CreateComment(ctx context.Context, cfg domain.AppSettings, req CodeupCommentCreateReq) (string, error) {
	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 20*time.Second)
	if err != nil {
		return "", err
	}
	ct := strings.TrimSpace(req.CommentType)
	if ct == "" {
		ct = "GLOBAL_COMMENT"
	}
	args := map[string]any{
		"organizationId":  strings.TrimSpace(req.OrgID),
		"repositoryId":    encodeCodeupRepoID(req.RepoID),
		"localId":         strings.TrimSpace(req.LocalID),
		"comment_type":    ct,
		"content":         strings.TrimSpace(req.Content),
		"draft":           req.Draft,
		"patchset_biz_id": strings.TrimSpace(req.PatchSetBizID),
	}
	if ct == "INLINE_COMMENT" {
		args["file_path"] = strings.TrimLeft(strings.TrimSpace(req.FilePath), "/")
		args["line_number"] = req.LineNumber
		args["from_patchset_biz_id"] = strings.TrimSpace(req.FromPatchSetBizID)
		args["to_patchset_biz_id"] = strings.TrimSpace(req.ToPatchSetBizID)
	}
	raw, err := cli.CallTool(ctx, "yunxiao__create_change_request_comment", args)
	if err != nil {
		return "", err
	}
	return firstJSONString(raw, "comment_biz_id", "commentBizId", "bizId", "id"), nil
}

func (c *YunxiaoCodeupClient) SubmitReview(ctx context.Context, cfg domain.AppSettings, req CodeupReviewSubmitReq) error {
	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 20*time.Second)
	if err != nil {
		return err
	}
	args := map[string]any{
		"organizationId": strings.TrimSpace(req.OrgID),
		"repositoryId":   encodeCodeupRepoID(req.RepoID),
		"localId":        strings.TrimSpace(req.LocalID),
	}
	if op := strings.ToUpper(strings.TrimSpace(req.ReviewOpinion)); op == "PASS" || op == "NOT_PASS" {
		args["reviewOpinion"] = op
	}
	if cmt := strings.TrimSpace(req.ReviewComment); cmt != "" {
		args["reviewComment"] = cmt
	}
	if len(req.SubmitDraftCommentIDs) > 0 {
		args["submitDraftCommentIds"] = req.SubmitDraftCommentIDs
	}
	_, err = cli.CallTool(ctx, "yunxiao__review_change_request", args)
	return err
}

func encodeCodeupRepoID(repoID string) string {
	s := strings.TrimSpace(repoID)
	if s == "" || !strings.Contains(s, "/") {
		return s
	}
	if strings.Contains(s, "%2F") || strings.Contains(s, "%2f") {
		return s
	}
	return url.PathEscape(s)
}

// --- JSON payload parsing helpers (resilient across Yunxiao API & Magpie MCP envelope shapes) ---

func decodeJSONObjectSlice(raw string, wrapperKeys ...string) []map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var arr []map[string]any
	if json.Unmarshal([]byte(raw), &arr) == nil && len(arr) > 0 {
		return arr
	}
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil || obj == nil {
		return nil
	}
	allKeys := append(append([]string(nil), wrapperKeys...), "result", "data", "items", "list", "records")
	for _, k := range allKeys {
		v, ok := obj[k]
		if !ok || v == nil {
			continue
		}
		if subArr, ok := v.([]any); ok {
			out := make([]map[string]any, 0, len(subArr))
			for _, it := range subArr {
				if m, ok := it.(map[string]any); ok {
					out = append(out, m)
				}
			}
			if len(out) > 0 {
				return out
			}
		}
		if subObj, ok := v.(map[string]any); ok {
			if b, err := json.Marshal(subObj); err == nil {
				if nested := decodeJSONObjectSlice(string(b), wrapperKeys...); len(nested) > 0 {
					return nested
				}
			}
		}
	}
	return nil
}

func decodeSingleJSONObject(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil || obj == nil {
		return nil
	}
	for _, k := range []string{"result", "data", "changeRequest"} {
		if sub, ok := obj[k].(map[string]any); ok && len(sub) > 0 {
			return sub
		}
	}
	return obj
}

func firstJSONString(raw string, keys ...string) string {
	obj := decodeSingleJSONObject(raw)
	if obj == nil {
		return ""
	}
	for _, k := range keys {
		if s := mapStr(obj, k); s != "" {
			return s
		}
	}
	return ""
}

func mapStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			if s := strings.TrimSpace(t); s != "" {
				return s
			}
		case float64:
			if t == float64(int64(t)) {
				return strconv.FormatInt(int64(t), 10)
			}
			return strconv.FormatFloat(t, 'f', -1, 64)
		case json.Number:
			if s := strings.TrimSpace(t.String()); s != "" {
				return s
			}
		case int64:
			return strconv.FormatInt(t, 10)
		case int:
			return strconv.Itoa(t)
		}
	}
	return ""
}

func mapInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case float64:
			return int(t)
		case int:
			return t
		case int64:
			return int(t)
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
				return n
			}
		}
	}
	return 0
}

func mapBool(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		if b, ok := v.(bool); ok {
			return b
		}
		if s, ok := v.(string); ok {
			return strings.EqualFold(strings.TrimSpace(s), "true")
		}
	}
	return false
}

func parseFlexibleTime(v any) time.Time {
	switch t := v.(type) {
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return time.Time{}
		}
		cstLoc := time.FixedZone("CST", 8*3600)
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02T15:04:05.000+08:00",
			"2006-01-02T15:04:05+08:00",
		} {
			if parsed, err := time.Parse(layout, s); err == nil {
				return parsed.UTC()
			}
		}
		if parsed, err := time.ParseInLocation("2006-01-02 15:04:05", s, cstLoc); err == nil {
			return parsed.UTC()
		}
		if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
			if ms > 1e12 {
				return time.UnixMilli(ms).UTC()
			}
			return time.Unix(ms, 0).UTC()
		}
	case float64:
		if t > 1e12 {
			return time.UnixMilli(int64(t)).UTC()
		}
		if t > 1e9 {
			return time.Unix(int64(t), 0).UTC()
		}
	}
	return time.Time{}
}

func ParseCodeupRepositories(raw string) []CodeupRepo {
	objs := decodeJSONObjectSlice(raw, "repositories", "repos")
	out := make([]CodeupRepo, 0, len(objs))
	for _, m := range objs {
		r := CodeupRepo{
			ID:            mapStr(m, "id", "projectId", "repositoryId"),
			Name:          mapStr(m, "name", "path"),
			PathWithNS:    mapStr(m, "pathWithNamespace", "nameWithNamespace", "path_with_namespace"),
			WebURL:        mapStr(m, "webUrl", "web_url", "httpUrlToRepo"),
			DefaultBranch: mapStr(m, "defaultBranch", "default_branch"),
		}
		if r.Name == "" && r.PathWithNS != "" {
			parts := strings.Split(strings.Trim(r.PathWithNS, "/"), "/")
			r.Name = parts[len(parts)-1]
		}
		if r.ID != "" || r.Name != "" {
			out = append(out, r)
		}
	}
	return out
}

func parseMRMap(m map[string]any, defaultOrgID string) (CodeupMR, bool) {
	if m == nil {
		return CodeupMR{}, false
	}
	localID := mapStr(m, "localId", "local_id", "iid")
	title := mapStr(m, "title", "subject")
	if localID == "" && title == "" {
		return CodeupMR{}, false
	}
	mr := CodeupMR{
		OrgID:        defaultOrgID,
		RepoID:       mapStr(m, "projectId", "repositoryId", "targetProjectId", "sourceProjectId"),
		RepoPath:     mapStr(m, "targetProjectPathWithNamespace", "pathWithNamespace", "nameWithNamespace", "targetProjectNameWithNamespace", "projectNameWithNamespace", "sourceProjectPathWithNamespace"),
		LocalID:      localID,
		Title:        title,
		Description:  unwrapCodeupDescription(mapStr(m, "description", "detail")),
		WebURL:       normalizeCodeupMRURL(mapStr(m, "detailUrl", "webUrl", "url", "web_url"), defaultOrgID, mapStr(m, "targetProjectPathWithNamespace", "pathWithNamespace", "nameWithNamespace", "targetProjectNameWithNamespace", "projectNameWithNamespace", "sourceProjectPathWithNamespace"), localID),
		State:        normalizeMRState(mapStr(m, "status", "state")),
		SourceBranch: mapStr(m, "sourceBranch", "source_branch"),
		TargetBranch: mapStr(m, "targetBranch", "target_branch"),
		CreatedAt:    parseFlexibleTime(firstAny(m, "createTime", "createdAt", "created_at")),
		UpdatedAt:    parseFlexibleTime(firstAny(m, "updateTime", "updatedAt", "updated_at")),
	}
	if auth, ok := m["author"].(map[string]any); ok {
		mr.AuthorID = mapStr(auth, "id", "userId", "accountId")
		mr.AuthorName = mapStr(auth, "name", "username", "nickName", "displayName")
	} else {
		mr.AuthorID = mapStr(m, "authorId", "creatorId")
		mr.AuthorName = mapStr(m, "authorName", "creatorName")
	}
	mr.RepoName = deriveRepoShortName(mr.RepoPath, mr.WebURL, mr.RepoID)
	if rawRevs, ok := m["reviewers"].([]any); ok {
		for _, rv := range rawRevs {
			rm, ok := rv.(map[string]any)
			if !ok {
				continue
			}
			rev := CodeupReviewer{
				ID:            mapStr(rm, "id", "userId", "accountId"),
				Name:          mapStr(rm, "name", "username", "nickName", "displayName"),
				Status:        strings.ToUpper(mapStr(rm, "status", "reviewStatus")),
				HasReviewed:   mapBool(rm, "hasReviewed", "has_reviewed"),
				HasCommented:  mapBool(rm, "hasCommented", "has_commented"),
				ReviewOpinion: strings.ToUpper(mapStr(rm, "reviewOpinionStatus", "reviewOpinion", "opinion")),
			}
			if rev.ID != "" || rev.Name != "" {
				mr.Reviewers = append(mr.Reviewers, rev)
			}
		}
	}
	return mr, true
}

func firstAny(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

// unwrapCodeupDescription extracts plain markdown/text when Codeup Web UI wraps description as {"htmlValue":"...","jsonMLValue":[]}.
func unwrapCodeupDescription(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "{") || !strings.Contains(s, "htmlValue") {
		return s
	}
	var obj struct {
		HTMLValue string `json:"htmlValue"`
	}
	if json.Unmarshal([]byte(s), &obj) == nil && strings.TrimSpace(obj.HTMLValue) != "" {
		return strings.TrimSpace(obj.HTMLValue)
	}
	return s
}

func normalizeMRState(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case low == "" ||
		strings.Contains(low, "to_be_merged") ||
		strings.Contains(low, "ready_to_merge") ||
		strings.Contains(low, "can_be_merged") ||
		strings.Contains(low, "under_review") ||
		strings.Contains(low, "under_dev") ||
		strings.Contains(low, "open") ||
		strings.Contains(low, "review") ||
		strings.Contains(low, "reopen") ||
		strings.Contains(low, "accepted"):
		return "opened"
	case strings.Contains(low, "merged"):
		return "merged"
	case strings.Contains(low, "closed") || strings.Contains(low, "cancel") || strings.Contains(low, "declin") || strings.Contains(low, "abandon"):
		return "closed"
	default:
		return low
	}
}

func normalizeCodeupMRURL(rawURL, orgID, repoPath, localID string) string {
	u := strings.TrimSpace(rawURL)
	lid := strings.TrimSpace(localID)
	if u != "" {
		if strings.Contains(u, "/change/") || strings.Contains(u, "/merge_requests/") {
			return u
		}
		if lid != "" {
			return strings.TrimRight(u, "/") + "/change/" + lid
		}
		return u
	}
	org := strings.TrimSpace(orgID)
	rp := strings.Trim(strings.TrimSpace(repoPath), "/")
	if rp != "" && lid != "" {
		if org != "" && !strings.HasPrefix(rp, org+"/") {
			return fmt.Sprintf("https://codeup.aliyun.com/%s/%s/change/%s", org, rp, lid)
		}
		return fmt.Sprintf("https://codeup.aliyun.com/%s/change/%s", rp, lid)
	}
	return ""
}

func deriveRepoShortName(repoPath, webURL, repoID string) string {
	if p := strings.Trim(strings.TrimSpace(repoPath), "/"); p != "" {
		parts := strings.Split(p, "/")
		return strings.TrimSpace(parts[len(parts)-1])
	}
	if u := strings.TrimSpace(webURL); u != "" {
		if parsed, err := url.Parse(u); err == nil {
			segs := strings.Split(strings.Trim(parsed.Path, "/"), "/")
			for i, seg := range segs {
				if (seg == "change" || seg == "merge_requests") && i > 0 {
					return segs[i-1]
				}
			}
		}
	}
	return strings.TrimSpace(repoID)
}

func ParseCodeupMRList(raw, defaultOrgID string) []CodeupMR {
	objs := decodeJSONObjectSlice(raw, "changeRequests", "mergeRequests")
	out := make([]CodeupMR, 0, len(objs))
	for _, m := range objs {
		if mr, ok := parseMRMap(m, defaultOrgID); ok {
			out = append(out, mr)
		}
	}
	return out
}

func ParseCodeupMRSingle(raw, defaultOrgID string) (CodeupMR, bool) {
	return parseMRMap(decodeSingleJSONObject(raw), defaultOrgID)
}

func ParseCodeupPatchSets(raw string) []CodeupPatchSet {
	objs := decodeJSONObjectSlice(raw, "patchSets", "patchsets")
	out := make([]CodeupPatchSet, 0, len(objs))
	for _, m := range objs {
		ps := CodeupPatchSet{
			BizID:     mapStr(m, "patchSetBizId", "patchsetBizId", "patchset_biz_id", "bizId", "id"),
			VersionNo: mapInt(m, "versionNo", "version_no", "version"),
			RefType:   strings.ToUpper(mapStr(m, "relatedMergeItemType", "refType", "type")),
			CommitID:  mapStr(m, "commitId", "commit_id", "commitSha", "sha"),
			ShortID:   mapStr(m, "shortId", "short_id"),
			CreatedAt: parseFlexibleTime(firstAny(m, "createdAt", "createTime", "created_at")),
		}
		if ps.ShortID == "" && len(ps.CommitID) >= 8 {
			ps.ShortID = ps.CommitID[:8]
		}
		if ps.BizID != "" || ps.CommitID != "" {
			out = append(out, ps)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].VersionNo != out[j].VersionNo {
			return out[i].VersionNo < out[j].VersionNo
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

func ParseCodeupComments(raw string) []CodeupComment {
	objs := decodeJSONObjectSlice(raw, "comments")
	out := make([]CodeupComment, 0, len(objs))
	for _, m := range objs {
		cm := CodeupComment{
			BizID:     mapStr(m, "commentBizId", "comment_biz_id", "bizId", "id"),
			Content:   mapStr(m, "content", "body"),
			State:     strings.ToUpper(mapStr(m, "state")),
			FilePath:  mapStr(m, "filePath", "file_path"),
			Line:      mapInt(m, "lineNumber", "line_number", "line"),
			Resolved:  mapBool(m, "resolved"),
			CreatedAt: parseFlexibleTime(firstAny(m, "createTime", "createdAt", "created_at")),
		}
		if auth, ok := m["author"].(map[string]any); ok {
			cm.AuthorID = mapStr(auth, "id", "userId", "accountId", "aliyunPk")
			cm.Author = mapStr(auth, "name", "username", "nickName")
		} else {
			cm.AuthorID = mapStr(m, "authorId", "author_id", "creatorId")
			cm.Author = mapStr(m, "authorName", "author_name")
		}
		if cm.Content != "" || cm.BizID != "" {
			out = append(out, cm)
		}
	}
	return out
}

func ParseCodeupCompareDiffs(raw string) []CodeupDiffFile {
	objs := decodeJSONObjectSlice(raw, "diffs", "files", "changes")
	out := make([]CodeupDiffFile, 0, len(objs))
	for _, m := range objs {
		df := CodeupDiffFile{
			OldPath:     strings.TrimLeft(mapStr(m, "oldPath", "old_path"), "/"),
			NewPath:     strings.TrimLeft(mapStr(m, "newPath", "new_path", "path"), "/"),
			NewFile:     mapBool(m, "newFile", "new_file"),
			DeletedFile: mapBool(m, "deletedFile", "deleted_file"),
			RenamedFile: mapBool(m, "renamedFile", "renamed_file"),
			Diff:        mapStr(m, "diff", "patch"),
		}
		if df.NewPath == "" {
			df.NewPath = df.OldPath
		}
		if df.OldPath == "" {
			df.OldPath = df.NewPath
		}
		if df.Diff != "" {
			add, del := CountUnifiedDiffStats(df.Diff)
			df.AddedLines = add
			df.DeletedLines = del
		}
		if df.NewPath != "" {
			out = append(out, df)
		}
	}
	return out
}

func stripSimpleHTML(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || (!strings.Contains(s, "<") && !strings.Contains(s, "&nbsp;")) {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	inTag := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '<' {
			inTag = true
			if i+2 < len(s) {
				peek := strings.ToLower(s[i+1 : minInt(len(s), i+5)])
				if strings.HasPrefix(peek, "br") || strings.HasPrefix(peek, "/p") || strings.HasPrefix(peek, "/div") || strings.HasPrefix(peek, "/li") {
					out.WriteByte('\n')
				}
			}
			continue
		}
		if ch == '>' {
			inTag = false
			continue
		}
		if !inTag {
			out.WriteByte(ch)
		}
	}
	res := strings.NewReplacer("&nbsp;", " ", "&lt;", "<", "&gt;", ">", "&amp;", "&", "&quot;", `"`, "&#39;", "'").Replace(out.String())
	lines := strings.Split(strings.ReplaceAll(res, "\r\n", "\n"), "\n")
	cleaned := make([]string, 0, len(lines))
	for _, ln := range lines {
		if t := strings.TrimSpace(ln); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	return strings.Join(cleaned, "\n")
}

func parseProjexWorkitemObject(m map[string]any, orgID, fallbackSpaceID string) LinkedWorkitemContext {
	if m == nil {
		return LinkedWorkitemContext{}
	}
	wiID := mapStr(m, "id", "identifier", "workitemId")
	serial := mapStr(m, "serialNumber", "serial_number")
	title := mapStr(m, "subject", "title", "name")
	desc := stripSimpleHTML(unwrapCodeupDescription(mapStr(m, "description", "detail")))
	cat := mapStr(m, "categoryId", "category")
	statusName := mapStr(m, "statusName")
	if stObj, ok := m["status"].(map[string]any); ok && statusName == "" {
		statusName = mapStr(stObj, "name", "displayName")
	}
	assignee := mapStr(m, "assignedToName", "assigneeName")
	if aObj, ok := m["assignedTo"].(map[string]any); ok && assignee == "" {
		assignee = mapStr(aObj, "name", "displayName", "nickName")
	}
	webURL := mapStr(m, "url", "webUrl", "detailUrl")
	if webURL == "" && wiID != "" {
		spaceID := mapStr(m, "spaceId", "projectId")
		if spaceObj, ok := m["space"].(map[string]any); ok && spaceID == "" {
			spaceID = mapStr(spaceObj, "id", "identifier")
		}
		if spaceID == "" {
			spaceID = strings.TrimSpace(fallbackSpaceID)
		}
		if spaceID != "" {
			webURL = fmt.Sprintf("https://devops.aliyun.com/projex/project/%s/workitem/%s", spaceID, wiID)
		}
	}
	return LinkedWorkitemContext{
		Serial:      serial,
		WorkitemID:  wiID,
		Title:       title,
		Category:    cat,
		StatusName:  statusName,
		Assignee:    assignee,
		Description: desc,
		URL:         webURL,
	}
}

// LookupWorkitem fetches Yunxiao Projex workitem metadata by serial number (e.g. WTFP-1987) or workitem ID.
func (c *YunxiaoCodeupClient) LookupWorkitem(ctx context.Context, cfg domain.AppSettings, orgID, serialOrID string) (LinkedWorkitemContext, bool) {
	key := strings.TrimSpace(serialOrID)
	orgID = strings.TrimSpace(orgID)
	if key == "" || orgID == "" {
		return LinkedWorkitemContext{}, false
	}
	cacheKey := strings.ToLower(orgID + "|" + key)
	c.wiMu.RLock()
	if ent, ok := c.wiCache[cacheKey]; ok && time.Since(ent.fetchedAt) < 10*time.Minute {
		c.wiMu.RUnlock()
		return ent.ctx, ent.found
	}
	c.wiMu.RUnlock()

	qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cli, err := sources.NewYunxiaoMCPClientForSettings(cfg, 10*time.Second)
	if err != nil {
		return LinkedWorkitemContext{}, false
	}

	saveCache := func(res LinkedWorkitemContext, ok bool) (LinkedWorkitemContext, bool) {
		c.wiMu.Lock()
		if c.wiCache == nil || len(c.wiCache) > 128 {
			c.wiCache = make(map[string]cachedWorkitemLookup)
		}
		c.wiCache[cacheKey] = cachedWorkitemLookup{ctx: res, found: ok, fetchedAt: time.Now()}
		c.wiMu.Unlock()
		return res, ok
	}

	// 1. Direct get_work_item (works for workitem UUIDs and when Projex accepts serial numbers directly).
	lookupKeys := []string{key}
	if norm := NormalizeWorkitemSerialCandidate(key); norm != "" && !strings.EqualFold(norm, key) {
		lookupKeys = append(lookupKeys, norm)
	}
	for _, lk := range lookupKeys {
		if raw, gErr := cli.CallTool(qCtx, "yunxiao__get_work_item", map[string]any{
			"organizationId": orgID,
			"workItemId":     lk,
		}); gErr == nil {
			if objs := decodeJSONObjectSlice(raw, "workitem", "data", "result"); len(objs) > 0 {
				parsed := parseProjexWorkitemObject(objs[0], orgID, "")
				if parsed.Title != "" {
					if parsed.Serial == "" && workitemSerRe.MatchString(strings.ToUpper(lk)) {
						parsed.Serial = strings.ToUpper(lk)
					}
					return saveCache(parsed, true)
				}
			}
		}
	}

	// 2. For serial numbers (e.g. WTFP-1987), search across configured/known projects with advancedConditions.
	normKey := NormalizeWorkitemSerialCandidate(key)
	if !workitemSerRe.MatchString(strings.ToUpper(normKey)) {
		return saveCache(LinkedWorkitemContext{}, false)
	}
	upperSerial := strings.ToUpper(normKey)

	var spaceIDs []string
	seenSpace := map[string]bool{}
	addSpace := func(rawID string) {
		pid := strings.TrimSpace(rawID)
		if pid == "" || seenSpace[pid] {
			return
		}
		seenSpace[pid] = true
		spaceIDs = append(spaceIDs, pid)
	}
	for _, p := range cfg.IncludedYXProjects {
		addSpace(p)
	}
	c.wiMu.RLock()
	if len(c.projIDs) > 0 && time.Since(c.projFetched) < 10*time.Minute {
		for _, pid := range c.projIDs {
			addSpace(pid)
		}
	}
	c.wiMu.RUnlock()
	if len(spaceIDs) < 2 {
		if rawP, pErr := cli.CallTool(qCtx, "yunxiao__search_projects", map[string]any{
			"organizationId": orgID,
			"perPage":        20,
		}); pErr == nil {
			var fetched []string
			for _, po := range decodeJSONObjectSlice(rawP, "projects", "items", "data", "result") {
				if pid := mapStr(po, "id", "identifier"); pid != "" {
					fetched = append(fetched, pid)
					addSpace(pid)
					if len(spaceIDs) >= 8 {
						break
					}
				}
			}
			if len(fetched) > 0 {
				c.wiMu.Lock()
				c.projIDs = fetched
				c.projFetched = time.Now()
				c.wiMu.Unlock()
			}
		}
	}

	condBytes, _ := json.Marshal(map[string]any{
		"conditionGroups": [][]map[string]any{{
			{
				"fieldIdentifier": "serialNumber",
				"operator":        "CONTAINS",
				"value":           []string{upperSerial},
				"toValue":         nil,
				"className":       "string",
				"format":          "input",
			},
		}},
	})
	for i, spID := range spaceIDs {
		if i >= 8 || qCtx.Err() != nil {
			break
		}
		rawS, sErr := cli.CallTool(qCtx, "yunxiao__search_workitems", map[string]any{
			"organizationId":     orgID,
			"spaceId":            spID,
			"spaceType":          "Project",
			"category":           "Req,Task,Bug",
			"advancedConditions": string(condBytes),
			"includeDetails":     true,
			"perPage":            5,
		})
		if sErr == nil {
			for _, obj := range decodeJSONObjectSlice(rawS, "workitems", "items", "data", "result") {
				parsed := parseProjexWorkitemObject(obj, orgID, spID)
				if strings.EqualFold(strings.TrimSpace(parsed.Serial), upperSerial) && parsed.Title != "" {
					return saveCache(parsed, true)
				}
			}
		}
	}
	return saveCache(LinkedWorkitemContext{}, false)
}
