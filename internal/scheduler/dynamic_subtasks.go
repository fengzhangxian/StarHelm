package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func hasHostSubtask(subs []domain.BatchSubtask, taskID string) bool {
	for _, ref := range subs {
		if ref.IsHost || (taskID != "" && strings.TrimSpace(ref.TaskID) == taskID) {
			return true
		}
	}
	return false
}

func selectionContainsID(selected []string, id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	for _, s := range selected {
		if strings.TrimSpace(s) == id {
			return true
		}
	}
	return false
}

func formatBatchSubtaskSection(idx int, t domain.Task) string {
	srcLbl := strings.TrimSpace(t.SourceLabel)
	if srcLbl == "" {
		srcLbl = string(t.Source)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "### %d. [%s] %s", idx, srcLbl, strings.TrimSpace(t.Title))
	if u := strings.TrimSpace(t.SourceURL); u != "" {
		fmt.Fprintf(&sb, "\n原任务链接：%s", u)
	}
	metaLines, metaSeen := agents.FormatTaskMetaLinesForPrompt(t)
	var attrLines []string
	for _, ml := range metaLines {
		// SourceLabel is already in the section heading.
		if strings.HasPrefix(ml, "- 来源：") {
			continue
		}
		attrLines = append(attrLines, ml)
	}
	rawDesc := strings.TrimSpace(t.Description)
	for _, f := range t.Fields {
		k := strings.TrimSpace(f.Key)
		v := strings.TrimSpace(f.Value)
		if k == "" || v == "" {
			continue
		}
		if (k == "描述" || k == "说明") && v == rawDesc {
			continue
		}
		if prev, dup := metaSeen[k]; dup && prev == v {
			continue
		}
		attrLines = append(attrLines, fmt.Sprintf("- %s：%s", clipPromptText(k, 80), clipPromptText(v, 800)))
	}
	if len(attrLines) > 0 {
		sb.WriteString("\n")
		sb.WriteString(strings.Join(attrLines, "\n"))
	}
	if rawDesc != "" {
		fmt.Fprintf(&sb, "\n%s", rawDesc)
	}
	if prog := strings.TrimSpace(t.LatestProgress); prog != "" {
		fmt.Fprintf(&sb, "\n\n最新进展：\n%s", clipPromptText(prog, 1500))
	}
	// Keep inline media tokens raw here so BuildUnifiedPrompt / buildDynamicAppendPrompt resolves
	// them AFTER preparePromptTaskMedia has downloaded and staged all media into the target AttachDir.
	if cmts := agents.FormatTaskCommentsForPromptOpts(t.Comments, nil, 20, 8000, false); len(cmts) > 0 {
		sb.WriteString("\n\n任务评论与备注：\n")
		sb.WriteString(strings.Join(cmts, "\n\n"))
	}
	if links := agents.FormatLinkedContextsForPromptOpts(t.LinkedContexts, nil, t.ExtraNotes, 6000, false); len(links) > 0 {
		sb.WriteString("\n\n已关联上下文：\n")
		sb.WriteString(strings.Join(links, "\n\n"))
	}
	if splitLines := agents.FormatSplitChildrenForPrompt(t.SplitChildren, ""); len(splitLines) > 0 {
		sb.WriteString("\n\n已拆分子单：\n")
		sb.WriteString(strings.Join(splitLines, "\n"))
	}
	if notes := strings.TrimSpace(t.ExtraNotes); notes != "" {
		fmt.Fprintf(&sb, "\n\n补充说明：\n%s", clipPromptText(notes, 4000))
	}
	return sb.String()
}

func rebuildClassicBatchMetadata(target *domain.Task, subsByID map[string]domain.Task) {
	if target == nil || hasHostSubtask(target.Subtasks, target.ID) {
		return
	}
	n := len(target.Subtasks)
	if n == 0 {
		return
	}
	target.SourceLabel = fmt.Sprintf("批量 %d 项", n)
	if strings.HasPrefix(target.Title, "批处理：") {
		if n == 1 {
			target.Title = fmt.Sprintf("批处理：%s（1 项）", target.Subtasks[0].Title)
		} else {
			target.Title = fmt.Sprintf("批处理：%s 等 %d 项", target.Subtasks[0].Title, n)
		}
	}
	if len(subsByID) > 0 {
		descParts := make([]string, 0, n)
		for idx, ref := range target.Subtasks {
			if sub, ok := subsByID[strings.TrimSpace(ref.TaskID)]; ok {
				descParts = append(descParts, formatBatchSubtaskSection(idx+1, sub))
			} else {
				srcLbl := strings.TrimSpace(ref.SourceLbl)
				if srcLbl == "" {
					srcLbl = "待办"
				}
				descParts = append(descParts, fmt.Sprintf("### %d. [%s] %s", idx+1, srcLbl, strings.TrimSpace(ref.Title)))
			}
		}
		target.Description = strings.Join(descParts, "\n\n")
	}
}

func buildDynamicAppendPrompt(target *domain.Task, added []domain.Task, carriedAtts []domain.Attachment, carriedMedia []domain.SourceMedia, note string) string {
	var sb strings.Builder
	sb.WriteString("【星舵任务清单动态变更 · 追加待办】\n")
	if len(added) == 1 {
		sb.WriteString("请在当前同一会话中顺带一并完成以下新追加的子任务：\n\n")
	} else {
		fmt.Fprintf(&sb, "请在当前同一会话中顺带一并完成以下新追加的 %d 项子任务：\n\n", len(added))
	}
	for idx, t := range added {
		sec := formatBatchSubtaskSection(idx+1, t)
		if len(carriedMedia) > 0 || len(t.SourceMedia) > 0 {
			sec = agents.ResolveMediaReferencesInText(sec, sources.MergeSourceMedia(t.SourceMedia, carriedMedia))
		}
		sb.WriteString(sec)
		sb.WriteString("\n\n")
	}
	if mediaLines := agents.FormatPromptMediaLines(carriedMedia, carriedAtts); len(mediaLines) > 0 {
		sb.WriteString("新追加关联文件与图片（可直接读取本机路径）：\n")
		for _, line := range mediaLines {
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
		sb.WriteString("\n")
	}
	if note = strings.TrimSpace(note); note != "" {
		fmt.Fprintf(&sb, "补充说明：%s\n\n", note)
	}
	if target != nil && len(target.Subtasks) > 0 {
		fmt.Fprintf(&sb, "当前执行清单（共 %d 项）：\n", len(target.Subtasks))
		for idx, ref := range target.Subtasks {
			tag := ""
			if ref.Done {
				tag = "（已完成）"
			}
			fmt.Fprintf(&sb, "%d. %s%s\n", idx+1, strings.TrimSpace(ref.Title), tag)
		}
	}
	return strings.TrimSpace(sb.String())
}

func buildDynamicRemovePrompt(target *domain.Task, removed domain.BatchSubtask, note string, revertChanges bool) string {
	var sb strings.Builder
	sb.WriteString("【星舵任务清单动态变更 · 移出子任务】\n")
	sb.WriteString("请立即停止/跳过以下子任务，不要再继续处理它（该子任务已退回待办清单）：\n")
	srcLbl := strings.TrimSpace(removed.SourceLbl)
	if srcLbl != "" {
		fmt.Fprintf(&sb, "- 移出子任务：[%s] %s\n", srcLbl, strings.TrimSpace(removed.Title))
	} else {
		fmt.Fprintf(&sb, "- 移出子任务：%s\n", strings.TrimSpace(removed.Title))
	}
	if revertChanges {
		sb.WriteString("- 改动处理：若你已针对该移出子任务修改了代码或文件，请仅回滚该子任务相关的改动，不要影响其他保留子任务。\n")
	}
	if note = strings.TrimSpace(note); note != "" {
		fmt.Fprintf(&sb, "- 补充说明：%s\n", note)
	}
	if target != nil {
		if len(target.Subtasks) > 0 {
			fmt.Fprintf(&sb, "\n当前剩余需继续完成的子任务（共 %d 项）：\n", len(target.Subtasks))
			for idx, ref := range target.Subtasks {
				fmt.Fprintf(&sb, "%d. %s\n", idx+1, strings.TrimSpace(ref.Title))
			}
		} else {
			fmt.Fprintf(&sb, "\n当前只需继续完成原主任务：%s\n", strings.TrimSpace(target.Title))
		}
	}
	return strings.TrimSpace(sb.String())
}

// AppendSubtasksToTask dynamically appends one or more pending inbox tasks into an already active/queued/paused/review task.
// Single tasks are promoted in-place (preserving their live session/handle/workspace), and the agent is notified according to task state.
func (s *Scheduler) AppendSubtasksToTask(ctx context.Context, targetTaskID string, addTaskIDs []string, note string) (domain.DynamicSubtaskResult, error) {
	targetTaskID = strings.TrimSpace(targetTaskID)
	if targetTaskID == "" {
		return domain.DynamicSubtaskResult{}, errors.New("未指定目标任务")
	}
	note = strings.TrimSpace(note)

	// Pre-materialize any remote SourceMedia on the incoming subtasks BEFORE taking dispatchMu/promoteMu
	// so network downloads never block queue promotion or concurrent UI operations.
	if cfg, cErr := s.store.LoadSettings(ctx); cErr == nil {
		prepCtx, prepCancel := context.WithTimeout(ctx, 12*time.Second)
		for _, aid := range addTaskIDs {
			if cleanID := strings.TrimSpace(aid); cleanID != "" {
				_ = s.ensureTaskSourceMediaMaterialized(prepCtx, cleanID, cfg)
			}
		}
		prepCancel()
	}

	s.dispatchMu.Lock()
	// Multi-host active-owner & lease guard: verify no incoming subtask is owned/running on another host
	// or holds an active remote task:<syncKey> lease before appending into the target task.
	var probeLeases []*domain.SyncLeaseToken
	coord := s.activeSyncCoord()
	releaseProbeLeases := func() {
		if coord == nil || len(probeLeases) == 0 {
			return
		}
		for _, pt := range probeLeases {
			_ = coord.ReleaseLease(context.Background(), pt)
		}
		probeLeases = nil
	}
	defer releaseProbeLeases()

	if coord != nil {
		seenAdd := make(map[string]bool, len(addTaskIDs))
		for _, rawID := range addTaskIDs {
			id := strings.TrimSpace(rawID)
			if id == "" || id == targetTaskID || seenAdd[id] {
				continue
			}
			seenAdd[id] = true
			sub, gErr := s.store.GetTask(ctx, id)
			if gErr != nil || sub == nil {
				continue
			}
			if s.isOwnedByOtherHost(sub.OwnerHostID) && sub.Status.OccupiesSlot() {
				releaseProbeLeases()
				s.dispatchMu.Unlock()
				return domain.DynamicSubtaskResult{}, formatTaskLeaseHeldErr(sub.Title, nil, sub, nil)
			}
			if sub.Status != domain.StatusInbox {
				continue
			}
			leaseKey := "task:" + store.ComputeTaskSyncKey(*sub)
			if coord.IsLeaseHeldBySelf(leaseKey) {
				continue
			}
			tok, won, lErr := coord.AcquireLease(ctx, leaseKey, "append_subtask_check", 30*time.Second)
			if !won {
				releaseProbeLeases()
				s.dispatchMu.Unlock()
				return domain.DynamicSubtaskResult{}, formatTaskLeaseHeldErr(sub.Title, tok, sub, lErr)
			}
			if tok != nil {
				probeLeases = append(probeLeases, tok)
			}
		}
	}

	// Always hold promoteMu across the tx + attachment copy + queued notice write (dispatchMu -> promoteMu order)
	// so a task transitioning into StatusQueued concurrently can never race ahead of CopyAttachment/pendingResumePrompt.
	s.promoteMu.Lock()

	var updated *domain.Task
	var added []domain.Task
	updated, added, err := s.store.AppendSubtasksTx(ctx, targetTaskID, addTaskIDs, func(target *domain.Task, newSubs []domain.Task, existingSubs []domain.Task, now time.Time) error {
		addedAt := now.Format(time.RFC3339)
		// Single task promoted in-place: record the host task itself as Subtasks[0] with IsHost=true
		// so its live session/handle/workspace/remote identity remain completely intact.
		if len(target.Subtasks) == 0 {
			target.Subtasks = []domain.BatchSubtask{{
				TaskID:    target.ID,
				Title:     target.Title,
				SourceLbl: target.SourceLabel,
				IsHost:    true,
			}}
		}
		for _, sub := range newSubs {
			target.Subtasks = append(target.Subtasks, domain.BatchSubtask{
				TaskID:    sub.ID,
				Title:     sub.Title,
				SourceLbl: sub.SourceLabel,
				AddedAt:   addedAt,
			})
			if len(sub.SourceMedia) > 0 {
				target.SourceMedia = sources.MergeSourceMedia(target.SourceMedia, sub.SourceMedia)
			}
		}
		// Classic batch: keep SourceLabel/Title/Description in sync with the expanded subtask list.
		if !hasHostSubtask(target.Subtasks, target.ID) {
			subsByID := make(map[string]domain.Task, len(existingSubs)+len(newSubs))
			for _, sub := range existingSubs {
				subsByID[sub.ID] = sub
			}
			for _, sub := range newSubs {
				subsByID[sub.ID] = sub
			}
			rebuildClassicBatchMetadata(target, subsByID)
		}
		// Only record concise user note (if any) in ExtraNotes — never dump raw subtask checklists into ExtraNotes.
		if note != "" {
			target.ExtraNotes = mergeNotes(target.ExtraNotes, note)
		}
		return nil
	})
	if err != nil {
		releaseProbeLeases()
		s.promoteMu.Unlock()
		s.dispatchMu.Unlock()
		if s.promotePending.Load() {
			s.PromoteQueue(ctx)
		}
		return domain.DynamicSubtaskResult{}, err
	}
	releaseProbeLeases()

	// Carry over pre-staged attachments & stage materialized SourceMedia BEFORE releasing promoteMu
	// so queued tasks always launch with their readable files in AttachDir!
	var carriedAtts []domain.Attachment
	var rawCarriedMedia []domain.SourceMedia
	for _, sub := range added {
		if len(sub.SourceMedia) > 0 {
			rawCarriedMedia = sources.MergeSourceMedia(rawCarriedMedia, sub.SourceMedia)
		}
		atts, aErr := s.store.ListAttachments(ctx, sub.ID)
		if aErr != nil {
			continue
		}
		for _, att := range atts {
			if strings.TrimSpace(att.StoredPath) == "" {
				continue
			}
			if copied, _, cErr := s.workspace.CopyAttachment(ctx, updated.ID, att); cErr == nil {
				carriedAtts = append(carriedAtts, copied)
			}
		}
	}
	carriedMedia := s.stageMediaListForTask(updated.ID, rawCarriedMedia)

	addedTitles := make([]string, 0, len(added))
	for _, sub := range added {
		addedTitles = append(addedTitles, fmt.Sprintf("「%s」", strings.TrimSpace(sub.Title)))
	}
	stepTitle := fmt.Sprintf("动态追加 %d 项子任务：%s", len(added), strings.Join(addedTitles, "、"))
	if note != "" {
		stepTitle += " · 补充：" + note
	}
	_, _ = s.store.AppendStep(ctx, domain.StepEvent{
		TaskID: updated.ID, RunID: updated.ActiveRunID, Kind: "USER", Title: stepTitle,
	})

	prompt := buildDynamicAppendPrompt(updated, added, carriedAtts, carriedMedia, note)
	var notifyStatus, notifyHint string
	if updated.Status == domain.StatusQueued {
		notifyStatus, notifyHint = s.deliverDynamicSubtaskNotice(ctx, updated, prompt, true, false, true)
		s.promoteMu.Unlock()
		s.dispatchMu.Unlock()
		if s.promotePending.Load() {
			s.PromoteQueue(ctx)
		}
	} else {
		s.promoteMu.Unlock()
		s.dispatchMu.Unlock()
		if s.promotePending.Load() {
			s.PromoteQueue(ctx)
		}
		notifyStatus, notifyHint = s.deliverDynamicSubtaskNotice(ctx, updated, prompt, true, false, false)
	}

	if notifyStatus == "sent_live" {
		for _, att := range carriedAtts {
			if !att.Delivered {
				att.Delivered = true
				_ = s.store.SaveAttachment(ctx, att)
			}
		}
	}

	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	fresh, _ := s.store.GetTask(ctx, updated.ID)
	if fresh == nil {
		fresh = updated
	}
	return domain.DynamicSubtaskResult{
		Task:         fresh,
		NotifyStatus: notifyStatus,
		NotifyHint:   notifyHint,
	}, nil
}

// RemoveSubtaskFromTask dynamically removes one non-host subtask from an active/queued/paused/review batch task,
// restoring the child task cleanly back to StatusInbox and notifying the agent according to task state.
func (s *Scheduler) RemoveSubtaskFromTask(ctx context.Context, targetTaskID, subTaskID, note string, revertChanges bool) (domain.DynamicSubtaskResult, error) {
	targetTaskID = strings.TrimSpace(targetTaskID)
	subTaskID = strings.TrimSpace(subTaskID)
	if targetTaskID == "" || subTaskID == "" {
		return domain.DynamicSubtaskResult{}, errors.New("未指定目标任务或子任务")
	}
	note = strings.TrimSpace(note)

	s.dispatchMu.Lock()
	s.promoteMu.Lock()

	updated, removed, err := s.store.RemoveSubtaskTx(ctx, targetTaskID, subTaskID, func(target *domain.Task, _ domain.BatchSubtask, remainingSubs []domain.Task, _ time.Time) error {
		// If a host-promoted task is down to just the host itself, demote it cleanly back to a regular single task.
		if hasHostSubtask(target.Subtasks, target.ID) {
			if len(target.Subtasks) <= 1 {
				target.Subtasks = nil
			}
			return nil
		}
		subsByID := make(map[string]domain.Task, len(remainingSubs))
		for _, sub := range remainingSubs {
			subsByID[sub.ID] = sub
		}
		rebuildClassicBatchMetadata(target, subsByID)
		return nil
	})
	if err != nil {
		s.promoteMu.Unlock()
		s.dispatchMu.Unlock()
		if s.promotePending.Load() {
			s.PromoteQueue(ctx)
		}
		return domain.DynamicSubtaskResult{}, err
	}

	stepTitle := fmt.Sprintf("动态移出子任务「%s」（已退回待派发）", strings.TrimSpace(removed.Title))
	if revertChanges {
		stepTitle += " · 要求回滚该项改动"
	}
	if note != "" {
		stepTitle += " · 说明：" + note
	}
	_, _ = s.store.AppendStep(ctx, domain.StepEvent{
		TaskID: updated.ID, RunID: updated.ActiveRunID, Kind: "SYSTEM", Title: stepTitle,
	})

	prompt := buildDynamicRemovePrompt(updated, removed, note, revertChanges)
	var notifyStatus, notifyHint string
	if updated.Status == domain.StatusQueued {
		notifyStatus, notifyHint = s.deliverDynamicSubtaskNotice(ctx, updated, prompt, false, revertChanges, true)
		s.promoteMu.Unlock()
		s.dispatchMu.Unlock()
		if s.promotePending.Load() {
			s.PromoteQueue(ctx)
		}
	} else {
		s.promoteMu.Unlock()
		s.dispatchMu.Unlock()
		if s.promotePending.Load() {
			s.PromoteQueue(ctx)
		}
		notifyStatus, notifyHint = s.deliverDynamicSubtaskNotice(ctx, updated, prompt, false, revertChanges, false)
	}

	s.refreshTrayBadge(ctx)
	s.emit("state:changed", nil)
	fresh, _ := s.store.GetTask(ctx, updated.ID)
	if fresh == nil {
		fresh = updated
	}
	return domain.DynamicSubtaskResult{
		Task:         fresh,
		NotifyStatus: notifyStatus,
		NotifyHint:   notifyHint,
	}, nil
}

// sendOrcaLiveNotice sends a dynamic subtask prompt directly to an Orca terminal pane when no in-memory handle is attached,
// using the same >2400-rune prompt file fallback as orcaSession.SendInput and avoiding duplicate USER step entries.
func (s *Scheduler) sendOrcaLiveNotice(ctx context.Context, taskID, sid, prompt string) error {
	station, ok := s.stationProbe(domain.StationOrca)
	if !ok || !station.Ready || strings.TrimSpace(station.EffectivePath) == "" {
		return errors.New("Orca 工位未就绪")
	}
	payload := strings.TrimSpace(prompt)
	if payload == "" {
		return nil
	}
	if len([]rune(payload)) > 2400 {
		attachDir := s.workspace.AttachDir(taskID)
		_ = os.MkdirAll(attachDir, 0o755)
		fPath := filepath.Join(attachDir, fmt.Sprintf("subtask-plan-%d.md", time.Now().UnixNano()))
		if err := os.WriteFile(fPath, []byte(payload), 0o600); err == nil {
			payload = "请阅读并按以下动态任务清单变更执行：" + fPath
		}
	}
	return agents.SendOrcaTerminalInput(ctx, station.EffectivePath, sid, payload, true, false, false)
}

// deliverDynamicSubtaskNotice delivers a dynamic append/remove prompt to the task's agent in a state-safe way.
// Failures to deliver live input never roll back the already-committed DB subtask change; instead they buffer
// cleanly into pendingResumePrompt / pendingSubtaskPrompt without polluting ExtraNotes with stale subtask blocks.
func (s *Scheduler) deliverDynamicSubtaskNotice(ctx context.Context, t *domain.Task, prompt string, isAppend bool, revertOnReview bool, holdingPromoteLock bool) (string, string) {
	if t == nil {
		return "recorded_only", "清单已更新"
	}
	// Re-read freshest task status so we never act on stale status if a running task transitioned to review right after tx.
	if latest, err := s.store.GetTaskMeta(ctx, t.ID); err == nil && latest != nil {
		t = latest
	}
	s.mu.Lock()
	h := s.sessions[t.ID]
	s.mu.Unlock()
	sid := strings.TrimSpace(t.SessionID)
	if sid == "" && h != nil {
		sid = strings.TrimSpace(h.SessionID())
	}
	isOrcaChat := t.StationID == domain.StationOrca && strings.HasPrefix(sid, "orca_session_id:")
	resumableHandle := hasResumableHandle(t, sid)

	bufferResume := func() {
		if !resumableHandle {
			return
		}
		s.mu.Lock()
		s.pendingResumePrompt[t.ID] = mergeNotes(s.pendingResumePrompt[t.ID], prompt)
		s.mu.Unlock()
	}

	switch t.Status {
	case domain.StatusQueued:
		if resumableHandle {
			bufferResume()
			if isAppend {
				return "queued_updated", "已追加到排队续接任务，启动后将自动告知智能体"
			}
			return "queued_updated", "已从排队续接清单移出并退回待派发，启动后将通知智能体跳过"
		}
		if isAppend {
			return "queued_updated", "已追加到排队任务，启动后将一并执行"
		}
		return "queued_updated", "已从排队清单移出并退回待派发"

	case domain.StatusRunning:
		if isOrcaChat {
			return "recorded_only", "清单已更新（Orca Chat 暂不支持外部实时注入，请在 Orca 对话框告知智能体）"
		}
		if h != nil {
			if err := h.SendInput(ctx, prompt); err == nil {
				if isAppend {
					return "sent_live", "已追加并实时通知运行中的智能体"
				}
				return "sent_live", "已移出子任务并实时通知智能体停止/跳过"
			}
		} else if t.StationID == domain.StationOrca && sid != "" {
			if err := s.sendOrcaLiveNotice(ctx, t.ID, sid, prompt); err == nil {
				if isAppend {
					return "sent_live", "已追加并实时发送到 Orca 终端会话"
				}
				return "sent_live", "已移出子任务并实时通知 Orca 终端跳过"
			}
		}
		bufferResume()
		if resumableHandle {
			if isAppend {
				return "recorded_only", "清单已更新，当前会话暂不可实时注入，已缓存待下次续接发送"
			}
			return "recorded_only", "子任务已退回待派发，当前会话暂不可实时注入，已缓存待下次续接发送"
		}
		if isAppend {
			return "recorded_only", "清单已更新（智能体正在初始化会话，暂无法实时注入，请在会话就绪后补充告知）"
		}
		return "recorded_only", "子任务已退回待派发（智能体正在初始化会话，暂无法实时注入，请在会话就绪后告知跳过）"

	case domain.StatusNeedsMe:
		// Store in dedicated pendingSubtaskPrompt (NOT pendingResumePrompt) so permission allow/deny parsers
		// and Orca TUI menus never swallow or invert subtask text; flushed immediately after checkpoint reply succeeds.
		s.mu.Lock()
		s.pendingSubtaskPrompt[t.ID] = mergeNotes(s.pendingSubtaskPrompt[t.ID], prompt)
		s.mu.Unlock()
		if isAppend {
			return "recorded_only", "已追加到执行清单；当前等待卡点确认，回复卡点后将自动发送给智能体"
		}
		return "recorded_only", "已移出并退回待派发；当前等待卡点确认，回复卡点后将自动通知智能体跳过"

	case domain.StatusPaused:
		bufferResume()
		if isAppend {
			return "recorded_only", "已追加到执行清单；恢复执行时将自动告知智能体"
		}
		return "recorded_only", "已移出并退回待派发；恢复执行时将自动告知智能体跳过"

	case domain.StatusReview:
		shouldResume := isAppend || revertOnReview
		if !shouldResume {
			return "not_needed", "已从待验收清单移出并退回待派发"
		}
		canResume := !isOrcaChat && ((t.Detachable && resumableHandle) || s.hasLiveManagedPTY(t.ID))
		if canResume {
			// Hold promoteMu around setting pendingResumePrompt + committing StatusQueued so PromoteQueue never
			// launches the resumed session before pendingResumePrompt is populated!
			if !holdingPromoteLock {
				s.promoteMu.Lock()
			}
			nextOrd := s.nextQueueOrder(ctx)
			var queuedOK bool
			s.mu.Lock()
			prevPending := s.pendingResumePrompt[t.ID]
			s.pendingResumePrompt[t.ID] = mergeNotes(prevPending, prompt)
			s.mu.Unlock()

			_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
				if cur.Status != domain.StatusReview {
					return false, nil
				}
				cur.Status = domain.StatusQueued
				cur.ActiveRunID = ""
				cur.Phase = "排队续接中"
				cur.LastError = ""
				cur.Stalled = false
				cur.QueueOrder = nextOrd
				queuedOK = true
				return true, nil
			})
			if !queuedOK {
				s.mu.Lock()
				if prevPending == "" {
					delete(s.pendingResumePrompt, t.ID)
				} else {
					s.pendingResumePrompt[t.ID] = prevPending
				}
				s.mu.Unlock()
			}
			if !holdingPromoteLock {
				s.promoteMu.Unlock()
			}
			if queuedOK {
				_ = s.store.ResolveAllCheckpoints(ctx, t.ID, "动态任务变更自动续接")
				if !holdingPromoteLock {
					s.PromoteQueue(ctx)
				}
				if isAppend {
					return "resumed", "已追加待办，正在自动续接原会话继续执行"
				}
				return "resumed", "已移出子任务，正在续接原会话回滚该子项改动"
			}
		}
		if isAppend {
			return "recorded_only", "已追加到执行清单（当前会话不支持自动续接，可点击重新派发继续执行）"
		}
		return "recorded_only", "已移出并退回待派发（当前会话不支持自动续接回滚，请按需手动检查改动）"
	}
	return "recorded_only", "清单已更新"
}
