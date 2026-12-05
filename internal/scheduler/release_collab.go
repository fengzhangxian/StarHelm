package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
	"starhelm/internal/sysutil"
)

var (
	collabTicketRe    = regexp.MustCompile(`\b([A-Z][A-Z0-9]{1,9}-\d{1,7})\b`)
	collabMRNumRe     = regexp.MustCompile(`(?i)(?:MR|PR|merge\s+request|pull\s+request)\s*#?(\d{1,7})\b|!(\d{1,7})\b`)
	collabCommitHexRe = regexp.MustCompile(`^[0-9a-fA-F]{6,40}$`)
	relMRURLNumRe     = regexp.MustCompile(`/(?:change|merge_requests)/(\d{1,8})(?:[/?#]|$)`)
	collabAdoptMu     sync.Mutex
)

func isSafeGitRefToken(ref string) bool {
	s := strings.TrimSpace(ref)
	if s == "" || strings.HasPrefix(s, "-") || strings.Contains(s, "..") || strings.ContainsAny(s, " \t\r\n~^:?*[\\") {
		return false
	}
	return true
}

func resolveCollabRepoDir(r domain.ReleaseRepoEntry, taskRepoPath string, cfgRepos []domain.RepoEntry) (string, string) {
	hasGit := func(p string) bool {
		if p == "" {
			return false
		}
		_, err := os.Stat(filepath.Join(p, ".git"))
		return err == nil
	}
	name := strings.TrimSpace(r.Name)
	dir := strings.TrimSpace(r.Dir)
	if dir != "" {
		dir = filepath.Clean(dir)
		if !hasGit(dir) {
			dir = ""
		}
	}
	if dir == "" && strings.TrimSpace(taskRepoPath) != "" {
		base := filepath.Clean(strings.TrimSpace(taskRepoPath))
		if name != "" && hasGit(filepath.Join(base, name)) {
			dir = filepath.Join(base, name)
		} else if hasGit(base) {
			dir = base
		}
	}
	// Fallback: match repo name against configured local repos (handles cleaned-up worktrees!)
	if dir == "" && name != "" {
		for _, cr := range cfgRepos {
			cp := filepath.Clean(strings.TrimSpace(cr.Path))
			if cp == "" || !hasGit(cp) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(cr.Name), name) || strings.EqualFold(filepath.Base(cp), name) {
				dir = cp
				break
			}
		}
	}
	if name == "" && dir != "" {
		name = filepath.Base(dir)
	}
	return dir, name
}

type collabRepoTarget struct {
	Name            string
	Dir             string
	PreferredBranch string
	LastProdCommit  string
	FromPending     bool
}

type collabCommitInfo struct {
	FullSHA string
	Short   string
	Author  string
	Email   string
	Time    time.Time
	Subject string
	Files   []string
}

// ScanReleaseCollab automatically discovers colleague-authored or otherwise uncaptured changes that belong
// in the upcoming production release across:
//   1) Local Git branch diffs (auto-detecting each repo's active/default branch & last release baseline — zero hardcoded branch names)
//   2) Yunxiao Codeup recently merged MRs & Projex post-test/accepted team work items (auto-detecting workflow statuses)
func (s *Scheduler) ScanReleaseCollab(ctx context.Context, includeAllRepos bool, fetchRemote bool) (domain.ReleaseCollabScanResult, error) {
	return s.scanReleaseCollabInternal(ctx, includeAllRepos, fetchRemote, true, nil)
}

func (s *Scheduler) scanReleaseCollabInternal(ctx context.Context, includeAllRepos bool, fetchRemote bool, includeYunxiao bool, repoFilter map[string]bool) (domain.ReleaseCollabScanResult, error) {
	now := time.Now().UTC()
	out := domain.ReleaseCollabScanResult{
		Candidates: []domain.ReleaseCollabCandidate{},
		ScannedAt:  now,
	}
	if s == nil || s.store == nil {
		return out, errors.New("调度器未初始化")
	}
	scanCtx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()

	tasks, err := s.store.ListTasks(scanCtx)
	if err != nil {
		return out, err
	}
	cfg, _ := s.store.LoadSettings(scanCtx)

	// Build fast dedupe index of everything already tracked in pending_prod or released_prod
	knownSHAs := map[string]bool{}
	knownRepoMRs := map[string]bool{} // lower(repo)#mrID
	knownBareMRs := map[string]bool{} // #mrID (used ONLY when repo name is absent on either side)
	knownMRURLs := map[string]bool{}
	knownExtIDs := map[string]bool{}
	knownCollabIDs := map[string]bool{}
	knownPendingTitles := map[string]bool{} // pending_prod titles ONLY (never let old released titles drop new work!)

	recordSHA := func(sha string) {
		c := strings.ToLower(strings.TrimSpace(sha))
		if len(c) < 7 {
			return
		}
		knownSHAs[c] = true
		knownSHAs[c[:7]] = true
		if len(c) >= 8 {
			knownSHAs[c[:8]] = true
		}
	}

	isKnownMR := func(repoName, mrID, mrURL string) bool {
		if u := strings.ToLower(strings.TrimSpace(mrURL)); u != "" && knownMRURLs[u] {
			return true
		}
		num := strings.TrimPrefix(strings.TrimSpace(mrID), "#")
		if num == "" {
			return false
		}
		rn := strings.ToLower(strings.TrimSpace(repoName))
		if rn != "" {
			if knownRepoMRs[rn+"#"+num] {
				return true
			}
			// Only fall back to bare MR match if a known entry lacked a repo name
			return knownBareMRs["no_repo#"+num]
		}
		return knownBareMRs["#"+num]
	}

	repoTargets := map[string]*collabRepoTarget{} // lower(dir) -> target
	lastProdByDir := map[string]struct {
		commit string
		ts     time.Time
	}{}

	for _, t := range tasks {
		if t.Release == nil || t.Release.Stage == domain.ReleaseStageNone {
			continue
		}
		if cid := strings.TrimSpace(t.Release.CollabCandidateID); cid != "" {
			knownCollabIDs[strings.ToLower(cid)] = true
		}
		if rawEID := strings.ToLower(strings.TrimSpace(t.ExternalID)); rawEID != "" {
			knownCollabIDs["yx_wi:"+rawEID] = true
			if !relIsOpaqueOrInternalID(rawEID) {
				knownExtIDs[rawEID] = true
			}
		}
		for _, m := range collabTicketRe.FindAllStringSubmatch(t.SourceLabel+" "+t.Title, -1) {
			if len(m) > 1 {
				knownExtIDs[strings.ToLower(m[1])] = true
			}
		}
		if t.Release.Stage == domain.ReleaseStagePendingProd {
			if ttl := strings.ToLower(strings.TrimSpace(t.Title)); ttl != "" {
				knownPendingTitles[ttl] = true
			}
		}
		for _, sub := range t.Subtasks {
			for _, m := range collabTicketRe.FindAllStringSubmatch(sub.SourceLbl+" "+sub.Title, -1) {
				if len(m) > 1 {
					knownExtIDs[strings.ToLower(m[1])] = true
				}
			}
		}

		for _, r := range t.Release.Repos {
			recordSHA(r.Commit)
			for _, extraSHA := range r.Commits {
				recordSHA(extraSHA)
			}
			if num := strings.TrimPrefix(strings.TrimSpace(r.MRID), "#"); num != "" {
				rn := strings.ToLower(strings.TrimSpace(r.Name))
				if rn != "" {
					knownRepoMRs[rn+"#"+num] = true
				} else {
					knownBareMRs["no_repo#"+num] = true
				}
				knownBareMRs["#"+num] = true
			}
			if u := strings.ToLower(strings.TrimSpace(r.MRURL)); u != "" {
				knownMRURLs[u] = true
			}
			dir, name := resolveCollabRepoDir(r, t.RepoPath, cfg.Repos)
			if dir == "" {
				continue
			}
			dk := strings.ToLower(dir)
			if t.Release.Stage == domain.ReleaseStageReleasedProd && strings.TrimSpace(r.Commit) != "" {
				ts := t.Release.UpdatedAt
				if t.Release.ReleasedAt != nil {
					ts = *t.Release.ReleasedAt
				}
				if prev, ok := lastProdByDir[dk]; !ok || ts.After(prev.ts) {
					lastProdByDir[dk] = struct {
						commit string
						ts     time.Time
					}{commit: strings.TrimSpace(r.Commit), ts: ts}
				}
			}
			if t.Release.Stage == domain.ReleaseStagePendingProd {
				tgt := repoTargets[dk]
				if tgt == nil {
					tgt = &collabRepoTarget{Name: name, Dir: dir, FromPending: true}
					repoTargets[dk] = tgt
				}
				if tgt.PreferredBranch == "" && isSafeGitRefToken(r.Branch) && !strings.EqualFold(r.Branch, "HEAD") {
					tgt.PreferredBranch = strings.TrimSpace(r.Branch)
				}
			}
		}
	}

	// Optionally expand scan to all configured local repos (catches repos only modified by colleagues!)
	if includeAllRepos {
		for _, rp := range cfg.Repos {
			dir := filepath.Clean(strings.TrimSpace(rp.Path))
			if dir == "" || dir == "." {
				continue
			}
			dk := strings.ToLower(dir)
			if _, exists := repoTargets[dk]; exists {
				continue
			}
			if _, stErr := os.Stat(filepath.Join(dir, ".git")); stErr != nil {
				continue
			}
			name := strings.TrimSpace(rp.Name)
			if name == "" {
				name = filepath.Base(dir)
			}
			repoTargets[dk] = &collabRepoTarget{
				Name: name,
				Dir:  dir,
			}
		}
	}

	targets := make([]*collabRepoTarget, 0, len(repoTargets))
	for dk, tgt := range repoTargets {
		if len(repoFilter) > 0 && !repoFilter[strings.ToLower(strings.TrimSpace(tgt.Name))] && !repoFilter[dk] {
			continue
		}
		if lp, ok := lastProdByDir[dk]; ok {
			tgt.LastProdCommit = lp.commit
		}
		targets = append(targets, tgt)
	}
	// Prioritize pending repos first, cap at 16 to keep scans fast
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].FromPending != targets[j].FromPending {
			return targets[i].FromPending
		}
		return strings.ToLower(targets[i].Name) < strings.ToLower(targets[j].Name)
	})
	if len(targets) > 16 {
		targets = targets[:16]
	}
	out.ScannedRepos = len(targets)

	var (
		mu         sync.Mutex
		gitCands   []domain.ReleaseCollabCandidate
		yxCands    []domain.ReleaseCollabCandidate
		warnings   []string
		sourcesHit []string
		wg         sync.WaitGroup
	)

	// Layer 1: Local Git branch uncaptured commit radar
	if len(targets) > 0 {
		sourcesHit = append(sourcesHit, "Git 分支对比")
		sem := make(chan struct{}, 4)
		for _, tgt := range targets {
			wg.Add(1)
			go func(rt *collabRepoTarget) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				cands, warn := scanSingleRepoCollabGit(scanCtx, *rt, fetchRemote, knownSHAs, isKnownMR, knownExtIDs)
				mu.Lock()
				gitCands = append(gitCands, cands...)
				if warn != "" {
					warnings = append(warnings, warn)
				}
				mu.Unlock()
			}(tgt)
		}
	}

	// Layer 2: Yunxiao Codeup merged MRs + Projex team accepted work items (if configured)
	if includeYunxiao && sources.IsSourceConfigured(cfg, string(domain.SourceYunxiao)) {
		sourcesHit = append(sourcesHit, "云效协同")
		wg.Add(1)
		go func() {
			defer wg.Done()
			yc, yw := sources.FetchYunxiaoCollabCandidates(scanCtx, cfg, 14)
			mu.Lock()
			yxCands = append(yxCands, yc...)
			warnings = append(warnings, yw...)
			mu.Unlock()
		}()
	}

	wg.Wait()

	// Merge & deduplicate Layer 1 (Git) + Layer 2 (Yunxiao) across SHAs, MR IDs, and ticket IDs
	merged := make([]domain.ReleaseCollabCandidate, 0, len(gitCands)+len(yxCands))
	seenByKey := map[string]int{}
	seenTicketIdx := map[string]int{}
	seenMRIdx := map[string]int{}
	seenSHAIdx := map[string]int{}

	extractCandTickets := func(c domain.ReleaseCollabCandidate) []string {
		var keys []string
		if ext := strings.ToLower(strings.TrimSpace(c.ExternalID)); ext != "" && !strings.HasPrefix(ext, "mr #") && !relIsOpaqueOrInternalID(ext) {
			keys = append(keys, ext)
		}
		if m := collabTicketRe.FindStringSubmatch(c.Title); len(m) > 1 {
			keys = append(keys, strings.ToLower(m[1]))
		}
		return keys
	}

	addCand := func(c domain.ReleaseCollabCandidate) {
		idKey := strings.ToLower(strings.TrimSpace(c.ID))
		if idKey != "" && knownCollabIDs[idKey] {
			return
		}
		candTickets := extractCandTickets(c)
		for _, tk := range candTickets {
			if knownExtIDs[tk] {
				return
			}
		}
		if isKnownMR(c.RepoName, c.MRID, c.MRURL) {
			return
		}
		if c.Title != "" && knownPendingTitles[strings.ToLower(strings.TrimSpace(c.Title))] {
			return
		}
		if len(c.Commits) > 0 {
			allKnown := true
			for _, sha := range c.Commits {
				low := strings.ToLower(sha)
				if !knownSHAs[low] && (len(low) < 7 || !knownSHAs[low[:7]]) {
					allKnown = false
					break
				}
			}
			if allKnown {
				return
			}
		}

		// Cross-layer enrichment: match by ID, MR (repo#mrId), ticket ID (ExternalID OR Title), or SHA!
		matchIdx := -1
		if idKey != "" {
			if idx, ok := seenByKey[idKey]; ok {
				matchIdx = idx
			}
		}
		if matchIdx < 0 && c.MRID != "" {
			mrKey := strings.ToLower(strings.TrimSpace(c.RepoName)) + "#" + strings.TrimPrefix(strings.TrimSpace(c.MRID), "#")
			if idx, ok := seenMRIdx[mrKey]; ok {
				matchIdx = idx
			}
		}
		if matchIdx < 0 {
			for _, tk := range candTickets {
				if idx, ok := seenTicketIdx[tk]; ok {
					matchIdx = idx
					break
				}
			}
		}
		if matchIdx < 0 {
			for _, sha := range c.Commits {
				k := strings.ToLower(sha)
				if len(k) > 7 {
					k = k[:7]
				}
				if idx, ok := seenSHAIdx[k]; ok {
					matchIdx = idx
					break
				}
			}
		}

		if matchIdx >= 0 {
			cur := &merged[matchIdx]
			if cur.SourceURL == "" && c.SourceURL != "" {
				cur.SourceURL = c.SourceURL
			}
			if cur.MRID == "" && c.MRID != "" {
				cur.MRID = strings.TrimPrefix(strings.TrimSpace(c.MRID), "#")
			}
			if cur.MRURL == "" && c.MRURL != "" {
				cur.MRURL = c.MRURL
			}
			if cur.ExternalID == "" && c.ExternalID != "" {
				cur.ExternalID = c.ExternalID
			}
			if cur.Contributor == "" && c.Contributor != "" {
				cur.Contributor = c.Contributor
			}
			if c.IsColleague {
				cur.IsColleague = true
			}
			if len(cur.Files) == 0 && len(c.Files) > 0 {
				cur.Files = c.Files
			}
			cur.Commits = relDedupeStrings(append(cur.Commits, c.Commits...), 24)
			if len(cur.Summary) < len(c.Summary) {
				cur.Summary = c.Summary
			}
			return
		}

		idx := len(merged)
		merged = append(merged, c)
		if idKey != "" {
			seenByKey[idKey] = idx
		}
		if c.MRID != "" {
			mrKey := strings.ToLower(strings.TrimSpace(c.RepoName)) + "#" + strings.TrimPrefix(strings.TrimSpace(c.MRID), "#")
			seenMRIdx[mrKey] = idx
		}
		for _, tk := range candTickets {
			seenTicketIdx[tk] = idx
		}
		for _, sha := range c.Commits {
			k := strings.ToLower(sha)
			if len(k) > 7 {
				k = k[:7]
			}
			if k != "" {
				seenSHAIdx[k] = idx
			}
		}
	}

	for _, c := range gitCands {
		addCand(c)
	}
	for _, c := range yxCands {
		addCand(c)
	}

	// Sort: colleagues first, then newest first
	sort.SliceStable(merged, func(i, j int) bool {
		if merged[i].IsColleague != merged[j].IsColleague {
			return merged[i].IsColleague
		}
		return merged[i].DetectedAt.After(merged[j].DetectedAt)
	})
	if len(merged) > 40 {
		merged = merged[:40]
	}

	out.Candidates = merged
	out.ScannedSources = sourcesHit
	if scanCtx.Err() != nil {
		warnings = append(warnings, "部分仓库或远端接口扫描超时，当前展示已完成扫描的结果")
	}
	out.Warnings = relDedupeStrings(warnings, 6)
	return out, nil
}

func scanSingleRepoCollabGit(
	ctx context.Context,
	rt collabRepoTarget,
	fetchRemote bool,
	knownSHAs map[string]bool,
	isKnownMR func(repoName, mrID, mrURL string) bool,
	knownExtIDs map[string]bool,
) ([]domain.ReleaseCollabCandidate, string) {
	if ctx.Err() != nil {
		return nil, ""
	}
	runGit := func(timeout time.Duration, args ...string) (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		gCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(gCtx, "git", append([]string{"-C", rt.Dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
		sysutil.ConfigureCmdLifecycle(cmd)
		raw, err := cmd.Output()
		return strings.TrimSpace(string(raw)), err
	}

	// Resolve remote dynamically (prefer tracking remote or first configured remote, fallback origin)
	remoteName := "origin"
	if remList, err := runGit(2*time.Second, "remote"); err == nil && remList != "" {
		rems := strings.Fields(remList)
		hasOrigin := false
		for _, rm := range rems {
			if rm == "origin" {
				hasOrigin = true
				break
			}
		}
		if !hasOrigin && len(rems) > 0 && isSafeGitRefToken(rems[0]) {
			remoteName = rems[0]
		}
	}

	warnMsg := ""
	if fetchRemote {
		if _, fErr := runGit(7*time.Second, "fetch", "--no-tags", "--quiet", "--", remoteName); fErr != nil && ctx.Err() == nil {
			warnMsg = fmt.Sprintf("仓库 %s 远端拉取未成功，已按本地最新分支对比", rt.Name)
		}
	}

	// 1. Dynamically detect local git user identity (zero hardcoding!)
	selfName, _ := runGit(2*time.Second, "config", "user.name")
	selfEmail, _ := runGit(2*time.Second, "config", "user.email")
	isSelfCommit := func(author, email string) bool {
		if selfEmail != "" && strings.EqualFold(strings.TrimSpace(email), strings.TrimSpace(selfEmail)) {
			return true
		}
		if selfName != "" && strings.EqualFold(strings.TrimSpace(author), strings.TrimSpace(selfName)) {
			return true
		}
		return false
	}

	// 2. Dynamically resolve target branch/ref (zero hardcoded branch names, strictly validated!)
	targetBranch := strings.TrimSpace(rt.PreferredBranch)
	if !isSafeGitRefToken(targetBranch) {
		targetBranch = ""
	}
	targetRef := ""
	refExists := func(ref string) bool {
		if !isSafeGitRefToken(ref) {
			return false
		}
		_, err := runGit(2*time.Second, "rev-parse", "--verify", "--quiet", ref)
		return err == nil
	}
	if targetBranch != "" {
		if refExists("refs/remotes/" + remoteName + "/" + targetBranch) {
			targetRef = "refs/remotes/" + remoteName + "/" + targetBranch
		} else if refExists("refs/heads/" + targetBranch) {
			targetRef = "refs/heads/" + targetBranch
		}
	}
	if targetRef == "" {
		if headSym, err := runGit(2*time.Second, "symbolic-ref", "--short", "refs/remotes/"+remoteName+"/HEAD"); err == nil && isSafeGitRefToken(headSym) {
			targetRef = headSym
			targetBranch = strings.TrimPrefix(headSym, remoteName+"/")
		}
	}
	if targetRef == "" {
		if curBr, err := runGit(2*time.Second, "rev-parse", "--abbrev-ref", "HEAD"); err == nil && isSafeGitRefToken(curBr) && curBr != "HEAD" {
			targetBranch = curBr
			if refExists("refs/remotes/" + remoteName + "/" + curBr) {
				targetRef = "refs/remotes/" + remoteName + "/" + curBr
			} else {
				targetRef = "refs/heads/" + curBr
			}
		} else {
			targetRef = "HEAD"
			targetBranch = ""
		}
	}

	// 3. Dynamically resolve baseline (validated last released prod commit -> latest reachable Git tag -> 14d window)
	baselineDesc := "近 14 天"
	baselineRef := ""
	if lp := strings.TrimSpace(rt.LastProdCommit); collabCommitHexRe.MatchString(lp) {
		if _, err := runGit(2*time.Second, "merge-base", "--is-ancestor", "--", lp, targetRef); err == nil {
			baselineRef = lp
			shortBase := lp
			if len(shortBase) > 8 {
				shortBase = shortBase[:8]
			}
			baselineDesc = "上次已发生产 " + shortBase
		}
	}
	if baselineRef == "" {
		if tag, err := runGit(2*time.Second, "describe", "--tags", "--abbrev=0", "--end-of-options", targetRef); err == nil && isSafeGitRefToken(tag) {
			if cntStr, cErr := runGit(2*time.Second, "rev-list", "--count", "--end-of-options", tag+".."+targetRef, "--"); cErr == nil {
				cnt, _ := strconv.Atoi(strings.TrimSpace(cntStr))
				if cnt == 0 {
					// Target ref is right on the latest release tag -> zero unreleased commits!
					return nil, warnMsg
				}
				if cnt > 0 && cnt <= 100 {
					baselineRef = tag
					baselineDesc = "最近标签 " + tag
				}
			}
		}
	}

	prettyFmt := "--pretty=format:__STARHELM_COMMIT__%H%x1f%h%x1f%an%x1f%ae%x1f%aI%x1f%s"
	var logArgs []string
	if baselineRef != "" {
		logArgs = []string{"-c", "core.quotepath=false", "log", "--no-merges", "-n", "35", "--date=iso-strict", "--name-only", prettyFmt, "--end-of-options", baselineRef + ".." + targetRef, "--"}
	} else {
		logArgs = []string{"-c", "core.quotepath=false", "log", "--no-merges", "-n", "35", "--since=14 days ago", "--date=iso-strict", "--name-only", prettyFmt, "--end-of-options", targetRef, "--"}
	}

	rawLog, err := runGit(6*time.Second, logArgs...)
	if err != nil {
		if warnMsg == "" && ctx.Err() == nil {
			warnMsg = fmt.Sprintf("仓库 %s 提交日志读取失败", rt.Name)
		}
		return nil, warnMsg
	}
	if rawLog == "" {
		return nil, warnMsg
	}

	// Parse commits using ASCII Unit Separator (\x1f) so author names containing '|' never corrupt fields
	var commits []collabCommitInfo
	var cur *collabCommitInfo
	for _, line := range strings.Split(strings.ReplaceAll(rawLog, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "__STARHELM_COMMIT__") {
			if cur != nil {
				commits = append(commits, *cur)
			}
			parts := strings.SplitN(strings.TrimPrefix(line, "__STARHELM_COMMIT__"), "\x1f", 6)
			if len(parts) < 6 {
				cur = nil
				continue
			}
			ts, _ := time.Parse(time.RFC3339, strings.TrimSpace(parts[4]))
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			cur = &collabCommitInfo{
				FullSHA: strings.TrimSpace(parts[0]),
				Short:   strings.TrimSpace(parts[1]),
				Author:  strings.TrimSpace(parts[2]),
				Email:   strings.TrimSpace(parts[3]),
				Time:    ts.UTC(),
				Subject: strings.TrimSpace(parts[5]),
			}
			continue
		}
		if cur != nil {
			f := strings.TrimSpace(line)
			if f != "" {
				cur.Files = append(cur.Files, f)
			}
		}
	}
	if cur != nil {
		commits = append(commits, *cur)
	}

	// Filter already-known commits & group remaining commits intelligently by ticketID / MR# / author
	type groupBucket struct {
		key         string
		author      string
		isColleague bool
		ticketID    string
		mrID        string
		commits     []collabCommitInfo
	}
	buckets := map[string]*groupBucket{}
	var order []string

	for _, c := range commits {
		lowFull := strings.ToLower(c.FullSHA)
		lowShort := strings.ToLower(c.Short)
		if knownSHAs[lowFull] || knownSHAs[lowShort] || (len(lowFull) >= 7 && knownSHAs[lowFull[:7]]) || (len(lowFull) >= 8 && knownSHAs[lowFull[:8]]) {
			continue
		}
		ticket := ""
		if m := collabTicketRe.FindStringSubmatch(c.Subject); len(m) > 1 {
			ticket = strings.ToUpper(m[1])
			if knownExtIDs[strings.ToLower(ticket)] {
				continue
			}
		}
		mrID := ""
		if m := collabMRNumRe.FindStringSubmatch(c.Subject); len(m) > 1 {
			if m[1] != "" {
				mrID = m[1]
			} else if len(m) > 2 && m[2] != "" {
				mrID = m[2]
			}
			if mrID != "" && isKnownMR(rt.Name, mrID, "") {
				continue
			}
		}

		isColleague := !isSelfCommit(c.Author, c.Email)
		// For repos NOT in pending list, only surface colleagues' commits (avoid noisy unrelated local branches of user)
		if !rt.FromPending && !isColleague {
			continue
		}

		gKey := ""
		if ticket != "" {
			gKey = "ticket:" + ticket
		} else if mrID != "" {
			gKey = "mr:" + mrID
		} else {
			gKey = "author:" + strings.ToLower(c.Author)
		}
		b := buckets[gKey]
		if b == nil {
			b = &groupBucket{
				key:         gKey,
				author:      c.Author,
				isColleague: isColleague,
				ticketID:    ticket,
				mrID:        mrID,
			}
			buckets[gKey] = b
			order = append(order, gKey)
		}
		if isColleague {
			b.isColleague = true
		}
		b.commits = append(b.commits, c)
	}

	var out []domain.ReleaseCollabCandidate
	displayBranch := fallbackStr(targetBranch, "当前提交")
	for _, k := range order {
		b := buckets[k]
		if len(b.commits) == 0 {
			continue
		}
		var shas []string
		var files []string
		var subjects []string
		latest := b.commits[0].Time
		for _, c := range b.commits {
			shas = append(shas, c.Short)
			files = append(files, c.Files...)
			subjects = append(subjects, fmt.Sprintf("- `%s` %s（%s）", c.Short, c.Subject, c.Author))
			if c.Time.After(latest) {
				latest = c.Time
			}
		}
		files = relDedupeStrings(files, 30)
		configs, migs, customCh := collabInferChangesFromFiles(files)

		title := b.commits[0].Subject
		if len(b.commits) > 1 && b.ticketID == "" && b.mrID == "" {
			title = fmt.Sprintf("%s 等 %d 项提交（%s）", title, len(b.commits), rt.Name)
		}
		extID := b.ticketID
		if extID == "" && b.mrID != "" {
			extID = "MR #" + b.mrID
		}
		reason := fmt.Sprintf("分支 %s 相对%s存在 %d 个未登记提交", displayBranch, baselineDesc, len(b.commits))
		if b.isColleague {
			reason = fmt.Sprintf("同事 %s 在 %s 分支有 %d 个未纳入清单的提交（相对%s）", b.author, displayBranch, len(b.commits), baselineDesc)
		}
		out = append(out, domain.ReleaseCollabCandidate{
			ID:            fmt.Sprintf("git:%s:%s", strings.ToLower(rt.Name), shas[0]),
			Source:        "git",
			SourceLabel:   "Git 未登记提交",
			Contributor:   b.author,
			Title:         title,
			Summary:       strings.Join(subjects, "\n"),
			ExternalID:    extID,
			RepoName:      rt.Name,
			RepoDir:       rt.Dir,
			Branch:        targetBranch,
			MRID:          b.mrID,
			Commits:       shas,
			Files:         files,
			Configs:       configs,
			Migrations:    migs,
			CustomChanges: customCh,
			DetectedAt:    latest,
			Reason:        reason,
			IsColleague:   b.isColleague,
		})
	}
	return out, warnMsg
}

func collabInferChangesFromFiles(files []string) (configs []string, migrations []string, custom []domain.ReleaseCustomChange) {
	for _, f := range files {
		low := strings.ToLower(filepath.ToSlash(strings.TrimSpace(f)))
		base := strings.ToLower(filepath.Base(low))
		switch {
		case strings.HasSuffix(low, ".sql") || strings.Contains(low, "/migration") || strings.Contains(low, "flyway") || strings.Contains(low, "liquibase"):
			migrations = append(migrations, "SQL/迁移文件："+f)
		case strings.HasPrefix(base, "application") && (strings.HasSuffix(base, ".yml") || strings.HasSuffix(base, ".yaml") || strings.HasSuffix(base, ".properties")) ||
			strings.HasPrefix(base, ".env") || strings.Contains(low, "apollo"):
			configs = append(configs, "配置文件变更："+f)
		case strings.Contains(low, "dockerfile") || strings.Contains(low, "/k8s/") || strings.Contains(low, "/helm/") || strings.Contains(low, "deployment.yaml"):
			custom = append(custom, domain.ReleaseCustomChange{Category: "K8s/容器", Detail: f})
		case strings.Contains(low, "nginx") && strings.HasSuffix(low, ".conf"):
			custom = append(custom, domain.ReleaseCustomChange{Category: "Nginx/网关", Detail: f})
		}
	}
	return relDedupeStrings(configs, 12), relDedupeStrings(migrations, 12), relDedupeCustomChanges(custom, 10)
}

// detectUncapturedCollabWarnings runs a fast local-only Git check (scoped strictly to chosen repos, no network fetch)
// inside AnalyzeReleasePlan so the user gets an immediate alert if colleagues merged commits onto the same release branch.
func (s *Scheduler) detectUncapturedCollabWarnings(ctx context.Context, chosen []domain.ReleaseItemView, _ domain.ReleaseCenterView) []string {
	if s == nil || len(chosen) == 0 {
		return nil
	}
	chosenRepos := map[string]bool{}
	for _, it := range chosen {
		for _, r := range it.Release.Repos {
			if n := strings.ToLower(strings.TrimSpace(r.Name)); n != "" {
				chosenRepos[n] = true
			}
			if d := strings.ToLower(filepath.Clean(strings.TrimSpace(r.Dir))); d != "" && d != "." {
				chosenRepos[d] = true
			}
		}
	}
	if len(chosenRepos) == 0 {
		return nil
	}
	quickCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	scan, err := s.scanReleaseCollabInternal(quickCtx, false, false, false, chosenRepos)
	if err != nil || len(scan.Candidates) == 0 {
		return nil
	}
	var warns []string
	for _, c := range scan.Candidates {
		if !c.IsColleague || c.Source != "git" || strings.TrimSpace(c.RepoName) == "" {
			continue
		}
		warns = append(warns, fmt.Sprintf("协同遗漏预警：仓库 %s（%s）存在同事「%s」未纳入清单的提交「%s」（%s），发版时可能随分支一并上线",
			c.RepoName, fallbackStr(c.Branch, "当前分支"), fallbackStr(c.Contributor, "未知"), c.Title, strings.Join(c.Commits, ",")))
		if len(warns) >= 5 {
			break
		}
	}
	return warns
}

// AdoptReleaseCollab converts a discovered collaborative candidate into a pending_prod release item in one click.
func (s *Scheduler) AdoptReleaseCollab(ctx context.Context, cand domain.ReleaseCollabCandidate, batch string) (*domain.Task, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("调度器未初始化")
	}
	title := strings.TrimSpace(cand.Title)
	if title == "" {
		return nil, errors.New("协同候选项缺少标题")
	}
	collabAdoptMu.Lock()
	defer collabAdoptMu.Unlock()

	// Idempotency guard: if already adopted into pending_prod or released_prod, return existing task
	if cid := strings.TrimSpace(cand.ID); cid != "" {
		if tasks, err := s.store.ListTasks(ctx); err == nil {
			for i := range tasks {
				t := &tasks[i]
				if t.Release != nil && t.Release.Stage != domain.ReleaseStageNone && strings.EqualFold(t.Release.CollabCandidateID, cid) {
					return t, nil
				}
			}
		}
	}

	now := time.Now().UTC()
	var repos []domain.ReleaseRepoEntry
	if strings.TrimSpace(cand.RepoName) != "" || strings.TrimSpace(cand.RepoDir) != "" {
		commits := relDedupeStrings(cand.Commits, 24)
		firstSHA := ""
		if len(commits) > 0 {
			firstSHA = commits[0]
		}
		branchVal := strings.TrimSpace(cand.Branch)
		if strings.EqualFold(branchVal, "HEAD") {
			branchVal = ""
		}
		repos = append(repos, domain.ReleaseRepoEntry{
			Name:    strings.TrimSpace(cand.RepoName),
			Dir:     strings.TrimSpace(cand.RepoDir),
			Branch:  branchVal,
			Commit:  firstSHA,
			Commits: commits,
			MRID:    strings.TrimPrefix(strings.TrimSpace(cand.MRID), "#"),
			MRURL:   strings.TrimSpace(cand.MRURL),
			Files:   relDedupeStrings(cand.Files, 30),
		})
	}
	contributor := strings.TrimSpace(cand.Contributor)
	srcLabel := strings.TrimSpace(cand.SourceLabel)
	if srcLabel == "" {
		srcLabel = "协同变更"
	}
	if contributor != "" {
		srcLabel = "协同 · " + contributor
	}
	summaryParts := []string{}
	if cand.Reason != "" {
		summaryParts = append(summaryParts, cand.Reason)
	}
	if strings.TrimSpace(cand.Summary) != "" {
		summaryParts = append(summaryParts, strings.TrimSpace(cand.Summary))
	}

	rec := domain.ReleaseRecord{
		Stage:             domain.ReleaseStagePendingProd,
		Batch:             strings.TrimSpace(batch),
		ManualEntry:       true,
		Collaborative:     true,
		Contributor:       contributor,
		CollabCandidateID: strings.TrimSpace(cand.ID),
		Repos:             repos,
		Files:             relDedupeStrings(cand.Files, 30),
		Configs:           relDedupeStrings(cand.Configs, 24),
		Migrations:        relDedupeStrings(cand.Migrations, 24),
		CustomChanges:     relDedupeCustomChanges(cand.CustomChanges, 24),
		ExtractSource:     "collab:" + strings.TrimSpace(cand.Source),
		UserEdited:        true,
		StagedAt:          &now,
		UpdatedAt:         now,
	}

	t := domain.Task{
		ID:              "rel_" + uuid.NewString()[:8],
		Title:           title,
		Description:     strings.TrimSpace(cand.Summary),
		Summary:         strings.Join(summaryParts, "\n\n"),
		Source:          domain.SourceLocal,
		SourceLabel:     srcLabel,
		ExternalID:      strings.TrimSpace(cand.ExternalID),
		SourceURL:       strings.TrimSpace(cand.SourceURL),
		SourceRequester: contributor,
		RepoPath:        strings.TrimSpace(cand.RepoDir),
		BranchName:      strings.TrimSpace(cand.Branch),
		Status:          domain.StatusDone,
		Phase:           "待发生产",
		Priority:        2,
		IsCodeTask:      true,
		Release:         &rec,
		CompletedAt:     &now,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.store.SaveTask(ctx, t); err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return &t, nil
}

// ParseReleaseCollabText uses AI (honoring ForceAI + AIEngine selection) to extract a structured release
// manifest draft from a colleague's DingTalk message, MR description, or ticket snippet.
func (s *Scheduler) ParseReleaseCollabText(ctx context.Context, req domain.ParseReleaseCollabTextRequest) (*domain.ParseReleaseCollabTextResult, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, errors.New("请先粘贴同事发来的发版说明、工单或 MR 信息")
	}
	if s == nil || s.store == nil {
		return nil, errors.New("调度器未初始化")
	}
	cfg, cfgErr := s.store.LoadSettings(ctx)
	if cfgErr != nil && req.ForceAI {
		return nil, fmt.Errorf("读取配置失败：%w", cfgErr)
	}
	stations := s.intelSnapshotStations()

	if !intelHasReadyAI(cfg, stations) {
		if req.ForceAI {
			return nil, errors.New("当前没有可用的 AI 引擎，无法执行强制 AI 解析")
		}
		return parseCollabTextByRules(text), nil
	}

	pref := strings.TrimSpace(req.AIEngine)
	pinned := pref != "" && !strings.EqualFold(pref, "auto")
	strict := pinned && req.StrictEngine
	if !pinned {
		pref = intelPreferredEngine(cfg)
	}
	timeout := 45 * time.Second
	totalBudget := timeout + 6*time.Second
	if !strict {
		totalBudget = timeout*2 + 8*time.Second
	}
	aiCtx, cancel := context.WithTimeout(ctx, totalBudget)
	defer cancel()

	prompt := `请将以下同事发来的协同发版说明/聊天消息/工单内容，提炼成结构化生产发布清单。
要求：
1. 绝不编造原文不存在的仓库、分支、Commit、MR、配置或 SQL。
2. 准确识别提交人/负责人（contributor）；如原文未提及则留空。
3. 除代码工程(repos)、配置中心(configs)、SQL迁移(migrations)外，Kafka/ES/Redis/K8s/Nginx/定时任务等基础设施变更全部归入 customChanges。
4. 只输出严格合法的 JSON 对象（不要 markdown 代码块）：
{
  "title": "简明清晰的发布项标题",
  "contributor": "同事姓名（无则空字符串）",
  "batch": "版本号或批次（无则空字符串）",
  "repos": [{"name": "工程名", "branch": "分支", "commit": "短SHA", "mrId": "数字ID", "mrUrl": "链接"}],
  "configs": ["配置变更"],
  "migrations": ["SQL或迁移脚本"],
  "customChanges": [{"category": "Kafka", "detail": "变更明细"}],
  "dependencies": ["发布顺序或服务依赖"],
  "verifyPoints": ["线上回归验证要点"],
  "notes": "其他备注或灰度说明"
}

【原文内容】
` + text

	raw, engine, aiErr := sources.RunUnifiedHelperAI(aiCtx, cfg, stations, sources.HelperAIOptions{
		PreferredEngine:  pref,
		StrictEngine:     strict,
		SystemPrompt:     "你是严谨的发布工程专家，擅长将同事口头或聊天中的发版说明准确解析为标准 JSON 发布清单。",
		UserPrompt:       prompt,
		Temperature:      0.1,
		Timeout:          timeout,
		BackgroundBudget: false,
	})
	if aiErr != nil || strings.TrimSpace(raw) == "" {
		if req.ForceAI {
			msg := "AI 未返回有效内容"
			if aiErr != nil {
				msg = aiErr.Error()
			}
			return nil, fmt.Errorf("强制 AI 解析失败：%s", msg)
		}
		r := parseCollabTextByRules(text)
		r.Fallback = true
		return r, nil
	}

	cleaned := strings.TrimSpace(raw)
	if idx := strings.IndexByte(cleaned, '{'); idx >= 0 {
		cleaned = cleaned[idx:]
	}
	if idx := strings.LastIndexByte(cleaned, '}'); idx >= 0 {
		cleaned = cleaned[:idx+1]
	}
	var parsed domain.ParseReleaseCollabTextResult
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		if req.ForceAI {
			return nil, fmt.Errorf("AI（%s）返回内容不是有效 JSON，请重试或切换模型", strings.TrimSpace(engine))
		}
		r := parseCollabTextByRules(text)
		r.Fallback = true
		return r, nil
	}
	parsed.Title = strings.TrimSpace(parsed.Title)
	if parsed.Title == "" {
		parsed.Title = firstCleanTextLine(text, 60)
	}
	parsed.Contributor = strings.TrimSpace(parsed.Contributor)
	parsed.Batch = strings.TrimSpace(parsed.Batch)
	var cleanRepos []domain.ReleaseRepoEntry
	seenRepo := map[string]bool{}
	for _, r := range parsed.Repos {
		rn := strings.TrimSpace(r.Name)
		br := strings.TrimSpace(r.Branch)
		if rn == "" && br == "" {
			continue
		}
		rk := strings.ToLower(rn + "|" + br)
		if seenRepo[rk] {
			continue
		}
		seenRepo[rk] = true
		sha := strings.TrimSpace(r.Commit)
		if len(sha) > 8 {
			sha = sha[:8]
		}
		cleanRepos = append(cleanRepos, domain.ReleaseRepoEntry{
			Name:   rn,
			Branch: br,
			Commit: sha,
			MRID:   strings.TrimPrefix(strings.TrimSpace(r.MRID), "#"),
			MRURL:  strings.TrimSpace(r.MRURL),
		})
	}
	parsed.Repos = cleanRepos
	parsed.Configs = relDedupeStrings(parsed.Configs, 24)
	parsed.Migrations = relDedupeStrings(parsed.Migrations, 24)
	parsed.CustomChanges = relDedupeCustomChanges(parsed.CustomChanges, 24)
	parsed.Dependencies = relDedupeStrings(parsed.Dependencies, 16)
	parsed.VerifyPoints = relDedupeStrings(parsed.VerifyPoints, 16)
	parsed.Notes = strings.TrimSpace(parsed.Notes)
	parsed.Engine = strings.TrimSpace(engine)
	return &parsed, nil
}

func firstCleanTextLine(text string, maxRunes int) string {
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if c := relCleanMarkdownLine(l); c != "" {
			if maxRunes > 0 && len([]rune(c)) > maxRunes {
				return string([]rune(c)[:maxRunes]) + "…"
			}
			return c
		}
	}
	return ""
}

func parseCollabTextByRules(text string) *domain.ParseReleaseCollabTextResult {
	return &domain.ParseReleaseCollabTextResult{
		Title:         firstCleanTextLine(text, 60),
		Configs:       relExtractLinesByPatternSafe(text, relConfigLineRe, 12, true),
		Migrations:    relExtractLinesByPatternSafe(text, relMigLineRe, 12, true),
		CustomChanges: relExtractCustomChanges(text),
		Dependencies:  relExtractLinesByPatternSafe(text, relDepLineRe, 8, true),
		VerifyPoints:  relExtractLinesByPattern(text, relVerifyLineRe, 8),
		Notes:         "",
		Engine:        "本地规则解析",
		Fallback:      true,
	}
}

func fallbackStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}
