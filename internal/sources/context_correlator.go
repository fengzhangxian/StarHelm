package sources

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"starhelm/internal/domain"
)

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
	cleanedMsg := dtMergeStripMentions(combinedMsg)
	_, msgIdents, msgBigrams := dtMergeExtractTokens(cleanedMsg)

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

		// Build task lexical identity (excluding boilerplate & group names).
		taskText := strings.Join([]string{
			task.Title,
			dtMergeStripTaskBoilerplate(task.Description),
			task.RepoLabel,
		}, "\n")
		var ignoreIdents, ignoreBigrams map[string]bool
		if metaChan != "" && metaChan != "单聊" {
			_, ignoreIdents, ignoreBigrams = dtMergeExtractTokens(meta.ConvName + " " + task.SourceChannel)
		}
		score := dtMergeTopicScoreWithIgnore(cleanedMsg, dtMergeStripMentions(taskText), ignoreIdents, ignoreBigrams)

		// Compute overlapping specific token count to block noisy single-word collisions.
		_, taskIdents, taskBigrams := dtMergeExtractTokens(dtMergeStripMentions(taskText))
		for k := range ignoreIdents {
			delete(taskIdents, k)
		}
		for k := range ignoreBigrams {
			delete(taskBigrams, k)
		}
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

		if hasConfirmedConvLink && score >= 0.32 && (identHits >= 1 || bigramHits >= 2) {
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

		// Semantic cross-source or cross-conversation suggestion (high precision to avoid spam).
		minScore := 0.48
		if !isActivelyWorkingStatus(task.Status) {
			minScore = 0.56
		}
		specificEnough := (identHits >= 2) || (identHits >= 1 && bigramHits >= 2) || (bigramHits >= 4)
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

	if len(out) <= 1 {
		return out
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].State == "confirmed") != (out[j].State == "confirmed") {
			return out[i].State == "confirmed"
		}
		return out[i].Confidence > out[j].Confidence
	})
	// Cap suggested matches per message to top 2 so one message never spams many tasks.
	kept := make([]CrossTaskMatch, 0, len(out))
	suggCount := 0
	for _, m := range out {
		if m.State == "suggested" {
			if suggCount >= 2 {
				continue
			}
			suggCount++
		}
		kept = append(kept, m)
	}
	return kept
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
	cleanedInc := dtMergeStripMentions(incText)
	_, incIdents, incBigrams := dtMergeExtractTokens(cleanedInc)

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

		// 2. Semantic match for active DingTalk/local tasks
		taskText := strings.Join([]string{
			task.Title,
			dtMergeStripTaskBoilerplate(task.Description),
			task.RepoLabel,
		}, "\n")
		cleanedTask := dtMergeStripMentions(taskText)
		score := dtMergeTopicScoreWithIgnore(cleanedInc, cleanedTask, nil, nil)
		_, taskIdents, taskBigrams := dtMergeExtractTokens(cleanedTask)

		identHits := 0
		for k := range incIdents {
			if taskIdents[k] {
				identHits++
			}
		}
		bigramHits := 0
		for k := range incBigrams {
			if taskBigrams[k] {
				bigramHits++
			}
		}
		minScore := 0.50
		if !isActivelyWorkingStatus(task.Status) {
			minScore = 0.58
		}
		specificEnough := (identHits >= 2) || (identHits >= 1 && bigramHits >= 2) || (bigramHits >= 4)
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

	if len(out) <= 1 {
		return out
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].State == "confirmed") != (out[j].State == "confirmed") {
			return out[i].State == "confirmed"
		}
		return out[i].Confidence > out[j].Confidence
	})
	kept := make([]CrossTaskMatch, 0, len(out))
	suggCount := 0
	for _, m := range out {
		if m.State == "suggested" {
			if suggCount >= 2 {
				continue
			}
			suggCount++
		}
		kept = append(kept, m)
	}
	return kept
}
