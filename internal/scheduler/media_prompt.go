package scheduler

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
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
	combined := strings.Join([]string{
		strings.TrimSpace(t.Description),
		strings.TrimSpace(t.LatestProgress),
		strings.TrimSpace(t.ExtraNotes),
	}, "\n")
	if strings.TrimSpace(combined) == "" {
		return nil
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

	// 1. Normalize existing RemoteIDs & merge inline media tokens discovered from text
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

	// 2. Discover non-inline remote attachments (e.g. Yunxiao workitem attachments or Dida task attachments)
	// before download, bounded to 6s so dispatch never stalls when offline or unconfigured.
	if s.syncer != nil {
		needRemoteMeta := false
		switch t.Source {
		case domain.SourceYunxiao:
			if strings.TrimSpace(cfg.YunxiaoToken) != "" && (len(t.SourceMedia) == 0 || hasUnmaterialized(t.SourceMedia)) {
				needRemoteMeta = true
			}
		case domain.SourceDida:
			if cfg.EffectiveFeatures().Dida365 && strings.TrimSpace(cfg.DidaToken) != "" && len(t.SourceMedia) == 0 {
				needRemoteMeta = true
			}
		}
		if needRemoteMeta {
			metaCtx, metaCancel := context.WithTimeout(ctx, 6*time.Second)
			_, _ = s.FetchTaskMeta(metaCtx, taskID)
			metaCancel()
			if refreshed, rErr := s.store.GetTask(ctx, taskID); rErr == nil && refreshed != nil {
				t = refreshed
			}
		}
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

	// 1. Materialize host task's own SourceMedia
	freshHost := s.ensureTaskSourceMediaMaterialized(prepCtx, hostTask.ID, cfg)
	if len(freshHost.SourceMedia) > 0 {
		hostTask.SourceMedia = sources.MergeSourceMedia(hostTask.SourceMedia, freshHost.SourceMedia)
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

	// 3. Stage verified SourceMedia copies into hostTask's AttachDir/source_media/ on the prompt copy.
	hostTask.SourceMedia = s.stageMediaListForTask(hostTask.ID, hostTask.SourceMedia)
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
