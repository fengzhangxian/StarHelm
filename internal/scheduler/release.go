package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

var (
	relDirectProdRe   = regexp.MustCompile(`(?i)(?:生产环境.{0,8}(?:已发布|已上线|验收通过|部署完成|更新完成)|已发布(?:到|至)?生产|线上.{0,6}(?:已发布|验收通过|已验证|生效)|hotfix.{0,8}(?:已上线|已发布)|prod.{0,8}(?:deployed|released))`)
	relConfigFileRe   = regexp.MustCompile(`(?i)(?:apollo|application[\w\-]*\.(?:ya?ml|properties)|config[\w\-]*\.(?:ya?ml|json|toml|ini|properties)|\.env(?:\.\w+)?|nginx[\w\-]*\.conf|settings\.ya?ml|values[\w\-]*\.ya?ml)$`)
	relConfigLineRe   = regexp.MustCompile(`(?i)(?:apollo|配置中心|新增配置|修改配置|配置项|环境变量|nginx\s*配置|开关配置|config\s*key)`)
	relMigFileRe      = regexp.MustCompile(`(?i)(?:\.sql$|migrations?[/\\]|flyway|liquibase|schema[\w\-]*\.sql)`)
	relMigLineRe      = regexp.MustCompile(`(?i)(?:执行\s*sql|sql\s*脚本|\b[\w./-]+\.sql\b|数据库变更|建表|加字段|新增字段|索引变更|数据迁移|刷数据|初始化脚本|迁移脚本)`)
	relDepLineRe      = regexp.MustCompile(`(?i)(?:先发|后发|发布顺序|上线顺序|发版顺序|依赖服务|服务依赖|重启.{0,8}服务|前置条件|注意顺序)`)
	relVerifyLineRe   = regexp.MustCompile(`(?i)(?:回归|验收要点|线上验证|发布后检查|验证点|冒烟|实测|单元测试|全部通过)`)
	relConfigAssignRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9_.\-]{1,64})\s*[:=：]\s*[^\s,，;；)）]+`)
	relConfigKeyRe    = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_.\-]{3,64}`)
	relMdLinkRe       = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	relCodeupMRRe     = regexp.MustCompile(`https?://codeup\.aliyun\.com/[^\s)\]]+/([A-Za-z0-9._\-]+)/change/(\d+)`)
	relGitHubPRRe     = regexp.MustCompile(`https?://github\.com/[^/\s)\]]+/([A-Za-z0-9._\-]+)/pull/(\d+)`)
	relGitLabMRRe     = regexp.MustCompile(`https?://[^\s)\]]+/([A-Za-z0-9._\-]+)/-/merge_requests/(\d+)`)
	relFileURIRe      = regexp.MustCompile(`file:///([A-Za-z]:/[^\s)\]"'<>]+|/[^\s)\]"'<>]+)`)
	relMergeCommitRe  = regexp.MustCompile(`(?i)(?:合并提交(?:号)?|merge\s+commit)[^0-9a-f\n]{0,12}([0-9a-f]{7,40})`)
	relBizCommitRe    = regexp.MustCompile(`(?i)(?:业务提交|提交(?:号)?)[^0-9a-f\n]{0,12}([0-9a-f]{7,40})`)
	relMergeBranchRe  = regexp.MustCompile(`(?i)(?:合入|合并(?:到|至)|已合并(?:到|至))\s*[\x60「"']?([A-Za-z0-9._/\-]{2,64})[\x60」"']?`)
	relPipelineRe     = regexp.MustCompile(`流水线\s*[\x60「"']?([A-Za-z0-9._\-]{3,80})[\x60」"']?(?:[^\n#]{0,20}#(\d+))?`)
	relOriginHdrRe    = regexp.MustCompile(`(?m)^###\s*\d+\.\s*\[([^\]]+)\]\s*(.+)$`)
	relOriginURLRe    = regexp.MustCompile(`(?m)(?:原任务链接|链接|URL)[:：]\s*(https?://\S+)`)
	relTicketIDRe     = regexp.MustCompile(`\b([A-Z]{2,10}-\d{1,8})\b`)
	relCustomRules    = []struct {
		Category string
		Re       *regexp.Regexp
	}{
		{Category: "Kafka", Re: regexp.MustCompile(`(?i)(?:(?:新增|创建|修改|调整|变更|扩容|配置|删除)\s*kafka|kafka\s*(?:topic|消费组|分区|变更|配置|新增|扩容)|新增\s*topic|创建\s*topic|topic\s*变更|consumer\s*group|消费组|死信队列|分区扩容)`)},
		{Category: "Elasticsearch", Re: regexp.MustCompile(`(?i)(?:(?:新增|创建|修改|调整|变更|重建|切换)\s*(?:elasticsearch|es)|es\s*(?:索引|mapping|别名|模板|集群)|elasticsearch\s*(?:索引|mapping|别名|模板)|reindex|索引重建|mapping\s*变更)`)},
		{Category: "Redis", Re: regexp.MustCompile(`(?i)(?:清\s*redis|清理\s*redis|刷新\s*redis|redis\s*(?:清|删|刷|配置|集群|迁移|变更|key)|清理缓存|刷新缓存|缓存键)`)},
		{Category: "K8s/网关", Re: regexp.MustCompile(`(?i)(?:(?:修改|新增|更新|调整|变更)\s*(?:k8s|kubernetes|helm|ingress|deployment|configmap)|k8s\s*(?:配置|yaml|ingress|deployment|configmap|变更)|gateway\s*路由|网关路由)`)},
		{Category: "定时任务/MQ", Re: regexp.MustCompile(`(?i)(?:xxl-?job|定时任务\s*(?:新增|修改|变更|调整|配置)|cron\s*变更|(?:新增|修改|变更)\s*(?:rocketmq|rabbitmq|emqx|mqtt)|(?:rocketmq|rabbitmq|emqx|mqtt)\s*(?:topic|队列|规则|变更|配置))`)},
	}
	relNegationRe = regexp.MustCompile(`(?i)(?:无需|不需要|不涉及|未修改|无变更|无新增|未改动|没有改动|不用改|不用执行|无\s*sql|无配置|无数据库|无迁移|无\s*kafka|无\s*es|no\s+config|no\s+sql|no\s+migration)`)
)

// DetectDirectProdHint reports whether a task's output indicates production deployment was already completed in-session.
func DetectDirectProdHint(t domain.Task) bool {
	hay := strings.TrimSpace(t.Summary + "\n" + t.LatestProgress)
	if hay == "" {
		return false
	}
	return relDirectProdRe.MatchString(hay)
}

func isPendingProdRelease(t domain.Task) bool {
	return t.Release != nil && t.Release.Stage == domain.ReleaseStagePendingProd
}

func markReleaseBlockedLocked(cur *domain.Task, reason string) bool {
	if cur == nil || cur.Release == nil || cur.Release.Stage != domain.ReleaseStagePendingProd {
		return false
	}
	if cur.Release.Blocked && cur.Release.BlockedReason == reason {
		return false
	}
	cur.Release.Blocked = true
	cur.Release.BlockedReason = reason
	cur.Release.BlockOverridden = false
	cur.Release.UpdatedAt = time.Now().UTC()
	return true
}

func relRunGit(ctx context.Context, dir string, args ...string) string {
	out, _ := relRunGitStatus(ctx, dir, args...)
	return out
}

func relRunGitStatus(ctx context.Context, dir string, args ...string) (string, bool) {
	if strings.TrimSpace(dir) == "" {
		return "", false
	}
	gCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	out, _, err := runGitHidden(gCtx, dir, "", args...)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

type relGitHeadCacheEntry struct {
	branch           string
	head             string
	ok               bool
	headPath         string
	headMod          time.Time
	refPath          string
	refExists        bool
	refMod           time.Time
	packedRefsPath   string
	packedRefsExists bool
	packedRefsMod    time.Time
	fetchedAt        time.Time
}

const (
	relGitHeadCacheTTL        = 8 * time.Second
	relGitHeadCacheMaxEntries = 256
)

var (
	relGitHeadCacheMu sync.RWMutex
	relGitHeadCache   = map[string]relGitHeadCacheEntry{}
)

func putRelGitHeadCache(cacheKey string, ent relGitHeadCacheEntry) {
	if cacheKey == "" {
		return
	}
	writeNow := ent.fetchedAt
	if writeNow.IsZero() {
		writeNow = time.Now()
		ent.fetchedAt = writeNow
	}
	relGitHeadCacheMu.Lock()
	for k, e := range relGitHeadCache {
		if writeNow.Sub(e.fetchedAt) >= relGitHeadCacheTTL {
			delete(relGitHeadCache, k)
		}
	}
	if _, exists := relGitHeadCache[cacheKey]; !exists {
		for len(relGitHeadCache) >= relGitHeadCacheMaxEntries {
			var oldestKey string
			var oldestAt time.Time
			for k, e := range relGitHeadCache {
				if oldestKey == "" || e.fetchedAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = e.fetchedAt
				}
			}
			if oldestKey == "" {
				break
			}
			delete(relGitHeadCache, oldestKey)
		}
	}
	relGitHeadCache[cacheKey] = ent
	relGitHeadCacheMu.Unlock()
}

func relInvalidateGitHeadCache(dirs ...string) {
	relGitHeadCacheMu.Lock()
	defer relGitHeadCacheMu.Unlock()
	if len(dirs) == 0 {
		clear(relGitHeadCache)
		return
	}
	for _, d := range dirs {
		if c := strings.TrimSpace(d); c != "" {
			delete(relGitHeadCache, strings.ToLower(filepath.Clean(c)))
		}
	}
}

func relResolveGitCommonDir(gitDir string) string {
	commonDir := gitDir
	if rawCommon, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		if rel := strings.TrimSpace(string(rawCommon)); rel != "" {
			if !filepath.IsAbs(rel) {
				rel = filepath.Join(gitDir, filepath.FromSlash(rel))
			}
			commonDir = filepath.Clean(rel)
		}
	}
	return commonDir
}

func relResolveGitHeadAndRefPaths(dir, headPath string) (absHead string, branch string, absRef string, absPackedRefs string, ok bool) {
	p := strings.TrimSpace(headPath)
	if p == "" {
		return "", "", "", "", false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	p = filepath.Clean(p)
	raw, err := os.ReadFile(p)
	if err != nil {
		return p, "", "", "", false
	}
	line := strings.TrimSpace(string(raw))
	if line == "" {
		return p, "", "", "", false
	}
	if strings.HasPrefix(line, "ref:") {
		ref := strings.TrimSpace(strings.TrimPrefix(line, "ref:"))
		if ref != "" {
			gitDir := filepath.Dir(p)
			commonDir := relResolveGitCommonDir(gitDir)
			refBase := commonDir
			if strings.HasPrefix(ref, "refs/worktree/") || strings.HasPrefix(ref, "refs/bisect/") || strings.HasPrefix(ref, "refs/rewritten/") {
				refBase = gitDir
			}
			refFile := filepath.Join(refBase, filepath.FromSlash(ref))
			packedRefs := filepath.Join(commonDir, "packed-refs")
			if strings.HasPrefix(ref, "refs/heads/") {
				return p, strings.TrimPrefix(ref, "refs/heads/"), refFile, packedRefs, true
			}
			return p, ref, refFile, packedRefs, true
		}
	}
	return p, "HEAD", "", "", true
}

func relGitHeadEntryFresh(ent relGitHeadCacheEntry, now time.Time) bool {
	if now.Sub(ent.fetchedAt) >= relGitHeadCacheTTL {
		return false
	}
	if ent.headPath != "" {
		st, err := os.Stat(ent.headPath)
		if err != nil || !st.ModTime().Equal(ent.headMod) {
			return false
		}
	}
	if ent.refPath != "" {
		st, err := os.Stat(ent.refPath)
		if ent.refExists {
			if err != nil || !st.ModTime().Equal(ent.refMod) {
				return false
			}
		} else if err == nil || !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	if ent.packedRefsPath != "" {
		st, err := os.Stat(ent.packedRefsPath)
		if ent.packedRefsExists {
			if err != nil || !st.ModTime().Equal(ent.packedRefsMod) {
				return false
			}
		} else if err == nil || !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func relGitBranchAndHead(ctx context.Context, dir string) (string, string, bool) {
	cleanDir := strings.TrimSpace(dir)
	if cleanDir == "" {
		return "", "", false
	}
	cacheKey := strings.ToLower(filepath.Clean(cleanDir))
	now := time.Now()
	relGitHeadCacheMu.RLock()
	ent, hit := relGitHeadCache[cacheKey]
	relGitHeadCacheMu.RUnlock()
	if hit && relGitHeadEntryFresh(ent, now) {
		return ent.branch, ent.head, ent.ok
	}

	var branch, head, absHead, absRef, absPackedRefs string
	var headMod, refMod, packedRefsMod time.Time
	var refExists, packedRefsExists bool
	var ok bool
	// Single git.exe invocation returning both HEAD file path and 8-char short SHA (zero ref-enumeration overhead).
	if combined, cOK := relRunGitStatus(ctx, cleanDir, "rev-parse", "--git-path", "HEAD", "--short=8", "HEAD"); cOK && combined != "" {
		lines := strings.Split(strings.ReplaceAll(combined, "\r\n", "\n"), "\n")
		if len(lines) >= 2 {
			headPath := strings.TrimSpace(lines[0])
			head = strings.TrimSpace(lines[len(lines)-1])
			if head != "" {
				ok = true
				var brOK bool
				absHead, branch, absRef, absPackedRefs, brOK = relResolveGitHeadAndRefPaths(cleanDir, headPath)
				if !brOK {
					branch, _ = relRunGitStatus(ctx, cleanDir, "rev-parse", "--abbrev-ref", "HEAD")
				}
				if absHead != "" {
					if st, err := os.Stat(absHead); err == nil {
						headMod = st.ModTime()
					}
				}
				if absRef != "" {
					if st, err := os.Stat(absRef); err == nil {
						refExists = true
						refMod = st.ModTime()
					}
				}
				if absPackedRefs != "" {
					if st, err := os.Stat(absPackedRefs); err == nil {
						packedRefsExists = true
						packedRefsMod = st.ModTime()
					}
				}
			}
		}
	}
	if !ok {
		head, ok = relRunGitStatus(ctx, cleanDir, "rev-parse", "--short=8", "HEAD")
		if !ok || head == "" {
			ok = false
		} else {
			branch, _ = relRunGitStatus(ctx, cleanDir, "rev-parse", "--abbrev-ref", "HEAD")
		}
	}

	putRelGitHeadCache(cacheKey, relGitHeadCacheEntry{
		branch:           branch,
		head:             head,
		ok:               ok,
		headPath:         absHead,
		headMod:          headMod,
		refPath:          absRef,
		refExists:        refExists,
		refMod:           refMod,
		packedRefsPath:   absPackedRefs,
		packedRefsExists: packedRefsExists,
		packedRefsMod:    packedRefsMod,
		fetchedAt:        time.Now(),
	})
	return branch, head, ok
}

func relValidStage(st domain.ReleaseStage) bool {
	return st == domain.ReleaseStageNone || st == domain.ReleaseStagePendingProd || st == domain.ReleaseStageReleasedProd
}

func relIsDeployOrVerifyTask(r *domain.ReleaseRecord) bool {
	return r != nil && (len(r.SourceTaskIDs) > 0 || strings.TrimSpace(r.DeployMode) != "")
}

func relNormalizeFilePath(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	s = strings.TrimPrefix(s, "./")
	return s
}

func relDedupeStrings(in []string, maxN int) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
		if maxN > 0 && len(out) >= maxN {
			break
		}
	}
	return out
}

func relCleanMarkdownLine(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Skip Markdown table rows, horizontal rules, and code fences.
	if strings.HasPrefix(s, "|") || strings.HasPrefix(s, "```") || s == "---" || s == "***" {
		return ""
	}
	// Convert [label](url) -> label so local file:/// paths never leak into human-readable items.
	s = relMdLinkRe.ReplaceAllString(s, "$1")
	s = relFileURIRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	s = strings.TrimLeft(s, "-*•▪#0123456789.、)）> ")
	s = strings.TrimSpace(s)
	// Collapse excessive spaces.
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	return strings.TrimSpace(s)
}

func relExtractLinesByPattern(text string, re *regexp.Regexp, maxN int) []string {
	var out []string
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := relCleanMarkdownLine(raw)
		if len([]rune(line)) < 4 || strings.HasSuffix(line, "：") || strings.HasSuffix(line, ":") {
			continue
		}
		if re.MatchString(line) {
			if len([]rune(line)) > 140 {
				line = string([]rune(line)[:140]) + "…"
			}
			out = append(out, line)
		}
	}
	return relDedupeStrings(out, maxN)
}

func relDedupeCustomChanges(in []domain.ReleaseCustomChange, maxN int) []domain.ReleaseCustomChange {
	seen := make(map[string]bool, len(in))
	out := make([]domain.ReleaseCustomChange, 0, len(in))
	for _, item := range in {
		cat := strings.TrimSpace(item.Category)
		det := strings.TrimSpace(item.Detail)
		if det == "" {
			continue
		}
		if cat == "" {
			cat = "其他变更"
		}
		key := strings.ToLower(cat + "|" + det)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, domain.ReleaseCustomChange{Category: cat, Detail: det})
		if maxN > 0 && len(out) >= maxN {
			break
		}
	}
	return out
}

func relIsNegatedLine(line string) bool {
	return relNegationRe.MatchString(line)
}

func relExtractLinesByPatternSafe(text string, re *regexp.Regexp, maxN int, rejectNegation bool) []string {
	var out []string
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := relCleanMarkdownLine(raw)
		if len([]rune(line)) < 4 || strings.HasSuffix(line, "：") || strings.HasSuffix(line, ":") {
			continue
		}
		if rejectNegation && relIsNegatedLine(line) {
			continue
		}
		if re.MatchString(line) {
			if len([]rune(line)) > 140 {
				line = string([]rune(line)[:140]) + "…"
			}
			out = append(out, line)
		}
	}
	return relDedupeStrings(out, maxN)
}

func relExtractCustomChanges(summary string) []domain.ReleaseCustomChange {
	var out []domain.ReleaseCustomChange
	for _, raw := range strings.Split(strings.ReplaceAll(summary, "\r\n", "\n"), "\n") {
		line := relCleanMarkdownLine(raw)
		if len([]rune(line)) < 4 || relIsNegatedLine(line) {
			continue
		}
		for _, rule := range relCustomRules {
			if rule.Re.MatchString(line) {
				det := line
				if len([]rune(det)) > 140 {
					det = string([]rune(det)[:140]) + "…"
				}
				out = append(out, domain.ReleaseCustomChange{Category: rule.Category, Detail: det})
			}
		}
	}
	return relDedupeCustomChanges(out, 16)
}

func relComputeExtractWarnings(t domain.Task, rec domain.ReleaseRecord, usedAI bool) []string {
	if rec.ManualEntry || rec.VerifiedByUser {
		return nil
	}
	var warns []string
	if !usedAI {
		warns = append(warns, "本次由本地规则提炼（未经过 AI 语义核验），建议发版前核对")
	}
	if t.IsCodeTask && len(rec.Repos) == 0 && len(rec.Configs) == 0 && len(rec.Migrations) == 0 && len(rec.CustomChanges) == 0 {
		warns = append(warns, "未识别到具体工程或变更项，请打开上下文核对补充")
	}
	for _, r := range rec.Repos {
		if strings.TrimSpace(r.Name) != "" && strings.TrimSpace(r.Branch) == "" && strings.TrimSpace(r.Commit) == "" && strings.TrimSpace(r.MRID) == "" {
			warns = append(warns, fmt.Sprintf("工程 %s 缺少明确分支、Commit 或 MR 信息，请核实", r.Name))
		}
	}
	// Cross-check non-negated summary mentions against empty fields to catch silent omissions!
	sum := strings.TrimSpace(t.Summary)
	if sum != "" {
		hasNonNegSQL := false
		hasNonNegCfg := false
		for _, raw := range strings.Split(strings.ReplaceAll(sum, "\r\n", "\n"), "\n") {
			ln := relCleanMarkdownLine(raw)
			if ln == "" || relIsNegatedLine(ln) {
				continue
			}
			if relMigLineRe.MatchString(ln) {
				hasNonNegSQL = true
			}
			if relConfigLineRe.MatchString(ln) {
				hasNonNegCfg = true
			}
		}
		if hasNonNegSQL && len(rec.Migrations) == 0 {
			warns = append(warns, "交付总结提及 SQL/数据库相关内容，但清单中未录入，请核对是否遗漏")
		}
		if hasNonNegCfg && len(rec.Configs) == 0 {
			warns = append(warns, "交付总结提及配置变更，但清单中未录入，请核对是否遗漏")
		}
	}
	return relDedupeStrings(warns, 6)
}

func relIsJunkOrBaselineFile(relPath string, baseline *domain.WorkspaceBaseline) bool {
	np := strings.ToLower(relNormalizeFilePath(relPath))
	if np == "" || np == "nul" || np == ".claude" || strings.HasPrefix(np, ".claude/") ||
		np == ".git" || strings.HasPrefix(np, ".git/") || strings.HasPrefix(np, "node_modules/") ||
		strings.HasSuffix(np, "/.ds_store") || np == ".ds_store" || np == "thumbs.db" {
		return true
	}
	if baseline == nil || len(baseline.PreExistingDirty) == 0 {
		return false
	}
	for dirtyKey := range baseline.PreExistingDirty {
		dk := strings.ToLower(relNormalizeFilePath(dirtyKey))
		if dk == "" {
			continue
		}
		if np == dk || strings.HasPrefix(dk, np+"/") || strings.HasPrefix(np, dk+"/") {
			return true
		}
	}
	return false
}

func relFindGitRootForPath(filePath string) (string, string) {
	cleaned := filepath.Clean(strings.TrimSpace(filePath))
	if cleaned == "" {
		return "", ""
	}
	cur := filepath.Dir(cleaned)
	for i := 0; i < 8; i++ {
		if cur == "" || cur == filepath.Dir(cur) {
			break
		}
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			rel, rErr := filepath.Rel(cur, cleaned)
			if rErr == nil {
				return cur, relNormalizeFilePath(rel)
			}
			return cur, filepath.Base(cleaned)
		}
		cur = filepath.Dir(cur)
	}
	return "", ""
}

func relExtractDeliveryFromSummary(summary, workspacePath string, knownRepoDirs map[string]string) ([]domain.ReleaseRepoEntry, []string) {
	if strings.TrimSpace(summary) == "" {
		return nil, nil
	}
	byKey := map[string]*domain.ReleaseRepoEntry{}
	var order []string
	ensure := func(name string) *domain.ReleaseRepoEntry {
		clean := strings.TrimSpace(name)
		if clean == "" {
			return nil
		}
		k := strings.ToLower(clean)
		if cur, ok := byKey[k]; ok {
			return cur
		}
		e := &domain.ReleaseRepoEntry{Name: clean}
		if dir, ok := knownRepoDirs[k]; ok && dir != "" {
			e.Dir = dir
		} else if ws := strings.TrimSpace(workspacePath); ws != "" {
			sib := filepath.Join(filepath.Dir(ws), clean)
			if st, err := os.Stat(filepath.Join(sib, ".git")); err == nil && (st.IsDir() || !st.IsDir()) {
				e.Dir = filepath.Clean(sib)
			}
		}
		byKey[k] = e
		order = append(order, k)
		return e
	}

	// 1. Parse Codeup / GitHub / GitLab MR/PR URLs
	for _, re := range []*regexp.Regexp{relCodeupMRRe, relGitHubPRRe, relGitLabMRRe} {
		for _, m := range re.FindAllStringSubmatch(summary, 8) {
			if len(m) >= 3 {
				e := ensure(m[1])
				if e != nil {
					if e.MRID == "" {
						e.MRID = strings.TrimSpace(m[2])
					}
					if e.MRURL == "" {
						e.MRURL = strings.TrimSpace(m[0])
					}
				}
			}
		}
	}

	// 2. Parse file:/// links pointing to local Git repositories
	for _, m := range relFileURIRe.FindAllStringSubmatch(summary, 24) {
		if len(m) < 2 {
			continue
		}
		rawPath := strings.TrimSpace(m[1])
		root, rel := relFindGitRootForPath(rawPath)
		if root == "" {
			// Fallback: detect repo segment right under parent of workspacePath
			if ws := strings.TrimSpace(workspacePath); ws != "" {
				parentNorm := strings.ToLower(relNormalizeFilePath(filepath.Dir(ws)))
				rawNorm := relNormalizeFilePath(rawPath)
				if parentNorm != "" && strings.HasPrefix(strings.ToLower(rawNorm), parentNorm+"/") {
					rest := rawNorm[len(parentNorm)+1:]
					if slash := strings.IndexByte(rest, '/'); slash > 0 {
						repoName := rest[:slash]
						rel = rest[slash+1:]
						root = filepath.Join(filepath.Dir(ws), repoName)
					}
				}
			}
		}
		if root != "" {
			e := ensure(filepath.Base(root))
			if e != nil {
				if e.Dir == "" {
					e.Dir = filepath.Clean(root)
				}
				if rel != "" {
					e.Files = relDedupeStrings(append(e.Files, rel), 60)
				}
			}
		}
	}

	// 3. Extract merge branch & merge/business commit SHA and attach to summary repo(s)
	var commitSHA string
	if m := relMergeCommitRe.FindStringSubmatch(summary); len(m) >= 2 {
		commitSHA = m[1]
	} else if m := relBizCommitRe.FindStringSubmatch(summary); len(m) >= 2 {
		commitSHA = m[1]
	}
	if len(commitSHA) > 8 {
		commitSHA = commitSHA[:8]
	}
	var mergeBranch string
	if m := relMergeBranchRe.FindStringSubmatch(summary); len(m) >= 2 {
		cand := strings.TrimSpace(m[1])
		if cand != "" && !strings.EqualFold(cand, "PASS") && !strings.EqualFold(cand, "MR") {
			mergeBranch = cand
		}
	}
	if len(order) == 1 {
		e := byKey[order[0]]
		if e.Commit == "" && commitSHA != "" {
			e.Commit = commitSHA
		}
		if e.Branch == "" && mergeBranch != "" {
			e.Branch = mergeBranch
		}
	} else {
		for _, k := range order {
			e := byKey[k]
			if e.Branch == "" && mergeBranch != "" {
				e.Branch = mergeBranch
			}
			if e.Commit == "" && commitSHA != "" && e.MRID != "" {
				e.Commit = commitSHA
			}
		}
	}

	// 4. Extract test pipeline summary lines
	var extraVerifies []string
	for _, m := range relPipelineRe.FindAllStringSubmatch(summary, 4) {
		if len(m) >= 2 {
			lbl := "测试流水线 " + strings.TrimSpace(m[1])
			if len(m) >= 3 && strings.TrimSpace(m[2]) != "" {
				lbl += " #" + strings.TrimSpace(m[2])
			}
			extraVerifies = append(extraVerifies, lbl)
		}
	}

	out := make([]domain.ReleaseRepoEntry, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, relDedupeStrings(extraVerifies, 4)
}

func relIsOpaqueOrInternalID(id string) bool {
	s := strings.TrimSpace(id)
	if s == "" {
		return true
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "tsk_") || strings.HasPrefix(low, "loc_") || strings.HasPrefix(low, "batch_") || strings.HasPrefix(low, "rel_") {
		return true
	}
	// Long pure hex IDs (e.g. Yunxiao 24-char workitem UUIDs like 10daf15a0e8af40aa05c5838c7) are internal machine IDs.
	if len(s) >= 20 {
		allHex := true
		for _, r := range s {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
				allHex = false
				break
			}
		}
		if allHex {
			return true
		}
	}
	return false
}

func relBuildOrigins(t domain.Task, taskByID map[string]domain.Task) []domain.ReleaseOriginRef {
	// Parse "### N. [SourceLabel] Title\n原任务链接：https://..." sections from batch task Description.
	type parsedOrigin struct {
		label string
		title string
		url   string
		extID string
	}
	var parsed []parsedOrigin
	if strings.TrimSpace(t.Description) != "" {
		desc := strings.ReplaceAll(t.Description, "\r\n", "\n")
		locs := relOriginHdrRe.FindAllStringSubmatchIndex(desc, 30)
		for i, loc := range locs {
			lbl := strings.TrimSpace(desc[loc[2]:loc[3]])
			ttl := strings.TrimSpace(desc[loc[4]:loc[5]])
			segEnd := len(desc)
			if i+1 < len(locs) {
				segEnd = locs[i+1][0]
			}
			seg := desc[loc[1]:segEnd]
			urlStr := ""
			if um := relOriginURLRe.FindStringSubmatch(seg); len(um) >= 2 {
				urlStr = strings.TrimSpace(um[1])
			}
			extID := ""
			if tm := relTicketIDRe.FindStringSubmatch(lbl + " " + ttl); len(tm) >= 2 {
				extID = tm[1]
			}
			parsed = append(parsed, parsedOrigin{label: lbl, title: ttl, url: urlStr, extID: extID})
		}
	}

	var origins []domain.ReleaseOriginRef
	if len(t.Subtasks) > 0 {
		for i, sub := range t.Subtasks {
			ref := domain.ReleaseOriginRef{
				TaskID:      sub.TaskID,
				Title:       strings.TrimSpace(sub.Title),
				SourceLabel: strings.TrimSpace(sub.SourceLbl),
				Done:        sub.Done,
			}
			if orig, ok := taskByID[sub.TaskID]; ok {
				ref.Source = string(orig.Source)
				if ref.SourceLabel == "" {
					ref.SourceLabel = strings.TrimSpace(orig.SourceLabel)
				}
				if !relIsOpaqueOrInternalID(orig.ExternalID) {
					ref.ExternalID = strings.TrimSpace(orig.ExternalID)
				}
				ref.SourceURL = strings.TrimSpace(orig.SourceURL)
				ref.Requester = strings.TrimSpace(orig.SourceRequester)
			}
			// Enrich from parsed description block (handles batch tasks where original subtask isn't separate in store).
			for _, po := range parsed {
				if strings.EqualFold(po.title, ref.Title) || (i < len(parsed) && strings.Contains(strings.ToLower(po.title), strings.ToLower(ref.Title))) {
					if ref.SourceURL == "" && po.url != "" {
						ref.SourceURL = po.url
					}
					if ref.ExternalID == "" && po.extID != "" {
						ref.ExternalID = po.extID
					}
					if ref.SourceLabel == "" && po.label != "" {
						ref.SourceLabel = po.label
					}
					break
				}
			}
			if ref.ExternalID == "" {
				if tm := relTicketIDRe.FindStringSubmatch(ref.SourceLabel + " " + ref.Title); len(tm) >= 2 {
					ref.ExternalID = tm[1]
				}
			}
			origins = append(origins, ref)
		}
		return origins
	}

	// Single task origin
	extID := strings.TrimSpace(t.ExternalID)
	if extID == t.ID || relIsOpaqueOrInternalID(extID) {
		extID = ""
		if tm := relTicketIDRe.FindStringSubmatch(t.SourceLabel + " " + t.Title); len(tm) >= 2 {
			extID = tm[1]
		}
	}
	origins = append(origins, domain.ReleaseOriginRef{
		TaskID:      t.ID,
		Title:       strings.TrimSpace(t.Title),
		Source:      string(t.Source),
		SourceLabel: strings.TrimSpace(t.SourceLabel),
		ExternalID:  extID,
		SourceURL:   strings.TrimSpace(t.SourceURL),
		Requester:   strings.TrimSpace(t.SourceRequester),
		Done:        t.Status == domain.StatusDone || t.Status == domain.StatusArchived,
	})
	return origins
}

func relExtractConfigKeys(items []string) []string {
	var keys []string
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		// Skip auto-generated file-change labels so filenames (e.g. application-prod.yml) are not misread as config keys.
		if strings.HasPrefix(trimmed, "配置文件变更：") || strings.HasPrefix(trimmed, "SQL/迁移文件：") {
			continue
		}
		// 1. Prefer explicit key=value / key: value / key：value assignments (handles single-word keys & avoids extracting values!).
		assigns := relConfigAssignRe.FindAllStringSubmatch(trimmed, 8)
		if len(assigns) > 0 {
			for _, sub := range assigns {
				if len(sub) < 2 {
					continue
				}
				k := strings.ToLower(strings.TrimSpace(sub[1]))
				if len(k) < 2 || strings.HasPrefix(k, "http") || k == "apollo" || k == "config" || k == "nginx" {
					continue
				}
				keys = append(keys, k)
			}
			continue
		}
		// 2. Fallback: dotted/underscored identifier tokens when no explicit assignment operator exists.
		for _, m := range relConfigKeyRe.FindAllString(trimmed, 8) {
			k := strings.ToLower(strings.TrimSpace(m))
			if len(k) < 4 || strings.HasPrefix(k, "http") || k == "apollo" || k == "config" {
				continue
			}
			if strings.HasSuffix(k, ".yml") || strings.HasSuffix(k, ".yaml") || strings.HasSuffix(k, ".json") ||
				strings.HasSuffix(k, ".properties") || strings.HasSuffix(k, ".conf") || strings.HasSuffix(k, ".toml") ||
				strings.HasSuffix(k, ".sql") {
				continue
			}
			if strings.ContainsAny(k, "._-") {
				keys = append(keys, k)
			}
		}
	}
	return relDedupeStrings(keys, 20)
}

// buildAutoReleaseManifest extracts structured release metadata from a task's Git workspaces, files, DevOps, and summary.
// If existing != nil, user-edited manual fields are strictly preserved!
func (s *Scheduler) populateReleaseReposCanonicalIDs(ctx context.Context, repos []domain.ReleaseRepoEntry) []domain.ReleaseRepoEntry {
	if len(repos) == 0 || s == nil {
		return repos
	}
	out := make([]domain.ReleaseRepoEntry, len(repos))
	copy(out, repos)
	for i := range out {
		if strings.TrimSpace(out[i].RepoCanonicalID) == "" && strings.TrimSpace(out[i].Dir) != "" {
			if cid := s.detectRepoCanonicalID(ctx, out[i].Dir); cid != "" {
				out[i].RepoCanonicalID = cid
			}
		}
	}
	return out
}

func (s *Scheduler) buildAutoReleaseManifest(ctx context.Context, t domain.Task, existing *domain.ReleaseRecord) domain.ReleaseRecord {
	now := time.Now().UTC()
	var rec domain.ReleaseRecord
	if existing != nil {
		rec = *existing
	}

	// Ensure files are populated if workspace exists and task has no recorded files yet.
	files := append([]domain.FileChange(nil), t.Files...)
	if len(files) == 0 && gitOpsResolveTaskWorkspace(&t) != "" {
		gCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		discovered := s.CollectTaskGitChanges(gCtx, &t)
		cancel()
		if len(discovered) > 0 {
			files = discovered
		}
	}

	// Filter out pre-existing baseline dirty files and junk paths (.claude, NUL, .git)
	// so untouched dirty files in a starting workspace never pollute the release manifest!
	normFiles := make([]string, 0, len(files))
	filesByPrefix := make(map[string][]string)
	for _, f := range files {
		np := relNormalizeFilePath(f.Path)
		if np == "" || relIsJunkOrBaselineFile(np, t.Baseline) {
			continue
		}
		normFiles = append(normFiles, np)
		if idx := strings.IndexByte(np, '/'); idx > 0 {
			pfx := strings.ToLower(np[:idx])
			filesByPrefix[pfx] = append(filesByPrefix[pfx], np)
		}
	}
	normFiles = relDedupeStrings(normFiles, 120)

	// Build known repo dir lookup from settings (helps resolve summary-referenced repos like oona-web).
	knownRepoDirs := map[string]string{}
	if s != nil && s.store != nil {
		if cfg, cErr := s.store.LoadSettings(ctx); cErr == nil {
			for _, re := range cfg.Repos {
				rn := strings.ToLower(strings.TrimSpace(re.Name))
				if rn != "" && strings.TrimSpace(re.Path) != "" {
					knownRepoDirs[rn] = filepath.Clean(strings.TrimSpace(re.Path))
				}
			}
		}
	}

	// Extract authoritative delivery repos / MRs / commits / pipelines from task Summary.
	summaryRepos, pipelineVerifies := relExtractDeliveryFromSummary(t.Summary, gitOpsResolveTaskWorkspace(&t), knownRepoDirs)
	summaryRepoByKey := make(map[string]domain.ReleaseRepoEntry, len(summaryRepos))
	for _, sr := range summaryRepos {
		summaryRepoByKey[strings.ToLower(strings.TrimSpace(sr.Name))] = sr
	}

	// Discover Git repos & capture live branch + short HEAD commit concurrently (bounded to 6 workers)
	// so multi-repo workspaces don't pay N serial git.exe spawns!
	taskRepos := gitOpsDiscoverTaskRepos(ctx, &t)
	type repoHeadInfo struct {
		branch string
		head   string
	}
	repoHeads := make([]repoHeadInfo, len(taskRepos))
	if len(taskRepos) == 1 {
		b, h, _ := relGitBranchAndHead(ctx, taskRepos[0].Dir)
		repoHeads[0] = repoHeadInfo{branch: b, head: h}
	} else if len(taskRepos) > 1 {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 6)
		for i, tr := range taskRepos {
			wg.Add(1)
			go func(idx int, dir string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				b, h, _ := relGitBranchAndHead(ctx, dir)
				repoHeads[idx] = repoHeadInfo{branch: b, head: h}
			}(i, tr.Dir)
		}
		wg.Wait()
	}
	var repos []domain.ReleaseRepoEntry
	seenRepo := map[string]bool{}
	baselineCommitLower := ""
	if t.Baseline != nil {
		baselineCommitLower = strings.ToLower(strings.TrimSpace(t.Baseline.Commit))
	}
	for i, tr := range taskRepos {
		name := strings.TrimSpace(tr.Name)
		if name == "" {
			name = filepath.Base(tr.Dir)
		}
		branch, head := repoHeads[i].branch, repoHeads[i].head
		if branch == "" || branch == "HEAD" {
			branch = strings.TrimSpace(t.BranchName)
		}
		pfxKey := strings.ToLower(strings.TrimSpace(tr.Name))
		var repoFiles []string
		if pfxKey != "" && len(filesByPrefix[pfxKey]) > 0 {
			repoFiles = relDedupeStrings(filesByPrefix[pfxKey], 60)
		} else if len(taskRepos) == 1 && len(normFiles) > 0 {
			repoFiles = normFiles
		}
		// If summary explicitly delivered OTHER repo(s) (e.g. oona-web) AND this starting workspace repo
		// had ZERO non-baseline changed files and an unchanged HEAD commit vs baseline, skip it!
		if len(summaryRepos) > 0 {
			_, mentionedInSummary := summaryRepoByKey[strings.ToLower(name)]
			unchangedHead := baselineCommitLower != "" && head != "" && strings.HasPrefix(baselineCommitLower, strings.ToLower(head))
			if !mentionedInSummary && len(repoFiles) == 0 && (unchangedHead || t.Baseline != nil) {
				continue
			}
		}
		entry := domain.ReleaseRepoEntry{
			Name:          name,
			Dir:           tr.Dir,
			Branch:        branch,
			Commit:        head,
			CurrentBranch: branch,
			CurrentHead:   head,
			Files:         repoFiles,
		}
		if sr, ok := summaryRepoByKey[strings.ToLower(name)]; ok {
			if sr.MRID != "" {
				entry.MRID = sr.MRID
			}
			if sr.MRURL != "" {
				entry.MRURL = sr.MRURL
			}
			if len(sr.Files) > 0 {
				entry.Files = relDedupeStrings(append(entry.Files, sr.Files...), 60)
			}
			if sr.Branch != "" && entry.Branch == "" {
				entry.Branch = sr.Branch
			}
			if sr.Commit != "" && entry.Commit == "" {
				entry.Commit = sr.Commit
			}
		}
		if t.DevOps != nil {
			if t.DevOps.RepoName == "" || strings.EqualFold(t.DevOps.RepoName, name) || len(taskRepos) == 1 {
				if entry.MRID == "" {
					entry.MRID = strings.TrimSpace(t.DevOps.MRID)
				}
				if entry.MRURL == "" {
					entry.MRURL = strings.TrimSpace(t.DevOps.MRURL)
				}
			}
		}
		key := strings.ToLower(name)
		if !seenRepo[key] {
			seenRepo[key] = true
			repos = append(repos, entry)
		}
	}
	// Add summary-delivered repos that were not in the task's initial workspace (e.g. oona-web worked in a temp worktree).
	for _, sr := range summaryRepos {
		key := strings.ToLower(strings.TrimSpace(sr.Name))
		if key == "" || seenRepo[key] {
			continue
		}
		seenRepo[key] = true
		if sr.Dir != "" {
			if liveBr, liveHd, ok := relGitBranchAndHead(ctx, sr.Dir); ok {
				sr.CurrentBranch = liveBr
				sr.CurrentHead = liveHd
				if sr.Branch == "" {
					sr.Branch = liveBr
				}
				if sr.Commit == "" {
					sr.Commit = liveHd
				}
			}
		}
		repos = append(repos, sr)
		if len(sr.Files) > 0 {
			normFiles = relDedupeStrings(append(normFiles, sr.Files...), 120)
		}
	}
	// Fallback single repo entry when task has repo label / DevOps info without local .git access.
	if len(repos) == 0 {
		fallbackName := strings.TrimSpace(t.RepoLabel)
		if fallbackName == "" && t.DevOps != nil {
			fallbackName = strings.TrimSpace(t.DevOps.RepoName)
		}
		if fallbackName == "" && strings.TrimSpace(t.RepoPath) != "" {
			fallbackName = filepath.Base(strings.TrimSpace(t.RepoPath))
		}
		if fallbackName != "" || strings.TrimSpace(t.BranchName) != "" {
			if fallbackName == "" {
				fallbackName = "默认仓库"
			}
			entry := domain.ReleaseRepoEntry{
				Name:   fallbackName,
				Dir:    strings.TrimSpace(t.RepoPath),
				Branch: strings.TrimSpace(t.BranchName),
				Files:  normFiles,
			}
			if t.DevOps != nil {
				entry.MRID = strings.TrimSpace(t.DevOps.MRID)
				entry.MRURL = strings.TrimSpace(t.DevOps.MRURL)
				if entry.Branch == "" {
					entry.Branch = strings.TrimSpace(t.DevOps.Branch)
				}
			}
			repos = append(repos, entry)
		}
	}

	// Auto-extract configs, migrations, custom infra changes, dependencies, and verify points
	// strictly from execution Summary + non-baseline changed files (never from prompt/description!).
	summaryText := strings.TrimSpace(t.Summary)
	var autoConfigs []string
	var autoMigs []string
	for _, f := range normFiles {
		if relConfigFileRe.MatchString(f) {
			autoConfigs = append(autoConfigs, "配置文件变更："+f)
		}
		if relMigFileRe.MatchString(f) {
			autoMigs = append(autoMigs, "SQL/迁移文件："+f)
		}
	}
	autoConfigs = relDedupeStrings(append(autoConfigs, relExtractLinesByPatternSafe(summaryText, relConfigLineRe, 6, true)...), 10)
	autoMigs = relDedupeStrings(append(autoMigs, relExtractLinesByPatternSafe(summaryText, relMigLineRe, 6, true)...), 10)
	autoCustom := relExtractCustomChanges(summaryText)
	autoDeps := relExtractLinesByPatternSafe(summaryText, relDepLineRe, 5, true)
	autoVerify := relDedupeStrings(append(pipelineVerifies, relExtractLinesByPattern(summaryText, relVerifyLineRe, 5)...), 6)
	if len(autoVerify) == 0 && summaryText != "" {
		firstLine := relCleanMarkdownLine(strings.Split(strings.ReplaceAll(summaryText, "\r\n", "\n"), "\n")[0])
		if len([]rune(firstLine)) > 120 {
			firstLine = string([]rune(firstLine)[:120]) + "…"
		}
		if firstLine != "" {
			autoVerify = append(autoVerify, firstLine)
		}
	}

	// Merge fresh auto-detected repos/files while strictly preserving user-edited manual entries!
	if len(repos) > 0 {
		if rec.UserEdited && len(rec.Repos) > 0 {
			// Strictly preserve user-edited Branch/Commit/MR/Files; only refresh live CurrentBranch/CurrentHead or fill blank fields.
			byName := make(map[string]domain.ReleaseRepoEntry, len(repos))
			for _, r := range repos {
				byName[strings.ToLower(strings.TrimSpace(r.Name))] = r
			}
			merged := make([]domain.ReleaseRepoEntry, 0, len(rec.Repos))
			for _, old := range rec.Repos {
				k := strings.ToLower(strings.TrimSpace(old.Name))
				if fresh, ok := byName[k]; ok {
					if fresh.CurrentBranch != "" {
						old.CurrentBranch = fresh.CurrentBranch
					}
					if fresh.CurrentHead != "" {
						old.CurrentHead = fresh.CurrentHead
					}
					if old.Branch == "" && fresh.Branch != "" {
						old.Branch = fresh.Branch
					}
					if old.Commit == "" && fresh.Commit != "" {
						old.Commit = fresh.Commit
					}
					if old.MRID == "" && fresh.MRID != "" {
						old.MRID = fresh.MRID
					}
					if old.MRURL == "" && fresh.MRURL != "" {
						old.MRURL = fresh.MRURL
					}
					if len(old.Files) == 0 && len(fresh.Files) > 0 {
						old.Files = fresh.Files
					}
					if old.Dir == "" && fresh.Dir != "" {
						old.Dir = fresh.Dir
					}
					if old.RepoCanonicalID == "" && fresh.RepoCanonicalID != "" {
						old.RepoCanonicalID = fresh.RepoCanonicalID
					}
				}
				merged = append(merged, old)
			}
			rec.Repos = merged
		} else {
			rec.Repos = repos
		}
	}
	rec.Repos = s.populateReleaseReposCanonicalIDs(ctx, rec.Repos)
	if len(normFiles) > 0 && (!rec.UserEdited || len(rec.Files) == 0) {
		rec.Files = relDedupeStrings(append(rec.Files, normFiles...), 120)
	}
	if !rec.UserEdited {
		rec.Configs = relDedupeStrings(append(rec.Configs, autoConfigs...), 24)
		rec.Migrations = relDedupeStrings(append(rec.Migrations, autoMigs...), 24)
		rec.CustomChanges = relDedupeCustomChanges(append(rec.CustomChanges, autoCustom...), 20)
		rec.Dependencies = relDedupeStrings(append(rec.Dependencies, autoDeps...), 16)
		rec.VerifyPoints = relDedupeStrings(append(rec.VerifyPoints, autoVerify...), 16)
		if rec.ExtractSource == "" {
			rec.ExtractSource = "rules"
		}
		rec.ExtractWarnings = relComputeExtractWarnings(t, rec, strings.HasPrefix(rec.ExtractSource, "ai:"))
	} else if len(rec.VerifyPoints) == 0 && len(autoVerify) > 0 {
		rec.VerifyPoints = relDedupeStrings(autoVerify, 16)
	}
	rec.UpdatedAt = now
	return rec
}

func buildReleaseExtractPrompt(t domain.Task, base domain.ReleaseRecord) string {
	var sb strings.Builder
	sb.WriteString("请从以下任务的交付记录与真实 Git 证据中，精准提炼「生产发布清单」。\n\n")
	sb.WriteString("【任务标题】" + strings.TrimSpace(t.Title) + "\n")
	if t.SourceLabel != "" {
		sb.WriteString("【任务来源】" + strings.TrimSpace(t.SourceLabel) + "\n")
	}
	if desc := strings.TrimSpace(t.Description); desc != "" {
		if len([]rune(desc)) > 900 {
			desc = string([]rune(desc)[:900]) + "…"
		}
		sb.WriteString("【原始需求背景（仅作理解意图，切勿把未做的需求当成已变更项）】\n" + desc + "\n\n")
	}
	if len(base.Repos) > 0 {
		sb.WriteString("【已探测到的工程候选】\n")
		for _, r := range base.Repos {
			sb.WriteString(fmt.Sprintf("- 工程:%s 分支:%s Commit:%s MR:%s %s 文件数:%d\n", r.Name, r.Branch, r.Commit, r.MRID, r.MRURL, len(r.Files)))
		}
		sb.WriteString("\n")
	}
	if len(base.Files) > 0 {
		maxF := len(base.Files)
		if maxF > 30 {
			maxF = 30
		}
		sb.WriteString("【真实非基线改动文件】" + strings.Join(base.Files[:maxF], ", ") + "\n\n")
	}
	sum := strings.TrimSpace(t.Summary)
	if len([]rune(sum)) > 6000 {
		sum = string([]rune(sum)[:6000]) + "\n…"
	}
	sb.WriteString("【完整交付与验收总结（核心依据）】\n" + sum + "\n\n")
	sb.WriteString(`请严格遵守以下防错铁律：
1. 只提取本次「实际已完成且生产发布时必须交付/执行」的变更。
2. 明确写着「无需/不涉及/未修改/未改动」或仅仅是代码类名（如修复 KafkaConsumer 空指针、RedisTemplate 异常）的，绝不能提取为配置/SQL/中间件变更。
3. 绝不编造输入中不存在的工程名、分支、Commit 号、MR 链接、配置或脚本。如果任务从某个无关目录启动但实际改的是另一个工程，只保留真正有改动的工程。
4. 除了代码工程、配置中心(configs)、SQL迁移(migrations)，任何其他基础设施/中间件/运维变更（Kafka、Elasticsearch、Redis、K8s、Nginx、定时任务、MQ、第三方回调、权限/证书等）都准确归入 customChanges，category 用简短准确的中文或技术名。
5. 如果有缺失信息或不确定是否需要生产执行的内容，务必写入 uncertainties 数组明确提醒人工核对。

只输出严格合法的 JSON 对象（不要 markdown 代码块）：
{
  "repos": [{"name": "工程名", "branch": "目标分支", "commit": "短SHA", "mrId": "数字ID", "mrUrl": "完整链接"}],
  "configs": ["配置项变更描述（无则空数组）"],
  "migrations": ["SQL或数据迁移脚本（无则空数组）"],
  "customChanges": [{"category": "Kafka", "detail": "具体变更（无则空数组）"}],
  "dependencies": ["明确的发布先后顺序或服务重启依赖（无则空数组）"],
  "verifyPoints": ["简洁清晰的线上回归验证要点（3-5条，不含原始Markdown符号或本地file:///路径）"],
  "uncertainties": ["需要人工确认的缺口或风险点（无则空数组）"]
}`)
	return sb.String()
}

func mergeAIExtractedManifest(t domain.Task, base domain.ReleaseRecord, raw, engine string) (domain.ReleaseRecord, bool) {
	cleaned := strings.TrimSpace(raw)
	if idx := strings.IndexByte(cleaned, '{'); idx >= 0 {
		cleaned = cleaned[idx:]
	}
	if idx := strings.LastIndexByte(cleaned, '}'); idx >= 0 {
		cleaned = cleaned[:idx+1]
	}
	var parsed struct {
		Repos []struct {
			Name   string `json:"name"`
			Branch string `json:"branch"`
			Commit string `json:"commit"`
			MRID   string `json:"mrId"`
			MRURL  string `json:"mrUrl"`
		} `json:"repos"`
		Configs       []string                     `json:"configs"`
		Migrations    []string                     `json:"migrations"`
		CustomChanges []domain.ReleaseCustomChange `json:"customChanges"`
		Dependencies  []string                     `json:"dependencies"`
		VerifyPoints  []string                     `json:"verifyPoints"`
		Uncertainties []string                     `json:"uncertainties"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return base, false
	}

	next := base
	baseRepoByKey := make(map[string]domain.ReleaseRepoEntry, len(base.Repos))
	for _, r := range base.Repos {
		baseRepoByKey[strings.ToLower(strings.TrimSpace(r.Name))] = r
	}
	if len(parsed.Repos) > 0 {
		var mergedRepos []domain.ReleaseRepoEntry
		seen := map[string]bool{}
		for _, pr := range parsed.Repos {
			name := strings.TrimSpace(pr.Name)
			if name == "" {
				continue
			}
			k := strings.ToLower(name)
			if seen[k] {
				continue
			}
			seen[k] = true
			entry := domain.ReleaseRepoEntry{
				Name:   name,
				Branch: strings.TrimSpace(pr.Branch),
				Commit: strings.TrimSpace(pr.Commit),
				MRID:   strings.TrimPrefix(strings.TrimSpace(pr.MRID), "#"),
				MRURL:  strings.TrimSpace(pr.MRURL),
			}
			if len(entry.Commit) > 8 {
				entry.Commit = entry.Commit[:8]
			}
			if old, ok := baseRepoByKey[k]; ok {
				entry.Dir = old.Dir
				entry.RepoCanonicalID = old.RepoCanonicalID
				entry.Files = old.Files
				entry.CurrentBranch = old.CurrentBranch
				entry.CurrentHead = old.CurrentHead
				if entry.Branch == "" {
					entry.Branch = old.Branch
				}
				if entry.Commit == "" {
					entry.Commit = old.Commit
				}
				if entry.MRID == "" {
					entry.MRID = old.MRID
				}
				if entry.MRURL == "" {
					entry.MRURL = old.MRURL
				}
			}
			mergedRepos = append(mergedRepos, entry)
		}
		if len(mergedRepos) > 0 {
			next.Repos = mergedRepos
		}
	}

	cleanList := func(in []string, maxN int) []string {
		var out []string
		for _, item := range in {
			c := relCleanMarkdownLine(item)
			if c != "" {
				out = append(out, c)
			}
		}
		return relDedupeStrings(out, maxN)
	}
	next.Configs = cleanList(parsed.Configs, 24)
	next.Migrations = cleanList(parsed.Migrations, 24)
	var cleanCC []domain.ReleaseCustomChange
	for _, cc := range parsed.CustomChanges {
		det := relCleanMarkdownLine(cc.Detail)
		if det != "" {
			cleanCC = append(cleanCC, domain.ReleaseCustomChange{Category: strings.TrimSpace(cc.Category), Detail: det})
		}
	}
	next.CustomChanges = relDedupeCustomChanges(cleanCC, 20)
	next.Dependencies = cleanList(parsed.Dependencies, 16)
	next.VerifyPoints = cleanList(parsed.VerifyPoints, 16)
	if len(next.VerifyPoints) == 0 {
		next.VerifyPoints = base.VerifyPoints
	}
	next.ExtractSource = "ai:" + strings.TrimSpace(engine)
	next.Refining = false
	warns := relComputeExtractWarnings(t, next, true)
	warns = append(warns, cleanList(parsed.Uncertainties, 6)...)
	next.ExtractWarnings = relDedupeStrings(warns, 8)
	next.UpdatedAt = time.Now().UTC()
	return next, true
}

func (s *Scheduler) extractReleaseManifestWithAI(ctx context.Context, t domain.Task, base domain.ReleaseRecord, timeout time.Duration, enginePref string, forceAI bool, strictEngine bool) (domain.ReleaseRecord, error) {
	if s == nil || s.store == nil {
		if forceAI {
			return base, errors.New("调度器未初始化，无法执行 AI 提炼")
		}
		return base, nil
	}
	hasContext := strings.TrimSpace(t.Summary) != "" || strings.TrimSpace(t.Description) != "" || len(base.Repos) > 0 || len(base.Files) > 0 || len(t.Subtasks) > 0
	if !hasContext {
		if forceAI {
			return base, errors.New("该任务缺少交付总结与需求上下文，无法进行 AI 提炼")
		}
		return base, nil
	}
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		if forceAI {
			return base, fmt.Errorf("读取配置失败：%w", err)
		}
		return base, nil
	}
	stations := s.intelSnapshotStations()
	if !intelHasReadyAI(cfg, stations) {
		if forceAI {
			return base, errors.New("当前没有可用的 AI 引擎，请先配置云端 AI 或确保本地 AI CLI 已就绪")
		}
		return base, nil
	}
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	pref := strings.TrimSpace(enginePref)
	pinnedEngine := pref != "" && !strings.EqualFold(pref, "auto")
	strict := pinnedEngine && strictEngine
	if !pinnedEngine {
		pref = intelPreferredEngine(cfg)
	}
	totalBudget := timeout + 6*time.Second
	if !strict {
		totalBudget = timeout*2 + 8*time.Second
	}
	aiCtx, cancel := context.WithTimeout(ctx, totalBudget)
	defer cancel()
	raw, engine, aiErr := sources.RunUnifiedHelperAI(aiCtx, cfg, stations, sources.HelperAIOptions{
		PreferredEngine:  pref,
		StrictEngine:     strict,
		SystemPrompt:     "你是严谨的发布工程专家。请严格依据交付总结与 Git 事实提炼准确、零幻觉的生产发布清单，只输出合法 JSON 对象。",
		UserPrompt:       buildReleaseExtractPrompt(t, base),
		Temperature:      0.1,
		Timeout:          timeout,
		BackgroundBudget: false,
	})
	if aiErr != nil || strings.TrimSpace(raw) == "" {
		errTxt := "AI 调用未返回有效内容"
		if aiErr != nil {
			errTxt = strings.TrimSpace(aiErr.Error())
		}
		if forceAI {
			return base, fmt.Errorf("强制 AI 提炼失败：%s", errTxt)
		}
		shortErr := errTxt
		if len([]rune(shortErr)) > 80 {
			shortErr = string([]rune(shortErr)[:80]) + "…"
		}
		base.ExtractWarnings = relDedupeStrings(append([]string{"AI 提炼失败（" + shortErr + "），已回退本地规则提炼，建议人工核对"}, base.ExtractWarnings...), 6)
		return base, nil
	}
	if merged, ok := mergeAIExtractedManifest(t, base, raw, engine); ok {
		merged.Repos = s.populateReleaseReposCanonicalIDs(ctx, merged.Repos)
		return merged, nil
	}
	if forceAI {
		return base, fmt.Errorf("AI（%s）返回的内容不是有效 JSON，已中止覆盖（强制 AI 模式）", strings.TrimSpace(engine))
	}
	base.ExtractWarnings = relDedupeStrings(append([]string{"AI 返回格式非有效 JSON，已回退本地规则提炼，建议人工核对"}, base.ExtractWarnings...), 6)
	return base, nil
}

func (s *Scheduler) canRunHelperAI(ctx context.Context) bool {
	if s == nil || s.store == nil {
		return false
	}
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return false
	}
	return intelHasReadyAI(cfg, s.intelSnapshotStations())
}

func (s *Scheduler) clearReleaseRefining(taskID string) {
	if s == nil || s.store == nil {
		return
	}
	cCtx, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cCancel()
	mutated := false
	_, _ = s.store.UpdateTask(cCtx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Release == nil || !cur.Release.Refining {
			return false, nil
		}
		cur.Release.Refining = false
		cur.UpdatedAt = time.Now().UTC()
		mutated = true
		return true, nil
	})
	if mutated {
		s.emit("state:changed", nil)
	}
}

// acquireReleaseRefineLease attempts to acquire the cross-host release refinement lease.
// Returns (releaseFn, acquired). When multi-host sync coordination is inactive, returns (nil, true).
func (s *Scheduler) acquireReleaseRefineLease(ctx context.Context, t domain.Task) (func(), bool) {
	coord := s.activeSyncCoord()
	if coord == nil {
		return nil, true
	}
	leaseName := "release_run:stage:" + store.ComputeTaskSyncKey(t)
	tok, won, lErr := coord.AcquireLease(ctx, leaseName, t.ID, 60*time.Second)
	if !won || lErr != nil {
		return nil, false
	}
	if tok == nil {
		return nil, true
	}
	return func() {
		rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer rCancel()
		_ = coord.ReleaseLease(rCtx, tok)
	}, true
}

func preserveReleaseMetadata(dst, cur *domain.ReleaseRecord) {
	if dst == nil || cur == nil {
		return
	}
	dst.Stage = cur.Stage
	dst.Batch = cur.Batch
	dst.Notes = cur.Notes
	dst.DirectProd = cur.DirectProd
	dst.ManualEntry = cur.ManualEntry
	dst.Collaborative = cur.Collaborative
	dst.Contributor = cur.Contributor
	dst.CollabCandidateID = cur.CollabCandidateID
	dst.DeployMode = cur.DeployMode
	dst.SourceTaskIDs = cur.SourceTaskIDs
	dst.Blocked = cur.Blocked
	dst.BlockedReason = cur.BlockedReason
	dst.BlockOverridden = cur.BlockOverridden
	dst.StagedAt = cur.StagedAt
	dst.ReleasedAt = cur.ReleasedAt
	dst.ReleaseTag = cur.ReleaseTag
}

func (s *Scheduler) refineReleaseManifestAsync(taskID string) {
	cleared := false
	defer func() {
		if !cleared {
			s.clearReleaseRefining(taskID)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil || t.Release == nil || t.Release.UserEdited || t.Release.ManualEntry {
		return
	}
	base := *t.Release
	refined, _ := s.extractReleaseManifestWithAI(ctx, *t, base, 40*time.Second, "", false, false)
	refined.Refining = false
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer saveCancel()
	mutated := false
	_, uErr := s.store.UpdateTask(saveCtx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Release == nil || cur.Release.UserEdited {
			if cur.Release != nil && cur.Release.Refining {
				cur.Release.Refining = false
				cur.UpdatedAt = time.Now().UTC()
				mutated = true
				return true, nil
			}
			return false, nil
		}
		preserveReleaseMetadata(&refined, cur.Release)
		copyRec := refined
		cur.Release = &copyRec
		cur.UpdatedAt = time.Now().UTC()
		mutated = true
		return true, nil
	})
	if uErr == nil {
		cleared = true
	}
	if mutated {
		s.emit("state:changed", nil)
	}
}

// StageTaskRelease attaches or updates a task's production release stage (used right after ReviewAccept or manually).
func (s *Scheduler) StageTaskRelease(ctx context.Context, taskID string, stage domain.ReleaseStage, batch, notes string, directProd bool) (*domain.ReleaseRecord, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return nil, errors.New("taskId 不能为空")
	}
	if !relValidStage(stage) {
		return nil, fmt.Errorf("无效的发布阶段：%q（仅支持 pending_prod、released_prod 或空字符串）", stage)
	}
	t, err := s.store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, errors.New("任务不存在")
	}
	if stage == domain.ReleaseStageNone {
		// Synthetic manual/adopted collab release entries (`rel_*`) have no standalone task identity outside Release Center:
		// delete them cleanly instead of leaving ghost "待发生产" tasks in History.
		if t.Release != nil && t.Release.ManualEntry && strings.HasPrefix(t.ID, "rel_") {
			if del, dErr := s.deleteTaskCore(ctx, id); dErr == nil && del != nil {
				s.cleanupReferencesAfterDelete(ctx, []*domain.Task{del})
				s.refreshTrayBadge(ctx)
				s.emit("state:changed", nil)
			}
			return nil, nil
		}
		mutated := false
		_, err = s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
			if cur.Release == nil || relIsDeployOrVerifyTask(cur.Release) {
				return false, nil
			}
			cur.Release = nil
			cur.UpdatedAt = time.Now().UTC()
			mutated = true
			return true, nil
		})
		if err != nil {
			return nil, err
		}
		if mutated {
			s.emit("state:changed", nil)
		}
		return nil, nil
	}
	if relIsDeployOrVerifyTask(t.Release) {
		return nil, errors.New("发版/核对任务本身不能加入待发生产清单，请直接勾选其关联的源待发任务")
	}

	// Only run Git discovery / auto-extraction when the task has no manifest yet, was blocked/reworked, or has no repos yet.
	var extracted *domain.ReleaseRecord
	if t.Release == nil || t.Release.Blocked || (!t.Release.UserEdited && len(t.Release.Repos) == 0) {
		b := s.buildAutoReleaseManifest(ctx, *t, t.Release)
		extracted = &b
	}
	preCanonicalByDir := map[string]string{}
	if t.Release != nil {
		for _, r := range t.Release.Repos {
			if strings.TrimSpace(r.RepoCanonicalID) == "" && strings.TrimSpace(r.Dir) != "" {
				if cid := s.detectRepoCanonicalID(ctx, r.Dir); cid != "" {
					preCanonicalByDir[strings.ToLower(filepath.Clean(strings.TrimSpace(r.Dir)))] = cid
				}
			}
		}
	}

	now := time.Now().UTC()
	var saved domain.ReleaseRecord
	_, err = s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
		if relIsDeployOrVerifyTask(cur.Release) {
			return false, errors.New("发版/核对任务本身不能加入待发生产清单")
		}
		var next domain.ReleaseRecord
		if cur.Release != nil && extracted == nil {
			next = *cur.Release
		} else if extracted != nil {
			next = *extracted
			if cur.Release != nil && cur.Release.UserEdited && !next.UserEdited {
				next = *cur.Release
			}
		}
		next.Stage = stage
		next.Blocked = false
		next.BlockedReason = ""
		if strings.TrimSpace(batch) != "" {
			next.Batch = strings.TrimSpace(batch)
		}
		if strings.TrimSpace(notes) != "" {
			nTrim := strings.TrimSpace(notes)
			if strings.TrimSpace(next.Notes) == "" {
				next.Notes = nTrim
			} else if !strings.Contains(next.Notes, nTrim) {
				next.Notes = strings.TrimSpace(next.Notes) + "\n" + nTrim
			}
		}
		if stage == domain.ReleaseStagePendingProd {
			if next.StagedAt == nil {
				next.StagedAt = &now
			}
			next.ReleasedAt = nil
			next.DirectProd = false
			if next.ManualEntry {
				cur.Phase = "待发生产"
			}
		} else if stage == domain.ReleaseStageReleasedProd {
			next.ReleasedAt = &now
			next.DirectProd = directProd || next.DirectProd
			if next.StagedAt == nil {
				next.StagedAt = &now
			}
			if next.ManualEntry {
				cur.Phase = "已发生产"
			}
		}
		shouldRefine := stage == domain.ReleaseStagePendingProd && !next.UserEdited && !next.ManualEntry && strings.TrimSpace(cur.Summary) != "" && s.canRunHelperAI(ctx)
		if shouldRefine {
			next.Refining = true
		}
		if len(next.Repos) > 0 && len(preCanonicalByDir) > 0 {
			reposCopy := make([]domain.ReleaseRepoEntry, len(next.Repos))
			copy(reposCopy, next.Repos)
			for i := range reposCopy {
				if strings.TrimSpace(reposCopy[i].RepoCanonicalID) == "" && strings.TrimSpace(reposCopy[i].Dir) != "" {
					if cid := preCanonicalByDir[strings.ToLower(filepath.Clean(strings.TrimSpace(reposCopy[i].Dir)))]; cid != "" {
						reposCopy[i].RepoCanonicalID = cid
					}
				}
			}
			next.Repos = reposCopy
		}
		next.UpdatedAt = now
		copyRec := next
		cur.Release = &copyRec
		cur.UpdatedAt = now
		saved = next
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	if saved.Refining {
		releaseLease, acquired := s.acquireReleaseRefineLease(ctx, *t)
		if acquired {
			go func() {
				if releaseLease != nil {
					defer releaseLease()
				}
				s.refineReleaseManifestAsync(id)
			}()
		} else {
			saved.Refining = false
			s.clearReleaseRefining(id)
		}
	}
	return &saved, nil
}

// StageTaskReleaseFast persists the chosen release stage immediately (<2ms) without blocking
// the accept/close UI on multi-repo Git discovery, then populates the full release manifest
// and optional AI refinement asynchronously in the background.
func (s *Scheduler) StageTaskReleaseFast(ctx context.Context, taskID string, stage domain.ReleaseStage, batch, notes string, directProd bool) (*domain.ReleaseRecord, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return nil, errors.New("taskId 不能为空")
	}
	if !relValidStage(stage) {
		return nil, fmt.Errorf("无效的发布阶段：%q（仅支持 pending_prod、released_prod 或空字符串）", stage)
	}
	if stage == domain.ReleaseStageNone {
		return s.StageTaskRelease(ctx, id, stage, batch, notes, directProd)
	}
	now := time.Now().UTC()
	var saved domain.ReleaseRecord
	needExtract := false
	_, err := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
		if relIsDeployOrVerifyTask(cur.Release) {
			return false, errors.New("发版/核对任务本身不能加入待发生产清单，请直接勾选其关联的源待发任务")
		}
		var next domain.ReleaseRecord
		if cur.Release != nil {
			next = *cur.Release
		}
		needExtract = cur.Release == nil || cur.Release.Blocked || (!cur.Release.UserEdited && len(cur.Release.Repos) == 0)
		next.Stage = stage
		next.Blocked = false
		next.BlockedReason = ""
		if strings.TrimSpace(batch) != "" {
			next.Batch = strings.TrimSpace(batch)
		}
		if strings.TrimSpace(notes) != "" {
			nTrim := strings.TrimSpace(notes)
			if strings.TrimSpace(next.Notes) == "" {
				next.Notes = nTrim
			} else if !strings.Contains(next.Notes, nTrim) {
				next.Notes = strings.TrimSpace(next.Notes) + "\n" + nTrim
			}
		}
		if stage == domain.ReleaseStagePendingProd {
			if next.StagedAt == nil {
				next.StagedAt = &now
			}
			next.ReleasedAt = nil
			next.DirectProd = false
			if next.ManualEntry {
				cur.Phase = "待发生产"
			}
		} else if stage == domain.ReleaseStageReleasedProd {
			next.ReleasedAt = &now
			next.DirectProd = directProd || next.DirectProd
			if next.StagedAt == nil {
				next.StagedAt = &now
			}
			if next.ManualEntry {
				cur.Phase = "已发生产"
			}
		}
		if needExtract {
			next.Refining = true
		}
		next.UpdatedAt = now
		copyRec := next
		cur.Release = &copyRec
		cur.UpdatedAt = now
		saved = next
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	if needExtract {
		go s.populateAndRefineReleaseManifestAsync(id)
	}
	return &saved, nil
}

func (s *Scheduler) populateAndRefineReleaseManifestAsync(taskID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s.populateAndRefineReleaseManifestWithCtx(ctx, taskID)
}

func (s *Scheduler) populateAndRefineReleaseManifestWithCtx(ctx context.Context, taskID string) {
	handedOff := false
	defer func() {
		if handedOff {
			return
		}
		s.clearReleaseRefining(taskID)
	}()
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil || t.Release == nil || t.Release.UserEdited {
		return
	}
	extracted := s.buildAutoReleaseManifest(ctx, *t, t.Release)
	shouldRefine := t.Release.Stage == domain.ReleaseStagePendingProd && !extracted.UserEdited && !extracted.ManualEntry && strings.TrimSpace(t.Summary) != "" && s.canRunHelperAI(ctx)
	var releaseLease func()
	if shouldRefine {
		var acquired bool
		releaseLease, acquired = s.acquireReleaseRefineLease(ctx, *t)
		if !acquired {
			shouldRefine = false
		}
	}
	if releaseLease != nil {
		defer releaseLease()
	}
	updated := false
	baseSaveCtx := ctx
	if baseSaveCtx == nil {
		baseSaveCtx = context.Background()
	}
	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(baseSaveCtx), 5*time.Second)
	defer saveCancel()
	_, uErr := s.store.UpdateTask(saveCtx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Release == nil || cur.Release.UserEdited {
			return false, nil
		}
		next := extracted
		preserveReleaseMetadata(&next, cur.Release)
		next.Refining = shouldRefine
		next.UpdatedAt = time.Now().UTC()
		cur.Release = &next
		cur.UpdatedAt = next.UpdatedAt
		updated = true
		return true, nil
	})
	if uErr == nil && updated {
		s.emit("state:changed", nil)
	}
	if shouldRefine && uErr == nil && updated {
		handedOff = true
		s.refineReleaseManifestAsync(taskID)
	}
}

// SaveReleaseManifest updates an existing task's release manifest OR creates a standalone manual release entry.
func (s *Scheduler) SaveReleaseManifest(ctx context.Context, req domain.SaveReleaseManifestRequest) (*domain.Task, error) {
	now := time.Now().UTC()
	tid := strings.TrimSpace(req.TaskID)
	if !relValidStage(req.Stage) {
		return nil, fmt.Errorf("无效的发布阶段：%q", req.Stage)
	}

	// Case 1: Create a standalone manual release item (for hand-edited configs / non-StarHelm hotfixes).
	if tid == "" {
		title := strings.TrimSpace(req.Title)
		if title == "" {
			return nil, errors.New("手动登记待发项需要填写标题")
		}
		stage := req.Stage
		if stage == domain.ReleaseStageNone {
			stage = domain.ReleaseStagePendingProd
		}
		normRepos := make([]domain.ReleaseRepoEntry, 0, len(req.Repos))
		for _, nr := range req.Repos {
			if strings.TrimSpace(nr.MRID) == "" && strings.TrimSpace(nr.MRURL) != "" {
				if m := relMRURLNumRe.FindStringSubmatch(nr.MRURL); len(m) > 1 {
					nr.MRID = m[1]
				}
			}
			normRepos = append(normRepos, nr)
		}
		normRepos = s.populateReleaseReposCanonicalIDs(ctx, normRepos)
		rec := domain.ReleaseRecord{
			Stage:          stage,
			Batch:          strings.TrimSpace(req.Batch),
			DirectProd:     req.DirectProd,
			ManualEntry:    true,
			Collaborative:  req.Collaborative || strings.TrimSpace(req.Contributor) != "",
			Contributor:    strings.TrimSpace(req.Contributor),
			Repos:          normRepos,
			Configs:        relDedupeStrings(req.Configs, 24),
			Migrations:     relDedupeStrings(req.Migrations, 24),
			CustomChanges:  relDedupeCustomChanges(req.CustomChanges, 24),
			Dependencies:   relDedupeStrings(req.Dependencies, 16),
			VerifyPoints:   relDedupeStrings(req.VerifyPoints, 16),
			Notes:          strings.TrimSpace(req.Notes),
			ReleaseTag:     strings.TrimSpace(req.ReleaseTag),
			UserEdited:     true,
			VerifiedByUser: true,
			ExtractSource:  "manual",
			StagedAt:       &now,
			UpdatedAt:      now,
		}
		if stage == domain.ReleaseStageReleasedProd {
			rec.ReleasedAt = &now
		}
		for _, r := range rec.Repos {
			rec.Files = relDedupeStrings(append(rec.Files, r.Files...), 120)
		}
		manID := "rel_" + uuid.NewString()[:8]
		manSrcLbl := "手动登记发布项"
		if contrib := strings.TrimSpace(req.Contributor); contrib != "" {
			manSrcLbl = "协同 · " + contrib
		}
		t := domain.Task{
			ID:              manID,
			ExternalID:      manID,
			Source:          domain.SourceLocal,
			SourceLabel:     manSrcLbl,
			SourceRequester: strings.TrimSpace(req.Contributor),
			Title:           title,
			Description: strings.TrimSpace(req.Notes),
			Summary:     strings.TrimSpace(req.Notes),
			Status:      domain.StatusDone,
			Phase:       "待发生产",
			IsCodeTask:  true,
			Release:     &rec,
			CompletedAt: &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if stage == domain.ReleaseStageReleasedProd {
			t.Phase = "已发生产"
		}
		if err := s.store.SaveTask(ctx, t); err != nil {
			return nil, err
		}
		s.emit("state:changed", nil)
		return &t, nil
	}

	// Case 2: Update an existing task's release manifest.
	t, err := s.store.GetTask(ctx, tid)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, errors.New("任务不存在")
	}

	var autoExtracted *domain.ReleaseRecord
	if req.AutoExtract {
		// Explicit user re-extract: rebuild cleanly from scratch with AI-first (or ForceAI) extraction!
		b := s.buildAutoReleaseManifest(ctx, *t, nil)
		var aiErr error
		b, aiErr = s.extractReleaseManifestWithAI(ctx, *t, b, 50*time.Second, req.AIEngine, req.ForceAI, req.StrictEngine)
		if aiErr != nil {
			return nil, aiErr
		}
		b.UserEdited = false
		b.VerifiedByUser = false
		b.Refining = false
		autoExtracted = &b
	} else if t.Release == nil {
		b := s.buildAutoReleaseManifest(ctx, *t, nil)
		autoExtracted = &b
	}
	fullFormSave := req.Repos != nil && req.Configs != nil && req.Migrations != nil
	preCanonicalByDir := map[string]string{}
	recordDirCanonical := func(dir string) {
		d := strings.TrimSpace(dir)
		if d == "" {
			return
		}
		key := strings.ToLower(filepath.Clean(d))
		if _, exists := preCanonicalByDir[key]; exists {
			return
		}
		if cid := s.detectRepoCanonicalID(ctx, d); cid != "" {
			preCanonicalByDir[key] = cid
		}
	}
	for _, r := range req.Repos {
		if strings.TrimSpace(r.RepoCanonicalID) == "" {
			recordDirCanonical(r.Dir)
		}
	}
	if t.Release != nil {
		for _, r := range t.Release.Repos {
			if strings.TrimSpace(r.RepoCanonicalID) == "" {
				recordDirCanonical(r.Dir)
			}
		}
	}

	updated, err := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
		if relIsDeployOrVerifyTask(cur.Release) {
			return false, errors.New("发版/核对任务本身不能加入待发生产清单")
		}
		var base domain.ReleaseRecord
		if autoExtracted != nil && (req.AutoExtract || cur.Release == nil) {
			base = *autoExtracted
			// Preserve all live ownership, lifecycle, and collaborative fields from current DB state (avoids clobbering concurrent edits!)
			if cur.Release != nil {
				base.Stage = cur.Release.Stage
				base.Batch = cur.Release.Batch
				base.Notes = cur.Release.Notes
				base.DirectProd = cur.Release.DirectProd
				base.ManualEntry = cur.Release.ManualEntry
				base.Collaborative = cur.Release.Collaborative
				base.Contributor = cur.Release.Contributor
				base.CollabCandidateID = cur.Release.CollabCandidateID
				base.Blocked = cur.Release.Blocked
				base.BlockedReason = cur.Release.BlockedReason
				base.DeployMode = cur.Release.DeployMode
				base.SourceTaskIDs = cur.Release.SourceTaskIDs
				base.StagedAt = cur.Release.StagedAt
				base.ReleasedAt = cur.Release.ReleasedAt
				base.ReleaseTag = cur.Release.ReleaseTag
			}
		} else if cur.Release != nil {
			base = *cur.Release
		}
		if req.Stage != "" {
			base.Stage = req.Stage
		} else if base.Stage == "" {
			base.Stage = domain.ReleaseStagePendingProd
		}
		if base.Stage == domain.ReleaseStagePendingProd {
			if base.StagedAt == nil {
				base.StagedAt = &now
			}
			base.ReleasedAt = nil
		}
		if base.Stage == domain.ReleaseStageReleasedProd && base.ReleasedAt == nil {
			base.ReleasedAt = &now
		}
		if req.DirectProd {
			base.DirectProd = true
		}
		if req.ConfirmOnly {
			base.VerifiedByUser = true
			base.UserEdited = true
			base.Refining = false
			base.ExtractWarnings = nil
		} else if !req.AutoExtract {
			if base.ManualEntry && strings.TrimSpace(req.Title) != "" {
				cur.Title = strings.TrimSpace(req.Title)
			}
			if fullFormSave || strings.TrimSpace(req.Batch) != "" {
				base.Batch = strings.TrimSpace(req.Batch)
			}
			if req.Repos != nil {
				// Preserve existing Dir, MRID, Files, and multi-commit Commits when the UI manifest form omits them!
				oldByName := map[string]domain.ReleaseRepoEntry{}
				oldByNameBranch := map[string]domain.ReleaseRepoEntry{}
				for _, oldR := range base.Repos {
					nk := strings.ToLower(strings.TrimSpace(oldR.Name))
					if nk != "" {
						if _, ok := oldByName[nk]; !ok {
							oldByName[nk] = oldR
						}
						oldByNameBranch[nk+"|"+strings.ToLower(strings.TrimSpace(oldR.Branch))] = oldR
					}
				}
				mergedRepos := make([]domain.ReleaseRepoEntry, 0, len(req.Repos))
				var fAll []string
				for _, nr := range req.Repos {
					nk := strings.ToLower(strings.TrimSpace(nr.Name))
					oldR, found := oldByNameBranch[nk+"|"+strings.ToLower(strings.TrimSpace(nr.Branch))]
					if !found && nk != "" {
						oldR, found = oldByName[nk]
					}
					if strings.TrimSpace(nr.MRID) == "" && strings.TrimSpace(nr.MRURL) != "" {
						if m := relMRURLNumRe.FindStringSubmatch(nr.MRURL); len(m) > 1 {
							nr.MRID = m[1]
						}
					}
					if found {
						if strings.TrimSpace(nr.Dir) == "" {
							nr.Dir = oldR.Dir
						}
						if strings.TrimSpace(nr.RepoCanonicalID) == "" && strings.TrimSpace(oldR.RepoCanonicalID) != "" {
							if strings.TrimSpace(nr.Dir) == "" || strings.EqualFold(filepath.Clean(strings.TrimSpace(nr.Dir)), filepath.Clean(strings.TrimSpace(oldR.Dir))) {
								nr.RepoCanonicalID = oldR.RepoCanonicalID
							}
						}
						if strings.TrimSpace(nr.MRID) == "" {
							oldURL := strings.TrimSpace(oldR.MRURL)
							newURL := strings.TrimSpace(nr.MRURL)
							if oldURL == "" || strings.EqualFold(oldURL, newURL) {
								nr.MRID = oldR.MRID
							}
						}
						if len(nr.Files) == 0 && len(oldR.Files) > 0 {
							nr.Files = oldR.Files
						}
						if len(nr.Commits) == 0 && len(oldR.Commits) > 0 {
							inSHA := strings.ToLower(strings.TrimSpace(nr.Commit))
							shaMatches := func(a, b string) bool {
								a = strings.ToLower(strings.TrimSpace(a))
								b = strings.ToLower(strings.TrimSpace(b))
								if a == "" || b == "" {
									return false
								}
								if a == b {
									return true
								}
								return len(a) >= 7 && len(b) >= 7 && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
							}
							if inSHA == "" || shaMatches(inSHA, oldR.Commit) {
								nr.Commits = oldR.Commits
							} else {
								for _, oc := range oldR.Commits {
									if shaMatches(oc, inSHA) {
										nr.Commits = oldR.Commits
										break
									}
								}
							}
						}
					}
					if strings.TrimSpace(nr.RepoCanonicalID) == "" && strings.TrimSpace(nr.Dir) != "" {
						if cid := preCanonicalByDir[strings.ToLower(filepath.Clean(strings.TrimSpace(nr.Dir)))]; cid != "" {
							nr.RepoCanonicalID = cid
						}
					}
					mergedRepos = append(mergedRepos, nr)
					fAll = append(fAll, nr.Files...)
				}
				base.Repos = mergedRepos
				if len(fAll) > 0 {
					base.Files = relDedupeStrings(fAll, 120)
				} else if fullFormSave {
					base.Files = nil
				}
			}
			if req.Configs != nil {
				base.Configs = relDedupeStrings(req.Configs, 24)
			}
			if req.Migrations != nil {
				base.Migrations = relDedupeStrings(req.Migrations, 24)
			}
			if req.CustomChanges != nil {
				base.CustomChanges = relDedupeCustomChanges(req.CustomChanges, 24)
			}
			if req.Dependencies != nil {
				base.Dependencies = relDedupeStrings(req.Dependencies, 16)
			}
			if req.VerifyPoints != nil {
				base.VerifyPoints = relDedupeStrings(req.VerifyPoints, 16)
			}
			if fullFormSave || strings.TrimSpace(req.Notes) != "" {
				base.Notes = strings.TrimSpace(req.Notes)
			}
			if fullFormSave || req.Collaborative || strings.TrimSpace(req.Contributor) != "" {
				if fullFormSave || strings.TrimSpace(req.Contributor) != "" {
					base.Contributor = strings.TrimSpace(req.Contributor)
				}
				base.Collaborative = req.Collaborative || base.Contributor != "" || strings.TrimSpace(base.CollabCandidateID) != ""
			}
			if strings.TrimSpace(req.ReleaseTag) != "" {
				base.ReleaseTag = strings.TrimSpace(req.ReleaseTag)
			}
			base.UserEdited = true
			base.VerifiedByUser = true
			base.Refining = false
			base.ExtractWarnings = nil
		}
		if cur.Status == domain.StatusDone || cur.Status == domain.StatusArchived {
			base.Blocked = false
			base.BlockedReason = ""
		}
		if base.ManualEntry {
			if base.Stage == domain.ReleaseStageReleasedProd {
				cur.Phase = "已发生产"
			} else {
				cur.Phase = "待发生产"
			}
		}
		base.UpdatedAt = now
		copyRec := base
		cur.Release = &copyRec
		cur.UpdatedAt = now
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return updated, nil
}

// MarkTasksReleased marks tasks as released_prod, reverts released_prod -> pending_prod, or clears release tracking.
// When TaskIDs is empty and Revert/Remove are false, targets all non-blocked pending_prod tasks (whole release).
func (s *Scheduler) MarkTasksReleased(ctx context.Context, req domain.MarkReleasedRequest) (int, error) {
	ids := relDedupeStrings(req.TaskIDs, 200)
	if len(ids) == 0 && !req.Revert && !req.Remove {
		tasks, err := s.store.ListTasksLight(ctx)
		if err != nil {
			return 0, err
		}
		for _, t := range tasks {
			if t.Release != nil && t.Release.Stage == domain.ReleaseStagePendingProd && !t.Release.Blocked &&
				(t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusReview) {
				ids = append(ids, t.ID)
			}
		}
	}
	if len(ids) == 0 {
		return 0, errors.New("请至少选择一条发布项")
	}
	now := time.Now().UTC()
	changedCount := 0
	var deletedManuals []*domain.Task
	var releasedTaskIDs []string
	var releasedTaskTitles []string
	var releasedRepos []string
	inferredBatch := strings.TrimSpace(req.Batch)
	for _, id := range ids {
		if req.Remove {
			if pre, pErr := s.store.GetTask(ctx, id); pErr == nil && pre != nil {
				if relIsDeployOrVerifyTask(pre.Release) {
					continue
				}
				if pre.Release != nil && pre.Release.ManualEntry && strings.HasPrefix(pre.ID, "rel_") {
					if del, dErr := s.deleteTaskCore(ctx, id); dErr == nil && del != nil {
						deletedManuals = append(deletedManuals, del)
						changedCount++
					}
					continue
				}
			}
			mutated := false
			_, uErr := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
				if cur.Release == nil || relIsDeployOrVerifyTask(cur.Release) {
					return false, nil
				}
				cur.Release = nil
				cur.UpdatedAt = now
				mutated = true
				return true, nil
			})
			if uErr == nil && mutated {
				changedCount++
			}
			continue
		}
		if req.Revert {
			mutated := false
			_, uErr := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
				if cur.Release == nil || relIsDeployOrVerifyTask(cur.Release) {
					return false, nil
				}
				cur.Release.Stage = domain.ReleaseStagePendingProd
				cur.Release.ReleasedAt = nil
				cur.Release.DirectProd = false
				if cur.Status != domain.StatusDone && cur.Status != domain.StatusArchived && cur.Status != domain.StatusReview {
					cur.Release.Blocked = true
					cur.Release.BlockOverridden = false
					if strings.TrimSpace(cur.Release.BlockedReason) == "" {
						cur.Release.BlockedReason = "任务尚未完成"
					}
				}
				if cur.Release.StagedAt == nil {
					cur.Release.StagedAt = &now
				}
				if strings.TrimSpace(req.Notes) != "" {
					cur.Release.Notes = strings.TrimSpace(strings.TrimSpace(cur.Release.Notes) + "\n[撤回待发布] " + strings.TrimSpace(req.Notes))
				}
				if cur.Release.ManualEntry {
					cur.Phase = "待发生产"
				}
				cur.Release.UpdatedAt = now
				cur.UpdatedAt = now
				mutated = true
				return true, nil
			})
			if uErr == nil && mutated {
				changedCount++
			}
			continue
		}
		// Mark released_prod — pre-extract only if task has no Release record yet.
		var autoRec *domain.ReleaseRecord
		if pre, pErr := s.store.GetTask(ctx, id); pErr == nil && pre != nil {
			if relIsDeployOrVerifyTask(pre.Release) {
				continue
			}
			if pre.Release == nil {
				b := s.buildAutoReleaseManifest(ctx, *pre, nil)
				autoRec = &b
			}
		} else {
			continue
		}
		mutated := false
		var markedTitle string
		var markedBatch string
		var markedRepos []string
		_, uErr := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
			if relIsDeployOrVerifyTask(cur.Release) {
				return false, nil
			}
			var base domain.ReleaseRecord
			if cur.Release != nil {
				base = *cur.Release
			} else if autoRec != nil {
				base = *autoRec
			}
			base.Stage = domain.ReleaseStageReleasedProd
			base.Blocked = false
			base.BlockedReason = ""
			if base.StagedAt == nil {
				base.StagedAt = &now
			}
			base.ReleasedAt = &now
			if tag := strings.TrimSpace(req.ReleaseTag); tag != "" {
				base.ReleaseTag = tag
			}
			if batch := strings.TrimSpace(req.Batch); batch != "" {
				base.Batch = batch
			}
			if note := strings.TrimSpace(req.Notes); note != "" {
				if strings.TrimSpace(base.Notes) == "" {
					base.Notes = note
				} else if !strings.Contains(base.Notes, note) {
					base.Notes = strings.TrimSpace(base.Notes) + "\n" + note
				}
			}
			if base.ManualEntry {
				cur.Phase = "已发生产"
			}
			base.UpdatedAt = now
			copyRec := base
			cur.Release = &copyRec
			cur.UpdatedAt = now
			markedTitle = cur.Title
			markedBatch = strings.TrimSpace(base.Batch)
			for _, r := range base.Repos {
				if rn := strings.TrimSpace(r.Name); rn != "" {
					markedRepos = append(markedRepos, rn)
				}
			}
			mutated = true
			return true, nil
		})
		if uErr == nil && mutated {
			changedCount++
			releasedTaskIDs = append(releasedTaskIDs, id)
			if strings.TrimSpace(markedTitle) != "" {
				releasedTaskTitles = append(releasedTaskTitles, strings.TrimSpace(markedTitle))
			}
			releasedRepos = append(releasedRepos, markedRepos...)
			if inferredBatch == "" && markedBatch != "" {
				inferredBatch = markedBatch
			}
		}
	}
	if changedCount > 0 && !req.Revert && !req.Remove {
		conc := strings.TrimSpace(req.ArchiveConclusion)
		if conc == "" && req.ArchiveToVersion {
			conc = strings.TrimSpace(req.Notes)
		}
		if inferredBatch != "" && (req.ArchiveToVersion || conc != "") {
			if conc == "" {
				dedupRepos := relDedupeStrings(releasedRepos, 20)
				if len(dedupRepos) > 0 {
					conc = fmt.Sprintf("本次共发布 %d 项任务（涉及工程：%s），已上线验证完成。", len(releasedTaskIDs), strings.Join(dedupRepos, "、"))
				} else {
					conc = fmt.Sprintf("本次共发布 %d 项任务，已上线验证完成。", len(releasedTaskIDs))
				}
			}
			_ = s.upsertReleaseVersionArchive(ctx, inferredBatch, conc, releasedRepos, releasedTaskIDs, releasedTaskTitles, false, now)
		}
	}
	if len(deletedManuals) > 0 {
		s.cleanupReferencesAfterDelete(ctx, deletedManuals)
		s.refreshTrayBadge(ctx)
	}
	if changedCount > 0 {
		s.emit("state:changed", nil)
	}
	return changedCount, nil
}

const releaseVersionArchivesKVKey = "release_version_archives"

func (s *Scheduler) loadAllReleaseVersionArchives(ctx context.Context) []domain.ReleaseVersionArchive {
	if s.store == nil {
		return nil
	}
	raw, err := s.store.GetKV(ctx, releaseVersionArchivesKVKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	var list []domain.ReleaseVersionArchive
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	sort.SliceStable(list, func(i, j int) bool {
		return list[i].ReleasedAt.After(list[j].ReleasedAt)
	})
	return list
}

func (s *Scheduler) loadReleaseVersionArchives(ctx context.Context) []domain.ReleaseVersionArchive {
	all := s.loadAllReleaseVersionArchives(ctx)
	if len(all) == 0 {
		return nil
	}
	active := make([]domain.ReleaseVersionArchive, 0, len(all))
	for _, a := range all {
		if a.DeletedAt != nil {
			continue
		}
		active = append(active, a)
	}
	return active
}

func (s *Scheduler) saveReleaseVersionArchives(ctx context.Context, list []domain.ReleaseVersionArchive) error {
	if s.store == nil {
		return errors.New("存储尚未初始化")
	}
	sort.SliceStable(list, func(i, j int) bool {
		return list[i].ReleasedAt.After(list[j].ReleasedAt)
	})
	if len(list) > 200 {
		list = list[:200]
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.store.SetKV(ctx, releaseVersionArchivesKVKey, string(b))
}

func (s *Scheduler) upsertReleaseVersionArchive(ctx context.Context, version, conclusion string, repos, taskIDs, taskTitles []string, replaceConclusion bool, now time.Time) error {
	ver := strings.TrimSpace(version)
	if ver == "" {
		return errors.New("版本号不能为空")
	}
	conc := strings.TrimSpace(conclusion)
	list := s.loadAllReleaseVersionArchives(ctx)
	idx := -1
	for i := range list {
		if strings.EqualFold(strings.TrimSpace(list[i].Version), ver) {
			idx = i
			break
		}
	}
	if idx >= 0 {
		cur := list[idx]
		cur.Version = ver
		wasDeleted := cur.DeletedAt != nil
		cur.DeletedAt = nil
		if replaceConclusion || wasDeleted {
			cur.Conclusion = conc
		} else if conc != "" {
			if strings.TrimSpace(cur.Conclusion) == "" {
				cur.Conclusion = conc
			} else if !strings.Contains(cur.Conclusion, conc) {
				stamp := now.Local().Format("01-02 15:04")
				cur.Conclusion = strings.TrimSpace(cur.Conclusion) + fmt.Sprintf("\n\n---\n**[%s 追加发布]**\n%s", stamp, conc)
			}
		}
		if wasDeleted {
			cur.Repos = relDedupeStrings(repos, 40)
			cur.TaskIDs = relDedupeStrings(taskIDs, 200)
			cur.TaskTitles = relDedupeStrings(taskTitles, 200)
		} else {
			cur.Repos = relDedupeStrings(append(cur.Repos, repos...), 40)
			cur.TaskIDs = relDedupeStrings(append(cur.TaskIDs, taskIDs...), 200)
			cur.TaskTitles = relDedupeStrings(append(cur.TaskTitles, taskTitles...), 200)
		}
		cur.TaskCount = max(len(cur.TaskIDs), len(cur.TaskTitles))
		cur.ReleasedAt = now
		cur.UpdatedAt = now
		list[idx] = cur
	} else {
		rDedup := relDedupeStrings(repos, 40)
		idDedup := relDedupeStrings(taskIDs, 200)
		tDedup := relDedupeStrings(taskTitles, 200)
		list = append([]domain.ReleaseVersionArchive{{
			Version:    ver,
			Conclusion: conc,
			Repos:      rDedup,
			TaskIDs:    idDedup,
			TaskTitles: tDedup,
			TaskCount:  max(len(idDedup), len(tDedup)),
			ReleasedAt: now,
			UpdatedAt:  now,
		}}, list...)
	}
	return s.saveReleaseVersionArchives(ctx, list)
}

// BatchUpdateReleaseBatch updates the version/batch label on multiple release-tracked tasks in one operation.
func (s *Scheduler) BatchUpdateReleaseBatch(ctx context.Context, req domain.UpdateReleaseBatchRequest) (int, error) {
	ids := relDedupeStrings(req.TaskIDs, 200)
	if len(ids) == 0 {
		return 0, errors.New("请至少选择一条发布项")
	}
	batch := strings.TrimSpace(req.Batch)
	now := time.Now().UTC()
	changed := 0
	for _, id := range ids {
		mutated := false
		_, err := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
			if cur.Release == nil || relIsDeployOrVerifyTask(cur.Release) {
				return false, nil
			}
			if strings.TrimSpace(cur.Release.Batch) == batch {
				return false, nil
			}
			cur.Release.Batch = batch
			cur.Release.UpdatedAt = now
			cur.UpdatedAt = now
			mutated = true
			return true, nil
		})
		if err == nil && mutated {
			changed++
		}
	}
	if changed > 0 {
		s.emit("state:changed", nil)
	}
	return changed, nil
}

// SaveReleaseVersionArchive creates or replaces the archived release conclusion for a specific version.
func (s *Scheduler) SaveReleaseVersionArchive(ctx context.Context, req domain.SaveReleaseVersionArchiveRequest) (domain.ReleaseVersionArchive, error) {
	ver := strings.TrimSpace(req.Version)
	if ver == "" {
		return domain.ReleaseVersionArchive{}, errors.New("版本号不能为空")
	}
	conc := strings.TrimSpace(req.Conclusion)
	if conc == "" {
		return domain.ReleaseVersionArchive{}, errors.New("请填写版本发布结论")
	}
	repos := append([]string(nil), req.Repos...)
	taskIDs := append([]string(nil), req.TaskIDs...)
	taskTitles := append([]string(nil), req.TaskTitles...)
	if len(taskIDs) == 0 && s.store != nil {
		if tasks, err := s.store.ListTasksLight(ctx); err == nil {
			for _, t := range tasks {
				if t.Release != nil && strings.EqualFold(strings.TrimSpace(t.Release.Batch), ver) &&
					(t.Release.Stage == domain.ReleaseStageReleasedProd || t.Release.Stage == domain.ReleaseStagePendingProd) {
					taskIDs = append(taskIDs, t.ID)
					taskTitles = append(taskTitles, t.Title)
					for _, r := range t.Release.Repos {
						if rn := strings.TrimSpace(r.Name); rn != "" {
							repos = append(repos, rn)
						}
					}
				}
			}
		}
	}
	now := time.Now().UTC()
	if err := s.upsertReleaseVersionArchive(ctx, ver, conc, repos, taskIDs, taskTitles, true, now); err != nil {
		return domain.ReleaseVersionArchive{}, err
	}
	s.emit("state:changed", nil)
	for _, a := range s.loadReleaseVersionArchives(ctx) {
		if strings.EqualFold(strings.TrimSpace(a.Version), ver) {
			return a, nil
		}
	}
	return domain.ReleaseVersionArchive{Version: ver, Conclusion: conc, UpdatedAt: now, ReleasedAt: now}, nil
}

// DeleteReleaseVersionArchive soft-deletes an archived version conclusion record by version name
// so tombstones propagate cleanly across multi-host Sync Spaces without resurrecting removed archives.
func (s *Scheduler) DeleteReleaseVersionArchive(ctx context.Context, version string) error {
	ver := strings.TrimSpace(version)
	if ver == "" {
		return errors.New("版本号不能为空")
	}
	list := s.loadAllReleaseVersionArchives(ctx)
	now := time.Now().UTC()
	removed := false
	for i := range list {
		if strings.EqualFold(strings.TrimSpace(list[i].Version), ver) && list[i].DeletedAt == nil {
			tCopy := now
			list[i].DeletedAt = &tCopy
			list[i].UpdatedAt = now
			removed = true
		}
	}
	if !removed {
		return nil
	}
	if err := s.saveReleaseVersionArchives(ctx, list); err != nil {
		return err
	}
	s.emit("state:changed", nil)
	return nil
}

// BuildReleaseCenterViewFromTasks constructs a pure in-memory ReleaseCenterView (zero Git spawns)
// shared by both live Scheduler and offline MCP fallback so their JSON contracts stay 100% identical.
func BuildReleaseCenterViewFromTasks(tasks []domain.Task) domain.ReleaseCenterView {
	view, _ := buildReleaseCenterView(context.Background(), tasks, false)
	return view
}

// ListReleaseCenter builds the live Release Center view with bounded parallel Git staleness and cross-task overlap diagnostics.
func (s *Scheduler) ListReleaseCenter(ctx context.Context, refreshGit bool) (domain.ReleaseCenterView, error) {
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return domain.ReleaseCenterView{}, err
	}
	s.backfillActiveDeployTasks(ctx, tasks)
	canonicalToLocal := s.loadCanonicalRepoMap(ctx)
	cfg, _ := s.store.LoadSettings(ctx)
	if refreshGit {
		relInvalidateGitHeadCache()
	}
	selfHostID := s.syncSelfHostID()
	resolveHostName := func(hostID, fallback string) string {
		return s.resolveHostDisplayName(ctx, hostID, fallback)
	}
	view, staleUnblockIDs := buildReleaseCenterViewWithHost(ctx, tasks, refreshGit, canonicalToLocal, cfg.Repos, selfHostID, resolveHostName)
	if len(staleUnblockIDs) > 0 {
		nowHeal := time.Now().UTC()
		for _, healID := range staleUnblockIDs {
			_, _ = s.store.UpdateTask(ctx, healID, func(cur *domain.Task) (bool, error) {
				if cur.Release == nil || cur.Release.Stage != domain.ReleaseStagePendingProd || (!cur.Release.Blocked && !cur.Release.BlockOverridden) {
					return false, nil
				}
				cur.Release.Blocked = false
				cur.Release.BlockedReason = ""
				cur.Release.BlockOverridden = false
				cur.Release.UpdatedAt = nowHeal
				return true, nil
			})
		}
	}
	archives := s.loadReleaseVersionArchives(ctx)
	if len(archives) > 0 {
		view.VersionArchives = archives
		bSet := make(map[string]bool, len(view.Batches)+len(archives))
		for _, b := range view.Batches {
			bSet[b] = true
		}
		for _, a := range archives {
			if v := strings.TrimSpace(a.Version); v != "" && !bSet[v] {
				bSet[v] = true
				view.Batches = append(view.Batches, v)
			}
		}
		sort.Strings(view.Batches)
	}
	return view, nil
}

func buildReleaseCenterView(ctx context.Context, tasks []domain.Task, refreshGit bool) (domain.ReleaseCenterView, []string) {
	return buildReleaseCenterViewWithRepos(ctx, tasks, refreshGit, nil, nil)
}

func buildReleaseCenterViewWithRepos(ctx context.Context, tasks []domain.Task, refreshGit bool, canonicalToLocal map[string]string, cfgRepos []domain.RepoEntry) (domain.ReleaseCenterView, []string) {
	return buildReleaseCenterViewWithHost(ctx, tasks, refreshGit, canonicalToLocal, cfgRepos, "", nil)
}

func buildReleaseCenterViewWithHost(ctx context.Context, tasks []domain.Task, refreshGit bool, canonicalToLocal map[string]string, cfgRepos []domain.RepoEntry, selfHostID string, resolveHostName func(hostID, fallback string) string) (domain.ReleaseCenterView, []string) {
	view := domain.ReleaseCenterView{
		Pending:   make([]domain.ReleaseItemView, 0, 16),
		Released:  make([]domain.ReleaseItemView, 0, 24),
		CheckedAt: time.Now().UTC(),
	}

	type gitRepoLive struct {
		branch       string
		head         string
		behindOrigin int
		checked      bool
		missingDir   bool
	}
	type aheadQuery struct {
		dirKey string
		dir    string
		commit string
	}
	type aheadRes struct {
		count       int
		unreachable bool
	}

	type resolvedDirEntry struct {
		dir    string
		exists bool
	}
	resolvedDirs := map[string]resolvedDirEntry{}
	origDirExists := map[string]bool{}
	resolveRepoDir := func(repo domain.ReleaseRepoEntry, taskRepoPath string) (string, bool) {
		rk := strings.TrimSpace(repo.Dir) + "\x00" + strings.TrimSpace(repo.Name) + "\x00" + strings.TrimSpace(taskRepoPath)
		if ent, ok := resolvedDirs[rk]; ok {
			return ent.dir, ent.exists
		}
		dir, exists := resolveReleaseRepoDir(repo, taskRepoPath, canonicalToLocal, cfgRepos)
		resolvedDirs[rk] = resolvedDirEntry{dir: dir, exists: exists}
		if orig := strings.TrimSpace(repo.Dir); orig != "" {
			if strings.EqualFold(filepath.Clean(orig), filepath.Clean(dir)) {
				origDirExists[strings.ToLower(orig)] = exists
			}
		}
		return dir, exists
	}
	checkOrigDirExists := func(orig string) bool {
		lk := strings.ToLower(orig)
		if v, ok := origDirExists[lk]; ok {
			return v
		}
		st, err := os.Stat(orig)
		ok := err == nil && st.IsDir()
		origDirExists[lk] = ok
		return ok
	}

	repoLiveCache := map[string]gitRepoLive{}
	aheadCache := map[string]aheadRes{}

	if refreshGit {
		uniqueDirs := map[string]string{}
		uniqueAheads := map[string]aheadQuery{}
		for _, t := range tasks {
			if t.Release == nil || t.Release.Stage != domain.ReleaseStagePendingProd {
				continue
			}
			for _, r := range t.Release.Repos {
				dir, exists := resolveRepoDir(r, t.RepoPath)
				if dir == "" {
					continue
				}
				dk := strings.ToLower(dir)
				if !exists {
					repoLiveCache[dk] = gitRepoLive{missingDir: true}
					continue
				}
				uniqueDirs[dk] = dir
				if c := strings.TrimSpace(r.Commit); c != "" {
					ak := dk + "|" + strings.ToLower(c)
					uniqueAheads[ak] = aheadQuery{dirKey: dk, dir: dir, commit: c}
				}
			}
		}

		probeCtx, cancelProbe := context.WithTimeout(ctx, 6*time.Second)
		defer cancelProbe()
		const maxWorkers = 6

		var mu sync.Mutex
		dirJobs := make(chan [2]string, len(uniqueDirs))
		for dk, dir := range uniqueDirs {
			dirJobs <- [2]string{dk, dir}
		}
		close(dirJobs)
		var wg sync.WaitGroup
		wCount := maxWorkers
		if len(uniqueDirs) < wCount {
			wCount = len(uniqueDirs)
		}
		for w := 0; w < wCount; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range dirJobs {
					dk, dir := job[0], job[1]
					br, hd, ok := relGitBranchAndHead(probeCtx, dir)
					behind := 0
					if ok && br != "" && br != "HEAD" {
						if cntStr, okCnt := relRunGitStatus(probeCtx, dir, "rev-list", "--count", "HEAD..origin/"+br); okCnt && cntStr != "" {
							if n, pErr := strconv.Atoi(cntStr); pErr == nil && n > 0 {
								behind = n
							}
						}
					}
					mu.Lock()
					repoLiveCache[dk] = gitRepoLive{branch: br, head: hd, behindOrigin: behind, checked: ok && hd != ""}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()

		var pendingAheads []aheadQuery
		for _, q := range uniqueAheads {
			live := repoLiveCache[q.dirKey]
			if live.checked && live.head != "" && !strings.EqualFold(q.commit, live.head) {
				pendingAheads = append(pendingAheads, q)
			}
		}
		if len(pendingAheads) > 0 {
			aJobs := make(chan aheadQuery, len(pendingAheads))
			for _, q := range pendingAheads {
				aJobs <- q
			}
			close(aJobs)
			awCount := maxWorkers
			if len(pendingAheads) < awCount {
				awCount = len(pendingAheads)
			}
			for w := 0; w < awCount; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for q := range aJobs {
						ak := q.dirKey + "|" + strings.ToLower(q.commit)
						cntStr, ok := relRunGitStatus(probeCtx, q.dir, "rev-list", "--count", q.commit+"..HEAD")
						var ar aheadRes
						if !ok {
							ar.unreachable = true
						} else if n, pErr := strconv.Atoi(cntStr); pErr == nil && n > 0 {
							ar.count = n
						}
						mu.Lock()
						aheadCache[ak] = ar
						mu.Unlock()
					}
				}()
			}
			wg.Wait()
		}
	}

	taskByID := make(map[string]domain.Task, len(tasks))
	for _, t := range tasks {
		taskByID[t.ID] = t
	}

	batchSet := map[string]bool{}
	var allTracked []domain.ReleaseItemView
	var staleUnblockIDs []string

	for _, t := range tasks {
		if t.Release == nil || t.Release.Stage == domain.ReleaseStageNone {
			continue
		}
		rec := *t.Release
		if rec.Stage == domain.ReleaseStagePendingProd {
			if liveReason := releaseItemActiveBlockReason(t, taskByID); liveReason != "" {
				if !rec.BlockOverridden {
					rec.Blocked = true
					if strings.TrimSpace(rec.BlockedReason) == "" {
						rec.BlockedReason = liveReason
					}
				}
			} else if rec.Blocked || rec.BlockOverridden {
				// Auto-heal stale release.blocked once both the task and all of its subtasks have settled!
				rec.Blocked = false
				rec.BlockedReason = ""
				rec.BlockOverridden = false
				staleUnblockIDs = append(staleUnblockIDs, t.ID)
			}
		}
		if b := strings.TrimSpace(rec.Batch); b != "" {
			batchSet[b] = true
		}

		staleTotal := 0
		ownerHostID := strings.TrimSpace(t.OwnerHostID)
		isRemoteOwner := selfHostID != "" && ownerHostID != "" && !strings.EqualFold(ownerHostID, selfHostID)
		if rec.Stage == domain.ReleaseStagePendingProd && len(rec.Repos) > 0 {
			reposCopy := make([]domain.ReleaseRepoEntry, len(rec.Repos))
			copy(reposCopy, rec.Repos)
			for i := range reposCopy {
				dir, exists := resolveRepoDir(reposCopy[i], t.RepoPath)
				if exists && dir != "" {
					if orig := strings.TrimSpace(reposCopy[i].Dir); orig == "" {
						reposCopy[i].Dir = dir
					} else if !checkOrigDirExists(orig) {
						reposCopy[i].Dir = dir
					}
				}
				if !exists {
					if isRemoteOwner {
						reposCopy[i].RemoteUnmapped = true
						continue
					}
					if refreshGit && dir != "" && repoLiveCache[strings.ToLower(dir)].missingDir {
						reposCopy[i].DriftWarning = "本地工作目录已不存在，请核对远端仓库最新提交"
					}
					continue
				}
				if !refreshGit || dir == "" {
					continue
				}
				dk := strings.ToLower(dir)
				live := repoLiveCache[dk]
				if live.missingDir {
					if isRemoteOwner {
						reposCopy[i].RemoteUnmapped = true
					} else {
						reposCopy[i].DriftWarning = "本地工作目录已不存在，请核对远端仓库最新提交"
					}
					continue
				}
				if live.checked {
					reposCopy[i].CurrentBranch = live.branch
					reposCopy[i].CurrentHead = live.head
					reposCopy[i].BehindOrigin = live.behindOrigin
					if reposCopy[i].Branch != "" && live.branch != "" && live.branch != "HEAD" && !strings.EqualFold(reposCopy[i].Branch, live.branch) {
						reposCopy[i].DriftWarning = fmt.Sprintf("本地分支已切换（快照：%s → 当前：%s）", reposCopy[i].Branch, live.branch)
					}
					if c := strings.TrimSpace(reposCopy[i].Commit); c != "" && live.head != "" && !strings.EqualFold(c, live.head) {
						ar := aheadCache[dk+"|"+strings.ToLower(c)]
						if ar.unreachable {
							if reposCopy[i].DriftWarning == "" {
								reposCopy[i].DriftWarning = fmt.Sprintf("快照提交 %s 在当前分支不可达（可能已变基或切分支）", c)
							}
						} else if ar.count > 0 {
							reposCopy[i].AheadCommits = ar.count
							staleTotal += ar.count
						}
					}
				}
			}
			rec.Repos = reposCopy
		}

		hasWT := false
		if t.UseWorktree || strings.TrimSpace(t.OrcaWorktreeID) != "" {
			ws := gitOpsResolveTaskWorkspace(&t)
			if ws != "" {
				if _, stErr := os.Stat(ws); stErr == nil {
					hasWT = true
				}
			}
		}

		var doneSubs []domain.BatchSubtask
		for _, sub := range t.Subtasks {
			if sub.Done {
				doneSubs = append(doneSubs, sub)
			}
		}

		fullSum := strings.TrimSpace(t.Summary)
		if len([]rune(fullSum)) > 4000 {
			fullSum = string([]rune(fullSum)[:4000]) + "\n…"
		}
		sum := fullSum
		if first := strings.Split(strings.ReplaceAll(fullSum, "\r\n", "\n"), "\n")[0]; first != "" {
			sum = relCleanMarkdownLine(first)
		}
		if len([]rune(sum)) > 180 {
			sum = string([]rune(sum)[:180]) + "…"
		}
		desc := strings.TrimSpace(t.Description)
		if len([]rune(desc)) > 2400 {
			desc = string([]rune(desc)[:2400]) + "\n…"
		}
		origins := relBuildOrigins(t, taskByID)
		extID := strings.TrimSpace(t.ExternalID)
		if extID == t.ID || relIsOpaqueOrInternalID(extID) {
			extID = ""
		}
		ownerHostName := strings.TrimSpace(t.OwnerHostName)
		if ownerHostID != "" && resolveHostName != nil {
			ownerHostName = resolveHostName(ownerHostID, ownerHostName)
		}
		item := domain.ReleaseItemView{
			TaskID:          t.ID,
			Title:           t.Title,
			TaskStatus:      t.Status,
			Source:          t.Source,
			SourceLabel:     t.SourceLabel,
			ExternalID:      extID,
			SourceURL:       t.SourceURL,
			SourceRequester: t.SourceRequester,
			Description:     desc,
			FullSummary:     fullSum,
			Origins:         origins,
			Subtasks:        doneSubs,
			Release:         rec,
			StaleCommits:    staleTotal,
			HasWorktree:     hasWT,
			OwnerHostID:     ownerHostID,
			OwnerHostName:   ownerHostName,
			Summary:         sum,
		}
		allTracked = append(allTracked, item)
	}

	relAnnotateOverlaps(allTracked)

	for _, item := range allTracked {
		if item.Release.Stage == domain.ReleaseStagePendingProd {
			view.Pending = append(view.Pending, item)
			if item.Release.Blocked {
				view.BlockedCount++
			}
		} else if item.Release.Stage == domain.ReleaseStageReleasedProd {
			view.Released = append(view.Released, item)
		}
	}

	sort.SliceStable(view.Pending, func(i, j int) bool {
		return relItemTime(view.Pending[i]).After(relItemTime(view.Pending[j]))
	})
	sort.SliceStable(view.Released, func(i, j int) bool {
		return relItemTime(view.Released[i]).After(relItemTime(view.Released[j]))
	})
	if len(view.Released) > 120 {
		view.Released = view.Released[:120]
	}

	for b := range batchSet {
		view.Batches = append(view.Batches, b)
	}
	sort.Strings(view.Batches)
	view.PendingCount = len(view.Pending)
	view.ReleasedCount = len(view.Released)

	// Build active/recent release pipeline runs (verify <-> re-verify -> deploy) linked to pending_prod items.
	pendingByID := make(map[string]domain.ReleaseItemView, len(view.Pending))
	for _, it := range view.Pending {
		pendingByID[it.TaskID] = it
	}
	var pipes []domain.ReleasePipelineRunView
	for _, t := range tasks {
		if t.Release == nil {
			continue
		}
		dm := strings.ToLower(strings.TrimSpace(t.Release.DeployMode))
		if dm != "verify" && dm != "deploy" && dm != "rollback" {
			continue
		}
		if t.Status == domain.StatusCancelled || t.Status == domain.StatusArchived {
			continue
		}
		totalSrc := len(t.Release.SourceTaskIDs)
		pendingSrc := 0
		verifiedSrc := 0
		for _, sid := range t.Release.SourceTaskIDs {
			if p, ok := pendingByID[sid]; ok {
				pendingSrc++
				if p.Release.VerifiedByUser {
					verifiedSrc++
				}
			}
		}
		isActiveTask := t.Status == domain.StatusInbox || t.Status == domain.StatusQueued ||
			t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe ||
			t.Status == domain.StatusPaused || t.Status == domain.StatusReview
		if pendingSrc == 0 && !isActiveTask {
			continue
		}
		vStatus := strings.TrimSpace(t.Release.VerifyStatus)
		if dm == "verify" {
			if strings.TrimSpace(t.Release.DeployTaskID) != "" || vStatus == "promoted" {
				vStatus = "promoted"
			} else if vStatus != "passed" && vStatus != "issues" {
				if t.Status == domain.StatusReview || t.Status == domain.StatusDone {
					vStatus = "review"
				} else {
					vStatus = "running"
				}
			}
		} else {
			if t.Status == domain.StatusFailed {
				vStatus = "failed"
			} else if t.Status == domain.StatusDone {
				vStatus = "done"
			} else if t.Status == domain.StatusReview {
				vStatus = "review"
			} else {
				vStatus = "running"
			}
		}
		fullSum := strings.TrimSpace(t.Release.VerifiedSummary)
		if fullSum == "" {
			fullSum = strings.TrimSpace(t.Summary)
		}
		if len([]rune(fullSum)) > 3600 {
			fullSum = string([]rune(fullSum)[:3600]) + "\n…"
		}
		shortSum := firstCleanTextLine(fullSum, 160)
		round := t.Release.VerifyRound
		if dm == "verify" && round < 1 {
			round = 1
		}
		ts := t.UpdatedAt
		if !t.Release.UpdatedAt.IsZero() && t.Release.UpdatedAt.After(ts) {
			ts = t.Release.UpdatedAt
		}
		compSteps, totSteps, estTot, estRem, ovStepID, gateStepID := computeReleasePipelineETA(t.Release.PipelineSteps, time.Now().UTC())
		pipes = append(pipes, domain.ReleasePipelineRunView{
			TaskID:              t.ID,
			Title:               t.Title,
			DeployMode:          dm,
			TaskStatus:          t.Status,
			Phase:               t.Phase,
			Batch:               strings.TrimSpace(t.Release.Batch),
			VerifyRound:         round,
			VerifyStatus:        vStatus,
			VerifyTaskID:        strings.TrimSpace(t.Release.VerifyTaskID),
			DeployTaskID:        strings.TrimSpace(t.Release.DeployTaskID),
			RollbackTaskID:      strings.TrimSpace(t.Release.RollbackTaskID),
			RollbackOfTaskID:    strings.TrimSpace(t.Release.RollbackOfTaskID),
			SourceTaskIDs:       append([]string(nil), t.Release.SourceTaskIDs...),
			TotalSourceCount:    totalSrc,
			PendingSourceCount:  pendingSrc,
			VerifiedSourceCount: verifiedSrc,
			PipelineSteps:       append([]domain.ReleasePipelineStep(nil), t.Release.PipelineSteps...),
			VerifyChecklist:     append([]domain.ReleaseVerifyCheckItem(nil), t.Release.VerifyChecklist...),
			RollbackPlan:        append([]domain.ReleaseRollbackEntry(nil), t.Release.RollbackPlan...),
			CompletedSteps:      compSteps,
			TotalSteps:          totSteps,
			EstTotalSec:         estTot,
			EstRemainingSec:     estRem,
			OverdueStepID:       ovStepID,
			WaitingGateStepID:   gateStepID,
			GateHighRisk:        t.Release.GateHighRisk,
			Summary:             shortSum,
			FullSummary:         fullSum,
			UpdatedAt:           ts,
		})
	}
	pipePriority := func(p domain.ReleasePipelineRunView) int {
		if (p.DeployMode == "deploy" || p.DeployMode == "rollback") && p.TaskStatus != domain.StatusDone {
			return 3
		}
		if p.DeployMode == "verify" && p.VerifyStatus != "promoted" && p.VerifyStatus != "issues" {
			return 2
		}
		if p.DeployMode == "deploy" || p.DeployMode == "rollback" {
			return 1
		}
		return 0
	}
	sort.SliceStable(pipes, func(i, j int) bool {
		pi, pj := pipePriority(pipes[i]), pipePriority(pipes[j])
		if pi != pj {
			return pi > pj
		}
		return pipes[i].UpdatedAt.After(pipes[j].UpdatedAt)
	})
	if len(pipes) > 8 {
		pipes = pipes[:8]
	}
	view.Pipelines = pipes
	return view, staleUnblockIDs
}

func isReleaseSettledTaskStatus(st domain.TaskStatus) bool {
	return st == domain.StatusDone || st == domain.StatusArchived || st == domain.StatusReview || st == domain.StatusCancelled
}

func releaseItemActiveBlockReason(t domain.Task, taskByID map[string]domain.Task) string {
	if t.Status != domain.StatusDone && t.Status != domain.StatusArchived && t.Status != domain.StatusReview {
		return "任务当前处于「" + string(t.Status) + "」状态，返工完成后将自动恢复可发布"
	}
	for _, sub := range t.Subtasks {
		if subTask, ok := taskByID[sub.TaskID]; ok && !isReleaseSettledTaskStatus(subTask.Status) {
			return fmt.Sprintf("批处理子项「%s」当前处于「%s」状态", subTask.Title, string(subTask.Status))
		}
	}
	return ""
}

// UnblockTaskRelease manually clears release.blocked on a pending_prod release item so the user can proceed after verification.
func (s *Scheduler) UnblockTaskRelease(ctx context.Context, taskID string) (*domain.Task, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return nil, errors.New("taskId 不能为空")
	}
	now := time.Now().UTC()
	updated, err := s.store.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
		if cur.Release == nil || cur.Release.Stage != domain.ReleaseStagePendingProd {
			return false, errors.New("该任务不在待发生产清单中")
		}
		if !cur.Release.Blocked && strings.TrimSpace(cur.Release.BlockedReason) == "" && cur.Release.BlockOverridden {
			return false, nil
		}
		cur.Release.Blocked = false
		cur.Release.BlockedReason = ""
		cur.Release.BlockOverridden = true
		cur.Release.UpdatedAt = now
		cur.UpdatedAt = now
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return updated, nil
}

func (s *Scheduler) tryUnblockParentBatchReleases(ctx context.Context, childTaskID string) {
	if s == nil || s.store == nil || strings.TrimSpace(childTaskID) == "" {
		return
	}
	now := time.Now().UTC()
	// Fast O(1) path: look up child metadata first; if ParentBatchID is set, fetch ONLY that single parent + its subtasks!
	if child, cErr := s.store.GetTaskMeta(ctx, childTaskID); cErr == nil && child != nil {
		if parentID := strings.TrimSpace(child.ParentBatchID); parentID != "" {
			par, pErr := s.store.GetTask(ctx, parentID)
			if pErr != nil || par == nil || par.Release == nil || par.Release.Stage != domain.ReleaseStagePendingProd || !par.Release.Blocked {
				return
			}
			containsChild := false
			byID := make(map[string]domain.Task, len(par.Subtasks)+1)
			byID[child.ID] = *child
			for _, sub := range par.Subtasks {
				if sub.TaskID == childTaskID {
					containsChild = true
					continue
				}
				if sub.TaskID != "" {
					if st, sErr := s.store.GetTaskMeta(ctx, sub.TaskID); sErr == nil && st != nil {
						byID[st.ID] = *st
					}
				}
			}
			if containsChild && releaseItemActiveBlockReason(*par, byID) == "" {
				_, _ = s.store.UpdateTask(ctx, par.ID, func(cur *domain.Task) (bool, error) {
					if cur.Release == nil || cur.Release.Stage != domain.ReleaseStagePendingProd || !cur.Release.Blocked {
						return false, nil
					}
					cur.Release.Blocked = false
					cur.Release.BlockedReason = ""
					cur.Release.UpdatedAt = now
					return true, nil
				})
			}
			return
		}
	}
	all, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	byID := make(map[string]domain.Task, len(all))
	for _, t := range all {
		byID[t.ID] = t
	}
	for _, par := range all {
		if par.Release == nil || par.Release.Stage != domain.ReleaseStagePendingProd || !par.Release.Blocked {
			continue
		}
		containsChild := false
		for _, sub := range par.Subtasks {
			if sub.TaskID == childTaskID {
				containsChild = true
				break
			}
		}
		if containsChild && releaseItemActiveBlockReason(par, byID) == "" {
			_, _ = s.store.UpdateTask(ctx, par.ID, func(cur *domain.Task) (bool, error) {
				if cur.Release == nil || cur.Release.Stage != domain.ReleaseStagePendingProd || !cur.Release.Blocked {
					return false, nil
				}
				cur.Release.Blocked = false
				cur.Release.BlockedReason = ""
				cur.Release.UpdatedAt = now
				return true, nil
			})
		}
	}
}

func relItemTime(it domain.ReleaseItemView) time.Time {
	if it.Release.Stage == domain.ReleaseStageReleasedProd && it.Release.ReleasedAt != nil && !it.Release.ReleasedAt.IsZero() {
		return *it.Release.ReleasedAt
	}
	if it.Release.StagedAt != nil && !it.Release.StagedAt.IsZero() {
		return *it.Release.StagedAt
	}
	return it.Release.UpdatedAt
}

func relQualifyFileKey(repoName, filePath string) string {
	nf := strings.ToLower(relNormalizeFilePath(filePath))
	if nf == "" {
		return ""
	}
	rn := strings.ToLower(strings.TrimSpace(repoName))
	if rn == "" {
		return nf
	}
	if strings.HasPrefix(nf, rn+"/") {
		return nf
	}
	return rn + "/" + nf
}

// relIsNonProdTestFile returns true for unit/integration test files whose overlap does not affect production deployment.
func relIsNonProdTestFile(rawPath string) bool {
	p := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/"))
	if p == "" {
		return false
	}
	if idx := strings.Index(p, "/"); idx > 0 {
		// Check directory segments (handles repo-qualified keys like "bffoona/bffoona-infra/src/test/...")
		padded := "/" + p + "/"
		for _, seg := range []string{"/src/test/", "/src/it/", "/src/androidtest/", "/__tests__/", "/__mocks__/", "/tests/", "/test/"} {
			if strings.Contains(padded, seg) {
				return true
			}
		}
	}
	base := p
	if slash := strings.LastIndex(base, "/"); slash >= 0 {
		base = base[slash+1:]
	}
	for _, suf := range []string{
		"_test.go", "test.java", "tests.java", "it.java",
		".test.ts", ".test.tsx", ".test.js", ".test.jsx",
		".spec.ts", ".spec.tsx", ".spec.js", ".spec.jsx",
		"_test.py", "_tests.py",
	} {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	return strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")
}

func relAnnotateOverlaps(items []domain.ReleaseItemView) {
	type fpInfo struct {
		files   map[string]bool
		cfgKeys map[string]bool
		repos   map[string]bool
		ts      time.Time
		id      string
	}
	fps := make([]fpInfo, len(items))
	for i, it := range items {
		fm := map[string]bool{}
		rm := map[string]bool{}
		singleRepoName := ""
		if len(it.Release.Repos) == 1 {
			singleRepoName = strings.TrimSpace(it.Release.Repos[0].Name)
		}
		for _, r := range it.Release.Repos {
			if rn := strings.ToLower(strings.TrimSpace(r.Name)); rn != "" {
				rm[rn] = true
			}
			for _, f := range r.Files {
				if relIsNonProdTestFile(f) {
					continue
				}
				if qf := relQualifyFileKey(r.Name, f); qf != "" {
					fm[qf] = true
				}
			}
		}
		for _, f := range it.Release.Files {
			if relIsNonProdTestFile(f) {
				continue
			}
			if qf := relQualifyFileKey(singleRepoName, f); qf != "" {
				fm[qf] = true
			}
		}
		cm := map[string]bool{}
		for _, k := range relExtractConfigKeys(it.Release.Configs) {
			cm[k] = true
		}
		for _, cc := range it.Release.CustomChanges {
			cat := strings.ToLower(strings.TrimSpace(cc.Category))
			for _, k := range relExtractConfigKeys([]string{cc.Detail}) {
				if cat != "" {
					cm[cat+":"+k] = true
				} else {
					cm[k] = true
				}
			}
		}
		fps[i] = fpInfo{files: fm, cfgKeys: cm, repos: rm, ts: relItemTime(it), id: it.TaskID}
	}

	isNewer := func(other, self fpInfo) bool {
		if other.ts.After(self.ts) {
			return true
		}
		if other.ts.Equal(self.ts) {
			return other.id > self.id
		}
		return false
	}

	// Inverted indexes: O(N*F) build + O(actual overlapping pairs) instead of O(P*(P+R)*F) nested scans.
	fileToItems := make(map[string][]int, len(items)*4)
	cfgToItems := make(map[string][]int, len(items)*2)
	for idx := range items {
		for f := range fps[idx].files {
			fileToItems[f] = append(fileToItems[f], idx)
		}
		for k := range fps[idx].cfgKeys {
			cfgToItems[k] = append(cfgToItems[k], idx)
		}
	}

	type overlapAcc struct {
		files []string
		cfgs  []string
	}
	for i := range items {
		if items[i].Release.Stage != domain.ReleaseStagePendingProd {
			continue
		}
		var candMap map[int]*overlapAcc
		var candIndices []int
		getAcc := func(j int) *overlapAcc {
			if candMap == nil {
				candMap = make(map[int]*overlapAcc, 4)
			}
			acc := candMap[j]
			if acc == nil {
				acc = &overlapAcc{}
				candMap[j] = acc
				candIndices = append(candIndices, j)
			}
			return acc
		}
		for f := range fps[i].files {
			for _, j := range fileToItems[f] {
				if j == i {
					continue
				}
				if items[j].Release.Stage == domain.ReleaseStageReleasedProd && !isNewer(fps[j], fps[i]) {
					continue
				}
				acc := getAcc(j)
				acc.files = append(acc.files, f)
			}
		}
		for k := range fps[i].cfgKeys {
			for _, j := range cfgToItems[k] {
				if j == i {
					continue
				}
				if items[j].Release.Stage == domain.ReleaseStageReleasedProd && !isNewer(fps[j], fps[i]) {
					continue
				}
				acc := getAcc(j)
				acc.cfgs = append(acc.cfgs, k)
			}
		}
		if len(candIndices) == 0 {
			continue
		}
		sort.Ints(candIndices)
		for _, j := range candIndices {
			acc := candMap[j]
			sort.Strings(acc.files)
			sort.Strings(acc.cfgs)
			sharedRepo := ""
			for r := range fps[i].repos {
				if fps[j].repos[r] {
					sharedRepo = r
					break
				}
			}
			items[i].Overlaps = append(items[i].Overlaps, domain.ReleaseOverlapHint{
				OtherTaskID:    items[j].TaskID,
				OtherTaskTitle: items[j].Title,
				OtherStage:     string(items[j].Release.Stage),
				OtherBlocked:   items[j].Release.Blocked,
				Repo:           sharedRepo,
				SharedFiles:    acc.files,
				SharedConfigs:  acc.cfgs,
				NewerThanSelf:  isNewer(fps[j], fps[i]),
			})
		}
	}
}

// AnalyzeReleasePlan reconciles selected (or all non-blocked) pending_prod tasks into a unified final release plan,
// detecting stale commits, cross-task file/config overrides, and partial-release coupling risks, enhanced by AI when available.
func (s *Scheduler) AnalyzeReleasePlan(ctx context.Context, taskIDs []string, useAI bool) (domain.ReleaseAnalysisResult, error) {
	center, err := s.ListReleaseCenter(ctx, true)
	if err != nil {
		return domain.ReleaseAnalysisResult{}, err
	}

	selectedSet := map[string]bool{}
	explicitSelection := len(taskIDs) > 0
	for _, id := range taskIDs {
		if cid := strings.TrimSpace(id); cid != "" {
			selectedSet[cid] = true
		}
	}

	var chosen []domain.ReleaseItemView
	var unselectedPending []domain.ReleaseItemView
	for _, it := range center.Pending {
		if explicitSelection {
			if selectedSet[it.TaskID] {
				chosen = append(chosen, it)
			} else {
				unselectedPending = append(unselectedPending, it)
			}
		} else {
			if it.Release.Blocked {
				unselectedPending = append(unselectedPending, it)
			} else {
				chosen = append(chosen, it)
			}
		}
	}
	if len(chosen) == 0 {
		return domain.ReleaseAnalysisResult{}, errors.New("当前没有可分析的待发布任务（请先将测试通过的任务加入待发布，或勾选目标任务）")
	}

	// Order chronologically (oldest -> newest) so later changes clearly supersede earlier ones!
	sort.SliceStable(chosen, func(i, j int) bool {
		return relItemTime(chosen[i]).Before(relItemTime(chosen[j]))
	})

	scopeLabel := fmt.Sprintf("整体发布（全部 %d 项）", len(chosen))
	if explicitSelection {
		scopeLabel = fmt.Sprintf("自选发布（已选 %d / %d 项）", len(chosen), len(center.Pending))
	}

	res := buildDeterministicReleaseAnalysis(scopeLabel, chosen, unselectedPending, explicitSelection)
	if collabWarns := s.detectUncapturedCollabWarnings(ctx, chosen, center); len(collabWarns) > 0 {
		res.Warnings = relDedupeStrings(append(res.Warnings, collabWarns...), 24)
		res.TechMarkdown = renderReleaseTechMarkdown(res, chosen)
		res.AnnouncementMarkdown = renderReleaseAnnouncementMarkdown(res, chosen)
	}

	if useAI {
		cfg, _ := s.store.LoadSettings(ctx)
		stations := s.intelSnapshotStations()
		if intelHasReadyAI(cfg, stations) {
			aiCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			raw, engine, aiErr := sources.RunUnifiedHelperAI(aiCtx, cfg, stations, sources.HelperAIOptions{
				PreferredEngine:  intelPreferredEngine(cfg),
				SystemPrompt:     "你是资深发布经理与 DevOps 架构师。请对多条跨天累计的待发生产任务做统一归并研判，特别关注后续改动覆盖旧配置/旧代码、部分发布时的耦合连带风险、以及 SQL 与服务发布先后顺序。只输出严格合法的 JSON 对象，不要 markdown 代码块包裹。",
				UserPrompt:       buildReleaseAnalysisPrompt(chosen, unselectedPending, res),
				Temperature:      0.15,
				Timeout:          22 * time.Second,
				BackgroundBudget: false,
			})
			cancel()
			if aiErr == nil && strings.TrimSpace(raw) != "" {
				if merged, ok := mergeAIReleaseAnalysis(res, raw, engine); ok {
					return merged, nil
				}
				res.Fallback = true
				res.ErrorDetail = "AI 返回格式非有效 JSON，已自动降级规则合成"
			} else if aiErr != nil {
				res.Fallback = true
				res.ErrorDetail = aiErr.Error()
			}
		} else {
			res.Fallback = true
			res.ErrorDetail = "未检测到可用的云端 AI 或本机工位，已自动使用本地确定性归并引擎"
		}
	}
	return res, nil
}

func buildDeterministicReleaseAnalysis(scopeLabel string, chosen, unselected []domain.ReleaseItemView, isPartial bool) domain.ReleaseAnalysisResult {
	now := time.Now().UTC()
	chosenMap := make(map[string]bool, len(chosen))
	selectedIDs := make([]string, 0, len(chosen))
	for _, it := range chosen {
		chosenMap[it.TaskID] = true
		selectedIDs = append(selectedIDs, it.TaskID)
	}
	unselectedMap := make(map[string]domain.ReleaseItemView, len(unselected))
	for _, u := range unselected {
		unselectedMap[u.TaskID] = u
	}

	repoMap := map[string]*domain.ReleaseRepoPlan{}
	repoHasLiveCommit := map[string]bool{}
	var repoOrder []string
	var warnings []string
	var configDecisions []string
	var migrationOrder []string
	var verifyChecklist []string
	coupledIDs := map[string]bool{}

	for _, it := range chosen {
		if it.Release.Blocked {
			warnings = append(warnings, fmt.Sprintf("返工阻塞：「%s」当前未就绪（%s），请确认是否移出本次发布", it.Title, it.Release.BlockedReason))
		}
		if !it.Release.VerifiedByUser && len(it.Release.ExtractWarnings) > 0 {
			warnings = append(warnings, fmt.Sprintf("待人工核对：「%s」（%s）", it.Title, strings.Join(it.Release.ExtractWarnings, "；")))
		}
		if it.StaleCommits > 0 {
			warnings = append(warnings, fmt.Sprintf("提交落后：「%s」入清单后关联仓库已前进 +%d 个提交，发布前请核对最新代码", it.Title, it.StaleCommits))
		}
		for _, ov := range it.Overlaps {
			sharedAll := make([]string, 0, len(ov.SharedFiles)+len(ov.SharedConfigs))
			sharedAll = append(sharedAll, ov.SharedFiles...)
			sharedAll = append(sharedAll, ov.SharedConfigs...)
			reason := strings.Join(sharedAll, ", ")

			if ov.NewerThanSelf && ov.OtherStage == string(domain.ReleaseStageReleasedProd) {
				warnings = append(warnings, fmt.Sprintf("线上热修叠加风险：「%s」入清单后，已直发/已上线的「%s」也修改了 %s，发布前务必先拉取生产主干并合入冲突", it.Title, ov.OtherTaskTitle, reason))
				continue
			}
			if ov.NewerThanSelf && chosenMap[ov.OtherTaskID] {
				if len(ov.SharedConfigs) > 0 {
					configDecisions = append(configDecisions, fmt.Sprintf("配置重叠（%s）：「%s」之后被「%s」再次修改，请以后者最终值为准", strings.Join(ov.SharedConfigs, ", "), it.Title, ov.OtherTaskTitle))
				}
				if len(ov.SharedFiles) > 0 {
					warnings = append(warnings, fmt.Sprintf("代码叠加：「%s」与后续「%s」共同改动了 %s，已按最新顺序归并", it.Title, ov.OtherTaskTitle, strings.Join(ov.SharedFiles, ", ")))
				}
			}
			if !chosenMap[ov.OtherTaskID] {
				if other, ok := unselectedMap[ov.OtherTaskID]; ok {
					coupledIDs[other.TaskID] = true
					if isPartial {
						warnings = append(warnings, fmt.Sprintf("部分发布耦合风险：已选「%s」与未勾选的「%s」重叠修改了 %s，单独发布可能连带上线或冲突", it.Title, other.Title, reason))
					} else if other.Release.Blocked {
						warnings = append(warnings, fmt.Sprintf("关联返工风险：已选「%s」与返工中的「%s」重叠修改了 %s，请核实代码隔离", it.Title, other.Title, reason))
					}
				}
			}
		}

		repos := it.Release.Repos
		if len(repos) == 0 {
			repos = []domain.ReleaseRepoEntry{{Name: "未指定仓库 / 配置项"}}
		}
		multiRepoTask := len(repos) > 1
		for idxR, r := range repos {
			rName := strings.TrimSpace(r.Name)
			if rName == "" {
				rName = "默认仓库"
			}
			rk := strings.ToLower(rName)
			plan, ok := repoMap[rk]
			if !ok {
				plan = &domain.ReleaseRepoPlan{Repo: rName}
				repoMap[rk] = plan
				repoOrder = append(repoOrder, rk)
			}
			if r.CurrentBranch != "" {
				plan.Branch = r.CurrentBranch
			} else if r.Branch != "" && !repoHasLiveCommit[rk] {
				plan.Branch = r.Branch
			}
			if r.CurrentHead != "" {
				plan.LatestCommit = r.CurrentHead
				repoHasLiveCommit[rk] = true
			} else if r.Commit != "" && !repoHasLiveCommit[rk] {
				plan.LatestCommit = r.Commit
			}
			if r.MRID != "" {
				mrLbl := "#" + r.MRID
				if r.MRURL != "" {
					mrLbl = fmt.Sprintf("[MR #%s](%s)", r.MRID, r.MRURL)
				}
				plan.MRs = relDedupeStrings(append(plan.MRs, mrLbl), 20)
			}
			plan.TaskTitles = relDedupeStrings(append(plan.TaskTitles, it.Title), 30)
			for _, orig := range it.Origins {
				lbl := strings.TrimSpace(orig.ExternalID)
				if lbl == "" {
					lbl = strings.TrimSpace(orig.SourceLabel)
				}
				if lbl != "" && lbl != "拆分任务" && lbl != "手动登记发布项" {
					plan.OriginLabels = relDedupeStrings(append(plan.OriginLabels, lbl+" "+orig.Title), 30)
				}
			}
			if !multiRepoTask || idxR == 0 {
				plan.Configs = relDedupeStrings(append(plan.Configs, it.Release.Configs...), 24)
				plan.Migrations = relDedupeStrings(append(plan.Migrations, it.Release.Migrations...), 24)
				plan.CustomChanges = relDedupeCustomChanges(append(plan.CustomChanges, it.Release.CustomChanges...), 24)
				plan.Dependencies = relDedupeStrings(append(plan.Dependencies, it.Release.Dependencies...), 16)
			}
			if r.AheadCommits > plan.StaleCommits {
				plan.StaleCommits = r.AheadCommits
			}
			if r.BehindOrigin > 0 {
				plan.CouplingRisks = relDedupeStrings(append(plan.CouplingRisks, fmt.Sprintf("本地分支落后 origin %d 个提交，发布前请先拉取同步", r.BehindOrigin)), 8)
			}
			if r.DriftWarning != "" {
				plan.CouplingRisks = relDedupeStrings(append(plan.CouplingRisks, r.DriftWarning), 8)
				warnings = append(warnings, fmt.Sprintf("仓库漂移（%s）：%s", rName, r.DriftWarning))
			}
		}

		for _, m := range it.Release.Migrations {
			migrationOrder = append(migrationOrder, fmt.Sprintf("[%s] %s", it.Title, m))
		}
		for _, v := range it.Release.VerifyPoints {
			verifyChecklist = append(verifyChecklist, fmt.Sprintf("[%s] %s", it.Title, v))
		}
	}

	repoPlans := make([]domain.ReleaseRepoPlan, 0, len(repoOrder))
	for _, rk := range repoOrder {
		repoPlans = append(repoPlans, *repoMap[rk])
	}
	var coupledList []string
	for id := range coupledIDs {
		coupledList = append(coupledList, id)
	}
	sort.Strings(coupledList)

	warnings = relDedupeStrings(warnings, 20)
	configDecisions = relDedupeStrings(configDecisions, 16)
	migrationOrder = relDedupeStrings(migrationOrder, 20)
	verifyChecklist = relDedupeStrings(verifyChecklist, 20)

	summary := fmt.Sprintf("共归并 %d 项待发任务，涉及 %d 个服务/仓库", len(chosen), len(repoPlans))
	if len(warnings) > 0 {
		summary += fmt.Sprintf("，检测到 %d 条风险/更新提醒", len(warnings))
	} else {
		summary += "，暂未发现明显重叠或落后风险"
	}

	res := domain.ReleaseAnalysisResult{
		ScopeLabel:           scopeLabel,
		SelectedTaskIDs:      selectedIDs,
		UnselectedCoupledIDs: coupledList,
		Summary:              summary,
		Warnings:             warnings,
		ConfigDecisions:      configDecisions,
		RepoPlans:            repoPlans,
		MigrationOrder:       migrationOrder,
		VerifyChecklist:      verifyChecklist,
		Engine:               "本地确定性归并引擎",
		GeneratedAt:          now,
	}
	res.TechMarkdown = renderReleaseTechMarkdown(res, chosen)
	res.AnnouncementMarkdown = renderReleaseAnnouncementMarkdown(res, chosen)
	return res
}

func buildReleaseAnalysisPrompt(chosen, unselected []domain.ReleaseItemView, base domain.ReleaseAnalysisResult) string {
	var sb strings.Builder
	sb.WriteString("请综合分析以下按时间从早到晚排序的待发布任务（后完成的改动会覆盖先完成的同名代码/配置），并输出唯一准确的最终生产发布归并方案。\n\n")
	sb.WriteString("【本次拟发布范围】" + base.ScopeLabel + "\n")
	sb.WriteString("【拟发布任务明细（按入清单时间先后排序）】\n")
	for idx, it := range chosen {
		sb.WriteString(fmt.Sprintf("%d. [%s] %s (入清单:%s)\n", idx+1, it.TaskID, it.Title, relItemTime(it).Local().Format("01-02 15:04")))
		if len(it.Origins) > 0 {
			var origParts []string
			for _, o := range it.Origins {
				tag := strings.TrimSpace(o.SourceLabel)
				if o.ExternalID != "" && !strings.Contains(tag, o.ExternalID) {
					if tag != "" {
						tag += " · " + o.ExternalID
					} else {
						tag = o.ExternalID
					}
				}
				if tag != "" {
					origParts = append(origParts, fmt.Sprintf("[%s] %s", tag, o.Title))
				} else {
					origParts = append(origParts, o.Title)
				}
			}
			sb.WriteString("   - 关联原始待办: " + strings.Join(origParts, "；") + "\n")
		}
		if it.Description != "" {
			dClip := it.Description
			if len([]rune(dClip)) > 360 {
				dClip = string([]rune(dClip)[:360]) + "…"
			}
			sb.WriteString("   - 原始需求背景: " + strings.ReplaceAll(dClip, "\n", " ") + "\n")
		}
		for _, r := range it.Release.Repos {
			mrPart := ""
			if r.MRID != "" {
				mrPart = " MR:#" + r.MRID
			}
			sb.WriteString(fmt.Sprintf("   - 仓库:%s 分支:%s(当前:%s) 快照Commit:%s(当前HEAD:%s, 前进+%d)%s\n",
				r.Name, r.Branch, r.CurrentBranch, r.Commit, r.CurrentHead, r.AheadCommits, mrPart))
		}
		if len(it.Release.Configs) > 0 {
			sb.WriteString("   - 配置变更: " + strings.Join(it.Release.Configs, "；") + "\n")
		}
		if len(it.Release.Migrations) > 0 {
			sb.WriteString("   - SQL/脚本: " + strings.Join(it.Release.Migrations, "；") + "\n")
		}
		if len(it.Release.CustomChanges) > 0 {
			var ccParts []string
			for _, cc := range it.Release.CustomChanges {
				ccParts = append(ccParts, fmt.Sprintf("[%s] %s", cc.Category, cc.Detail))
			}
			sb.WriteString("   - 扩展变更(Kafka/ES等): " + strings.Join(ccParts, "；") + "\n")
		}
		if len(it.Release.Dependencies) > 0 {
			sb.WriteString("   - 依赖/顺序: " + strings.Join(it.Release.Dependencies, "；") + "\n")
		}
		if it.Release.Notes != "" {
			sb.WriteString("   - 备注: " + it.Release.Notes + "\n")
		}
		sumCtx := it.FullSummary
		if sumCtx == "" {
			sumCtx = it.Summary
		}
		if len([]rune(sumCtx)) > 600 {
			sumCtx = string([]rune(sumCtx)[:600]) + "…"
		}
		if sumCtx != "" {
			sb.WriteString("   - 交付与验收摘要: " + strings.ReplaceAll(sumCtx, "\n", " ") + "\n")
		}
	}
	if len(unselected) > 0 {
		sb.WriteString("\n【本次未勾选的其余待发布任务（用于核查部分发布耦合风险）】\n")
		for _, u := range unselected {
			sb.WriteString(fmt.Sprintf("- [%s] %s (blocked=%v, files=%d)\n", u.TaskID, u.Title, u.Release.Blocked, len(u.Release.Files)))
		}
	}
	if len(base.Warnings) > 0 {
		sb.WriteString("\n【确定性预检已发现的告警】\n- " + strings.Join(base.Warnings, "\n- ") + "\n")
	}
	sb.WriteString(`
请严格返回如下 JSON（所有字段均为简体中文，简洁直接，不编造不存在的配置或仓库）：
{
  "summary": "一句话总结本次发版范围、关键变更与最大注意点",
  "warnings": ["去重后的关键风险与部分发布耦合告警（最多 8 条）"],
  "configDecisions": ["合并冲突后的最终配置裁定清单（注明最终值与生效原因）"],
  "migrationOrder": ["建议的 SQL/脚本/缓存清理执行先后顺序"],
  "verifyChecklist": ["合并去重后的生产上线回归验收检查点（最多 8 条）"]
}`)
	return sb.String()
}

func mergeAIReleaseAnalysis(base domain.ReleaseAnalysisResult, raw, engine string) (domain.ReleaseAnalysisResult, bool) {
	cleaned := strings.TrimSpace(raw)
	if idx := strings.IndexByte(cleaned, '{'); idx >= 0 {
		cleaned = cleaned[idx:]
	}
	if idx := strings.LastIndexByte(cleaned, '}'); idx >= 0 {
		cleaned = cleaned[:idx+1]
	}
	var parsed struct {
		Summary         string   `json:"summary"`
		Warnings        []string `json:"warnings"`
		ConfigDecisions []string `json:"configDecisions"`
		MigrationOrder  []string `json:"migrationOrder"`
		VerifyChecklist []string `json:"verifyChecklist"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return base, false
	}
	if strings.TrimSpace(parsed.Summary) != "" {
		base.Summary = strings.TrimSpace(parsed.Summary)
	}
	if len(parsed.Warnings) > 0 {
		base.Warnings = relDedupeStrings(append(parsed.Warnings, base.Warnings...), 16)
	}
	if len(parsed.ConfigDecisions) > 0 {
		base.ConfigDecisions = relDedupeStrings(parsed.ConfigDecisions, 16)
	}
	if len(parsed.MigrationOrder) > 0 {
		base.MigrationOrder = relDedupeStrings(parsed.MigrationOrder, 16)
	}
	if len(parsed.VerifyChecklist) > 0 {
		base.VerifyChecklist = relDedupeStrings(parsed.VerifyChecklist, 16)
	}
	base.Engine = engine
	base.TechMarkdown = renderReleaseTechMarkdown(base, nil)
	base.AnnouncementMarkdown = renderReleaseAnnouncementMarkdown(base, nil)
	return base, true
}

func renderReleaseTechMarkdown(res domain.ReleaseAnalysisResult, chosen []domain.ReleaseItemView) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# 生产发布清单 · %s\n\n", res.ScopeLabel))
	sb.WriteString(fmt.Sprintf("> 生成时间：%s · 分析引擎：%s\n\n", res.GeneratedAt.Local().Format("2006-01-02 15:04"), res.Engine))
	sb.WriteString("**总览**：" + res.Summary + "\n\n")

	if len(res.Warnings) > 0 {
		sb.WriteString("## ⚠️ 发版风险与更新提醒\n")
		for _, w := range res.Warnings {
			sb.WriteString("- " + w + "\n")
		}
		sb.WriteString("\n")
	}
	if len(res.ConfigDecisions) > 0 {
		sb.WriteString("## ⚙️ 配置覆盖最终裁定\n")
		for _, c := range res.ConfigDecisions {
			sb.WriteString("- " + c + "\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("## 🚀 按服务/仓库发布明细\n")
	for _, rp := range res.RepoPlans {
		sb.WriteString(fmt.Sprintf("### %s\n", rp.Repo))
		meta := []string{}
		if rp.Branch != "" {
			meta = append(meta, "分支：`"+rp.Branch+"`")
		}
		if rp.LatestCommit != "" {
			meta = append(meta, "最新 Commit：`"+rp.LatestCommit+"`")
		}
		if len(rp.MRs) > 0 {
			meta = append(meta, "MR："+strings.Join(rp.MRs, ", "))
		}
		if rp.StaleCommits > 0 {
			meta = append(meta, fmt.Sprintf("快照后前进 `+%d` 提交", rp.StaleCommits))
		}
		if len(meta) > 0 {
			sb.WriteString("- " + strings.Join(meta, " · ") + "\n")
		}
		if len(rp.OriginLabels) > 0 {
			sb.WriteString("- 关联待办：" + strings.Join(rp.OriginLabels, "；") + "\n")
		}
		if len(rp.TaskTitles) > 0 {
			sb.WriteString("- 包含任务：" + strings.Join(rp.TaskTitles, "；") + "\n")
		}
		if len(rp.Configs) > 0 {
			sb.WriteString("- 配置变更：\n")
			for _, c := range rp.Configs {
				sb.WriteString("  - " + c + "\n")
			}
		}
		if len(rp.Migrations) > 0 {
			sb.WriteString("- SQL / 脚本：\n")
			for _, m := range rp.Migrations {
				sb.WriteString("  - " + m + "\n")
			}
		}
		if len(rp.CustomChanges) > 0 {
			sb.WriteString("- 扩展变更（中间件 / 基础设施）：\n")
			for _, cc := range rp.CustomChanges {
				sb.WriteString(fmt.Sprintf("  - [%s] %s\n", cc.Category, cc.Detail))
			}
		}
		if len(rp.Dependencies) > 0 {
			sb.WriteString("- 依赖 / 顺序：" + strings.Join(rp.Dependencies, "；") + "\n")
		}
		sb.WriteString("\n")
	}
	if len(res.MigrationOrder) > 0 {
		sb.WriteString("## 🗄️ SQL / 脚本执行顺序\n")
		for i, m := range res.MigrationOrder {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, m))
		}
		sb.WriteString("\n")
	}
	if len(res.VerifyChecklist) > 0 {
		sb.WriteString("## ✅ 线上回归验证要点\n")
		for _, v := range res.VerifyChecklist {
			sb.WriteString("- [ ] " + v + "\n")
		}
		sb.WriteString("\n")
	}
	_ = chosen
	return strings.TrimSpace(sb.String())
}

func renderReleaseAnnouncementMarkdown(res domain.ReleaseAnalysisResult, chosen []domain.ReleaseItemView) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("【生产发布通告】本次计划发布 %d 项更新：\n", len(res.SelectedTaskIDs)))
	idx := 1
	seen := map[string]bool{}
	for _, rp := range res.RepoPlans {
		for _, title := range rp.TaskTitles {
			if seen[title] {
				continue
			}
			seen[title] = true
			sb.WriteString(fmt.Sprintf("%d. %s\n", idx, title))
			idx++
		}
	}
	if len(res.VerifyChecklist) > 0 {
		sb.WriteString("\n上线后重点核验：\n")
		for i, v := range res.VerifyChecklist {
			if i >= 5 {
				break
			}
			sb.WriteString("- " + v + "\n")
		}
	}
	_ = chosen
	return strings.TrimSpace(sb.String())
}

func relIsPlaceholderBranch(br string) bool {
	s := strings.TrimSpace(br)
	return s == "" || strings.Contains(s, "需人工确认") || strings.Contains(s, "分支名未提供") || strings.Contains(s, "worktree 分支")
}

func (s *Scheduler) extractVerifyConclusion(ctx context.Context, vt domain.Task, explicit string) string {
	if c := strings.TrimSpace(explicit); c != "" {
		if len([]rune(c)) > 6000 {
			return string([]rune(c)[:6000]) + "\n…"
		}
		return c
	}
	if vt.Release != nil {
		if c := strings.TrimSpace(vt.Release.VerifiedSummary); c != "" {
			if len([]rune(c)) > 6000 {
				return string([]rune(c)[:6000]) + "\n…"
			}
			return c
		}
	}
	if c := strings.TrimSpace(vt.Summary); c != "" {
		if len([]rune(c)) > 6000 {
			return string([]rune(c)[:6000]) + "\n…"
		}
		return c
	}
	if s != nil && s.store != nil {
		if scr, err := s.store.GetTaskScreen(ctx, vt.ID); err == nil && strings.TrimSpace(scr) != "" {
			clean := strings.TrimSpace(scr)
			rs := []rune(clean)
			if len(rs) > 1800 {
				clean = string(rs[len(rs)-1800:])
			}
			return clean
		}
	}
	return ""
}

// resolveReleaseRepoDir maps a ReleaseRepoEntry to an existing local directory on this host,
// consulting repo.Dir first, then local_repo_mappings via RepoCanonicalID, then taskRepoPath,
// and finally cfgRepos by repository name so cross-host release checks work seamlessly.
func resolveReleaseRepoDir(repo domain.ReleaseRepoEntry, taskRepoPath string, canonicalToLocal map[string]string, cfgRepos []domain.RepoEntry) (string, bool) {
	dir := strings.TrimSpace(repo.Dir)
	if dir != "" {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return filepath.Clean(dir), true
		}
	}
	if cid := strings.ToLower(strings.TrimSpace(repo.RepoCanonicalID)); cid != "" && len(canonicalToLocal) > 0 {
		if mapped := strings.TrimSpace(canonicalToLocal[cid]); mapped != "" {
			if st, err := os.Stat(mapped); err == nil && st.IsDir() {
				return filepath.Clean(mapped), true
			}
		}
	}
	if rp := strings.TrimSpace(taskRepoPath); rp != "" {
		if strings.TrimSpace(repo.Name) != "" {
			cand := filepath.Join(rp, repo.Name)
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				return filepath.Clean(cand), true
			}
		}
		if st, err := os.Stat(rp); err == nil && st.IsDir() {
			return filepath.Clean(rp), true
		}
	}
	if name := strings.TrimSpace(repo.Name); name != "" && len(cfgRepos) > 0 {
		for _, cr := range cfgRepos {
			cp := strings.TrimSpace(cr.Path)
			if cp == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(cr.Name), name) || strings.EqualFold(filepath.Base(filepath.Clean(cp)), name) {
				if st, err := os.Stat(cp); err == nil && st.IsDir() {
					return filepath.Clean(cp), true
				}
			}
		}
	}
	if dir != "" {
		return filepath.Clean(dir), false
	}
	return "", false
}

func (s *Scheduler) syncSourceItemsFromVerify(ctx context.Context, verifyTaskID string, targetIDs []string, refreshGit, markVerified bool) (int, int) {
	if s == nil || s.store == nil || len(targetIDs) == 0 {
		return 0, 0
	}
	now := time.Now().UTC()

	uniqueIDs := make([]string, 0, len(targetIDs))
	seen := make(map[string]bool, len(targetIDs))
	for _, rawID := range targetIDs {
		sid := strings.TrimSpace(rawID)
		if sid == "" || seen[sid] {
			continue
		}
		seen[sid] = true
		uniqueIDs = append(uniqueIDs, sid)
	}
	if len(uniqueIDs) == 0 {
		return 0, 0
	}

	type liveGitInfo struct {
		branch string
		head   string
		ok     bool
	}
	liveCache := map[string]liveGitInfo{}
	resolvedDirMap := map[string]string{}

	// Pre-resolve repo dirs and run git probes concurrently BEFORE entering SQLite write transactions!
	if refreshGit {
		canonicalToLocal := s.loadCanonicalRepoMap(ctx)
		cfg, _ := s.store.LoadSettings(ctx)
		uniqueDirs := map[string]string{}
		for _, sid := range uniqueIDs {
			meta, mErr := s.store.GetTaskMeta(ctx, sid)
			if mErr != nil || meta == nil || meta.Release == nil || meta.Release.Stage != domain.ReleaseStagePendingProd || relIsDeployOrVerifyTask(meta.Release) {
				continue
			}
			for _, repo := range meta.Release.Repos {
				rk := strings.TrimSpace(repo.Dir) + "\x00" + strings.TrimSpace(repo.Name) + "\x00" + strings.TrimSpace(meta.RepoPath)
				if _, done := resolvedDirMap[rk]; done {
					continue
				}
				if dir, exists := resolveReleaseRepoDir(repo, meta.RepoPath, canonicalToLocal, cfg.Repos); exists && dir != "" {
					resolvedDirMap[rk] = dir
					uniqueDirs[strings.ToLower(dir)] = dir
				} else {
					resolvedDirMap[rk] = ""
				}
			}
		}
		if len(uniqueDirs) > 0 {
			dirsToInvalidate := make([]string, 0, len(uniqueDirs))
			for _, d := range uniqueDirs {
				dirsToInvalidate = append(dirsToInvalidate, d)
			}
			relInvalidateGitHeadCache(dirsToInvalidate...)

			probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			const maxWorkers = 6
			jobs := make(chan [2]string, len(uniqueDirs))
			for dk, d := range uniqueDirs {
				jobs <- [2]string{dk, d}
			}
			close(jobs)
			var mu sync.Mutex
			var wg sync.WaitGroup
			wCount := maxWorkers
			if len(uniqueDirs) < wCount {
				wCount = len(uniqueDirs)
			}
			for w := 0; w < wCount; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for job := range jobs {
						br, hd, ok := relGitBranchAndHead(probeCtx, job[1])
						mu.Lock()
						liveCache[job[0]] = liveGitInfo{branch: br, head: hd, ok: ok}
						mu.Unlock()
					}
				}()
			}
			wg.Wait()
			cancel()
		}
	}

	synced := 0
	refreshedRepos := 0
	for _, sid := range uniqueIDs {
		var itemSynced bool
		var itemRepoBump int
		_, err := s.store.UpdateTask(ctx, sid, func(cur *domain.Task) (bool, error) {
			if cur.Release == nil || cur.Release.Stage != domain.ReleaseStagePendingProd || relIsDeployOrVerifyTask(cur.Release) {
				return false, nil
			}
			mutated := false
			if refreshGit && len(cur.Release.Repos) > 0 {
				reposCopy := make([]domain.ReleaseRepoEntry, len(cur.Release.Repos))
				copy(reposCopy, cur.Release.Repos)
				for i := range reposCopy {
					rk := strings.TrimSpace(reposCopy[i].Dir) + "\x00" + strings.TrimSpace(reposCopy[i].Name) + "\x00" + strings.TrimSpace(cur.RepoPath)
					dir := resolvedDirMap[rk]
					if dir == "" {
						continue
					}
					live := liveCache[strings.ToLower(dir)]
					if !live.ok || live.head == "" {
						continue
					}
					sameOrPlaceholderBranch := relIsPlaceholderBranch(reposCopy[i].Branch) ||
						(live.branch != "" && live.branch != "HEAD" && strings.EqualFold(strings.TrimSpace(reposCopy[i].Branch), live.branch))
					if sameOrPlaceholderBranch {
						changedRepo := false
						if live.branch != "" && live.branch != "HEAD" && !strings.EqualFold(strings.TrimSpace(reposCopy[i].Branch), live.branch) {
							reposCopy[i].Branch = live.branch
							changedRepo = true
						}
						if !strings.EqualFold(strings.TrimSpace(reposCopy[i].Commit), live.head) {
							reposCopy[i].Commit = live.head
							changedRepo = true
						}
						reposCopy[i].CurrentBranch = live.branch
						reposCopy[i].CurrentHead = live.head
						reposCopy[i].AheadCommits = 0
						reposCopy[i].DriftWarning = ""
						if changedRepo {
							itemRepoBump++
							mutated = true
						}
					}
				}
				cur.Release.Repos = reposCopy
			}
			if markVerified {
				if !cur.Release.VerifiedByUser || len(cur.Release.ExtractWarnings) > 0 || cur.Release.VerifyTaskID != verifyTaskID {
					mutated = true
				}
				cur.Release.VerifiedByUser = true
				cur.Release.ExtractWarnings = nil
				cur.Release.VerifyTaskID = verifyTaskID
				tCopy := now
				cur.Release.VerifiedAt = &tCopy
				itemSynced = true
			} else if itemRepoBump > 0 {
				itemSynced = true
			}
			if mutated {
				cur.Release.UpdatedAt = now
				cur.UpdatedAt = now
			}
			return mutated, nil
		})
		if err == nil && (itemSynced || itemRepoBump > 0) {
			synced++
			refreshedRepos += itemRepoBump
		}
	}
	return synced, refreshedRepos
}

func (s *Scheduler) filterPendingScopeIDs(ctx context.Context, ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	all, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return ids
	}
	byID := make(map[string]domain.Task, len(all))
	for _, t := range all {
		byID[t.ID] = t
	}
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if t, ok := byID[id]; ok && t.Release != nil && t.Release.Stage == domain.ReleaseStagePendingProd && !t.Release.Blocked {
			out = append(out, id)
		}
	}
	return out
}

// SyncReleaseVerifyResult syncs a completed/reviewed verify task's conclusion & live git snapshots back to its
// linked pending release items, and optionally promotes directly to a linked production deploy task or round N+1 re-verify.
func (s *Scheduler) SyncReleaseVerifyResult(ctx context.Context, req domain.SyncReleaseVerifyRequest) (*domain.SyncReleaseVerifyResult, error) {
	vid := strings.TrimSpace(req.VerifyTaskID)
	if vid == "" {
		return nil, errors.New("verifyTaskId 不能为空")
	}
	vt, err := s.store.GetTask(ctx, vid)
	if err != nil {
		return nil, err
	}
	if vt == nil || vt.Release == nil || vt.Release.DeployMode != "verify" {
		return nil, errors.New("目标任务不是发版前核对任务")
	}
	outcome := strings.ToLower(strings.TrimSpace(req.Outcome))
	if req.CreateReverifyTask {
		outcome = "issues"
	} else if outcome != "issues" {
		outcome = "passed"
	}
	conclusion := s.extractVerifyConclusion(ctx, *vt, req.Conclusion)
	targetIDs := req.SourceTaskIDs
	if len(targetIDs) == 0 {
		targetIDs = s.filterPendingScopeIDs(ctx, vt.Release.SourceTaskIDs)
	}
	batch := strings.TrimSpace(req.Batch)
	if batch == "" {
		batch = strings.TrimSpace(vt.Release.Batch)
	}
	repoPath := strings.TrimSpace(req.RepoPath)
	if repoPath == "" {
		repoPath = strings.TrimSpace(vt.RepoPath)
	}

	now := time.Now().UTC()
	res := &domain.SyncReleaseVerifyResult{Conclusion: conclusion}

	if outcome == "passed" {
		refreshGit := true
		if req.RefreshGitSnapshots != nil {
			refreshGit = *req.RefreshGitSnapshots
		}
		markVerified := true
		if req.MarkSourcesVerified != nil {
			markVerified = *req.MarkSourcesVerified
		}
		res.SyncedCount, res.RefreshedRepoCount = s.syncSourceItemsFromVerify(ctx, vt.ID, targetIDs, refreshGit, markVerified)

		closeVerify := true
		if req.CloseVerifyTask != nil {
			closeVerify = *req.CloseVerifyTask
		}
		updatedVT, uErr := s.store.UpdateTask(ctx, vt.ID, func(cur *domain.Task) (bool, error) {
			if cur.Release == nil {
				return false, nil
			}
			cur.Release.VerifyStatus = "passed"
			cur.Release.VerifiedSummary = conclusion
			tCopy := now
			cur.Release.VerifiedAt = &tCopy
			cur.Release.UpdatedAt = now
			if closeVerify && cur.Status == domain.StatusReview {
				cur.Status = domain.StatusDone
				cur.Phase = "核对通过"
				cur.CompletedAt = &tCopy
				cur.EndedAt = &tCopy
			}
			cur.UpdatedAt = now
			return true, nil
		})
		if uErr == nil && updatedVT != nil {
			res.VerifyTask = updatedVT
		}

		if req.CreateDeployTask {
			noResync := false
			deployTask, plan, dErr := s.CreateReleaseDeployTask(ctx, domain.CreateReleaseDeployTaskRequest{
				TaskIDs:          targetIDs,
				Mode:             "deploy",
				Batch:            batch,
				RepoPath:         repoPath,
				UseAI:            req.UseAI,
				FromVerifyTaskID: vt.ID,
				VerifyConclusion: conclusion,
				SyncVerified:     &noResync,
				GateHighRisk:     req.GateHighRisk,
			})
			if dErr != nil {
				return res, dErr
			}
			res.NextTask = deployTask
			res.Plan = &plan
			if refreshedVT, gErr := s.store.GetTask(ctx, vt.ID); gErr == nil && refreshedVT != nil {
				res.VerifyTask = refreshedVT
			}
			return res, nil
		}
		s.emit("state:changed", nil)
		return res, nil
	}

	// outcome == "issues": record findings and optionally spawn next re-verify round
	updatedVT, uErr := s.store.UpdateTask(ctx, vt.ID, func(cur *domain.Task) (bool, error) {
		if cur.Release == nil {
			return false, nil
		}
		cur.Release.VerifyStatus = "issues"
		cur.Release.VerifiedSummary = conclusion
		tCopy := now
		cur.Release.VerifiedAt = &tCopy
		cur.Release.UpdatedAt = now
		cur.UpdatedAt = now
		return true, nil
	})
	if uErr == nil && updatedVT != nil {
		res.VerifyTask = updatedVT
	}
	if req.CreateReverifyTask {
		reverifyTask, plan, rErr := s.CreateReleaseDeployTask(ctx, domain.CreateReleaseDeployTaskRequest{
			TaskIDs:          targetIDs,
			Mode:             "verify",
			Batch:            batch,
			RepoPath:         repoPath,
			UseAI:            req.UseAI,
			FromVerifyTaskID: vt.ID,
			VerifyConclusion: conclusion,
		})
		if rErr != nil {
			return res, rErr
		}
		res.NextTask = reverifyTask
		res.Plan = &plan
		if refreshedVT, gErr := s.store.GetTask(ctx, vt.ID); gErr == nil && refreshedVT != nil {
			res.VerifyTask = refreshedVT
		}
		return res, nil
	}
	s.emit("state:changed", nil)
	return res, nil
}

// CreateReleaseDeployTask creates a local StarHelm task pre-loaded with the reconciled release plan
// so the user can dispatch an agent to verify pre-release conflicts or execute production deployment.
func (s *Scheduler) CreateReleaseDeployTask(ctx context.Context, req domain.CreateReleaseDeployTaskRequest) (*domain.Task, domain.ReleaseAnalysisResult, error) {
	useAI := true
	if req.UseAI != nil {
		useAI = *req.UseAI
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "verify" {
		mode = "deploy"
	}

	var fromVerify *domain.Task
	if fvID := strings.TrimSpace(req.FromVerifyTaskID); fvID != "" {
		if t, gErr := s.store.GetTask(ctx, fvID); gErr == nil && t != nil && t.Release != nil && t.Release.DeployMode == "verify" {
			fromVerify = t
		}
	}

	scopeIDs := req.TaskIDs
	if len(scopeIDs) == 0 && fromVerify != nil && fromVerify.Release != nil {
		scopeIDs = s.filterPendingScopeIDs(ctx, fromVerify.Release.SourceTaskIDs)
	}

	// When promoting a verify run into production deploy, sync fresh git SHAs & verified flags BEFORE generating TechMarkdown!
	if mode == "deploy" && fromVerify != nil {
		doSync := true
		if req.SyncVerified != nil {
			doSync = *req.SyncVerified
		}
		if doSync {
			syncTargets := scopeIDs
			if len(syncTargets) == 0 {
				syncTargets = s.filterPendingScopeIDs(ctx, fromVerify.Release.SourceTaskIDs)
			}
			s.syncSourceItemsFromVerify(ctx, fromVerify.ID, syncTargets, true, true)
		}
	}

	var (
		plan domain.ReleaseAnalysisResult
		err  error
	)
	if req.PlanOverride != nil && len(req.PlanOverride.SelectedTaskIDs) > 0 && strings.TrimSpace(req.PlanOverride.TechMarkdown) != "" {
		plan = *req.PlanOverride
	} else {
		plan, err = s.AnalyzeReleasePlan(ctx, scopeIDs, useAI)
		if err != nil {
			return nil, domain.ReleaseAnalysisResult{}, err
		}
	}

	batch := strings.TrimSpace(req.Batch)
	if batch == "" && fromVerify != nil && fromVerify.Release != nil {
		batch = strings.TrimSpace(fromVerify.Release.Batch)
	}

	round := 1
	if fromVerify != nil && fromVerify.Release != nil {
		prevR := fromVerify.Release.VerifyRound
		if prevR < 1 {
			prevR = 1
		}
		if mode == "verify" {
			round = prevR + 1
		} else {
			round = prevR
		}
	}

	dateTag := time.Now().Format("01-02")
	prefix := "生产发布"
	actionHint := "请按以下归并后的最终生产发布清单逐项核对远端主干（先 git fetch 核验最新提交）、配置项、SQL/脚本与服务依赖，确认无遗漏与冲突后推进生产发布并完成线上验证。"
	if mode == "verify" {
		prefix = "发版前核对"
		if round > 1 {
			prefix = fmt.Sprintf("发版前核对（第 %d 轮）", round)
		}
		actionHint = "请对以下归并后的生产发布清单执行发版前核查（先 git fetch）：核验各仓库分支是否均已合入目标发布分支、是否存在代码/配置覆盖冲突、是否有未合入提交或遗漏的 SQL/配置项，暂不直接触发生产发布。\n\n请在结尾明确给出结构化结论：\n- 若无问题：写明「核对通过（可发布）」并列出最终确认的仓库/分支/Commit、配置与 SQL 清单；\n- 若有问题：列出待修复问题清单；如用户让你在本会话直接修复，修复后请重新核对并输出更新后的最终确认清单。"
	}
	title := fmt.Sprintf("%s：%s（%s）", prefix, plan.ScopeLabel, dateTag)
	if batch != "" {
		title = fmt.Sprintf("%s：%s（%d 项）", prefix, batch, len(plan.SelectedTaskIDs))
	}

	repoPath := strings.TrimSpace(req.RepoPath)
	if repoPath == "" && fromVerify != nil {
		repoPath = strings.TrimSpace(fromVerify.RepoPath)
	}
	if repoPath == "" {
		cfg, _ := s.store.LoadSettings(ctx)
		if ws := strings.TrimSpace(cfg.DefaultWorkspace); ws != "" && ws != "__noncode__" {
			repoPath = ws
		}
	}

	now := time.Now().UTC()
	var descBuilder strings.Builder
	descBuilder.WriteString(actionHint)
	carriedConclusion := ""
	if fromVerify != nil {
		carriedConclusion = s.extractVerifyConclusion(ctx, *fromVerify, req.VerifyConclusion)
		if mode == "deploy" {
			descBuilder.WriteString(fmt.Sprintf("\n\n## 发版前核对结论与最新修正（第 %d 轮 · 来源：%s）\n\n", round, fromVerify.Title))
			if carriedConclusion != "" {
				descBuilder.WriteString(carriedConclusion)
			} else {
				descBuilder.WriteString("已完成前置发版核对并同步最新仓库快照，请以核对后的最新提交与下方清单为准执行生产发布。")
			}
			if len(fromVerify.Files) > 0 {
				descBuilder.WriteString("\n\n### 核对期间修正的文件\n")
				limit := len(fromVerify.Files)
				if limit > 20 {
					limit = 20
				}
				for i := 0; i < limit; i++ {
					descBuilder.WriteString("- `" + fromVerify.Files[i].Path + "`\n")
				}
			}
		} else {
			prevR := round - 1
			if prevR < 1 {
				prevR = 1
			}
			descBuilder.WriteString(fmt.Sprintf("\n\n## 上一轮核对（第 %d 轮）结论与待复核项\n\n", prevR))
			if carriedConclusion != "" {
				descBuilder.WriteString(carriedConclusion)
			} else {
				descBuilder.WriteString("请重点复核上一轮核对中指出的问题是否均已修复并合入目标分支，同时确认无新增冲突。")
			}
		}
	}
	descBuilder.WriteString("\n\n---\n\n")
	descBuilder.WriteString(plan.TechMarkdown)

	var pipeSteps []domain.ReleasePipelineStep
	var verifyChecklist []domain.ReleaseVerifyCheckItem
	var rollbackPlan []domain.ReleaseRollbackEntry
	var gateHighRisk bool
	var estTotalSec, estRemSec int
	if mode == "deploy" {
		if req.GateHighRisk != nil {
			gateHighRisk = *req.GateHighRisk
		}
		stats := s.loadReleaseStepDurations(ctx)
		allLight, _ := s.store.ListTasksLight(ctx)
		pipeSteps = buildDeployPipelineSteps(stats, plan, gateHighRisk)
		verifyChecklist = buildVerifyChecklistItems(plan)
		rollbackPlan = buildRollbackPlanEntries(allLight, plan)
		_, _, estTotalSec, estRemSec, _, _ = computeReleasePipelineETA(pipeSteps, now)
		descBuilder.WriteString(buildDeployMarkerInstructions(pipeSteps, verifyChecklist, gateHighRisk))
	}

	deployID := "loc_" + uuid.NewString()[:8]
	canonicalScope := make([]string, 0, len(plan.SelectedTaskIDs))
	for _, sid := range plan.SelectedTaskIDs {
		if sk, sErr := s.store.ResolveSyncKeyByTaskID(ctx, sid); sErr == nil && strings.TrimSpace(sk) != "" {
			canonicalScope = append(canonicalScope, strings.TrimSpace(sk))
		} else {
			canonicalScope = append(canonicalScope, strings.TrimSpace(sid))
		}
	}
	sort.Strings(canonicalScope)
	manifestHash := syncShortHash(fmt.Sprintf("%s|%s|%d|%s|%s", mode, batch, round, dateTag, strings.Join(canonicalScope, ",")))
	deploySyncKey := "release_deploy:" + manifestHash
	releaseWBKey := "release_run:" + manifestHash
	if coord := s.activeSyncCoord(); coord != nil {
		if existingID, rErr := s.store.ResolveTaskIDBySyncKey(ctx, deploySyncKey); rErr == nil && existingID != "" {
			if existingTask, gErr := s.store.GetTask(ctx, existingID); gErr == nil && existingTask != nil &&
				existingTask.Status != domain.StatusCancelled && existingTask.Status != domain.StatusArchived {
				return existingTask, plan, nil
			}
		}
		tok, won, lErr := coord.AcquireLease(ctx, releaseWBKey, deployID, 60*time.Second)
		if !won || lErr != nil {
			return nil, plan, errors.New("其他主机正在创建相同的生产发布任务，请勿重复触发")
		}
		if tok != nil {
			defer func() {
				rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer rCancel()
				_ = coord.ReleaseLease(rCtx, tok)
			}()
		}
		if has, _ := s.store.HasWritebackKey(ctx, releaseWBKey); has {
			if existingID, rErr := s.store.ResolveTaskIDBySyncKey(ctx, deploySyncKey); rErr == nil && existingID != "" {
				if existingTask, gErr := s.store.GetTask(ctx, existingID); gErr == nil && existingTask != nil {
					return existingTask, plan, nil
				}
			}
			return nil, plan, errors.New("该生产发布清单已由其他主机创建，已自动去重跳过")
		}
	}
	verifyRefID := ""
	if fromVerify != nil {
		verifyRefID = fromVerify.ID
	}
	deployCarriedSummary := ""
	if mode == "deploy" {
		deployCarriedSummary = carriedConclusion
	}
	t := domain.Task{
		ID:          deployID,
		SyncKey:     deploySyncKey,
		ExternalID:  deployID,
		Source:      domain.SourceLocal,
		SourceLabel: "发版任务",
		Title:       title,
		Description: descBuilder.String(),
		Priority:    4,
		RepoPath:    repoPath,
		IsCodeTask:  true,
		Tags:        []string{"生产发布", dateTag},
		Status:      domain.StatusInbox,
		Phase:       "待派发",
		Release: &domain.ReleaseRecord{
			DeployMode:      mode,
			SourceTaskIDs:   plan.SelectedTaskIDs,
			Batch:           batch,
			VerifyTaskID:    verifyRefID,
			VerifyRound:     round,
			VerifiedSummary: deployCarriedSummary,
			PipelineSteps:   pipeSteps,
			VerifyChecklist: verifyChecklist,
			RollbackPlan:    rollbackPlan,
			GateHighRisk:    gateHighRisk,
			EstTotalSec:     estTotalSec,
			EstRemainingSec: estRemSec,
			UpdatedAt:       now,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.SaveTask(ctx, t); err != nil {
		return nil, plan, err
	}
	if s.activeSyncCoord() != nil {
		_ = s.store.RecordWritebackSuccess(ctx, releaseWBKey, t.ID, domain.SourceLocal, deploySyncKey, mode)
	}

	if fromVerify != nil {
		_, _ = s.store.UpdateTask(ctx, fromVerify.ID, func(cur *domain.Task) (bool, error) {
			if cur.Release == nil {
				return false, nil
			}
			tCopy := now
			if carriedConclusion != "" {
				cur.Release.VerifiedSummary = carriedConclusion
			}
			cur.Release.VerifiedAt = &tCopy
			cur.Release.UpdatedAt = now
			if mode == "deploy" {
				cur.Release.DeployTaskID = t.ID
				cur.Release.VerifyStatus = "promoted"
				if cur.Status == domain.StatusReview {
					cur.Status = domain.StatusDone
					cur.Phase = "已衔接生产发布"
					cur.CompletedAt = &tCopy
					cur.EndedAt = &tCopy
				}
			} else {
				cur.Release.VerifyStatus = "issues"
				if cur.Status == domain.StatusReview {
					cur.Status = domain.StatusDone
					cur.Phase = fmt.Sprintf("已发起第 %d 轮复核", round)
					cur.CompletedAt = &tCopy
					cur.EndedAt = &tCopy
				}
			}
			cur.UpdatedAt = now
			return true, nil
		})
	}

	s.emit("state:changed", nil)
	return &t, plan, nil
}
