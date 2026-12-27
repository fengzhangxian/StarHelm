package agents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var orcaSSOTResumeUUIDRe = regexp.MustCompile(`(?i)(?:--conversation|--resume|-r\b|\bresume)(?:\s+|=)["']?([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})["']?`)

var globalTranscriptMainRev atomic.Uint64

const orcaTranscriptCacheMaxEntries = 24

type transcriptFastToolCall struct {
	Name     string          `json:"name"`
	Args     json.RawMessage `json:"args"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type transcriptFastContentBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type transcriptFastEvent struct {
	Type            string                   `json:"type"`
	IsMeta          bool                     `json:"isMeta"`
	IsSidechain     bool                     `json:"isSidechain"`
	SourceToolUseID string                   `json:"sourceToolUseID"`
	Content         json.RawMessage          `json:"content"`
	ToolCalls       []transcriptFastToolCall `json:"tool_calls"`
	Message         *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Payload *struct {
		Type      string          `json:"type"`
		Name      string          `json:"name"`
		Role      string          `json:"role"`
		Arguments string          `json:"arguments"`
		Action    json.RawMessage `json:"action"`
		Content   json.RawMessage `json:"content"`
	} `json:"payload"`
}

type transcriptToolDetailItem struct {
	Name   string `json:"n"`
	Target string `json:"t,omitempty"`
}

const maxPendingToolDetailItems = 36

// transcriptIncrementalParser maintains byte-offset streaming state for a single local JSONL
// transcript file (Antigravity / Claude Code / Codex). On each append, it seeks directly to the
// previously parsed byte offset and decodes ONLY newly written complete lines — turning O(N)
// multi-MB re-parses into O(delta) <0.1ms updates (200x–500x faster on long sessions).
type transcriptIncrementalParser struct {
	filePath           string
	offset             int64
	lines              []string
	outBytes           int
	pendingToolTotal   int
	pendingToolCounts  map[string]int
	pendingToolOrder   []string
	pendingToolDetails []transcriptToolDetailItem
	committedMain      string
	committedLinesLen  int
	needFullFormat     bool
	mainStr            string
	mainHash           string
	mainRev            uint64
	readBuf            []byte
	linePending        []byte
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
	p.pendingToolDetails = p.pendingToolDetails[:0]
	p.committedMain = ""
	p.committedLinesLen = 0
	p.needFullFormat = true
	p.mainStr = ""
	p.mainHash = ""
	p.linePending = p.linePending[:0]
}

var transcriptInlineSystemWrapperTags = [][2]string{
	{"<system-reminder>", "</system-reminder>"},
	{"<SYSTEM_MESSAGE>", "</SYSTEM_MESSAGE>"},
	{"<CONTEXT_SUMMARY>", "</CONTEXT_SUMMARY>"},
	{"<ADDITIONAL_METADATA>", "</ADDITIONAL_METADATA>"},
	{"<EPHEMERAL_MESSAGE>", "</EPHEMERAL_MESSAGE>"},
	{"<environment_context>", "</environment_context>"},
	{"<collaboration_mode>", "</collaboration_mode>"},
	{"<permissions instructions>", "</permissions instructions>"},
	{"<turn_aborted>", "</turn_aborted>"},
	{"<subagent_notification>", "</subagent_notification>"},
	{"<skills_instructions>", "</skills_instructions>"},
	{"<apps_instructions>", "</apps_instructions>"},
	{"<developer_instructions>", "</developer_instructions>"},
	{"<memory_context>", "</memory_context>"},
	{"<real_time_context>", "</real_time_context>"},
}

func stripInlineTranscriptSystemTags(s string) string {
	for _, pair := range transcriptInlineSystemWrapperTags {
		openTag, closeTag := pair[0], pair[1]
		for {
			start := strings.Index(s, openTag)
			if start < 0 {
				break
			}
			end := strings.Index(s[start:], closeTag)
			if end < 0 {
				break
			}
			s = strings.TrimSpace(s[:start] + "\n" + s[start+end+len(closeTag):])
		}
	}
	return strings.TrimSpace(s)
}

var transcriptToolSecretRe = regexp.MustCompile(`(?i)(\b[A-Z0-9_]*(?:TOKEN|SECRET|PASSWORD|PASSWD|API_KEY|ACCESS_KEY|AUTH)[A-Z0-9_]*\s*[=:]\s*['"]?)([^'"\s;,)]{6,})(['"]?)`)

func summarizeTranscriptToolTarget(rawArgs []byte, actionRaw []byte) string {
	var m map[string]any
	if trimmed := bytes.TrimSpace(rawArgs); len(trimmed) > 0 {
		if trimmed[0] == '{' {
			_ = json.Unmarshal(trimmed, &m)
		} else if trimmed[0] == '"' {
			var inner string
			if json.Unmarshal(trimmed, &inner) == nil {
				_ = json.Unmarshal([]byte(strings.TrimSpace(inner)), &m)
			}
		}
	}
	if len(m) == 0 && len(bytes.TrimSpace(actionRaw)) > 0 {
		_ = json.Unmarshal(bytes.TrimSpace(actionRaw), &m)
	}
	if len(m) == 0 {
		return ""
	}
	// Check Codex local_shell_call action.command array first
	if cmdArr, ok := m["command"].([]any); ok && len(cmdArr) > 0 {
		parts := make([]string, 0, len(cmdArr))
		for _, el := range cmdArr {
			if s, okS := el.(string); okS && s != "" {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			return cleanToolDetailTarget(strings.Join(parts, " "))
		}
	}
	// Ordered priority keys across Claude Code, Codex, Antigravity, and MCP tools
	for _, k := range []string{
		"file_path", "Path", "path", "TargetFile", "AbsolutePath", "filePath",
		"command", "CommandLine", "cmd",
		"pattern", "query", "Query", "url", "Url", "description", "Role", "role",
		"skill", "taskId", "task_id", "title", "toolSummary",
	} {
		if v, ok := m[k]; ok {
			if s, okS := v.(string); okS && strings.TrimSpace(s) != "" {
				return cleanToolDetailTarget(s)
			}
		}
	}
	return ""
}

func cleanToolDetailTarget(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ")
	s = strings.Join(strings.Fields(s), " ")
	s = transcriptToolSecretRe.ReplaceAllString(s, "${1}***${3}")
	if r := []rune(s); len(r) > 76 {
		return string(r[:75]) + "…"
	}
	return s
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
	base := fmt.Sprintf("● Called %d tool(s) (%s)", p.pendingToolTotal, strings.Join(parts, ", "))
	if len(p.pendingToolDetails) > 0 {
		items := p.pendingToolDetails
		for len(items) > 0 {
			raw, err := json.Marshal(items)
			if err != nil {
				break
			}
			if len(raw) <= 3072 {
				base += "\x1b]777;sh-tools:" + base64.RawURLEncoding.EncodeToString(raw) + "\x07"
				break
			}
			items = items[:len(items)-max(1, len(items)/4)]
		}
	}
	return base
}

func (p *transcriptIncrementalParser) flushPendingTools() {
	if p.pendingToolTotal == 0 {
		return
	}
	p.lines = append(p.lines, p.formatPendingToolsLine())
	p.pendingToolTotal = 0
	clear(p.pendingToolCounts)
	p.pendingToolOrder = p.pendingToolOrder[:0]
	p.pendingToolDetails = p.pendingToolDetails[:0]
}

func (p *transcriptIncrementalParser) recordTools(names []string, total int) {
	items := make([]transcriptToolDetailItem, 0, len(names))
	for _, n := range names {
		if n != "" {
			items = append(items, transcriptToolDetailItem{Name: n})
		}
	}
	p.recordToolDetails(items, total)
}

func (p *transcriptIncrementalParser) recordToolDetails(items []transcriptToolDetailItem, total int) {
	if total <= 0 {
		return
	}
	p.pendingToolTotal += total
	for _, it := range items {
		if it.Name == "" {
			continue
		}
		if _, ok := p.pendingToolCounts[it.Name]; !ok {
			p.pendingToolOrder = append(p.pendingToolOrder, it.Name)
		}
		p.pendingToolCounts[it.Name]++
		if len(p.pendingToolDetails) < maxPendingToolDetailItems {
			p.pendingToolDetails = append(p.pendingToolDetails, it)
		}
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
			details := make([]transcriptToolDetailItem, 0, len(ev.ToolCalls))
			for _, tc := range ev.ToolCalls {
				name := tc.Name
				if name == "" {
					name = tc.Function.Name
				}
				if name != "" {
					rawArg := tc.Args
					if len(rawArg) == 0 && tc.Function.Arguments != "" {
						rawArg = []byte(tc.Function.Arguments)
					}
					details = append(details, transcriptToolDetailItem{
						Name:   name,
						Target: summarizeTranscriptToolTarget(rawArg, nil),
					})
				}
			}
			p.recordToolDetails(details, len(ev.ToolCalls))
		}
	case "user", "assistant":
		if ev.Message == nil || ev.IsSidechain {
			return
		}
		role := ev.Message.Role
		if role == "" {
			role = ev.Type
		}
		// Claude Code marks injected skill definitions (`Base directory for this skill: ...`),
		// tool-result image coordinate notes (`[Image: original ...]`), and slash-command system
		// wrappers as `type: "user"` with `isMeta: true` or non-empty `sourceToolUseID`.
		// Skip them so they never render as fake user prompts or split `● Called N tool(s)`.
		if role == "user" && (ev.IsMeta || strings.TrimSpace(ev.SourceToolUseID) != "") {
			return
		}
		var texts []string
		var toolDetails []transcriptToolDetailItem
		hasToolResult := false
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
					if blk.Type == "tool_result" {
						hasToolResult = true
					} else if blk.Type == "text" {
						if tx := strings.TrimSpace(blk.Text); tx != "" {
							texts = append(texts, tx)
						}
					} else if blk.Type == "tool_use" && blk.Name != "" {
						toolDetails = append(toolDetails, transcriptToolDetailItem{
							Name:   blk.Name,
							Target: summarizeTranscriptToolTarget(blk.Input, nil),
						})
					}
				}
			}
		}
		if role == "user" && len(texts) > 0 {
			if hasToolResult {
				filtered := texts[:0]
				for _, tx := range texts {
					if !isTranscriptSyntheticImageMetaLine(tx) {
						filtered = append(filtered, tx)
					}
				}
				texts = filtered
				if len(texts) == 0 {
					return
				}
			}
			joined := stripInlineTranscriptSystemTags(strings.Join(texts, "\n"))
			if isTranscriptSystemWrapperOnly(joined) {
				return
			}
			p.flushPendingTools()
			if len(p.lines) > 0 {
				p.lines = append(p.lines, "")
			}
			for i, ln := range strings.Split(strings.TrimSpace(joined), "\n") {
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
			if len(toolDetails) > 0 {
				p.recordToolDetails(toolDetails, len(toolDetails))
			}
		}
	case "response_item":
		if ev.Payload == nil {
			return
		}
		pl := ev.Payload
		if pl.Type == "function_call" || pl.Type == "custom_tool_call" || pl.Type == "local_shell_call" || pl.Type == "web_search_call" || pl.Type == "mcp_tool_call" {
			name := strings.TrimSpace(pl.Name)
			if name == "" {
				switch pl.Type {
				case "local_shell_call":
					name = "shell"
				case "web_search_call":
					name = "web_search"
				case "mcp_tool_call":
					name = "mcp"
				}
			}
			if name != "" {
				var rawArg []byte
				if pl.Arguments != "" {
					rawArg = []byte(pl.Arguments)
				}
				p.recordToolDetails([]transcriptToolDetailItem{{
					Name:   name,
					Target: summarizeTranscriptToolTarget(rawArg, pl.Action),
				}}, 1)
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
			if isTranscriptSystemWrapperOnly(joined) || isCodexInjectedSystemPrompt(joined) {
				return
			}
			p.flushPendingTools()
			if len(p.lines) > 0 {
				p.lines = append(p.lines, "")
			}
			for i, ln := range strings.Split(strings.TrimSpace(joined), "\n") {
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
	if err != nil || fi.IsDir() {
		return "", "", 0, 0, false
	}
	sz := fi.Size()
	mt := fi.ModTime().UnixNano()
	if runtime.GOOS == "windows" {
		// On Windows NTFS, GetFileInformationByHandle size can lag behind active appends;
		// SeekEnd gives the true current length without allocating.
		if endPos, sErr := f.Seek(0, io.SeekEnd); sErr == nil && endPos > sz {
			sz = endPos
		}
	}
	if sz == 0 {
		return "", "", 0, 0, false
	}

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
	if sz > p.offset || runtime.GOOS == "windows" {
		if _, sErr := f.Seek(p.offset, io.SeekStart); sErr != nil {
			return "", "", 0, 0, false
		}
		if cap(p.readBuf) < 32*1024 {
			p.readBuf = make([]byte, 32*1024)
		} else {
			p.readBuf = p.readBuf[:cap(p.readBuf)]
		}
		prevOffset := p.offset
		n, rErr := f.Read(p.readBuf)
		if n == 0 {
			// Zero new bytes read (idle tick on Windows or Unix) -> 0 heap allocations & skip rebuildFormattedMain!
			if p.mainStr == "" && (len(p.lines) > 0 || p.pendingToolTotal > 0) {
				p.rebuildFormattedMain()
			}
			if p.offset > sz {
				sz = p.offset
			}
			return p.mainStr, p.mainHash, sz, mt, p.mainStr != ""
		}
		if rErr == io.EOF {
			// Common incremental append fits in a single reusable readBuf read (zero bufio.Reader alloc).
			p.feedDeltaBytes(ctx, p.readBuf[:n], false)
		} else {
			p.feedChunksFromFile(ctx, f, p.readBuf[:n], rErr, maxLineBytes)
		}
		if ctx != nil && ctx.Err() != nil {
			return "", "", 0, 0, false
		}
		if p.offset != prevOffset || p.mainStr == "" {
			p.rebuildFormattedMain()
		}
	} else if p.mainStr == "" && (len(p.lines) > 0 || p.pendingToolTotal > 0) {
		p.rebuildFormattedMain()
	}
	if p.offset > sz {
		sz = p.offset
	}
	return p.mainStr, p.mainHash, sz, mt, p.mainStr != ""
}

// feedChunksFromFile streams arbitrarily large appends through reusable p.readBuf + p.linePending
// without allocating a 64KB bufio.Reader per tick.
func (p *transcriptIncrementalParser) feedChunksFromFile(ctx context.Context, f *os.File, firstChunk []byte, firstErr error, maxLineBytes int) {
	p.linePending = p.linePending[:0]
	drainingOverLimit := false
	var drainedBytes int64
	chunk := firstChunk
	rErr := firstErr
	for {
		if ctx != nil && ctx.Err() != nil {
			p.linePending = p.linePending[:0]
			return
		}
		pos := 0
		for pos < len(chunk) {
			nl := bytes.IndexByte(chunk[pos:], '\n')
			if nl < 0 {
				rem := chunk[pos:]
				if drainingOverLimit {
					drainedBytes += int64(len(rem))
				} else if len(p.linePending)+len(rem) <= maxLineBytes {
					p.linePending = append(p.linePending, rem...)
				} else {
					drainedBytes = int64(len(p.linePending) + len(rem))
					p.linePending = p.linePending[:0]
					drainingOverLimit = true
				}
				break
			}
			seg := chunk[pos : pos+nl+1]
			pos += nl + 1
			if drainingOverLimit {
				p.offset += drainedBytes + int64(len(seg))
				drainedBytes = 0
				drainingOverLimit = false
				continue
			}
			if len(p.linePending) > 0 {
				if len(p.linePending)+len(seg) <= maxLineBytes {
					p.linePending = append(p.linePending, seg...)
					p.offset += int64(len(p.linePending))
					p.processJSONLine(p.linePending)
				} else {
					p.offset += int64(len(p.linePending) + len(seg))
				}
				p.linePending = p.linePending[:0]
			} else {
				p.offset += int64(len(seg))
				p.processJSONLine(seg)
			}
		}
		if rErr != nil {
			break
		}
		n, err := f.Read(p.readBuf)
		chunk = p.readBuf[:n]
		rErr = err
		if n == 0 && rErr != nil {
			break
		}
	}
	if !drainingOverLimit && len(p.linePending) > 0 {
		trimmed := bytes.TrimSpace(p.linePending)
		if len(trimmed) > 0 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' && json.Valid(trimmed) {
			p.offset += int64(len(p.linePending))
			p.processJSONLine(p.linePending)
		}
	}
	p.linePending = p.linePending[:0]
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

type ssotMainIndex struct {
	mu           sync.Mutex
	mainHash     string
	mainLen      int
	normTail     string
	normFull     string
	normFullDone bool
	prompts      []string
	promptsDone  bool
}

func newSSOTMainIndex(mainStr, mainHash string) *ssotMainIndex {
	tailWindow := mainStr
	if len(tailWindow) > 16384 {
		tailWindow = tailWindow[len(tailWindow)-16384:]
	}
	nt := normalizeTranscriptMatchText(tailWindow)
	idx := &ssotMainIndex{
		mainHash: mainHash,
		mainLen:  len(mainStr),
		normTail: nt,
	}
	if len(mainStr) <= 16384 {
		idx.normFull = nt
		idx.normFullDone = true
	}
	return idx
}

func (idx *ssotMainIndex) contains(mainStr, needle string) bool {
	if needle == "" {
		return true
	}
	if strings.Contains(idx.normTail, needle) {
		return true
	}
	idx.mu.Lock()
	if !idx.normFullDone {
		idx.normFull = normalizeTranscriptMatchText(mainStr)
		idx.normFullDone = true
	}
	full := idx.normFull
	idx.mu.Unlock()
	return strings.Contains(full, needle)
}

func (idx *ssotMainIndex) hasPrompt(mainStr, needle string) bool {
	if needle == "" {
		return true
	}
	idx.mu.Lock()
	if !idx.promptsDone {
		for _, mln := range strings.Split(mainStr, "\n") {
			mtr := strings.TrimSpace(strings.ReplaceAll(mln, "\u00a0", " "))
			if strings.HasPrefix(mtr, "> ") || strings.HasPrefix(mtr, "❯ ") || strings.HasPrefix(mtr, "› ") {
				if mn := normalizeTranscriptMatchText(mtr); mn != "" {
					idx.prompts = append(idx.prompts, mn)
				}
			}
		}
		idx.promptsDone = true
	}
	prompts := idx.prompts
	idx.mu.Unlock()
	for _, mp := range prompts {
		if mp == needle || strings.Contains(mp, needle) {
			return true
		}
	}
	return false
}

type orcaTranscriptCacheEntry struct {
	mu               sync.Mutex // per-entry lock: serializes FeedFile without blocking other tasks on globalOrcaTranscriptSSOT.mu!
	filePath         string
	resumeUUID       string
	fileSize         int64
	modTimeUnix      int64
	emptyParsed      bool
	mainStr          string
	mainHash         string
	mainIdx          *ssotMainIndex
	parser           *transcriptIncrementalParser
	lastUUIDTry      time.Time
	lastLocalScanTry time.Time
	localScanMisses  int
	lastResolveTry   time.Time
	lastRevalidateAt time.Time
	lastAccess       time.Time
}

func (e *orcaTranscriptCacheEntry) setMainLocked(mainStr, mainHash string) *ssotMainIndex {
	e.mainStr = mainStr
	e.mainHash = mainHash
	if e.mainIdx == nil || e.mainIdx.mainHash != mainHash || e.mainIdx.mainLen != len(mainStr) {
		e.mainIdx = newSSOTMainIndex(mainStr, mainHash)
	}
	return e.mainIdx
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

var (
	orcaClaudeSpinnerGlyphRe       = regexp.MustCompile(`^[·✶✻✽✢✳◐◑◒◓]\s+[A-Za-z][A-Za-z-]{2,24}(?:…|\.{3})(?:\s*\([^)]{1,140}\))?$`)
	orcaClaudeBulletSpinnerRe      = regexp.MustCompile(`(?i)^[•*◦·✶✻✽✢✳◐◑◒◓]\s+(?:\S.{0,80}(?:…|\.{2,})\s*\((?:(?:\d+h\s*)?(?:\d+m\s*)?\d+s\b|[^)]*(?:tokens?|thinking|esc to))|(?:Working|Thinking|Running|Exploring|Reading|Editing|Searching|Planning|Executing|Waiting)\b[^。！？]{0,80}(?:\(\s*(?:\d+h\s*)?(?:\d+m\s*)?\d+s\b|\.{2,}|…)|\S.{0,80}\(\s*(?:\d+h\s*)?(?:\d+m\s*)?\d+s\s*[·•]\s*esc to interrupt)`)
	orcaClaudeCompletedTimerRe     = regexp.MustCompile(`(?i)^[·•*✢✳✶✻✽]\s+[A-Za-z][A-Za-z-]{2,24}\s+for\s+(?:\d+h\s*)?(?:\d+m\s*)?\d+s\b`)
	orcaPTYSummarizedToolStartRe   = regexp.MustCompile(`(?i)^(?:(?:(?:●|○|•|◦|▸|▾)\s+)(?:Thought\s+for\s+\d|Thinking\s+for\s+\d|Worked\s+for\s+\d|(?:Read|Write|Edit|Update|Bash|Glob|Grep|Agent|Task|Skill|WebFetch|WebSearch|ToolSearch|NotebookEdit)\s*\(|[a-z][A-Za-z0-9_.-]*\s*-\s*[A-Za-z0-9_.-]+(?:\s*\(MCP\))?\(|mcp__[A-Za-z0-9_.-]+\(|(?:Ran|Explored|Edited|Read|Searched|Wrote|Created|Updated|Deleted|Listed|Called|Used|Waited|Spawned|Reading|Writing|Editing|Searching|Exploring|Calling|Running|Listing|Executing)\s+\S)|(?:Thought\s+for\s+\d|Thinking\s+for\s+\d|Worked\s+for\s+\d|(?:Read|Write|Edit|Update|Bash|Glob|Grep|Agent|Task|Skill|WebFetch|WebSearch|ToolSearch|NotebookEdit)\s*\(|[a-z][A-Za-z0-9_.-]*\s*-\s*[A-Za-z0-9_.-]+(?:\s*\(MCP\))?\(|mcp__[A-Za-z0-9_.-]+\(|(?:Called|Calling)\s+\d+\s+(?:MCP\s+)?tools?\b|Ran\s*\(|(?:Explored|Read|Searched)\s+\d+\s+(?:files?|matches?|patterns?)\b|…\s*\d+\s+more\s+actions?))`)
	orcaPTYSummarizedToolBodyLineRe = regexp.MustCompile(`^(?:[⎿└├│╰∟]\s|\d+\s+\S|…\s*\+\d+\s+lines?|\(ctrl\+\w+\s+to\s+)`)
	orcaPTYTimedToolHeadlineRe     = regexp.MustCompile(`\s·\s+(?:(?:\d+h\s*)?(?:\d+m\s*)?\d+s\b|.*(?:…|\.{3}))$`)
	orcaPTYActiveStatusBulletRe    = regexp.MustCompile(`(?i)^[●○•◦]\s+(?:Reading|Editing|Writing|Searching|Exploring|Thinking|Executing|Running|Calling|Waiting)\s+\S`)
	orcaPTYPastePlaceholderPromptRe = regexp.MustCompile(`(?i)^[>❯›]\s+\[(?:Pasted Content\s+\d+\s+chars?|pasted_content[^\]]*|Image\s*#\d+)\]$`)
	orcaMainEndsCalledToolsRe      = regexp.MustCompile(`^●\s+Called\s+\d+\s+tool\(s\)`)
)

// isOrcaClaudeSpinnerStatusLine detects Claude Code's animated thinking/activity spinner row across ALL
// cycle glyphs (`· ✢ ✳ ✶ ✻ ✽ • *`, e.g. `✢ Doodling… (4m 4s · ↓ 11.5k tokens)` or `• Doodling… (3m 48s · ↓ 11.5k tokens)`).
// For `•`/`*`, requires the unambiguous ellipsis + timer/tokens signature so real Markdown bullets are never matched.
func isOrcaClaudeSpinnerStatusLine(tr string) bool {
	tr = strings.TrimSpace(strings.ReplaceAll(orcaAnsiRe.ReplaceAllString(tr, ""), "\u00a0", " "))
	if tr == "" || len([]rune(tr)) > 160 || strings.ContainsAny(tr, "。！？") {
		return false
	}
	return orcaClaudeBulletSpinnerRe.MatchString(tr) || orcaClaudeSpinnerGlyphRe.MatchString(tr)
}

func mainStrEndsWithCalledToolsSummary(mainStr string) bool {
	lines := strings.Split(strings.TrimSpace(mainStr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		tr := strings.TrimSpace(lines[i])
		if tr == "" {
			continue
		}
		return orcaMainEndsCalledToolsRe.MatchString(tr)
	}
	return false
}

// stripRedundantPTYToolBlocksFromDelta removes leading Claude Code raw PTY tool-call / thought-summary
// blocks (`Thought for 1m 4s...`, `● Write(...)`, `⎿ Wrote 6 lines...`, numbered code previews,
// `● Thinking for 3m 4s...`, `● Click ... · 4s`) when JSONL `mainStr` ALREADY ends with `● Called N tool(s)`.
// Keeps any genuinely new user prompt (`> `/`❯ `/`› `) or streaming assistant prose paragraph intact!
func stripRedundantPTYToolBlocksFromDelta(out []string) []string {
	if len(out) == 0 {
		return nil
	}
	inToolBlock := false
	firstKeep := len(out)
	for i, raw := range out {
		plain := raw
		if strings.IndexByte(plain, 0x1b) >= 0 {
			plain = orcaAnsiRe.ReplaceAllString(plain, "")
		}
		if strings.Contains(plain, "\u00a0") {
			plain = strings.ReplaceAll(plain, "\u00a0", " ")
		}
		tr := strings.TrimSpace(plain)
		if tr == "" {
			continue
		}
		if isOrcaClaudeSpinnerStatusLine(tr) || isOrcaTransientStreamingLine(tr) || isOrcaBrailleSpinnerLine(tr) || orcaClaudeCompletedTimerRe.MatchString(tr) {
			continue
		}
		// Never drop a genuinely new user prompt
		if strings.HasPrefix(tr, "> ") || strings.HasPrefix(tr, "❯ ") || strings.HasPrefix(tr, "› ") {
			firstKeep = i
			break
		}
		// Tool-call headline or Thought summary or Claude Code in-flight named tool (`● Click ... · 4s`,
		// blinking-bullet-off `连续十秒每秒输出一次测试进度 · 4s`, or any line whose next line starts with `⎿`/`└`)
		isActiveTimedBullet := orcaPTYTimedToolHeadlineRe.MatchString(tr) && !strings.ContainsAny(tr, "。！？")
		nextIsToolSubtree := false
		if !strings.HasPrefix(tr, "#") && !strings.HasPrefix(tr, "|") && !strings.HasPrefix(tr, "│") {
			for k := i + 1; k < len(out); k++ {
				nk := strings.TrimSpace(strings.ReplaceAll(orcaAnsiRe.ReplaceAllString(out[k], ""), "\u00a0", " "))
				if nk == "" {
					continue
				}
				nextIsToolSubtree = strings.HasPrefix(nk, "⎿") || strings.HasPrefix(nk, "└")
				break
			}
		}
		if orcaPTYSummarizedToolStartRe.MatchString(tr) || isActiveTimedBullet || nextIsToolSubtree || isOrcaActiveRunningCmdLine(tr) || isOrcaActiveCallingToolLine(tr) {
			inToolBlock = true
			continue
		}
		if inToolBlock {
			if orcaPTYSummarizedToolBodyLineRe.MatchString(tr) && (!strings.HasPrefix(plain, "│ ") || strings.HasPrefix(plain, "  ")) ||
				strings.HasPrefix(plain, "  ") ||
				strings.HasPrefix(plain, "\t") {
				continue
			}
			// Short wrapped ASCII code/command continuation line inside a tool preview (never swallow col-0 CJK prose!)
			hasCJK := false
			for _, r := range tr {
				if r >= 0x4E00 && r <= 0x9FFF {
					hasCJK = true
					break
				}
			}
			if !hasCJK && len([]rune(tr)) <= 120 && !strings.ContainsAny(tr, "。！？：") && !strings.HasPrefix(tr, "#") && !strings.HasPrefix(tr, "- ") && !strings.HasPrefix(tr, "│") {
				continue
			}
			inToolBlock = false
		}
		// Reached genuine assistant prose!
		firstKeep = i
		break
	}
	if firstKeep >= len(out) {
		return nil
	}
	return out[firstKeep:]
}

func isStaleQuestionBodyLine(tr string) bool {
	if orcaTUIQuestionHeaderRe.MatchString(tr) || orcaTUIQuestionNavHintRe.MatchString(tr) || strings.EqualFold(tr, "Question") {
		return true
	}
	if orcaTUIQuestionOptRe.MatchString(tr) && (strings.HasPrefix(tr, ">") || strings.HasPrefix(tr, "❯") || strings.Contains(tr, "(Recommended)") || strings.Contains(tr, "Write-in...")) {
		return true
	}
	return false
}

// extractUnflushedLiveDelta detects substantive live-terminal body lines (newly typed user prompts,
// in-flight tool outputs, or streaming reply paragraphs) that are NOT yet present in `mainStr`.
// - Scrolled-up historical lines already present in `mainStr` are ignored (zero duplication).
// - Stale answered Question TUI fragments & transient spinners are excluded.
// Returns (deltaLines, diverged) where diverged=true means curMain had zero overlap with mainStr.
func extractUnflushedLiveDelta(mainStr string, curMain []string, trimTailCount int) ([]string, bool) {
	return extractUnflushedLiveDeltaWithIndex(mainStr, curMain, trimTailCount, nil)
}

func extractUnflushedLiveDeltaWithIndex(mainStr string, curMain []string, trimTailCount int, idx *ssotMainIndex) ([]string, bool) {
	bodyEnd := len(curMain) - trimTailCount
	if bodyEnd <= 0 || mainStr == "" {
		return nil, false
	}
	body := curMain[:bodyEnd]
	if idx == nil || idx.mainLen != len(mainStr) {
		idx = newSSOTMainIndex(mainStr, "")
	}
	containsInMain := func(needle string) bool {
		return idx.contains(mainStr, needle)
	}
	hasPromptInMain := func(needle string) bool {
		return idx.hasPrompt(mainStr, needle)
	}

	plainTrim := func(s string) string {
		if strings.IndexByte(s, 0x1b) >= 0 {
			s = orcaAnsiRe.ReplaceAllString(s, "")
		}
		if strings.Contains(s, "\u00a0") {
			s = strings.ReplaceAll(s, "\u00a0", " ")
		}
		return strings.TrimSpace(s)
	}

	lastMatchedIdx := -1
	firstUnmatchedIdx := -1
	unmatchedCount := 0
	unmatchedLongOrPrompt := false
	inStaleQuestion := false

	for i, ln := range body {
		tr := plainTrim(ln)
		if tr == "" || tr == "●" || tr == "○" || isOrcaBoxBorderLine(tr) || isOrcaFooterOrChrome(tr) || isOrcaBootSplashAnchorNoise(tr) || isOrcaTransientStreamingLine(ln) || isOrcaBrailleSpinnerLine(tr) || isOrcaClaudeSpinnerStatusLine(tr) {
			continue
		}
		if isStaleQuestionBodyLine(tr) {
			if orcaTUIQuestionHeaderRe.MatchString(tr) {
				inStaleQuestion = true
			} else if orcaTUIQuestionNavHintRe.MatchString(tr) {
				inStaleQuestion = false
			}
			continue
		}
		if inStaleQuestion {
			if orcaTUIQuestionOptRe.MatchString(tr) {
				continue
			}
			inStaleQuestion = false
		}
		// Skip Codex/AGY collapsed paste placeholder prompt lines (`› [Pasted Content 1234 chars]`)
		// when mainStr already has the real prompt text so they never duplicate the user turn!
		if orcaPTYPastePlaceholderPromptRe.MatchString(tr) {
			continue
		}
		isQueuedPrompt := isOrcaQueuedPromptLine(tr)
		// Support Codex zero-space first-frame prompt (`›任务：...`) alongside spaced `> `/`❯ `/`› `
		isCodexTightPrompt := strings.HasPrefix(tr, "›") && len(tr) > len("›") && !strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(tr, "›")), "Ask Codex to do anything")
		isPrompt := strings.HasPrefix(tr, "> ") || strings.HasPrefix(tr, "❯ ") || strings.HasPrefix(tr, "› ") || isCodexTightPrompt || isQueuedPrompt
		matchSrc := ln
		if isQueuedPrompt {
			stripped := strings.TrimSpace(strings.TrimPrefix(tr, "▸"))
			if idx := strings.Index(strings.ToLower(stripped), "(alt+m to send immediately)"); idx >= 0 {
				stripped = strings.TrimSpace(stripped[:idx])
			}
			stripped = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(stripped, "..."), "…"))
			matchSrc = stripped
		}
		normLn := normalizeTranscriptMatchText(matchSrc)
		rLen := len([]rune(normLn))
		if (!isPrompt && rLen < 10) || (isPrompt && rLen < 1) {
			continue
		}
		covered := false
		if isPrompt {
			covered = hasPromptInMain(normLn)
			// Codex/AGY PTY renders assistant Markdown blockquotes as `> text`, while JSONL formats
			// them as `│ text`; check mainStr text coverage before treating a `> ` blockquote as a new prompt!
			if !covered && strings.HasPrefix(tr, "> ") && rLen >= 10 {
				covered = containsInMain(normLn)
			}
		} else {
			covered = lineCoveredInNormalizedTranscript(ln, normLn, containsInMain)
		}
		if covered {
			lastMatchedIdx = i
			firstUnmatchedIdx = -1
			unmatchedCount = 0
			unmatchedLongOrPrompt = false
		} else {
			if firstUnmatchedIdx < 0 {
				firstUnmatchedIdx = i
			}
			unmatchedCount++
			if isPrompt || rLen >= 16 {
				unmatchedLongOrPrompt = true
			}
		}
	}

	if unmatchedCount == 0 || firstUnmatchedIdx < 0 {
		return nil, false
	}
	// Require at least 1 strong signal (prompt / >=16-rune line) or >=2 substantive lines to avoid transient fragment noise.
	if !unmatchedLongOrPrompt && unmatchedCount < 2 {
		return nil, false
	}
	diverged := lastMatchedIdx < 0

	// Cleanly extract only the unmatched suffix (excluding transient/stale-question/pasted-box chrome)
	out := make([]string, 0, len(body)-firstUnmatchedIdx)
	inStaleQ2 := false
	tailBody := body[firstUnmatchedIdx:]
	for idx2 := 0; idx2 < len(tailBody); idx2++ {
		ln := tailBody[idx2]
		tr := plainTrim(ln)
		if tr == "" {
			if len(out) > 0 && plainTrim(out[len(out)-1]) != "" {
				out = append(out, "")
			}
			continue
		}
		// Skip entire Claude Code `[ pasted text · N lines ]` box (`╭──╮` .. `╰──╯`)
		if strings.HasPrefix(tr, "╭") && strings.HasSuffix(tr, "╮") {
			boxEnd := -1
			hasPasted := false
			for j := idx2 + 1; j < len(tailBody) && j <= idx2+8; j++ {
				jtr := strings.ToLower(plainTrim(tailBody[j]))
				if strings.Contains(jtr, "[ pasted text") || strings.Contains(jtr, "[pasted text") {
					hasPasted = true
				}
				if strings.HasPrefix(jtr, "╰") && strings.HasSuffix(jtr, "╯") {
					boxEnd = j
					break
				}
			}
			if hasPasted && boxEnd > idx2 {
				idx2 = boxEnd
				continue
			}
		}
		if tr == "●" || tr == "○" || isOrcaFooterOrChrome(tr) || isOrcaBootSplashAnchorNoise(tr) || isOrcaTransientStreamingLine(ln) || isOrcaBrailleSpinnerLine(tr) || isOrcaClaudeSpinnerStatusLine(tr) {
			continue
		}
		if isStaleQuestionBodyLine(tr) {
			if orcaTUIQuestionHeaderRe.MatchString(tr) {
				inStaleQ2 = true
			} else if orcaTUIQuestionNavHintRe.MatchString(tr) {
				inStaleQ2 = false
			}
			continue
		}
		if inStaleQ2 {
			if orcaTUIQuestionOptRe.MatchString(tr) {
				continue
			}
			inStaleQ2 = false
		}
		out = append(out, ln)
	}
	out = stripOrcaTransientStreamingLines(out)
	for len(out) > 0 && plainTrim(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	// When JSONL `mainStr` already summarizes this turn's tools (`● Called N tool(s)`) and we matched
	// the turn's prompt/body (`!diverged`), strip raw PTY tool-call expansion blocks (`Thought for ...`,
	// `● Write(...)`, `⎿ Wrote ...`, `● Thinking for ...`) so the 25ms JSONL fast-lane and 200ms Orca
	// poll emit the exact same stable body without 30-line tool logs flashing in and out!
	if !diverged && len(out) > 0 && mainStrEndsWithCalledToolsSummary(mainStr) {
		out = stripRedundantPTYToolBlocksFromDelta(out)
		for len(out) > 0 && plainTrim(out[len(out)-1]) == "" {
			out = out[:len(out)-1]
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, diverged
}

func composePreformattedTranscriptWithLiveDockPartsEx(mainStr, liveScreen string) (fullScreen string, dockStr string, dockOnlySafe bool, diverged bool) {
	return composePreformattedTranscriptWithLiveDockPartsWithIndex(mainStr, liveScreen, nil)
}

func composePreformattedTranscriptWithLiveDockPartsWithIndex(mainStr, liveScreen string, idx *ssotMainIndex) (fullScreen string, dockStr string, dockOnlySafe bool, diverged bool) {
	return composePreformattedTranscriptWithLiveDockPartsCore(mainStr, liveScreen, idx, false)
}

func composePreformattedTranscriptWithLiveDockPartsCore(mainStr, liveScreen string, idx *ssotMainIndex, dockOnlyFromStaleFrame bool) (fullScreen string, dockStr string, dockOnlySafe bool, diverged bool) {
	if mainStr == "" {
		return "", "", false, false
	}
	liveScreen = strings.TrimSpace(liveScreen)
	if liveScreen == "" {
		return mainStr, "", true, false
	}

	curLines := stripOrcaExitedResumeNoticeLines(strings.Split(liveScreen, "\n"))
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
	// Preserve any newly streamed / unflushed user input, tool calls, or reply text visible on curMain
	// that has not yet been written into mainStr (prevents missing turns & mid-stream blank delays!).
	// When invoked from PeekCachedOrcaTranscriptDelta (25ms JSONL fast-lane), mainStr was JUST updated
	// from disk while liveScreen is an older cached PTY snapshot; skip stale PTY prose body lines so
	// they never briefly overlay freshly flushed Markdown and flip-flop formatting!
	var unflushedDelta []string
	var isDiverged bool
	if !dockOnlyFromStaleFrame {
		unflushedDelta, isDiverged = extractUnflushedLiveDeltaWithIndex(mainStr, curMain, len(trailingLive), idx)
	}
	cleanFooter := cleanOrcaSingleFrameFooter(curFooter)
	if len(unflushedDelta) == 0 && len(trailingLive) == 0 && len(cleanFooter) == 0 {
		return mainStr, "", true, false
	}

	composedMain := mainStr
	if len(unflushedDelta) > 0 {
		// Strip cosmetic ANSI SGR codes from live PTY delta lines so they flow through the exact same
		// structured Markdown/list/tool-dot/code-pill renderer as JSONL mainStr (zero ANSI↔Markdown format jumps!).
		plainDelta := make([]string, len(unflushedDelta))
		for i, ln := range unflushedDelta {
			if strings.IndexByte(ln, 0x1b) >= 0 {
				plainDelta[i] = orcaAnsiRe.ReplaceAllString(ln, "")
			} else {
				plainDelta[i] = ln
			}
		}
		if deltaStr := formatOrcaTranscriptScreen(plainDelta); deltaStr != "" {
			composedMain = mainStr + "\n\n" + deltaStr
		}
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
		return composedMain, "", len(unflushedDelta) == 0, isDiverged
	}
	safe := len(unflushedDelta) == 0 && len(trailingQuestion) == 0 && isDockOnlySafeLines(trailingLive) && isDockOnlySafeLines(cleanFooter)
	if len(trailingLive) > 0 {
		return composedMain + "\n\n" + tailStr, tailStr, safe, isDiverged
	}
	return composedMain + "\n" + tailStr, tailStr, safe, isDiverged
}

func composePreformattedTranscriptWithLiveDockParts(mainStr, liveScreen string) (fullScreen string, dockStr string, dockOnlySafe bool) {
	full, dock, safe, _ := composePreformattedTranscriptWithLiveDockPartsEx(mainStr, liveScreen)
	return full, dock, safe
}

func composePreformattedTranscriptWithLiveDock(mainStr, liveScreen string) string {
	full, _, _, _ := composePreformattedTranscriptWithLiveDockPartsEx(mainStr, liveScreen)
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
		if strings.Contains(s, "\u00a0") {
			s = strings.ReplaceAll(s, "\u00a0", " ")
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
	if isOrcaBrailleSpinnerLine(lastTr) || isOrcaClaudeSpinnerStatusLine(lastTr) || isOrcaActiveRunningCmdLine(lastTr) || isOrcaActiveCallingToolLine(lastTr) || isOrcaLiveStepsHeaderLine(lastTr) || (len([]rune(lastTr)) <= 240 && !strings.ContainsAny(lastTr, "。！？") && orcaPTYActiveStatusBulletRe.MatchString(lastTr)) {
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
		if isOrcaInlineActionChrome(tr) {
			continue
		}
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
		ent.lastLocalScanTry = time.Time{}
		ent.localScanMisses = 0
		ent.lastResolveTry = time.Time{}
	}
	cachedPath := ent.filePath
	lastUUIDTry := ent.lastUUIDTry
	lastLocalScanTry := ent.lastLocalScanTry
	localScanMisses := ent.localScanMisses
	lastTry := ent.lastResolveTry

	// Fast path 1: We already locked onto a transcript file -> stat-check + O(delta) byte-offset incremental parse under ent.mu!
	if cachedPath != "" {
		upgraded := upgradeToFullTranscriptPath(cachedPath)
		if fi, err := os.Stat(upgraded); err == nil && !fi.IsDir() && fi.Size() > 0 {
			if runtime.GOOS != "windows" && upgraded == cachedPath && fi.Size() == ent.fileSize && fi.ModTime().UnixNano() == ent.modTimeUnix && ent.mainStr != "" {
				cachedMain := ent.mainStr
				cachedHash := ent.mainHash
				cachedIdx := ent.setMainLocked(cachedMain, cachedHash)
				staleFile := time.Since(fi.ModTime()) >= 8*time.Second
				canReval := staleFile && (ent.lastRevalidateAt.IsZero() || time.Since(ent.lastRevalidateAt) >= 4*time.Second)
				ent.mu.Unlock()
				full, dockStr, safe, diverged := composePreformattedTranscriptWithLiveDockPartsWithIndex(cachedMain, liveScreen, cachedIdx)
				// Auto-heal stale/forked transcript UUID: if cached transcript hasn't been touched in >=8s
				// yet liveScreen shows completely diverged substantive content, scan recent local transcripts (<2ms)!
				if diverged && canReval {
					ent.mu.Lock()
					ent.lastRevalidateAt = time.Now()
					ent.mu.Unlock()
					if newerFP, pNew, newSz, newMt := findFreshestLocalTranscriptMatchParser(ctx, taskID, liveScreen, upgraded); newerFP != "" && pNew != nil && pNew.mainStr != "" && newSz > 0 {
						ent.mu.Lock()
						ent.filePath = newerFP
						ent.fileSize = newSz
						ent.modTimeUnix = newMt
						ent.emptyParsed = false
						newIdx := ent.setMainLocked(pNew.mainStr, pNew.mainHash)
						ent.parser = pNew
						ent.mu.Unlock()
						full2, dock2, safe2, _ := composePreformattedTranscriptWithLiveDockPartsWithIndex(pNew.mainStr, liveScreen, newIdx)
						return full2, pNew.mainHash, dock2, safe2, true
					}
				}
				return full, cachedHash, dockStr, safe, true
			}
			if ent.parser == nil || upgraded != cachedPath {
				ent.parser = newTranscriptIncrementalParser()
			}
			prevHash := ent.mainHash
			mainStr, mainHash, sz, mt, ok := ent.parser.FeedFile(ctx, upgraded)
			if (ctx == nil || ctx.Err() == nil) && ok && mainStr != "" && sz > 0 {
				ent.filePath = upgraded
				if curUUID != "" {
					ent.resumeUUID = curUUID
				}
				ent.fileSize = sz
				ent.modTimeUnix = mt
				ent.emptyParsed = false
				mainIdx := ent.setMainLocked(mainStr, mainHash)
				staleFile := mainHash == prevHash && time.Since(fi.ModTime()) >= 8*time.Second
				canReval := staleFile && (ent.lastRevalidateAt.IsZero() || time.Since(ent.lastRevalidateAt) >= 4*time.Second)
				ent.mu.Unlock()
				full, dockStr, safe, diverged := composePreformattedTranscriptWithLiveDockPartsWithIndex(mainStr, liveScreen, mainIdx)
				if diverged && canReval {
					ent.mu.Lock()
					ent.lastRevalidateAt = time.Now()
					ent.mu.Unlock()
					if newerFP, pNew, newSz, newMt := findFreshestLocalTranscriptMatchParser(ctx, taskID, liveScreen, upgraded); newerFP != "" && pNew != nil && pNew.mainStr != "" && newSz > 0 {
						ent.mu.Lock()
						ent.filePath = newerFP
						ent.fileSize = newSz
						ent.modTimeUnix = newMt
						ent.emptyParsed = false
						newIdx := ent.setMainLocked(pNew.mainStr, pNew.mainHash)
						ent.parser = pNew
						ent.mu.Unlock()
						full2, dock2, safe2, _ := composePreformattedTranscriptWithLiveDockPartsWithIndex(pNew.mainStr, liveScreen, newIdx)
						return full2, pNew.mainHash, dock2, safe2, true
					}
				}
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
			ent.mainIdx = nil
			ent.parser = nil
			ent.lastLocalScanTry = time.Time{}
			ent.localScanMisses = 0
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
				ent.localScanMisses = 0
				mainIdx := ent.setMainLocked(mainStr, mainHash)
				ent.parser = p
				ent.mu.Unlock()
				full, dockStr, safe, _ := composePreformattedTranscriptWithLiveDockPartsWithIndex(mainStr, liveScreen, mainIdx)
				return full, mainHash, dockStr, safe, true
			}
		}
	}

	// Tier 0.5 (<2ms, zero subprocesses, progressive backoff 2s->4s->8s): Direct local-disk scan of most recently modified JSONL transcripts!
	localScanCooldown := 2 * time.Second
	if localScanMisses == 1 {
		localScanCooldown = 4 * time.Second
	} else if localScanMisses >= 2 {
		localScanCooldown = 8 * time.Second
	}
	if lastLocalScanTry.IsZero() || time.Since(lastLocalScanTry) >= localScanCooldown {
		ent.mu.Lock()
		ent.lastLocalScanTry = time.Now()
		ent.mu.Unlock()
		if fp, p, sz, mt := findFreshestLocalTranscriptMatchParser(ctx, taskID, liveScreen, ""); fp != "" && p != nil && p.mainStr != "" && sz > 0 {
			ent.mu.Lock()
			ent.filePath = fp
			if curUUID != "" {
				ent.resumeUUID = curUUID
			}
			ent.fileSize = sz
			ent.modTimeUnix = mt
			ent.emptyParsed = false
			ent.localScanMisses = 0
			mainIdx := ent.setMainLocked(p.mainStr, p.mainHash)
			ent.parser = p
			ent.mu.Unlock()
			full, dockStr, safe, _ := composePreformattedTranscriptWithLiveDockPartsWithIndex(p.mainStr, liveScreen, mainIdx)
			return full, p.mainHash, dockStr, safe, true
		}
		ent.mu.Lock()
		ent.localScanMisses++
		ent.mu.Unlock()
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
	ent.localScanMisses = 0
	mainIdx := ent.setMainLocked(mainStr, mainHash)
	ent.parser = p
	ent.mu.Unlock()
	full, dockStr, safe, _ := composePreformattedTranscriptWithLiveDockPartsWithIndex(mainStr, liveScreen, mainIdx)
	return full, mainHash, dockStr, safe, true
}

// PeekCachedOrcaTranscriptDelta performs a zero-subprocess ~0.02ms os.Stat check on an already-resolved
// local JSONL transcript for taskID/termID. When newly appended bytes are detected, it parses ONLY the
// byte delta and returns the freshly composed screen (reusing lastLiveScreen's dock) immediately so Orca
// sessions update in <20ms instead of waiting ~1.2s for the next `orca.exe` subprocess!
func PeekCachedOrcaTranscriptDelta(ctx context.Context, taskID, termID, resumeCmd, lastLiveScreen string) (fullScreen, mainHash, dockStr string, dockSafe, changed bool) {
	cacheKey := strings.TrimSpace(taskID)
	if cacheKey == "" {
		cacheKey = strings.TrimSpace(termID)
	}
	if cacheKey == "" {
		cacheKey = strings.TrimSpace(resumeCmd)
	}
	if cacheKey == "" {
		return "", "", "", false, false
	}
	globalOrcaTranscriptSSOT.mu.Lock()
	ent := globalOrcaTranscriptSSOT.entries[cacheKey]
	globalOrcaTranscriptSSOT.mu.Unlock()
	if ent == nil {
		return "", "", "", false, false
	}
	ent.mu.Lock()
	cachedPath := ent.filePath
	if cachedPath == "" {
		ent.mu.Unlock()
		return "", "", "", false, false
	}
	upgraded := upgradeToFullTranscriptPath(cachedPath)
	fi, err := os.Stat(upgraded)
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		ent.mu.Unlock()
		return "", "", "", false, false
	}
	if runtime.GOOS != "windows" && upgraded == cachedPath && fi.Size() == ent.fileSize && fi.ModTime().UnixNano() == ent.modTimeUnix {
		ent.mu.Unlock()
		return "", "", "", false, false
	}
	if ent.parser == nil || upgraded != cachedPath {
		ent.parser = newTranscriptIncrementalParser()
	}
	prevHash := ent.mainHash
	mainStr, mHash, sz, mt, ok := ent.parser.FeedFile(ctx, upgraded)
	if (ctx != nil && ctx.Err() != nil) || !ok || mainStr == "" || sz == 0 {
		ent.mu.Unlock()
		return "", "", "", false, false
	}
	ent.filePath = upgraded
	ent.fileSize = sz
	ent.modTimeUnix = mt
	ent.emptyParsed = false
	mainIdx := ent.setMainLocked(mainStr, mHash)
	ent.mu.Unlock()
	if mHash == prevHash {
		return "", "", "", false, false
	}
	full, dStr, dSafe, _ := composePreformattedTranscriptWithLiveDockPartsCore(mainStr, lastLiveScreen, mainIdx, true)
	return full, mHash, dStr, dSafe, true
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
	// On Windows NTFS, os.Stat (GetFileAttributesExW) can lag behind live writes on an open handle
	// (e.g. Codex rollout JSONL during multi-turn resume), so always let FeedFile stat via open handle on Windows.
	if runtime.GOOS != "windows" && ent.filePath == upgraded && ent.fileSize == sz && ent.modTimeUnix == mt {
		if ent.emptyParsed {
			ent.mu.Unlock()
			return "", "", "", false, false
		}
		if ent.mainStr != "" {
			cachedMain := ent.mainStr
			cachedHash := ent.mainHash
			cachedIdx := ent.setMainLocked(cachedMain, cachedHash)
			ent.mu.Unlock()
			full, dockStr, safe, _ := composePreformattedTranscriptWithLiveDockPartsWithIndex(cachedMain, liveScreen, cachedIdx)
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
		ent.mainIdx = nil
		ent.mu.Unlock()
		return "", "", "", false, false
	}
	ent.emptyParsed = false
	mainIdx := ent.setMainLocked(mainStr, mainHash)
	ent.mu.Unlock()
	full, dockStr, safe, _ := composePreformattedTranscriptWithLiveDockPartsWithIndex(mainStr, liveScreen, mainIdx)
	return full, mainHash, dockStr, safe, true
}

// findFreshestLocalTranscriptMatch scans recently modified local JSONL transcripts (Antigravity / Claude / Codex)
// without spawning any external subprocesses (<2ms), preferring the newest transcript that matches both
// `taskID` ownership (when set) and live-screen anchors. Automatically heals stale/forked UUID lock-in!
func findFreshestLocalTranscriptMatch(ctx context.Context, taskID, curScreen, excludePath string) string {
	fp, _, _, _ := findFreshestLocalTranscriptMatchParser(ctx, taskID, curScreen, excludePath)
	return fp
}

func findFreshestLocalTranscriptMatchParser(ctx context.Context, taskID, curScreen, excludePath string) (string, *transcriptIncrementalParser, int64, int64) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", nil, 0, 0
	}
	screenAnchors := extractOrcaSearchAnchors(curScreen)
	normAnchors := make([]string, 0, len(screenAnchors))
	for _, sa := range screenAnchors {
		if n := normalizeTranscriptMatchText(sa); len([]rune(n)) >= 6 {
			normAnchors = append(normAnchors, n)
		}
	}
	if taskID == "" && len(normAnchors) == 0 {
		return "", nil, 0, 0
	}

	type fileCand struct {
		path    string
		modTime int64
	}
	var cands []fileCand
	excludeNorm := ""
	if excludePath != "" {
		excludeNorm = normWinPath(excludePath)
	}
	seenNorm := map[string]bool{}
	addGlob := func(pattern string) int {
		matches, gErr := filepath.Glob(pattern)
		if gErr != nil {
			return 0
		}
		added := 0
		for _, m := range matches {
			up := upgradeToFullTranscriptPath(m)
			n := normWinPath(up)
			if n == "" || n == excludeNorm || seenNorm[n] {
				continue
			}
			fi, sErr := os.Stat(up)
			if sErr != nil || fi.IsDir() || fi.Size() == 0 {
				continue
			}
			seenNorm[n] = true
			cands = append(cands, fileCand{path: up, modTime: fi.ModTime().UnixNano()})
			added++
		}
		return added
	}
	addGlob(filepath.Join(home, ".gemini", "antigravity-cli", "brain", "*", ".system_generated", "logs", "transcript_full.jsonl"))
	addGlob(filepath.Join(home, ".gemini", "antigravity-cli", "brain", "*", ".system_generated", "logs", "transcript.jsonl"))
	addGlob(filepath.Join(home, ".claude", "projects", "*", "*.jsonl"))
	// Check today and yesterday Codex session dirs first before falling back to a full wildcard scan.
	now := time.Now()
	yesterday := now.AddDate(0, 0, -1)
	codexAdded := addGlob(filepath.Join(home, ".codex", "sessions", now.Format("2006"), now.Format("01"), now.Format("02"), "*.jsonl"))
	codexAdded += addGlob(filepath.Join(home, ".codex", "sessions", yesterday.Format("2006"), yesterday.Format("01"), yesterday.Format("02"), "*.jsonl"))
	if codexAdded == 0 {
		addGlob(filepath.Join(home, ".codex", "sessions", "*", "*", "*", "*.jsonl"))
	}
	if len(cands) == 0 {
		return "", nil, 0, 0
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].modTime > cands[j].modTime })
	if len(cands) > 16 {
		cands = cands[:16]
	}

	var bestPath string
	var bestParser *transcriptIncrementalParser
	var bestSz, bestMt int64
	bestScore := -1
	for idx, c := range cands {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if taskID != "" && transcriptOwnedByDifferentTask(c.path, "", taskID) {
			continue
		}
		exactTask := taskID != "" && transcriptOwnedByTaskID(c.path, "", taskID)
		if taskID != "" && !exactTask {
			continue
		}
		p := newTranscriptIncrementalParser()
		mainStr, _, sz, mt, ok := p.FeedFile(ctx, c.path)
		if !ok || mainStr == "" || sz == 0 {
			continue
		}
		anchorHits := 0
		if len(normAnchors) > 0 {
			joined := normalizeTranscriptMatchText(mainStr)
			for _, na := range normAnchors {
				if strings.Contains(joined, na) {
					anchorHits++
				}
			}
			// When excluding a stale transcript, require at least 1 live-screen anchor hit so we never jump to an unrelated file!
			if excludePath != "" && anchorHits == 0 {
				continue
			}
			if !exactTask && anchorHits == 0 {
				continue
			}
		}
		score := anchorHits*100 + (16 - idx)
		if exactTask {
			score += 50
		}
		if score > bestScore {
			bestScore = score
			bestPath = c.path
			bestParser = p
			bestSz = sz
			bestMt = mt
		}
	}
	return bestPath, bestParser, bestSz, bestMt
}

func resolveOrcaTranscriptByUUID(ctx context.Context, convUUID, taskID, curScreen string) (string, []string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || convUUID == "" {
		return "", nil
	}
	screenAnchors := extractOrcaSearchAnchors(curScreen)
	normAnchors := make([]string, 0, len(screenAnchors))
	for _, sa := range screenAnchors {
		if n := normalizeTranscriptMatchText(sa); len([]rune(n)) >= 6 {
			normAnchors = append(normAnchors, n)
		}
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
		// Guard against stale/forked UUID (e.g. an older run of the same taskID from days ago while a newer
		// conversation UUID is actively running in Orca): if curScreen has substantive anchors that do NOT
		// appear in this stale transcript, prefer a fresher local transcript matching both taskID & curScreen!
		if len(normAnchors) > 0 && time.Since(fi.ModTime()) >= 10*time.Second {
			joined := normalizeTranscriptMatchText(strings.Join(lines, "\n"))
			hits := 0
			for _, na := range normAnchors {
				if strings.Contains(joined, na) {
					hits++
				}
			}
			if hits == 0 {
				if fresher := findFreshestLocalTranscriptMatch(ctx, taskID, curScreen, candPath); fresher != "" {
					if fLines := parseAgentTranscriptLines(ctx, fresher); len(fLines) > 0 {
						return fresher, fLines, true
					}
				}
			}
		}
		if owned || strings.TrimSpace(curScreen) == "" {
			return candPath, lines, true
		}
		if len(screenAnchors) > 0 {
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
