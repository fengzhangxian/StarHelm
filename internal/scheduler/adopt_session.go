package scheduler

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/store"

	"github.com/google/uuid"
)

type adoptedWatchEntry struct {
	runID  string
	cancel context.CancelFunc
}

func (s *Scheduler) stopAdoptedWatcher(taskID string) {
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		return
	}
	s.mu.Lock()
	ent := s.adoptedWatchCancels[tid]
	delete(s.adoptedWatchCancels, tid)
	s.mu.Unlock()
	if ent.cancel != nil {
		ent.cancel()
	}
}

func (s *Scheduler) stopAdoptedWatcherIfRun(taskID, runID string) {
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		return
	}
	s.mu.Lock()
	ent, ok := s.adoptedWatchCancels[tid]
	if ok && ent.runID == runID {
		delete(s.adoptedWatchCancels, tid)
	}
	s.mu.Unlock()
}

func (s *Scheduler) registerAdoptedWatcher(taskID, runID string, cancel context.CancelFunc) {
	s.mu.Lock()
	if s.adoptedWatchCancels == nil {
		s.adoptedWatchCancels = map[string]adoptedWatchEntry{}
	}
	prev := s.adoptedWatchCancels[taskID]
	s.adoptedWatchCancels[taskID] = adoptedWatchEntry{runID: runID, cancel: cancel}
	s.mu.Unlock()
	if prev.cancel != nil {
		prev.cancel()
	}
}

// AdoptExternalSession creates (or attaches to) a StarHelm task and binds an already-running
// external agent session (Orca manual tab, T3 Code thread, standalone agy/claude/codex CLI, or
// any other desktop/IDE MCP client) without restarting or interrupting the active conversation.
func (s *Scheduler) AdoptExternalSession(ctx context.Context, req domain.AdoptExternalSessionRequest) (domain.AdoptExternalSessionResult, error) {
	cfg, _ := s.store.LoadSettings(ctx)
	includeExisting := true
	if req.IncludeExistingChanges != nil {
		includeExisting = *req.IncludeExistingChanges
	}

	rawEngine := strings.TrimSpace(req.Engine)
	if rawEngine == "" {
		rawEngine = strings.TrimSpace(req.CallerEnvEngine)
	}
	rawSessionID := strings.TrimSpace(req.SessionID)
	if rawSessionID == "" {
		rawSessionID = strings.TrimSpace(req.CallerEnvSessionID)
	}
	rawPaneKey := strings.TrimSpace(req.OrcaPaneKey)
	rawTranscript := strings.TrimSpace(req.TranscriptPath)

	// 1. Resolve workspace / repo directory from explicit repoPath -> callerCwd -> git toplevel.
	workDir, repoPath, repoLabel, isCodeTask := s.resolveAdoptWorkspace(ctx, cfg, req.RepoPath, req.CallerCwd)

	// 1.5 Pre-resolve existing task (by explicit taskId / externalId OR by raw sessionId / orcaPaneKey / transcriptPath)
	// BEFORE Tier A/C transcript discovery so re-adoption never excludes its own transcript and preserves known paths.
	var (
		preTask *domain.Task
		preErr  error
	)
	if reqID := strings.TrimSpace(req.TaskID); reqID != "" {
		preTask, preErr = s.findTaskForAdopt(ctx, reqID)
		if preErr != nil {
			return domain.AdoptExternalSessionResult{}, preErr
		}
		if preTask == nil {
			return domain.AdoptExternalSessionResult{}, fmt.Errorf("未找到要关联的任务：%s", reqID)
		}
	} else {
		preTask = s.findAlreadyAdoptedTask(ctx, rawSessionID, rawPaneKey, rawTranscript)
	}
	excludeTaskID := strings.TrimSpace(req.TaskID)
	if preTask != nil {
		excludeTaskID = preTask.ID
		if rawTranscript == "" && strings.TrimSpace(preTask.ExternalTranscriptPath) != "" {
			rawTranscript = strings.TrimSpace(preTask.ExternalTranscriptPath)
		}
	}

	// 2. Detect external session tier (Orca -> T3Code -> Local CLI transcript -> Generic external client).
	attachMode := "external"
	var (
		stationID       domain.StationID
		subAgent        string
		resolvedSID     = rawSessionID
		orcaPaneKey     = rawPaneKey
		orcaSessionID   string
		orcaWorktreeID  string
		orcaResumeCmd   string
		transcriptPath  string
		initialScreen   string
		initialSummary  = strings.TrimSpace(req.Summary)
		biSteer         bool
		resolvedStation domain.StationProbe
	)

	// Tier A: Orca live terminal (auto-detected via ORCA_PANE_KEY or explicit engine="orca")
	wantOrca := orcaPaneKey != "" || strings.EqualFold(rawEngine, "orca") || strings.EqualFold(rawEngine, "orca-desktop")
	if wantOrca {
		if st, ok := s.stationProbe(domain.StationOrca); ok && strings.TrimSpace(st.EffectivePath) != "" {
			rCtx, rCancel := context.WithTimeout(ctx, 6*time.Second)
			rec := agents.ResolveOrRecoverOrcaSession(rCtx, st.EffectivePath, agents.OrcaRecoveryRequest{
				SessionID:   rawSessionID,
				OrcaPaneKey: orcaPaneKey,
				AllowReopen: false,
				BypassCache: true,
			})
			rCancel()
			if rec.Found && strings.TrimSpace(rec.SessionID) != "" {
				attachMode = "orca"
				stationID = domain.StationOrca
				resolvedStation = st
				// Preserve underlying CLI conversation UUID (distinct from Orca's term_* handle)
				// so we can lock onto Transcript SSOT immediately and skip raw PTY /resume scrollback!
				convSID := ""
				if rawSessionID != "" && !strings.EqualFold(rawSessionID, strings.TrimSpace(rec.SessionID)) &&
					!strings.HasPrefix(strings.ToLower(rawSessionID), "term_") &&
					!strings.HasPrefix(strings.ToLower(rawSessionID), "orca_") {
					convSID = rawSessionID
				}
				resolvedSID = strings.TrimSpace(rec.SessionID)
				if strings.TrimSpace(rec.OrcaPaneKey) != "" {
					orcaPaneKey = strings.TrimSpace(rec.OrcaPaneKey)
				}
				orcaSessionID = strings.TrimSpace(rec.OrcaSessionID)
				orcaWorktreeID = strings.TrimSpace(rec.OrcaWorktreeID)
				if strings.TrimSpace(rec.OrcaResumeCmd) != "" {
					orcaResumeCmd = strings.TrimSpace(rec.OrcaResumeCmd)
				}
				if rec.WorkspacePath != "" && workDir == "" {
					workDir, repoPath, repoLabel, isCodeTask = s.resolveAdoptWorkspace(ctx, cfg, rec.WorkspacePath, "")
				}
				subAgent = normalizeAdoptSubAgent(rawEngine)
				biSteer = true

				// Resolve underlying CLI JSONL transcript (Antigravity / Claude / Codex) for clean Turn 1..N SSOT rendering.
				exclSIDs, exclPaths := s.collectClaimedTranscriptSessions(ctx, excludeTaskID)
				cliHint := subAgent
				if cliHint == "" && !strings.EqualFold(rawEngine, "orca") && !strings.EqualFold(rawEngine, "orca-desktop") {
					cliHint = rawEngine
				}
				discSt, discSID, discPath := agents.DiscoverActiveLocalTranscriptWithExclusions(
					cliHint, workDir, convSID, rawTranscript, exclSIDs, exclPaths,
				)
				if discPath != "" {
					transcriptPath = discPath
					if subAgent == "" && discSt != "" {
						subAgent = string(discSt)
					}
					if orcaResumeCmd == "" && discSID != "" {
						orcaResumeCmd = synthesizeOrcaResumeCmd(discSt, discSID)
					}
					if orcaResumeCmd == "" {
						orcaResumeCmd = synthesizeOrcaResumeCmdFromTranscriptPath(discPath)
					}
					info := agents.InspectLocalTranscriptFile(discSt, discSID, discPath)
					if strings.TrimSpace(info.LiveScreen) != "" {
						initialScreen = info.LiveScreen
					}
					if initialSummary == "" && strings.TrimSpace(info.LatestMessage) != "" {
						initialSummary = strings.TrimSpace(info.LatestMessage)
					}
				} else if orcaResumeCmd == "" && convSID != "" {
					orcaResumeCmd = synthesizeOrcaResumeCmd(normalizeAdoptStation(cliHint), convSID)
				} else if orcaResumeCmd == "" && rawTranscript != "" {
					transcriptPath = rawTranscript
					orcaResumeCmd = synthesizeOrcaResumeCmdFromTranscriptPath(rawTranscript)
				}

				// Fallback when local transcript wasn't directly resolved: call ReadOrcaTerminalFullScreenForTask
				// with a non-empty taskHint/resumeCmd so Step 1 (Transcript SSOT) runs; if SSOT still isn't available,
				// use clean current viewport (ReadOrcaTerminalScreen) rather than raw --cursor /resume picker scrollback.
				if initialScreen == "" {
					taskHint := strings.TrimSpace(req.TaskID)
					if taskHint == "" {
						taskHint = "adopt:" + resolvedSID
					}
					sCtx, sCancel := context.WithTimeout(ctx, 6*time.Second)
					scr, sum, _, fromTranscript, rErr := agents.ReadOrcaTerminalFullScreenForTask(sCtx, st.EffectivePath, resolvedSID, taskHint, orcaResumeCmd)
					sCancel()
					if rErr == nil && fromTranscript && strings.TrimSpace(scr) != "" {
						initialScreen = scr
					} else {
						vCtx, vCancel := context.WithTimeout(ctx, 4*time.Second)
						vScr, vSum, _, vErr := agents.ReadOrcaTerminalScreen(vCtx, st.EffectivePath, resolvedSID)
						vCancel()
						if vErr == nil && strings.TrimSpace(vScr) != "" {
							initialScreen = agents.CleanOrcaStartupPreamble(vScr)
						} else if rErr == nil && strings.TrimSpace(scr) != "" {
							initialScreen = agents.CleanOrcaStartupPreamble(scr)
						}
						if initialSummary == "" && strings.TrimSpace(vSum) != "" {
							initialSummary = strings.TrimSpace(vSum)
						}
					}
					if initialSummary == "" && strings.TrimSpace(sum) != "" {
						initialSummary = strings.TrimSpace(sum)
					}
				}
			}
		}
	}

	// Tier B: T3 Code thread
	if attachMode == "external" && (strings.EqualFold(rawEngine, "t3code") || strings.EqualFold(rawEngine, "t3")) && resolvedSID != "" {
		if st, ok := s.stationProbe(domain.StationT3Code); ok && st.Ready {
			attachMode = "t3code"
			stationID = domain.StationT3Code
			resolvedStation = st
			biSteer = true
		}
	}

	// Tier C: Standalone local CLI session (Antigravity / Claude Code / Codex) with live JSONL transcript
	if attachMode == "external" {
		exclSIDs, exclPaths := s.collectClaimedTranscriptSessions(ctx, excludeTaskID)
		discStation, discSID, discPath := agents.DiscoverActiveLocalTranscriptWithExclusions(
			rawEngine, workDir, resolvedSID, rawTranscript, exclSIDs, exclPaths,
		)
		if discPath != "" {
			attachMode = "transcript"
			if discStation != "" {
				stationID = discStation
			} else {
				stationID = normalizeAdoptStation(rawEngine)
			}
			if discSID != "" {
				resolvedSID = discSID
			}
			transcriptPath = discPath
			info := agents.InspectLocalTranscriptFile(stationID, resolvedSID, transcriptPath)
			if strings.TrimSpace(info.LiveScreen) != "" {
				initialScreen = info.LiveScreen
			}
			if initialSummary == "" && strings.TrimSpace(info.LatestMessage) != "" {
				initialSummary = strings.TrimSpace(info.LatestMessage)
			}
		}
	}

	// Tier D: Generic external MCP client (Cursor / Antigravity Desktop / Claude Desktop / Windsurf / etc.)
	if stationID == "" {
		stationID = normalizeAdoptStation(rawEngine)
		if stationID == "" {
			stationID = domain.StationID("external")
		}
	}
	stationName := resolveAdoptStationDisplayName(s, stationID, rawEngine)

	// 3. Resolve existing task (by explicit taskId / externalId, OR idempotent match by same sessionId/orcaPaneKey) or create new task.
	var (
		task           = preTask
		created        bool
		alreadyAdopted bool
	)
	if task == nil && strings.TrimSpace(req.TaskID) == "" {
		// Idempotent re-adoption guard: if an active task already points to this exact live session, update it in place.
		task = s.findAlreadyAdoptedTask(ctx, resolvedSID, orcaPaneKey, transcriptPath)
	}
	if task != nil && strings.TrimSpace(req.TaskID) == "" {
		alreadyAdopted = true
	}

	// Preserve known transcript / resume metadata from existing task if re-adopting an Orca session.
	var (
		prevWorkDir        string
		prevOrcaResumeCmd  string
		prevTranscriptPath string
		prevSessionID      string
		hadLiveSession     bool
	)
	// Guard against hijacking a different live run already managed by StarHelm on the target task.
	if task != nil {
		prevWorkDir = strings.TrimSpace(task.WorkspacePath)
		prevOrcaResumeCmd = strings.TrimSpace(task.OrcaResumeCmd)
		prevTranscriptPath = strings.TrimSpace(task.ExternalTranscriptPath)
		prevSessionID = strings.TrimSpace(task.SessionID)
		if transcriptPath == "" && prevTranscriptPath != "" {
			transcriptPath = prevTranscriptPath
		}
		if attachMode == "orca" && orcaResumeCmd == "" && transcriptPath != "" {
			orcaResumeCmd = synthesizeOrcaResumeCmdFromTranscriptPath(transcriptPath)
		}
		s.mu.Lock()
		hadLiveSession = s.sessions[task.ID] != nil
		s.mu.Unlock()
		sameLive := (resolvedSID != "" && strings.EqualFold(strings.TrimSpace(task.SessionID), resolvedSID)) ||
			(orcaPaneKey != "" && strings.EqualFold(strings.TrimSpace(task.OrcaPaneKey), orcaPaneKey)) ||
			(transcriptPath != "" && strings.EqualFold(filepath.Clean(strings.TrimSpace(task.ExternalTranscriptPath)), filepath.Clean(transcriptPath)))
		if hadLiveSession && !sameLive {
			return domain.AdoptExternalSessionResult{}, fmt.Errorf("任务「%s」当前已有正在执行的智能体会话，无法覆盖关联", task.Title)
		}
		if sameLive {
			alreadyAdopted = true
		}
	}

	now := time.Now().UTC()
	if task == nil {
		title := strings.TrimSpace(req.Title)
		if title == "" {
			if repoLabel != "" {
				title = fmt.Sprintf("外部会话 · %s", repoLabel)
			} else {
				title = "外部智能体会话"
			}
		}
		prio := normalizeAdoptPriority(req.Priority)
		newTask := domain.Task{
			ID:          "tsk_" + uuid.NewString()[:8],
			Source:      domain.SourceLocal,
			SourceLabel: "外部会话",
			Title:       title,
			Description: strings.TrimSpace(req.Description),
			Priority:    prio,
			Status:      domain.StatusInbox,
			RepoPath:    repoPath,
			RepoLabel:   repoLabel,
			IsCodeTask:  isCodeTask,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		newTask.SyncKey = store.ComputeTaskSyncKey(newTask)
		if err := s.store.SaveTask(ctx, newTask); err != nil {
			return domain.AdoptExternalSessionResult{}, err
		}
		task = &newTask
		created = true
	}

	// 4. Detect git branch, build clean baseline (including existing changes by default!), and scan current changed files.
	effectiveWorkDir := workDir
	if effectiveWorkDir == "" {
		effectiveWorkDir = strings.TrimSpace(task.WorkspacePath)
		if effectiveWorkDir == "" {
			effectiveWorkDir = strings.TrimSpace(task.RepoPath)
		}
	}
	effectiveRepoPath := repoPath
	if effectiveRepoPath == "" {
		effectiveRepoPath = strings.TrimSpace(task.RepoPath)
	}
	effectiveRepoLabel := repoLabel
	if effectiveRepoLabel == "" {
		effectiveRepoLabel = strings.TrimSpace(task.RepoLabel)
	}
	effectiveIsCode := isCodeTask || task.IsCodeTask || effectiveWorkDir != ""

	var capturedBase *domain.WorkspaceBaseline
	branchName := strings.TrimSpace(task.BranchName)
	if effectiveWorkDir != "" {
		bCtx, bCancel := context.WithTimeout(ctx, 5*time.Second)
		if b, bErr := s.CaptureWorkspaceBaseline(bCtx, effectiveWorkDir); bErr == nil && b != nil {
			if includeExisting {
				// User explicitly wants existing in-progress edits included in Workbench diff & cross-review!
				b.PreExistingDirty = nil
			}
			capturedBase = b
			if strings.TrimSpace(b.Branch) != "" {
				branchName = strings.TrimSpace(b.Branch)
			}
		}
		bCancel()
	}

	wantStatus := domain.StatusRunning
	if strings.EqualFold(strings.TrimSpace(req.Status), "review") {
		wantStatus = domain.StatusReview
	}

	selfHostID := s.syncSelfHostID()
	selfHostName := s.syncSelfHostName()

	// Prepare initial screen for generic external client if no live terminal/transcript screen was loaded.
	if initialScreen == "" {
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("> 已关联外部会话（%s）\n", stationName))
		if strings.TrimSpace(req.Title) != "" {
			sb.WriteString(fmt.Sprintf("  任务：%s\n", strings.TrimSpace(req.Title)))
		}
		if strings.TrimSpace(req.Description) != "" {
			sb.WriteString("\n" + strings.TrimSpace(req.Description) + "\n")
		}
		if initialSummary != "" {
			sb.WriteString("\n" + initialSummary + "\n")
		}
		initialScreen = strings.TrimSpace(sb.String())
	}

	// Determine whether an existing live Orca/T3 watcher needs to be recycled so it picks up updated SSOT/workspace metadata.
	liveMetaChanged := alreadyAdopted && hadLiveSession && (attachMode == "orca" || attachMode == "t3code") &&
		((orcaResumeCmd != "" && !strings.EqualFold(orcaResumeCmd, prevOrcaResumeCmd)) ||
			(transcriptPath != "" && !strings.EqualFold(filepath.Clean(transcriptPath), filepath.Clean(prevTranscriptPath))) ||
			(effectiveWorkDir != "" && !strings.EqualFold(filepath.Clean(effectiveWorkDir), filepath.Clean(prevWorkDir))) ||
			(resolvedSID != "" && !strings.EqualFold(resolvedSID, prevSessionID)))
	keepRunningWatcher := alreadyAdopted && hadLiveSession && !liveMetaChanged && (attachMode == "orca" || attachMode == "t3code") && wantStatus == domain.StatusRunning

	// Update task metadata atomically before starting any background watcher / Orca reattach.
	runID := "ext_" + uuid.NewString()[:8]
	updated, uErr := s.store.UpdateTask(ctx, task.ID, func(cur *domain.Task) (bool, error) {
		if strings.TrimSpace(req.Title) != "" && cur.Title == "" {
			cur.Title = strings.TrimSpace(req.Title)
		}
		if strings.TrimSpace(req.Description) != "" && strings.TrimSpace(cur.Description) == "" {
			cur.Description = strings.TrimSpace(req.Description)
		}
		cur.StationID = stationID
		cur.StationName = stationName
		if subAgent != "" {
			cur.SubAgent = subAgent
		}
		if resolvedSID != "" {
			cur.SessionID = resolvedSID
		}
		if orcaPaneKey != "" {
			cur.OrcaPaneKey = orcaPaneKey
		}
		if orcaSessionID != "" {
			cur.OrcaSessionID = orcaSessionID
		}
		if orcaWorktreeID != "" {
			cur.OrcaWorktreeID = orcaWorktreeID
		}
		if orcaResumeCmd != "" {
			cur.OrcaResumeCmd = orcaResumeCmd
		}
		if transcriptPath != "" {
			cur.ExternalTranscriptPath = transcriptPath
		}
		cur.Detachable = true
		cur.IsCodeTask = effectiveIsCode
		if effectiveRepoPath != "" {
			cur.RepoPath = effectiveRepoPath
		}
		if effectiveRepoLabel != "" {
			cur.RepoLabel = effectiveRepoLabel
		}
		if effectiveWorkDir != "" {
			cur.WorkspacePath = effectiveWorkDir
		}
		if branchName != "" {
			cur.BranchName = branchName
		}
		if capturedBase != nil {
			if cur.Baseline == nil || includeExisting || req.IncludeExistingChanges != nil ||
				(effectiveWorkDir != "" && !strings.EqualFold(filepath.Clean(effectiveWorkDir), filepath.Clean(prevWorkDir))) {
				cur.Baseline = capturedBase
			}
		}
		if selfHostID != "" {
			cur.OwnerHostID = selfHostID
			cur.OwnerHostName = selfHostName
		}
		if strings.TrimSpace(cur.SyncKey) == "" {
			cur.SyncKey = store.ComputeTaskSyncKey(*cur)
		}
		if initialSummary != "" {
			cur.Summary = initialSummary
		}
		if cur.StartedAt == nil {
			cur.StartedAt = &now
		}
		cur.LastOutputAt = &now
		cur.Stalled = false
		cur.LastError = ""
		cur.NeedsMeSince = nil

		if (attachMode == "orca" || attachMode == "t3code") && wantStatus == domain.StatusRunning {
			if !keepRunningWatcher {
				// Reattach via PromoteQueue -> startTaskRun with reattachNoPrompt=true (zero prompt injected!)
				cur.Status = domain.StatusQueued
				cur.Phase = "正在接入外部会话…"
			}
		} else {
			cur.Status = wantStatus
			cur.ActiveRunID = runID
			if wantStatus == domain.StatusReview {
				cur.Phase = "待验收"
			} else if attachMode == "transcript" {
				cur.Phase = "外部会话同步中"
			} else {
				cur.Phase = "外部会话进行中"
			}
		}
		cur.UpdatedAt = now
		return true, nil
	})
	if uErr != nil {
		return domain.AdoptExternalSessionResult{}, uErr
	}
	task = updated

	// Scan current working-tree git changes immediately so Acceptance Workbench has files right away,
	// and explicitly clear stale files when includeExistingChanges=false or repoPath changed!
	var gitFiles []domain.FileChange
	if effectiveWorkDir != "" {
		gCtx, gCancel := context.WithTimeout(ctx, 8*time.Second)
		gitFiles = s.CollectTaskGitChanges(gCtx, task)
		gCancel()
		forceFileSync := req.IncludeExistingChanges != nil ||
			(effectiveWorkDir != "" && !strings.EqualFold(filepath.Clean(effectiveWorkDir), filepath.Clean(prevWorkDir)))
		if len(gitFiles) > 0 || forceFileSync {
			if upd2, err2 := s.store.UpdateTask(ctx, task.ID, func(cur *domain.Task) (bool, error) {
				cur.Files = gitFiles
				cur.FileCount = len(gitFiles)
				cur.UpdatedAt = time.Now().UTC()
				return true, nil
			}); err2 == nil && upd2 != nil {
				task = upd2
			}
		}
	}

	// Persist initial live screen & step audit event.
	if initialScreen != "" {
		_ = s.store.SaveTaskScreen(ctx, task.ID, initialScreen)
		s.mu.Lock()
		s.liveScreens[task.ID] = initialScreen
		s.liveScreenRev[task.ID]++
		s.mu.Unlock()
		s.emit("task:screen", map[string]any{
			"taskId":  task.ID,
			"screen":  initialScreen,
			"replace": true,
		})
	}
	stepMsg := fmt.Sprintf("已将外部 %s 会话纳管到当前任务（模式：%s", stationName, attachMode)
	if len(gitFiles) > 0 {
		stepMsg += fmt.Sprintf("，已识别 %d 个代码改动文件", len(gitFiles))
	}
	stepMsg += "）"
	if !alreadyAdopted {
		_, _ = s.store.AppendStep(ctx, domain.StepEvent{
			TaskID: task.ID,
			RunID:  runID,
			Kind:   "SYSTEM",
			Title:  stepMsg,
		})
	}

	// 5. Launch live monitoring according to attachMode!
	if (attachMode == "orca" || attachMode == "t3code") && wantStatus == domain.StatusRunning && !keepRunningWatcher {
		if liveMetaChanged {
			// Detach old watcher handle cleanly (never closes Orca tab!) so PromoteQueue launches a fresh watcher
			// with the updated OrcaResumeCmd / ExternalTranscriptPath / WorkspacePath.
			s.mu.Lock()
			oldSess := s.sessions[task.ID]
			delete(s.sessions, task.ID)
			delete(s.activeRunID, task.ID)
			s.mu.Unlock()
			if oldSess != nil {
				_ = oldSess.Detach()
			}
		}
		if resolvedStation.EffectivePath != "" {
			s.markStationReady(stationID, resolvedStation.EffectivePath)
		}
		s.mu.Lock()
		delete(s.pendingResumePrompt, task.ID)
		s.pendingReattachMeta[task.ID] = reattachRunMeta{
			fromReview:  false,
			prevSummary: task.Summary,
		}
		s.mu.Unlock()
		s.PromoteQueue(ctx)
		if fresh, fErr := s.store.GetTask(ctx, task.ID); fErr == nil && fresh != nil {
			task = fresh
		}
	} else if attachMode == "transcript" && transcriptPath != "" && wantStatus == domain.StatusRunning {
		s.startAdoptedTranscriptWatcher(task.ID, runID, stationID, resolvedSID, transcriptPath)
	}

	if len(gitFiles) > 0 {
		s.uploadTaskDiffsAsync(task.ID)
	}
	s.refreshTrayBadge(ctx)
	s.InvalidateSnapshotCache()
	s.emit("state:changed", nil)

	msg := buildAdoptResultMessage(attachMode, stationName, created, alreadyAdopted, len(gitFiles), biSteer)
	return domain.AdoptExternalSessionResult{
		Task:               task,
		Created:            created,
		AlreadyAdopted:     alreadyAdopted,
		AttachMode:         attachMode,
		Engine:             string(stationID),
		SessionID:          resolvedSID,
		TranscriptPath:     transcriptPath,
		FileCount:          len(gitFiles),
		BidirectionalSteer: biSteer,
		Message:            msg,
	}, nil
}

func (s *Scheduler) startAdoptedTranscriptWatcher(taskID, runID string, stationID domain.StationID, sessionID, transcriptPath string) {
	watchCtx, cancel := context.WithCancel(context.Background())
	s.registerAdoptedWatcher(taskID, runID, cancel)

	go func() {
		defer s.stopAdoptedWatcherIfRun(taskID, runID)

		var lastSize int64 = -1
		var lastMod time.Time
		if fi, err := os.Stat(transcriptPath); err == nil {
			lastSize = fi.Size()
			lastMod = fi.ModTime()
		}
		lastGitRefresh := time.Now()
		lastTaskTouch := time.Time{}
		lastSavedSummary := ""
		idleDoneTicks := 0

		ticker := time.NewTicker(1200 * time.Millisecond)
		defer ticker.Stop()

		for {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
				if s.quitting.Load() {
					return
				}
				meta, err := s.store.GetTaskMeta(context.Background(), taskID)
				if err != nil || meta == nil {
					return
				}
				// Stop watching if task was closed, archived, cancelled, reset, or taken over by a StarHelm-managed run.
				if meta.Status == domain.StatusDone || meta.Status == domain.StatusCancelled ||
					meta.Status == domain.StatusArchived || meta.Status == domain.StatusInbox ||
					(meta.ActiveRunID != "" && meta.ActiveRunID != runID) {
					return
				}
				s.mu.Lock()
				hasDirectSession := s.sessions[taskID] != nil
				s.mu.Unlock()
				if hasDirectSession {
					return
				}

				fi, sErr := os.Stat(transcriptPath)
				if sErr != nil {
					continue
				}
				changed := fi.Size() != lastSize || !fi.ModTime().Equal(lastMod)
				if changed {
					lastSize = fi.Size()
					lastMod = fi.ModTime()
					idleDoneTicks = 0

					info := agents.InspectLocalTranscriptFile(stationID, sessionID, transcriptPath)
					nowTick := time.Now().UTC()
					if strings.TrimSpace(info.LiveScreen) != "" {
						_ = s.store.SaveTaskScreen(context.Background(), taskID, info.LiveScreen)
						s.mu.Lock()
						s.liveScreens[taskID] = info.LiveScreen
						s.liveScreenRev[taskID]++
						s.mu.Unlock()
						s.emit("task:screen", map[string]any{
							"taskId":  taskID,
							"screen":  info.LiveScreen,
							"replace": true,
						})
					}
					needStateEmit := false
					latestSummary := strings.TrimSpace(info.LatestMessage)
					shouldPersistMeta := meta.Status == domain.StatusReview ||
						time.Since(lastTaskTouch) >= 10*time.Second ||
						(latestSummary != "" && latestSummary != lastSavedSummary && time.Since(lastTaskTouch) >= 4*time.Second)
					if shouldPersistMeta {
						lastTaskTouch = time.Now()
						if latestSummary != "" {
							lastSavedSummary = latestSummary
						}
						_, _ = s.store.UpdateTask(context.Background(), taskID, func(cur *domain.Task) (bool, error) {
							if cur.ActiveRunID != "" && cur.ActiveRunID != runID {
								return false, nil
							}
							cur.LastOutputAt = &nowTick
							if latestSummary != "" {
								cur.Summary = latestSummary
							}
							if cur.Status == domain.StatusReview {
								// External session resumed a new turn -> transition back to Running automatically!
								cur.Status = domain.StatusRunning
								cur.Phase = "外部会话同步中"
								needStateEmit = true
							}
							cur.UpdatedAt = nowTick
							return true, nil
						})
					}
					if time.Since(lastGitRefresh) >= 6*time.Second && strings.TrimSpace(meta.WorkspacePath) != "" {
						lastGitRefresh = time.Now()
						gCtx, gCancel := context.WithTimeout(context.Background(), 6*time.Second)
						files := s.CollectTaskGitChanges(gCtx, meta)
						gCancel()
						if len(files) != len(meta.Files) {
							_, _ = s.store.UpdateTask(context.Background(), taskID, func(cur *domain.Task) (bool, error) {
								cur.Files = files
								cur.FileCount = len(files)
								return true, nil
							})
							needStateEmit = true
						}
					}
					if needStateEmit {
						s.refreshTrayBadge(context.Background())
						s.emit("state:changed", nil)
					}
					continue
				}

				// File unchanged: check whether an active running turn has cleanly settled to "done".
				if meta.Status == domain.StatusRunning && time.Since(fi.ModTime()) >= 4*time.Second {
					info := agents.InspectLocalTranscriptFile(stationID, sessionID, transcriptPath)
					if info.State == "done" {
						idleDoneTicks++
					} else {
						idleDoneTicks = 0
					}
					if idleDoneTicks >= 3 {
						idleDoneTicks = 0
						var files []domain.FileChange
						if strings.TrimSpace(meta.WorkspacePath) != "" {
							gCtx, gCancel := context.WithTimeout(context.Background(), 6*time.Second)
							files = s.CollectTaskGitChanges(gCtx, meta)
							gCancel()
						}
						nowDone := time.Now().UTC()
						_, _ = s.store.UpdateTask(context.Background(), taskID, func(cur *domain.Task) (bool, error) {
							if cur.Status != domain.StatusRunning || (cur.ActiveRunID != "" && cur.ActiveRunID != runID) {
								return false, nil
							}
							freezeElapsed(cur, nowDone)
							cur.Status = domain.StatusReview
							cur.Phase = "待验收"
							if strings.TrimSpace(info.LatestMessage) != "" {
								cur.Summary = strings.TrimSpace(info.LatestMessage)
							}
							if len(files) > 0 {
								cur.Files = files
								cur.FileCount = len(files)
							}
							cur.UpdatedAt = nowDone
							return true, nil
						})
						if strings.TrimSpace(info.LiveScreen) != "" {
							_ = s.store.SaveTaskScreen(context.Background(), taskID, info.LiveScreen)
						}
						s.refreshTrayBadge(context.Background())
						s.emit("state:changed", nil)
					}
				}
			}
		}
	}()
}

func (s *Scheduler) resolveAdoptWorkspace(ctx context.Context, cfg domain.AppSettings, explicitRepo, callerCwd string) (workDir, repoPath, repoLabel string, isCode bool) {
	cand := strings.TrimSpace(explicitRepo)
	if cand == "" {
		cand = strings.TrimSpace(callerCwd)
	}
	if cand == "" {
		return "", "", "", false
	}
	clean := filepath.Clean(cand)
	if info, err := os.Stat(clean); err != nil || !info.IsDir() {
		return "", "", "", false
	}

	// 1. Match configured StarHelm repo first (exact or subdirectory inside a configured repo).
	for _, r := range cfg.Repos {
		rp := strings.TrimSpace(r.Path)
		if rp == "" {
			continue
		}
		cleanR := filepath.Clean(rp)
		if strings.EqualFold(clean, cleanR) {
			return clean, rp, fallbackAdoptStr(r.Name, filepath.Base(clean)), true
		}
	}

	// 2. Check git toplevel so subdirectories inside a repo resolve to the repo root cleanly.
	gCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	out, _, err := runGitHidden(gCtx, clean, "", "rev-parse", "--show-toplevel")
	cancel()
	if err == nil {
		if top := strings.TrimSpace(string(out)); top != "" {
			topClean := filepath.Clean(top)
			for _, r := range cfg.Repos {
				rp := strings.TrimSpace(r.Path)
				if rp != "" && strings.EqualFold(topClean, filepath.Clean(rp)) {
					return topClean, rp, fallbackAdoptStr(r.Name, filepath.Base(topClean)), true
				}
			}
			return topClean, topClean, filepath.Base(topClean), true
		}
	}

	// 3. Multi-repo workspace folder (only if explicit repoPath was provided, OR it actually contains at least one child .git repo;
	// never treat generic OS/home/program directories like C:\Windows\System32 or C:\Users\Admin as a code workspace!).
	if strings.TrimSpace(explicitRepo) != "" {
		return clean, clean, filepath.Base(clean), true
	}
	if hasDirectChildGitRepo(clean) {
		return clean, clean, filepath.Base(clean), true
	}
	return "", "", "", false
}

func hasDirectChildGitRepo(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	checked := 0
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		checked++
		if checked > 80 {
			break
		}
		if _, err := os.Stat(filepath.Join(dir, ent.Name(), ".git")); err == nil {
			return true
		}
	}
	return false
}

func (s *Scheduler) collectClaimedTranscriptSessions(ctx context.Context, excludeTaskID string) (map[string]bool, map[string]bool) {
	sids := map[string]bool{}
	paths := map[string]bool{}
	tasks, err := listTasksByStatusesFast(ctx, s.store, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusReview, domain.StatusPaused)
	if err != nil {
		return sids, paths
	}
	for _, tk := range tasks {
		if excludeTaskID != "" && tk.ID == excludeTaskID {
			continue
		}
		if sid := strings.ToLower(strings.TrimSpace(tk.SessionID)); sid != "" {
			sids[sid] = true
		}
		if tp := strings.TrimSpace(tk.ExternalTranscriptPath); tp != "" {
			paths[strings.ToLower(filepath.Clean(tp))] = true
		}
	}
	return sids, paths
}

var adoptTicketSerialRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{1,11}-\d{1,8}$`)

func (s *Scheduler) findTaskForAdopt(ctx context.Context, query string) (*domain.Task, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if exact, err := s.store.GetTask(ctx, q); err == nil && exact != nil {
		return exact, nil
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return nil, err
	}
	qLow := strings.ToLower(q)
	isSerial := adoptTicketSerialRe.MatchString(q)
	for _, tk := range tasks {
		if tk.Status == domain.StatusArchived {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(tk.ExternalID), q) {
			return s.store.GetTask(ctx, tk.ID)
		}
		if isSerial && strings.Contains(strings.ToLower(tk.Title), qLow) {
			return s.store.GetTask(ctx, tk.ID)
		}
	}
	return nil, nil
}

func (s *Scheduler) findAlreadyAdoptedTask(ctx context.Context, sessionID, orcaPaneKey, transcriptPath string) *domain.Task {
	sid := strings.TrimSpace(sessionID)
	pk := strings.TrimSpace(orcaPaneKey)
	tp := strings.TrimSpace(transcriptPath)
	if sid == "" && pk == "" && tp == "" {
		return nil
	}
	tasks, err := listTasksByStatusesFast(ctx, s.store, domain.StatusRunning, domain.StatusNeedsMe, domain.StatusReview, domain.StatusPaused)
	if err != nil {
		return nil
	}
	for _, tk := range tasks {
		if pk != "" && strings.EqualFold(strings.TrimSpace(tk.OrcaPaneKey), pk) {
			if full, gErr := s.store.GetTask(ctx, tk.ID); gErr == nil && full != nil {
				return full
			}
		}
		if sid != "" && strings.EqualFold(strings.TrimSpace(tk.SessionID), sid) {
			if full, gErr := s.store.GetTask(ctx, tk.ID); gErr == nil && full != nil {
				return full
			}
		}
		if tp != "" && strings.TrimSpace(tk.ExternalTranscriptPath) != "" &&
			strings.EqualFold(filepath.Clean(tk.ExternalTranscriptPath), filepath.Clean(tp)) {
			if full, gErr := s.store.GetTask(ctx, tk.ID); gErr == nil && full != nil {
				return full
			}
		}
	}
	return nil
}

func normalizeAdoptStation(engine string) domain.StationID {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "orca", "orca-desktop":
		return domain.StationOrca
	case "agy", "antigravity", "antigravity-cli", "antigravity-desktop", "gemini":
		return domain.StationAgy
	case "claude", "claude-code", "claudecode", "claude-desktop", "cc":
		return domain.StationClaude
	case "codex", "codex-cli", "openai-codex":
		return domain.StationCodex
	case "cursor", "cursor-agent":
		return domain.StationCursor
	case "t3", "t3code", "t3-code":
		return domain.StationT3Code
	default:
		return ""
	}
}

func synthesizeOrcaResumeCmd(st domain.StationID, convSID string) string {
	sid := strings.TrimSpace(convSID)
	if sid == "" {
		return ""
	}
	switch st {
	case domain.StationAgy:
		return "agy --conversation " + sid
	case domain.StationClaude:
		return "claude --resume " + sid
	case domain.StationCodex:
		return "codex resume " + sid
	default:
		return ""
	}
}

var adoptTranscriptUUIDRe = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func synthesizeOrcaResumeCmdFromTranscriptPath(transcriptPath string) string {
	norm := filepath.ToSlash(strings.TrimSpace(transcriptPath))
	if norm == "" {
		return ""
	}
	low := strings.ToLower(norm)
	if idx := strings.Index(low, "/.gemini/antigravity-cli/brain/"); idx >= 0 {
		rest := norm[idx+len("/.gemini/antigravity-cli/brain/"):]
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			rest = rest[:slash]
		}
		if uid := adoptTranscriptUUIDRe.FindString(rest); uid != "" {
			return synthesizeOrcaResumeCmd(domain.StationAgy, uid)
		}
	}
	if strings.Contains(low, "/.claude/projects/") {
		base := strings.TrimSuffix(filepath.Base(norm), filepath.Ext(norm))
		if uid := adoptTranscriptUUIDRe.FindString(base); uid != "" {
			return synthesizeOrcaResumeCmd(domain.StationClaude, uid)
		}
	}
	if strings.Contains(low, "/.codex/sessions/") {
		base := strings.TrimSuffix(filepath.Base(norm), filepath.Ext(norm))
		if uid := adoptTranscriptUUIDRe.FindString(base); uid != "" {
			return synthesizeOrcaResumeCmd(domain.StationCodex, uid)
		}
	}
	return ""
}

func normalizeAdoptSubAgent(engine string) string {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "agy", "antigravity", "antigravity-cli", "gemini":
		return "agy"
	case "claude", "claude-code", "claudecode", "cc":
		return "claude"
	case "codex", "codex-cli", "openai-codex":
		return "codex"
	case "cursor", "cursor-agent":
		return "cursor"
	default:
		return ""
	}
}

func normalizeAdoptPriority(raw string) int {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "P0", "URGENT", "HIGH", "5":
		return 5
	case "P1", "MED", "MEDIUM", "3":
		return 3
	case "P2", "LOW", "1":
		return 1
	case "P3", "NONE", "0":
		return 0
	default:
		return 3
	}
}

func resolveAdoptStationDisplayName(s *Scheduler, stID domain.StationID, rawEngine string) string {
	if st, ok := s.stationProbe(stID); ok && strings.TrimSpace(st.Name) != "" {
		return st.Name
	}
	switch stID {
	case domain.StationOrca:
		return "Orca"
	case domain.StationAgy:
		return "Antigravity"
	case domain.StationClaude:
		return "Claude Code"
	case domain.StationCodex:
		return "Codex"
	case domain.StationCursor:
		return "Cursor"
	case domain.StationT3Code:
		return "T3 Code"
	default:
		if strings.TrimSpace(rawEngine) != "" {
			return strings.TrimSpace(rawEngine)
		}
		return "外部会话"
	}
}

func fallbackAdoptStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func buildAdoptResultMessage(attachMode, stationName string, created, alreadyAdopted bool, fileCount int, biSteer bool) string {
	act := "已关联到现有任务"
	if created {
		act = "已创建任务并关联当前会话"
	} else if alreadyAdopted {
		act = "已更新当前会话关联状态"
	}
	modeNote := ""
	switch attachMode {
	case "orca":
		modeNote = "（Orca 实时终端已挂载：支持实时输出同步、星舵/手机端追问、验收工作台与独立复审）"
	case "t3code":
		modeNote = "（T3 Code 会话已挂载：支持实时同步与追问）"
	case "transcript":
		modeNote = fmt.Sprintf("（%s 对话记录实时追踪已开启：支持星舵/手机端实时查看、自动转待验收、验收工作台与独立复审；后续空闲时也可在星舵中直接续聊）", stationName)
	default:
		modeNote = fmt.Sprintf("（%s 外部会话已纳入星舵管理：支持工作区代码改动追踪、验收工作台、独立复审与多端同步）", stationName)
	}
	if fileCount > 0 {
		return fmt.Sprintf("%s，已纳入 %d 个当前代码改动文件%s", act, fileCount, modeNote)
	}
	return act + modeNote
}
