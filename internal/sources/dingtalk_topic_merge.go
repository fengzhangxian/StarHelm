package sources

import (
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"

	"starhelm/internal/domain"
)

var (
	dtMergeIssueRe = regexp.MustCompile(`(?i)\b[a-z][a-z0-9]{1,9}-\d{1,7}\b`)
	dtMergeURLRe   = regexp.MustCompile(`(?i)https?://[^\s\)\]>]+|/[a-z0-9_.-]+(?:/[a-z0-9_.-]+)+`)
	dtMergeIdentRe = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_.-]{1,63}`)

	dtMergeStopWords = map[string]bool{
		"the": true, "and": true, "for": true, "this": true, "that": true,
		"with": true, "from": true, "have": true, "has": true, "was": true,
		"are": true, "not": true, "but": true, "can": true, "you": true,
		"your": true, "our": true, "all": true, "now": true, "just": true,
		"http": true, "https": true, "www": true, "com": true, "cn": true,
		"dingtalk": true, "msg": true, "cid": true, "true": true, "false": true,
		"null": true, "none": true, "ok": true, "yes": true, "no": true,
	}

	dtMergeStopBigrams = map[string]bool{
		"好的": true, "收到": true, "麻烦": true, "帮忙": true, "请问": true,
		"一下": true, "这个": true, "那个": true, "问题": true, "处理": true,
		"看看": true, "看下": true, "确认": true, "辛苦": true, "谢谢": true,
		"感谢": true, "今天": true, "明天": true, "现在": true, "已经": true,
		"可以": true, "没有": true, "需要": true, "什么": true, "怎么": true,
		"大家": true, "同学": true, "老师": true, "帮我": true, "顺便": true,
		"问下": true, "关于": true, "目前": true, "如果": true, "或者": true,
		"以及": true, "因为": true, "所以": true, "但是": true, "然后": true,
		"我们": true, "你们": true, "他们": true, "这边": true, "那边": true,
	}

	dtMergeDMFollowUpCues = []string{
		"补充", "进度", "日志", "截图", "复现", "再看", "看一下", "看下",
		"刚发", "刚刚", "附件", "这个", "上面", "继续", "改好了", "更新",
		"结果", "怎么样", "还有", "排查", "加上", "发你", "同步下",
	}
)

// FindMatchingActiveTaskForDingTalk finds the best open/active task to merge a follow-up DingTalk message into.
// Returns (nil, 0) when no candidate meets the similarity threshold (0.38).
func FindMatchingActiveTaskForDingTalk(tasks []domain.Task, meta DingTalkEventMeta) (*domain.Task, float64) {
	now := time.Now().UTC()
	metaCID := strings.TrimSpace(meta.CID)
	metaChan := dtMergeNormChan(meta.ConvName)
	msgBody := strings.TrimSpace(meta.Text)
	quotedBody := strings.TrimSpace(meta.QuotedText)
	combinedMsg := strings.TrimSpace(msgBody + "\n" + quotedBody)

	bestIdx := -1
	bestScore := 0.0

	for i := range tasks {
		task := tasks[i]
		if !dtMergeIsActiveStatus(task.Status) {
			continue
		}

		taskCID, taskMsgID := ExtractDingTalkAnchor(task)

		// 1. Exact quoted MsgID / DingTalkAnchor match -> score 1.0 immediately
		if dtMergeIsExactAnchorMatch(task, taskMsgID, meta) {
			cp := task
			return &cp, 1.0
		}

		// 2. Conversation gating
		sameCID := metaCID != "" && taskCID != "" && strings.EqualFold(metaCID, taskCID)
		cidConflict := metaCID != "" && taskCID != "" && !strings.EqualFold(metaCID, taskCID)
		sameChannel := !cidConflict && metaChan != "" && dtMergeNormChan(task.SourceChannel) == metaChan
		sameConv := sameCID || sameChannel

		// Also check strong quoted text match against task title/anchor (can match even if CID/ConvName missing)
		quoteScore := 0.0
		if quotedBody != "" {
			quoteScore = dtMergeQuoteMatchScore(task, quotedBody)
		}

		if !sameConv && quoteScore < 0.55 {
			continue
		}

		score := quoteScore
		if sameConv {
			taskText := strings.Join([]string{
				task.Title,
				task.Description,
				task.LatestProgress,
				task.SourceProject,
				task.RepoLabel,
				task.ExternalID,
			}, "\n")
			topicScore := dtMergeTopicScore(combinedMsg, taskText)

			// For 1-on-1 DM conversations, a short contextual follow-up referencing an active task
			// (e.g. "刚补充了截图，你再看下进度") gets a modest continuation signal before the active DM boost.
			isDM := strings.EqualFold(strings.TrimSpace(task.DingTalkConvType), "dm")
			recentActive := dtMergeIsRecentActive(task, now)
			if topicScore == 0 && isDM && recentActive && dtMergeHasDMFollowUpCue(msgBody) {
				topicScore = 0.22
			}

			if topicScore > score {
				score = topicScore
			}

			// +0.2 boost when task is actively running/needs_me/review within 48h and same sender or DM
			if recentActive && (dtMergeSameSender(task, meta) || isDM) && score > 0 {
				score += 0.20
			}
		}

		if score > 0.95 {
			score = 0.95
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}

	if bestIdx < 0 || bestScore < 0.38 {
		return nil, 0
	}
	cp := tasks[bestIdx]
	return &cp, math.Round(bestScore*1000) / 1000
}

func dtMergeIsActiveStatus(st domain.TaskStatus) bool {
	switch st {
	case domain.StatusInbox,
		domain.StatusQueued,
		domain.StatusRunning,
		domain.StatusNeedsMe,
		domain.StatusPaused,
		domain.StatusReview:
		return true
	default:
		return false
	}
}

func dtMergeNormChan(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func dtMergeIsExactAnchorMatch(task domain.Task, taskMsgID string, meta DingTalkEventMeta) bool {
	if anchor := strings.TrimSpace(task.DingTalkAnchor); anchor != "" {
		if strings.Contains(meta.QuotedText, anchor) || strings.Contains(meta.Text, anchor) {
			return true
		}
	}
	if mid := strings.TrimSpace(taskMsgID); mid != "" {
		if meta.MsgID != "" && strings.EqualFold(strings.TrimSpace(meta.MsgID), mid) {
			return true
		}
		if len(mid) >= 6 && (strings.Contains(meta.QuotedText, mid) || strings.Contains(meta.Text, mid)) {
			return true
		}
	}
	return false
}

func dtMergeQuoteMatchScore(task domain.Task, quoted string) float64 {
	qNorm := dtMergeNormText(quoted)
	tNorm := dtMergeNormText(task.Title)
	if qNorm == "" || tNorm == "" {
		return 0
	}
	qRunes := []rune(qNorm)
	tRunes := []rune(tNorm)
	if len(tRunes) >= 4 && strings.Contains(qNorm, tNorm) {
		return 0.92
	}
	if len(qRunes) >= 6 && strings.Contains(tNorm, qNorm) {
		return 0.88
	}
	sim := dtMergeTopicScore(quoted, task.Title+"\n"+task.Description)
	if sim >= 0.55 {
		if sim+0.15 > 0.92 {
			return 0.92
		}
		return sim + 0.15
	}
	return 0
}

func dtMergeTopicScore(msgText, taskText string) float64 {
	mIssues, mIdents, mBigrams := dtMergeExtractTokens(msgText)
	tIssues, tIdents, tBigrams := dtMergeExtractTokens(taskText)

	// Exact shared issue number (e.g. WTFP-123) is an overwhelming topic signal
	issueOverlap, _ := dtMergeOverlapRatio(mIssues, tIssues)
	if issueOverlap > 0 {
		return 0.88
	}

	identOverlap, identRatio := dtMergeOverlapRatio(mIdents, tIdents)
	bigramOverlap, bigramRatio := dtMergeOverlapRatio(mBigrams, tBigrams)

	if identOverlap == 0 && bigramOverlap == 0 {
		return 0
	}

	score := 0.0
	if identOverlap > 0 {
		// English identifiers / error class names / URLs carry strong specificity
		identScore := identRatio * 0.72
		if identOverlap >= 2 {
			identScore = math.Max(identScore, 0.58)
		} else if identScore < 0.30 {
			identScore = 0.30
		}
		score += identScore
	}
	if bigramOverlap > 0 {
		bgScore := bigramRatio * 0.82
		// Guard against a single accidental 2-char CJK bigram falsely triggering a merge in group chat
		if bigramOverlap == 1 && identOverlap == 0 {
			if bgScore > 0.24 {
				bgScore = 0.24
			}
		} else if bigramOverlap >= 3 {
			bgScore = math.Max(bgScore, 0.48)
		}
		score += bgScore
	}

	if score > 0.95 {
		return 0.95
	}
	return score
}

func dtMergeExtractTokens(text string) (issues, idents, bigrams map[string]bool) {
	issues = make(map[string]bool)
	idents = make(map[string]bool)
	bigrams = make(map[string]bool)

	if strings.TrimSpace(text) == "" {
		return issues, idents, bigrams
	}

	for _, m := range dtMergeIssueRe.FindAllString(text, -1) {
		issues[strings.ToUpper(m)] = true
	}

	for _, u := range dtMergeURLRe.FindAllString(text, -1) {
		lu := strings.ToLower(strings.TrimRight(u, ".,;:!?"))
		if len(lu) >= 5 {
			idents[lu] = true
		}
	}

	for _, tok := range dtMergeIdentRe.FindAllString(text, -1) {
		lt := strings.ToLower(strings.Trim(tok, "._-"))
		if len(lt) < 2 || dtMergeStopWords[lt] {
			continue
		}
		idents[lt] = true
	}

	// Extract CJK bigrams over contiguous Han rune sequences
	var run []rune
	flush := func() {
		if len(run) >= 2 {
			for i := 0; i < len(run)-1; i++ {
				bg := string(run[i : i+2])
				if !dtMergeStopBigrams[bg] {
					bigrams[bg] = true
				}
			}
		}
		run = run[:0]
	}
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			run = append(run, r)
		} else {
			flush()
		}
	}
	flush()

	return issues, idents, bigrams
}

func dtMergeOverlapRatio(a, b map[string]bool) (overlap int, ratio float64) {
	if len(a) == 0 || len(b) == 0 {
		return 0, 0
	}
	for k := range a {
		if b[k] {
			overlap++
		}
	}
	if overlap == 0 {
		return 0, 0
	}
	minLen := len(a)
	if len(b) < minLen {
		minLen = len(b)
	}
	containment := float64(overlap) / float64(minLen)
	dice := float64(2*overlap) / float64(len(a)+len(b))
	// Blend asymmetric containment (short follow-up vs long task description) with Dice similarity
	return overlap, 0.65*containment + 0.35*dice
}

func dtMergeHasDMFollowUpCue(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	for _, cue := range dtMergeDMFollowUpCues {
		if strings.Contains(s, cue) {
			return true
		}
	}
	return false
}

func dtMergeSameSender(task domain.Task, meta DingTalkEventMeta) bool {
	if sID := strings.TrimSpace(meta.SenderID); sID != "" && strings.TrimSpace(task.DingTalkSenderID) != "" {
		return strings.EqualFold(sID, strings.TrimSpace(task.DingTalkSenderID))
	}
	if sender := strings.TrimSpace(meta.Sender); sender != "" && strings.TrimSpace(task.SourceRequester) != "" {
		return strings.EqualFold(sender, strings.TrimSpace(task.SourceRequester))
	}
	return false
}

func dtMergeIsRecentActive(task domain.Task, now time.Time) bool {
	switch task.Status {
	case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusReview:
	default:
		return false
	}
	if task.UpdatedAt.IsZero() {
		return false
	}
	age := now.Sub(task.UpdatedAt)
	return age <= 48*time.Hour && age >= -5*time.Minute
}

func dtMergeNormText(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
