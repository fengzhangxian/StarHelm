package agents

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
)

// EnrichOrcaResumeCommand normalizes an Orca resume command (stripping `cmd /c ... &&` / `cd ... &&` wrappers)
// AND ensures the underlying CLI agent keeps the task's permission/approval flags (such as
// `--dangerously-skip-permissions` for Claude/Agy, `-a never -s workspace-write` for Codex,
// or `--force --approve-mcps --trust` for Cursor) so recovered terminals NEVER regress into
// interactive MCP tool-approval popups.
func EnrichOrcaResumeCommand(raw string, mode domain.PermissionMode) string {
	return EnrichOrcaResumeCommandWithSandbox(raw, mode, "")
}

// EnrichOrcaResumeCommandWithSandbox normalizes an Orca resume command and aligns its permission & sandbox
// flags to the task's current settings (stripping overly-permissive autonomous flags if downgraded to
// read-only/editable, and applying sandbox="off" for Codex when configured).
func EnrichOrcaResumeCommandWithSandbox(raw string, mode domain.PermissionMode, sandbox string) string {
	s := normalizeOrcaResumeCommand(raw)
	if s == "" {
		return ""
	}
	if mode == "" {
		mode = domain.PermAutonomousLocal
	}
	sandbox = strings.ToLower(strings.TrimSpace(sandbox))

	firstTok, rest := splitFirstCommandToken(s)
	if firstTok == "" {
		return s
	}
	base := strings.ToLower(filepath.Base(strings.Trim(firstTok, `"'`)))
	base = strings.TrimSuffix(base, ".exe")
	base = strings.TrimSuffix(base, ".cmd")
	base = strings.TrimSuffix(base, ".bat")
	base = strings.TrimSuffix(base, ".ps1")

	// Strip conflicting permission/mode/sandbox flags whenever the target mode/sandbox requires a different policy
	// (handles both downgrades from autonomous -> read-only/editable and upgrades from read-only -> autonomous).
	switch base {
	case "claude":
		switch mode {
		case domain.PermReadOnly, domain.PermEditable:
			s = stripCommandFlags(s, map[string]bool{
				"--dangerously-skip-permissions": false,
				"--permission-mode":              true,
			})
		default: // PermAutonomousLocal
			s = stripCommandFlags(s, map[string]bool{"--permission-mode": true})
		}
	case "agy", "antigravity":
		switch mode {
		case domain.PermReadOnly, domain.PermEditable:
			s = stripCommandFlags(s, map[string]bool{
				"--dangerously-skip-permissions": false,
				"--yolo":                         false,
				"--mode":                         true,
			})
		default: // PermAutonomousLocal
			s = stripCommandFlags(s, map[string]bool{"--mode": true})
		}
	case "codex":
		switch mode {
		case domain.PermReadOnly, domain.PermEditable:
			s = stripCommandFlags(s, map[string]bool{
				"--full-auto":                                false,
				"--dangerously-bypass-approvals-and-sandbox": false,
				"-a":                 true,
				"--ask-for-approval": true,
				"-s":                 true,
				"--sandbox":          true,
			})
			s = stripCommandConfigKeys(s, "approval_policy", "sandbox_mode")
		default: // PermAutonomousLocal
			preToks := tokenizeCommandFlags(s)
			hasReadOnlySandbox := hasCommandFlagValue(preToks, "-s", "read-only") ||
				hasCommandFlagValue(preToks, "--sandbox", "read-only") ||
				hasCommandConfigKeyValue(preToks, "sandbox_mode", "read-only")
			if sandbox == "off" || sandbox == "on" || hasReadOnlySandbox {
				stripMap := map[string]bool{"-s": true, "--sandbox": true}
				if sandbox == "off" || hasReadOnlySandbox {
					stripMap["--full-auto"] = false
				}
				if sandbox == "on" {
					stripMap["--dangerously-bypass-approvals-and-sandbox"] = false
				}
				s = stripCommandFlags(s, stripMap)
				s = stripCommandConfigKeys(s, "sandbox_mode")
			}
			if hasCommandConfigKey(preToks, "approval_policy") && !hasCommandConfigKeyValue(preToks, "approval_policy", "never") {
				s = stripCommandConfigKeys(s, "approval_policy")
			}
		}
	case "cursor-agent", "agent":
		switch mode {
		case domain.PermReadOnly:
			s = stripCommandFlags(s, map[string]bool{
				"--force":        false,
				"-f":             false,
				"--yolo":         false,
				"--auto-review":  false,
				"--approve-mcps": false,
				"--mode":         true,
			})
		case domain.PermEditable:
			s = stripCommandFlags(s, map[string]bool{
				"--force":        false,
				"-f":             false,
				"--yolo":         false,
				"--approve-mcps": false,
				"--mode":         true,
				"--plan":         false,
			})
		default: // PermAutonomousLocal
			s = stripCommandFlags(s, map[string]bool{"--mode": true, "--plan": false, "--auto-review": false})
		}
	}
	firstTok, rest = splitFirstCommandToken(s)

	tokens := tokenizeCommandFlags(s)

	hasFlag := func(names ...string) bool {
		return hasCommandFlagToken(tokens, names...)
	}

	insertAfterFirst := func(flags string) string {
		flags = strings.TrimSpace(flags)
		if flags == "" {
			return s
		}
		if strings.TrimSpace(rest) == "" {
			return firstTok + " " + flags
		}
		return firstTok + " " + flags + " " + rest
	}

	switch base {
	case "claude":
		switch mode {
		case domain.PermReadOnly:
			if !hasFlag("--permission-mode", "--dangerously-skip-permissions") {
				return insertAfterFirst("--permission-mode plan")
			}
		case domain.PermEditable:
			if !hasFlag("--permission-mode", "--dangerously-skip-permissions") {
				return insertAfterFirst("--permission-mode acceptEdits")
			}
		default: // PermAutonomousLocal
			if !hasFlag("--dangerously-skip-permissions", "--permission-mode") {
				return insertAfterFirst("--dangerously-skip-permissions")
			}
		}

	case "agy", "antigravity":
		// agy CLI uses `--mode plan` (NOT `--permission-mode`) and `--dangerously-skip-permissions`.
		switch mode {
		case domain.PermReadOnly:
			if !hasFlag("--mode", "--dangerously-skip-permissions", "--yolo") {
				return insertAfterFirst("--mode plan")
			}
		case domain.PermEditable:
			// Leave default interactive edit prompts in editable mode
		default: // PermAutonomousLocal
			if !hasFlag("--dangerously-skip-permissions", "--yolo", "--mode") {
				return insertAfterFirst("--dangerously-skip-permissions")
			}
		}

	case "codex":
		// `codex resume` accepts -a / -s globally or right after `resume`; place flags after `resume` if present.
		subTok, afterSub := splitFirstCommandToken(rest)
		isResumeSub := strings.EqualFold(strings.Trim(subTok, `"'`), "resume")
		insertCodex := func(flags string) string {
			flags = strings.TrimSpace(flags)
			if flags == "" {
				return s
			}
			if isResumeSub {
				if strings.TrimSpace(afterSub) == "" {
					return firstTok + " " + subTok + " " + flags
				}
				return firstTok + " " + subTok + " " + flags + " " + afterSub
			}
			return insertAfterFirst(flags)
		}
		hasApproval := hasFlag("-a", "--ask-for-approval", "--full-auto", "--dangerously-bypass-approvals-and-sandbox") ||
			hasCommandConfigKey(tokens, "approval_policy")
		hasSandbox := hasFlag("-s", "--sandbox", "--full-auto", "--dangerously-bypass-approvals-and-sandbox") ||
			hasCommandConfigKey(tokens, "sandbox_mode")
		switch mode {
		case domain.PermReadOnly:
			if !hasSandbox {
				return insertCodex("-s read-only")
			}
		case domain.PermEditable:
			if !hasSandbox {
				return insertCodex("-s workspace-write")
			}
		default: // PermAutonomousLocal
			var add []string
			if !hasApproval {
				add = append(add, "-a never")
			}
			if !hasSandbox {
				if sandbox == "off" {
					add = append(add, "-s danger-full-access")
				} else {
					add = append(add, "-s workspace-write")
				}
			}
			if len(add) > 0 {
				return insertCodex(strings.Join(add, " "))
			}
		}

	case "cursor-agent", "agent":
		switch mode {
		case domain.PermReadOnly:
			if !hasFlag("--mode", "--plan") {
				return insertAfterFirst("--mode ask")
			}
		case domain.PermEditable:
			if !hasFlag("--auto-review", "--force", "-f", "--yolo") {
				return insertAfterFirst("--auto-review")
			}
		default: // PermAutonomousLocal
			var add []string
			if !hasFlag("--force", "-f", "--yolo") {
				add = append(add, "--force")
			}
			if !hasFlag("--approve-mcps") {
				add = append(add, "--approve-mcps")
			}
			if !hasFlag("--trust") {
				add = append(add, "--trust")
			}
			if len(add) > 0 {
				return insertAfterFirst(strings.Join(add, " "))
			}
		}
	}

	return s
}

func unquoteCommandToken(tok string) string {
	s := strings.TrimSpace(tok)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func splitPreservingQuotes(cmd string) []string {
	var parts []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		if cur.Len() > 0 {
			parts = append(parts, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if quote != 0 {
			cur.WriteByte(ch)
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == ' ' || ch == '\t' {
			flush()
			continue
		}
		cur.WriteByte(ch)
	}
	flush()
	return parts
}

// stripCommandFlags removes matching flags (and their immediate value token when takesValue[flag]==true)
// while preserving quoting on all remaining tokens, handling quoted flags (`'--flag'`) and `--` end-of-options.
func stripCommandFlags(cmd string, takesValue map[string]bool) string {
	parts := splitPreservingQuotes(cmd)
	out := make([]string, 0, len(parts))
	afterDashDash := false
	for i := 0; i < len(parts); i++ {
		tok := parts[i]
		if afterDashDash {
			out = append(out, tok)
			continue
		}
		unq := unquoteCommandToken(tok)
		if unq == "--" {
			afterDashDash = true
			out = append(out, tok)
			continue
		}
		low := strings.ToLower(unq)
		if eq := strings.IndexByte(low, '='); eq > 0 {
			flagName := low[:eq]
			if _, ok := takesValue[flagName]; ok {
				continue
			}
		}
		if hasVal, ok := takesValue[low]; ok {
			if hasVal && i+1 < len(parts) {
				i++
			}
			continue
		}
		out = append(out, tok)
	}
	return strings.Join(out, " ")
}

// stripCommandConfigKeys removes `-c key=...` / `--config key=...` / `-c=key=...` pairs matching any target key.
func stripCommandConfigKeys(cmd string, keys ...string) string {
	keySet := make(map[string]bool, len(keys))
	for _, k := range keys {
		keySet[strings.ToLower(strings.TrimSpace(k))] = true
	}
	matchesKey := func(val string) bool {
		lv := strings.ToLower(strings.TrimSpace(unquoteCommandToken(val)))
		if eq := strings.IndexByte(lv, '='); eq > 0 {
			return keySet[strings.TrimSpace(lv[:eq])]
		}
		return false
	}
	parts := splitPreservingQuotes(cmd)
	out := make([]string, 0, len(parts))
	afterDashDash := false
	for i := 0; i < len(parts); i++ {
		tok := parts[i]
		if afterDashDash {
			out = append(out, tok)
			continue
		}
		unq := unquoteCommandToken(tok)
		if unq == "--" {
			afterDashDash = true
			out = append(out, tok)
			continue
		}
		low := strings.ToLower(unq)
		if (low == "-c" || low == "--config") && i+1 < len(parts) && matchesKey(parts[i+1]) {
			i++
			continue
		}
		if strings.HasPrefix(low, "-c=") && matchesKey(unq[3:]) {
			continue
		}
		if strings.HasPrefix(low, "--config=") && matchesKey(unq[9:]) {
			continue
		}
		out = append(out, tok)
	}
	return strings.Join(out, " ")
}

func tokenizeCommandFlags(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == ' ' || ch == '\t' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func hasCommandFlagToken(tokens []string, names ...string) bool {
	for _, tok := range tokens {
		lt := strings.ToLower(strings.TrimSpace(tok))
		if lt == "--" {
			break
		}
		if lt == "" || lt[0] != '-' {
			continue
		}
		for _, n := range names {
			ln := strings.ToLower(strings.TrimSpace(n))
			if lt == ln || strings.HasPrefix(lt, ln+"=") {
				return true
			}
		}
	}
	return false
}

func hasCommandFlagValue(tokens []string, flag, wantVal string) bool {
	lf := strings.ToLower(strings.TrimSpace(flag))
	lv := strings.ToLower(strings.TrimSpace(wantVal))
	for i, tok := range tokens {
		lt := strings.ToLower(strings.TrimSpace(tok))
		if lt == "--" {
			break
		}
		if lt == lf && i+1 < len(tokens) && strings.EqualFold(strings.TrimSpace(tokens[i+1]), lv) {
			return true
		}
		if strings.HasPrefix(lt, lf+"=") && strings.TrimSpace(lt[len(lf)+1:]) == lv {
			return true
		}
	}
	return false
}

func hasCommandConfigKey(tokens []string, key string) bool {
	lk := strings.ToLower(key)
	for i, tok := range tokens {
		lt := strings.ToLower(tok)
		if lt == "--" {
			break
		}
		if (lt == "-c" || lt == "--config") && i+1 < len(tokens) {
			if strings.HasPrefix(strings.ToLower(tokens[i+1]), lk+"=") {
				return true
			}
		}
		if strings.HasPrefix(lt, "--config="+lk+"=") || strings.HasPrefix(lt, "-c="+lk+"=") {
			return true
		}
	}
	return false
}

func hasCommandConfigKeyValue(tokens []string, key, wantVal string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	lv := strings.ToLower(strings.TrimSpace(wantVal))
	check := func(kv string) bool {
		low := strings.ToLower(strings.TrimSpace(kv))
		if !strings.HasPrefix(low, lk+"=") {
			return false
		}
		val := strings.Trim(strings.TrimSpace(low[len(lk)+1:]), `"'`)
		return val == lv
	}
	for i, tok := range tokens {
		lt := strings.ToLower(tok)
		if lt == "--" {
			break
		}
		if (lt == "-c" || lt == "--config") && i+1 < len(tokens) && check(tokens[i+1]) {
			return true
		}
		if strings.HasPrefix(lt, "-c=") && check(tok[3:]) {
			return true
		}
		if strings.HasPrefix(lt, "--config=") && check(tok[9:]) {
			return true
		}
	}
	return false
}

func splitFirstCommandToken(s string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	if s[0] == '"' || s[0] == '\'' {
		q := s[0]
		for i := 1; i < len(s); i++ {
			if s[i] == q {
				return s[:i+1], strings.TrimSpace(s[i+1:])
			}
		}
		return s, ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' {
			return s[:i], strings.TrimSpace(s[i+1:])
		}
	}
	return s, ""
}

// =========================================================================
// Fast, read-only local session reverse sync for Codex Desktop & Claude Code
// =========================================================================

const (
	codexWorkingStaleThreshold  = 3 * time.Minute
	claudeWorkingStaleThreshold = 5 * time.Minute
	localSessionNegCacheTTL     = 20 * time.Second
	localSessionMaxCacheEntries = 256
)

type localSessionCacheEntry struct {
	path          string
	mtime         time.Time
	size          int64
	info          DesktopSessionInfo
	boundaryless  bool
	negativeUntil time.Time
	lastAccess    time.Time
}

var (
	localSessMu    sync.Mutex
	localSessCache = map[string]*localSessionCacheEntry{}
)

func putLocalSessionCacheLocked(key string, entry *localSessionCacheEntry) {
	now := time.Now()
	entry.lastAccess = now
	if len(localSessCache) >= localSessionMaxCacheEntries {
		// Evict expired negative entries first, then oldest half if still over cap.
		for k, v := range localSessCache {
			if v.path == "" && !v.negativeUntil.IsZero() && now.After(v.negativeUntil) {
				delete(localSessCache, k)
			}
		}
		if len(localSessCache) >= localSessionMaxCacheEntries {
			type kv struct {
				k string
				t time.Time
			}
			all := make([]kv, 0, len(localSessCache))
			for k, v := range localSessCache {
				all = append(all, kv{k: k, t: v.lastAccess})
			}
			sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
			for i := 0; i < len(all)/2; i++ {
				delete(localSessCache, all[i].k)
			}
		}
	}
	localSessCache[key] = entry
}

// InspectCodexLocalSession performs a <0.05ms read-only check on `~/.codex/sessions/**/rollout-*<sid>*.jsonl`
// so any conversation the user continues inside Codex Desktop or external Codex CLI automatically
// syncs back into StarHelm in real time without touching auth.json or private APIs.
func InspectCodexLocalSession(sessionID string) DesktopSessionInfo {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return DesktopSessionInfo{}
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return DesktopSessionInfo{}
	}
	return inspectCodexLocalSessionInDir(filepath.Join(home, ".codex", "sessions"), sid)
}

func inspectCodexLocalSessionInDir(sessionsRoot, sid string) DesktopSessionInfo {
	cacheKey := "codex:" + sessionsRoot + ":" + sid
	now := time.Now()
	var (
		hasSnap bool
		snap    localSessionCacheEntry
	)
	localSessMu.Lock()
	if cached := localSessCache[cacheKey]; cached != nil {
		cached.lastAccess = now
		if cached.path == "" && now.Before(cached.negativeUntil) {
			localSessMu.Unlock()
			return DesktopSessionInfo{}
		}
		snap = *cached
		hasSnap = true
	}
	localSessMu.Unlock()

	filePath := ""
	if hasSnap && snap.path != "" {
		if fi, err := os.Stat(snap.path); err == nil {
			if fi.ModTime().Equal(snap.mtime) && fi.Size() == snap.size {
				info := snap.info
				if info.State == "working" {
					if snap.boundaryless && time.Since(fi.ModTime()) >= 30*time.Second {
						info.State = "unknown"
					} else if !snap.boundaryless && time.Since(fi.ModTime()) >= codexWorkingStaleThreshold {
						info.State = "interrupted"
					}
					if info.State != snap.info.State {
						localSessMu.Lock()
						if cur := localSessCache[cacheKey]; cur != nil && cur.mtime.Equal(fi.ModTime()) && cur.size == fi.Size() {
							updated := *cur
							updated.info.State = info.State
							localSessCache[cacheKey] = &updated
						}
						localSessMu.Unlock()
					}
				}
				return info
			}
			filePath = snap.path
		}
	}
	if filePath == "" {
		filePath = findFileMatchingSuffixOrContains(sessionsRoot, sid, ".jsonl")
	}
	if filePath == "" {
		localSessMu.Lock()
		putLocalSessionCacheLocked(cacheKey, &localSessionCacheEntry{
			negativeUntil: now.Add(localSessionNegCacheTTL),
		})
		localSessMu.Unlock()
		return DesktopSessionInfo{}
	}
	fi, err := os.Stat(filePath)
	if err != nil {
		return DesktopSessionInfo{}
	}
	lines, truncated, err := readFileTailLines(filePath, 256*1024)
	if err != nil {
		return DesktopSessionInfo{}
	}

	var lastAssistant string
	lastStartedIdx, lastCompleteIdx, lastAbortedIdx, lastHardFailIdx, lastSoftErrIdx, lastActivityIdx := -1, -1, -1, -1, -1, -1
	_ = truncated
	for idx, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		var obj struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal([]byte(ln), &obj) != nil {
			continue
		}
		switch obj.Type {
		case "event_msg":
			var ev struct {
				Type             string `json:"type"`
				LastAgentMessage string `json:"last_agent_message"`
				Message          string `json:"message"`
			}
			if json.Unmarshal(obj.Payload, &ev) != nil {
				continue
			}
			switch ev.Type {
			case "task_started", "turn_started":
				lastStartedIdx = idx
				lastActivityIdx = idx
			case "task_complete", "turn_complete":
				lastCompleteIdx = idx
				if m := strings.TrimSpace(ev.LastAgentMessage); m != "" {
					lastAssistant = m
				}
			case "turn_aborted":
				lastAbortedIdx = idx
				if m := strings.TrimSpace(ev.LastAgentMessage); m != "" {
					lastAssistant = m
				}
			case "task_failed", "turn_failed":
				lastHardFailIdx = idx
				if m := strings.TrimSpace(ev.Message); m != "" {
					lastAssistant = m
				}
			case "error":
				lastSoftErrIdx = idx
				if m := strings.TrimSpace(ev.Message); m != "" {
					lastAssistant = m
				}
			case "agent_message":
				lastActivityIdx = idx
				if m := strings.TrimSpace(ev.Message); m != "" {
					lastAssistant = m
				}
			}
		case "response_item":
			lastActivityIdx = idx
			var item struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(obj.Payload, &item) != nil {
				continue
			}
			if item.Type == "message" && strings.EqualFold(item.Role, "assistant") {
				var parts []string
				for _, c := range item.Content {
					if t := strings.TrimSpace(c.Text); t != "" {
						parts = append(parts, t)
					}
				}
				if len(parts) > 0 {
					lastAssistant = strings.Join(parts, "\n")
				}
			}
		}
	}

	// Only count a transient "error" event as terminal failure if NO subsequent activity occurred after it!
	lastFailedIdx := lastHardFailIdx
	if lastSoftErrIdx > lastFailedIdx && lastSoftErrIdx > lastActivityIdx {
		lastFailedIdx = lastSoftErrIdx
	}
	lastTermIdx := lastCompleteIdx
	if lastAbortedIdx > lastTermIdx {
		lastTermIdx = lastAbortedIdx
	}
	if lastFailedIdx > lastTermIdx {
		lastTermIdx = lastFailedIdx
	}
	state := "done"
	boundaryless := false
	if lastStartedIdx == -1 && lastTermIdx == -1 {
		// Metadata-only or >256KB tail without start/done boundary — NEVER falsely default to "done"!
		boundaryless = true
		if time.Since(fi.ModTime()) < 30*time.Second {
			state = "working"
		} else {
			state = "unknown"
		}
	} else if lastStartedIdx > lastTermIdx {
		if time.Since(fi.ModTime()) < codexWorkingStaleThreshold {
			state = "working"
		} else {
			state = "interrupted"
		}
	} else if lastFailedIdx > lastCompleteIdx && lastFailedIdx > lastAbortedIdx {
		state = "failed"
	} else if lastAbortedIdx > lastCompleteIdx {
		state = "interrupted"
	}
	info := DesktopSessionInfo{
		Found:         true,
		State:         state,
		UpdatedAt:     fi.ModTime(),
		LatestMessage: truncateMarkdown(lastAssistant, 16000),
		SessionID:     sid,
	}
	localSessMu.Lock()
	putLocalSessionCacheLocked(cacheKey, &localSessionCacheEntry{
		path:         filePath,
		mtime:        fi.ModTime(),
		size:         fi.Size(),
		info:         info,
		boundaryless: boundaryless,
	})
	localSessMu.Unlock()
	return info
}

// InspectClaudeLocalSession performs a <0.05ms read-only check on `~/.claude/projects/**/<sid>.jsonl`
// so any external `claude --resume <sid>` conversation automatically syncs back into StarHelm.
func InspectClaudeLocalSession(sessionID string) DesktopSessionInfo {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return DesktopSessionInfo{}
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return DesktopSessionInfo{}
	}
	return inspectClaudeLocalSessionInDir(filepath.Join(home, ".claude", "projects"), sid)
}

func inspectClaudeLocalSessionInDir(projectsRoot, sid string) DesktopSessionInfo {
	cacheKey := "claude:" + projectsRoot + ":" + sid
	now := time.Now()
	var (
		hasSnap bool
		snap    localSessionCacheEntry
	)
	localSessMu.Lock()
	if cached := localSessCache[cacheKey]; cached != nil {
		cached.lastAccess = now
		if cached.path == "" && now.Before(cached.negativeUntil) {
			localSessMu.Unlock()
			return DesktopSessionInfo{}
		}
		snap = *cached
		hasSnap = true
	}
	localSessMu.Unlock()

	filePath := ""
	if hasSnap && snap.path != "" {
		if fi, err := os.Stat(snap.path); err == nil {
			if fi.ModTime().Equal(snap.mtime) && fi.Size() == snap.size {
				info := snap.info
				if info.State == "working" {
					if snap.boundaryless && time.Since(fi.ModTime()) >= 30*time.Second {
						info.State = "unknown"
					} else if !snap.boundaryless && time.Since(fi.ModTime()) >= claudeWorkingStaleThreshold {
						info.State = "interrupted"
					}
					if info.State != snap.info.State {
						localSessMu.Lock()
						if cur := localSessCache[cacheKey]; cur != nil && cur.mtime.Equal(fi.ModTime()) && cur.size == fi.Size() {
							updated := *cur
							updated.info.State = info.State
							localSessCache[cacheKey] = &updated
						}
						localSessMu.Unlock()
					}
				}
				return info
			}
			filePath = snap.path
		}
	}
	if filePath == "" {
		filePath = findFileExactName(projectsRoot, sid+".jsonl")
	}
	if filePath == "" {
		localSessMu.Lock()
		putLocalSessionCacheLocked(cacheKey, &localSessionCacheEntry{
			negativeUntil: now.Add(localSessionNegCacheTTL),
		})
		localSessMu.Unlock()
		return DesktopSessionInfo{}
	}
	fi, err := os.Stat(filePath)
	if err != nil {
		return DesktopSessionInfo{}
	}
	lines, truncated, err := readFileTailLines(filePath, 256*1024)
	if err != nil {
		return DesktopSessionInfo{}
	}

	var lastAssistant string
	lastRole := ""
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		var row struct {
			Type    string `json:"type"`
			IsMeta  bool   `json:"isMeta"`
			Message *struct {
				Role       string `json:"role"`
				StopReason string `json:"stop_reason"`
				Content    any    `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(ln), &row) != nil {
			continue
		}
		if row.IsMeta {
			continue
		}
		if row.Type == "api-request" {
			lastRole = "working"
			continue
		}
		if row.Type == "cost-state" || row.Type == "result" {
			lastRole = "done"
			continue
		}
		if row.Message != nil {
			role := strings.ToLower(strings.TrimSpace(row.Message.Role))
			if role == "assistant" {
				txt, hasToolUse, hasOnlyThinking := inspectClaudeAssistantContent(row.Message.Content)
				if txt != "" {
					lastAssistant = txt
				}
				stopReason := strings.ToLower(strings.TrimSpace(row.Message.StopReason))
				// Tool calls and thinking-only assistant records occur MID-TURN while Claude is still running!
				if stopReason == "tool_use" || hasToolUse || (hasOnlyThinking && stopReason == "") {
					lastRole = "working"
				} else {
					lastRole = "done"
				}
			} else if role == "user" {
				userTxt := extractClaudeUserContentText(row.Message.Content)
				if strings.Contains(userTxt, "<local-command-stdout>") ||
					strings.Contains(userTxt, "<local-command-caveat>") ||
					strings.Contains(userTxt, "<command-name>") {
					continue
				}
				if strings.Contains(userTxt, "[Request interrupted by user") {
					lastRole = "interrupted"
					continue
				}
				lastRole = "working"
			}
		}
	}

	_ = truncated
	state := "done"
	boundaryless := false
	if lastRole == "" {
		// Metadata-only or >256KB tail without role/result boundary — NEVER falsely default to "done"!
		boundaryless = true
		if time.Since(fi.ModTime()) < 30*time.Second {
			state = "working"
		} else {
			state = "unknown"
		}
	} else if lastRole == "interrupted" {
		state = "interrupted"
	} else if lastRole == "working" {
		if time.Since(fi.ModTime()) < claudeWorkingStaleThreshold {
			state = "working"
		} else {
			state = "interrupted"
		}
	}
	info := DesktopSessionInfo{
		Found:         true,
		State:         state,
		UpdatedAt:     fi.ModTime(),
		LatestMessage: truncateMarkdown(lastAssistant, 16000),
		SessionID:     sid,
	}
	localSessMu.Lock()
	putLocalSessionCacheLocked(cacheKey, &localSessionCacheEntry{
		path:         filePath,
		mtime:        fi.ModTime(),
		size:         fi.Size(),
		info:         info,
		boundaryless: boundaryless,
	})
	localSessMu.Unlock()
	return info
}

func extractClaudeUserContentText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case []any:
		var parts []string
		for _, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ := strings.ToLower(strings.TrimSpace(asString(m["type"])))
			switch typ {
			case "", "text", "input_text", "output_text":
				if t := strings.TrimSpace(asString(m["text"])); t != "" {
					parts = append(parts, t)
				}
			case "tool_result":
				if sub := extractClaudeUserContentText(m["content"]); sub != "" {
					parts = append(parts, sub)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func inspectClaudeAssistantContent(v any) (text string, hasToolUse bool, hasOnlyThinking bool) {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x), false, false
	case []any:
		var parts []string
		sawThinking := false
		sawNonThinking := false
		for _, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ := strings.ToLower(strings.TrimSpace(asString(m["type"])))
			switch typ {
			case "tool_use", "server_tool_use":
				hasToolUse = true
				sawNonThinking = true
			case "thinking", "redacted_thinking":
				sawThinking = true
			case "", "text", "output_text":
				if t := strings.TrimSpace(asString(m["text"])); t != "" {
					parts = append(parts, t)
					sawNonThinking = true
				}
			default:
				sawNonThinking = true
			}
		}
		return strings.Join(parts, "\n"), hasToolUse, sawThinking && !sawNonThinking
	}
	return "", false, false
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func findFileExactName(root, exactName string) string {
	if _, err := os.Stat(root); err != nil {
		return ""
	}
	var found string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && strings.EqualFold(d.Name(), exactName) {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func findFileMatchingSuffixOrContains(root, token, ext string) string {
	if _, err := os.Stat(root); err != nil {
		return ""
	}
	type cand struct {
		path  string
		mtime time.Time
	}
	var matches []cand
	tokLow := strings.ToLower(token)
	extLow := strings.ToLower(ext)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		nLow := strings.ToLower(d.Name())
		if strings.HasSuffix(nLow, extLow) && strings.Contains(nLow, tokLow) {
			if fi, e := d.Info(); e == nil {
				matches = append(matches, cand{path: p, mtime: fi.ModTime()})
			}
		}
		return nil
	})
	if len(matches) == 0 {
		return ""
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].mtime.After(matches[j].mtime) })
	return matches[0].path
}

func readFileTailLines(path string, maxBytes int64) ([]string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	size := fi.Size()
	truncated := size > maxBytes
	var offset int64
	if truncated {
		offset = size - maxBytes
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, false, err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, false, err
	}
	if offset > 0 {
		// Drop partial first line when seeking mid-file
		if nl := bytes.IndexByte(raw, '\n'); nl >= 0 {
			raw = raw[nl+1:]
		}
	}
	return strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n"), truncated, nil
}
