package scheduler

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

func fileExistsNonEmpty(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Size() > 0
}

func extractPendingSourceMediaFromTaskText(t domain.Task) []domain.SourceMedia {
	var discovered []domain.SourceMedia
	srcStr := string(t.Source)
	if srcStr == "" {
		srcStr = "local"
	}
	parts := make([]string, 0, 3+len(t.Comments)+len(t.Fields)+len(t.LinkedContexts)*2)
	if s := strings.TrimSpace(t.Description); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(t.LatestProgress); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(t.ExtraNotes); s != "" {
		parts = append(parts, s)
	}
	for _, f := range t.Fields {
		if v := strings.TrimSpace(f.Value); v != "" {
			parts = append(parts, v)
		}
	}
	for _, c := range t.Comments {
		if v := strings.TrimSpace(c.Content); v != "" {
			parts = append(parts, v)
		}
	}
	for _, lc := range t.LinkedContexts {
		if lc.State != "confirmed" {
			continue
		}
		if v := strings.TrimSpace(lc.Detail); v != "" {
			parts = append(parts, v)
		}
		if v := strings.TrimSpace(lc.Summary); v != "" {
			parts = append(parts, v)
		}
		if len(lc.Media) > 0 {
			discovered = sources.MergeSourceMedia(discovered, lc.Media)
		}
	}
	combined := strings.Join(parts, "\n")
	if strings.TrimSpace(combined) == "" {
		return discovered
	}

	// 1. HTML <img>, Markdown ![alt](url), Markdown file links [doc.pdf](url)
	if emb := sources.ExtractEmbeddedMedia(combined, srcStr); len(emb) > 0 {
		discovered = sources.MergeSourceMedia(discovered, emb)
	}

	// 2. DingTalk inline tokens: [图片消息](mediaId=...), [文件] ... fileId: ...
	for _, ref := range sources.ExtractDingTalkMediaRefs(combined) {
		h := sha1.Sum([]byte(strings.ToLower(strings.TrimSpace(ref.ResourceID))))
		id := "dt_in_" + hex.EncodeToString(h[:4])
		remoteURL := "dingtalk-file://" + ref.IDType + ":" + ref.ResourceID
		if ref.Kind == "image" {
			if ref.IDType == "fileId" {
				remoteURL = "dingtalk-media://fileId:" + ref.ResourceID
			} else {
				remoteURL = "dingtalk-media://" + ref.ResourceID
			}
		}
		name := strings.TrimSpace(ref.Label)
		if name == "" || name == "图片消息" || name == "图片" {
			name = "inline-image.png"
		} else if name == "文件消息" || name == "视频消息" || name == "语音消息" {
			name = "dingtalk-file"
		}
		discovered = sources.MergeSourceMedia(discovered, []domain.SourceMedia{{
			ID:        id,
			Name:      name,
			Kind:      ref.Kind,
			Source:    "dingtalk",
			RemoteID:  ref.ResourceID,
			RemoteURL: remoteURL,
			Inline:    ref.Kind == "image",
		}})
	}
	return discovered
}

// ensureTaskSourceMediaMaterialized discovers any unindexed/remote SourceMedia on taskID and downloads
// missing items to local disk within a bounded budget so agent dispatch never hangs offline.
func (s *Scheduler) ensureTaskSourceMediaMaterialized(ctx context.Context, taskID string, cfg domain.AppSettings) domain.Task {
	t, err := s.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return domain.Task{}
	}

	// 1. Refresh remote comments, latest description & non-inline attachments (Yunxiao / Dida365) FIRST
	// so step 2 also discovers any inline media tokens embedded inside freshly fetched comments/descriptions.
	if s.syncer != nil && strings.TrimSpace(t.ExternalID) != "" {
		needRemoteMeta := false
		switch t.Source {
		case domain.SourceYunxiao:
			if strings.TrimSpace(cfg.YunxiaoToken) != "" {
				needRemoteMeta = true
			}
		case domain.SourceDida:
			if cfg.EffectiveFeatures().Dida365 && strings.TrimSpace(cfg.DidaToken) != "" {
				needRemoteMeta = true
			}
		}
		if needRemoteMeta {
			metaCtx, metaCancel := context.WithTimeout(ctx, 5*time.Second)
			_, _ = s.FetchTaskMeta(metaCtx, taskID)
			metaCancel()
			if refreshed, rErr := s.store.GetTask(ctx, taskID); rErr == nil && refreshed != nil {
				t = refreshed
			}
		}
	}

	// 2. Normalize existing RemoteIDs & merge inline media tokens discovered from text (including freshly synced comments & confirmed linked contexts)
	normExisting := make([]domain.SourceMedia, 0, len(t.SourceMedia))
	changed := false
	for _, m := range t.SourceMedia {
		if m.RemoteID == "" && m.RemoteURL != "" {
			if yxID := sources.ExtractYunxiaoFileID(m.RemoteURL); yxID != "" {
				m.RemoteID = yxID
				changed = true
			}
		}
		normExisting = append(normExisting, m)
	}
	discovered := extractPendingSourceMediaFromTaskText(*t)
	merged := sources.MergeSourceMedia(normExisting, discovered)
	if len(merged) != len(t.SourceMedia) {
		changed = true
	}
	if changed {
		if upd, uErr := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, merged)
			return true, nil
		}); uErr == nil && upd != nil {
			t = upd
		} else {
			t.SourceMedia = merged
		}
	}

	hasUnmaterialized := func(list []domain.SourceMedia) bool {
		for _, m := range list {
			if !fileExistsNonEmpty(m.LocalPath) {
				return true
			}
		}
		return false
	}

	// 3. For DingTalk tasks missing LocalPath AND missing RemoteCID/RemoteMsgID, try a quick metadata fetch
	// to recover message ownership and disk cache before individual downloads.
	if t.Source == domain.SourceDingTalkDida && hasUnmaterialized(t.SourceMedia) {
		needDTScan := false
		for _, m := range t.SourceMedia {
			if !fileExistsNonEmpty(m.LocalPath) && (strings.TrimSpace(m.RemoteCID) == "" || strings.TrimSpace(m.RemoteMsgID) == "") {
				needDTScan = true
				break
			}
		}
		if needDTScan {
			dtCtx, dtCancel := context.WithTimeout(ctx, 6*time.Second)
			if dtMedia, dErr := sources.FetchDingTalkTaskMedia(dtCtx, cfg, *t, s.workspace.SourceMediaDir(taskID), false); dErr == nil && len(dtMedia) > 0 {
				if upd, uErr := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
					cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, dtMedia)
					return true, nil
				}); uErr == nil && upd != nil {
					t = upd
				}
			}
			dtCancel()
		}
	}

	// 4. Download all remaining unmaterialized media concurrently (bounded 4 workers, 12s total budget).
	var pending []domain.SourceMedia
	for _, m := range t.SourceMedia {
		if !fileExistsNonEmpty(m.LocalPath) {
			pending = append(pending, m)
		}
	}
	if len(pending) > 0 {
		dlBudgetCtx, dlBudgetCancel := context.WithTimeout(ctx, 12*time.Second)
		defer dlBudgetCancel()
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for _, item := range pending {
			lookupID := strings.TrimSpace(item.ID)
			if lookupID == "" {
				lookupID = strings.TrimSpace(item.RemoteURL)
			}
			if lookupID == "" {
				lookupID = strings.TrimSpace(item.RemoteID)
			}
			if lookupID == "" {
				continue
			}
			wg.Add(1)
			go func(mid string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-dlBudgetCtx.Done():
					return
				}
				itemCtx, itemCancel := context.WithTimeout(dlBudgetCtx, 8*time.Second)
				_, _ = s.EnsureSourceMediaLocal(itemCtx, taskID, mid)
				itemCancel()
			}(lookupID)
		}
		wg.Wait()
		if refreshed, rErr := s.store.GetTask(ctx, taskID); rErr == nil && refreshed != nil {
			t = refreshed
		}
	}

	return *t
}

// stageMediaListForTask stages every verified local SourceMedia file into `<AttachDir(hostTaskID)>/source_media/`
// and clears stale LocalPaths whose files no longer exist on disk, returning the prompt-ready slice.
func (s *Scheduler) stageMediaListForTask(hostTaskID string, media []domain.SourceMedia) []domain.SourceMedia {
	if len(media) == 0 {
		return nil
	}
	out := make([]domain.SourceMedia, len(media))
	copy(out, media)
	for i := range out {
		lp := strings.TrimSpace(out[i].LocalPath)
		if lp == "" {
			continue
		}
		if !fileExistsNonEmpty(lp) {
			// Never hand a dead/deleted path to an agent.
			out[i].LocalPath = ""
			continue
		}
		if staged, err := s.workspace.StageSourceMediaToAttachDir(hostTaskID, out[i]); err == nil && staged != "" {
			out[i].LocalPath = staged
		}
	}
	return out
}

// preparePromptTaskMedia materializes all SourceMedia (including merged/host-promoted batch subtasks),
// copies any uncarried subtask Attachments into hostTask's AttachDir, and stages all verified SourceMedia
// files into `<AttachDir(hostTask.ID)>/source_media/` so every agent can directly read them.
func (s *Scheduler) preparePromptTaskMedia(ctx context.Context, hostTask *domain.Task, cfg domain.AppSettings) {
	if hostTask == nil || strings.TrimSpace(hostTask.ID) == "" {
		return
	}

	prepCtx, prepCancel := context.WithTimeout(ctx, 15*time.Second)
	defer prepCancel()

	// 1. Materialize host task's own SourceMedia & sync freshly fetched metadata/comments/linked contexts
	origDesc := strings.TrimSpace(hostTask.Description)
	freshHost := s.ensureTaskSourceMediaMaterialized(prepCtx, hostTask.ID, cfg)
	if freshHost.ID != "" {
		if len(freshHost.SourceMedia) > 0 {
			hostTask.SourceMedia = sources.MergeSourceMedia(hostTask.SourceMedia, freshHost.SourceMedia)
		}
		if len(freshHost.Comments) > 0 {
			hostTask.Comments = freshHost.Comments
		}
		if len(freshHost.LinkedContexts) > 0 {
			hostTask.LinkedContexts = freshHost.LinkedContexts
		}
		if len(freshHost.SourceEvents) > 0 {
			hostTask.SourceEvents = freshHost.SourceEvents
		}
		if len(freshHost.Fields) > 0 {
			hostTask.Fields = freshHost.Fields
		}
		if strings.TrimSpace(freshHost.LatestProgress) != "" {
			hostTask.LatestProgress = freshHost.LatestProgress
		}
		if len(freshHost.SplitChildren) > 0 {
			hostTask.SplitChildren = freshHost.SplitChildren
		}
		if strings.TrimSpace(freshHost.SourceStatus) != "" {
			hostTask.SourceStatus = freshHost.SourceStatus
		}
		if strings.TrimSpace(freshHost.SourceAssignee) != "" {
			hostTask.SourceAssignee = freshHost.SourceAssignee
		}
		if strings.TrimSpace(freshHost.SourceRequester) != "" {
			hostTask.SourceRequester = freshHost.SourceRequester
		}
		if strings.TrimSpace(freshHost.SourceChannel) != "" {
			hostTask.SourceChannel = freshHost.SourceChannel
		}
		if strings.TrimSpace(freshHost.DueAt) != "" {
			hostTask.DueAt = freshHost.DueAt
		}
		if strings.TrimSpace(freshHost.StartAt) != "" {
			hostTask.StartAt = freshHost.StartAt
		}
		if len(freshHost.Tags) > 0 {
			hostTask.Tags = freshHost.Tags
		}
		if fd := strings.TrimSpace(freshHost.Description); fd != "" && (origDesc == "" || (hostTask.Source != domain.SourceDingTalkDida && len(hostTask.Subtasks) == 0)) {
			hostTask.Description = freshHost.Description
		}
	}

	// 2. Materialize & merge every non-host subtask's SourceMedia and Attachments (covers both classic batches & host-promoted tasks)
	if len(hostTask.Subtasks) > 0 {
		beforeCount := len(hostTask.SourceMedia)
		beforeLocalCount := 0
		for _, m := range hostTask.SourceMedia {
			if fileExistsNonEmpty(m.LocalPath) {
				beforeLocalCount++
			}
		}

		existingAttPath := make(map[string]bool, len(hostTask.Attachments))
		for _, a := range hostTask.Attachments {
			if sp := strings.TrimSpace(a.StoredPath); sp != "" {
				existingAttPath[strings.ToLower(sp)] = true
			}
		}

		for _, ref := range hostTask.Subtasks {
			subID := strings.TrimSpace(ref.TaskID)
			if ref.IsHost || subID == "" || subID == hostTask.ID {
				continue
			}
			sub := s.ensureTaskSourceMediaMaterialized(prepCtx, subID, cfg)
			if len(sub.SourceMedia) > 0 {
				hostTask.SourceMedia = sources.MergeSourceMedia(hostTask.SourceMedia, sub.SourceMedia)
			}
			if subAtts, aErr := s.store.ListAttachments(prepCtx, subID); aErr == nil && len(subAtts) > 0 {
				for _, att := range subAtts {
					if !fileExistsNonEmpty(att.StoredPath) {
						continue
					}
					if copied, _, cErr := s.workspace.CopyAttachment(prepCtx, hostTask.ID, att); cErr == nil && copied.StoredPath != "" {
						key := strings.ToLower(strings.TrimSpace(copied.StoredPath))
						if !existingAttPath[key] {
							existingAttPath[key] = true
							hostTask.Attachments = append(hostTask.Attachments, copied)
						}
					}
				}
			}
		}

		afterLocalCount := 0
		for _, m := range hostTask.SourceMedia {
			if fileExistsNonEmpty(m.LocalPath) {
				afterLocalCount++
			}
		}
		// Persist recovered subtask SourceMedia back onto the batch/host task for future UI previews & reworks.
		if len(hostTask.SourceMedia) > beforeCount || afterLocalCount > beforeLocalCount {
			mergedToSave := hostTask.SourceMedia
			_, _ = s.store.UpdateTask(prepCtx, hostTask.ID, func(cur *domain.Task) (bool, error) {
				cur.SourceMedia = sources.MergeSourceMedia(cur.SourceMedia, mergedToSave)
				return true, nil
			})
		}
	}

	// 3. Stage verified SourceMedia copies (including confirmed LinkedContexts media) into hostTask's AttachDir/source_media/.
	for i := range hostTask.LinkedContexts {
		if hostTask.LinkedContexts[i].State != "confirmed" || len(hostTask.LinkedContexts[i].Media) == 0 {
			continue
		}
		hostTask.LinkedContexts[i].Media = s.stageMediaListForTask(hostTask.ID, hostTask.LinkedContexts[i].Media)
		hostTask.SourceMedia = sources.MergeSourceMedia(hostTask.SourceMedia, hostTask.LinkedContexts[i].Media)
	}
	hostTask.SourceMedia = s.stageMediaListForTask(hostTask.ID, hostTask.SourceMedia)
}

// enrichPromptTaskRelations injects context from upstream dependency tasks (DependsOnTaskID) and
// parent requirements (when promptTask is a split child) into the prompt copy before BuildUnifiedPrompt.
func (s *Scheduler) enrichPromptTaskRelations(ctx context.Context, promptTask *domain.Task, cfg domain.AppSettings) {
	if s == nil || s.store == nil || promptTask == nil || strings.TrimSpace(promptTask.ID) == "" {
		return
	}

	// 1. Upstream dependency task context when HandoffContext has not already been populated
	if depID := strings.TrimSpace(promptTask.DependsOnTaskID); depID != "" && strings.TrimSpace(promptTask.HandoffContext) == "" {
		if dep, err := s.store.GetTask(ctx, depID); err == nil && dep != nil {
			depMedia := s.stageMediaListForTask(promptTask.ID, dep.SourceMedia)
			if len(depMedia) > 0 {
				promptTask.SourceMedia = sources.MergeSourceMedia(promptTask.SourceMedia, depMedia)
			}
			var lines []string
			head := strings.TrimSpace(dep.Title)
			if dep.SourceLabel != "" {
				head = fmt.Sprintf("[%s] %s", strings.TrimSpace(dep.SourceLabel), head)
			}
			lines = append(lines, fmt.Sprintf("- 任务：%s（状态：%s）", head, dep.Status))
			if sm := strings.TrimSpace(dep.Summary); sm != "" {
				lines = append(lines, "- 交付结论："+sm)
			}
			if vr := strings.TrimSpace(dep.VerifyResult); vr != "" {
				lines = append(lines, "- 验证结果："+vr)
			}
			if ar := strings.TrimSpace(dep.ArtifactRef); ar != "" {
				lines = append(lines, "- 产物/分支/MR："+ar)
			}
			if cmts := agents.FormatTaskCommentsForPromptOpts(dep.Comments, nil, 5, 2500, false); len(cmts) > 0 {
				lines = append(lines, "- 评论记录：\n"+strings.Join(cmts, "\n"))
			}
			block := "【前置依赖任务上下文】\n" + strings.Join(lines, "\n")
			if !strings.Contains(promptTask.ExtraNotes, block) {
				promptTask.ExtraNotes = mergeNotes(promptTask.ExtraNotes, block)
			}
		}
	}

	// 2. Parent requirement context when this task is a split child of a parent task
	parentID := s.findSplitParentTaskID(ctx, *promptTask)
	if parentID == "" {
		return
	}
	pCtx, pCancel := context.WithTimeout(ctx, 6*time.Second)
	defer pCancel()
	parentVal := s.ensureTaskSourceMediaMaterialized(pCtx, parentID, cfg)
	if parentVal.ID == "" {
		if loaded, err := s.store.GetTask(ctx, parentID); err == nil && loaded != nil {
			parentVal = *loaded
		} else {
			return
		}
	}
	parent := &parentVal
	parentMedia := s.stageMediaListForTask(promptTask.ID, parent.SourceMedia)
	for i := range parent.LinkedContexts {
		if parent.LinkedContexts[i].State == "confirmed" && len(parent.LinkedContexts[i].Media) > 0 {
			parent.LinkedContexts[i].Media = s.stageMediaListForTask(promptTask.ID, parent.LinkedContexts[i].Media)
			parentMedia = sources.MergeSourceMedia(parentMedia, parent.LinkedContexts[i].Media)
		}
	}
	if len(parent.Attachments) > 0 && s.workspace != nil {
		isDuplicateAtt := func(cand domain.Attachment) bool {
			cSHA := strings.TrimSpace(cand.BlobSHA256)
			cName := strings.TrimSpace(cand.Name)
			for _, ex := range promptTask.Attachments {
				if cSHA != "" && strings.EqualFold(strings.TrimSpace(ex.BlobSHA256), cSHA) {
					return true
				}
				if cName != "" && strings.EqualFold(strings.TrimSpace(ex.Name), cName) && (cand.SizeBytes <= 0 || ex.SizeBytes == cand.SizeBytes) {
					return true
				}
			}
			return false
		}
		for _, att := range parent.Attachments {
			if isDuplicateAtt(att) {
				continue
			}
			resolvedPath := strings.TrimSpace(att.StoredPath)
			if p, hErr := s.workspace.EnsureAttachmentAvailable(pCtx, att); hErr == nil && strings.TrimSpace(p) != "" {
				resolvedPath = p
			}
			if !fileExistsNonEmpty(resolvedPath) {
				continue
			}
			kind := "file"
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(att.MimeType)), "image/") {
				kind = "image"
			}
			sm := domain.SourceMedia{
				ID:        "parent_att_" + strings.TrimSpace(att.ID),
				Name:      strings.TrimSpace(att.Name),
				Kind:      kind,
				MimeType:  att.MimeType,
				Source:    "parent",
				LocalPath: resolvedPath,
			}
			if staged, sErr := s.workspace.StageSourceMediaToAttachDir(promptTask.ID, sm); sErr == nil && staged != "" {
				sm.LocalPath = staged
				parentMedia = sources.MergeSourceMedia(parentMedia, []domain.SourceMedia{sm})
			}
		}
	}
	if len(parentMedia) > 0 {
		promptTask.SourceMedia = sources.MergeSourceMedia(promptTask.SourceMedia, parentMedia)
	}

	var pSections []string
	pHead := strings.TrimSpace(parent.Title)
	if parent.SourceLabel != "" {
		pHead = fmt.Sprintf("[%s] %s", strings.TrimSpace(parent.SourceLabel), pHead)
	}
	pSections = append(pSections, "父需求："+pHead)
	if u := strings.TrimSpace(parent.SourceURL); u != "" {
		pSections = append(pSections, "父需求链接："+u)
	}
	if pd := strings.TrimSpace(parent.Description); pd != "" && !strings.Contains(promptTask.Description, pd) {
		pSections = append(pSections, "父需求描述：\n"+clipPromptText(pd, 3000))
	}
	if pCmts := agents.FormatTaskCommentsForPromptOpts(parent.Comments, nil, 15, 6000, false); len(pCmts) > 0 {
		pSections = append(pSections, "父需求评论：\n"+strings.Join(pCmts, "\n\n"))
	}
	if pLinks := agents.FormatLinkedContextsForPromptOpts(parent.LinkedContexts, nil, promptTask.ExtraNotes, 5000, false); len(pLinks) > 0 {
		pSections = append(pSections, "父需求关联上下文：\n"+strings.Join(pLinks, "\n\n"))
	}
	if sibs := agents.FormatSplitChildrenForPrompt(parent.SplitChildren, promptTask.ID); len(sibs) > 0 {
		pSections = append(pSections, "同级拆分子单分工：\n"+strings.Join(sibs, "\n"))
	}
	block := "【所属父需求与同级拆单上下文】\n" + strings.Join(pSections, "\n\n")
	if !strings.Contains(promptTask.ExtraNotes, "【所属父需求与同级拆单上下文】") {
		promptTask.ExtraNotes = mergeNotes(promptTask.ExtraNotes, block)
	}
}

// markLinkedContextsFedOnLaunch stamps FedToAgentAt on confirmed LinkedContexts that were included
// in a freshly dispatched prompt so the UI banner clears cleanly instead of prompting to re-send them.
func (s *Scheduler) markLinkedContextsFedOnLaunch(ctx context.Context, taskID string, fedIDs map[string]bool) {
	if len(fedIDs) == 0 || s == nil || s.store == nil {
		return
	}
	now := time.Now().UTC()
	_, _ = s.store.UpdateTaskQuiet(ctx, taskID, func(cur *domain.Task) (bool, error) {
		changed := false
		for i := range cur.LinkedContexts {
			if fedIDs[cur.LinkedContexts[i].ID] && cur.LinkedContexts[i].FedToAgentAt == nil {
				ts := now
				cur.LinkedContexts[i].FedToAgentAt = &ts
				changed = true
			}
		}
		if !changed {
			return false, nil
		}
		hasUnfed := false
		for _, lc := range cur.LinkedContexts {
			if lc.State == "confirmed" && lc.FedToAgentAt == nil {
				hasUnfed = true
				break
			}
		}
		if !hasUnfed && cur.SourceChanged && (strings.Contains(cur.SourceUpdateMsg, "关联") || strings.Contains(cur.SourceUpdateMsg, "钉钉") || strings.Contains(cur.SourceUpdateMsg, "云效")) {
			cur.SourceChanged = false
			cur.SourceUpdateMsg = ""
		}
		return true, nil
	})
}

func (s *Scheduler) findSplitParentTaskID(ctx context.Context, child domain.Task) string {
	all, err := s.store.ListTasksLight(ctx)
	if err != nil || len(all) == 0 {
		return ""
	}
	childID := strings.TrimSpace(child.ID)
	childExt := strings.TrimSpace(child.ExternalID)
	for _, cand := range all {
		if cand.ID == childID || len(cand.SplitChildren) == 0 {
			continue
		}
		for _, ch := range cand.SplitChildren {
			if strings.TrimSpace(ch.LocalTaskID) == childID {
				return cand.ID
			}
			if childExt != "" && strings.TrimSpace(ch.YunxiaoID) != "" && strings.TrimSpace(ch.YunxiaoID) == childExt {
				return cand.ID
			}
		}
	}
	return ""
}

func clipPromptText(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

// formatSourceUpdateSteerMessage builds a source-update steer message with resolved media paths.
func formatSourceUpdateSteerMessage(task domain.Task) string {
	prog := agents.ResolveMediaReferencesInText(strings.TrimSpace(task.LatestProgress), task.SourceMedia)
	updateMsg := agents.ResolveMediaReferencesInText(strings.TrimSpace(task.SourceUpdateMsg), task.SourceMedia)
	desc := agents.ResolveMediaReferencesInText(strings.TrimSpace(task.Description), task.SourceMedia)
	var sb strings.Builder
	sb.WriteString("【来源更新同步】")
	sb.WriteString(updateMsg)
	sb.WriteString("（最新标题：")
	sb.WriteString(strings.TrimSpace(task.Title))
	if due := strings.TrimSpace(task.DueAt); due != "" {
		sb.WriteString("；截止时间：")
		sb.WriteString(due)
	}
	if prog != "" {
		sb.WriteString("；最新进展：")
		sb.WriteString(prog)
	}
	sb.WriteString("）")
	if desc != "" && strings.Contains(updateMsg, "描述") {
		sb.WriteString("\n最新描述正文：\n")
		if r := []rune(desc); len(r) > 1600 {
			sb.WriteString(string(r[:1600]) + "…")
		} else {
			sb.WriteString(desc)
		}
	}
	if lines := agents.FormatPromptMediaLines(task.SourceMedia, nil); len(lines) > 0 {
		sb.WriteString("\n关联文件与图片（可直接读取本机路径）：\n")
		sb.WriteString(strings.Join(lines, "\n"))
	}
	return sb.String()
}
