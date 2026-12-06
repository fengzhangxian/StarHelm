package agents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var orcaSSOTResumeUUIDRe = regexp.MustCompile(`(?i)(?:--conversation|--resume|\bresume)\s+["']?([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})["']?`)

const orcaTranscriptCacheMaxEntries = 24

type orcaTranscriptCacheEntry struct {
	filePath       string
	resumeUUID     string
	fileSize       int64
	modTimeUnix    int64
	mainStr        string
	lastUUIDTry    time.Time
	lastResolveTry time.Time
	lastAccess     time.Time
}

type orcaTranscriptSSOTStore struct {
	mu      sync.Mutex
	entries map[string]*orcaTranscriptCacheEntry
}

var globalOrcaTranscriptSSOT = &orcaTranscriptSSOTStore{
	entries: map[string]*orcaTranscriptCacheEntry{},
}

func (s *orcaTranscriptSSOTStore) evictOverflowLocked(keepKey string) {
	for len(s.entries) > orcaTranscriptCacheMaxEntries {
		var oldestKey string
		var oldestAt time.Time
		for k, e := range s.entries {
			if k == keepKey {
				continue
			}
			if oldestKey == "" || e.lastAccess.Before(oldestAt) {
				oldestKey = k
				oldestAt = e.lastAccess
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.entries, oldestKey)
	}
}

// ClearOrcaTranscriptCacheForKey drops cached transcript state for a task/terminal (used in tests or on session reset).
func ClearOrcaTranscriptCacheForKey(key string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	globalOrcaTranscriptSSOT.mu.Lock()
	delete(globalOrcaTranscriptSSOT.entries, key)
	globalOrcaTranscriptSSOT.mu.Unlock()
}

func preformatOrcaTranscriptMain(transcriptLines []string) string {
	end := len(transcriptLines)
	for end > 0 && strings.TrimSpace(transcriptLines[end-1]) == "" {
		end--
	}
	if end == 0 {
		return ""
	}
	return formatOrcaTranscriptScreen(transcriptLines[:end])
}

func composePreformattedTranscriptWithLiveDock(mainStr, liveScreen string) string {
	if mainStr == "" {
		return ""
	}
	liveScreen = strings.TrimSpace(liveScreen)
	if liveScreen == "" {
		return mainStr
	}

	curLines := strings.Split(liveScreen, "\n")
	curMain, curFooter := splitOrcaScreenFooter(curLines)

	// Extract optional single-frame live transient widget from the very tail of curMain:
	// 1) A live trailing interactive Question widget (hidden by frontend when activeCheckpoint intercepts it,
	//    rendered as fallback when external modal did NOT intercept it; disappears cleanly once answered).
	// 2) Otherwise, an active 1-2 line Braille spinner or in-flight `● Running`/`● Calling` status indicator.
	trailingLive := extractOrcaTrailingQuestionBlock(curMain)
	if len(trailingLive) == 0 {
		trailingLive = extractOrcaTrailingLiveStatus(curMain)
	}
	cleanFooter := cleanOrcaSingleFrameFooter(curFooter)
	if len(trailingLive) == 0 && len(cleanFooter) == 0 {
		return mainStr
	}

	tailLines := make([]string, 0, len(trailingLive)+len(cleanFooter)+1)
	if len(trailingLive) > 0 {
		tailLines = append(tailLines, "")
		tailLines = append(tailLines, trailingLive...)
	}
	if len(cleanFooter) > 0 {
		tailLines = append(tailLines, cleanFooter...)
	}
	tailStr := formatOrcaTranscriptScreen(tailLines)
	if tailStr == "" {
		return mainStr
	}
	if len(trailingLive) > 0 {
		return mainStr + "\n\n" + tailStr
	}
	return mainStr + "\n" + tailStr
}

// ComposeOrcaTranscriptScreen builds the authoritative Single-Source-of-Truth (SSOT) terminal display
// by combining pure structured JSONL transcript lines with ONLY single-frame transient live chrome
// (live bottom footer dock, optional live trailing Question TUI when currently active, or a 1-2 line
// active Braille spinner / running tool indicator). It NEVER stitches viewport main-body text onto
// transcript history, structurally eliminating viewport-diff duplications.
func ComposeOrcaTranscriptScreen(transcriptLines []string, liveScreen string) string {
	mainStr := preformatOrcaTranscriptMain(transcriptLines)
	return composePreformattedTranscriptWithLiveDock(mainStr, liveScreen)
}

// extractOrcaTrailingQuestionBlock returns a live interactive Question TUI widget ONLY if it sits
// at the very bottom of curMain (nothing substantive after it). Returns nil otherwise.
func extractOrcaTrailingQuestionBlock(curMain []string) []string {
	if len(curMain) < 2 {
		return nil
	}
	plainTrim := func(s string) string {
		if strings.IndexByte(s, 0x1b) >= 0 {
			s = orcaAnsiRe.ReplaceAllString(s, "")
		}
		tr := strings.TrimSpace(s)
		if strings.HasPrefix(tr, "│") && strings.HasSuffix(tr, "│") && len(tr) >= len("││") {
			tr = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(tr, "│"), "│"))
		} else if strings.HasPrefix(tr, "║") && strings.HasSuffix(tr, "║") && len(tr) >= len("║║") {
			tr = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(tr, "║"), "║"))
		}
		return tr
	}
	// Trim trailing blanks/box borders from curMain view
	end := len(curMain)
	for end > 0 {
		t := plainTrim(curMain[end-1])
		if t == "" || isOrcaBoxBorderLine(t) {
			end--
		} else {
			break
		}
	}
	if end < 2 {
		return nil
	}
	// Scan backward up to 36 lines for a Question header whose block reaches the very bottom `end`
	minScan := max(0, end-36)
	for i := end - 2; i >= minScan; i-- {
		tr := plainTrim(curMain[i])
		if !orcaTUIQuestionHeaderRe.MatchString(tr) {
			continue
		}
		endIdx := i
		hasOpt := false
		hasTuiMarker := false
		for j := i + 1; j < len(curMain) && j-i <= 36; j++ {
			tj := plainTrim(curMain[j])
			if tj == "" {
				continue
			}
			if isOrcaBoxBorderLine(tj) {
				endIdx = j
				if hasTuiMarker {
					break
				}
				continue
			}
			if orcaTUIQuestionNavHintRe.MatchString(tj) {
				hasTuiMarker = true
				endIdx = j
				if j+1 < len(curMain) && isOrcaBoxBorderLine(plainTrim(curMain[j+1])) {
					endIdx = j + 1
				}
				break
			}
			if orcaTUIQuestionOptRe.MatchString(tj) {
				hasOpt = true
				if strings.HasPrefix(tj, ">") || strings.HasPrefix(tj, "❯") || strings.Contains(tj, "Write-in...") || strings.Contains(tj, "(Recommended)") || strings.Contains(tj, "[ ]") || strings.Contains(tj, "[x]") {
					hasTuiMarker = true
				}
				endIdx = j
				continue
			}
			if strings.HasPrefix(tj, "● ") || strings.HasPrefix(tj, "○ ") || strings.HasPrefix(tj, "▸ ") || strings.HasPrefix(tj, "▾ ") || isOrcaBrailleSpinnerLine(tj) || isOrcaLiveStepsHeaderLine(tj) || orcaTUIQuestionHeaderRe.MatchString(tj) {
				break
			}
			if !hasOpt && j-i <= 6 {
				endIdx = j
				continue
			}
			if hasOpt && !strings.HasPrefix(tj, "> ") && !strings.HasPrefix(tj, "❯ ") {
				endIdx = j
				continue
			}
			break
		}
		if !hasOpt || !hasTuiMarker {
			continue
		}
		// Must truly be at the trailing bottom of curMain (no substantive lines after endIdx)
		substantiveAfter := false
		for m := endIdx + 1; m < len(curMain); m++ {
			tm := plainTrim(curMain[m])
			if tm != "" && !isOrcaBoxBorderLine(tm) {
				substantiveAfter = true
				break
			}
		}
		if substantiveAfter {
			continue
		}
		startIdx := i
		for k := i - 1; k >= max(0, i-4); k-- {
			tk := plainTrim(curMain[k])
			if tk == "" || isOrcaBoxBorderLine(tk) || strings.EqualFold(tk, "Question") {
				startIdx = k
			} else {
				break
			}
		}
		for startIdx < endIdx && plainTrim(curMain[startIdx]) == "" {
			startIdx++
		}
		return append([]string(nil), curMain[startIdx:endIdx+1]...)
	}
	return nil
}

// extractOrcaTrailingLiveStatus extracts ONLY a 1-2 line active spinner / in-flight tool call
// sitting at the very tail of curMain (never completed replies or historical prose).
func extractOrcaTrailingLiveStatus(curMain []string) []string {
	plainTrim := func(s string) string {
		if strings.IndexByte(s, 0x1b) >= 0 {
			s = orcaAnsiRe.ReplaceAllString(s, "")
		}
		return strings.TrimSpace(s)
	}
	end := len(curMain)
	for end > 0 && plainTrim(curMain[end-1]) == "" {
		end--
	}
	if end == 0 {
		return nil
	}
	lastIdx := end - 1
	lastTr := plainTrim(curMain[lastIdx])
	if isOrcaBrailleSpinnerLine(lastTr) || isOrcaActiveRunningCmdLine(lastTr) || isOrcaActiveCallingToolLine(lastTr) || isOrcaLiveStepsHeaderLine(lastTr) {
		return []string{curMain[lastIdx]}
	}
	// Handle 2-line wrapped Braille spinner (e.g. `⠇ Analyzing...\n  across target items.... 6s`)
	if lastIdx >= 1 && isOrcaWrappedSpinnerCont(lastTr) {
		prevTr := plainTrim(curMain[lastIdx-1])
		if isOrcaBrailleSpinnerLine(prevTr) {
			return []string{curMain[lastIdx-1], curMain[lastIdx]}
		}
	}
	return nil
}

// cleanOrcaSingleFrameFooter ensures a single live frame's footer never contains stacked `⋮ N more` or
// duplicate checklist blocks before composing onto transcript history.
func cleanOrcaSingleFrameFooter(footer []string) []string {
	if len(footer) == 0 {
		return nil
	}
	cleaned := collapseOrcaLiveChecklistDuplicates(footer)
	out := make([]string, 0, len(cleaned))
	prevMore := false
	for _, ln := range cleaned {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
		if isOrcaChecklistMoreLine(tr) {
			if prevMore {
				continue
			}
			prevMore = true
			out = append(out, ln)
			continue
		}
		if tr != "" {
			prevMore = false
		}
		out = append(out, ln)
	}
	return out
}

// ResolveOrcaTranscriptScreen resolves (and stat-caches) the authoritative local JSONL transcript for an
// Orca terminal session and composes it with the single-frame live footer dock from `liveScreen`.
// Fast path when cached & file unchanged: ~0.01ms (single os.Stat, zero disk reads, zero subprocesses).
func ResolveOrcaTranscriptScreen(ctx context.Context, exePath, termID, taskID, resumeCmd, liveScreen string) (string, bool) {
	taskID = strings.TrimSpace(taskID)
	termID = strings.TrimSpace(termID)
	resumeCmd = strings.TrimSpace(resumeCmd)
	cacheKey := taskID
	if cacheKey == "" {
		cacheKey = termID
	}
	if cacheKey == "" {
		cacheKey = resumeCmd
	}
	if cacheKey == "" {
		return "", false
	}

	var curUUID string
	if m := orcaSSOTResumeUUIDRe.FindStringSubmatch(resumeCmd); len(m) >= 2 {
		curUUID = strings.ToLower(strings.TrimSpace(m[1]))
	}

	now := time.Now()
	globalOrcaTranscriptSSOT.mu.Lock()
	ent := globalOrcaTranscriptSSOT.entries[cacheKey]
	if ent == nil {
		ent = &orcaTranscriptCacheEntry{}
		globalOrcaTranscriptSSOT.entries[cacheKey] = ent
	}
	ent.lastAccess = now
	globalOrcaTranscriptSSOT.evictOverflowLocked(cacheKey)
	// If resumeCmd switched to a brand-new conversation UUID (e.g. /clear), drop the stale filePath immediately!
	if curUUID != "" && ent.resumeUUID != "" && curUUID != ent.resumeUUID {
		ent.filePath = ""
		ent.fileSize = 0
		ent.modTimeUnix = 0
		ent.mainStr = ""
		ent.lastUUIDTry = time.Time{}
		ent.lastResolveTry = time.Time{}
	}
	cachedPath := ent.filePath
	cachedSize := ent.fileSize
	cachedMod := ent.modTimeUnix
	cachedMainStr := ent.mainStr
	lastUUIDTry := ent.lastUUIDTry
	lastTry := ent.lastResolveTry
	globalOrcaTranscriptSSOT.mu.Unlock()

	// Fast path 1: We already locked onto a transcript file -> stat-check only + O(1) preformatted mainStr concat!
	if cachedPath != "" {
		upgraded := upgradeToFullTranscriptPath(cachedPath)
		if fi, err := os.Stat(upgraded); err == nil && !fi.IsDir() && fi.Size() > 0 {
			if upgraded == cachedPath && fi.Size() == cachedSize && fi.ModTime().UnixNano() == cachedMod && cachedMainStr != "" {
				return composePreformattedTranscriptWithLiveDock(cachedMainStr, liveScreen), true
			}
			if lines := parseAgentTranscriptLines(ctx, upgraded); len(lines) > 0 {
				if mainStr := preformatOrcaTranscriptMain(lines); mainStr != "" {
					globalOrcaTranscriptSSOT.mu.Lock()
					if curEnt := globalOrcaTranscriptSSOT.entries[cacheKey]; curEnt != nil {
						curEnt.filePath = upgraded
						if curUUID != "" {
							curEnt.resumeUUID = curUUID
						}
						curEnt.fileSize = fi.Size()
						curEnt.modTimeUnix = fi.ModTime().UnixNano()
						curEnt.mainStr = mainStr
						curEnt.lastAccess = time.Now()
					}
					globalOrcaTranscriptSSOT.mu.Unlock()
					return composePreformattedTranscriptWithLiveDock(mainStr, liveScreen), true
				}
			}
		} else {
			// File vanished (deleted/rotated) -> clear cached path and allow rediscovery
			globalOrcaTranscriptSSOT.mu.Lock()
			if curEnt := globalOrcaTranscriptSSOT.entries[cacheKey]; curEnt != nil && curEnt.filePath == cachedPath {
				curEnt.filePath = ""
				curEnt.mainStr = ""
			}
			globalOrcaTranscriptSSOT.mu.Unlock()
		}
	}

	// Tier 0 (0.05ms, zero subprocesses, throttled 1s on miss): Direct UUID path lookup from resumeCmd
	if curUUID != "" && (lastUUIDTry.IsZero() || time.Since(lastUUIDTry) >= time.Second) {
		globalOrcaTranscriptSSOT.mu.Lock()
		if curEnt := globalOrcaTranscriptSSOT.entries[cacheKey]; curEnt != nil {
			curEnt.lastUUIDTry = time.Now()
		}
		globalOrcaTranscriptSSOT.mu.Unlock()
		if fp, lines := resolveOrcaTranscriptByUUID(ctx, curUUID, taskID, liveScreen); fp != "" && len(lines) > 0 {
			if mainStr := preformatOrcaTranscriptMain(lines); mainStr != "" {
				var sz, mt int64
				if fi, err := os.Stat(fp); err == nil {
					sz = fi.Size()
					mt = fi.ModTime().UnixNano()
				}
				globalOrcaTranscriptSSOT.mu.Lock()
				if curEnt := globalOrcaTranscriptSSOT.entries[cacheKey]; curEnt != nil {
					curEnt.filePath = fp
					curEnt.resumeUUID = curUUID
					curEnt.fileSize = sz
					curEnt.modTimeUnix = mt
					curEnt.mainStr = mainStr
					curEnt.lastAccess = time.Now()
				}
				globalOrcaTranscriptSSOT.mu.Unlock()
				return composePreformattedTranscriptWithLiveDock(mainStr, liveScreen), true
			}
		}
	}

	// Tier 1 (~6ms, throttled to once every 3s while unresolved): Discover via `orca search` / `orca worktree ps`
	if exePath == "" || (!lastTry.IsZero() && time.Since(lastTry) < 3*time.Second) {
		return "", false
	}
	globalOrcaTranscriptSSOT.mu.Lock()
	if curEnt := globalOrcaTranscriptSSOT.entries[cacheKey]; curEnt != nil {
		curEnt.lastResolveTry = time.Now()
	}
	globalOrcaTranscriptSSOT.mu.Unlock()

	fp, lines := resolveOrcaTranscriptViaSearch(ctx, exePath, termID, taskID, liveScreen)
	if fp == "" || len(lines) == 0 {
		return "", false
	}
	mainStr := preformatOrcaTranscriptMain(lines)
	if mainStr == "" {
		return "", false
	}
	var sz, mt int64
	if fi, err := os.Stat(fp); err == nil {
		sz = fi.Size()
		mt = fi.ModTime().UnixNano()
	}
	globalOrcaTranscriptSSOT.mu.Lock()
	if curEnt := globalOrcaTranscriptSSOT.entries[cacheKey]; curEnt != nil {
		curEnt.filePath = fp
		if curUUID != "" {
			curEnt.resumeUUID = curUUID
		}
		curEnt.fileSize = sz
		curEnt.modTimeUnix = mt
		curEnt.mainStr = mainStr
		curEnt.lastAccess = time.Now()
	}
	globalOrcaTranscriptSSOT.mu.Unlock()
	return composePreformattedTranscriptWithLiveDock(mainStr, liveScreen), true
}

func resolveOrcaTranscriptByUUID(ctx context.Context, convUUID, taskID, curScreen string) (string, []string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || convUUID == "" {
		return "", nil
	}
	tryCandidate := func(candPath string) (string, []string, bool) {
		fi, statErr := os.Stat(candPath)
		if statErr != nil || fi.IsDir() || fi.Size() == 0 {
			return "", nil, false
		}
		if taskID != "" && transcriptOwnedByDifferentTask(candPath, "", taskID) {
			return "", nil, true // definitive mismatch: stop searching this UUID
		}
		owned := taskID != "" && transcriptOwnedByTaskID(candPath, "", taskID)
		lines := parseAgentTranscriptLines(ctx, candPath)
		if len(lines) == 0 {
			return "", nil, false
		}
		if owned || strings.TrimSpace(curScreen) == "" {
			return candPath, lines, true
		}
		if len(extractOrcaSearchAnchors(curScreen)) > 0 {
			curMain, _ := splitOrcaScreenFooter(strings.Split(curScreen, "\n"))
			curMain = stripOrcaTransientStreamingLines(curMain)
			if _, aligned := alignNormalizedTranscriptAndLiveMain(lines, curMain); aligned {
				return candPath, lines, true
			}
		}
		return "", nil, true
	}

	// 1. Antigravity CLI brain logs (direct O(1) stat — short-circuit BEFORE any directory glob!)
	for _, fname := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
		cand := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convUUID, ".system_generated", "logs", fname)
		if fp, lines, done := tryCandidate(cand); done {
			return fp, lines
		}
	}
	// 2. Claude Code project JSONL (only glob if Antigravity did not exist)
	if matches, gErr := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", convUUID+".jsonl")); gErr == nil {
		for _, cand := range matches {
			if fp, lines, done := tryCandidate(cand); done {
				return fp, lines
			}
		}
	}
	// 3. Codex rollout JSONL (only glob if neither Antigravity nor Claude matched)
	if matches, gErr := filepath.Glob(filepath.Join(home, ".codex", "sessions", "*", "*", "*", "*"+convUUID+"*.jsonl")); gErr == nil {
		for _, cand := range matches {
			if fp, lines, done := tryCandidate(cand); done {
				return fp, lines
			}
		}
	}
	return "", nil
}

func resolveOrcaTranscriptViaSearch(ctx context.Context, exePath, termID, taskID, curScreen string) (string, []string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", nil
	}
	allowedDirs := []string{
		normWinPath(filepath.Join(home, ".gemini")),
		normWinPath(filepath.Join(home, ".claude")),
		normWinPath(filepath.Join(home, ".codex")),
	}
	isSafeTranscriptPath := func(fp string) bool {
		norm := normWinPath(fp)
		if !strings.HasSuffix(strings.ToLower(norm), ".jsonl") {
			return false
		}
		for _, root := range allowedDirs {
			if root == "" {
				continue
			}
			if strings.HasPrefix(norm, root+string(os.PathSeparator)) {
				return true
			}
		}
		return false
	}

	screenAnchors := extractOrcaSearchAnchors(curScreen)
	anchors := make([]string, 0, len(screenAnchors)+4)
	if taskID != "" {
		anchors = append(anchors, taskID)
	} else {
		anchors = append(anchors, screenAnchors...)
	}

	var agentType, convName string
	if termID != "" && taskID == "" {
		psCtx, psCancel := context.WithTimeout(ctx, 2*time.Second)
		psRaw, _, _ := runCmdSplitOutput(psCtx, "", "", exePath, "worktree", "ps", "--limit", "30", "--json")
		psCancel()
		var ps struct {
			Result struct {
				Worktrees []struct {
					Agents []struct {
						Address          string `json:"address"`
						AgentType        string `json:"agentType"`
						ConversationName string `json:"conversationName"`
						Prompt           string `json:"prompt"`
					} `json:"agents"`
				} `json:"worktrees"`
			} `json:"result"`
		}
		if json.Unmarshal(psRaw, &ps) == nil {
			for _, wt := range ps.Result.Worktrees {
				for _, ag := range wt.Agents {
					if strings.EqualFold(strings.TrimSpace(ag.Address), termID) {
						agentType = strings.ToLower(strings.TrimSpace(ag.AgentType))
						convName = strings.TrimSpace(ag.ConversationName)
						if taskID == "" {
							if ag.Prompt != "" && len([]rune(ag.Prompt)) >= 6 {
								anchors = append(anchors, sliceRunesPlain(strings.TrimSpace(ag.Prompt), 48))
							}
							if convName != "" && len([]rune(convName)) >= 4 {
								anchors = append(anchors, sliceRunesPlain(convName, 48))
							}
						}
						break
					}
				}
			}
		}
	}
	if len(anchors) == 0 {
		return "", nil
	}

	normScreenAnchors := make([]string, 0, len(screenAnchors))
	for _, sa := range screenAnchors {
		if n := normalizeTranscriptMatchText(sa); len([]rune(n)) >= 6 {
			normScreenAnchors = append(normScreenAnchors, n)
		}
	}

	seenPaths := map[string]bool{}
	for _, q := range anchors {
		if ctx.Err() != nil {
			break
		}
		args := []string{"search", q, "--scope", "all", "--limit", "8", "--sort", "relevance", "--json"}
		if agentType != "" {
			args = append(args, "--agent", agentType)
		}
		sCtx, sCancel := context.WithTimeout(ctx, 3*time.Second)
		raw, _, _ := runCmdSplitOutput(sCtx, "", "", exePath, args...)
		sCancel()
		var sr orcaSearchResp
		if json.Unmarshal(raw, &sr) != nil || len(sr.Result.Hits) == 0 {
			continue
		}
		type cand struct {
			fp        string
			title     string
			score     int
			exactTask bool
		}
		bySess := map[string]cand{}
		order := make([]string, 0, len(sr.Result.Hits))
		for _, h := range sr.Result.Hits {
			fp := strings.TrimSpace(h.Source.FilePath)
			if fp == "" {
				continue
			}
			fp = upgradeToFullTranscriptPath(fp)
			if !isSafeTranscriptPath(fp) {
				continue
			}
			if _, statErr := os.Stat(fp); statErr != nil {
				continue
			}
			if taskID != "" && transcriptOwnedByDifferentTask(fp, h.Title, taskID) {
				continue
			}
			key := h.SessionID
			if key == "" {
				key = fp
			}
			prev, exists := bySess[key]
			isFull := strings.HasSuffix(strings.ToLower(fp), "transcript_full.jsonl")
			if !exists {
				order = append(order, key)
			}
			exactTask := taskID != "" && transcriptOwnedByTaskID(fp, h.Title, taskID)
			if !exists || isFull || (exactTask && !prev.exactTask) {
				sc := 0
				if exactTask {
					sc += 100
				}
				if convName != "" && strings.Contains(strings.ToLower(h.Title), strings.ToLower(convName)) {
					sc += 10
				}
				if isFull {
					sc += 1
				}
				bySess[key] = cand{fp: fp, title: h.Title, score: max(sc, prev.score), exactTask: exactTask || prev.exactTask}
			}
		}
		var bestPath string
		var bestLines []string
		bestScore := -1
		for _, k := range order {
			c := bySess[k]
			if seenPaths[c.fp] {
				continue
			}
			seenPaths[c.fp] = true
			if taskID != "" && !c.exactTask {
				continue
			}
			lines := parseAgentTranscriptLines(ctx, c.fp)
			if len(lines) == 0 {
				continue
			}
			joined := strings.Join(lines, "\n")
			normJoined := normalizeTranscriptMatchText(joined)
			anchorHits := 0
			for _, sa := range normScreenAnchors {
				if sa != "" && strings.Contains(normJoined, sa) {
					anchorHits++
				}
			}
			if !c.exactTask && (len(normScreenAnchors) == 0 || anchorHits == 0) {
				continue
			}
			totalScore := c.score + anchorHits*5
			if totalScore > bestScore {
				bestScore = totalScore
				bestPath = c.fp
				bestLines = lines
			}
		}
		if bestPath != "" && len(bestLines) > 0 {
			return bestPath, bestLines
		}
	}
	return "", nil
}
