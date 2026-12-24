package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

func clipLinkedSnippet(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", " "), "\n", " "))
	if maxRunes <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

// pruneNoisySuggestedLinkedContexts cleans up legacy low-precision semantic suggestions
// (e.g. automation tasks, raw-URL messages, or <0.60 confidence) once on startup while
// preserving every confirmed, manual, or user-dismissed linked context.
func (s *Scheduler) pruneNoisySuggestedLinkedContexts(ctx context.Context) {
	if s == nil || s.store == nil {
		return
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil || len(tasks) == 0 {
		return
	}
	prunedAny := false
	for _, t := range tasks {
		if len(t.LinkedContexts) == 0 {
			continue
		}
		hasNoise := false
		for _, lc := range t.LinkedContexts {
			if sources.IsNoisySuggestedContext(t, lc) {
				hasNoise = true
				break
			}
		}
		if !hasNoise {
			continue
		}
		_, uErr := s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			if len(cur.LinkedContexts) == 0 {
				return false, nil
			}
			kept := make([]domain.LinkedContext, 0, len(cur.LinkedContexts))
			changed := false
			for _, lc := range cur.LinkedContexts {
				if sources.IsNoisySuggestedContext(*cur, lc) {
					changed = true
					continue
				}
				kept = append(kept, lc)
			}
			if !changed {
				return false, nil
			}
			cur.LinkedContexts = kept
			return true, nil
		})
		if uErr == nil {
			prunedAny = true
		}
	}
	if prunedAny {
		s.emit("state:changed", nil)
	}
}

// correlateDingTalkEventToOtherTasks matches an inbound DingTalk message against active Yunxiao,
// local, and cross-conversation DingTalk tasks.
// Returns true when the message explicitly targeted an active non-same-CID task via issue key
// (e.g. WTFP-2041) and there are no same-CID open DingTalk tasks, avoiding duplicate todo creation.
func (w *dingTalkWorker) correlateDingTalkEventToOtherTasks(
	ctx context.Context,
	cfg domain.AppSettings,
	meta sources.DingTalkEventMeta,
	ctxMsgs []sources.DingTalkEventMeta,
	eventTime time.Time,
	noSameCIDOpenTasks bool,
) bool {
	if w == nil || w.sched == nil || w.sched.store == nil {
		return false
	}
	allTasks, err := w.sched.store.ListTasksLight(ctx)
	if err != nil || len(allTasks) == 0 {
		return false
	}
	matches := sources.MatchDingTalkToActiveTasks(allTasks, meta)
	if len(matches) == 0 {
		return false
	}

	ch := strings.TrimSpace(meta.ConvName)
	if ch == "" {
		ch = "单聊"
	}
	sender := strings.TrimSpace(meta.Sender)
	if sender == "" {
		sender = "同事"
	}
	cleanText := strings.TrimSpace(sources.CleanDingTalkTextLinks(meta.Text))
	if cleanText == "" {
		cleanText = strings.TrimSpace(meta.Text)
	}
	displayText := sources.CleanLinkedDisplayText(cleanText)
	if displayText == "" {
		displayText = "[图片/附件消息]"
	}
	snippet := clipLinkedSnippet(displayText, 120)
	var detailBuf strings.Builder
	if q := sources.CleanLinkedDisplayText(strings.TrimSpace(meta.QuotedText)); q != "" {
		fmt.Fprintf(&detailBuf, "引用：%s\n\n", clipLinkedSnippet(q, 240))
	}
	detailBuf.WriteString(displayText)
	// Attach up to 3 topic-related neighboring context messages (filtering out unrelated side-threads in group chats).
	selectedCtxMsgs := sources.SelectRelatedNeighborContextMsgs(meta, ctxMsgs, 3)
	if len(selectedCtxMsgs) > 0 {
		var ctxLines []string
		for _, cm := range selectedCtxMsgs {
			ct := sources.CleanLinkedDisplayText(sources.CleanDingTalkTextLinks(cm.Text))
			if ct == "" {
				continue
			}
			cs := strings.TrimSpace(cm.Sender)
			if cs == "" {
				cs = "同事"
			}
			ctxLines = append(ctxLines, fmt.Sprintf("- %s：%s", cs, clipLinkedSnippet(ct, 220)))
		}
		if len(ctxLines) > 0 {
			detailBuf.WriteString("\n\n【相邻上下文】\n")
			detailBuf.WriteString(strings.Join(ctxLines, "\n"))
		}
	}
	detail := detailBuf.String()

	// Collect media refs from the triggering message, quoted text, AND selected neighboring context messages
	// so images embedded in【相邻上下文】(e.g. colleague screenshots right next to the matched line) preview cleanly.
	var mediaItems []dingTalkMediaDownloadItem
	seenMediaCanon := map[string]bool{}
	addMediaRefs := func(rawTxt, cid, ownerMsgID string) {
		for _, ref := range sources.ExtractDingTalkMediaRefs(rawTxt) {
			if len(mediaItems) >= 8 {
				return
			}
			canon := sources.CanonicalDingTalkMediaKey(ref.ResourceID)
			if canon == "" {
				canon = strings.TrimSpace(ref.ResourceID)
			}
			if canon == "" || seenMediaCanon[canon] {
				continue
			}
			seenMediaCanon[canon] = true
			mediaItems = append(mediaItems, dingTalkMediaDownloadItem{
				Ref:   ref,
				CID:   firstNonEmpty(cid, meta.CID),
				MsgID: firstNonEmpty(ownerMsgID, resolveMediaOwnerMsgID(ref.ResourceID, meta, ctxMsgs)),
			})
		}
	}
	addMediaRefs(meta.Text, meta.CID, meta.MsgID)
	if strings.TrimSpace(meta.QuotedText) != "" {
		addMediaRefs(meta.QuotedText, meta.CID, "")
	}
	for _, cm := range selectedCtxMsgs {
		addMediaRefs(cm.Text, cm.CID, cm.MsgID)
	}
	stubs := buildPendingMediaStubs(mediaItems)
	msgKey := strings.TrimSpace(meta.MsgID)
	if msgKey == "" {
		msgKey = fmt.Sprintf("ts_%d_%s", eventTime.Unix(), clipLinkedSnippet(cleanText, 24))
	}
	sourceRef := strings.TrimSpace(meta.CID) + ":" + msgKey
	now := time.Now().UTC()

	changedAny := false
	absorbedByIssueKey := false
	for _, m := range matches {
		lc := domain.LinkedContext{
			Kind:       "dingtalk",
			State:      m.State,
			MatchType:  m.MatchType,
			Confidence: m.Confidence,
			Reason:     m.Reason,
			Title:      fmt.Sprintf("%s · %s", ch, sender),
			Summary:    snippet,
			Detail:     detail,
			Author:     sender,
			Channel:    ch,
			SourceRef:  sourceRef,
			CID:        strings.TrimSpace(meta.CID),
			MsgID:      strings.TrimSpace(meta.MsgID),
			Media:      stubs,
			OccurredAt: eventTime.Local().Format("01-02 15:04"),
			LinkedAt:   now,
			UpdatedAt:  now,
		}
		var updatedTask *domain.Task
		didMutate := false
		updatedTask, err = w.sched.store.UpdateTask(ctx, m.TaskID, func(cur *domain.Task) (bool, error) {
			added, upd := sources.UpsertLinkedContext(cur, lc)
			if !added && !upd {
				return false, nil
			}
			didMutate = true
			if m.State == "confirmed" {
				if len(stubs) > 0 {
					cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, stubs)
				}
				msg := fmt.Sprintf("钉钉关联新内容（%s · %s）：%s", ch, sender, clipLinkedSnippet(displayText, 85))
				cur.SourceChanged = true
				cur.SourceUpdateMsg = msg
				sources.AppendSourceNoticeEvent(cur, "linked_context", cur.SourceStatus, sender, msg, false)
			}
			return true, nil
		})
		if err == nil && didMutate && updatedTask != nil {
			changedAny = true
			if m.State == "confirmed" && len(mediaItems) > 0 {
				w.prefetchDingTalkMediaAsync(cfg, *updatedTask, mediaItems)
			}
			if m.State == "confirmed" && m.MatchType == "issue_key" && noSameCIDOpenTasks {
				absorbedByIssueKey = true
			}
			w.appendLog(domain.DingTalkIntakeLog{
				Time:    time.Now().Local().Format("15:04"),
				Channel: ch,
				Sender:  sender,
				Action:  map[string]string{"confirmed": "link_auto", "suggested": "link_suggest"}[m.State],
				Summary: fmt.Sprintf("关联至「%s」（%s）：%s", m.TaskTitle, m.Reason, snippet),
				Engine:  "跨源关联引擎",
			})
		}
	}
	if changedAny {
		w.sched.emit("state:changed", nil)
	}
	return absorbedByIssueKey
}

// refreshLinkedYunxiaoComments polls comments for confirmed Yunxiao LinkedContexts attached to
// non-Yunxiao open tasks (e.g. DingTalk or local tasks that bound a Yunxiao work item).
func (s *Scheduler) refreshLinkedYunxiaoComments(ctx context.Context, cfg domain.AppSettings) {
	if s == nil || s.store == nil || s.syncer == nil {
		return
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	orgID := s.syncer.ResolveYunxiaoOrgID(ctx, cfg)
	type linkTarget struct {
		taskID     string
		taskTitle  string
		taskStatus domain.TaskStatus
		lc         domain.LinkedContext
	}
	var targets []linkTarget
	for _, t := range tasks {
		if t.Status == domain.StatusDone || t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
			continue
		}
		for _, lc := range t.LinkedContexts {
			if lc.Kind != "yunxiao" || lc.State != "confirmed" {
				continue
			}
			if strings.TrimSpace(lc.ExternalID) == "" && strings.TrimSpace(lc.SourceRef) == "" {
				continue
			}
			targets = append(targets, linkTarget{
				taskID:     t.ID,
				taskTitle:  t.Title,
				taskStatus: t.Status,
				lc:         lc,
			})
		}
	}
	if len(targets) == 0 {
		return
	}
	if len(targets) > 8 {
		targets = targets[:8]
	}

	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for _, tg := range targets {
		wg.Add(1)
		sem <- struct{}{}
		go func(tg linkTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			cCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			proxy := domain.Task{
				ID:          tg.lc.ID,
				Source:      domain.SourceYunxiao,
				SourceOrgID: orgID,
				ExternalID:  tg.lc.ExternalID,
				SourceLabel: tg.lc.SourceRef,
			}
			if proxy.ExternalID == "" {
				if fetched, ok := s.syncer.FetchRemoteYunxiaoWorkItem(cCtx, cfg, tg.lc.SourceRef); ok && fetched.ExternalID != "" {
					proxy.ExternalID = fetched.ExternalID
				}
			}
			if proxy.ExternalID == "" || proxy.SourceOrgID == "" {
				cancel()
				return
			}
			comments, cErr := s.syncer.FetchRemoteComments(cCtx, cfg, proxy)
			cancel()
			if cErr != nil || len(comments) == 0 {
				return
			}
			latest := comments[0]
			latestKey := strings.TrimSpace(latest.ID)
			if latestKey == "" {
				latestKey = latest.CreatedAt + "|" + clipLinkedSnippet(latest.Content, 40)
			}
			if latestKey == tg.lc.LastCommentID && len(comments) == tg.lc.CommentCount {
				return
			}
			isInitialSeed := tg.lc.LastCommentID == "" && tg.lc.CommentCount == 0
			var b strings.Builder
			if strings.TrimSpace(tg.lc.Detail) != "" {
				b.WriteString(strings.TrimSpace(tg.lc.Detail))
			}
			if !isInitialSeed && strings.TrimSpace(latest.Content) != "" {
				if b.Len() > 0 {
					b.WriteString("\n\n")
				}
				fmt.Fprintf(&b, "【云效最新评论 · %s %s】\n%s", latest.Author, latest.CreatedAt, strings.TrimSpace(latest.Content))
			}
			updatedDetail := b.String()
			if r := []rune(updatedDetail); len(r) > 2200 {
				updatedDetail = string(r[len(r)-2200:])
			}
			_, uErr := s.store.UpdateTask(ctx, tg.taskID, func(cur *domain.Task) (bool, error) {
				changed := false
				for i := range cur.LinkedContexts {
					if cur.LinkedContexts[i].ID != tg.lc.ID {
						continue
					}
					cur.LinkedContexts[i].ExternalID = proxy.ExternalID
					cur.LinkedContexts[i].CommentCount = len(comments)
					cur.LinkedContexts[i].LastCommentID = latestKey
					if !isInitialSeed {
						cur.LinkedContexts[i].Summary = fmt.Sprintf("%s：%s", latest.Author, clipLinkedSnippet(latest.Content, 100))
						cur.LinkedContexts[i].Detail = updatedDetail
						cur.LinkedContexts[i].UpdatedAt = time.Now().UTC()
						cur.LinkedContexts[i].FedToAgentAt = nil
						if !latest.IsMine && (cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusPaused || cur.Status == domain.StatusReview || cur.Status == domain.StatusQueued) {
							cur.SourceChanged = true
							cur.SourceUpdateMsg = fmt.Sprintf("关联云效单 %s 有新评论（%s）：%s", tg.lc.SourceRef, latest.Author, clipLinkedSnippet(latest.Content, 80))
							sources.AppendSourceNoticeEvent(cur, "linked_context", cur.LinkedContexts[i].RemoteStatus, latest.Author, cur.SourceUpdateMsg, false)
						}
					}
					changed = true
					break
				}
				return changed, nil
			})
			if uErr == nil && !isInitialSeed {
				s.emit("state:changed", nil)
			}
		}(tg)
	}
	wg.Wait()
}

// SearchLinkableContexts searches local synced tasks + live Yunxiao work items + recent DingTalk
// messages/conversations so the user can manually bind relevant context into any task.
func (s *Scheduler) SearchLinkableContexts(ctx context.Context, taskID, query, kind string) ([]domain.LinkedContext, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("store unavailable")
	}
	q := strings.TrimSpace(query)
	qLow := strings.ToLower(q)
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		kind = "all"
	}
	wantYX := kind == "all" || kind == "yunxiao"
	wantDT := kind == "all" || kind == "dingtalk"

	allTasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return nil, err
	}
	var currentTask *domain.Task
	for i := range allTasks {
		if allTasks[i].ID == strings.TrimSpace(taskID) {
			cp := allTasks[i]
			currentTask = &cp
			break
		}
	}

	alreadyConfirmed := map[string]bool{}
	if currentTask != nil {
		for _, lc := range currentTask.LinkedContexts {
			if lc.State == "confirmed" {
				if lc.SourceRef != "" {
					alreadyConfirmed[lc.Kind+":"+strings.ToUpper(strings.TrimSpace(lc.SourceRef))] = true
				}
				if lc.ExternalID != "" {
					alreadyConfirmed[lc.Kind+":"+strings.ToUpper(strings.TrimSpace(lc.ExternalID))] = true
				}
			}
		}
	}

	var results []domain.LinkedContext
	seen := map[string]bool{}
	addRes := func(lc domain.LinkedContext) {
		k1 := lc.Kind + ":" + strings.ToUpper(strings.TrimSpace(lc.SourceRef))
		k2 := lc.Kind + ":" + strings.ToUpper(strings.TrimSpace(lc.ExternalID))
		if (lc.SourceRef != "" && (seen[k1] || alreadyConfirmed[k1])) ||
			(lc.ExternalID != "" && (seen[k2] || alreadyConfirmed[k2])) {
			return
		}
		if lc.SourceRef != "" {
			seen[k1] = true
		}
		if lc.ExternalID != "" {
			seen[k2] = true
		}
		results = append(results, lc)
	}

	// 1. Fast local scan across synced Yunxiao & DingTalk tasks
	for _, t := range allTasks {
		if t.ID == strings.TrimSpace(taskID) {
			continue
		}
		hay := strings.ToLower(strings.Join([]string{
			t.SourceLabel, t.Title, t.Description, t.SourceChannel, t.SourceProject, t.SourceRequester, t.SourceAssignee, t.LatestProgress,
		}, "\n"))
		if qLow != "" && !strings.Contains(hay, qLow) {
			continue
		}
		if wantYX && t.Source == domain.SourceYunxiao {
			serial := ""
			if keys := sources.ExtractIssueKeys(t.SourceLabel + "\n" + t.Title); len(keys) > 0 {
				serial = keys[0]
			} else {
				serial = t.ExternalID
			}
			addRes(domain.LinkedContext{
				ID:           sources.StableLinkedContextID("yunxiao", serial),
				Kind:         "yunxiao",
				State:        "confirmed",
				MatchType:    "manual",
				Title:        t.Title,
				Summary:      clipLinkedSnippet(t.Description, 120),
				Detail:       clipLinkedSnippet(t.Description, 1600),
				Author:       firstNonEmpty(t.SourceAssignee, t.SourceRequester),
				Channel:      t.SourceProject,
				SourceRef:    serial,
				ExternalID:   t.ExternalID,
				RemoteURL:    t.SourceURL,
				RemoteStatus: t.SourceStatus,
				OccurredAt:   t.SourceCreatedAt,
			})
		}
		if wantDT && t.Source == domain.SourceDingTalkDida {
			cid, msgID := sources.ExtractDingTalkAnchor(t)
			ref := firstNonEmpty(t.DingTalkAnchor, cid+":"+msgID, t.ID)
			ch := firstNonEmpty(t.SourceChannel, "钉钉")
			addRes(domain.LinkedContext{
				ID:         sources.StableLinkedContextID("dingtalk", ref),
				Kind:       "dingtalk",
				State:      "confirmed",
				MatchType:  "manual",
				Title:      t.Title,
				Summary:    clipLinkedSnippet(firstNonEmpty(t.LatestProgress, t.Description), 120),
				Detail:     clipLinkedSnippet(t.Description, 1600),
				Author:     t.SourceRequester,
				Channel:    ch,
				SourceRef:  ref,
				CID:        cid,
				MsgID:      msgID,
				OccurredAt: t.SourceCreatedAt,
			})
		}
		if len(results) >= 16 {
			break
		}
	}

	cfg, cfgErr := s.store.LoadSettings(ctx)
	// 2. Live remote Yunxiao query (covers work items not assigned to self, e.g. colleague/PM items)
	if wantYX && q != "" && cfgErr == nil && s.syncer != nil && sources.IsSourceConfigured(cfg, "yunxiao") {
		for _, r := range s.syncer.SearchRemoteYunxiaoWorkItems(ctx, cfg, q) {
			addRes(r)
			if len(results) >= 24 {
				break
			}
		}
	}

	// 3. Recent DingTalk intake logs / known conversations when searching DingTalk
	if wantDT && s.dtWorker != nil {
		s.dtWorker.mu.Lock()
		recentLogs := append([]domain.DingTalkIntakeLog(nil), s.dtWorker.logs...)
		s.dtWorker.mu.Unlock()
		for _, lg := range recentLogs {
			hay := strings.ToLower(lg.Channel + " " + lg.Sender + " " + lg.Summary)
			if qLow != "" && !strings.Contains(hay, qLow) {
				continue
			}
			if strings.TrimSpace(lg.Summary) == "" || lg.Action == "skip" || lg.Action == "sync_warn" {
				continue
			}
			ref := fmt.Sprintf("dtlog:%s:%s:%s", lg.Time, lg.Channel, clipLinkedSnippet(lg.Summary, 24))
			addRes(domain.LinkedContext{
				ID:         sources.StableLinkedContextID("dingtalk", ref),
				Kind:       "dingtalk",
				State:      "confirmed",
				MatchType:  "manual",
				Title:      fmt.Sprintf("%s · %s", firstNonEmpty(lg.Channel, "钉钉"), firstNonEmpty(lg.Sender, "同事")),
				Summary:    clipLinkedSnippet(lg.Summary, 120),
				Detail:     lg.Summary,
				Author:     lg.Sender,
				Channel:    lg.Channel,
				SourceRef:  ref,
				OccurredAt: lg.Time,
			})
			if len(results) >= 28 {
				break
			}
		}
	}

	return results, nil
}

// LinkContextToTask manually binds a Yunxiao work item or DingTalk message/note to a task.
func (s *Scheduler) LinkContextToTask(ctx context.Context, taskID string, lc domain.LinkedContext) (*domain.Task, domain.LinkedContext, error) {
	if s == nil || s.store == nil {
		return nil, domain.LinkedContext{}, errors.New("store unavailable")
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, domain.LinkedContext{}, errors.New("任务 ID 不能为空")
	}
	if strings.TrimSpace(lc.SourceRef) == "" && strings.TrimSpace(lc.ExternalID) == "" && strings.TrimSpace(lc.Title) == "" && strings.TrimSpace(lc.Summary) == "" {
		return nil, domain.LinkedContext{}, errors.New("关联内容不能为空")
	}
	lc.Kind = strings.ToLower(strings.TrimSpace(lc.Kind))
	if lc.Kind == "" {
		lc.Kind = "yunxiao"
	}
	lc.State = "confirmed"
	lc.MatchType = "manual"
	lc.Confidence = 1.0
	if lc.Reason == "" {
		lc.Reason = "手动关联"
	}
	now := time.Now().UTC()
	lc.LinkedAt = now
	lc.UpdatedAt = now

	// Hydrate full Yunxiao work item details + recent comments when binding by serial/ID
	if lc.Kind == "yunxiao" && s.syncer != nil {
		if cfg, err := s.store.LoadSettings(ctx); err == nil && sources.IsSourceConfigured(cfg, "yunxiao") {
			lookup := firstNonEmpty(lc.SourceRef, lc.ExternalID)
			if lookup != "" && (lc.Detail == "" || lc.ExternalID == "" || lc.RemoteStatus == "") {
				if remote, ok := s.syncer.FetchRemoteYunxiaoWorkItem(ctx, cfg, lookup); ok {
					if lc.Title == "" {
						lc.Title = remote.Title
					}
					if lc.Summary == "" {
						lc.Summary = remote.Summary
					}
					if len(remote.Detail) > len(lc.Detail) {
						lc.Detail = remote.Detail
					}
					if lc.ExternalID == "" {
						lc.ExternalID = remote.ExternalID
					}
					if lc.SourceRef == "" {
						lc.SourceRef = remote.SourceRef
					}
					if lc.RemoteURL == "" {
						lc.RemoteURL = remote.RemoteURL
					}
					if remote.RemoteStatus != "" {
						lc.RemoteStatus = remote.RemoteStatus
					}
					if lc.Author == "" {
						lc.Author = remote.Author
					}
					if lc.Channel == "" {
						lc.Channel = remote.Channel
					}
				}
			}
			// Also pull latest 3 comments for immediate rich context
			resolvedOrgID := s.syncer.ResolveYunxiaoOrgID(ctx, cfg)
			if lc.ExternalID != "" && resolvedOrgID != "" {
				cCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				cmts, cErr := s.syncer.FetchRemoteComments(cCtx, cfg, domain.Task{
					ID:          lc.ID,
					Source:      domain.SourceYunxiao,
					SourceOrgID: resolvedOrgID,
					ExternalID:  lc.ExternalID,
					SourceLabel: lc.SourceRef,
				})
				cancel()
				if cErr == nil && len(cmts) > 0 {
					lc.CommentCount = len(cmts)
					lc.LastCommentID = firstNonEmpty(cmts[0].ID, cmts[0].CreatedAt+"|"+clipLinkedSnippet(cmts[0].Content, 40))
					var cb strings.Builder
					if strings.TrimSpace(lc.Detail) != "" {
						cb.WriteString(strings.TrimSpace(lc.Detail))
						cb.WriteString("\n\n")
					}
					cb.WriteString("【最近评论】")
					maxC := len(cmts)
					if maxC > 3 {
						maxC = 3
					}
					for i := 0; i < maxC; i++ {
						fmt.Fprintf(&cb, "\n- %s (%s): %s", cmts[i].Author, cmts[i].CreatedAt, clipLinkedSnippet(cmts[i].Content, 240))
					}
					lc.Detail = cb.String()
				}
			}
		}
	}

	if strings.TrimSpace(lc.ID) == "" {
		lc.ID = sources.StableLinkedContextID(lc.Kind, firstNonEmpty(lc.SourceRef, lc.ExternalID, lc.CID+":"+lc.MsgID, lc.Title))
	}

	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		sources.UpsertLinkedContext(cur, lc)
		if len(lc.Media) > 0 {
			cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, lc.Media)
		}
		return true, nil
	})
	if err != nil {
		return nil, domain.LinkedContext{}, err
	}
	if updated == nil {
		return nil, domain.LinkedContext{}, errors.New("任务不存在")
	}
	s.emit("state:changed", nil)
	return updated, lc, nil
}

// ResolveLinkedContext confirms a suggested link, dismisses a false-positive suggestion, or unlinks a confirmed item.
func (s *Scheduler) ResolveLinkedContext(ctx context.Context, taskID, contextID, action string) (*domain.Task, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("store unavailable")
	}
	taskID = strings.TrimSpace(taskID)
	contextID = strings.TrimSpace(contextID)
	action = strings.ToLower(strings.TrimSpace(action))
	if taskID == "" || contextID == "" {
		return nil, errors.New("参数不能为空")
	}
	var confirmedItem *domain.LinkedContext
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		idx := -1
		for i := range cur.LinkedContexts {
			if cur.LinkedContexts[i].ID == contextID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return false, errors.New("关联上下文不存在")
		}
		now := time.Now().UTC()
		switch action {
		case "confirm":
			cur.LinkedContexts[idx].State = "confirmed"
			cur.LinkedContexts[idx].UpdatedAt = now
			cp := cur.LinkedContexts[idx]
			confirmedItem = &cp
			if len(cp.Media) > 0 {
				cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, cp.Media)
			}
			return true, nil
		case "dismiss", "unlink":
			// Keep a compact dismissed tombstone so auto-correlation won't immediately re-suggest the same item.
			cur.LinkedContexts[idx].State = "dismissed"
			cur.LinkedContexts[idx].Detail = ""
			cur.LinkedContexts[idx].Media = nil
			cur.LinkedContexts[idx].UpdatedAt = now
			return true, nil
		default:
			return false, fmt.Errorf("不支持的操作: %s", action)
		}
	})
	if err != nil {
		return nil, err
	}
	// If user confirmed a suggested DingTalk item with media, download media in background;
	// if Yunxiao, hydrate comments asynchronously.
	if confirmedItem != nil && updated != nil {
		if confirmedItem.Kind == "yunxiao" && s.syncer != nil {
			taskCopy := *updated
			lcCopy := *confirmedItem
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_, _, _ = s.LinkContextToTask(bgCtx, taskCopy.ID, lcCopy)
			}()
		} else if confirmedItem.Kind == "dingtalk" && len(confirmedItem.Media) > 0 && s.dtWorker != nil {
			if cfg, cErr := s.store.LoadSettings(ctx); cErr == nil {
				var dlItems []dingTalkMediaDownloadItem
				for _, sm := range confirmedItem.Media {
					if strings.TrimSpace(sm.LocalPath) != "" || strings.TrimSpace(sm.RemoteID) == "" {
						continue
					}
					idType := "mediaId"
					if strings.Contains(sm.RemoteURL, "fileId:") {
						idType = "fileId"
					}
					dlItems = append(dlItems, dingTalkMediaDownloadItem{
						Ref: sources.DingTalkMediaRef{
							Kind:       sm.Kind,
							IDType:     idType,
							ResourceID: sm.RemoteID,
							Label:      sm.Name,
						},
						CID:   firstNonEmpty(sm.RemoteCID, confirmedItem.CID),
						MsgID: firstNonEmpty(sm.RemoteMsgID, confirmedItem.MsgID),
					})
				}
				if len(dlItems) > 0 {
					s.dtWorker.prefetchDingTalkMediaAsync(cfg, *updated, dlItems)
				}
			}
		}
	}
	s.emit("state:changed", nil)
	return updated, nil
}

// LinkedContextMediaPreview is a ready-to-render attachment/image preview returned by GetLinkedContextDetail.
type LinkedContextMediaPreview struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"` // image | file
	MimeType  string `json:"mimeType,omitempty"`
	LocalPath string `json:"localPath,omitempty"`
	DataURL   string `json:"dataUrl,omitempty"`
	Error     string `json:"error,omitempty"`
}

// GetLinkedContextDetail hydrates full content, neighboring context, and on-demand media previews
// (including downloading DingTalk images even before a suggested link is confirmed) so the user
// can inspect full details before deciding whether to confirm or dismiss.
func (s *Scheduler) GetLinkedContextDetail(ctx context.Context, taskID, contextID string) (domain.LinkedContext, []LinkedContextMediaPreview, error) {
	if s == nil || s.store == nil {
		return domain.LinkedContext{}, nil, errors.New("store unavailable")
	}
	taskID = strings.TrimSpace(taskID)
	contextID = strings.TrimSpace(contextID)
	if taskID == "" || contextID == "" {
		return domain.LinkedContext{}, nil, errors.New("参数无效")
	}
	task, err := s.store.GetTask(ctx, taskID)
	if err != nil || task == nil {
		return domain.LinkedContext{}, nil, errors.New("任务不存在")
	}
	lcIdx := -1
	for i, item := range task.LinkedContexts {
		if item.ID == contextID {
			lcIdx = i
			break
		}
	}
	if lcIdx < 0 {
		return domain.LinkedContext{}, nil, errors.New("未找到该关联记录")
	}
	lc := task.LinkedContexts[lcIdx]
	rawSummary := lc.Summary
	rawDetail := lc.Detail

	cfg, _ := s.store.LoadSettings(ctx)
	changed := false

	// 1. Clean legacy dws hints / raw mediaId placeholders for crisp display
	if cleaned := sources.CleanLinkedDisplayText(lc.Summary); cleaned != "" && cleaned != lc.Summary {
		lc.Summary = clipLinkedSnippet(cleaned, 140)
		changed = true
	}
	if cleaned := sources.CleanLinkedDisplayText(lc.Detail); cleaned != "" && cleaned != lc.Detail {
		lc.Detail = cleaned
		changed = true
	}

	var previews []LinkedContextMediaPreview
	if lc.Kind == "dingtalk" {
		// Recover CID / MsgID from legacy SourceRef ("cid:msgId") if missing on the struct
		effCID := strings.TrimSpace(lc.CID)
		effMsgID := strings.TrimSpace(lc.MsgID)
		if (effCID == "" || effMsgID == "") && strings.Contains(lc.SourceRef, ":") && !strings.HasPrefix(lc.SourceRef, "dtlog:") {
			ref := strings.TrimPrefix(strings.TrimSpace(lc.SourceRef), "dingtalk:")
			if idx := strings.IndexByte(ref, ':'); idx > 0 {
				if effCID == "" {
					effCID = strings.TrimSpace(ref[:idx])
				}
				if effMsgID == "" {
					rest := strings.TrimSpace(ref[idx+1:])
					if !strings.HasPrefix(rest, "ts_") {
						effMsgID = rest
					}
				}
			}
		}

		// Collect media stubs from lc.Media AND any raw mediaId/fileId embedded in legacy Summary/Detail
		mediaList := append([]domain.SourceMedia(nil), lc.Media...)
		seenRes := make(map[string]bool, len(mediaList))
		for _, sm := range mediaList {
			if rid := strings.TrimSpace(sm.RemoteID); rid != "" {
				seenRes[rid] = true
			}
		}
		for _, ref := range sources.ExtractDingTalkMediaRefs(rawDetail + "\n" + rawSummary) {
			rid := strings.TrimSpace(ref.ResourceID)
			if rid == "" || seenRes[rid] {
				continue
			}
			seenRes[rid] = true
			idType := ref.IDType
			if idType == "" {
				idType = "mediaId"
			}
			mediaList = append(mediaList, domain.SourceMedia{
				ID:          fmt.Sprintf("lc_m_%s", sources.StableLinkedContextID(idType, rid)),
				Name:        firstNonEmpty(ref.Label, "钉钉图片"),
				Kind:        firstNonEmpty(ref.Kind, "image"),
				RemoteID:    rid,
				RemoteURL:   fmt.Sprintf("dingtalk-media://%s:%s", idType, rid),
				RemoteCID:   effCID,
				RemoteMsgID: effMsgID,
			})
		}

		// Legacy backfill: if detail/summary mentions cleaned placeholders like "[图片]" / "[文件]"
		// (e.g. from【相邻上下文】whose media refs weren't captured at link time), fetch recent messages
		// from the same conversation on demand and recover the matching message's media refs.
		combinedDisplay := lc.Detail + "\n" + lc.Summary
		hasPlaceholderMedia := strings.Contains(combinedDisplay, "[图片]") ||
			strings.Contains(combinedDisplay, "[文件]") ||
			strings.Contains(combinedDisplay, "[视频]") ||
			strings.Contains(combinedDisplay, "[附件]")
		if len(mediaList) == 0 && hasPlaceholderMedia && effCID != "" {
			if liveMsgs, fErr := sources.FetchDingTalkContextMessagesErr(ctx, cfg, effCID, lc.Channel, 30, time.Time{}); fErr == nil && len(liveMsgs) > 0 {
				// If we find the exact triggering message in liveMsgs, re-run SelectRelatedNeighborContextMsgs
				// to both recover missing neighbor media AND purge any legacy unrelated side-thread lines!
				var matchedOrigin *sources.DingTalkEventMeta
				if effMsgID != "" {
					for i := range liveMsgs {
						if strings.EqualFold(strings.TrimSpace(liveMsgs[i].MsgID), effMsgID) {
							cp := liveMsgs[i]
							if cp.ConvName == "" {
								cp.ConvName = lc.Channel
							}
							matchedOrigin = &cp
							break
						}
					}
				}
				var candidateMsgs []sources.DingTalkEventMeta
				if matchedOrigin != nil {
					relNeighbors := sources.SelectRelatedNeighborContextMsgs(*matchedOrigin, liveMsgs, 3)
					candidateMsgs = append(candidateMsgs, *matchedOrigin)
					candidateMsgs = append(candidateMsgs, relNeighbors...)
					// Rebuild clean detail without unrelated side-thread chatter
					mainDisp := sources.CleanLinkedDisplayText(sources.CleanDingTalkTextLinks(matchedOrigin.Text))
					if mainDisp != "" {
						var rebuilt strings.Builder
						rebuilt.WriteString(mainDisp)
						var nbLines []string
						for _, nb := range relNeighbors {
							ct := sources.CleanLinkedDisplayText(sources.CleanDingTalkTextLinks(nb.Text))
							if ct == "" {
								continue
							}
							nbLines = append(nbLines, fmt.Sprintf("- %s：%s", firstNonEmpty(strings.TrimSpace(nb.Sender), "同事"), clipLinkedSnippet(ct, 220)))
						}
						if len(nbLines) > 0 {
							rebuilt.WriteString("\n\n【相邻上下文】\n")
							rebuilt.WriteString(strings.Join(nbLines, "\n"))
						}
						if rebuilt.String() != lc.Detail {
							lc.Detail = rebuilt.String()
							changed = true
						}
					}
				} else {
					// Fallback text-fragment matching when the original message scrolled past the latest 30 messages
					var detailFragments []string
					pureMediaSenders := map[string]bool{}
					for _, ln := range strings.Split(strings.ReplaceAll(lc.Detail, "\r\n", "\n"), "\n") {
						ln = strings.TrimSpace(ln)
						if ln == "" || ln == "【相邻上下文】" {
							continue
						}
						ln = strings.TrimPrefix(ln, "- ")
						lineSender := ""
						if colonIdx := strings.Index(ln, "："); colonIdx > 0 && colonIdx <= 36 {
							lineSender = strings.TrimSpace(ln[:colonIdx])
							ln = strings.TrimSpace(ln[colonIdx+len("："):])
						}
						stripped := strings.TrimSpace(strings.NewReplacer("[图片]", "", "[文件]", "", "[视频]", "", "[语音]", "", "[附件]", "").Replace(ln))
						if len([]rune(stripped)) >= 4 {
							detailFragments = append(detailFragments, stripped)
						} else if lineSender != "" && (strings.Contains(ln, "[图片]") || strings.Contains(ln, "[文件]") || strings.Contains(ln, "[视频]") || strings.Contains(ln, "[附件]")) {
							pureMediaSenders[lineSender] = true
						}
					}
					for _, cm := range liveMsgs {
						cmClean := sources.CleanLinkedDisplayText(sources.CleanDingTalkTextLinks(cm.Text))
						cmStripped := strings.TrimSpace(strings.NewReplacer("[图片]", "", "[文件]", "", "[视频]", "", "[语音]", "", "[附件]", "").Replace(cmClean))
						hit := false
						if cmStripped == "" {
							if pureMediaSenders[strings.TrimSpace(cm.Sender)] {
								hit = true
								if !lc.LinkedAt.IsZero() {
									if cmTS, ok := sources.ParseDingTalkTime(cm.CreatedAt); ok {
										diff := lc.LinkedAt.Sub(cmTS)
										if diff < -5*time.Minute || diff > 20*time.Minute {
											hit = false
										}
									}
								}
							}
						} else {
							for _, frag := range detailFragments {
								if strings.Contains(cmStripped, frag) || strings.Contains(frag, cmStripped) {
									hit = true
									break
								}
							}
						}
						if hit {
							candidateMsgs = append(candidateMsgs, cm)
						}
					}
				}
				for _, cm := range candidateMsgs {
					for _, ref := range sources.ExtractDingTalkMediaRefs(cm.Text) {
						rid := strings.TrimSpace(ref.ResourceID)
						if rid == "" || seenRes[rid] {
							continue
						}
						seenRes[rid] = true
						idType := ref.IDType
						if idType == "" {
							idType = "mediaId"
						}
						mediaList = append(mediaList, domain.SourceMedia{
							ID:          fmt.Sprintf("lc_m_%s", sources.StableLinkedContextID(idType, rid)),
							Name:        firstNonEmpty(ref.Label, "钉钉图片"),
							Kind:        firstNonEmpty(ref.Kind, "image"),
							RemoteID:    rid,
							RemoteURL:   fmt.Sprintf("dingtalk-media://%s:%s", idType, rid),
							RemoteCID:   firstNonEmpty(cm.CID, effCID),
							RemoteMsgID: firstNonEmpty(cm.MsgID, effMsgID),
						})
						changed = true
					}
				}
			}
		}

		const maxInspectMedia = 8
		processCount := len(mediaList)
		if processCount > maxInspectMedia {
			processCount = maxInspectMedia
		}

		mediaDir := ""
		if s.workspace != nil {
			mediaDir = s.workspace.SourceMediaDir(taskID)
		}

		// Download missing media concurrently (up to 3 workers) while preserving order.
		// Verify existing LocalPath with os.Stat so synced paths from another machine trigger local re-download.
		type dlSlot struct {
			errMsg  string
			mutated bool
		}
		slots := make([]dlSlot, processCount)
		if mediaDir != "" && processCount > 0 {
			var wg sync.WaitGroup
			sem := make(chan struct{}, 3)
			for i := 0; i < processCount; i++ {
				sm := &mediaList[i]
				if lp := strings.TrimSpace(sm.LocalPath); lp != "" {
					if info, sErr := os.Stat(lp); sErr != nil || info.IsDir() || info.Size() == 0 {
						sm.LocalPath = ""
					}
				}
				if strings.TrimSpace(sm.LocalPath) != "" || strings.TrimSpace(sm.RemoteID) == "" {
					continue
				}
				wg.Add(1)
				sem <- struct{}{}
				go func(idx int, item *domain.SourceMedia) {
					defer wg.Done()
					defer func() { <-sem }()
					idType := "mediaId"
					if strings.Contains(item.RemoteURL, "fileId:") {
						idType = "fileId"
					}
					dlCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
					dlPath, dlName, dlSize, dlMime, dErr := sources.DownloadDingTalkMediaResourceWithMsg(
						dlCtx, cfg, *task, item.RemoteID, idType, firstNonEmpty(item.RemoteCID, effCID), firstNonEmpty(item.RemoteMsgID, effMsgID), mediaDir,
					)
					cancel()
					if dErr == nil && strings.TrimSpace(dlPath) != "" {
						item.LocalPath = dlPath
						if strings.TrimSpace(dlName) != "" {
							item.Name = dlName
						}
						if dlSize > 0 {
							item.SizeBytes = dlSize
						}
						if strings.TrimSpace(dlMime) != "" {
							item.MimeType = dlMime
							if strings.HasPrefix(strings.ToLower(dlMime), "image/") {
								item.Kind = "image"
							}
						}
						slots[idx].mutated = true
					} else if dErr != nil {
						slots[idx].errMsg = dErr.Error()
					}
				}(i, sm)
			}
			wg.Wait()
		}

		// Encode thumbnails within a safe total payload budget (~1.8MB) so mobile Relay/E2EE frames stay fast & safe.
		const maxTotalDataURLBytes = 1800 * 1024
		totalDataURLBytes := 0
		for i := 0; i < processCount; i++ {
			sm := mediaList[i]
			if slots[i].mutated {
				changed = true
			}
			if slots[i].errMsg != "" {
				previews = append(previews, LinkedContextMediaPreview{
					ID:    sm.ID,
					Name:  firstNonEmpty(sm.Name, "钉钉附件"),
					Kind:  firstNonEmpty(sm.Kind, "image"),
					Error: slots[i].errMsg,
				})
				continue
			}
			lp := strings.TrimSpace(sm.LocalPath)
			prev := LinkedContextMediaPreview{
				ID:        sm.ID,
				Name:      firstNonEmpty(sm.Name, "钉钉附件"),
				Kind:      firstNonEmpty(sm.Kind, "image"),
				MimeType:  sm.MimeType,
				LocalPath: lp,
			}
			if lp != "" && s.workspace != nil && (prev.Kind == "image" || strings.HasPrefix(strings.ToLower(prev.MimeType), "image/")) {
				maxW := 960
				if totalDataURLBytes > maxTotalDataURLBytes/2 {
					maxW = 480
				}
				if totalDataURLBytes < maxTotalDataURLBytes {
					if dataURL, rErr := s.workspace.ReadImageThumbnailFromPath(lp, prev.MimeType, maxW); rErr == nil && dataURL != "" {
						if totalDataURLBytes+len(dataURL) <= maxTotalDataURLBytes || totalDataURLBytes == 0 {
							prev.DataURL = dataURL
							totalDataURLBytes += len(dataURL)
						}
					} else if rErr != nil {
						prev.Error = rErr.Error()
					}
				}
			}
			previews = append(previews, prev)
		}
		if len(mediaList) > 0 {
			lc.Media = mediaList
		}
		if effCID != "" && lc.CID == "" {
			lc.CID = effCID
			changed = true
		}
		if effMsgID != "" && lc.MsgID == "" {
			lc.MsgID = effMsgID
			changed = true
		}
	} else if lc.Kind == "yunxiao" && s.syncer != nil && sources.IsSourceConfigured(cfg, "yunxiao") {
		// On-demand hydrate full Yunxiao description + latest comments for inspection
		lookup := firstNonEmpty(lc.SourceRef, lc.ExternalID)
		if lookup != "" && (strings.TrimSpace(lc.Detail) == "" || lc.ExternalID == "") {
			if remote, ok := s.syncer.FetchRemoteYunxiaoWorkItem(ctx, cfg, lookup); ok {
				if lc.Title == "" {
					lc.Title = remote.Title
				}
				if lc.Summary == "" {
					lc.Summary = remote.Summary
				}
				if len(remote.Detail) > len(lc.Detail) {
					lc.Detail = remote.Detail
				}
				if lc.ExternalID == "" {
					lc.ExternalID = remote.ExternalID
				}
				if lc.RemoteURL == "" {
					lc.RemoteURL = remote.RemoteURL
				}
				if remote.RemoteStatus != "" {
					lc.RemoteStatus = remote.RemoteStatus
				}
				changed = true
			}
		}
		resolvedOrgID := s.syncer.ResolveYunxiaoOrgID(ctx, cfg)
		if lc.ExternalID != "" && resolvedOrgID != "" && !strings.Contains(lc.Detail, "【最近评论】") {
			cCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			cmts, cErr := s.syncer.FetchRemoteComments(cCtx, cfg, domain.Task{
				ID:          lc.ID,
				Source:      domain.SourceYunxiao,
				SourceOrgID: resolvedOrgID,
				ExternalID:  lc.ExternalID,
				SourceLabel: lc.SourceRef,
			})
			cancel()
			if cErr == nil && len(cmts) > 0 {
				lc.CommentCount = len(cmts)
				var cb strings.Builder
				if strings.TrimSpace(lc.Detail) != "" {
					cb.WriteString(strings.TrimSpace(lc.Detail))
					cb.WriteString("\n\n")
				}
				cb.WriteString("【最近评论】")
				maxC := len(cmts)
				if maxC > 5 {
					maxC = 5
				}
				for i := 0; i < maxC; i++ {
					fmt.Fprintf(&cb, "\n- %s (%s): %s", cmts[i].Author, cmts[i].CreatedAt, clipLinkedSnippet(cmts[i].Content, 260))
				}
				lc.Detail = cb.String()
				changed = true
			}
		}
	}

	if changed {
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			for i := range cur.LinkedContexts {
				if cur.LinkedContexts[i].ID == contextID {
					// Never overwrite a tombstone that the user dismissed/unlinked while media was loading.
					if cur.LinkedContexts[i].State == "dismissed" {
						return false, nil
					}
					if lc.Title != "" && cur.LinkedContexts[i].Title == "" {
						cur.LinkedContexts[i].Title = lc.Title
					}
					cur.LinkedContexts[i].Summary = lc.Summary
					cur.LinkedContexts[i].Detail = lc.Detail
					cur.LinkedContexts[i].Media = lc.Media
					if lc.ExternalID != "" && cur.LinkedContexts[i].ExternalID == "" {
						cur.LinkedContexts[i].ExternalID = lc.ExternalID
					}
					if lc.CID != "" && cur.LinkedContexts[i].CID == "" {
						cur.LinkedContexts[i].CID = lc.CID
					}
					if lc.MsgID != "" && cur.LinkedContexts[i].MsgID == "" {
						cur.LinkedContexts[i].MsgID = lc.MsgID
					}
					if lc.RemoteStatus != "" {
						cur.LinkedContexts[i].RemoteStatus = lc.RemoteStatus
					}
					if lc.RemoteURL != "" {
						cur.LinkedContexts[i].RemoteURL = lc.RemoteURL
					}
					if lc.CommentCount > cur.LinkedContexts[i].CommentCount {
						cur.LinkedContexts[i].CommentCount = lc.CommentCount
					}
					if cur.LinkedContexts[i].State == "confirmed" && len(lc.Media) > 0 {
						cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, lc.Media)
					}
					return true, nil
				}
			}
			return false, nil
		})
	}
	return lc, previews, nil
}

// FeedLinkedContextToAgent formats confirmed linked context(s) (plus any active SourceUpdateMsg)
// and delivers them cleanly to the task's agent without interrupting a running turn:
//   - running / needs_me: enqueues as next queued message (EnqueueMessage)
//   - review / paused / queued: sends steer/resume (SendSteer)
//   - inbox / shelved: appends into ExtraNotes so the agent receives it on dispatch
func (s *Scheduler) FeedLinkedContextToAgent(ctx context.Context, taskID, contextID string) (mode string, fedCount int, updated *domain.Task, err error) {
	if s == nil || s.store == nil {
		return "", 0, nil, errors.New("store unavailable")
	}
	taskID = strings.TrimSpace(taskID)
	contextID = strings.TrimSpace(contextID)
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return "", 0, nil, errors.New("任务不存在")
	}

	var picked []domain.LinkedContext
	pickedIDs := map[string]bool{}
	for _, lc := range t.LinkedContexts {
		if lc.State != "confirmed" {
			continue
		}
		if contextID != "" {
			if lc.ID == contextID {
				picked = append(picked, lc)
				pickedIDs[lc.ID] = true
				break
			}
		} else if lc.FedToAgentAt == nil {
			picked = append(picked, lc)
			pickedIDs[lc.ID] = true
		}
	}

	var b strings.Builder
	b.WriteString("【新增关联上下文 · 请结合以下最新信息继续处理】\n")
	for _, lc := range picked {
		kindLbl := "钉钉"
		if lc.Kind == "yunxiao" {
			kindLbl = "云效"
		}
		header := fmt.Sprintf("- [%s]", kindLbl)
		if lc.SourceRef != "" && lc.Kind == "yunxiao" {
			header += " " + lc.SourceRef
		}
		if lc.Channel != "" {
			header += " · " + lc.Channel
		}
		if lc.Author != "" {
			header += " · " + lc.Author
		}
		if lc.OccurredAt != "" {
			header += " (" + lc.OccurredAt + ")"
		}
		if lc.RemoteStatus != "" {
			header += " [状态:" + lc.RemoteStatus + "]"
		}
		b.WriteString(header + "\n")
		if lc.Title != "" && lc.Kind == "yunxiao" {
			b.WriteString("  标题：" + lc.Title + "\n")
		}
		body := strings.TrimSpace(firstNonEmpty(lc.Detail, lc.Summary))
		if body != "" {
			body = agents.ResolveMediaReferencesInText(body, append(append([]domain.SourceMedia(nil), t.SourceMedia...), lc.Media...))
			b.WriteString("  内容：" + body + "\n")
		}
		if lc.RemoteURL != "" {
			b.WriteString("  链接：" + lc.RemoteURL + "\n")
		}
		for _, sm := range lc.Media {
			if strings.TrimSpace(sm.LocalPath) != "" {
				b.WriteString(fmt.Sprintf("  附件：%s（本地路径：%s）\n", sm.Name, sm.LocalPath))
			}
		}
	}

	// If no un-fed linkedContext matched but there is an active SourceUpdateMsg (e.g. native Yunxiao comment),
	// still allow 1-click feeding of the latest source update & recent comments!
	if len(picked) == 0 {
		if contextID != "" {
			return "", 0, nil, errors.New("未找到该关联上下文")
		}
		upd := strings.TrimSpace(t.SourceUpdateMsg)
		if upd == "" {
			return "", 0, nil, errors.New("当前没有待发送给智能体的新关联内容")
		}
		b.WriteString("- [来源更新] " + agents.ResolveMediaReferencesInText(upd, t.SourceMedia) + "\n")
		if len(t.Comments) > 0 {
			c0 := t.Comments[0]
			b.WriteString(fmt.Sprintf("  最新评论（%s %s）：%s\n", c0.Author, c0.CreatedAt, agents.ResolveMediaReferencesInText(strings.TrimSpace(c0.Content), t.SourceMedia)))
		}
		fedCount = 1
	} else {
		fedCount = len(picked)
	}

	payloadText := strings.TrimSpace(b.String())
	now := time.Now().UTC()

	switch t.Status {
	case domain.StatusRunning, domain.StatusNeedsMe:
		if _, err := s.EnqueueMessage(ctx, taskID, payloadText, nil); err != nil {
			return "", 0, nil, err
		}
		mode = "queued"
	case domain.StatusReview, domain.StatusPaused, domain.StatusQueued:
		if err := s.SendSteer(ctx, taskID, payloadText); err != nil {
			return "", 0, nil, err
		}
		mode = "sent"
	default:
		// inbox / shelved / other non-running: append into ExtraNotes for next dispatch
		mode = "saved_to_notes"
	}

	updated, err = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if mode == "saved_to_notes" {
			if strings.TrimSpace(cur.ExtraNotes) != "" {
				cur.ExtraNotes = strings.TrimSpace(cur.ExtraNotes) + "\n\n" + payloadText
			} else {
				cur.ExtraNotes = payloadText
			}
		}
		for i := range cur.LinkedContexts {
			if pickedIDs[cur.LinkedContexts[i].ID] {
				ts := now
				cur.LinkedContexts[i].FedToAgentAt = &ts
			}
		}
		// Clear top highlight banner when all confirmed linked contexts have been fed
		hasUnfed := false
		for _, lc := range cur.LinkedContexts {
			if lc.State == "confirmed" && lc.FedToAgentAt == nil {
				hasUnfed = true
				break
			}
		}
		if !hasUnfed {
			cur.SourceChanged = false
			cur.SourceUpdateMsg = ""
		}
		return true, nil
	})
	if err != nil {
		return mode, fedCount, nil, err
	}
	s.emit("state:changed", nil)
	return mode, fedCount, updated, nil
}
