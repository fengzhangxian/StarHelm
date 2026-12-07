package agents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var orcaSSOTResumeUUIDRe = regexp.MustCompile(`(?i)(?:--conversation|--resume|\bresume)\s+["']?([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})["']?`)

var globalTranscriptMainRev atomic.Uint64

const orcaTranscriptCacheMaxEntries = 24

type transcriptFastToolCall struct {
	Name     string `json:"name"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

type transcriptFastContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
}

type transcriptFastEvent struct {
	Type      string                   `json:"type"`
	Content   json.RawMessage          `json:"content"`
	ToolCalls []transcriptFastToolCall `json:"tool_calls"`
	Message   *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Payload *struct {
		Type    string          `json:"type"`
		Name    string          `json:"name"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"payload"`
}

// transcriptIncrementalParser maintains byte-offset streaming state for a single local JSONL
// transcript file (Antigravity / Claude Code / Codex). On each append, it seeks directly to the
// previously parsed byte offset and decodes ONLY newly written complete lines — turning O(N)
// multi-MB re-parses into O(delta) <0.1ms updates (200x–500x faster on long sessions).
type transcriptIncrementalParser struct {
	filePath          string
	offset            int64
	lines             []string
	outBytes          int
	pendingToolTotal  int
	pendingToolCounts map[string]int
	pendingToolOrder  []string
	committedMain     string
	committedLinesLen int
	needFullFormat    bool
	mainStr           string
	mainHash          string
	mainRev           uint64
	readBuf           []byte
}

func newTranscriptIncrementalParser() *transcriptIncrementalParser {
	return &transcriptIncrementalParser{
		pendingToolCounts: map[string]int{},
	}
}

func (p *transcriptIncrementalParser) reset(filePath string) {
	p.filePath = filePath
	p.offset = 0
	p.lines = p.lines[:0]
	p.outBytes = 0
	p.pendingToolTotal = 0
	clear(p.pendingToolCounts)
	p.pendingToolOrder = p.pendingToolOrder[:0]
	p.committedMain = ""
	p.committedLinesLen = 0
	p.needFullFormat = true
	p.mainStr = ""
	p.mainHash = ""
}

func stripInlineTranscriptSystemTags(s string) string {
	for {
		start := strings.Index(s, "<system-reminder>")
		if start < 0 {
			break
		}
		end := strings.Index(s[start:], "</system-reminder>")
		if end < 0 {
			break
		}
		s = strings.TrimSpace(s[:start] + "\n" + s[start+end+len("</system-reminder>"):])
	}
	return strings.TrimSpace(s)
}

func (p *transcriptIncrementalParser) formatPendingToolsLine() string {
	if p.pendingToolTotal == 0 {
		return ""
	}
	parts := make([]string, 0, min(len(p.pendingToolOrder), 4))
	for i, name := range p.pendingToolOrder {
		if i >= 3 {
			parts = append(parts, fmt.Sprintf("+%d", len(p.pendingToolOrder)-3))
			break
		}
		if cnt := p.pendingToolCounts[name]; cnt > 1 {
			parts = append(parts, fmt.Sprintf("%s×%d", name, cnt))
		} else {
			parts = append(parts, name)
		}
	}
	return fmt.Sprintf("● Called %d tool(s) (%s)", p.pendingToolTotal, strings.Join(parts, ", "))
}

func (p *transcriptIncrementalParser) flushPendingTools() {
	if p.pendingToolTotal == 0 {
		return
	}
	p.lines = append(p.lines, p.formatPendingToolsLine())
	p.pendingToolTotal = 0
	clear(p.pendingToolCounts)
	p.pendingToolOrder = p.pendingToolOrder[:0]
}

func (p *transcriptIncrementalParser) recordTools(names []string, total int) {
	if total <= 0 {
		return
	}
	p.pendingToolTotal += total
	for _, name := range names {
		if name == "" {
			continue
		}
		if _, ok := p.pendingToolCounts[name]; !ok {
			p.pendingToolOrder = append(p.pendingToolOrder, name)
		}
		p.pendingToolCounts[name]++
	}
}

var (
	tokUserInput       = []byte(`"USER_INPUT"`)
	tokPlannerResponse = []byte(`"PLANNER_RESPONSE"`)
	tokRoleUser        = []byte(`"user"`)
	tokRoleAssistant   = []byte(`"assistant"`)
	tokResponseItem    = []byte(`"response_item"`)
	tokUnicodeEsc      = []byte(`\u`)
)

func lineMayBeTranscriptTurn(line []byte) bool {
	if bytes.Contains(line, tokUserInput) ||
		bytes.Contains(line, tokPlannerResponse) ||
		bytes.Contains(line, tokRoleUser) ||
		bytes.Contains(line, tokRoleAssistant) ||
		bytes.Contains(line, tokResponseItem) {
		return true
	}
	return bytes.Contains(line, tokUnicodeEsc)
}

func (p *transcriptIncrementalParser) processJSONLine(raw []byte) {
	const maxOutBytes = 1536 * 1024
	line := bytes.TrimSpace(raw)
	if len(line) == 0 || !lineMayBeTranscriptTurn(line) {
		return
	}
	var ev transcriptFastEvent
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	prevLen := len(p.lines)
	defer func() {
		for i := prevLen; i < len(p.lines); i++ {
			p.outBytes += len(p.lines[i]) + 1
		}
		if p.outBytes > maxOutBytes && len(p.lines) > 64 {
			drop := 0
			for drop < len(p.lines)-64 && p.outBytes > maxOutBytes*4/5 {
				p.outBytes -= len(p.lines[drop]) + 1
				drop++
			}
			if drop > 0 {
				kept := balanceHeadTruncatedFences(p.lines[:drop], p.lines[drop:])
				p.lines = append([]string(nil), kept...)
				p.outBytes = 0
				for _, ln := range p.lines {
					p.outBytes += len(ln) + 1
				}
				p.needFullFormat = true
			}
		}
	}()

	switch ev.Type {
	case "USER_INPUT":
		var content string
		if len(ev.Content) > 0 && ev.Content[0] == '"' {
			_ = json.Unmarshal(ev.Content, &content)
		}
		body := stripInlineTranscriptSystemTags(extractUserRequestBody(content))
		if isTranscriptSystemWrapperOnly(body) {
			return
		}
		p.flushPendingTools()
		if len(p.lines) > 0 {
			p.lines = append(p.lines, "")
		}
		for i, ln := range strings.Split(body, "\n") {
			if i == 0 {
				p.lines = append(p.lines, "> "+strings.TrimRight(ln, "\r"))
			} else {
				p.lines = append(p.lines, "  "+strings.TrimRight(ln, "\r"))
			}
		}
	case "PLANNER_RESPONSE":
		var respTxt string
		if len(ev.Content) > 0 && ev.Content[0] == '"' {
			_ = json.Unmarshal(ev.Content, &respTxt)
		}
		if strings.TrimSpace(respTxt) != "" {
			p.flushPendingTools()
			p.lines = append(p.lines, "")
			p.lines = append(p.lines, formatAssistantTranscriptLines(respTxt)...)
		}
		if len(ev.ToolCalls) > 0 {
			names := make([]string, 0, len(ev.ToolCalls))
			for _, tc := range ev.ToolCalls {
				name := tc.Name
				if name == "" {
					name = tc.Function.Name
				}
				if name != "" {
					names = append(names, name)
				}
			}
			p.recordTools(names, len(ev.ToolCalls))
		}
	case "user", "assistant":
		if ev.Message == nil {
			return
		}
		role := ev.Message.Role
		if role == "" {
			role = ev.Type
		}
		var texts []string
		var tools []string
		cRaw := bytes.TrimSpace(ev.Message.Content)
		if len(cRaw) > 0 && cRaw[0] == '"' {
			var cs string
			if json.Unmarshal(cRaw, &cs) == nil && strings.TrimSpace(cs) != "" {
				texts = append(texts, strings.TrimSpace(cs))
			}
		} else if len(cRaw) > 0 && cRaw[0] == '[' {
			var blocks []transcriptFastContentBlock
			if json.Unmarshal(cRaw, &blocks) == nil {
				for _, blk := range blocks {
					if blk.Type == "text" {
						if tx := strings.TrimSpace(blk.Text); tx != "" {
							texts = append(texts, tx)
						}
					} else if blk.Type == "tool_use" && blk.Name != "" {
						tools = append(tools, blk.Name)
					}
				}
			}
		}
		if role == "user" && len(texts) > 0 {
			joined := stripInlineTranscriptSystemTags(strings.Join(texts, "\n"))
			if isTranscriptSystemWrapperOnly(joined) {
				return
			}
			p.flushPendingTools()
			if len(p.lines) > 0 {
				p.lines = append(p.lines, "")
			}
			for i, ln := range strings.Split(joined, "\n") {
				if i == 0 {
					p.lines = append(p.lines, "> "+strings.TrimRight(ln, "\r"))
				} else {
					p.lines = append(p.lines, "  "+strings.TrimRight(ln, "\r"))
				}
			}
		} else if role == "assistant" {
			if len(texts) > 0 {
				p.flushPendingTools()
				p.lines = append(p.lines, "")
				p.lines = append(p.lines, formatAssistantTranscriptLines(strings.Join(texts, "\n"))...)
			}
			if len(tools) > 0 {
				p.recordTools(tools, len(tools))
			}
		}
	case "response_item":
		if ev.Payload == nil {
			return
		}
		pl := ev.Payload
		if pl.Type == "function_call" || pl.Type == "custom_tool_call" {
			if name := strings.TrimSpace(pl.Name); name != "" {
				p.recordTools([]string{name}, 1)
			}
			return
		}
		if pl.Type != "message" {
			return
		}
		var texts []string
		pcRaw := bytes.TrimSpace(pl.Content)
		if len(pcRaw) > 0 && pcRaw[0] == '"' {
			var cs string
			if json.Unmarshal(pcRaw, &cs) == nil && strings.TrimSpace(cs) != "" {
				texts = append(texts, strings.TrimSpace(cs))
			}
		} else if len(pcRaw) > 0 && pcRaw[0] == '[' {
			var items []transcriptFastContentBlock
			if json.Unmarshal(pcRaw, &items) == nil {
				for _, it := range items {
					if tx := strings.TrimSpace(it.Text); tx != "" {
						texts = append(texts, tx)
					}
				}
			}
		}
		if len(texts) == 0 {
			return
		}
		if pl.Role == "user" {
			joined := stripInlineTranscriptSystemTags(strings.Join(texts, "\n"))
			if isTranscriptSystemWrapperOnly(joined) {
				return
			}
			p.flushPendingTools()
			if len(p.lines) > 0 {
				p.lines = append(p.lines, "")
			}
			for i, ln := range strings.Split(joined, "\n") {
				if i == 0 {
					p.lines = append(p.lines, "> "+strings.TrimRight(ln, "\r"))
				} else {
					p.lines = append(p.lines, "  "+strings.TrimRight(ln, "\r"))
				}
			}
		} else if pl.Role == "assistant" {
			p.flushPendingTools()
			p.lines = append(p.lines, "")
			p.lines = append(p.lines, formatAssistantTranscriptLines(strings.Join(texts, "\n"))...)
		}
	}
}

func (p *transcriptIncrementalParser) rebuildFormattedMain() {
	const maxFormattedMainBytes = 512 * 1024
	if p.needFullFormat || p.committedLinesLen > len(p.lines) {
		p.committedMain = preformatOrcaTranscriptMain(p.lines)
		p.committedLinesLen = len(p.lines)
		p.needFullFormat = false
	} else if p.committedLinesLen < len(p.lines) {
		delta := p.lines[p.committedLinesLen:]
		hasLeadingBlank := len(delta) > 0 && strings.TrimSpace(delta[0]) == ""
		deltaStr := preformatOrcaTranscriptMain(delta)
		p.committedLinesLen = len(p.lines)
		if deltaStr != "" {
			if p.committedMain == "" {
				p.committedMain = deltaStr
			} else if hasLeadingBlank {
				p.committedMain = p.committedMain + "\n\n" + deltaStr
			} else {
				p.committedMain = p.committedMain + "\n" + deltaStr
			}
			if len(p.committedMain) > maxFormattedMainBytes {
				cutByte := len(p.committedMain) - maxFormattedMainBytes
				nl := strings.IndexByte(p.committedMain[cutByte:], '\n')
				if nl >= 0 {
					splitPos := cutByte + nl + 1
					droppedLines := strings.Split(p.committedMain[:splitPos], "\n")
					keptLines := strings.Split(p.committedMain[splitPos:], "\n")
					keptLines = balanceHeadTruncatedFences(droppedLines, keptLines)
					p.committedMain = strings.Join(keptLines, "\n")
				} else {
					res := p.committedMain[cutByte:]
					for len(res) > 0 && (res[0]&0xC0) == 0x80 {
						res = res[1:]
					}
					p.committedMain = res
				}
			}
		}
	}

	nextMain := p.committedMain
	if p.pendingToolTotal > 0 {
		pendingLine := p.formatPendingToolsLine()
		if nextMain == "" {
			nextMain = pendingLine
		} else {
			nextMain = nextMain + "\n" + pendingLine
		}
	}
	if nextMain != p.mainStr {
		p.mainStr = nextMain
		rev := globalTranscriptMainRev.Add(1)
		p.mainRev = rev
		p.mainHash = strconv.FormatUint(rev, 36) + ":" + strconv.Itoa(len(nextMain))
	}
}

// feedDeltaBytes parses complete newline-terminated lines directly from an in-memory byte slice
// (zero bufio.Reader 64KB allocation on small incremental appends!).
func (p *transcriptIncrementalParser) feedDeltaBytes(ctx context.Context, data []byte, parseTrailingWithoutNewline bool) {
	pos := 0
	for pos < len(data) {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		nl := bytes.IndexByte(data[pos:], '\n')
		if nl < 0 {
			// Trailing fragment without newline
			rem := data[pos:]
			trimmed := bytes.TrimSpace(rem)
			if len(trimmed) > 0 && (parseTrailingWithoutNewline || (trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' && json.Valid(trimmed))) {
				p.offset += int64(len(rem))
				p.processJSONLine(rem)
			}
			return
		}
		lineEnd := pos + nl + 1
		p.offset += int64(lineEnd - pos)
		p.processJSONLine(data[pos:lineEnd])
		pos = lineEnd
	}
}

// FeedFile incrementally reads and parses only newly appended bytes from filePath.
// Returns (mainStr, mainHash, fileSize, modTimeUnix, ok).
func (p *transcriptIncrementalParser) FeedFile(ctx context.Context, filePath string) (string, string, int64, int64, bool) {
	const maxScanTailBytes = 10 * 1024 * 1024
	const maxLineBytes = 4 * 1024 * 1024

	f, err := os.Open(filePath)
	if err != nil {
		return "", "", 0, 0, false
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		return "", "", 0, 0, false
	}
	sz := fi.Size()
	mt := fi.ModTime().UnixNano()

	if p.filePath != filePath || sz < p.offset {
		p.reset(filePath)
	}
	if p.offset == 0 && sz > maxScanTailBytes {
		startOff := sz - maxScanTailBytes
		if _, sErr := f.Seek(startOff, io.SeekStart); sErr == nil {
			br := bufio.NewReaderSize(f, 64*1024)
			discarded, _ := br.ReadBytes('\n')
			p.offset = startOff + int64(len(discarded))
			p.readFromReader(ctx, br, maxLineBytes, false)
			if ctx != nil && ctx.Err() != nil {
				return "", "", 0, 0, false
			}
			p.rebuildFormattedMain()
			return p.mainStr, p.mainHash, sz, mt, p.mainStr != ""
		}
	}
	if sz > p.offset {
		delta := sz - p.offset
		if _, sErr := f.Seek(p.offset, io.SeekStart); sErr != nil {
			return "", "", 0, 0, false
		}
		if delta <= 64*1024 {
			if cap(p.readBuf) < int(delta) {
				p.readBuf = make([]byte, delta)
			} else {
				p.readBuf = p.readBuf[:delta]
			}
			n, rErr := io.ReadFull(f, p.readBuf)
			if n > 0 && (rErr == nil || rErr == io.EOF || rErr == io.ErrUnexpectedEOF) {
				p.feedDeltaBytes(ctx, p.readBuf[:n], false)
			}
		} else {
			br := bufio.NewReaderSize(f, 64*1024)
			p.readFromReader(ctx, br, maxLineBytes, false)
		}
		if ctx != nil && ctx.Err() != nil {
			return "", "", 0, 0, false
		}
		p.rebuildFormattedMain()
	} else if p.mainStr == "" && (len(p.lines) > 0 || p.pendingToolTotal > 0) {
		p.rebuildFormattedMain()
	}
	return p.mainStr, p.mainHash, sz, mt, p.mainStr != ""
}

// readFromReader reads complete newline-terminated lines (and optionally trailing EOF line when
// parseTrailingWithoutNewline is true for one-shot static reads), advancing p.offset strictly
// over consumed bytes so partial concurrent appends are safely picked up on the next poll.
func (p *transcriptIncrementalParser) readFromReader(ctx context.Context, br *bufio.Reader, maxLineBytes int, parseTrailingWithoutNewline bool) {
	var buf []byte
	for {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		frag, err := br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			if len(buf)+len(frag) <= maxLineBytes {
				buf = append(buf, frag...)
			} else {
				// Over-limit single line (e.g. giant base64 payload): drain until '\n' and advance offset accurately.
				discarded := int64(len(buf) + len(frag))
				buf = buf[:0]
				for {
					skip, sErr := br.ReadSlice('\n')
					discarded += int64(len(skip))
					if sErr == nil {
						p.offset += discarded
						break
					}
					if sErr != bufio.ErrBufferFull {
						// Incomplete giant line at EOF: do not advance past it
						return
					}
				}
				continue
			}
			continue
		}
		if err == nil {
			// Complete '\n'-terminated line
			if len(buf) > 0 {
				buf = append(buf, frag...)
				p.offset += int64(len(buf))
				p.processJSONLine(buf)
				buf = buf[:0]
			} else {
				p.offset += int64(len(frag))
				p.processJSONLine(frag)
			}
			continue
		}
		// EOF or read error: handle optional trailing non-newline line (e.g. static test fixtures)
		if len(buf) > 0 || len(frag) > 0 {
			full := frag
			if len(buf) > 0 {
				buf = append(buf, frag...)
				full = buf
			}
			trimmed := bytes.TrimSpace(full)
			if len(trimmed) > 0 && (parseTrailingWithoutNewline || (trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' && json.Valid(trimmed))) {
				p.offset += int64(len(full))
				p.processJSONLine(full)
			}
		}
		return
	}
}

func (p *transcriptIncrementalParser) SnapshotLines() []string {
	if len(p.lines) == 0 && p.pendingToolTotal == 0 {
		return nil
	}
	out := make([]string, len(p.lines), len(p.lines)+1)
	copy(out, p.lines)
	if p.pendingToolTotal > 0 {
		out = append(out, p.formatPendingToolsLine())
	}
	return out
}

type orcaTranscriptCacheEntry struct {
	mu             sync.Mutex // per-entry lock: serializes FeedFile without blocking other tasks on globalOrcaTranscriptSSOT.mu!
	filePath       string
	resumeUUID     string
	fileSize       int64
	modTimeUnix    int64
	emptyParsed    bool
	mainStr        string
	mainHash       string
	parser         *transcriptIncrementalParser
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

func isDockOnlySafeLines(lines []string) bool {
	for _, ln := range lines {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
		if tr == "" {
			continue
		}
		if isOrcaLiveStepsHeaderLine(tr) || isOrcaChecklistMoreLine(tr) {
			return false
		}
		// Checklist rows (`☐ ...`, `✓ ...`, `✔ ...`, `☒ ...`, `[ ] ...`, `[x] ...`) render inside termBody, not dock!
		if strings.HasPrefix(tr, "☐ ") || strings.HasPrefix(tr, "✓ ") || strings.HasPrefix(tr, "✔ ") ||
			strings.HasPrefix(tr, "☒ ") || strings.HasPrefix(tr, "[ ] ") || strings.HasPrefix(tr, "[x] ") ||
			strings.HasPrefix(tr, "[X] ") {
			return false
		}
	}
	return true
}

func composePreformattedTranscriptWithLiveDockParts(mainStr, liveScreen string) (fullScreen string, dockStr string, dockOnlySafe bool) {
	if mainStr == "" {
		return "", "", false
	}
	liveScreen = strings.TrimSpace(liveScreen)
	if liveScreen == "" {
		return mainStr, "", true
	}

	curLines := strings.Split(liveScreen, "\n")
	curMain, curFooter := splitOrcaScreenFooter(curLines)

	// Extract optional single-frame live transient widget from the very tail of curMain:
	// 1) A live trailing interactive Question widget (hidden by frontend when activeCheckpoint intercepts it,
	//    rendered as fallback when external modal did NOT intercept it; disappears cleanly once answered).
	// 2) Otherwise, an active 1-2 line Braille spinner or in-flight `● Running`/`● Calling` status indicator.
	trailingQuestion := extractOrcaTrailingQuestionBlock(curMain)
	trailingLive := trailingQuestion
	if len(trailingLive) == 0 {
		trailingLive = extractOrcaTrailingLiveStatus(curMain)
	}
	cleanFooter := cleanOrcaSingleFrameFooter(curFooter)
	if len(trailingLive) == 0 && len(cleanFooter) == 0 {
		return mainStr, "", true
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
		return mainStr, "", true
	}
	safe := len(trailingQuestion) == 0 && isDockOnlySafeLines(trailingLive) && isDockOnlySafeLines(cleanFooter)
	if len(trailingLive) > 0 {
		return mainStr + "\n\n" + tailStr, tailStr, safe
	}
	return mainStr + "\n" + tailStr, tailStr, safe
}

func composePreformattedTranscriptWithLiveDock(mainStr, liveScreen string) string {
	full, _, _ := composePreformattedTranscriptWithLiveDockParts(mainStr, liveScreen)
	return full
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
	full, _, _, _, ok := ResolveOrcaTranscriptScreenParts(ctx, exePath, termID, taskID, resumeCmd, liveScreen)
	return full, ok
}

// ResolveOrcaTranscriptScreenParts extends ResolveOrcaTranscriptScreen with byte-offset incremental JSONL
// parsing plus mainHash / dockScreen / dockOnlySafe outputs for ultra-light WebView2 IPC.
func ResolveOrcaTranscriptScreenParts(ctx context.Context, exePath, termID, taskID, resumeCmd, liveScreen string) (string, string, string, bool, bool) {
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
		return "", "", "", false, false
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
	globalOrcaTranscriptSSOT.mu.Unlock()

	ent.mu.Lock()
	// If resumeCmd switched to a brand-new conversation UUID (e.g. /clear), drop the stale filePath immediately!
	if curUUID != "" && ent.resumeUUID != "" && curUUID != ent.resumeUUID {
		ent.filePath = ""
		ent.fileSize = 0
		ent.modTimeUnix = 0
		ent.emptyParsed = false
		ent.mainStr = ""
		ent.mainHash = ""
		ent.parser = nil
		ent.lastUUIDTry = time.Time{}
		ent.lastResolveTry = time.Time{}
	}
	cachedPath := ent.filePath
	lastUUIDTry := ent.lastUUIDTry
	lastTry := ent.lastResolveTry

	// Fast path 1: We already locked onto a transcript file -> stat-check + O(delta) byte-offset incremental parse under ent.mu!
	if cachedPath != "" {
		upgraded := upgradeToFullTranscriptPath(cachedPath)
		if fi, err := os.Stat(upgraded); err == nil && !fi.IsDir() && fi.Size() > 0 {
			if upgraded == cachedPath && fi.Size() == ent.fileSize && fi.ModTime().UnixNano() == ent.modTimeUnix && ent.mainStr != "" {
				cachedMain := ent.mainStr
				cachedHash := ent.mainHash
				ent.mu.Unlock()
				full, dockStr, safe := composePreformattedTranscriptWithLiveDockParts(cachedMain, liveScreen)
				return full, cachedHash, dockStr, safe, true
			}
			if ent.parser == nil || upgraded != cachedPath {
				ent.parser = newTranscriptIncrementalParser()
			}
			mainStr, mainHash, sz, mt, ok := ent.parser.FeedFile(ctx, upgraded)
			if (ctx == nil || ctx.Err() == nil) && ok && mainStr != "" && sz > 0 {
				ent.filePath = upgraded
				if curUUID != "" {
					ent.resumeUUID = curUUID
				}
				ent.fileSize = sz
				ent.modTimeUnix = mt
				ent.emptyParsed = false
				ent.mainStr = mainStr
				ent.mainHash = mainHash
				ent.mu.Unlock()
				full, dockStr, safe := composePreformattedTranscriptWithLiveDockParts(mainStr, liveScreen)
				return full, mainHash, dockStr, safe, true
			}
		} else {
			// File vanished (deleted/rotated) -> clear cached path and allow rediscovery
			ent.filePath = ""
			ent.fileSize = 0
			ent.modTimeUnix = 0
			ent.emptyParsed = false
			ent.mainStr = ""
			ent.mainHash = ""
			ent.parser = nil
		}
	}
	ent.mu.Unlock()

	// Tier 0 (0.05ms, zero subprocesses, throttled 1s on miss): Direct UUID path lookup from resumeCmd
	if curUUID != "" && (lastUUIDTry.IsZero() || time.Since(lastUUIDTry) >= time.Second) {
		ent.mu.Lock()
		ent.lastUUIDTry = time.Now()
		ent.mu.Unlock()
		if fp, _ := resolveOrcaTranscriptByUUID(ctx, curUUID, taskID, liveScreen); fp != "" {
			p := newTranscriptIncrementalParser()
			if mainStr, mainHash, sz, mt, ok := p.FeedFile(ctx, fp); (ctx == nil || ctx.Err() == nil) && ok && mainStr != "" && sz > 0 {
				ent.mu.Lock()
				ent.filePath = fp
				ent.resumeUUID = curUUID
				ent.fileSize = sz
				ent.modTimeUnix = mt
				ent.emptyParsed = false
				ent.mainStr = mainStr
				ent.mainHash = mainHash
				ent.parser = p
				ent.mu.Unlock()
				full, dockStr, safe := composePreformattedTranscriptWithLiveDockParts(mainStr, liveScreen)
				return full, mainHash, dockStr, safe, true
			}
		}
	}

	// Tier 1 (~6ms, throttled to once every 3s while unresolved): Discover via `orca search` / `orca worktree ps`
	if exePath == "" || (!lastTry.IsZero() && time.Since(lastTry) < 3*time.Second) {
		return "", "", "", false, false
	}
	ent.mu.Lock()
	ent.lastResolveTry = time.Now()
	ent.mu.Unlock()

	fp, _ := resolveOrcaTranscriptViaSearch(ctx, exePath, termID, taskID, liveScreen)
	if fp == "" {
		return "", "", "", false, false
	}
	p := newTranscriptIncrementalParser()
	mainStr, mainHash, sz, mt, ok := p.FeedFile(ctx, fp)
	if (ctx != nil && ctx.Err() != nil) || !ok || mainStr == "" || sz == 0 {
		return "", "", "", false, false
	}
	ent.mu.Lock()
	ent.filePath = fp
	if curUUID != "" {
		ent.resumeUUID = curUUID
	}
	ent.fileSize = sz
	ent.modTimeUnix = mt
	ent.emptyParsed = false
	ent.mainStr = mainStr
	ent.mainHash = mainHash
	ent.parser = p
	ent.mu.Unlock()
	full, dockStr, safe := composePreformattedTranscriptWithLiveDockParts(mainStr, liveScreen)
	return full, mainHash, dockStr, safe, true
}

// ResolveOrcaTranscriptScreenByPath composes the authoritative SSOT screen when the caller already
// knows the local JSONL transcript path (e.g. Claude Code / Antigravity / Codex native PTY sessions
// via localTranscriptTailer), reusing the exact same LRU + incremental byte-offset parser as Orca.
func ResolveOrcaTranscriptScreenByPath(ctx context.Context, cacheKey, filePath, liveScreen string) (string, bool) {
	full, _, _, _, ok := ResolveOrcaTranscriptScreenByPathParts(ctx, cacheKey, filePath, liveScreen)
	return full, ok
}

// ResolveOrcaTranscriptScreenByPathParts is the incremental SSOT + dockOnly IPC variant for known JSONL paths.
func ResolveOrcaTranscriptScreenByPathParts(ctx context.Context, cacheKey, filePath, liveScreen string) (string, string, string, bool, bool) {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return "", "", "", false, false
	}
	cacheKey = strings.TrimSpace(cacheKey)
	if cacheKey == "" {
		cacheKey = filePath
	}
	upgraded := upgradeToFullTranscriptPath(filePath)
	fi, err := os.Stat(upgraded)
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		return "", "", "", false, false
	}
	sz := fi.Size()
	mt := fi.ModTime().UnixNano()
	now := time.Now()

	globalOrcaTranscriptSSOT.mu.Lock()
	ent := globalOrcaTranscriptSSOT.entries[cacheKey]
	if ent == nil {
		ent = &orcaTranscriptCacheEntry{}
		globalOrcaTranscriptSSOT.entries[cacheKey] = ent
	}
	ent.lastAccess = now
	globalOrcaTranscriptSSOT.evictOverflowLocked(cacheKey)
	globalOrcaTranscriptSSOT.mu.Unlock()

	ent.mu.Lock()
	if ent.filePath == upgraded && ent.fileSize == sz && ent.modTimeUnix == mt {
		if ent.emptyParsed {
			ent.mu.Unlock()
			return "", "", "", false, false
		}
		if ent.mainStr != "" {
			cachedMain := ent.mainStr
			cachedHash := ent.mainHash
			ent.mu.Unlock()
			full, dockStr, safe := composePreformattedTranscriptWithLiveDockParts(cachedMain, liveScreen)
			return full, cachedHash, dockStr, safe, true
		}
	}
	if ent.parser == nil || ent.filePath != upgraded {
		ent.parser = newTranscriptIncrementalParser()
	}
	mainStr, mainHash, parsedSz, parsedMt, ok := ent.parser.FeedFile(ctx, upgraded)
	if (ctx != nil && ctx.Err() != nil) || parsedSz == 0 {
		// Never poison stat-cache when cancelled or unreadable mid-read!
		ent.mu.Unlock()
		return "", "", "", false, false
	}
	ent.filePath = upgraded
	ent.fileSize = parsedSz
	ent.modTimeUnix = parsedMt
	if !ok || mainStr == "" {
		ent.emptyParsed = true
		ent.mainStr = ""
		ent.mainHash = ""
		ent.mu.Unlock()
		return "", "", "", false, false
	}
	ent.emptyParsed = false
	ent.mainStr = mainStr
	ent.mainHash = mainHash
	ent.mu.Unlock()
	full, dockStr, safe := composePreformattedTranscriptWithLiveDockParts(mainStr, liveScreen)
	return full, mainHash, dockStr, safe, true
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
