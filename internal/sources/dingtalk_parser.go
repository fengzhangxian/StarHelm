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
	dingCtxEntryHeadRe  = regexp.MustCompile(`^([^：\r\n]{1,32})：(.*)$`)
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
	return SanitizeDingTalkFields(out)
}

// SanitizeDingTalkFields deduplicates repeated card URLs / truncated URL duplicates inside `原话`
// and strips `上下文` entries that are already covered by `原话` (also healing pre-fix legacy tasks in Snapshot).
func SanitizeDingTalkFields(fields []domain.TaskField) []domain.TaskField {
	if len(fields) == 0 {
		return fields
	}
	origCleaned := ""
	for _, f := range fields {
		if f.Key == "原话" {
			origCleaned = CleanDingTalkTextLinks(f.Value)
			break
		}
	}
	out := make([]domain.TaskField, 0, len(fields))
	for _, f := range fields {
		switch f.Key {
		case "原话":
			cleaned := CleanDingTalkTextLinks(f.Value)
			if cleaned == "" {
				cleaned = strings.TrimSpace(f.Value)
			}
			if cleaned != "" {
				out = append(out, domain.TaskField{Key: f.Key, Value: cleaned})
			}
		case "上下文":
			cleanedCtx := sanitizeDingTalkContextField(f.Value, origCleaned)
			if cleanedCtx != "" {
				out = append(out, domain.TaskField{Key: f.Key, Value: cleanedCtx})
			}
		default:
			out = append(out, f)
		}
	}
	return out
}

type dingTalkCtxEntry struct {
	prefix string
	lines  []string
}

func parseDingTalkContextEntries(ctxVal string) []dingTalkCtxEntry {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(ctxVal), "\r\n", "\n"), "\n")
	var entries []dingTalkCtxEntry
	for _, raw := range lines {
		tr := strings.TrimSpace(raw)
		if m := dingCtxEntryHeadRe.FindStringSubmatch(tr); len(m) == 3 {
			sender := strings.TrimSpace(m[1])
			// Avoid mis-splitting URLs/time lines containing `：` as a new sender header
			if sender != "" && !strings.HasPrefix(sender, "http") && !strings.HasPrefix(sender, "[http") {
				entries = append(entries, dingTalkCtxEntry{
					prefix: sender + "：",
					lines:  []string{strings.TrimSpace(m[2])},
				})
				continue
			}
		}
		if len(entries) == 0 {
			if tr != "" {
				entries = append(entries, dingTalkCtxEntry{lines: []string{tr}})
			}
			continue
		}
		entries[len(entries)-1].lines = append(entries[len(entries)-1].lines, tr)
	}
	return entries
}

func sanitizeDingTalkContextField(ctxVal, origCleaned string) string {
	entries := parseDingTalkContextEntries(ctxVal)
	var kept []string
	seenEntry := map[string]bool{}
	for _, e := range entries {
		body := CleanDingTalkTextLinks(strings.Join(e.lines, "\n"))
		if body == "" {
			continue
		}
		if origCleaned != "" && isDingTalkTextCoveredBy(body, origCleaned) {
			continue
		}
		rendered := e.prefix + body
		if seenEntry[rendered] {
			continue
		}
		seenEntry[rendered] = true
		kept = append(kept, rendered)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func extractDingTalkAnchorParts(t domain.Task) (cid, msgID string) {
	check := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if !strings.HasPrefix(raw, "dingtalk:") {
			return false
		}
		parts := strings.SplitN(raw, ":", 3)
		if len(parts) >= 2 && strings.TrimSpace(parts[1]) != "" {
			cid = strings.TrimSpace(parts[1])
			if len(parts) == 3 {
				msgID = strings.TrimSpace(parts[2])
			}
			return true
		}
		return false
	}
	if check(t.DingTalkAnchor) || check(t.ExternalID) {
		return cid, msgID
	}
	for _, f := range t.Fields {
		if (f.Key == "会话锚点" || f.Key == "锚点") && check(f.Value) {
			return cid, msgID
		}
	}
	if m := dingExplicitAncRe.FindString(t.Description); m != "" {
		check(m)
	}
	return cid, msgID
}

func isContextEntryOwnedBySibling(entryBody string, siblingOrigs []string) bool {
	if len(siblingOrigs) == 0 {
		return false
	}
	cleanBody := CleanDingTalkTextLinks(entryBody)
	plainBody := strings.TrimSpace(stripMediaTokensForTitle(cleanBody))
	for _, sibOrig := range siblingOrigs {
		if sibOrig == "" {
			continue
		}
		if cleanBody != "" && isDingTalkTextCoveredBy(cleanBody, sibOrig) {
			return true
		}
		plainSib := strings.TrimSpace(stripMediaTokensForTitle(sibOrig))
		if len([]rune(plainBody)) >= 8 && plainSib != "" {
			if isDingTalkTextCoveredBy(plainBody, plainSib) {
				return true
			}
			if len([]rune(plainSib)) >= 14 && isDingTalkTextCoveredBy(plainSib, plainBody) {
				return true
			}
		}
	}
	return false
}

func replaceDingTalkDescriptionContext(desc, newCtx string) string {
	norm := strings.ReplaceAll(desc, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	out := make([]string, 0, len(lines))
	inCtx := false
	replaced := false
	flushCtx := func() {
		if replaced {
			return
		}
		replaced = true
		if strings.TrimSpace(newCtx) != "" {
			out = append(out, "上下文", strings.TrimSpace(newCtx), "")
		}
	}
	for _, raw := range lines {
		tr := strings.TrimSpace(raw)
		if !inCtx {
			if m := dingSectionHeadRe.FindStringSubmatch(tr); len(m) == 2 && m[1] == "上下文" {
				inCtx = true
				continue
			}
			if m := dingSectionInlineRe.FindStringSubmatch(tr); len(m) == 3 && m[1] == "上下文" {
				inCtx = true
				continue
			}
			out = append(out, raw)
			continue
		}
		// Inside `上下文` block: end when hitting next section header or anchor/progress footer
		isBoundary := strings.HasPrefix(tr, "dingtalk:") || strings.HasPrefix(tr, "【进展】") || strings.HasPrefix(tr, "【完成】")
		if !isBoundary {
			if m := dingSectionHeadRe.FindStringSubmatch(tr); len(m) == 2 && m[1] != "上下文" {
				isBoundary = true
			} else if m := dingSectionInlineRe.FindStringSubmatch(tr); len(m) == 3 && m[1] != "上下文" {
				isBoundary = true
			}
		}
		if isBoundary {
			inCtx = false
			flushCtx()
			out = append(out, raw)
		}
	}
	if inCtx {
		flushCtx()
	}
	// Collapse excessive blank lines left behind when `上下文` was removed
	cleaned := make([]string, 0, len(out))
	blankRun := 0
	for _, ln := range out {
		if strings.TrimSpace(ln) == "" {
			blankRun++
			if blankRun <= 1 {
				cleaned = append(cleaned, "")
			}
			continue
		}
		blankRun = 0
		cleaned = append(cleaned, ln)
	}
	return strings.TrimSpace(strings.Join(cleaned, "\n"))
}

// HealDingTalkTasksContext heals pre-fix legacy DingTalk tasks in-place by removing cross-task
// contaminated `上下文` entries (messages that are actually another sibling task's `原话` in the
// same conversation, messages directed exclusively at someone else, or pure trivial chatter) along
// with any sibling-only `SourceMedia` references, and keeps `Description` in sync.
// Returns the indices of tasks whose Fields/Description/SourceMedia were modified.
func HealDingTalkTasksContext(tasks []domain.Task, selfAliases []string) []int {
	type sibInfo struct {
		id   string
		orig string
	}
	cidSiblings := map[string][]sibInfo{}
	msgOwners := map[string]string{}
	taskCID := make([]string, len(tasks))
	for i := range tasks {
		if tasks[i].Source != domain.SourceDingTalkDida {
			continue
		}
		cid, msgID := extractDingTalkAnchorParts(tasks[i])
		taskCID[i] = cid
		if msgID != "" {
			msgOwners[msgID] = tasks[i].ID
		}
		orig := ""
		for _, f := range tasks[i].Fields {
			if f.Key == "原话" {
				orig = CleanDingTalkTextLinks(f.Value)
				break
			}
		}
		if cid != "" && orig != "" {
			cidSiblings[cid] = append(cidSiblings[cid], sibInfo{id: tasks[i].ID, orig: orig})
		}
	}

	var modified []int
	for i := range tasks {
		if tasks[i].Source != domain.SourceDingTalkDida || len(tasks[i].Fields) == 0 {
			continue
		}
		sanitized := SanitizeDingTalkFields(tasks[i].Fields)
		origVal := ""
		ctxIdx := -1
		for idx, f := range sanitized {
			if f.Key == "原话" {
				origVal = f.Value
			} else if f.Key == "上下文" {
				ctxIdx = idx
			}
		}
		tasks[i].Fields = sanitized
		if ctxIdx < 0 {
			continue
		}

		cid := taskCID[i]
		var sibOrigs []string
		for _, sib := range cidSiblings[cid] {
			if sib.id != tasks[i].ID {
				sibOrigs = append(sibOrigs, sib.orig)
			}
		}

		oldCtx := sanitized[ctxIdx].Value
		entries := parseDingTalkContextEntries(oldCtx)
		var kept []string
		var droppedBodies []string
		for _, e := range entries {
			body := CleanDingTalkTextLinks(strings.Join(e.lines, "\n"))
			if body == "" {
				continue
			}
			hasRich := len(ExtractDingTalkMediaRefs(body)) > 0 || dtHTTPURLRe.MatchString(body)
			if isContextEntryOwnedBySibling(body, sibOrigs) ||
				isDingTalkDirectedAtOtherOnly(body, selfAliases) ||
				(!hasRich && isTrivialContextChatter(body)) {
				droppedBodies = append(droppedBodies, body)
				continue
			}
			kept = append(kept, e.prefix+body)
		}
		if len(droppedBodies) == 0 {
			continue
		}
		newCtx := strings.TrimSpace(strings.Join(kept, "\n"))
		if newCtx == "" {
			tasks[i].Fields = append(sanitized[:ctxIdx], sanitized[ctxIdx+1:]...)
		} else {
			sanitized[ctxIdx].Value = newCtx
			tasks[i].Fields = sanitized
		}
		if strings.TrimSpace(tasks[i].Description) != "" {
			tasks[i].Description = replaceDingTalkDescriptionContext(tasks[i].Description, newCtx)
		}

		// Clean sibling-only SourceMedia that was pulled in exclusively via the stripped context entries
		if len(tasks[i].SourceMedia) > 0 {
			droppedMedia := map[string]bool{}
			for _, db := range droppedBodies {
				for _, ref := range ExtractDingTalkMediaRefs(db) {
					if ref.ResourceID != "" {
						droppedMedia[ref.ResourceID] = true
					}
				}
			}
			keptText := origVal + "\n" + newCtx + "\n" + tasks[i].LatestProgress
			keptMedia := make([]domain.SourceMedia, 0, len(tasks[i].SourceMedia))
			for _, m := range tasks[i].SourceMedia {
				rid := strings.TrimSpace(m.RemoteID)
				referencedInKept := rid != "" && strings.Contains(keptText, rid)
				if !referencedInKept && rid != "" && droppedMedia[rid] {
					continue
				}
				if !referencedInKept && m.RemoteMsgID != "" {
					if owner, ok := msgOwners[strings.TrimSpace(m.RemoteMsgID)]; ok && owner != tasks[i].ID {
						continue
					}
				}
				keptMedia = append(keptMedia, m)
			}
			tasks[i].SourceMedia = keptMedia
		}
		modified = append(modified, i)
	}
	return modified
}

func prependUniqueField(fields []domain.TaskField, key, val string) []domain.TaskField {
	for _, f := range fields {
		if f.Key == key {
			return fields
		}
	}
	return append([]domain.TaskField{{Key: key, Value: val}}, fields...)
}

var internalStationTagRe = regexp.MustCompile(`\s*[（(]\s*工位\s*[:：][^）)]+[）)]`)

// StripInternalStationTag removes internal StarHelm station tags like "（工位：Orca）" so they never leak into external comments.
func StripInternalStationTag(s string) string {
	return strings.TrimSpace(internalStationTagRe.ReplaceAllString(strings.TrimSpace(s), ""))
}

// FormatDidaCompletionNote formats a completion comment compatible with the existing DingTalk closer (§4.7 / F3).
// Format: 【完成】MM-DD HH:MM 依据：<结论与验证摘要>
func FormatDidaCompletionNote(now time.Time, summary string) string {
	clean := StripInternalStationTag(summary)
	if clean == "" {
		clean = "已完成并通过本地验证"
	}
	if strings.HasPrefix(clean, "【完成】") {
		return clean
	}
	return fmt.Sprintf("【完成】%s 依据：%s", now.Local().Format("01-02 15:04"), clean)
}
