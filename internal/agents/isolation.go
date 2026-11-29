package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"starhelm/internal/domain"
)

// DisallowedSourceWriteTools lists MCP write tools blocked under default hard_deny isolation (§4.9 / J3).
// Read-only query tools (get_task, search_workitems, list_projects, etc.) remain available.
var DisallowedSourceWriteTools = []string{
	"mcp__dida365__create_task",
	"mcp__dida365__update_task",
	"mcp__dida365__complete_task",
	"mcp__dida365__delete_task",
	"mcp__dida365__add_comment",
	"mcp__dida365__delete_comment",
	"mcp__dida365__batch_add_tasks",
	"mcp__dida365__batch_update_tasks",
	"mcp__dida365__complete_tasks_in_project",
	"mcp__magpie__yunxiao__update_work_item",
	"mcp__magpie__yunxiao__create_work_item",
	"mcp__magpie__yunxiao__delete_work_item",
	"mcp__magpie__yunxiao__create_work_item_comment",
	"mcp__magpie__yunxiao__create_change_request",
	"mcp__magpie__yunxiao__merge_change_request",
	"mcp__magpie__yunxiao__create_pipeline_run",
	"mcp__dingtalk__send_message",
	"mcp__dingtalk__reply_message",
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
// that block source write MCP tools under default hard_deny isolation (§4.9 / J3).
var AgyDisallowedSourceMCP = []string{
	"mcp(dida365/create_task)",
	"mcp(dida365/update_task)",
	"mcp(dida365/complete_task)",
	"mcp(dida365/delete_task)",
	"mcp(dida365/add_comment)",
	"mcp(dida365/delete_comment)",
	"mcp(dida365/batch_add_tasks)",
	"mcp(dida365/batch_update_tasks)",
	"mcp(dida365/complete_tasks_in_project)",
	"mcp(magpie/yunxiao__update_work_item)",
	"mcp(magpie/yunxiao__create_work_item)",
	"mcp(magpie/yunxiao__delete_work_item)",
	"mcp(magpie/yunxiao__create_work_item_comment)",
	"mcp(magpie/yunxiao__create_change_request)",
	"mcp(magpie/yunxiao__merge_change_request)",
	"mcp(magpie/yunxiao__create_pipeline_run)",
	"mcp(dingtalk/*)",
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
// In PermAutonomousLocal (freedom-first default), zero deny rules are injected unless the user explicitly chose IsolationFull.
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
	fileName := fmt.Sprintf("agy-settings-%s-prompt-gate.json", modeTag)
	switch policy {
	case domain.IsolationFull:
		deny = append(deny, "mcp(*)")
		fileName = fmt.Sprintf("agy-settings-%s-full-isolation.json", modeTag)
	case domain.IsolationPromptGate:
		fileName = fmt.Sprintf("agy-settings-%s-prompt-gate.json", modeTag)
	default:
		if !isAuto {
			deny = append(deny, AgyDisallowedSourceMCP...)
			fileName = fmt.Sprintf("agy-settings-%s-hard-deny.json", modeTag)
		}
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

// BuildUnifiedPrompt assembles a minimal, freedom-first task prompt without injecting restrictive rules
// that could conflict with the user's own agent instructions (CLAUDE.md / AGENTS.md / skills).
func BuildUnifiedPrompt(task domain.Task, subtasks []domain.BatchSubtask, _ string, _ domain.IsolationPolicy) string {
	var sb strings.Builder
	title := strings.TrimSpace(task.Title)
	desc := strings.TrimSpace(task.Description)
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
			if (k == "描述" || k == "说明") && v == desc {
				continue
			}
			extra = append(extra, fmt.Sprintf("- %s：%s", truncateRunes(k, 80), truncateRunes(v, 1000)))
		}
		if len(extra) > 0 {
			sb.WriteString("\n\n")
			sb.WriteString(strings.Join(extra, "\n"))
		}
	}
	if prog := strings.TrimSpace(task.LatestProgress); prog != "" {
		sb.WriteString("\n\n最新进展：\n")
		sb.WriteString(truncateRunes(prog, 2000))
	}
	if len(subtasks) > 0 {
		sb.WriteString("\n\n合并子任务：\n")
		for i, st := range subtasks {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, truncateRunes(st.Title, 300)))
		}
	}
	if notes := strings.TrimSpace(task.ExtraNotes); notes != "" {
		sb.WriteString("\n\n补充说明：\n")
		sb.WriteString(truncateRunes(notes, 8000))
	}
	if len(task.Attachments) > 0 {
		sb.WriteString("\n\n附件：\n")
		for _, a := range task.Attachments {
			sb.WriteString(fmt.Sprintf("- %s (%s)\n", a.Name, a.StoredPath))
		}
	}
	if u := strings.TrimSpace(task.SourceURL); u != "" {
		sb.WriteString("\n\n原任务链接：")
		sb.WriteString(u)
	}
	if task.PermissionMode == domain.PermReadOnly {
		sb.WriteString("\n\n（本次仅做分析规划，不修改文件）")
	}
	return strings.TrimSpace(sb.String())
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
