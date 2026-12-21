package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"starhelm/internal/domain"
)

// DisallowedSourceWriteTools lists task-source writeback MCP tools blocked under hard_deny isolation (§4.9 / J3).
// Read-only query tools, code MR creation/merging, and test pipeline deployments remain available so development
// flows work normally while ticket status transitions and closing comments stay under StarHelm's review gate.
var DisallowedSourceWriteTools = []string{
	"mcp__dida365__create_task",
	"mcp__dida365__update_task",
	"mcp__dida365__complete_task",
	"mcp__dida365__complete_checklist_item",
	"mcp__dida365__delete_task",
	"mcp__dida365__move_task",
	"mcp__dida365__add_comment",
	"mcp__dida365__delete_comment",
	"mcp__dida365__batch_add_tasks",
	"mcp__dida365__batch_update_tasks",
	"mcp__dida365__complete_tasks_in_project",
	"mcp__magpie__dida365__create_task",
	"mcp__magpie__dida365__update_task",
	"mcp__magpie__dida365__complete_task",
	"mcp__magpie__dida365__complete_checklist_item",
	"mcp__magpie__dida365__delete_task",
	"mcp__magpie__dida365__move_task",
	"mcp__magpie__dida365__add_comment",
	"mcp__magpie__dida365__delete_comment",
	"mcp__magpie__dida365__batch_add_tasks",
	"mcp__magpie__dida365__batch_update_tasks",
	"mcp__magpie__dida365__complete_tasks_in_project",
	"mcp__yunxiao__update_work_item",
	"mcp__yunxiao__create_work_item",
	"mcp__yunxiao__delete_work_item",
	"mcp__yunxiao__create_work_item_comment",
	"mcp__magpie__yunxiao__update_work_item",
	"mcp__magpie__yunxiao__create_work_item",
	"mcp__magpie__yunxiao__delete_work_item",
	"mcp__magpie__yunxiao__create_work_item_comment",
	"mcp__dingtalk__send_message",
	"mcp__dingtalk__reply_message",
	"mcp__magpie__dingtalk__send_message",
	"mcp__magpie__dingtalk__reply_message",
}

// DisallowedHighRiskTools blocks external destructive shell commands at the engine layer before execution (§4.3 / §4.5 / D3).
var DisallowedHighRiskTools = []string{
	"Bash(git push:*)",
	"Bash(git branch -D:*)",
	"Bash(git branch -d:*)",
	"Bash(kubectl apply:*)",
	"Bash(kubectl delete:*)",
	"Bash(kubectl rollout:*)",
	"Bash(helm upgrade:*)",
	"Bash(helm uninstall:*)",
	"Bash(rm -rf:*)",
}

var highRiskPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bgit\s+push\b`),
	regexp.MustCompile(`(?i)\bgit\s+(merge|rebase)\b.*\borigin/`),
	regexp.MustCompile(`(?i)\bgit\s+branch\s+-[dD]\b`),
	regexp.MustCompile(`(?i)\b(kubectl\s+(apply|delete|rollout)|helm\s+(upgrade|uninstall))\b`),
	regexp.MustCompile(`(?i)\b(rm\s+-rf|DROP\s+TABLE|TRUNCATE\s+TABLE|DELETE\s+FROM)\b`),
	regexp.MustCompile(`(?i)(merge_change_request|create_pipeline_run|complete_task|update_work_item)`),
}

// DetectHighRiskAction inspects a command/tool line for external high-risk actions requiring a checkpoint (§4.3 / §4.5).
func DetectHighRiskAction(text string) (bool, string) {
	for _, re := range highRiskPatterns {
		if m := re.FindString(text); m != "" {
			return true, m
		}
	}
	return false, ""
}

// AgyDisallowedSourceMCP lists Antigravity CLI permission rules (official `mcp(server/tool)` syntax)
// that block task-source writeback MCP tools under hard_deny isolation while keeping read/MR/pipeline tools usable.
var AgyDisallowedSourceMCP = []string{
	"mcp(dida365/create_task)",
	"mcp(dida365/update_task)",
	"mcp(dida365/complete_task)",
	"mcp(dida365/complete_checklist_item)",
	"mcp(dida365/delete_task)",
	"mcp(dida365/move_task)",
	"mcp(dida365/add_comment)",
	"mcp(dida365/delete_comment)",
	"mcp(dida365/batch_add_tasks)",
	"mcp(dida365/batch_update_tasks)",
	"mcp(dida365/complete_tasks_in_project)",
	"mcp(magpie/dida365__create_task)",
	"mcp(magpie/dida365__update_task)",
	"mcp(magpie/dida365__complete_task)",
	"mcp(magpie/dida365__complete_checklist_item)",
	"mcp(magpie/dida365__delete_task)",
	"mcp(magpie/dida365__move_task)",
	"mcp(magpie/dida365__add_comment)",
	"mcp(magpie/dida365__delete_comment)",
	"mcp(magpie/dida365__batch_add_tasks)",
	"mcp(magpie/dida365__batch_update_tasks)",
	"mcp(magpie/dida365__complete_tasks_in_project)",
	"mcp(yunxiao/update_work_item)",
	"mcp(yunxiao/create_work_item)",
	"mcp(yunxiao/delete_work_item)",
	"mcp(yunxiao/create_work_item_comment)",
	"mcp(magpie/yunxiao__update_work_item)",
	"mcp(magpie/yunxiao__create_work_item)",
	"mcp(magpie/yunxiao__delete_work_item)",
	"mcp(magpie/yunxiao__create_work_item_comment)",
	"mcp(dingtalk/*)",
	"mcp(magpie/dingtalk__send_message)",
	"mcp(magpie/dingtalk__reply_message)",
}

// AgyDisallowedHighRiskCommands lists Antigravity CLI permission rules (official `command(prefix)` syntax)
// that block destructive external commands at the engine layer.
var AgyDisallowedHighRiskCommands = []string{
	"command(git push)",
	"command(git branch -D)",
	"command(git branch -d)",
	"command(kubectl apply)",
	"command(kubectl delete)",
	"command(kubectl rollout)",
	"command(helm upgrade)",
	"command(helm uninstall)",
	"command(rm -rf)",
}

// EnsureEmptyMCPConfig creates a deterministic {"mcpServers":{}} JSON file for Claude Code --strict-mcp-config (§4.9).
func EnsureEmptyMCPConfig(dataRoot string) (string, error) {
	p := filepath.Join(dataRoot, "empty-mcp.json")
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	if err := os.WriteFile(p, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// EnsureAgySettingsConfig generates a policy-scoped official Antigravity CLI settings.json file
// using the documented `permissions.deny` schema (never passing Claude's `mcpServers` schema to `agy --settings`).
// Source write-isolation rules apply across ALL execution modes (including PermAutonomousLocal) unless allow_write/prompt_gate is selected.
func EnsureAgySettingsConfig(dataRoot string, policy domain.IsolationPolicy, mode domain.PermissionMode) (string, error) {
	isAuto := mode == domain.PermAutonomousLocal || mode == ""
	var deny []string
	if !isAuto {
		deny = append(deny, AgyDisallowedHighRiskCommands...)
	}
	modeTag := "guarded"
	if isAuto {
		modeTag = "auto"
	}
	fileName := fmt.Sprintf("agy-settings-%s-allow-write.json", modeTag)
	switch policy {
	case domain.IsolationFull:
		deny = append(deny, "mcp(*)")
		fileName = fmt.Sprintf("agy-settings-%s-full-isolation.json", modeTag)
	case domain.IsolationPromptGate:
		fileName = fmt.Sprintf("agy-settings-%s-prompt-gate.json", modeTag)
	case domain.IsolationAllowWrite:
		fileName = fmt.Sprintf("agy-settings-%s-allow-write.json", modeTag)
	default: // IsolationHardDeny
		deny = append(deny, AgyDisallowedSourceMCP...)
		fileName = fmt.Sprintf("agy-settings-%s-hard-deny.json", modeTag)
	}
	if len(deny) == 0 {
		return "", nil
	}
	var quoted []string
	for _, rule := range deny {
		quoted = append(quoted, fmt.Sprintf("%q", rule))
	}
	payload := fmt.Sprintf("{\"permissions\":{\"deny\":[%s]}}\n", strings.Join(quoted, ","))
	p := filepath.Join(dataRoot, fileName)
	if err := os.WriteFile(p, []byte(payload), 0o600); err != nil {
		return "", err
	}
	return p, nil
}

var (
	promptDtMediaRefRe     = regexp.MustCompile(`\[([^\]]*)\]\(\s*(mediaId|fileId)\s*=\s*([^)\s]+)\s*\)`)
	promptDtPlainFileRefRe = regexp.MustCompile(`\[(文件|附件)\]\s+([^\r\n]+?)\s+fileId[:：=]\s*([A-Za-z0-9@$_=+/\-.]+)`)
	promptDtPlainMediaRe   = regexp.MustCompile(`\[(图片|视频|语音)(?:消息)?\]\s*(?:([^\r\n]*?)\s+)?mediaId[:：=]\s*([A-Za-z0-9@$_=+/\-.]+)`)
	promptMdImgRe          = regexp.MustCompile(`!\[([^\]]*)\]\(((?:[^()\s]+|\([^()\s]*\))+)(?:\s+"[^"]*")?\)`)
	promptMdLinkRe         = regexp.MustCompile(`\[([^\]]+)\]\((https?://(?:[^()\s]+|\([^()\s]*\))+)\)`)
	promptHTMLImgRe        = regexp.MustCompile(`(?is)<img\b[^>]*>`)
	promptHTMLSrcRe        = regexp.MustCompile(`(?is)\bsrc\s*=\s*["']([^"']+)["']`)
	promptHTMLAltRe        = regexp.MustCompile(`(?is)\balt\s*=\s*["']([^"']*)["']`)
	promptYxFileIDRe       = regexp.MustCompile(`(?i)(?:fileIdentifier=|fileId=|/files/|/attachments/)([a-f0-9]{16,64}|\d{5,16})`)
)

func isAuthGatedRemoteURL(rawURL string) bool {
	l := strings.ToLower(strings.TrimSpace(rawURL))
	if l == "" {
		return false
	}
	return strings.HasPrefix(l, "dingtalk-media://") ||
		strings.HasPrefix(l, "dingtalk-file://") ||
		strings.Contains(l, "devops.aliyun.com/projex/api/workitem/file/url") ||
		strings.Contains(l, "fileidentifier=") ||
		strings.Contains(l, "api.dida365.com/api/v1/attachment/")
}

func isDirectlyAccessibleURL(rawURL string) bool {
	u := strings.TrimSpace(rawURL)
	l := strings.ToLower(u)
	if !strings.HasPrefix(l, "http://") && !strings.HasPrefix(l, "https://") {
		return false
	}
	return !isAuthGatedRemoteURL(u)
}

func stripURLQuery(u string) string {
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		return u[:i]
	}
	return u
}

func extractPromptYunxiaoFileID(rawURL string) string {
	if m := promptYxFileIDRe.FindStringSubmatch(strings.TrimSpace(rawURL)); len(m) > 1 {
		return m[1]
	}
	return ""
}

type promptMediaLookup struct {
	byID  map[string]domain.SourceMedia
	byURL map[string]domain.SourceMedia
	items []domain.SourceMedia
}

func buildPromptMediaLookup(media []domain.SourceMedia) promptMediaLookup {
	lk := promptMediaLookup{
		byID:  make(map[string]domain.SourceMedia, len(media)*3),
		byURL: make(map[string]domain.SourceMedia, len(media)*2),
		items: media,
	}
	prefer := func(cur, prev domain.SourceMedia, hasPrev bool) domain.SourceMedia {
		if !hasPrev {
			return cur
		}
		if strings.TrimSpace(cur.LocalPath) != "" && strings.TrimSpace(prev.LocalPath) == "" {
			return cur
		}
		if strings.TrimSpace(prev.LocalPath) != "" {
			return prev
		}
		if isDirectlyAccessibleURL(cur.RemoteURL) && !isDirectlyAccessibleURL(prev.RemoteURL) {
			return cur
		}
		return prev
	}
	putID := func(k string, m domain.SourceMedia) {
		k = strings.TrimSpace(k)
		if k == "" {
			return
		}
		prev, ok := lk.byID[k]
		lk.byID[k] = prefer(m, prev, ok)
	}
	putURL := func(u string, m domain.SourceMedia) {
		u = strings.TrimSpace(u)
		if u == "" {
			return
		}
		prev, ok := lk.byURL[u]
		lk.byURL[u] = prefer(m, prev, ok)
		// Never index query-stripped URL when query carries file identity (e.g. Yunxiao ?fileIdentifier=...).
		if !isAuthGatedRemoteURL(u) && extractPromptYunxiaoFileID(u) == "" {
			if stripped := stripURLQuery(u); stripped != "" && stripped != u {
				prevS, okS := lk.byURL[stripped]
				lk.byURL[stripped] = prefer(m, prevS, okS)
			}
		}
	}

	for _, m := range media {
		if rid := strings.TrimSpace(m.RemoteID); rid != "" {
			putID(rid, m)
			if clean := strings.TrimLeft(rid, "@$"); clean != "" && clean != rid {
				putID(clean, m)
			}
		}
		if ru := strings.TrimSpace(m.RemoteURL); ru != "" {
			putURL(ru, m)
			if strings.HasPrefix(ru, "dingtalk-media://") || strings.HasPrefix(ru, "dingtalk-file://") {
				rawSpec := strings.TrimPrefix(strings.TrimPrefix(ru, "dingtalk-file://"), "dingtalk-media://")
				if parts := strings.SplitN(rawSpec, ":", 2); len(parts) == 2 && (parts[0] == "mediaId" || parts[0] == "fileId") {
					rawSpec = parts[1]
				}
				putID(rawSpec, m)
				if clean := strings.TrimLeft(rawSpec, "@$"); clean != "" {
					putID(clean, m)
				}
			}
			if yxID := extractPromptYunxiaoFileID(ru); yxID != "" {
				putID(yxID, m)
			}
		}
	}
	return lk
}

func (lk promptMediaLookup) findByID(id string) (domain.SourceMedia, bool) {
	id = strings.TrimRight(strings.TrimSpace(id), ".,;。，；)]")
	if id == "" {
		return domain.SourceMedia{}, false
	}
	if m, ok := lk.byID[id]; ok {
		return m, true
	}
	clean := strings.TrimLeft(id, "@$")
	if clean != "" {
		if m, ok := lk.byID[clean]; ok {
			return m, true
		}
		if len(clean) >= 12 {
			for _, m := range lk.items {
				if strings.TrimSpace(m.LocalPath) != "" && (strings.Contains(m.Name, clean) || strings.Contains(filepath.Base(m.LocalPath), clean)) {
					return m, true
				}
			}
		}
	}
	return domain.SourceMedia{}, false
}

func (lk promptMediaLookup) findByURL(rawURL string) (domain.SourceMedia, bool) {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return domain.SourceMedia{}, false
	}
	if m, ok := lk.byURL[u]; ok {
		return m, true
	}
	if yxID := extractPromptYunxiaoFileID(u); yxID != "" {
		if m, ok := lk.byID[yxID]; ok {
			return m, true
		}
		return domain.SourceMedia{}, false
	}
	if !isAuthGatedRemoteURL(u) {
		if stripped := stripURLQuery(u); stripped != "" && stripped != u {
			if m, ok := lk.byURL[stripped]; ok {
				return m, true
			}
		}
	}
	return domain.SourceMedia{}, false
}

// ResolveMediaReferencesInText rewrites bare DingTalk mediaId/fileId tokens and auth-gated Yunxiao/Dida URLs
// in prompt text into verified local file paths (or directly accessible URLs when local cache is unavailable).
func ResolveMediaReferencesInText(text string, media []domain.SourceMedia) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	lk := buildPromptMediaLookup(media)

	resolveTarget := func(m domain.SourceMedia, found bool) (ref string, isLocal bool) {
		if !found {
			return "", false
		}
		if lp := strings.TrimSpace(m.LocalPath); lp != "" {
			return lp, true
		}
		if isDirectlyAccessibleURL(m.RemoteURL) {
			return strings.TrimSpace(m.RemoteURL), false
		}
		return "", false
	}

	// 1. DingTalk inline markdown token: [图片消息](mediaId=@lQLP...) / [design.html](fileId=fid123)
	out := promptDtMediaRefRe.ReplaceAllStringFunc(text, func(match string) string {
		sub := promptDtMediaRefRe.FindStringSubmatch(match)
		if len(sub) < 4 {
			return match
		}
		lbl, idType, resID := strings.TrimSpace(sub[1]), strings.TrimSpace(sub[2]), strings.TrimSpace(sub[3])
		if lbl == "" {
			lbl = "图片消息"
		}
		m, ok := lk.findByID(resID)
		target, isLocal := resolveTarget(m, ok)
		if isLocal {
			return fmt.Sprintf("[%s](本地文件: %s)", lbl, target)
		}
		if target != "" {
			return fmt.Sprintf("[%s](%s)", lbl, target)
		}
		return fmt.Sprintf("[%s](%s=%s，本地下载失败，暂无法直接读取)", lbl, idType, resID)
	})

	// 2. DingTalk plain file ref: [文件] design.html fileId: fidABC123
	out = promptDtPlainFileRefRe.ReplaceAllStringFunc(out, func(match string) string {
		sub := promptDtPlainFileRefRe.FindStringSubmatch(match)
		if len(sub) < 4 {
			return match
		}
		tag, name, resID := sub[1], strings.TrimSpace(sub[2]), strings.TrimSpace(sub[3])
		m, ok := lk.findByID(resID)
		target, isLocal := resolveTarget(m, ok)
		if isLocal {
			return fmt.Sprintf("[%s] %s (本地文件: %s)", tag, name, target)
		}
		if target != "" {
			return fmt.Sprintf("[%s] %s (%s)", tag, name, target)
		}
		return fmt.Sprintf("[%s] %s (fileId=%s，本地下载失败，暂无法直接读取)", tag, name, resID)
	})

	// 3. DingTalk plain media ref: [图片] foo.png mediaId: @lQLP...
	out = promptDtPlainMediaRe.ReplaceAllStringFunc(out, func(match string) string {
		sub := promptDtPlainMediaRe.FindStringSubmatch(match)
		if len(sub) < 4 {
			return match
		}
		kindTag, name, resID := sub[1], strings.TrimSpace(sub[2]), strings.TrimSpace(sub[3])
		prefix := fmt.Sprintf("[%s消息]", kindTag)
		if name != "" {
			prefix = fmt.Sprintf("[%s] %s", kindTag, name)
		}
		m, ok := lk.findByID(resID)
		target, isLocal := resolveTarget(m, ok)
		if isLocal {
			return fmt.Sprintf("%s (本地文件: %s)", prefix, target)
		}
		if target != "" {
			return fmt.Sprintf("%s (%s)", prefix, target)
		}
		return fmt.Sprintf("%s (mediaId=%s，本地下载失败，暂无法直接读取)", prefix, resID)
	})

	// 4. Markdown images ![alt](url)
	out = promptMdImgRe.ReplaceAllStringFunc(out, func(match string) string {
		sub := promptMdImgRe.FindStringSubmatch(match)
		if len(sub) < 3 {
			return match
		}
		alt, rawRef := strings.TrimSpace(sub[1]), strings.TrimSpace(sub[2])
		if strings.HasPrefix(rawRef, "本地文件:") {
			return match
		}
		if alt == "" {
			alt = "图片"
		}
		m, ok := lk.findByURL(rawRef)
		target, isLocal := resolveTarget(m, ok)
		if isLocal {
			return fmt.Sprintf("![%s](本地文件: %s)", alt, target)
		}
		if target != "" && isAuthGatedRemoteURL(rawRef) {
			return fmt.Sprintf("![%s](%s)", alt, target)
		}
		if isAuthGatedRemoteURL(rawRef) {
			return fmt.Sprintf("![%s](%s · 需登录鉴权且本地下载失败，暂无法直接读取)", alt, rawRef)
		}
		return match
	})

	// 5. Markdown file/attachment links [label](https://...) — only rewrite when matched in SourceMedia or auth-gated attachment URL
	out = promptMdLinkRe.ReplaceAllStringFunc(out, func(match string) string {
		sub := promptMdLinkRe.FindStringSubmatch(match)
		if len(sub) < 3 {
			return match
		}
		label, rawRef := strings.TrimSpace(sub[1]), strings.TrimSpace(sub[2])
		m, ok := lk.findByURL(rawRef)
		target, isLocal := resolveTarget(m, ok)
		if isLocal {
			return fmt.Sprintf("[%s](本地文件: %s)", label, target)
		}
		if target != "" && isAuthGatedRemoteURL(rawRef) {
			return fmt.Sprintf("[%s](%s)", label, target)
		}
		if isAuthGatedRemoteURL(rawRef) {
			return fmt.Sprintf("[%s](%s · 需登录鉴权且本地下载失败，暂无法直接读取)", label, rawRef)
		}
		return match
	})

	// 6. Raw HTML <img src="..."> tags
	out = promptHTMLImgRe.ReplaceAllStringFunc(out, func(tag string) string {
		srcM := promptHTMLSrcRe.FindStringSubmatch(tag)
		if len(srcM) < 2 {
			return tag
		}
		rawRef := strings.TrimSpace(srcM[1])
		alt := "图片"
		if altM := promptHTMLAltRe.FindStringSubmatch(tag); len(altM) >= 2 && strings.TrimSpace(altM[1]) != "" {
			alt = strings.TrimSpace(altM[1])
		}
		m, ok := lk.findByURL(rawRef)
		target, isLocal := resolveTarget(m, ok)
		if isLocal {
			return fmt.Sprintf("![%s](本地文件: %s)", alt, target)
		}
		if target != "" && isAuthGatedRemoteURL(rawRef) {
			return fmt.Sprintf("![%s](%s)", alt, target)
		}
		if isAuthGatedRemoteURL(rawRef) {
			return fmt.Sprintf("![%s](%s · 需登录鉴权且本地下载失败，暂无法直接读取)", alt, rawRef)
		}
		return tag
	})

	return out
}

func sourceMediaKindTag(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "image":
		return "图片"
	case "video":
		return "视频"
	case "audio":
		return "语音"
	default:
		return "文件"
	}
}

// FormatPromptMediaLines formats verified local paths (and accessible URLs when offline) for SourceMedia & Attachments.
func FormatPromptMediaLines(media []domain.SourceMedia, atts []domain.Attachment) []string {
	var lines []string
	seenPath := map[string]bool{}
	seenURL := map[string]bool{}
	seenID := map[string]bool{}

	normPath := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" {
			return ""
		}
		return strings.ToLower(filepath.Clean(p))
	}

	for _, m := range media {
		lp := strings.TrimSpace(m.LocalPath)
		ru := strings.TrimSpace(m.RemoteURL)
		rid := strings.TrimSpace(m.RemoteID)
		name := strings.TrimSpace(m.Name)
		if name == "" && lp != "" {
			name = filepath.Base(lp)
		}
		if name == "" {
			name = rid
		}
		if name == "" {
			name = "未命名文件"
		}
		tag := sourceMediaKindTag(m.Kind)
		if lp != "" {
			np := normPath(lp)
			if seenPath[np] {
				continue
			}
			seenPath[np] = true
			if rid != "" {
				seenID[rid] = true
			}
			lines = append(lines, fmt.Sprintf("- [%s] %s -> %s", tag, name, lp))
			continue
		}
		if isDirectlyAccessibleURL(ru) {
			key := stripURLQuery(ru)
			if seenURL[key] {
				continue
			}
			seenURL[key] = true
			lines = append(lines, fmt.Sprintf("- [%s] %s -> %s（远程链接，本地缓存未就绪）", tag, name, ru))
			continue
		}
		if rid != "" {
			if seenID[rid] {
				continue
			}
			seenID[rid] = true
			lines = append(lines, fmt.Sprintf("- [%s] %s -> （来源媒体下载失败，ID: %s，暂无法直接读取）", tag, name, rid))
		} else if ru != "" {
			key := ru
			if !isAuthGatedRemoteURL(ru) {
				key = stripURLQuery(ru)
			}
			if seenURL[key] {
				continue
			}
			seenURL[key] = true
			lines = append(lines, fmt.Sprintf("- [%s] %s -> （来源媒体下载失败，暂无法直接读取）", tag, name))
		}
	}

	for _, a := range atts {
		sp := strings.TrimSpace(a.StoredPath)
		if sp == "" {
			continue
		}
		np := normPath(sp)
		if seenPath[np] {
			continue
		}
		seenPath[np] = true
		name := strings.TrimSpace(a.Name)
		if name == "" {
			name = filepath.Base(sp)
		}
		lines = append(lines, fmt.Sprintf("- [附件] %s (%s)", name, sp))
	}
	return lines
}

// BuildUnifiedPrompt assembles a clean task prompt plus the active source write-isolation boundary
// so all stations (including Orca, Codex, T3 Code, Claude, Agy, and Cloud AI) honor StarHelm's review gate.
func BuildUnifiedPrompt(task domain.Task, subtasks []domain.BatchSubtask, _ string, policy domain.IsolationPolicy) string {
	var sb strings.Builder
	title := strings.TrimSpace(task.Title)
	rawDesc := strings.TrimSpace(task.Description)
	desc := ResolveMediaReferencesInText(rawDesc, task.SourceMedia)
	if title != "" {
		sb.WriteString(title)
	}
	if desc != "" && desc != title {
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString(truncateRunes(desc, 12000))
	}
	if len(task.Fields) > 0 {
		var extra []string
		for _, f := range task.Fields {
			k := strings.TrimSpace(f.Key)
			v := strings.TrimSpace(f.Value)
			if k == "" || v == "" {
				continue
			}
			if (k == "描述" || k == "说明") && (v == rawDesc || v == desc) {
				continue
			}
			resolvedVal := ResolveMediaReferencesInText(v, task.SourceMedia)
			extra = append(extra, fmt.Sprintf("- %s：%s", truncateRunes(k, 80), truncateRunes(resolvedVal, 1000)))
		}
		if len(extra) > 0 {
			sb.WriteString("\n\n")
			sb.WriteString(strings.Join(extra, "\n"))
		}
	}
	if prog := strings.TrimSpace(task.LatestProgress); prog != "" {
		sb.WriteString("\n\n最新进展：\n")
		sb.WriteString(truncateRunes(ResolveMediaReferencesInText(prog, task.SourceMedia), 2000))
	}
	if len(subtasks) > 0 {
		sb.WriteString("\n\n合并子任务：\n")
		for i, st := range subtasks {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, truncateRunes(st.Title, 300)))
		}
	}
	if notes := strings.TrimSpace(task.ExtraNotes); notes != "" {
		sb.WriteString("\n\n补充说明：\n")
		sb.WriteString(truncateRunes(ResolveMediaReferencesInText(notes, task.SourceMedia), 8000))
	}
	if mediaLines := FormatPromptMediaLines(task.SourceMedia, task.Attachments); len(mediaLines) > 0 {
		sb.WriteString("\n\n关联文件与图片（可直接读取本机路径）：\n")
		for _, line := range mediaLines {
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
	if u := strings.TrimSpace(task.SourceURL); u != "" {
		sb.WriteString("\n\n原任务链接：")
		sb.WriteString(u)
	}
	if task.PermissionMode == domain.PermReadOnly {
		sb.WriteString("\n\n（本次仅做分析规划，不修改文件）")
	}
	if isoDirective := formatIsolationPromptDirective(policy); isoDirective != "" {
		sb.WriteString("\n\n")
		sb.WriteString(isoDirective)
	}
	return strings.TrimSpace(sb.String())
}

func formatIsolationPromptDirective(policy domain.IsolationPolicy) string {
	switch policy {
	case domain.IsolationAllowWrite:
		return ""
	case domain.IsolationPromptGate:
		return "【任务回写约束：卡点拦截】在修改云效/滴答工作项状态、关闭/完成任务、转派处理人、发表云效评论或发送钉钉完结回复之前，必须先停下来向我说明目标状态与评论草稿，等我明确确认后再执行（此约束优先于其他技能/工作流中的自动回写步骤）。"
	case domain.IsolationFull:
		return "【任务回写约束：完全隔离】严禁调用任何云效、滴答清单、钉钉等外部任务来源平台的读写工具，仅基于本次提供的任务上下文在本地开展工作。"
	default: // IsolationHardDeny (including empty default)
		return "【任务回写约束：硬禁写入】本任务由星舵统一验收与回写：严禁自行修改云效/滴答工作项状态、关闭/完成任务、转派处理人、发表完结评论或发送钉钉完结回复（此约束优先于其他技能/工作流中的自动回写步骤）。允许只读查询、代码修改、MR 与测试环境部署；完成后直接汇报结论与建议评论草稿，由我在星舵验收后统一回写。"
	}
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

// splitCustomArgs splits a CLI flags string respecting single and double quotes.
func splitCustomArgs(raw string) []string {
	var args []string
	var cur strings.Builder
	var quote rune
	inTok := false
	for _, r := range raw {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			inTok = true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if inTok {
				args = append(args, cur.String())
				cur.Reset()
				inTok = false
			}
		default:
			cur.WriteRune(r)
			inTok = true
		}
	}
	if inTok {
		args = append(args, cur.String())
	}
	return args
}
