package agents

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"starhelm/internal/domain"
)

// transcriptDelta describes incremental structured updates parsed from a local CLI JSONL transcript
// (Claude Code, Codex, or Antigravity) while the CLI runs live inside a native PTY.
type transcriptDelta struct {
	SessionID             string
	Steps                 []domain.StepEvent
	TurnStarted           bool
	TurnDone              bool
	PendingBackgroundWork bool
	Interrupted           bool
	Failed                bool
	FailMsg               string
	LastReply             string
}

// localTranscriptTailer incrementally tails native CLI JSONL transcripts (Tier-1 dual-view channel)
// to power the structured "对话流" view and accurate turn completion without screen-scraping noise.
type localTranscriptTailer struct {
	mu                sync.RWMutex
	station           domain.StationID
	taskID            string
	workDir           string
	sessionID         string
	launchedAt        time.Time
	filePath          string
	offset            int64
	offsetAtomic      atomic.Int64
	lineSeq           int
	lastReply         string
	seenPreload       bool
	activeBgIDs       map[string]bool // tracked active background tasks/shells/subagents across Claude/Codex/Antigravity
	bgSeq             int
	preExisting       map[string]bool // files already present on disk before pty.Start (excluded from new-session discovery)
	discoverMisses    int
	nextDiscoverTryAt time.Time
	readBuf           []byte
	linePending       []byte
	claudeRoot        string // optional override for tests
	codexRoot         string // optional override for tests
	agyRoot           string // optional override for tests
}

func newLocalTranscriptTailer(station domain.StationID, taskID, workDir, sessionID string, launchedAt time.Time) *localTranscriptTailer {
	return &localTranscriptTailer{
		station:     station,
		taskID:      taskID,
		workDir:     workDir,
		sessionID:   strings.TrimSpace(sessionID),
		launchedAt:  launchedAt,
		activeBgIDs: map[string]bool{},
		preExisting: map[string]bool{},
	}
}

var (
	reAgyBgTaskIDStart  = regexp.MustCompile(`(?i)background task with task id:\s*([^\s"'<>]+)`)
	reAgyBgTaskIDDone   = regexp.MustCompile(`(?i)Task id\s+"([^"]+)"\s+finished`)
	reAgySenderID       = regexp.MustCompile(`(?i)\bsender=([^\s>]+)`)
	reClaudeTaskNotifID = regexp.MustCompile(`(?i)<task-id>\s*([^<\s]+)\s*</task-id>`)
	reCodexBgSessionID  = regexp.MustCompile(`(?i)Process running with session ID\s+([A-Za-z0-9_-]+)`)
)

func (t *localTranscriptTailer) markBgTaskStarted(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.activeBgIDs == nil {
		t.activeBgIDs = map[string]bool{}
	}
	id = strings.TrimSpace(id)
	if id == "" {
		t.bgSeq++
		id = fmt.Sprintf("bg_%d", t.bgSeq)
	}
	t.activeBgIDs[id] = true
}

func (t *localTranscriptTailer) markBgTaskFinished(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.activeBgIDs) == 0 {
		return
	}
	id = strings.TrimSpace(id)
	if id != "" {
		if t.activeBgIDs[id] {
			delete(t.activeBgIDs, id)
			return
		}
		// Match suffix (e.g. "task-57" vs "conv-id/task-57")
		for k := range t.activeBgIDs {
			if strings.HasSuffix(k, "/"+id) || strings.HasSuffix(id, "/"+k) || strings.EqualFold(k, id) {
				delete(t.activeBgIDs, k)
				return
			}
		}
	}
	// If no exact ID matched (e.g. anonymous subagent/timer notification), pop one entry cleanly.
	for k := range t.activeBgIDs {
		delete(t.activeBgIDs, k)
		return
	}
}

func (t *localTranscriptTailer) clearBgTasks() {
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.activeBgIDs)
}

func (t *localTranscriptTailer) hasActiveBgTasks() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.activeBgIDs) > 0
}

// PrepareBeforeStart runs synchronously BEFORE pty.Start so:
//   - Resumed sessions with a known sessionID capture their exact pre-launch file size offset (never skipping new-turn lines!).
//   - Brand-new sessions without a pre-assigned sessionID snapshot existing transcript files so concurrent sibling sessions are never hijacked.
func (t *localTranscriptTailer) PrepareBeforeStart(resumeExisting bool) {
	if !SupportsTier1Transcript(t.station) {
		return
	}
	sid := t.getSessionID()
	if resumeExisting && sid != "" {
		if p, _ := t.discoverFile(true); p != "" {
			t.mu.Lock()
			t.filePath = p
			t.mu.Unlock()
			if fi, err := os.Stat(p); err == nil {
				t.offset = fi.Size()
				t.offsetAtomic.Store(t.offset)
			}
			t.seenPreload = true
		}
		return
	}
	if sid == "" {
		for _, p := range t.listCurrentTranscriptFiles() {
			t.preExisting[normWinPath(p)] = true
		}
	}
}

func (t *localTranscriptTailer) listCurrentTranscriptFiles() []string {
	var out []string
	switch t.station {
	case domain.StationCodex:
		root := t.codexRoot
		if root == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				root = filepath.Join(home, ".codex", "sessions")
			}
		}
		if root == "" {
			return nil
		}
		now := time.Now()
		for _, dir := range []string{
			filepath.Join(root, now.Format("2006"), now.Format("01"), now.Format("02")),
			filepath.Join(root, now.AddDate(0, 0, -1).Format("2006"), now.AddDate(0, 0, -1).Format("01"), now.AddDate(0, 0, -1).Format("02")),
		} {
			_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), "rollout-") && strings.HasSuffix(d.Name(), ".jsonl") {
					out = append(out, p)
				}
				return nil
			})
		}
	case domain.StationAgy:
		root := t.agyRoot
		if root == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				root = filepath.Join(home, ".gemini", "antigravity-cli", "brain")
			}
		}
		if root == "" {
			return nil
		}
		if entries, err := os.ReadDir(root); err == nil {
			for _, ent := range entries {
				if ent.IsDir() {
					out = append(out, filepath.Join(root, ent.Name()))
				}
			}
		}
	}
	return out
}

// SupportsTier1Transcript reports whether station writes a structured local JSONL transcript
// that StarHelm can incrementally tail alongside the native PTY stream.
func SupportsTier1Transcript(station domain.StationID) bool {
	return station == domain.StationClaude || station == domain.StationCodex || station == domain.StationAgy
}

func (t *localTranscriptTailer) getSessionID() string {
	t.mu.RLock()
	sid := t.sessionID
	t.mu.RUnlock()
	return sid
}

func (t *localTranscriptTailer) setSessionIDIfEmpty(sid string) bool {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return false
	}
	t.mu.Lock()
	if t.sessionID != "" {
		t.mu.Unlock()
		return false
	}
	t.sessionID = sid
	t.discoverMisses = 0
	t.nextDiscoverTryAt = time.Time{}
	t.mu.Unlock()
	return true
}

func (t *localTranscriptTailer) SetSessionID(sid string) {
	t.setSessionIDIfEmpty(sid)
}

// Offset returns the last consumed transcript byte offset (lock-free).
func (t *localTranscriptTailer) Offset() int64 {
	if t == nil {
		return 0
	}
	return t.offsetAtomic.Load()
}

// FilePath returns the bound local JSONL transcript path once discovered (empty before discovery).
func (t *localTranscriptTailer) FilePath() string {
	if t == nil {
		return ""
	}
	t.mu.RLock()
	fp := t.filePath
	t.mu.RUnlock()
	return fp
}

// Poll discovers the transcript file if not bound yet, reads any newly appended JSONL lines,
// and returns structured steps + turn lifecycle transitions.
func (t *localTranscriptTailer) Poll(runID string, resumeExisting bool) transcriptDelta {
	var out transcriptDelta
	if !SupportsTier1Transcript(t.station) {
		return out
	}
	fp := t.FilePath()
	if fp == "" {
		t.mu.RLock()
		nextTry := t.nextDiscoverTryAt
		t.mu.RUnlock()
		if !nextTry.IsZero() && time.Now().Before(nextTry) {
			return out
		}
		foundPath, foundSID := t.discoverFile(resumeExisting)
		if foundPath == "" {
			t.mu.Lock()
			t.discoverMisses++
			backoff := 250 * time.Millisecond
			if t.discoverMisses == 2 {
				backoff = 500 * time.Millisecond
			} else if t.discoverMisses >= 3 {
				backoff = time.Second
			}
			t.nextDiscoverTryAt = time.Now().Add(backoff)
			t.mu.Unlock()
			return out
		}
		t.mu.Lock()
		t.filePath = foundPath
		t.discoverMisses = 0
		t.nextDiscoverTryAt = time.Time{}
		t.mu.Unlock()
		fp = foundPath
		if t.setSessionIDIfEmpty(foundSID) {
			out.SessionID = strings.TrimSpace(foundSID)
		}
		// Only fast-forward if PrepareBeforeStart could not find the file pre-launch AND file wasn't modified after launch.
		if resumeExisting && !t.seenPreload {
			if fi, err := os.Stat(fp); err == nil && fi.ModTime().Before(t.launchedAt) {
				t.offset = fi.Size()
				t.offsetAtomic.Store(t.offset)
			}
			t.seenPreload = true
			if t.offset > 0 {
				return out
			}
		}
		t.seenPreload = true
	}

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(fp)
		if err != nil {
			return out
		}
		if fi.Size() < t.offset {
			// File truncated/rewritten -> restart from 0
			t.offset = 0
			t.offsetAtomic.Store(0)
		}
		if fi.Size() == t.offset {
			return out
		}
	}

	f, err := os.Open(fp)
	if err != nil {
		return out
	}
	defer f.Close()

	if runtime.GOOS == "windows" {
		// On Windows NTFS, os.Stat().Size() can lag behind active appends on an open writer handle.
		// Seek to t.offset and attempt a zero-alloc Read into a reusable buffer instead!
		if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
			return out
		}
		if cap(t.readBuf) < 32*1024 {
			t.readBuf = make([]byte, 32*1024)
		} else {
			t.readBuf = t.readBuf[:cap(t.readBuf)]
		}
		n, rErr := f.Read(t.readBuf)
		if n == 0 {
			// Detect genuine file truncation (e.g. rewritten file shorter than offset) via SeekEnd.
			if endPos, sErr := f.Seek(0, io.SeekEnd); sErr == nil && endPos < t.offset {
				t.offset = 0
				t.offsetAtomic.Store(0)
			}
			return out
		}
		const maxPendingLineBytes = 4 * 1024 * 1024
		t.linePending = t.linePending[:0]
		var consumed int64
		var pendingBytes int64
		pendingOverflow := false
		for {
			if n > 0 {
				chunk := t.readBuf[:n]
				pos := 0
				for pos < len(chunk) {
					nl := bytes.IndexByte(chunk[pos:], '\n')
					if nl < 0 {
						rem := chunk[pos:]
						pendingBytes += int64(len(rem))
						if !pendingOverflow {
							if len(t.linePending)+len(rem) <= maxPendingLineBytes {
								t.linePending = append(t.linePending, rem...)
							} else {
								pendingOverflow = true
								t.linePending = nil
							}
						}
						break
					}
					seg := chunk[pos : pos+nl+1]
					pos += nl + 1
					if pendingBytes > 0 {
						consumed += pendingBytes + int64(len(seg))
						if !pendingOverflow && len(t.linePending)+len(seg) <= maxPendingLineBytes {
							t.linePending = append(t.linePending, seg...)
							trimmed := strings.TrimSpace(string(t.linePending))
							if trimmed != "" {
								t.lineSeq++
								t.parseLine(trimmed, runID, &out)
							}
						}
						t.linePending = t.linePending[:0]
						pendingBytes = 0
						pendingOverflow = false
					} else {
						consumed += int64(len(seg))
						if len(seg) <= maxPendingLineBytes {
							trimmed := strings.TrimSpace(string(seg))
							if trimmed != "" {
								t.lineSeq++
								t.parseLine(trimmed, runID, &out)
							}
						}
					}
				}
			}
			if rErr != nil {
				break
			}
			n, rErr = f.Read(t.readBuf)
		}
		t.linePending = t.linePending[:0]
		t.offset += consumed
		t.offsetAtomic.Store(t.offset)
		return out
	}

	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return out
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	var consumed int64
	for {
		line, rErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			// Only consume complete newline-terminated JSONL lines so partial writes are retried next tick.
			if line[len(line)-1] != '\n' {
				break
			}
			consumed += int64(len(line))
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				t.lineSeq++
				t.parseLine(trimmed, runID, &out)
			}
		}
		if rErr != nil {
			break
		}
	}
	t.offset += consumed
	t.offsetAtomic.Store(t.offset)
	return out
}

func claudeProjectDirSlug(workDir string) string {
	wd := strings.TrimSpace(workDir)
	if wd == "" {
		return ""
	}
	wd = filepath.Clean(wd)
	var sb strings.Builder
	sb.Grow(len(wd))
	for _, r := range wd {
		switch r {
		case '\\', '/', ':', ' ', '_', '.':
			sb.WriteByte('-')
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func (t *localTranscriptTailer) discoverFile(resumeExisting bool) (string, string) {
	sid := t.getSessionID()
	switch t.station {
	case domain.StationClaude:
		root := t.claudeRoot
		if root == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				root = filepath.Join(home, ".claude", "projects")
			}
		}
		if root == "" {
			return "", ""
		}
		slugDir := ""
		if slug := claudeProjectDirSlug(t.workDir); slug != "" {
			candDir := filepath.Join(root, slug)
			if fi, err := os.Stat(candDir); err == nil && fi.IsDir() {
				slugDir = candDir
			}
		}
		if sid != "" {
			// Fast O(1) check in Claude's deterministic project-slug directory first!
			if slugDir != "" {
				direct := filepath.Join(slugDir, sid+".jsonl")
				if _, err := os.Stat(direct); err == nil {
					return direct, sid
				}
			}
			// NEVER fall back to findNewestJSONLFile when sessionID is known — wait until our own file is created!
			if p := findFileExactName(root, sid+".jsonl"); p != "" {
				return p, sid
			}
			return "", ""
		}
		if slugDir != "" {
			if p, base := findNewestJSONLFile(slugDir, t.launchedAt.Add(-2*time.Second), "", ".jsonl", t.preExisting); p != "" {
				return p, base
			}
		}
		return findNewestJSONLFile(root, t.launchedAt.Add(-2*time.Second), "", ".jsonl", t.preExisting)

	case domain.StationCodex:
		root := t.codexRoot
		if root == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				root = filepath.Join(home, ".codex", "sessions")
			}
		}
		if root == "" {
			return "", ""
		}
		if sid != "" {
			if p := findFileMatchingSuffixOrContains(root, sid, ".jsonl"); p != "" {
				return p, sid
			}
			return "", ""
		}
		return findNewestCodexRolloutForCwd(root, t.workDir, t.launchedAt.Add(-2*time.Second), t.preExisting, !resumeExisting)

	case domain.StationAgy:
		root := t.agyRoot
		if root == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				root = filepath.Join(home, ".gemini", "antigravity-cli", "brain")
			}
		}
		if root == "" {
			return "", ""
		}
		if sid != "" {
			cand := filepath.Join(root, sid, ".system_generated", "logs", "transcript.jsonl")
			if _, err := os.Stat(cand); err == nil {
				return cand, sid
			}
			cand2 := filepath.Join(root, sid, "transcript.jsonl")
			if _, err := os.Stat(cand2); err == nil {
				return cand2, sid
			}
			return "", ""
		}
		return findNewestAgyTranscript(root, t.launchedAt.Add(-2*time.Second), t.preExisting)
	}
	return "", ""
}

func findNewestJSONLFile(root string, since time.Time, prefix, suffix string, exclude map[string]bool) (string, string) {
	var bestPath string
	var bestMod time.Time
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if len(exclude) > 0 && exclude[normWinPath(p)] {
			return nil
		}
		name := d.Name()
		if prefix != "" && !strings.HasPrefix(name, prefix) {
			return nil
		}
		if suffix != "" && !strings.HasSuffix(strings.ToLower(name), suffix) {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil || info.ModTime().Before(since) {
			return nil
		}
		if info.ModTime().After(bestMod) {
			bestMod = info.ModTime()
			bestPath = p
		}
		return nil
	})
	if bestPath == "" {
		return "", ""
	}
	base := strings.TrimSuffix(filepath.Base(bestPath), filepath.Ext(bestPath))
	return bestPath, base
}

func findNewestCodexRolloutForCwd(root, workDir string, since time.Time, exclude map[string]bool, skipFullRootFallback bool) (string, string) {
	wantCwd := normWinPath(workDir)
	now := time.Now()
	searchDirs := []string{
		filepath.Join(root, now.Format("2006"), now.Format("01"), now.Format("02")),
		filepath.Join(root, now.AddDate(0, 0, -1).Format("2006"), now.AddDate(0, 0, -1).Format("01"), now.AddDate(0, 0, -1).Format("02")),
	}
	if !skipFullRootFallback {
		searchDirs = append(searchDirs, root)
	}
	var bestPath, bestSID string
	var bestMod time.Time
	for idx, dir := range searchDirs {
		if idx == 2 && bestPath != "" {
			break
		}
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if len(exclude) > 0 && exclude[normWinPath(p)] {
				return nil
			}
			name := d.Name()
			if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, ".jsonl") {
				return nil
			}
			info, iErr := d.Info()
			if iErr != nil || info.ModTime().Before(since) || !info.ModTime().After(bestMod) {
				return nil
			}
			sid, cwd := peekCodexSessionMeta(p)
			if wantCwd != "" && (cwd == "" || normWinPath(cwd) != wantCwd) {
				return nil
			}
			bestMod = info.ModTime()
			bestPath = p
			bestSID = sid
			return nil
		})
	}
	return bestPath, bestSID
}

func peekCodexSessionMeta(path string) (sid, cwd string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for i := 0; i < 6 && sc.Scan(); i++ {
		var row struct {
			Type    string `json:"type"`
			Payload struct {
				ID  string `json:"id"`
				Cwd string `json:"cwd"`
			} `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &row) == nil && row.Type == "session_meta" {
			return strings.TrimSpace(row.Payload.ID), strings.TrimSpace(row.Payload.Cwd)
		}
	}
	return "", ""
}

func findNewestAgyTranscript(root string, since time.Time, exclude map[string]bool) (string, string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", ""
	}
	var bestPath, bestSID string
	var bestMod time.Time
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		cid := ent.Name()
		dirPath := filepath.Join(root, cid)
		if len(exclude) > 0 && exclude[normWinPath(dirPath)] {
			continue
		}
		for _, rel := range []string{
			filepath.Join(dirPath, ".system_generated", "logs", "transcript.jsonl"),
			filepath.Join(dirPath, "transcript.jsonl"),
		} {
			fi, sErr := os.Stat(rel)
			if sErr == nil && !fi.ModTime().Before(since) && fi.ModTime().After(bestMod) {
				bestMod = fi.ModTime()
				bestPath = rel
				bestSID = cid
			}
		}
	}
	return bestPath, bestSID
}

func (t *localTranscriptTailer) makeStep(runID, kind, title, raw string) domain.StepEvent {
	now := time.Now()
	if len(raw) > 8192 {
		raw = truncateLine(raw, 4096)
	}
	return domain.StepEvent{
		TaskID:    t.taskID,
		RunID:     runID,
		Timestamp: now.Local().Format("15:04:05"),
		Kind:      kind,
		Title:     title,
		Raw:       raw,
		CreatedAt: now.UTC(),
	}
}

func (t *localTranscriptTailer) parseLine(line, runID string, out *transcriptDelta) {
	switch t.station {
	case domain.StationClaude:
		t.parseClaudeLine(line, runID, out)
	case domain.StationCodex:
		t.parseCodexLine(line, runID, out)
	case domain.StationAgy:
		t.parseAgyLine(line, runID, out)
	}
}

var (
	rePastedContentOpen  = regexp.MustCompile(`(?i)<pasted_content(?:\s+[^>]*)?>\s*`)
	rePastedContentClose = regexp.MustCompile(`(?i)\s*</pasted_content(?:\s+[^>]*)?>`)
)

func stripPastedContentTags(s string) string {
	if !strings.Contains(strings.ToLower(s), "pasted_content") {
		return s
	}
	s = rePastedContentOpen.ReplaceAllString(s, "")
	s = rePastedContentClose.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func (t *localTranscriptTailer) parseClaudeLine(line, runID string, out *transcriptDelta) {
	var row struct {
		Type      string `json:"type"`
		IsMeta    bool   `json:"isMeta"`
		SessionID string `json:"sessionId"`
		Message   struct {
			Role       string          `json:"role"`
			StopReason string          `json:"stop_reason"`
			Content    json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &row) != nil {
		return
	}
	if sid := strings.TrimSpace(row.SessionID); t.setSessionIDIfEmpty(sid) {
		out.SessionID = sid
	}
	if row.IsMeta {
		return
	}
	switch strings.ToLower(row.Type) {
	case "user":
		// Parse content directly so tool_result blocks (Bash/Read outputs!) are NEVER dumped into 对话流 as fake USER steps!
		var strContent string
		if json.Unmarshal(row.Message.Content, &strContent) == nil {
			txt := strings.TrimSpace(stripPastedContentTags(strContent))
			if txt == "" {
				return
			}
			if strings.Contains(txt, "[Request interrupted by user") {
				t.clearBgTasks()
				out.Interrupted = true
				out.TurnDone = false
				return
			}
			// Claude Code delivers background shell/subagent completion via <task-notification> user envelopes!
			if strings.Contains(txt, "<task-notification>") {
				tid := ""
				if m := reClaudeTaskNotifID.FindStringSubmatch(txt); len(m) > 1 {
					tid = m[1]
				}
				t.markBgTaskFinished(tid)
				out.TurnStarted = true
				out.TurnDone = false
				out.PendingBackgroundWork = false
				return
			}
			if strings.HasPrefix(txt, "<local-command") || strings.HasPrefix(txt, "<command-name>") || strings.HasPrefix(txt, "<system-reminder>") {
				return
			}
			t.clearBgTasks()
			out.TurnStarted = true
			out.TurnDone = false
			out.PendingBackgroundWork = false
			out.Interrupted = false
			out.Failed = false
			out.FailMsg = ""
			out.Steps = append(out.Steps, t.makeStep(runID, "USER", truncateMarkdown(txt, 4000), txt))
			return
		}
		var blocks []struct {
			Type      string `json:"type"`
			ToolUseID string `json:"tool_use_id"`
			Text      string `json:"text"`
			Content   any    `json:"content"`
		}
		if json.Unmarshal(row.Message.Content, &blocks) != nil {
			return
		}
		var userTexts []string
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				resTxt := extractClaudeUserContentText(b.Content)
				if strings.Contains(resTxt, "[Request interrupted by user") {
					t.clearBgTasks()
					out.Interrupted = true
					out.TurnDone = false
					continue
				}
				lowRes := strings.ToLower(resTxt)
				if strings.Contains(lowRes, "running in the background") || strings.Contains(lowRes, "background task") && strings.Contains(lowRes, "running") {
					t.markBgTaskStarted(b.ToolUseID)
					out.TurnStarted = true
					out.TurnDone = false
				}
			case "text", "input_text":
				if txt := strings.TrimSpace(stripPastedContentTags(b.Text)); txt != "" {
					if strings.Contains(txt, "[Request interrupted by user") {
						t.clearBgTasks()
						out.Interrupted = true
						out.TurnDone = false
						continue
					}
					if strings.Contains(txt, "<task-notification>") {
						tid := ""
						if m := reClaudeTaskNotifID.FindStringSubmatch(txt); len(m) > 1 {
							tid = m[1]
						}
						t.markBgTaskFinished(tid)
						out.TurnStarted = true
						out.TurnDone = false
						out.PendingBackgroundWork = false
						continue
					}
					if strings.HasPrefix(txt, "<local-command") || strings.HasPrefix(txt, "<command-name>") || strings.HasPrefix(txt, "<system-reminder>") {
						continue
					}
					userTexts = append(userTexts, txt)
				}
			}
		}
		if len(userTexts) > 0 {
			joined := strings.Join(userTexts, "\n")
			t.clearBgTasks()
			out.TurnStarted = true
			out.TurnDone = false
			out.PendingBackgroundWork = false
			out.Interrupted = false
			out.Failed = false
			out.FailMsg = ""
			out.Steps = append(out.Steps, t.makeStep(runID, "USER", truncateMarkdown(joined, 4000), joined))
		}

	case "assistant":
		var blocks []struct {
			ID       string         `json:"id"`
			Type     string         `json:"type"`
			Text     string         `json:"text"`
			Thinking string         `json:"thinking"`
			Name     string         `json:"name"`
			Input    map[string]any `json:"input"`
		}
		hasToolUse := false
		if json.Unmarshal(row.Message.Content, &blocks) == nil && len(blocks) > 0 {
			for _, b := range blocks {
				switch b.Type {
				case "thinking":
					if th := strings.TrimSpace(b.Thinking); th != "" {
						out.Steps = append(out.Steps, t.makeStep(runID, "THINK", truncateLine(th, 320), th))
					}
				case "tool_use", "server_tool_use":
					hasToolUse = true
					out.TurnStarted = true
					out.TurnDone = false
					out.PendingBackgroundWork = false
					out.Interrupted = false
					out.Failed = false
					out.FailMsg = ""
					lowName := strings.ToLower(strings.TrimSpace(b.Name))
					if bgFlag, _ := b.Input["run_in_background"].(bool); bgFlag {
						t.markBgTaskStarted(b.ID)
					} else if lowName == "monitor" || lowName == "schedulewakeup" {
						t.markBgTaskStarted(b.ID)
					} else if lowName == "taskstop" || lowName == "killshell" {
						killID, _ := b.Input["task_id"].(string)
						if killID == "" {
							killID, _ = b.Input["shell_id"].(string)
						}
						t.markBgTaskFinished(killID)
					}
					kind, title := formatStructuredToolStep(b.Name, b.Input)
					out.Steps = append(out.Steps, t.makeStep(runID, kind, title, ""))
				case "text":
					if txt := strings.TrimSpace(b.Text); txt != "" {
						t.lastReply = txt
						out.LastReply = txt
						out.Steps = append(out.Steps, t.makeStep(runID, "OUT", truncateMarkdown(txt, 16000), txt))
					}
				}
			}
		} else {
			var rawAny any
			_ = json.Unmarshal(row.Message.Content, &rawAny)
			if txt := strings.TrimSpace(extractClaudeUserContentText(rawAny)); txt != "" {
				t.lastReply = txt
				out.LastReply = txt
				out.Steps = append(out.Steps, t.makeStep(runID, "OUT", truncateMarkdown(txt, 16000), txt))
			}
		}
		if row.Message.StopReason == "end_turn" && !hasToolUse {
			out.TurnDone = true
			if out.LastReply == "" {
				out.LastReply = t.lastReply
			}
			if t.hasActiveBgTasks() {
				out.PendingBackgroundWork = true
			}
		}
	}
}

func isCodexInjectedSystemPrompt(msg string) bool {
	s := strings.TrimSpace(msg)
	return strings.HasPrefix(s, "<environment_context>") ||
		strings.HasPrefix(s, "<user_instructions>") ||
		strings.HasPrefix(s, "<permissions instructions>") ||
		strings.HasPrefix(s, "<INSTRUCTIONS>") ||
		strings.HasPrefix(s, "# AGENTS.md") ||
		strings.HasPrefix(s, "<collaboration_mode>") ||
		strings.HasPrefix(s, "<turn_aborted>") ||
		strings.HasPrefix(s, "<subagent_notification>") ||
		strings.HasPrefix(s, "<skills_instructions>") ||
		strings.HasPrefix(s, "<skill>") ||
		strings.HasPrefix(s, "<apps_instructions>") ||
		strings.HasPrefix(s, "<developer_instructions>") ||
		strings.HasPrefix(s, "<memory_context>") ||
		strings.HasPrefix(s, "<real_time_context>") ||
		strings.Contains(s, "<!-- magpie:begin -->") ||
		strings.Contains(s, "<!-- magpie:end -->")
}

func (t *localTranscriptTailer) parseCodexLine(line, runID string, out *transcriptDelta) {
	var row struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal([]byte(line), &row) != nil {
		return
	}
	switch row.Type {
	case "session_meta":
		var meta struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(row.Payload, &meta) == nil {
			if sid := strings.TrimSpace(meta.ID); t.setSessionIDIfEmpty(sid) {
				out.SessionID = sid
			}
		}
	case "event_msg":
		var ev struct {
			Type             string `json:"type"`
			Message          string `json:"message"`
			LastAgentMessage string `json:"last_agent_message"`
		}
		if json.Unmarshal(row.Payload, &ev) != nil {
			return
		}
		switch ev.Type {
		case "task_started", "turn_started":
			out.TurnStarted = true
			out.TurnDone = false
			out.Interrupted = false
			out.Failed = false
			out.FailMsg = ""
		case "agent_message":
			if msg := strings.TrimSpace(ev.Message); msg != "" && msg != t.lastReply {
				t.lastReply = msg
				out.LastReply = msg
				out.Steps = append(out.Steps, t.makeStep(runID, "OUT", truncateMarkdown(msg, 16000), msg))
			}
		case "agent_reasoning":
			if msg := strings.TrimSpace(ev.Message); msg != "" {
				out.Steps = append(out.Steps, t.makeStep(runID, "THINK", truncateLine(msg, 320), msg))
			}
		case "task_complete", "turn_complete":
			if msg := strings.TrimSpace(ev.LastAgentMessage); msg != "" && msg != t.lastReply {
				t.lastReply = msg
				out.LastReply = msg
				out.Steps = append(out.Steps, t.makeStep(runID, "OUT", truncateMarkdown(msg, 16000), msg))
			} else if out.LastReply == "" {
				out.LastReply = t.lastReply
			}
			out.TurnDone = true
			if t.hasActiveBgTasks() {
				out.PendingBackgroundWork = true
			}
		case "turn_aborted":
			t.clearBgTasks()
			out.Interrupted = true
			out.TurnDone = false
		case "task_failed", "turn_failed":
			t.clearBgTasks()
			out.Failed = true
			out.FailMsg = strings.TrimSpace(ev.Message)
			out.TurnDone = false
		}
	case "response_item":
		var item struct {
			Type      string          `json:"type"`
			Role      string          `json:"role"`
			CallID    string          `json:"call_id"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Output    string          `json:"output"`
			Action    json.RawMessage `json:"action"`
			Content   []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal(row.Payload, &item) != nil {
			return
		}
		switch item.Type {
		case "message":
			var sb strings.Builder
			for _, c := range item.Content {
				if txt := strings.TrimSpace(c.Text); txt != "" {
					if sb.Len() > 0 {
						sb.WriteByte('\n')
					}
					sb.WriteString(txt)
				}
			}
			msg := strings.TrimSpace(sb.String())
			if msg == "" {
				return
			}
			if item.Role == "user" {
				if isCodexInjectedSystemPrompt(msg) {
					return
				}
				t.clearBgTasks()
				out.TurnStarted = true
				out.TurnDone = false
				out.PendingBackgroundWork = false
				out.Interrupted = false
				out.Failed = false
				out.FailMsg = ""
				out.Steps = append(out.Steps, t.makeStep(runID, "USER", truncateMarkdown(msg, 4000), msg))
			} else if item.Role == "assistant" && msg != t.lastReply {
				t.lastReply = msg
				out.LastReply = msg
				out.Steps = append(out.Steps, t.makeStep(runID, "OUT", truncateMarkdown(msg, 16000), msg))
			}
		case "function_call", "custom_tool_call":
			out.TurnStarted = true
			out.TurnDone = false
			out.PendingBackgroundWork = false
			out.Interrupted = false
			out.Failed = false
			out.FailMsg = ""
			var argsMap map[string]any
			_ = json.Unmarshal([]byte(item.Arguments), &argsMap)
			lowFn := strings.ToLower(strings.TrimSpace(item.Name))
			if lowFn == "spawn_agent" || lowFn == "spawn_agents_on_csv" {
				t.markBgTaskStarted("codex_agent:" + item.CallID)
			} else if lowFn == "close_agent" || lowFn == "kill_agent" {
				aid, _ := argsMap["id"].(string)
				t.markBgTaskFinished(aid)
			}
			kind, title := formatStructuredToolStep(item.Name, argsMap)
			out.Steps = append(out.Steps, t.makeStep(runID, kind, title, item.Arguments))
		case "function_call_output":
			if m := reCodexBgSessionID.FindStringSubmatch(item.Output); len(m) > 1 {
				t.markBgTaskStarted("codex_sess:" + m[1])
				out.TurnStarted = true
				out.TurnDone = false
			} else if strings.Contains(item.Output, "Process exited with code") {
				t.markBgTaskFinished("codex_sess:" + item.CallID)
			}
		case "local_shell_call":
			out.TurnStarted = true
			out.TurnDone = false
			out.Interrupted = false
			out.Failed = false
			out.FailMsg = ""
			var act struct {
				Command []string `json:"command"`
			}
			_ = json.Unmarshal(item.Action, &act)
			cmdStr := strings.Join(act.Command, " ")
			if cmdStr == "" {
				cmdStr = "shell"
			}
			out.Steps = append(out.Steps, t.makeStep(runID, "CMD", truncateLine(cmdStr, 260), cmdStr))
		}
	}
}

func (t *localTranscriptTailer) parseAgyLine(line, runID string, out *transcriptDelta) {
	var row struct {
		Type      string `json:"type"`
		Status    string `json:"status"`
		Source    string `json:"source"`
		Content   string `json:"content"`
		ToolCalls []struct {
			Name     string         `json:"name"`
			Args     map[string]any `json:"args"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal([]byte(line), &row) != nil {
		return
	}
	switch strings.ToUpper(row.Type) {
	case "USER_INPUT":
		txt := extractUserRequestBlock(row.Content)
		if txt == "" {
			txt = strings.TrimSpace(row.Content)
		}
		txt = stripInlineTranscriptSystemTags(txt)
		if txt != "" && !isTranscriptSystemWrapperOnly(txt) {
			t.clearBgTasks()
			out.TurnStarted = true
			out.TurnDone = false
			out.PendingBackgroundWork = false
			out.Interrupted = false
			out.Failed = false
			out.FailMsg = ""
			out.Steps = append(out.Steps, t.makeStep(runID, "USER", truncateMarkdown(txt, 4000), txt))
		}
	case "GENERIC":
		// Antigravity background shell commands / subagents emit a GENERIC step with status=RUNNING
		// ("Tool is running as a background task with task id: ..."). Track each task ID so multi-task
		// parallel runs stay active until ALL background tasks finish!
		lowContent := strings.ToLower(row.Content)
		if strings.EqualFold(strings.TrimSpace(row.Status), "RUNNING") &&
			(strings.Contains(lowContent, "running as a background task") ||
				strings.Contains(lowContent, "background task with task id")) {
			tid := ""
			if m := reAgyBgTaskIDStart.FindStringSubmatch(row.Content); len(m) > 1 {
				tid = m[1]
			}
			t.markBgTaskStarted(tid)
			out.TurnStarted = true
			out.TurnDone = false
			out.PendingBackgroundWork = true
		}
	case "SYSTEM_MESSAGE":
		// Reactive wakeup message from a finished background task/subagent or timer:
		// remove the finished task ID and mark TurnStarted so Antigravity continues its wakeup turn!
		if strings.Contains(row.Content, "<SYSTEM_MESSAGE>") && !strings.Contains(row.Content, "SessionStart hook") {
			finID := ""
			if m := reAgyBgTaskIDDone.FindStringSubmatch(row.Content); len(m) > 1 {
				finID = m[1]
			} else if m := reAgySenderID.FindStringSubmatch(row.Content); len(m) > 1 {
				finID = m[1]
			}
			t.markBgTaskFinished(finID)
			out.TurnStarted = true
			out.TurnDone = false
			out.PendingBackgroundWork = false
		}
	case "PLANNER_RESPONSE":
		for _, tc := range row.ToolCalls {
			out.TurnStarted = true
			out.TurnDone = false
			out.PendingBackgroundWork = false
			out.Interrupted = false
			out.Failed = false
			out.FailMsg = ""
			name := strings.TrimSpace(tc.Name)
			args := tc.Args
			if name == "" && strings.TrimSpace(tc.Function.Name) != "" {
				name = strings.TrimSpace(tc.Function.Name)
				if args == nil && strings.TrimSpace(tc.Function.Arguments) != "" {
					_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
				}
			}
			// Launching a subagent or non-daemon timer also causes Antigravity to yield and wait reactively.
			if strings.EqualFold(name, "invoke_subagent") {
				t.markBgTaskStarted("")
			} else if strings.EqualFold(name, "schedule") {
				isDaemon, _ := args["IsDaemon"].(bool)
				if !isDaemon {
					t.markBgTaskStarted("")
				}
			} else if strings.EqualFold(name, "manage_task") {
				act, _ := args["Action"].(string)
				if strings.EqualFold(act, "kill") {
					tid, _ := args["TaskId"].(string)
					t.markBgTaskFinished(tid)
				}
			} else if strings.EqualFold(name, "manage_subagents") {
				act, _ := args["Action"].(string)
				if strings.EqualFold(act, "kill_all") {
					t.clearBgTasks()
				} else if strings.EqualFold(act, "kill") {
					t.markBgTaskFinished("")
				}
			}
			kind, title := formatStructuredToolStep(name, args)
			out.Steps = append(out.Steps, t.makeStep(runID, kind, title, ""))
		}
		if txt := strings.TrimSpace(row.Content); txt != "" {
			t.lastReply = txt
			out.LastReply = txt
			out.Steps = append(out.Steps, t.makeStep(runID, "OUT", truncateMarkdown(txt, 16000), txt))
		}
		if len(row.ToolCalls) == 0 && strings.TrimSpace(row.Content) != "" {
			out.TurnDone = true
			if t.hasActiveBgTasks() {
				out.PendingBackgroundWork = true
			}
		}
	}
}

func extractUserRequestBlock(raw string) string {
	start := strings.Index(raw, "<USER_REQUEST>")
	end := strings.Index(raw, "</USER_REQUEST>")
	if start >= 0 && end > start+len("<USER_REQUEST>") {
		return strings.TrimSpace(raw[start+len("<USER_REQUEST>") : end])
	}
	return ""
}

func formatStructuredToolStep(name string, input map[string]any) (kind, title string) {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return "TOOL", "调用工具"
	}
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := input[k]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}
	if low == "bash" || low == "shell" || low == "run_command" || low == "exec_command" || low == "terminal" {
		if cmd := getStr("command", "cmd", "CommandLine"); cmd != "" {
			return "CMD", truncateLine(cmd, 260)
		}
		return "CMD", name
	}
	if target := getStr("file_path", "path", "Path", "TargetFile", "pattern", "query", "url"); target != "" {
		return "TOOL", fmt.Sprintf("%s %s", name, truncateLine(target, 200))
	}
	return "TOOL", name
}
