package sources

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"starhelm/internal/domain"
)

var (
	dingExplicitAncRe   = regexp.MustCompile(`(?m)dingtalk:[^\s\r\n]+`)
	dingAnchorRe        = regexp.MustCompile(`(?m)(?:(?:锚点|anchor|conversationId|会话锚点)[:：]\s*([^\s\r\n]+)|dingtalk:[^\s\r\n]+)`)
	dingProgressRe      = regexp.MustCompile(`(?m)^【进展】.*$`)
	dingHeaderChanRe    = regexp.MustCompile(`(?m)^\s*<?钉钉\s*[·•:\-]\s*([^>\r\n]+?)>?\s*$`)
	dingHeaderReqRe     = regexp.MustCompile(`(?m)^\s*([^\s<【#>\[\]]{1,2}[^\r\n·•]{0,36}?)\s*[·•]\s*(\d{2,4}[-/]\d{1,2}(?:[-/]\d{1,2})?(?:[\sT]+\d{1,2}:\d{2})?)\s*$`)
	dingExplicitReqRe   = regexp.MustCompile(`(?m)^(?:#+\s*|\*\*)?(?:提出人|发送人|来源人|反馈人|来自)(?:\*\*)?[:：]\s*(.+)$`)
	dingTagMarkers      = []string{"钉钉", "dingtalk", "钉钉待办", "钉钉同步"}
	dingCategories      = []string{"问题排查", "需求分析", "服务", "任务", "后续跟踪", "收集箱"}
	dingSectionInlineRe = regexp.MustCompile(`^(?:#+\s*|\*\*)?(出处|要做|验收|原话|上下文|文档链接|截图要点)(?:\*\*)?[:：]\s*(.*)$`)
	dingSectionHeadRe   = regexp.MustCompile(`^(?:#+\s*|\*\*)?(出处|要做|验收|原话|上下文|文档链接|截图要点)(?:\*\*)?\s*$`)
	dingSectionOrder    = []string{"出处", "要做", "验收", "原话", "上下文", "截图要点", "文档链接"}
)

// DingTalkParsed holds structured fields extracted from a DingTalk-via-Dida task (§4.2).
type DingTalkParsed struct {
	IsDingTalk     bool
	Anchor         string
	Category       string
	Channel        string
	Requester      string
	CreatedAt      string
	Fields         []domain.TaskField
	LatestProgress string
}

// ParseDingTalkFromDida detects whether a Dida365 task originated from the T3 Code DingTalk→Dida pipeline
// and extracts its origin provenance (group/chat, requester, timestamp), structured sections, and 【进展】 notes (§4.2).
func ParseDingTalkFromDida(projectName, title, content string, tags []string, comments []string) DingTalkParsed {
	var res DingTalkParsed

	// Check tags or anchor marker
	for _, tg := range tags {
		lt := strings.ToLower(strings.TrimSpace(tg))
		for _, m := range dingTagMarkers {
			if strings.Contains(lt, m) {
				res.IsDingTalk = true
			}
		}
	}
	// Prefer explicit `dingtalk:<cid>:<msgId>` anchor over generic `conversationId:` so pasted logs never hijack the anchor.
	if m := dingExplicitAncRe.FindString(content); strings.TrimSpace(m) != "" {
		res.IsDingTalk = true
		res.Anchor = strings.TrimSpace(m)
	} else if m := dingAnchorRe.FindStringSubmatch(content); len(m) > 0 {
		res.IsDingTalk = true
		if len(m) > 1 && strings.TrimSpace(m[1]) != "" {
			res.Anchor = strings.TrimSpace(m[1])
		} else {
			res.Anchor = strings.TrimSpace(m[0])
		}
	}
	if strings.Contains(title, "[钉钉]") || strings.Contains(title, "【钉钉】") || strings.Contains(content, "来源：钉钉") || strings.Contains(content, "<钉钉") || strings.Contains(content, "钉钉 ·") {
		res.IsDingTalk = true
	}
	if !res.IsDingTalk {
		return res
	}

	// Extract group/chat name from `<钉钉 · 群名>` header
	if m := dingHeaderChanRe.FindStringSubmatch(content); len(m) > 1 {
		res.Channel = strings.TrimSpace(m[1])
	}
	// Extract requester + timestamp from `提出人 · 11-27 19:12` line
	if m := dingHeaderReqRe.FindStringSubmatch(content); len(m) > 2 {
		req := strings.TrimSpace(m[1])
		if !strings.HasPrefix(req, "钉钉") && !strings.HasPrefix(req, "出处") {
			res.Requester = req
			res.CreatedAt = strings.TrimSpace(m[2])
		}
	}
	if res.Requester == "" {
		if m := dingExplicitReqRe.FindStringSubmatch(content); len(m) > 1 {
			res.Requester = strings.TrimSpace(m[1])
		}
	}

	// Preserve original 6 business categories (§4.2)
	res.Category = projectName
	for _, cat := range dingCategories {
		if strings.Contains(projectName, cat) {
			res.Category = cat
			break
		}
	}
	if res.Category == "" {
		res.Category = "收集箱"
	}

	// Structured 3-section + detail extraction supporting both `Key：value` and standalone multi-line headings (`要做\n...`, `原话\n...`).
	for _, f := range extractDingTalkSections(content) {
		res.Fields = append(res.Fields, f)
		// Fallback parse provenance from `出处：群名 / 提出人`
		if f.Key == "出处" {
			parts := strings.FieldsFunc(f.Value, func(r rune) bool { return r == '/' || r == '·' || r == '｜' || r == '|' })
			if res.Channel == "" && len(parts) > 0 {
				res.Channel = strings.TrimSpace(parts[0])
			}
			if res.Requester == "" && len(parts) > 1 {
				res.Requester = strings.TrimSpace(parts[1])
			}
		}
	}
	if res.Channel != "" {
		res.Fields = prependUniqueField(res.Fields, "来源群聊", res.Channel)
	}
	if res.Requester != "" {
		res.Fields = prependUniqueField(res.Fields, "提出人", res.Requester)
	}
	if res.CreatedAt != "" {
		res.Fields = prependUniqueField(res.Fields, "提出时间", res.CreatedAt)
	}
	if res.Anchor != "" {
		res.Fields = append(res.Fields, domain.TaskField{Key: "会话锚点", Value: res.Anchor})
	}

	// Extract latest 【进展】 note from comments or content
	for i := len(comments) - 1; i >= 0; i-- {
		c := strings.TrimSpace(comments[i])
		if strings.HasPrefix(c, "【进展】") {
			res.LatestProgress = c
			break
		}
	}
	if res.LatestProgress == "" {
		matches := dingProgressRe.FindAllString(content, -1)
		if len(matches) > 0 {
			res.LatestProgress = strings.TrimSpace(matches[len(matches)-1])
		}
	}
	return res
}

func extractDingTalkSections(content string) []domain.TaskField {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	secBuf := map[string][]string{}
	curKey := ""
	multiLineKeys := map[string]bool{"要做": true, "原话": true, "上下文": true, "截图要点": true, "文档链接": true}
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			if multiLineKeys[curKey] {
				if buf := secBuf[curKey]; len(buf) > 0 && buf[len(buf)-1] != "" {
					secBuf[curKey] = append(buf, "")
				}
			} else {
				curKey = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "dingtalk:") || strings.HasPrefix(trimmed, "【进展】") || strings.HasPrefix(trimmed, "【完成】") {
			curKey = ""
			continue
		}
		if m := dingSectionInlineRe.FindStringSubmatch(trimmed); len(m) == 3 {
			curKey = m[1]
			val := strings.TrimSpace(m[2])
			if val != "" {
				secBuf[curKey] = append(secBuf[curKey], val)
			}
			continue
		}
		if m := dingSectionHeadRe.FindStringSubmatch(trimmed); len(m) == 2 {
			curKey = m[1]
			continue
		}
		if curKey != "" {
			secBuf[curKey] = append(secBuf[curKey], trimmed)
		}
	}
	var out []domain.TaskField
	for _, k := range dingSectionOrder {
		if parts := secBuf[k]; len(parts) > 0 {
			val := strings.TrimSpace(strings.Join(parts, "\n"))
			if val != "" {
				out = append(out, domain.TaskField{Key: k, Value: val})
			}
		}
	}
	return out
}

func prependUniqueField(fields []domain.TaskField, key, val string) []domain.TaskField {
	for _, f := range fields {
		if f.Key == key {
			return fields
		}
	}
	return append([]domain.TaskField{{Key: key, Value: val}}, fields...)
}

// FormatDidaCompletionNote formats a completion comment compatible with the existing DingTalk closer (§4.7 / F3).
// Format: 【完成】MM-DD HH:MM 依据：<结论与验证摘要>
func FormatDidaCompletionNote(now time.Time, summary string) string {
	clean := strings.TrimSpace(summary)
	if clean == "" {
		clean = "已完成并通过本地验证"
	}
	if strings.HasPrefix(clean, "【完成】") {
		return clean
	}
	return fmt.Sprintf("【完成】%s 依据：%s", now.Local().Format("01-02 15:04"), clean)
}
