package sources

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"starhelm/internal/domain"
)

var correlatorURLRe = regexp.MustCompile(`https?://\S+`)
var correlatorDwsHintRe = regexp.MustCompile(`(?i)注意\s*[:：]\s*如需下载[^\n]*`)
var correlatorMediaTokRe = regexp.MustCompile(`\[([^\]]{0,32})\]\((?:mediaId|fileId)=[^)\s\n]*\)?`)
var correlatorBareMediaRe = regexp.MustCompile(`(?i)\b(?:mediaId|fileId)\s*[:=]\s*\S+`)

// CleanLinkedDisplayText strips noisy dws CLI download hints and raw `(mediaId=...)` / `(fileId=...)`
// tokens from DingTalk messages so banners, cards, and detail views read naturally.
func CleanLinkedDisplayText(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = correlatorDwsHintRe.ReplaceAllString(s, "")
	s = correlatorMediaTokRe.ReplaceAllStringFunc(s, func(tok string) string {
		m := correlatorMediaTokRe.FindStringSubmatch(tok)
		lbl := ""
		if len(m) >= 2 {
			lbl = strings.TrimSpace(m[1])
		}
		switch {
		case strings.Contains(lbl, "图"):
			return "[图片]"
		case strings.Contains(lbl, "文件"):
			return "[文件]"
		case strings.Contains(lbl, "视频"):
			return "[视频]"
		case strings.Contains(lbl, "语音"):
			return "[语音]"
		case lbl != "":
			return "[" + lbl + "]"
		default:
			return "[附件]"
		}
	})
	s = correlatorBareMediaRe.ReplaceAllString(s, "")
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			out = append(out, ln)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

var genericSemanticStopIdents = map[string]bool{
	"http": true, "https": true, "www": true, "com": true, "cn": true, "net": true, "org": true,
	"codeup": true, "aliyun": true, "devops": true, "dingtalk": true, "alidocs": true,
	"change": true, "changes": true, "merge": true, "branch": true, "commit": true,
	"prod": true, "daily": true, "test": true, "dev": true, "main": true, "master": true,
	"release": true, "feat": true, "fix": true, "hotfix": true, "chore": true, "docs": true,
	"app": true, "web": true, "api": true, "bug": true, "mr": true, "pr": true, "ui": true,
	"ios": true, "android": true, "server": true, "client": true, "cloud": true, "service": true,
}

var genericSemanticStopBigrams = map[string]bool{
	"自动": true, "周报": true, "日报": true, "填写": true, "问题": true, "修复": true, "优化": true,
	"处理": true, "需求": true, "任务": true, "缺陷": true, "环境": true, "正式": true, "测试": true,
	"生产": true, "线上": true, "后台": true, "服务": true, "务端": true, "云侧": true, "云端": true,
	"数据": true, "功能": true, "版本": true, "发布": true, "发版": true, "上线": true, "更新": true,
	"查看": true, "确认": true, "排查": true, "分析": true, "支持": true, "同步": true, "相关": true,
	"一下": true, "这个": true, "目前": true, "已经": true, "需要": true, "可以": true, "文档": true,
	"方案": true, "设计": true, "页面": true, "模块": true, "项目": true, "接口": true, "前端": true,
	"后端": true, "客户": true, "户端": true, "移动": true, "动端": true, "统计": true, "看板": true,
	"运营": true, "指标": true, "社区": true, "链接": true, "消息": true, "通知": true, "状态": true,
}

// StripURLsForSemantic strips raw URLs, dws CLI download hints, and mediaId/fileId placeholders
// so bare repository links or image-only messages never pollute semantic token matching;
// issue keys are still extracted from raw text beforehand.
func StripURLsForSemantic(text string) string {
	s := correlatorDwsHintRe.ReplaceAllString(text, " ")
	s = correlatorMediaTokRe.ReplaceAllString(s, " ")
	s = correlatorBareMediaRe.ReplaceAllString(s, " ")
	s = correlatorURLRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func countMeaningfulRunes(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Han, r) {
			n++
		}
	}
	return n
}

// IsAutomationTaskForCorrelation returns true for automated/scheduled tasks (e.g. weekly report jobs)
// that should not receive fuzzy semantic recommendations from unrelated daily chatter.
func IsAutomationTaskForCorrelation(task domain.Task) bool {
	if strings.HasPrefix(strings.TrimSpace(task.ID), "auto_tsk_") {
		return true
	}
	if strings.TrimSpace(task.SourceLabel) == "自动化" {
		return true
	}
	title := strings.TrimSpace(task.Title)
	return strings.HasPrefix(title, "[自动]") || strings.HasPrefix(title, "【自动】")
}

// IsNoisySuggestedContext identifies legacy low-precision semantic suggestions that should be pruned.
func IsNoisySuggestedContext(task domain.Task, lc domain.LinkedContext) bool {
	if lc.State != "suggested" || lc.MatchType != "semantic" {
		return false
	}
	if IsAutomationTaskForCorrelation(task) || task.Status == domain.StatusShelved {
		return true
	}
	if lc.Confidence < 0.60 {
		return true
	}
	if lc.Kind == "dingtalk" {
		stripped := StripURLsForSemantic(lc.Summary + " " + lc.Detail)
		if countMeaningfulRunes(stripped) < 6 {
			return true
		}
	}
	return false
}

// buildCorpusCommonTokens dynamically identifies workspace-wide ubiquitous tokens (appearing in
// >=3 tasks and >=25% of candidate tasks, e.g. a company/product name shared across most tasks)
// combined with generic engineering/workflow stopwords so semantic matching relies on truly
// discriminating domain terms rather than project-wide background noise.
func buildCorpusCommonTokens(tasks []domain.Task) (map[string]bool, map[string]bool) {
	ignoreIdents := make(map[string]bool, len(genericSemanticStopIdents)+16)
	for k := range genericSemanticStopIdents {
		ignoreIdents[k] = true
	}
	ignoreBigrams := make(map[string]bool, len(genericSemanticStopBigrams)+32)
	for k := range genericSemanticStopBigrams {
		ignoreBigrams[k] = true
	}

	identDF := make(map[string]int)
	bigramDF := make(map[string]int)
	eligible := 0
	for _, t := range tasks {
		if !isCorrelatableTaskStatus(t.Status) || IsAutomationTaskForCorrelation(t) {
			continue
		}
		eligible++
		cleaned := StripURLsForSemantic(dtMergeStripMentions(strings.Join([]string{
			t.Title,
			dtMergeStripTaskBoilerplate(t.Description),
			t.RepoLabel,
		}, "\n")))
		_, idents, bigrams := dtMergeExtractTokens(cleaned)
		for k := range idents {
			identDF[k]++
		}
		for k := range bigrams {
			bigramDF[k]++
		}
	}
	if eligible >= 4 {
		threshold := int(math.Ceil(float64(eligible) * 0.25))
		if threshold < 3 {
			threshold = 3
		}
		for k, c := range identDF {
			if c >= threshold {
				ignoreIdents[k] = true
			}
		}
		for k, c := range bigramDF {
			if c >= threshold {
				ignoreBigrams[k] = true
			}
		}
	}
	return ignoreIdents, ignoreBigrams
}

// filterSemanticSuggestions enforces strict top-1 exclusivity and ambiguity margin on fuzzy
// semantic matches so one ambiguous message never spams multiple unrelated tasks.
func filterSemanticSuggestions(matches []CrossTaskMatch) []CrossTaskMatch {
	if len(matches) == 0 {
		return nil
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if (matches[i].State == "confirmed") != (matches[j].State == "confirmed") {
			return matches[i].State == "confirmed"
		}
		return matches[i].Confidence > matches[j].Confidence
	})
	confirmed := make([]CrossTaskMatch, 0, len(matches))
	suggested := make([]CrossTaskMatch, 0, len(matches))
	for _, m := range matches {
		if m.State == "confirmed" {
			confirmed = append(confirmed, m)
		} else {
			suggested = append(suggested, m)
		}
	}
	if len(confirmed) > 0 {
		// When an explicit confirmed match exists, drop lower-confidence fuzzy guesses.
		return confirmed
	}
	if len(suggested) == 0 {
		return nil
	}
	if len(suggested) >= 2 && (suggested[0].Confidence-suggested[1].Confidence) < 0.10 {
		// Ambiguous tie across multiple tasks -> suppress noisy recommendation.
		return nil
	}
	return suggested[:1]
}

// CrossTaskMatch represents a candidate correlation between an incoming DingTalk message
// or Yunxiao work item and an existing active/open StarHelm task.
type CrossTaskMatch struct {
	TaskID     string
	TaskTitle  string
	State      string  // "confirmed" | "suggested"
	MatchType  string  // "issue_key" | "same_conv" | "semantic"
	Confidence float64 // 0..1
	Reason     string
	IssueKey   string
}

var nonIssueKeyPrefixes = map[string]bool{
	"UTF": true, "ISO": true, "SHA": true, "MD": true, "AES": true, "RSA": true,
	"HTTP": true, "HTTPS": true, "TLS": true, "SSL": true, "TCP": true, "UDP": true,
	"BASE": true, "JSON": true, "YAML": true, "HTML": true, "CSS": true, "XML": true,
	"SQL": true, "JVM": true, "JDK": true, "JRE": true, "SDK": true, "API": true,
	"RFC": true, "CVE": true, "ERR": true, "WIN": true, "MAC": true, "IOS": true,
	"ARM": true, "AMD": true, "CPU": true, "GPU": true, "RAM": true, "SSD": true,
	"PNG": true, "JPG": true, "PDF": true, "MP": true, "H": true, "V": true,
	"P": true, "Q": true, "S": true, "M": true, "T": true, "B": true,
	"NODE": true, "JAVA": true, "GO": true, "PY": true, "TS": true, "JS": true,
	"GPT": true, "CLAUDE": true, "GEMINI": true, "QWEN": true, "LLAMA": true,
}

// ExtractIssueKeys extracts normalized uppercase work-item serial keys (e.g. WTFP-2041, OONA-123)
// from arbitrary text while filtering out common technical acronyms (UTF-8, SHA-256, HTTP-2, etc.).
func ExtractIssueKeys(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	raw := dtMergeIssueRe.FindAllString(text, -1)
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, m := range raw {
		up := strings.ToUpper(strings.TrimSpace(m))
		dash := strings.IndexByte(up, '-')
		if dash < 2 {
			continue
		}
		prefix := up[:dash]
		if nonIssueKeyPrefixes[prefix] {
			continue
		}
		// Reject pure year-month patterns like 2026-12 (dtMergeIssueRe already requires leading alpha)
		if !seen[up] {
			seen[up] = true
			out = append(out, up)
		}
	}
	return out
}

// ExtractTaskIssueKeys returns all work-item serial keys belonging to a task
// (from its SourceLabel, Title, Description, SourceURL, ExternalID, and confirmed Yunxiao links).
func ExtractTaskIssueKeys(task domain.Task) []string {
	parts := []string{
		task.SourceLabel,
		task.Title,
		task.SourceURL,
		task.ExternalID,
		dtMergeStripTaskBoilerplate(task.Description),
	}
	for _, lc := range task.LinkedContexts {
		if lc.State == "confirmed" && lc.Kind == "yunxiao" {
			parts = append(parts, lc.SourceRef, lc.Title)
		}
	}
	return ExtractIssueKeys(strings.Join(parts, "\n"))
}

// StableLinkedContextID builds a deterministic ID for a linked context item so repeated syncs
// update the same entry cleanly without duplication.
func StableLinkedContextID(kind, ref string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		k = "ctx"
	}
	r := strings.ToLower(strings.TrimSpace(ref))
	sum := sha1.Sum([]byte(k + ":" + r))
	return fmt.Sprintf("lc_%s_%s", k, hex.EncodeToString(sum[:])[:12])
}

// UpsertLinkedContext inserts or merges a LinkedContext into task.LinkedContexts.
// It respects "dismissed" entries (never resurrects an ignored suggestion unless manually confirmed)
// and promotes "suggested" -> "confirmed" when a stronger signal arrives.
func UpsertLinkedContext(task *domain.Task, lc domain.LinkedContext) (added bool, updated bool) {
	if task == nil {
		return false, false
	}
	lc.Kind = strings.ToLower(strings.TrimSpace(lc.Kind))
	if lc.Kind == "" {
		lc.Kind = "dingtalk"
	}
	if lc.State == "" {
		lc.State = "confirmed"
	}
	if strings.TrimSpace(lc.ID) == "" {
		ref := lc.SourceRef
		if ref == "" {
			ref = lc.ExternalID
		}
		if ref == "" {
			ref = lc.CID + ":" + lc.MsgID + ":" + lc.Title
		}
		lc.ID = StableLinkedContextID(lc.Kind, ref)
	}
	now := time.Now().UTC()
	if lc.LinkedAt.IsZero() {
		lc.LinkedAt = now
	}
	if lc.UpdatedAt.IsZero() {
		lc.UpdatedAt = now
	}

	matchIdx := -1
	for i, ex := range task.LinkedContexts {
		if ex.ID == lc.ID {
			matchIdx = i
			break
		}
		if ex.Kind == lc.Kind {
			if lc.SourceRef != "" && strings.EqualFold(strings.TrimSpace(ex.SourceRef), strings.TrimSpace(lc.SourceRef)) {
				matchIdx = i
				break
			}
			if lc.MsgID != "" && strings.EqualFold(strings.TrimSpace(ex.MsgID), strings.TrimSpace(lc.MsgID)) {
				matchIdx = i
				break
			}
			if lc.ExternalID != "" && strings.EqualFold(strings.TrimSpace(ex.ExternalID), strings.TrimSpace(lc.ExternalID)) {
				matchIdx = i
				break
			}
		}
	}

	if matchIdx >= 0 {
		ex := &task.LinkedContexts[matchIdx]
		// Never resurrect a user-dismissed item unless explicitly confirmed manually.
		if ex.State == "dismissed" {
			if lc.MatchType != "manual" || lc.State != "confirmed" {
				return false, false
			}
			ex.State = "confirmed"
			ex.MatchType = "manual"
			ex.UpdatedAt = now
			updated = true
		}
		// Promote suggested -> confirmed when a stronger signal arrives.
		if ex.State == "suggested" && lc.State == "confirmed" {
			ex.State = "confirmed"
			ex.MatchType = lc.MatchType
			if lc.Confidence > ex.Confidence {
				ex.Confidence = lc.Confidence
			}
			if lc.Reason != "" {
				ex.Reason = lc.Reason
			}
			ex.UpdatedAt = now
			updated = true
		}
		if lc.Title != "" && lc.Title != ex.Title {
			ex.Title = lc.Title
			updated = true
		}
		if lc.Summary != "" && lc.Summary != ex.Summary {
			ex.Summary = lc.Summary
			updated = true
		}
		if lc.Detail != "" && len(lc.Detail) >= len(ex.Detail) && lc.Detail != ex.Detail {
			ex.Detail = lc.Detail
			updated = true
		}
		if lc.RemoteStatus != "" && lc.RemoteStatus != ex.RemoteStatus {
			ex.RemoteStatus = lc.RemoteStatus
			updated = true
		}
		if lc.RemoteURL != "" && ex.RemoteURL == "" {
			ex.RemoteURL = lc.RemoteURL
			updated = true
		}
		if lc.ExternalID != "" && ex.ExternalID == "" {
			ex.ExternalID = lc.ExternalID
			updated = true
		}
		if lc.CommentCount > ex.CommentCount {
			ex.CommentCount = lc.CommentCount
			updated = true
		}
		if lc.LastCommentID != "" && lc.LastCommentID != ex.LastCommentID {
			ex.LastCommentID = lc.LastCommentID
			updated = true
		}
		if len(lc.Media) > 0 {
			merged := MergeSourceMedia(ex.Media, lc.Media)
			if len(merged) != len(ex.Media) {
				ex.Media = merged
				updated = true
			}
		}
		if updated {
			ex.UpdatedAt = now
		}
		return false, updated
	}

	task.LinkedContexts = append([]domain.LinkedContext{lc}, task.LinkedContexts...)
	if len(task.LinkedContexts) > 30 {
		task.LinkedContexts = task.LinkedContexts[:30]
	}
	return true, false
}

func isCorrelatableTaskStatus(st domain.TaskStatus) bool {
	switch st {
	case domain.StatusInbox,
		domain.StatusQueued,
		domain.StatusRunning,
		domain.StatusNeedsMe,
		domain.StatusPaused,
		domain.StatusReview,
		domain.StatusShelved:
		return true
	default:
		return false
	}
}

func isActivelyWorkingStatus(st domain.TaskStatus) bool {
	switch st {
	case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusReview, domain.StatusPaused, domain.StatusQueued:
		return true
	default:
		return false
	}
}

func taskAlreadyHasLinkedRef(task domain.Task, kind, sourceRef, msgID, extID string) bool {
	for _, lc := range task.LinkedContexts {
		if lc.Kind != kind {
			continue
		}
		if sourceRef != "" && strings.EqualFold(strings.TrimSpace(lc.SourceRef), strings.TrimSpace(sourceRef)) {
			return true
		}
		if msgID != "" && strings.EqualFold(strings.TrimSpace(lc.MsgID), strings.TrimSpace(msgID)) {
			return true
		}
		if extID != "" && strings.EqualFold(strings.TrimSpace(lc.ExternalID), strings.TrimSpace(extID)) {
			return true
		}
	}
	return false
}

// MatchDingTalkToActiveTasks correlates a DingTalk message against ALL open/active tasks across
// Yunxiao, local, Dida365, and cross-conversation DingTalk tasks.
//
// Policy:
//   - High-confidence ("confirmed"): explicit work-item issue key match (e.g. WTFP-2041) OR message in a
//     DingTalk conversation already confirmed-linked to a Yunxiao/local/other-conv task with topic signal.
//   - Medium-confidence ("suggested"): semantic cross-source or cross-conversation match (>=0.48 with
//     multi-token specificity) surfaced as a 1-click confirmation card.
//
// Same-conversation DingTalk tasks are skipped here unless explicitly matched by issue key, because
// the primary DingTalk triage pipeline already handles same-conversation progress/completion updates.
func MatchDingTalkToActiveTasks(tasks []domain.Task, meta DingTalkEventMeta) []CrossTaskMatch {
	combinedMsg := strings.TrimSpace(meta.Text + "\n" + meta.QuotedText)
	if combinedMsg == "" {
		return nil
	}
	msgKeys := ExtractIssueKeys(combinedMsg)
	msgKeySet := make(map[string]bool, len(msgKeys))
	for _, k := range msgKeys {
		msgKeySet[k] = true
	}

	metaCID := strings.TrimSpace(meta.CID)
	metaChan := dtMergeNormChan(meta.ConvName)
	cleanedMsg := StripURLsForSemantic(dtMergeStripMentions(combinedMsg))
	msgHasSemanticBody := countMeaningfulRunes(cleanedMsg) >= 6
	_, msgIdents, msgBigrams := dtMergeExtractTokens(cleanedMsg)
	corpusIgnoreIdents, corpusIgnoreBigrams := buildCorpusCommonTokens(tasks)

	var out []CrossTaskMatch
	for _, task := range tasks {
		if !isCorrelatableTaskStatus(task.Status) {
			continue
		}
		// Skip if this exact message was already linked/suggested/dismissed on this task.
		sourceRef := metaCID + ":" + strings.TrimSpace(meta.MsgID)
		if strings.TrimSpace(meta.MsgID) != "" && taskAlreadyHasLinkedRef(task, "dingtalk", sourceRef, meta.MsgID, "") {
			continue
		}

		// Determine if this task already natively belongs to the exact same DingTalk conversation.
		taskCID, _ := ExtractDingTalkAnchor(task)
		isNativeSameDTConv := task.Source == domain.SourceDingTalkDida &&
			((metaCID != "" && taskCID != "" && strings.EqualFold(metaCID, taskCID)) ||
				(metaCID == "" && metaChan != "" && dtMergeNormChan(task.SourceChannel) == metaChan))

		// 1. High-confidence Rule A: explicit shared work-item serial (e.g. WTFP-2041)
		if len(msgKeySet) > 0 {
			taskKeys := ExtractTaskIssueKeys(task)
			matchedKey := ""
			for _, tk := range taskKeys {
				if msgKeySet[tk] {
					matchedKey = tk
					break
				}
			}
			if matchedKey != "" {
				// Same-conv DingTalk tasks with shared issue key are handled by primary progress flow;
				// cross-source (Yunxiao/local) or cross-conv DingTalk tasks correlate directly here!
				if !isNativeSameDTConv {
					out = append(out, CrossTaskMatch{
						TaskID:     task.ID,
						TaskTitle:  task.Title,
						State:      "confirmed",
						MatchType:  "issue_key",
						Confidence: 0.96,
						Reason:     fmt.Sprintf("提及单号 %s", matchedKey),
						IssueKey:   matchedKey,
					})
					continue
				}
			}
		}

		// Same-conversation native DingTalk tasks are handled by the primary same-CID triage flow.
		if isNativeSameDTConv {
			continue
		}

		// Check whether this conversation was ALREADY confirmed-linked to this task previously.
		hasConfirmedConvLink := false
		if metaCID != "" {
			for _, lc := range task.LinkedContexts {
				if lc.State == "confirmed" && lc.Kind == "dingtalk" && strings.EqualFold(strings.TrimSpace(lc.CID), metaCID) {
					hasConfirmedConvLink = true
					break
				}
			}
		}

		if !msgHasSemanticBody {
			continue
		}

		// Build task lexical identity (excluding URLs, boilerplate & group names).
		taskText := StripURLsForSemantic(dtMergeStripMentions(strings.Join([]string{
			task.Title,
			dtMergeStripTaskBoilerplate(task.Description),
			task.RepoLabel,
		}, "\n")))
		ignoreIdents := make(map[string]bool, len(corpusIgnoreIdents)+8)
		for k := range corpusIgnoreIdents {
			ignoreIdents[k] = true
		}
		ignoreBigrams := make(map[string]bool, len(corpusIgnoreBigrams)+16)
		for k := range corpusIgnoreBigrams {
			ignoreBigrams[k] = true
		}
		if metaChan != "" && metaChan != "单聊" {
			_, ci, cb := dtMergeExtractTokens(meta.ConvName + " " + task.SourceChannel)
			for k := range ci {
				ignoreIdents[k] = true
			}
			for k := range cb {
				ignoreBigrams[k] = true
			}
		}
		score := dtMergeTopicScoreWithIgnore(cleanedMsg, taskText, ignoreIdents, ignoreBigrams)

		// Compute overlapping specific (non-stopword, non-corpus-common) token count.
		_, taskIdents, taskBigrams := dtMergeExtractTokens(taskText)
		identHits := 0
		for k := range msgIdents {
			if ignoreIdents[k] {
				continue
			}
			if taskIdents[k] {
				identHits++
			}
		}
		bigramHits := 0
		for k := range msgBigrams {
			if ignoreBigrams[k] {
				continue
			}
			if taskBigrams[k] {
				bigramHits++
			}
		}

		if hasConfirmedConvLink && score >= 0.36 && (identHits >= 1 || bigramHits >= 3) {
			conf := math.Min(0.90, score+0.25)
			out = append(out, CrossTaskMatch{
				TaskID:     task.ID,
				TaskTitle:  task.Title,
				State:      "confirmed",
				MatchType:  "same_conv",
				Confidence: math.Round(conf*1000) / 1000,
				Reason:     "已关联会话中的后续讨论",
			})
			continue
		}

		// Never push fuzzy semantic recommendations onto automation tasks or shelved tasks.
		if IsAutomationTaskForCorrelation(task) || task.Status == domain.StatusShelved {
			continue
		}

		// High-precision semantic cross-source / cross-conversation suggestion.
		minScore := 0.60
		if !isActivelyWorkingStatus(task.Status) {
			minScore = 0.66
		}
		specificEnough := (identHits >= 2) || (identHits >= 1 && bigramHits >= 3) || (bigramHits >= 6)
		if score >= minScore && specificEnough {
			reason := "钉钉讨论与该任务高度相关"
			if task.Source == domain.SourceDingTalkDida {
				reason = "其他钉钉会话中的相关讨论"
			}
			out = append(out, CrossTaskMatch{
				TaskID:     task.ID,
				TaskTitle:  task.Title,
				State:      "suggested",
				MatchType:  "semantic",
				Confidence: math.Round(score*1000) / 1000,
				Reason:     reason,
			})
		}
	}

	return filterSemanticSuggestions(out)
}

// MatchYunxiaoToActiveTasks correlates an incoming Yunxiao work item against open DingTalk and local tasks.
//
// Policy:
//   - High-confidence ("confirmed"): the DingTalk/local task explicitly mentions the Yunxiao serial (e.g. WTFP-2041).
//   - Semantic ("suggested"): strong lexical/domain overlap (>=0.50 with multi-token specificity).
func MatchYunxiaoToActiveTasks(tasks []domain.Task, incoming domain.Task) []CrossTaskMatch {
	if incoming.Source != domain.SourceYunxiao {
		return nil
	}
	incKeys := ExtractIssueKeys(strings.Join([]string{incoming.SourceLabel, incoming.Title, incoming.SourceURL}, "\n"))
	incKeySet := make(map[string]bool, len(incKeys))
	for _, k := range incKeys {
		incKeySet[k] = true
	}
	primarySerial := ""
	if len(incKeys) > 0 {
		primarySerial = incKeys[0]
	}

	incText := strings.Join([]string{incoming.Title, dtMergeStripTaskBoilerplate(incoming.Description)}, "\n")
	cleanedInc := StripURLsForSemantic(dtMergeStripMentions(incText))
	incHasSemanticBody := countMeaningfulRunes(cleanedInc) >= 6
	_, incIdents, incBigrams := dtMergeExtractTokens(cleanedInc)
	corpusIgnoreIdents, corpusIgnoreBigrams := buildCorpusCommonTokens(tasks)

	var out []CrossTaskMatch
	for _, task := range tasks {
		if task.Source == domain.SourceYunxiao {
			continue
		}
		if !isCorrelatableTaskStatus(task.Status) {
			continue
		}
		if task.ExternalID != "" && incoming.ExternalID != "" && task.ExternalID == incoming.ExternalID {
			continue
		}
		if taskAlreadyHasLinkedRef(task, "yunxiao", primarySerial, "", incoming.ExternalID) {
			continue
		}

		// 1. Explicit serial mention in DingTalk/local task
		if len(incKeySet) > 0 {
			tKeys := ExtractTaskIssueKeys(task)
			matchedKey := ""
			for _, tk := range tKeys {
				if incKeySet[tk] {
					matchedKey = tk
					break
				}
			}
			if matchedKey != "" {
				out = append(out, CrossTaskMatch{
					TaskID:     task.ID,
					TaskTitle:  task.Title,
					State:      "confirmed",
					MatchType:  "issue_key",
					Confidence: 0.96,
					Reason:     fmt.Sprintf("任务中提及云效单号 %s", matchedKey),
					IssueKey:   matchedKey,
				})
				continue
			}
		}

		// Never push fuzzy semantic recommendations onto automation tasks or shelved tasks.
		if !incHasSemanticBody || IsAutomationTaskForCorrelation(task) || task.Status == domain.StatusShelved {
			continue
		}

		// 2. High-precision semantic match for active DingTalk/local tasks
		taskText := StripURLsForSemantic(dtMergeStripMentions(strings.Join([]string{
			task.Title,
			dtMergeStripTaskBoilerplate(task.Description),
			task.RepoLabel,
		}, "\n")))
		score := dtMergeTopicScoreWithIgnore(cleanedInc, taskText, corpusIgnoreIdents, corpusIgnoreBigrams)
		_, taskIdents, taskBigrams := dtMergeExtractTokens(taskText)

		identHits := 0
		for k := range incIdents {
			if corpusIgnoreIdents[k] {
				continue
			}
			if taskIdents[k] {
				identHits++
			}
		}
		bigramHits := 0
		for k := range incBigrams {
			if corpusIgnoreBigrams[k] {
				continue
			}
			if taskBigrams[k] {
				bigramHits++
			}
		}
		minScore := 0.60
		if !isActivelyWorkingStatus(task.Status) {
			minScore = 0.66
		}
		specificEnough := (identHits >= 2) || (identHits >= 1 && bigramHits >= 3) || (bigramHits >= 6)
		if score >= minScore && specificEnough {
			out = append(out, CrossTaskMatch{
				TaskID:     task.ID,
				TaskTitle:  task.Title,
				State:      "suggested",
				MatchType:  "semantic",
				Confidence: math.Round(score*1000) / 1000,
				Reason:     "云效工作项与该任务主题相近",
				IssueKey:   primarySerial,
			})
		}
	}

	return filterSemanticSuggestions(out)
}
