package agents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"starhelm/internal/domain"
)

var adoptSessionUUIDRe = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// InspectAgyLocalSession performs a lightweight read-only inspection of an Antigravity CLI
// conversation directory under `~/.gemini/antigravity-cli/brain/<sessionID>/`.
func InspectAgyLocalSession(sessionID string) DesktopSessionInfo {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return DesktopSessionInfo{}
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return DesktopSessionInfo{}
	}
	return inspectAgyLocalSessionInDir(filepath.Join(home, ".gemini", "antigravity-cli", "brain"), sid)
}

func inspectAgyLocalSessionInDir(brainRoot, sid string) DesktopSessionInfo {
	sid = strings.TrimSpace(sid)
	if sid == "" || strings.TrimSpace(brainRoot) == "" {
		return DesktopSessionInfo{}
	}
	var filePath string
	for _, fname := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
		cand := filepath.Join(brainRoot, sid, ".system_generated", "logs", fname)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			filePath = cand
			break
		}
	}
	if filePath == "" {
		return DesktopSessionInfo{}
	}
	return InspectLocalTranscriptFile(domain.StationAgy, sid, filePath)
}

// InspectLocalTranscriptFile inspects any supported local CLI JSONL transcript file (Antigravity, Claude, Codex),
// returning its rendered terminal screen, latest assistant reply, and live working/done state.
func InspectLocalTranscriptFile(station domain.StationID, sessionID, filePath string) DesktopSessionInfo {
	fp := strings.TrimSpace(filePath)
	if fp == "" {
		return DesktopSessionInfo{}
	}
	fi, err := os.Stat(fp)
	if err != nil || fi.IsDir() {
		return DesktopSessionInfo{}
	}

	screen, ok := ResolveOrcaTranscriptScreenByPath(context.Background(), "adopt:"+fp, fp, "")
	state, latestMsg := inspectTranscriptTail(station, fp, fi.ModTime())
	if !ok && screen == "" {
		return DesktopSessionInfo{
			Found:         true,
			SessionID:     strings.TrimSpace(sessionID),
			State:         state,
			UpdatedAt:     fi.ModTime().UTC(),
			LatestMessage: latestMsg,
		}
	}
	return DesktopSessionInfo{
		Found:         true,
		SessionID:     strings.TrimSpace(sessionID),
		State:         state,
		UpdatedAt:     fi.ModTime().UTC(),
		LiveScreen:    screen,
		LatestMessage: latestMsg,
	}
}

func extractAssistantTextFromJSONObj(obj map[string]any) string {
	// 1. Claude / OpenAI message.content (string or array of {type:"text", text:"..."})
	if msg, ok := obj["message"].(map[string]any); ok {
		if s, ok := msg["content"].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
		if arr, ok := msg["content"].([]any); ok {
			var parts []string
			for _, item := range arr {
				if im, ok := item.(map[string]any); ok {
					if strings.EqualFold(asString(im["type"]), "text") {
						if txt := strings.TrimSpace(asString(im["text"])); txt != "" {
							parts = append(parts, txt)
						}
					}
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	}
	// 2. Antigravity / Gemini parts[] or content/text fields
	if parts, ok := obj["parts"].([]any); ok {
		var texts []string
		for _, item := range parts {
			if im, ok := item.(map[string]any); ok {
				if txt := strings.TrimSpace(asString(im["text"])); txt != "" {
					texts = append(texts, txt)
				}
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n")
		}
	}
	if s := strings.TrimSpace(asString(obj["content"])); s != "" {
		return s
	}
	if s := strings.TrimSpace(asString(obj["text"])); s != "" {
		return s
	}
	// 3. Codex response_item payload.content[]
	if payload, ok := obj["payload"].(map[string]any); ok {
		if arr, ok := payload["content"].([]any); ok {
			var texts []string
			for _, item := range arr {
				if im, ok := item.(map[string]any); ok {
					if txt := strings.TrimSpace(asString(im["text"])); txt != "" {
						texts = append(texts, txt)
					}
				}
			}
			if len(texts) > 0 {
				return strings.Join(texts, "\n")
			}
		}
	}
	return ""
}

func inspectTranscriptTail(station domain.StationID, filePath string, mtime time.Time) (string, string) {
	lines, _, err := readFileTailLines(filePath, 192*1024)
	if err != nil || len(lines) == 0 {
		if time.Since(mtime) < 12*time.Second {
			return "working", ""
		}
		return "done", ""
	}
	age := time.Since(mtime)
	latestMsg := ""
	state := ""

	// Scan backwards to find the last substantive event/role and latest assistant text in the JSONL transcript.
	for i := len(lines) - 1; i >= 0; i-- {
		ln := strings.TrimSpace(lines[i])
		if ln == "" {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(ln), &obj) != nil {
			continue
		}
		typ := strings.ToLower(strings.TrimSpace(asString(obj["type"])))
		role := strings.ToLower(strings.TrimSpace(asString(obj["role"])))

		if typ == "assistant" || typ == "model" || role == "assistant" || role == "model" {
			if latestMsg == "" {
				latestMsg = extractAssistantTextFromJSONObj(obj)
			}
			if state == "" {
				if msg, ok := obj["message"].(map[string]any); ok {
					stopReason := strings.ToLower(strings.TrimSpace(asString(msg["stop_reason"])))
					if stopReason == "tool_use" {
						if age < 2*time.Minute {
							state = "working"
						} else {
							state = "done"
						}
					} else if stopReason == "end_turn" || stopReason == "stop_sequence" {
						state = "done"
					}
				}
				if state == "" {
					if _, hasTools := obj["tool_calls"]; hasTools {
						if age < 2*time.Minute {
							state = "working"
						} else {
							state = "done"
						}
					}
				}
				if state == "" {
					if parts, ok := obj["parts"].([]any); ok {
						for _, p := range parts {
							if pm, ok := p.(map[string]any); ok {
								if _, hasFC := pm["functionCall"]; hasFC {
									if age < 2*time.Minute {
										state = "working"
									} else {
										state = "done"
									}
									break
								}
							}
						}
					}
				}
				if state == "" {
					if age < 4*time.Second {
						state = "working"
					} else {
						state = "done"
					}
				}
			}
			if state != "" && latestMsg != "" {
				return state, latestMsg
			}
			continue
		}

		if typ == "user" || role == "user" || typ == "tool_call" || typ == "function_call" || typ == "tool_use" || typ == "tool_result" || typ == "function_response" {
			if state == "" {
				if age < 2*time.Minute {
					state = "working"
				} else {
					state = "done"
				}
			}
			continue
		}

		// Codex response_item / event_msg entries
		if typ == "event_msg" {
			if payload, ok := obj["payload"].(map[string]any); ok {
				pt := strings.ToLower(strings.TrimSpace(asString(payload["type"])))
				if state == "" {
					switch pt {
					case "task_complete", "turn_aborted":
						state = "done"
					case "task_started", "agent_reasoning", "user_message":
						if age < 2*time.Minute {
							state = "working"
						} else {
							state = "done"
						}
					}
				}
			}
			continue
		}
		if typ == "response_item" {
			if payload, ok := obj["payload"].(map[string]any); ok {
				pt := strings.ToLower(strings.TrimSpace(asString(payload["type"])))
				pr := strings.ToLower(strings.TrimSpace(asString(payload["role"])))
				if pr == "assistant" {
					if latestMsg == "" {
						latestMsg = extractAssistantTextFromJSONObj(obj)
					}
					if state == "" {
						if age < 4*time.Second {
							state = "working"
						} else {
							state = "done"
						}
					}
				} else if state == "" && (pt == "function_call" || pt == "function_call_output" || pr == "user") {
					if age < 2*time.Minute {
						state = "working"
					} else {
						state = "done"
					}
				}
			}
			if state != "" && latestMsg != "" {
				return state, latestMsg
			}
		}
	}
	if state == "" {
		if age < 8*time.Second {
			state = "working"
		} else {
			state = "done"
		}
	}
	return state, latestMsg
}

// DiscoverActiveLocalTranscript resolves a local CLI JSONL transcript file and canonical StationID
// for an external session using explicit path, explicit sessionID, or bounded recency + workDir scoring.
func DiscoverActiveLocalTranscript(engineHint, workDir, sessionID, explicitPath string) (domain.StationID, string, string) {
	return DiscoverActiveLocalTranscriptWithExclusions(engineHint, workDir, sessionID, explicitPath, nil, nil)
}

// DiscoverActiveLocalTranscriptWithExclusions behaves like DiscoverActiveLocalTranscript while skipping
// sessions/paths already owned by other active StarHelm tasks during heuristic auto-discovery.
func DiscoverActiveLocalTranscriptWithExclusions(
	engineHint, workDir, sessionID, explicitPath string,
	excludeSessionIDs map[string]bool,
	excludePaths map[string]bool,
) (domain.StationID, string, string) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", strings.TrimSpace(sessionID), ""
	}
	return discoverActiveLocalTranscriptInRoots(
		filepath.Join(home, ".gemini", "antigravity-cli", "brain"),
		filepath.Join(home, ".claude", "projects"),
		filepath.Join(home, ".codex", "sessions"),
		engineHint, workDir, sessionID, explicitPath,
		excludeSessionIDs, excludePaths,
	)
}

func normalizeExternalEngineStation(engineHint string) domain.StationID {
	switch strings.ToLower(strings.TrimSpace(engineHint)) {
	case "agy", "antigravity", "antigravity-cli", "gemini":
		return domain.StationAgy
	case "claude", "claude-code", "claudecode", "cc":
		return domain.StationClaude
	case "codex", "codex-cli", "openai-codex":
		return domain.StationCodex
	case "cursor", "cursor-agent":
		return domain.StationCursor
	case "orca", "orca-desktop":
		return domain.StationOrca
	case "t3", "t3code", "t3-code":
		return domain.StationT3Code
	default:
		return ""
	}
}

func inferStationFromTranscriptPath(fp string) (domain.StationID, string) {
	slashed := strings.ToLower(filepath.ToSlash(filepath.Clean(fp)))
	switch {
	case strings.Contains(slashed, "/.gemini/antigravity-cli/brain/"):
		// .../.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript*.jsonl
		marker := "/.gemini/antigravity-cli/brain/"
		if idx := strings.Index(slashed, marker); idx >= 0 {
			rest := filepath.ToSlash(filepath.Clean(fp))[idx+len(marker):]
			if slash := strings.IndexByte(rest, '/'); slash > 0 {
				return domain.StationAgy, rest[:slash]
			}
		}
		return domain.StationAgy, ""
	case strings.Contains(slashed, "/.claude/projects/"):
		base := strings.TrimSuffix(filepath.Base(fp), filepath.Ext(fp))
		return domain.StationClaude, base
	case strings.Contains(slashed, "/.codex/sessions/"):
		base := strings.TrimSuffix(filepath.Base(fp), filepath.Ext(fp))
		// rollout-2026-12-21T10-00-00-<uuid> -> extract trailing UUID if present
		if m := adoptSessionUUIDRe.FindString(base); m != "" {
			return domain.StationCodex, m
		}
		return domain.StationCodex, base
	default:
		return "", ""
	}
}

func isSafeAdoptTranscriptPath(fp string) bool {
	s := strings.TrimSpace(fp)
	if s == "" {
		return false
	}
	// Reject UNC network paths (\\server\share or //server/share) and non-JSONL files.
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, "//") {
		return false
	}
	if !strings.EqualFold(filepath.Ext(s), ".jsonl") {
		return false
	}
	return true
}

func discoverActiveLocalTranscriptInRoots(
	agyBrainRoot, claudeProjectsRoot, codexSessionsRoot, engineHint, workDir, sessionID, explicitPath string,
	excludeSessionIDs map[string]bool,
	excludePaths map[string]bool,
) (domain.StationID, string, string) {
	sid := strings.TrimSpace(sessionID)
	exp := strings.TrimSpace(explicitPath)

	// 1. Explicit transcriptPath (strictly .jsonl, no UNC paths)
	if exp != "" && isSafeAdoptTranscriptPath(exp) {
		if fi, err := os.Stat(exp); err == nil && !fi.IsDir() {
			st, inferredSID := inferStationFromTranscriptPath(exp)
			if st == "" {
				st = normalizeExternalEngineStation(engineHint)
			}
			if sid == "" {
				sid = inferredSID
			}
			return st, sid, filepath.Clean(exp)
		}
	}

	hintSt := normalizeExternalEngineStation(engineHint)

	// 2. Explicit sessionID -> direct O(1) / targeted lookup across CLI stores
	if sid != "" {
		checkOrder := []domain.StationID{domain.StationAgy, domain.StationClaude, domain.StationCodex}
		if hintSt == domain.StationClaude || hintSt == domain.StationCodex || hintSt == domain.StationAgy {
			reordered := []domain.StationID{hintSt}
			for _, st := range checkOrder {
				if st != hintSt {
					reordered = append(reordered, st)
				}
			}
			checkOrder = reordered
		}
		for _, st := range checkOrder {
			switch st {
			case domain.StationAgy:
				for _, fname := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
					cand := filepath.Join(agyBrainRoot, sid, ".system_generated", "logs", fname)
					if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
						return domain.StationAgy, sid, cand
					}
				}
			case domain.StationClaude:
				if p := findFileExactName(claudeProjectsRoot, sid+".jsonl"); p != "" {
					return domain.StationClaude, sid, p
				}
			case domain.StationCodex:
				if p := findFileMatchingSuffixOrContains(codexSessionsRoot, sid, ".jsonl"); p != "" {
					return domain.StationCodex, sid, p
				}
			}
		}
		return hintSt, sid, ""
	}

	// 3. No sessionID provided -> bounded recency + workDir match across recent (<= 10m) transcript files.
	// Never blindly guess when neither workDir nor a supported CLI engineHint is known,
	// and never scan CLI transcripts when caller explicitly declared a non-CLI client (e.g. cursor/windsurf/external).
	if strings.TrimSpace(engineHint) != "" && hintSt != domain.StationAgy && hintSt != domain.StationClaude && hintSt != domain.StationCodex {
		return hintSt, "", ""
	}
	normWD := strings.ToLower(strings.TrimRight(filepath.ToSlash(filepath.Clean(strings.TrimSpace(workDir))), "/"))
	if normWD == "." || normWD == "/" {
		normWD = ""
	}
	if normWD == "" && hintSt == "" {
		return "", "", ""
	}
	type candidate struct {
		station domain.StationID
		sid     string
		path    string
		mtime   time.Time
		score   int
	}
	now := time.Now()
	cutoff := now.Add(-10 * time.Minute)
	wdBase := ""
	if normWD != "" {
		wdBase = strings.ToLower(filepath.Base(normWD))
	}

	var cands []candidate
	addCand := func(st domain.StationID, id, p string, mod time.Time) {
		if mod.Before(cutoff) {
			return
		}
		if len(excludeSessionIDs) > 0 && id != "" && excludeSessionIDs[strings.ToLower(strings.TrimSpace(id))] {
			return
		}
		if len(excludePaths) > 0 && excludePaths[strings.ToLower(filepath.Clean(p))] {
			return
		}
		sc := 0
		if hintSt == st {
			sc += 40
		}
		if now.Sub(mod) <= 30*time.Second {
			sc += 35
		} else if now.Sub(mod) <= 2*time.Minute {
			sc += 20
		} else {
			sc += 5
		}
		if normWD != "" {
			// Check first 8KB for workDir / project path match
			if head := readSmallFilePrefix(p, 8192); head != "" {
				lowHead := strings.ToLower(strings.ReplaceAll(head, "\\\\", "/"))
				lowHead = strings.ReplaceAll(lowHead, "\\", "/")
				if strings.Contains(lowHead, normWD) {
					sc += 100
				} else if wdBase != "" && len(wdBase) >= 3 && strings.Contains(lowHead, wdBase) {
					sc += 30
				}
			}
		}
		cands = append(cands, candidate{station: st, sid: id, path: p, mtime: mod, score: sc})
	}

	shouldScan := func(st domain.StationID) bool {
		return hintSt == "" || hintSt == st
	}

	if shouldScan(domain.StationAgy) {
		if entries, err := os.ReadDir(agyBrainRoot); err == nil {
			for _, ent := range entries {
				if !ent.IsDir() {
					continue
				}
				for _, fname := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
					cand := filepath.Join(agyBrainRoot, ent.Name(), ".system_generated", "logs", fname)
					if fi, sErr := os.Stat(cand); sErr == nil && !fi.IsDir() {
						addCand(domain.StationAgy, ent.Name(), cand, fi.ModTime())
						break
					}
				}
			}
		}
	}
	if shouldScan(domain.StationClaude) {
		if matches, err := filepath.Glob(filepath.Join(claudeProjectsRoot, "*", "*.jsonl")); err == nil {
			for _, p := range matches {
				if fi, sErr := os.Stat(p); sErr == nil && !fi.IsDir() {
					id := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
					addCand(domain.StationClaude, id, p, fi.ModTime())
				}
			}
		}
	}
	if shouldScan(domain.StationCodex) {
		for _, day := range []time.Time{now, now.AddDate(0, 0, -1)} {
			pat := filepath.Join(codexSessionsRoot, day.Format("2006"), day.Format("01"), day.Format("02"), "*.jsonl")
			if matches, err := filepath.Glob(pat); err == nil {
				for _, p := range matches {
					if fi, sErr := os.Stat(p); sErr == nil && !fi.IsDir() {
						_, id := inferStationFromTranscriptPath(p)
						addCand(domain.StationCodex, id, p, fi.ModTime())
					}
				}
			}
		}
	}

	if len(cands) == 0 {
		return hintSt, "", ""
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].mtime.After(cands[j].mtime)
	})
	best := cands[0]
	if normWD != "" {
		// When workDir is known, require an actual workspace match so a concurrent session in another repo is never hijacked.
		if best.score < 100 {
			return hintSt, "", ""
		}
	} else {
		// Without workDir (engineHint only), only bind if there is a single unambiguous active session within 45s.
		freshCnt := 0
		for _, c := range cands {
			if now.Sub(c.mtime) <= 45*time.Second {
				freshCnt++
			}
		}
		if freshCnt != 1 || now.Sub(best.mtime) > 45*time.Second {
			return hintSt, "", ""
		}
	}
	return best.station, best.sid, best.path
}

func readSmallFilePrefix(path string, maxBytes int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, maxBytes)
	n, _ := f.Read(buf)
	if n <= 0 {
		return ""
	}
	return string(buf[:n])
}
