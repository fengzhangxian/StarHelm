package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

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

func collectAllPromptMedia(task domain.Task) []domain.SourceMedia {
	if len(task.LinkedContexts) == 0 {
		return task.SourceMedia
	}
	out := make([]domain.SourceMedia, 0, len(task.SourceMedia)+4)
	out = append(out, task.SourceMedia...)
	for _, lc := range task.LinkedContexts {
		if lc.State != "confirmed" || len(lc.Media) == 0 {
			continue
		}
		out = append(out, lc.Media...)
	}
	return out
}

func commentSourceLabel(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "yunxiao":
		return "云效"
	case "dida365":
		return "滴答"
	case "dingtalk_reply":
		return "钉钉回复"
	case "dingtalk", "dingtalk_dida":
		return "钉钉"
	case "local":
		return "本地备注"
	default:
		return strings.TrimSpace(src)
	}
}

// FormatTaskCommentsForPrompt formats task comments in chronological order (oldest -> newest)
// with inline media paths resolved and bounded total length prioritizing newest comments.
func FormatTaskCommentsForPrompt(comments []domain.TaskComment, media []domain.SourceMedia, maxCount, maxTotalRunes int) []string {
	return FormatTaskCommentsForPromptOpts(comments, media, maxCount, maxTotalRunes, true)
}

func commentSortMillis(c domain.TaskComment) int64 {
	if c.CreatedAtMs > 0 {
		return c.CreatedAtMs
	}
	raw := strings.TrimSpace(c.CreatedAt)
	if len(raw) < 10 {
		return 0
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

// FormatTaskCommentsForPromptOpts formats task comments in chronological order; when resolveMedia is false,
// raw media tokens are preserved verbatim so a later prompt-assembly pass can resolve them against final staged paths.
func FormatTaskCommentsForPromptOpts(comments []domain.TaskComment, media []domain.SourceMedia, maxCount, maxTotalRunes int, resolveMedia bool) []string {
	if len(comments) == 0 {
		return nil
	}
	type indexedComment struct {
		idx int
		ms  int64
		c   domain.TaskComment
	}
	valid := make([]indexedComment, 0, len(comments))
	for i, c := range comments {
		if strings.TrimSpace(c.Content) == "" {
			continue
		}
		valid = append(valid, indexedComment{idx: i, ms: commentSortMillis(c), c: c})
	}
	if len(valid) == 0 {
		return nil
	}
	sort.SliceStable(valid, func(i, j int) bool {
		if valid[i].ms > 0 && valid[j].ms > 0 && valid[i].ms != valid[j].ms {
			return valid[i].ms < valid[j].ms
		}
		return valid[i].idx < valid[j].idx
	})

	totalValid := len(valid)
	truncatedCount := 0
	if maxCount > 0 && len(valid) > maxCount {
		truncatedCount = len(valid) - maxCount
		valid = valid[truncatedCount:]
	}

	formatted := make([]string, len(valid))
	for i, item := range valid {
		c := item.c
		author := strings.TrimSpace(c.Author)
		if author == "" {
			if c.IsMine {
				author = "我"
			} else {
				author = "协作者"
			}
		}
		var meta []string
		if ts := strings.TrimSpace(c.CreatedAt); ts != "" {
			meta = append(meta, ts)
		}
		if sl := commentSourceLabel(c.Source); sl != "" {
			meta = append(meta, sl)
		}
		if replyTo := strings.TrimSpace(c.ReplyToAuthor); replyTo != "" {
			meta = append(meta, "回复 @"+replyTo)
		}
		if c.Edited {
			meta = append(meta, "已编辑")
		}
		header := fmt.Sprintf("%d. %s", truncatedCount+i+1, author)
		if len(meta) > 0 {
			header += "（" + strings.Join(meta, " · ") + "）"
		}
		body := strings.TrimSpace(c.Content)
		if resolveMedia {
			body = ResolveMediaReferencesInText(body, media)
		}
		body = truncateRunes(body, 4000)
		formatted[i] = header + "：\n" + body
	}

	// Enforce maxTotalRunes prioritizing the newest comments so recent feedback is never cut off.
	if maxTotalRunes > 0 {
		used := 0
		keepFrom := len(formatted)
		for i := len(formatted) - 1; i >= 0; i-- {
			rLen := len([]rune(formatted[i])) + 2
			if used+rLen > maxTotalRunes && keepFrom < len(formatted) {
				break
			}
			used += rLen
			keepFrom = i
		}
		if keepFrom > 0 {
			truncatedCount += keepFrom
			formatted = formatted[keepFrom:]
		}
	}

	if truncatedCount > 0 {
		notice := fmt.Sprintf("（共 %d 条评论，已省略较早的 %d 条，以下为最新 %d 条）", totalValid, truncatedCount, len(formatted))
		return append([]string{notice}, formatted...)
	}
	return formatted
}

// FormatLinkedContextsForPrompt formats confirmed linked Yunxiao/DingTalk contexts with resolved media paths,
// skipping items whose full body is already verbatim inside existingText (e.g. previously appended to ExtraNotes).
func FormatLinkedContextsForPrompt(contexts []domain.LinkedContext, media []domain.SourceMedia, existingText string, maxTotalRunes int) []string {
	return FormatLinkedContextsForPromptOpts(contexts, media, existingText, maxTotalRunes, true)
}

// FormatLinkedContextsForPromptOpts formats confirmed linked contexts; when resolveMedia is false,
// raw media tokens remain unresolved so a later BuildUnifiedPrompt pass resolves them against staged paths.
func FormatLinkedContextsForPromptOpts(contexts []domain.LinkedContext, media []domain.SourceMedia, existingText string, maxTotalRunes int, resolveMedia bool) []string {
	if len(contexts) == 0 {
		return nil
	}
	var out []string
	used := 0
	for _, lc := range contexts {
		if lc.State != "confirmed" {
			continue
		}
		combinedMedia := media
		if len(lc.Media) > 0 {
			combinedMedia = append(append([]domain.SourceMedia(nil), media...), lc.Media...)
		}
		rawBody := strings.TrimSpace(lc.Detail)
		if rawBody == "" {
			rawBody = strings.TrimSpace(lc.Summary)
		}
		resolvedBody := rawBody
		if resolveMedia {
			resolvedBody = ResolveMediaReferencesInText(rawBody, combinedMedia)
		}
		if resolvedBody != "" && existingText != "" && len([]rune(resolvedBody)) >= 20 && strings.Contains(existingText, resolvedBody) {
			continue
		}
		kindLbl := "钉钉"
		if lc.Kind == "yunxiao" {
			kindLbl = "云效"
		}
		header := fmt.Sprintf("- [%s]", kindLbl)
		if lc.SourceRef != "" && lc.Kind == "yunxiao" {
			header += " " + strings.TrimSpace(lc.SourceRef)
		}
		if ch := strings.TrimSpace(lc.Channel); ch != "" {
			header += " · " + ch
		}
		if au := strings.TrimSpace(lc.Author); au != "" {
			header += " · " + au
		}
		if occ := strings.TrimSpace(lc.OccurredAt); occ != "" {
			header += " (" + occ + ")"
		}
		if st := strings.TrimSpace(lc.RemoteStatus); st != "" {
			header += " [状态: " + st + "]"
		}
		var item strings.Builder
		item.WriteString(header)
		if ttl := strings.TrimSpace(lc.Title); ttl != "" && !strings.Contains(header, ttl) {
			item.WriteString("\n  标题：")
			item.WriteString(truncateRunes(ttl, 200))
		}
		if resolvedBody != "" {
			item.WriteString("\n  内容：")
			item.WriteString(truncateRunes(resolvedBody, 4000))
		}
		if u := strings.TrimSpace(lc.RemoteURL); u != "" {
			item.WriteString("\n  链接：")
			item.WriteString(u)
		}
		if resolveMedia {
			for _, sm := range lc.Media {
				if lp := strings.TrimSpace(sm.LocalPath); lp != "" {
					name := strings.TrimSpace(sm.Name)
					if name == "" {
						name = filepath.Base(lp)
					}
					item.WriteString(fmt.Sprintf("\n  附件：%s（本地路径：%s）", name, lp))
				}
			}
		}
		block := item.String()
		rLen := len([]rune(block)) + 2
		if maxTotalRunes > 0 && used+rLen > maxTotalRunes && len(out) > 0 {
			break
		}
		used += rLen
		out = append(out, block)
	}
	return out
}

// FormatSplitChildrenForPrompt formats split child work items so agents understand cross-role breakdown & dependencies.
func FormatSplitChildrenForPrompt(children []domain.SplitChildRecord, highlightTaskID string) []string {
	if len(children) == 0 {
		return nil
	}
	highlightTaskID = strings.TrimSpace(highlightTaskID)
	out := make([]string, 0, len(children))
	for i, ch := range children {
		role := strings.TrimSpace(ch.RoleLabel)
		if role == "" {
			role = strings.TrimSpace(ch.Role)
		}
		var head []string
		if role != "" {
			head = append(head, "["+role+"]")
		}
		if ser := strings.TrimSpace(ch.YunxiaoSerial); ser != "" {
			head = append(head, ser)
		}
		if ttl := strings.TrimSpace(ch.Title); ttl != "" {
			head = append(head, truncateRunes(ttl, 160))
		}
		if len(head) == 0 {
			continue
		}
		var meta []string
		if highlightTaskID != "" && strings.TrimSpace(ch.LocalTaskID) == highlightTaskID {
			meta = append(meta, "当前任务")
		}
		if ch.OwnerScope == "self" {
			meta = append(meta, "本人负责")
		} else if ch.OwnerScope == "other" {
			meta = append(meta, "协作子单")
		}
		if asn := strings.TrimSpace(ch.AssigneeName); asn != "" {
			meta = append(meta, "负责人: "+asn)
		}
		if st := strings.TrimSpace(ch.YunxiaoStatus); st != "" {
			meta = append(meta, "状态: "+st)
		}
		if len(ch.DependsOnLabels) > 0 {
			meta = append(meta, "前置依赖: "+strings.Join(ch.DependsOnLabels, "、"))
		}
		line := fmt.Sprintf("%d. %s", i+1, strings.Join(head, " "))
		if len(meta) > 0 {
			line += "（" + strings.Join(meta, " · ") + "）"
		}
		if desc := strings.TrimSpace(ch.Description); desc != "" {
			line += "\n   说明：" + truncateRunes(desc, 300)
		}
		if u := strings.TrimSpace(ch.YunxiaoURL); u != "" {
			line += "\n   链接：" + u
		}
		out = append(out, line)
	}
	return out
}

// FormatTaskMetaLinesForPrompt formats concise non-empty source/schedule metadata lines for a task.
func FormatTaskMetaLinesForPrompt(task domain.Task) ([]string, map[string]string) {
	var lines []string
	seen := map[string]string{}
	add := func(k, v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		seen[k] = v
		lines = append(lines, fmt.Sprintf("- %s：%s", k, v))
	}
	if sl := strings.TrimSpace(task.SourceLabel); sl != "" && sl != strings.TrimSpace(task.Title) {
		add("来源", sl)
	}
	add("来源状态", task.SourceStatus)
	ch := strings.TrimSpace(task.SourceChannel)
	proj := strings.TrimSpace(task.SourceProject)
	if ch != "" {
		add("所属项目/群聊", ch)
	} else if proj != "" {
		add("所属项目", proj)
	}
	add("提出人", task.SourceRequester)
	add("处理人", task.SourceAssignee)
	add("提出时间", task.SourceCreatedAt)
	if st := strings.TrimSpace(task.StartAt); st != "" {
		add("计划开始", st)
	}
	if due := strings.TrimSpace(task.DueAt); due != "" {
		add("截止时间", due)
	}
	if task.Progress > 0 {
		add("当前进度", fmt.Sprintf("%d%%", task.Progress))
	}
	if len(task.Tags) > 0 {
		var cleanTags []string
		for _, tg := range task.Tags {
			if s := strings.TrimSpace(tg); s != "" {
				cleanTags = append(cleanTags, s)
			}
		}
		if len(cleanTags) > 0 {
			add("标签", strings.Join(cleanTags, "、"))
		}
	}
	return lines, seen
}

// BuildUnifiedPrompt assembles a clean task prompt with all associated context (metadata, fields,
// progress, comments, confirmed linked contexts, source updates, split children, review/rework notes,
// subtasks, extra notes, media/attachments) plus the active source write-isolation boundary
// so all stations (including Orca, Codex, T3 Code, Claude, Agy, and Cloud AI) honor StarHelm's review gate.
func BuildUnifiedPrompt(task domain.Task, subtasks []domain.BatchSubtask, _ string, policy domain.IsolationPolicy) string {
	var sb strings.Builder
	allMedia := collectAllPromptMedia(task)
	title := strings.TrimSpace(task.Title)
	rawDesc := strings.TrimSpace(task.Description)
	desc := ResolveMediaReferencesInText(rawDesc, allMedia)
	if title != "" {
		sb.WriteString(title)
	}
	if desc != "" && desc != title {
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString(truncateRunes(desc, 12000))
	}

	metaLines, metaSeen := FormatTaskMetaLinesForPrompt(task)
	var extra []string
	extra = append(extra, metaLines...)
	if len(task.Fields) > 0 {
		for _, f := range task.Fields {
			k := strings.TrimSpace(f.Key)
			v := strings.TrimSpace(f.Value)
			if k == "" || v == "" {
				continue
			}
			if (k == "描述" || k == "说明") && (v == rawDesc || v == desc) {
				continue
			}
			resolvedVal := ResolveMediaReferencesInText(v, allMedia)
			if prev, dup := metaSeen[k]; dup && prev == resolvedVal {
				continue
			}
			extra = append(extra, fmt.Sprintf("- %s：%s", truncateRunes(k, 80), truncateRunes(resolvedVal, 1000)))
		}
	}
	if len(extra) > 0 {
		sb.WriteString("\n\n")
		sb.WriteString(strings.Join(extra, "\n"))
	}

	prog := strings.TrimSpace(task.LatestProgress)
	if prog != "" {
		sb.WriteString("\n\n最新进展：\n")
		sb.WriteString(truncateRunes(ResolveMediaReferencesInText(prog, allMedia), 2000))
	}

	if commentLines := FormatTaskCommentsForPrompt(task.Comments, allMedia, 30, 16000); len(commentLines) > 0 {
		sb.WriteString("\n\n任务评论与备注：\n")
		sb.WriteString(strings.Join(commentLines, "\n\n"))
	}

	notes := strings.TrimSpace(task.ExtraNotes)
	if linkedLines := FormatLinkedContextsForPrompt(task.LinkedContexts, allMedia, notes, 14000); len(linkedLines) > 0 {
		sb.WriteString("\n\n已关联上下文：\n")
		sb.WriteString(strings.Join(linkedLines, "\n\n"))
	}

	if len(task.SourceEvents) > 0 {
		var evLines []string
		for _, ev := range task.SourceEvents {
			if ev.Dismissed {
				continue
			}
			msg := strings.TrimSpace(ev.Message)
			if msg == "" {
				continue
			}
			resolvedMsg := ResolveMediaReferencesInText(msg, allMedia)
			if prog != "" && strings.Contains(prog, msg) {
				continue
			}
			ts := ""
			if !ev.CreatedAt.IsZero() {
				ts = ev.CreatedAt.Local().Format("01-02 15:04")
			}
			if ts != "" {
				evLines = append(evLines, fmt.Sprintf("- [%s] %s", ts, truncateRunes(resolvedMsg, 500)))
			} else {
				evLines = append(evLines, fmt.Sprintf("- %s", truncateRunes(resolvedMsg, 500)))
			}
		}
		if len(evLines) > 10 {
			evLines = evLines[len(evLines)-10:]
		}
		if len(evLines) > 0 {
			sb.WriteString("\n\n来源变更动态：\n")
			sb.WriteString(strings.Join(evLines, "\n"))
		}
	}

	if splitLines := FormatSplitChildrenForPrompt(task.SplitChildren, ""); len(splitLines) > 0 {
		sb.WriteString("\n\n已拆分子单与协作进展：\n")
		sb.WriteString(strings.Join(splitLines, "\n"))
	}

	if len(task.ReviewFindings) > 0 {
		var findingLines []string
		for _, rf := range task.ReviewFindings {
			if rf.Resolved {
				continue
			}
			ft := strings.TrimSpace(rf.Title)
			fd := strings.TrimSpace(rf.Detail)
			if ft == "" && fd == "" {
				continue
			}
			if ft != "" && notes != "" && strings.Contains(notes, ft) {
				continue
			}
			loc := strings.TrimSpace(rf.File)
			if loc != "" && rf.Line > 0 {
				loc = fmt.Sprintf("%s:%d", loc, rf.Line)
			}
			sev := strings.ToUpper(strings.TrimSpace(rf.Severity))
			if sev == "" {
				sev = "INFO"
			}
			line := fmt.Sprintf("- [%s]", sev)
			if loc != "" {
				line += " " + loc
			}
			if ft != "" {
				line += " " + truncateRunes(ft, 160)
			}
			if fd != "" {
				line += "：" + truncateRunes(fd, 400)
			}
			if sug := strings.TrimSpace(rf.Suggestion); sug != "" {
				line += "（建议：" + truncateRunes(sug, 240) + "）"
			}
			findingLines = append(findingLines, line)
		}
		if len(findingLines) > 0 {
			sb.WriteString("\n\n历史代码评审未解决问题：\n")
			sb.WriteString(strings.Join(findingLines, "\n"))
		}
	}

	if len(task.ReworkHistory) > 0 {
		var rwLines []string
		start := 0
		if len(task.ReworkHistory) > 5 {
			start = len(task.ReworkHistory) - 5
		}
		for _, rw := range task.ReworkHistory[start:] {
			reason := strings.TrimSpace(rw.Reason)
			if reason == "" {
				continue
			}
			if notes != "" && strings.Contains(notes, reason) {
				continue
			}
			ts := ""
			if !rw.HappenedAt.IsZero() {
				ts = rw.HappenedAt.Local().Format("01-02 15:04")
			}
			if ts != "" {
				rwLines = append(rwLines, fmt.Sprintf("- [%s] %s", ts, truncateRunes(reason, 400)))
			} else {
				rwLines = append(rwLines, fmt.Sprintf("- %s", truncateRunes(reason, 400)))
			}
		}
		if len(rwLines) > 0 {
			sb.WriteString("\n\n历史返工记录：\n")
			sb.WriteString(strings.Join(rwLines, "\n"))
		}
	}

	if len(subtasks) > 0 {
		sb.WriteString("\n\n合并子任务：\n")
		for i, st := range subtasks {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, truncateRunes(st.Title, 300)))
		}
	}
	if notes != "" {
		sb.WriteString("\n\n补充说明：\n")
		sb.WriteString(truncateRunes(ResolveMediaReferencesInText(notes, allMedia), 24000))
	}
	if mediaLines := FormatPromptMediaLines(allMedia, task.Attachments); len(mediaLines) > 0 {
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
