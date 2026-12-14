package sources

import (
	"math"
	"regexp"
	"strconv"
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
		"api": true, "app": true, "bug": true, "log": true, "url": true,
		"sql": true, "token": true, "test": true, "prod": true, "dev": true,
		"rpc": true, "service": true, "server": true, "error": true, "fix": true,
		"update": true, "check": true, "status": true, "data": true, "user": true,
		"file": true, "image": true, "media": true, "json": true, "v1": true, "v2": true,
		"pro": true, "min": true, "iot": true,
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
		"生产": true, "线上": true, "环境": true, "回复": true, "反馈": true,
		"群里": true, "核实": true, "核对": true, "是否": true, "相关": true,
		"今早": true, "刚才": true, "还是": true, "情况": true, "进展": true,
		"待办": true, "任务": true, "需求": true, "沟通": true, "开发": true,
	}

	dtMergeBoilerplateLineRe = regexp.MustCompile(`(?m)^(?:\s*钉钉\s*[·•:\-].*|\s*[^\s·•]{1,24}\s*[·•]\s*\d{2,4}[-/]\d{1,2}.*|\s*(?:出处|要做|验收|原话|上下文|截图要点|文档链接)[:：]?\s*)$`)
	dtMergeAnchorOrMediaRe   = regexp.MustCompile(`(?i)dingtalk:[^\s\r\n]+|\[(?:图片消息|视频消息|文件|语音消息)[^\]]*\]\([^)]*\)|(?:mediaId|fileId)\s*=\s*[^\s\)\]]+`)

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
			// Match strictly against the task's own identity (Title + stripped Description + RepoLabel),
			// excluding accumulated LatestProgress (prevents snowball black-holes) and generic list names.
			taskText := strings.Join([]string{
				task.Title,
				dtMergeStripTaskBoilerplate(task.Description),
				task.RepoLabel,
			}, "\n")
			isDM := strings.EqualFold(strings.TrimSpace(task.DingTalkConvType), "dm")
			// In group chats, exclude tokens coming from the group name itself (e.g. "OONA" in "OONA 开发沟通群")
			// so unrelated tasks in the same product group never falsely collide on the group's own name.
			var chanIgnoreIdents, chanIgnoreBigrams map[string]bool
			if !isDM {
				chanRaw := strings.TrimSpace(meta.ConvName + " " + task.SourceChannel)
				_, chanIgnoreIdents, chanIgnoreBigrams = dtMergeExtractTokens(chanRaw)
			}
			topicScore := dtMergeTopicScoreWithIgnore(dtMergeStripMentions(combinedMsg), dtMergeStripMentions(taskText), chanIgnoreIdents, chanIgnoreBigrams)

			// For 1-on-1 DM conversations, a short contextual follow-up referencing an active task
			// (e.g. "刚补充了截图，你再看下进度") gets a modest continuation signal before the active DM boost.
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
	return dtMergeTopicScoreWithIgnore(dtMergeStripMentions(msgText), dtMergeStripMentions(taskText), nil, nil)
}

func dtMergeTopicScoreWithIgnore(msgText, taskText string, ignoreIdents, ignoreBigrams map[string]bool) float64 {
	mIssues, mIdents, mBigrams := dtMergeExtractTokens(msgText)
	tIssues, tIdents, tBigrams := dtMergeExtractTokens(taskText)

	for k := range ignoreIdents {
		delete(mIdents, k)
		delete(tIdents, k)
	}
	for k := range ignoreBigrams {
		delete(mBigrams, k)
		delete(tBigrams, k)
	}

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
		// English identifiers / error class names / URLs carry strong specificity,
		// while a single short generic token (e.g. "api", "app", "p1") should not dominate.
		identScore := identRatio * 0.72
		if identOverlap >= 2 {
			identScore = math.Max(identScore, 0.58)
		} else {
			hasSpecificIdent := false
			for k := range mIdents {
				if tIdents[k] && (len(k) >= 8 || strings.ContainsAny(k, "/_.")) {
					hasSpecificIdent = true
					break
				}
			}
			if hasSpecificIdent && identScore < 0.30 {
				identScore = 0.30
			} else if !hasSpecificIdent && identScore > 0.22 {
				identScore = 0.22
			}
		}
		score += identScore
	}
	if bigramOverlap > 0 {
		bgScore := bigramRatio * 0.82
		// Guard against a single accidental 2-char CJK bigram falsely triggering a merge in group chat.
		if bigramOverlap == 1 && identOverlap == 0 {
			if bgScore > 0.24 {
				bgScore = 0.24
			}
		} else if bigramOverlap >= 4 && bigramRatio >= 0.35 {
			bgScore = math.Max(bgScore, 0.52)
		} else if bigramOverlap >= 3 && bgScore < 0.30 {
			// Modest signal for a shared 4-char phrase (e.g. "登录接口"): combines with DM active boost (+0.20 -> 0.50)
			// without ever exceeding group-chat threshold on its own.
			bgScore = 0.30
		}
		score += bgScore
	}

	if score > 0.95 {
		return 0.95
	}
	return score
}

// dtMergeStripMentions removes DingTalk @mentions including nested parentheses (e.g. "@冯彰显(冯彰显(黄芥子))")
// as well as dingtalk anchor/media tokens so mentions never create false lexical similarity across unrelated tasks.
func dtMergeStripMentions(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	text = dtMergeAnchorOrMediaRe.ReplaceAllString(text, " ")
	runes := []rune(text)
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(runes); {
		if runes[i] == '@' {
			prevOK := i == 0 || unicode.IsSpace(runes[i-1]) || unicode.IsPunct(runes[i-1])
			if prevOK && i+1 < len(runes) && !unicode.IsSpace(runes[i+1]) {
				j := i + 1
				depth := 0
				for j < len(runes) {
					r := runes[j]
					if r == '(' || r == '（' {
						depth++
						j++
						continue
					}
					if (r == ')' || r == '）') && depth > 0 {
						depth--
						j++
						if depth == 0 {
							// Keep consuming if immediately followed by another parenthesized alias
							if j < len(runes) && (runes[j] == '(' || runes[j] == '（') {
								continue
							}
							break
						}
						continue
					}
					if depth == 0 && (unicode.IsSpace(r) || r == ',' || r == '，' || r == '。' || r == '、' || r == ';' || r == '；' || r == ':' || r == '：' || r == '!' || r == '！' || r == '?' || r == '？') {
						break
					}
					j++
				}
				b.WriteByte(' ')
				i = j
				continue
			}
		}
		b.WriteRune(runes[i])
		i++
	}
	return b.String()
}

// dtMergeStripTaskBoilerplate strips DingTalk task header metadata ("钉钉 · 群名", "提出人 · MM-DD HH:MM", section labels)
// AND strips the trailing "上下文" section body so unrelated historical chat context never inflates cross-task similarity.
func dtMergeStripTaskBoilerplate(desc string) string {
	if strings.TrimSpace(desc) == "" {
		return ""
	}
	// Drop the "上下文" section body so only Title + 要做 + 原话 drive topic identity.
	lines := strings.Split(strings.ReplaceAll(desc, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	inContextSec := false
	for _, ln := range lines {
		tr := strings.TrimSpace(ln)
		if tr == "上下文" || tr == "上下文:" || tr == "上下文：" {
			inContextSec = true
			continue
		}
		if inContextSec {
			if tr == "要做" || tr == "原话" || tr == "验收" || strings.HasPrefix(tr, "dingtalk:") {
				inContextSec = false
			} else {
				continue
			}
		}
		kept = append(kept, ln)
	}
	s := strings.Join(kept, "\n")
	s = dtMergeAnchorOrMediaRe.ReplaceAllString(s, " ")
	s = dtMergeBoilerplateLineRe.ReplaceAllString(s, " ")
	return s
}

// IsDingTalkProgressRelevant verifies that a DingTalk message proposed as a progress/complete update
// genuinely relates to `target`, preventing unrelated new issues/alerts in the same chat from polluting
// an existing todo's progress history.
func IsDingTalkProgressRelevant(target domain.Task, meta DingTalkEventMeta, isDM bool) (bool, float64) {
	_, taskMsgID := ExtractDingTalkAnchor(target)
	if dtMergeIsExactAnchorMatch(target, taskMsgID, meta) {
		return true, 1.0
	}
	quotedBody := strings.TrimSpace(meta.QuotedText)
	if quotedBody != "" && dtMergeQuoteMatchScore(target, quotedBody) >= 0.45 {
		return true, 0.90
	}
	msgBody := strings.TrimSpace(meta.Text)
	combinedMsg := strings.TrimSpace(msgBody + "\n" + quotedBody)
	taskText := strings.Join([]string{
		target.Title,
		dtMergeStripTaskBoilerplate(target.Description),
		target.RepoLabel,
	}, "\n")
	var chanIgnoreIdents, chanIgnoreBigrams map[string]bool
	if !isDM {
		chanRaw := strings.TrimSpace(meta.ConvName + " " + target.SourceChannel)
		_, chanIgnoreIdents, chanIgnoreBigrams = dtMergeExtractTokens(chanRaw)
	}
	cleanMsg := dtMergeStripMentions(combinedMsg)
	cleanTask := dtMergeStripMentions(taskText)
	score := dtMergeTopicScoreWithIgnore(cleanMsg, cleanTask, chanIgnoreIdents, chanIgnoreBigrams)
	if score >= 0.20 {
		return true, score
	}
	// Allow concise contextual follow-ups (e.g. "好了", "已处理", pure screenshot, or short DM follow-up with cue)
	// ONLY when the message does NOT introduce a substantial set of unrelated domain tokens.
	mIssues, mIdents, mBigrams := dtMergeExtractTokens(cleanMsg)
	for k := range chanIgnoreIdents {
		delete(mIdents, k)
	}
	for k := range chanIgnoreBigrams {
		delete(mBigrams, k)
	}
	// If the message cites a different explicit issue key (e.g. WTFP-999 not in target), reject immediately.
	if len(mIssues) > 0 {
		return false, score
	}
	msgRunes := len([]rune(strings.TrimSpace(stripMediaTokensForTitle(msgBody))))
	if msgRunes == 0 && meta.IsFileOrMedia {
		// Pure screenshot/file message with no caption: allow in DM or recent active chat within 6h.
		if isDM || (!target.UpdatedAt.IsZero() && time.Since(target.UpdatedAt) <= 6*time.Hour) {
			return true, 0.25
		}
		return false, 0
	}
	if msgRunes <= 24 && len(mIdents) == 0 && len(mBigrams) <= 4 {
		// Short status reply ("已处理", "刚测完可以了", "看下截图"): allow if recent or DM follow-up cue.
		if isDM || dtMergeHasDMFollowUpCue(msgBody) || (!target.UpdatedAt.IsZero() && time.Since(target.UpdatedAt) <= 6*time.Hour) {
			return true, 0.22
		}
	}
	return false, score
}

// HasConflictingDingTalkIssueKey reports whether `meta` explicitly references a work-item/issue key
// (e.g. WTFP-999) that does NOT appear in `target`, preventing cross-ticket contamination.
func HasConflictingDingTalkIssueKey(target domain.Task, meta DingTalkEventMeta) bool {
	msgBody := strings.TrimSpace(meta.Text + "\n" + meta.QuotedText)
	mIssues, _, _ := dtMergeExtractTokens(msgBody)
	if len(mIssues) == 0 {
		return false
	}
	taskText := strings.Join([]string{
		target.Title,
		dtMergeStripTaskBoilerplate(target.Description),
		target.RepoLabel,
	}, "\n")
	tIssues, _, _ := dtMergeExtractTokens(taskText)
	for k := range mIssues {
		if !tIssues[k] {
			return true
		}
	}
	return false
}

// HasDingTalkClosureCue reports whether a message contains clear closure/resolution wording
// (e.g. "可以发版", "已解决", "不用查了", "让运营定") even when it does not repeat the original question's vocabulary.
func HasDingTalkClosureCue(text string) bool {
	low := strings.ToLower(strings.TrimSpace(stripMediaTokensForTitle(text)))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"好了", "搞定", "已修复", "已解决", "已恢复", "已上线", "已发版", "可以发版", "可以上线", "可以发",
		"完成了", "已完成", "改好了", "处理完了", "已处理", "已回复", "已答复", "已通知", "已发送", "发你了",
		"不用了", "不用查", "不用改", "不需要", "无需再", "先不改", "先不做", "取消了", "已取消",
		"让运营定", "运营定", "不再自行决定", "没问题了", "可以了", "没发现异常", "fixed", "done", "resolved",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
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

// DingTalkNoteSimilarity returns a [0, 1] semantic similarity score between two DingTalk progress notes
// after stripping `【进展】`/`【完成】` tags, speaker prefixes, @mentions, and media tokens. Used to suppress
// near-duplicate LLM summaries emitted for back-to-back messages in the same conversation window.
func DingTalkNoteSimilarity(a, b string) float64 {
	prep := func(s string) string {
		s = strings.TrimSpace(s)
		for _, pfx := range []string{"【进展】", "【完成】", "[进展]", "[完成]"} {
			s = strings.TrimPrefix(s, pfx)
		}
		s = strings.TrimSpace(s)
		if idx := strings.IndexAny(s, "：:"); idx > 0 && idx <= 24 {
			head := strings.TrimSpace(s[:idx])
			if head != "" && !strings.ContainsAny(head, " \t\n/\\http") {
				s = strings.TrimSpace(s[idx+len(string([]rune(s[idx:])[0])):])
			}
		}
		return dtMergeStripMentions(s)
	}
	ca, cb := prep(a), prep(b)
	na, nb := dtMergeNormText(ca), dtMergeNormText(cb)
	if na == "" || nb == "" {
		return 0
	}
	if na == nb {
		return 1.0
	}
	ra, rb := []rune(na), []rune(nb)
	shorter, longer := na, nb
	minRunes := len(ra)
	if len(rb) < minRunes {
		shorter, longer = nb, na
		minRunes = len(rb)
	}
	if minRunes >= 10 && strings.Contains(longer, shorter) {
		return 0.90
	}
	toSet := func(s string) map[string]bool {
		issues, idents, bigrams := dtMergeExtractTokens(s)
		out := make(map[string]bool, len(issues)+len(idents)+len(bigrams))
		for k := range issues {
			out["iss:"+k] = true
		}
		for k := range idents {
			out["id:"+k] = true
		}
		for k := range bigrams {
			out["bg:"+k] = true
		}
		return out
	}
	sa, sb := toSet(ca), toSet(cb)
	if len(sa) == 0 || len(sb) == 0 {
		return 0
	}
	overlap := 0
	for k := range sa {
		if sb[k] {
			overlap++
		}
	}
	if overlap == 0 {
		return 0
	}
	minLen := len(sa)
	if len(sb) < minLen {
		minLen = len(sb)
	}
	if overlap == 1 && minLen > 1 {
		return 0.15
	}
	containment := float64(overlap) / float64(minLen)
	dice := float64(2*overlap) / float64(len(sa)+len(sb))
	return 0.50*containment + 0.50*dice
}

// ParseDidaObjectIDTime extracts the creation timestamp embedded in the first 8 hex characters
// of a Dida365 / TickTick Mongo ObjectId (24-char lowercase hex string, e.g. "6b1f8b24e4b0a7c51575a12c").
func ParseDidaObjectIDTime(extID string) (time.Time, bool) {
	s := strings.TrimSpace(extID)
	if len(s) != 24 {
		return time.Time{}, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return time.Time{}, false
		}
	}
	secs, err := strconv.ParseInt(s[:8], 16, 64)
	if err != nil || secs < 1577836800 || secs > 2524608000 { // [2020-01-01, 2050-01-01]
		return time.Time{}, false
	}
	return time.Unix(secs, 0).UTC(), true
}

// CrossDeviceCanonicalExternalIDLess defines a globally deterministic ordering across StarHelm devices
// for Dida365 external IDs so every device independently elects the exact same surviving task.
func CrossDeviceCanonicalExternalIDLess(aID, bID string) bool {
	aID = strings.TrimSpace(aID)
	bID = strings.TrimSpace(bID)
	aRemote := aID != "" && !strings.HasPrefix(aID, "dingtalk:")
	bRemote := bID != "" && !strings.HasPrefix(bID, "dingtalk:")
	if aRemote != bRemote {
		return aRemote
	}
	return strings.ToLower(aID) < strings.ToLower(bID)
}

func crossDeviceTaskRefTime(t domain.Task) (time.Time, bool) {
	if ts, ok := ParseDidaObjectIDTime(t.ExternalID); ok {
		return ts, true
	}
	if !t.CreatedAt.IsZero() {
		return t.CreatedAt.UTC(), true
	}
	if ts, ok := ParseDingTalkTime(t.SourceCreatedAt); ok {
		return ts.UTC(), true
	}
	return time.Time{}, false
}

// IsCrossDeviceDingTalkDuplicate determines whether two DingTalk-origin tasks were created for the same
// underlying DingTalk message or tight multi-message burst by two different StarHelm devices sharing a Dida365 account.
// Returns (true, "exact_anchor") on identical DingTalk message IDs, or (true, "burst_dup") when both share the exact
// same conversation + requester within a 90s cross-device race window AND exhibit strong topic overlap.
func IsCrossDeviceDingTalkDuplicate(a, b domain.Task) (bool, string) {
	if a.Source != domain.SourceDingTalkDida || b.Source != domain.SourceDingTalkDida {
		return false, ""
	}
	cidA, msgA := ExtractDingTalkAnchor(a)
	cidB, msgB := ExtractDingTalkAnchor(b)

	// 1. Exact same DingTalk message ID (e.g. two devices triaged the exact same incoming message)
	if msgA != "" && msgB != "" && strings.EqualFold(msgA, msgB) {
		if cidA == "" || cidB == "" || strings.EqualFold(cidA, cidB) {
			return true, "exact_anchor"
		}
	}

	// 2. Same conversation + same requester + tight cross-device race window (<= 90s) + strong topic overlap
	if cidA == "" || cidB == "" || !strings.EqualFold(cidA, cidB) {
		return false, ""
	}
	reqA := strings.TrimSpace(a.SourceRequester)
	reqB := strings.TrimSpace(b.SourceRequester)
	if reqA != "" && reqB != "" && !strings.EqualFold(reqA, reqB) {
		return false, ""
	}
	tA, okA := crossDeviceTaskRefTime(a)
	tB, okB := crossDeviceTaskRefTime(b)
	if !okA || !okB {
		return false, ""
	}
	delta := tA.Sub(tB)
	if delta < 0 {
		delta = -delta
	}
	if delta > 90*time.Second {
		return false, ""
	}

	// Ignore tokens coming from the group/channel name or requester name so unrelated tasks from the same person never collide.
	ignoreRaw := strings.TrimSpace(a.SourceChannel + " " + b.SourceChannel + " " + reqA + " " + reqB)
	_, ignoreIdents, ignoreBigrams := dtMergeExtractTokens(ignoreRaw)

	coreA := dtMergeStripMentions(strings.TrimSpace(a.Title + "\n" + dtMergeStripTaskBoilerplate(a.Description)))
	coreB := dtMergeStripMentions(strings.TrimSpace(b.Title + "\n" + dtMergeStripTaskBoilerplate(b.Description)))
	titleA := dtMergeStripMentions(strings.TrimSpace(a.Title))
	titleB := dtMergeStripMentions(strings.TrimSpace(b.Title))

	fullScore := dtMergeTopicScoreWithIgnore(coreA, coreB, ignoreIdents, ignoreBigrams)
	titleScore := dtMergeTopicScoreWithIgnore(titleA, titleB, ignoreIdents, ignoreBigrams)
	bestScore := fullScore
	if titleScore > bestScore {
		bestScore = titleScore
	}
	if bestScore < 0.30 {
		return false, ""
	}

	// Require concrete shared domain evidence (shared issue key, specific identifier, or >= 3 non-stop CJK bigrams).
	issA, idA, bgA := dtMergeExtractTokens(coreA)
	issB, idB, bgB := dtMergeExtractTokens(coreB)
	for k := range ignoreIdents {
		delete(idA, k)
		delete(idB, k)
	}
	for k := range ignoreBigrams {
		delete(bgA, k)
		delete(bgB, k)
	}
	if issOv, _ := dtMergeOverlapRatio(issA, issB); issOv > 0 {
		return true, "burst_dup"
	}
	idOv, _ := dtMergeOverlapRatio(idA, idB)
	bgOv, _ := dtMergeOverlapRatio(bgA, bgB)
	if bgOv >= 3 || (idOv >= 1 && bgOv >= 2) || idOv >= 2 {
		return true, "burst_dup"
	}
	return false, ""
}

// FindCrossDeviceDingTalkMatch finds the deterministic canonical match for target among candidates
// (preferring exact anchor matches first, then earliest canonical Dida ExternalID).
func FindCrossDeviceDingTalkMatch(target domain.Task, candidates []domain.Task) (*domain.Task, string) {
	var best *domain.Task
	bestReason := ""
	for i := range candidates {
		cand := candidates[i]
		if target.ID != "" && cand.ID == target.ID {
			continue
		}
		if target.ExternalID != "" && cand.ExternalID != "" && strings.EqualFold(target.ExternalID, cand.ExternalID) {
			continue
		}
		isDup, reason := IsCrossDeviceDingTalkDuplicate(target, cand)
		if !isDup {
			continue
		}
		if best == nil {
			cp := cand
			best = &cp
			bestReason = reason
			continue
		}
		if reason == "exact_anchor" && bestReason != "exact_anchor" {
			cp := cand
			best = &cp
			bestReason = reason
			continue
		}
		if reason == bestReason && CrossDeviceCanonicalExternalIDLess(cand.ExternalID, best.ExternalID) {
			cp := cand
			best = &cp
			bestReason = reason
		}
	}
	return best, bestReason
}
