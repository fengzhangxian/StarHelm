package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	"starhelm/internal/buildinfo"
	"starhelm/internal/desktop"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	"starhelm/internal/updater"
)

// Service is the single RPC facade wired to MyGo's window.starhelmCall bridge.
type Service struct {
	store             *store.Store
	sched             *scheduler.Scheduler
	ctrl              *desktop.Controller
	upd               *updater.Updater
	extraArgs         []string
	skipAutostartSync bool
}

func NewService(st *store.Store, sched *scheduler.Scheduler, ctrl *desktop.Controller, extraArgs []string, skipAutostartSync ...bool) *Service {
	skip := false
	if len(skipAutostartSync) > 0 {
		skip = skipAutostartSync[0]
	}
	return &Service{
		store:             st,
		sched:             sched,
		ctrl:              ctrl,
		upd:               updater.New(),
		extraArgs:         extraArgs,
		skipAutostartSync: skip,
	}
}

// Call routes frontend RPC actions to the backend domain services.
func (s *Service) Call(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	switch action {
	case "snapshot":
		return s.sched.Snapshot(ctx)

	case "syncSources":
		sts := s.sched.SyncSources(ctx)
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return sts, nil
		}
		return snap, nil

	case "refreshProbes":
		s.sched.RefreshProbes(ctx)
		return s.sched.Snapshot(ctx)

	case "saveSettings":
		var incoming domain.AppSettings
		if err := json.Unmarshal(raw, &incoming); err != nil {
			return nil, err
		}
		var prevCfg domain.AppSettings
		cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			prevCfg = *cur
			next := incoming
			// Keep existing secrets when UI sends masked blank value while Has* remained true (§4.9)
			if strings.TrimSpace(next.DidaToken) == "" && next.HasDidaToken {
				next.DidaToken = cur.DidaToken
				next.DidaRefreshToken = cur.DidaRefreshToken
				next.DidaTokenExpiresAt = cur.DidaTokenExpiresAt
			}
			if strings.TrimSpace(next.YunxiaoToken) == "" && next.HasYunxiaoToken {
				next.YunxiaoToken = cur.YunxiaoToken
			}
			if strings.TrimSpace(next.DingTalkToken) == "" && next.HasDingTalkToken {
				next.DingTalkToken = cur.DingTalkToken
			}
			if strings.TrimSpace(next.DingTalkAppSecret) == "" && next.HasDingTalkAppSecret {
				next.DingTalkAppSecret = cur.DingTalkAppSecret
			}
			if strings.TrimSpace(next.DidaMCPHeaders) == "" && next.HasDidaMCPHeaders {
				next.DidaMCPHeaders = cur.DidaMCPHeaders
			}
			if strings.TrimSpace(next.PolishAPIKey) == "" && next.HasPolishAPIKey {
				next.PolishAPIKey = cur.PolishAPIKey
			}
			*cur = next
			return nil
		})
		if err != nil {
			return nil, err
		}
		if s.ctrl != nil {
			if cfg.MinimizeToTray != prevCfg.MinimizeToTray || cfg.CloseToTray != prevCfg.CloseToTray {
				s.ctrl.SetTrayBehavior(cfg.MinimizeToTray, cfg.CloseToTray)
			}
			if cfg.GlassEnabled != prevCfg.GlassEnabled || cfg.BlurStrength != prevCfg.BlurStrength || cfg.ColorMode != prevCfg.ColorMode || cfg.ThemeID != prevCfg.ThemeID {
				s.ctrl.ApplyVibrancy(cfg.GlassEnabled, cfg.BlurStrength, cfg.ColorMode)
			}
		}
		if !s.skipAutostartSync && (cfg.AutostartEnabled != prevCfg.AutostartEnabled || cfg.AutostartSilent != prevCfg.AutostartSilent) {
			_ = desktop.SetAutostart(cfg.AutostartEnabled, cfg.AutostartSilent, s.extraArgs)
		}
		stationPathChanged := len(cfg.StationOverrides) != len(prevCfg.StationOverrides)
		if !stationPathChanged {
			for k, v := range cfg.StationOverrides {
				pv, ok := prevCfg.StationOverrides[k]
				if !ok || v.CustomPath != pv.CustomPath || v.CustomPort != pv.CustomPort || v.Enabled != pv.Enabled {
					stationPathChanged = true
					break
				}
			}
		} else {
			// Check whether only default runtime parameters changed (no customPath/port change)
			stationPathChanged = false
			seen := make(map[domain.StationID]bool)
			for k, v := range cfg.StationOverrides {
				seen[k] = true
				pv := prevCfg.StationOverrides[k]
				if v.CustomPath != pv.CustomPath || v.CustomPort != pv.CustomPort {
					stationPathChanged = true
					break
				}
			}
			if !stationPathChanged {
				for k, pv := range prevCfg.StationOverrides {
					if !seen[k] && (pv.CustomPath != "" || pv.CustomPort != 0) {
						stationPathChanged = true
						break
					}
				}
			}
		}
		probesChanged := stationPathChanged ||
			cfg.YunxiaoEndpoint != prevCfg.YunxiaoEndpoint ||
			cfg.YunxiaoToken != prevCfg.YunxiaoToken ||
			cfg.YunxiaoOrgID != prevCfg.YunxiaoOrgID ||
			cfg.DidaEndpoint != prevCfg.DidaEndpoint ||
			cfg.DidaToken != prevCfg.DidaToken ||
			cfg.DidaMCPHeaders != prevCfg.DidaMCPHeaders ||
			cfg.DingTalkMode != prevCfg.DingTalkMode ||
			cfg.DingTalkMCPEndpoint != prevCfg.DingTalkMCPEndpoint ||
			cfg.DingTalkToken != prevCfg.DingTalkToken ||
			cfg.DWSPath != prevCfg.DWSPath ||
			cfg.T3DBPath != prevCfg.T3DBPath
		if probesChanged {
			go s.sched.RefreshProbes(context.Background())
		}
		dtStreamChanged := cfg.DingTalkMode != prevCfg.DingTalkMode || cfg.DWSPath != prevCfg.DWSPath ||
			cfg.DingTalkWatchDirect != prevCfg.DingTalkWatchDirect || cfg.DingTalkWatchGroup != prevCfg.DingTalkWatchGroup ||
			!reflect.DeepEqual(cfg.DingTalkActiveDays, prevCfg.DingTalkActiveDays) ||
			cfg.DingTalkStartTime != prevCfg.DingTalkStartTime || cfg.DingTalkEndTime != prevCfg.DingTalkEndTime
		if dtStreamChanged {
			go s.sched.ReconcileDingTalk(context.Background())
		} else {
			s.sched.InvalidateDingTalkCache()
		}
		filtersChanged := !reflect.DeepEqual(cfg.DidaIncludeLists, prevCfg.DidaIncludeLists) ||
			!reflect.DeepEqual(cfg.ExcludedDidaLists, prevCfg.ExcludedDidaLists) ||
			cfg.DidaIncludeInbox != prevCfg.DidaIncludeInbox ||
			!reflect.DeepEqual(cfg.DidaKinds, prevCfg.DidaKinds) ||
			!reflect.DeepEqual(cfg.DidaPriorities, prevCfg.DidaPriorities) ||
			!reflect.DeepEqual(cfg.DidaTags, prevCfg.DidaTags) ||
			cfg.DidaTimeRange != prevCfg.DidaTimeRange ||
			cfg.DidaStartDate != prevCfg.DidaStartDate ||
			cfg.DidaEndDate != prevCfg.DidaEndDate ||
			!reflect.DeepEqual(cfg.DidaStatuses, prevCfg.DidaStatuses) ||
			!reflect.DeepEqual(cfg.IncludedYXProjects, prevCfg.IncludedYXProjects) ||
			!reflect.DeepEqual(cfg.YunxiaoCategories, prevCfg.YunxiaoCategories) ||
			cfg.YunxiaoScope != prevCfg.YunxiaoScope ||
			!reflect.DeepEqual(cfg.YunxiaoPriorities, prevCfg.YunxiaoPriorities) ||
			cfg.YunxiaoTimeRange != prevCfg.YunxiaoTimeRange ||
			cfg.YunxiaoStartDate != prevCfg.YunxiaoStartDate ||
			cfg.YunxiaoEndDate != prevCfg.YunxiaoEndDate ||
			cfg.YunxiaoStatusScope != prevCfg.YunxiaoStatusScope ||
			!reflect.DeepEqual(cfg.YunxiaoSelectedStatuses, prevCfg.YunxiaoSelectedStatuses) ||
			cfg.YunxiaoCustomStatus != prevCfg.YunxiaoCustomStatus ||
			cfg.YunxiaoPerPage != prevCfg.YunxiaoPerPage ||
			cfg.YunxiaoOrderBy != prevCfg.YunxiaoOrderBy
		if filtersChanged {
			go s.sched.SyncSources(context.Background())
		}
		if cfg.MaxConcurrency > prevCfg.MaxConcurrency {
			s.sched.PromoteQueue(ctx)
		}
		return s.sched.Snapshot(ctx)

	case "startDidaOAuth":
		cfg, err := s.store.LoadSettings(ctx)
		if err != nil {
			return nil, err
		}
		ep := strings.TrimSpace(cfg.DidaEndpoint)
		if ep == "" {
			ep, _ = probe.DiscoverLocalMCPEndpoints()
		}
		if ep == "" {
			ep = "https://mcp.dida365.com"
		}
		res, err := sources.AuthorizeDidaOAuth(ctx, ep, desktop.OpenExternalURL)
		if err != nil {
			return nil, err
		}
		if _, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			c.DidaEndpoint = ep
			c.DidaAuthMode = "oauth"
			c.DidaToken = res.AccessToken
			c.DidaRefreshToken = res.RefreshToken
			c.DidaTokenExpiresAt = res.ExpiresAt
			return nil
		}); err != nil {
			return nil, err
		}
		if s.ctrl != nil {
			s.ctrl.ShowAndFocus()
		}
		s.sched.RefreshProbes(ctx)
		s.sched.SyncSources(ctx)
		return s.sched.Snapshot(ctx)

	case "testSourceConnection":
		var p struct {
			SourceID string `json:"sourceId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		cfg, err := s.store.LoadSettings(ctx)
		if err != nil {
			return nil, err
		}
		srcs, _ := probe.New().ProbeSources(ctx, cfg)
		for _, src := range srcs {
			if src.ID == p.SourceID || (p.SourceID == "dingtalk" && src.ID == "dingtalk_t3") {
				return src, nil
			}
		}
		return nil, fmt.Errorf("未找到来源 %s", p.SourceID)

	case "resetStationOverride":
		var p struct {
			StationID domain.StationID `json:"stationId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if _, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			delete(c.StationOverrides, p.StationID)
			return nil
		}); err != nil {
			return nil, err
		}
		s.sched.RefreshProbes(ctx)
		return s.sched.Snapshot(ctx)

	case "addRepo":
		if s.ctrl == nil {
			return nil, errors.New("当前无桌面窗口控制器")
		}
		dir, err := s.ctrl.PickFolder(ctx, "选择本地代码仓库或工作目录")
		if err != nil || dir == "" {
			return s.sched.Snapshot(ctx)
		}
		norm := filepath.ToSlash(filepath.Clean(dir))
		_, gitErr := os.Stat(filepath.Join(dir, ".git"))
		_, _ = s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			for _, r := range c.Repos {
				if strings.EqualFold(r.Path, norm) {
					return nil
				}
			}
			c.Repos = append(c.Repos, domain.RepoEntry{Name: filepath.Base(dir), Path: norm, IsGit: gitErr == nil})
			return nil
		})
		return s.sched.Snapshot(ctx)

	case "createLocalTask":
		var p struct {
			Title        string `json:"title"`
			Description  string `json:"description"`
			Due          string `json:"due"`
			Priority     int    `json:"priority"`
			IsCodeTask   bool   `json:"isCodeTask"`
			TargetSource string `json:"targetSource"` // local | dida365 | yunxiao
			ProjectID    string `json:"projectId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if _, err := s.sched.CreateTask(ctx, p.TargetSource, p.Title, p.Description, p.Due, p.ProjectID, p.Priority, p.IsCodeTask); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "updateTask":
		var p struct {
			TaskID      string `json:"taskId"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Due         string `json:"due"`
			Priority    int    `json:"priority"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if _, err := s.sched.UpdateTaskDetails(ctx, p.TaskID, p.Title, p.Description, p.Due, p.Priority); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "dashboardStats":
		var p struct {
			Days int `json:"days"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		dCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return s.sched.GetDashboardStats(dCtx, p.Days)

	case "dispatch":
		var req domain.DispatchRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		task, err := s.sched.Dispatch(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "updateTaskRunConfig":
		var req domain.UpdateTaskRunConfigRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		task, err := s.sched.UpdateTaskRunConfig(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "openInDesktopApp":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		opCtx, cancel := context.WithTimeout(context.Background(), 28*time.Second)
		defer cancel()
		if err := s.sched.OpenInDesktopApp(opCtx, p.TaskID); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil

	case "syncDesktopSession":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		sCtx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
		defer cancel()
		task, hint, err := s.sched.SyncDesktopSession(sCtx, p.TaskID)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "hint": hint, "snapshot": snap}, nil

	case "replyCheckpoint":
		var p struct {
			TaskID      string                   `json:"taskId"`
			Options     []string                 `json:"options"`
			Answer      string                   `json:"answer"`
			Attachments []domain.AttachmentInput `json:"attachments"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if len(p.Options) > 0 || len(p.Attachments) > 0 {
			if err := s.sched.ReplyCheckpointRich(ctx, p.TaskID, p.Options, p.Answer, p.Attachments); err != nil {
				return nil, err
			}
		} else {
			if err := s.sched.ReplyCheckpoint(ctx, p.TaskID, p.Answer); err != nil {
				return nil, err
			}
		}
		return s.sched.Snapshot(ctx)

	case "sendSteer":
		var p struct {
			TaskID      string                   `json:"taskId"`
			Text        string                   `json:"text"`
			Attachments []domain.AttachmentInput `json:"attachments"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if len(p.Attachments) > 0 {
			if _, err := s.sched.SendSteerWithAttachments(ctx, p.TaskID, p.Text, p.Attachments); err != nil {
				return nil, err
			}
		} else {
			if err := s.sched.SendSteer(ctx, p.TaskID, p.Text); err != nil {
				return nil, err
			}
		}
		return s.sched.Snapshot(ctx)

	case "attachBytes":
		var p struct {
			TaskID     string `json:"taskId"`
			Name       string `json:"name"`
			MimeType   string `json:"mimeType"`
			DataBase64 string `json:"dataBase64"`
			DeliverNow bool   `json:"deliverNow"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		att, err := s.sched.AttachBytes(ctx, p.TaskID, domain.AttachmentInput{
			Name:       p.Name,
			MimeType:   p.MimeType,
			DataBase64: p.DataBase64,
		}, p.DeliverNow)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"attachment": att, "snapshot": snap}, nil

	case "readAttachmentPreview":
		var p struct {
			TaskID       string `json:"taskId"`
			AttachmentID string `json:"attachmentId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		dataURL, err := s.sched.Workspace().ReadAttachmentPreview(ctx, p.TaskID, p.AttachmentID)
		if err != nil {
			return nil, err
		}
		return map[string]string{"dataUrl": dataURL}, nil

	case "editTask":
		var req domain.TaskEditRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		task, err := s.sched.EditTask(ctx, req)
		snap, _ := s.sched.Snapshot(ctx)
		if err != nil {
			return map[string]any{"task": task, "snapshot": snap, "syncError": err.Error()}, nil
		}
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "fetchYunxiaoStatuses":
		var p struct {
			Force bool `json:"force"`
		}
		_ = json.Unmarshal(raw, &p)
		return s.sched.FetchYunxiaoStatuses(ctx, p.Force), nil

	case "fetchTaskMeta":
		var p struct {
			TaskID string `json:"taskId"`
			Force  bool   `json:"force"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.FetchTaskMeta(ctx, p.TaskID, p.Force)

	case "previewSourceMedia":
		var p struct {
			TaskID  string `json:"taskId"`
			MediaID string `json:"mediaId"`
			Thumb   bool   `json:"thumb"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.PreviewSourceMedia(ctx, p.TaskID, p.MediaID, p.Thumb)

	case "previewInlineImage":
		var p struct {
			TaskID string `json:"taskId"`
			URL    string `json:"url"`
			Thumb  bool   `json:"thumb"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.PreviewInlineURL(ctx, p.TaskID, p.URL, p.Thumb)

	case "openSourceMedia":
		var p struct {
			TaskID  string `json:"taskId"`
			MediaID string `json:"mediaId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		m, err := s.sched.EnsureSourceMediaLocal(ctx, p.TaskID, p.MediaID)
		if err != nil {
			return nil, err
		}
		if err := desktop.OpenLocalFile(m.LocalPath); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "localPath": m.LocalPath, "name": m.Name}, nil

	case "openLocalFile":
		var p struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Path) == "" {
			return nil, errors.New("文件路径为空")
		}
		absPath, err := filepath.Abs(strings.TrimSpace(p.Path))
		if err != nil {
			return nil, errors.New("文件路径无效")
		}
		allowed := isPathUnder(absPath, s.store.RootDir())
		if !allowed {
			if cfg, cErr := s.store.LoadSettings(ctx); cErr == nil {
				for _, r := range cfg.Repos {
					if isPathUnder(absPath, r.Path) {
						allowed = true
						break
					}
				}
			}
		}
		if !allowed {
			if tasks, tErr := s.store.ListTasksLight(ctx); tErr == nil {
				for _, t := range tasks {
					if t.WorkspacePath != "" && isPathUnder(absPath, t.WorkspacePath) {
						allowed = true
						break
					}
				}
			}
		}
		if !allowed {
			return nil, errors.New("出于安全限制，仅允许打开星舵数据目录或已登记工作区内的文件")
		}
		return map[string]bool{"ok": true}, desktop.OpenLocalFile(absPath)

	case "addTaskComment":
		var p struct {
			TaskID         string `json:"taskId"`
			Content        string `json:"content"`
			ReplyToID      string `json:"replyToId"`
			ReplyToAuthor  string `json:"replyToAuthor"`
			ReplyToSnippet string `json:"replyToSnippet"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		c, err := s.sched.AddTaskCommentWithReply(ctx, p.TaskID, p.Content, p.ReplyToID, p.ReplyToAuthor, p.ReplyToSnippet)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"comment": c, "snapshot": snap}, nil

	case "editTaskComment":
		var p struct {
			TaskID    string `json:"taskId"`
			CommentID string `json:"commentId"`
			Content   string `json:"content"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		c, synced, notice, err := s.sched.EditTaskComment(ctx, p.TaskID, p.CommentID, p.Content)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"comment": c, "remoteSynced": synced, "notice": notice, "snapshot": snap}, nil

	case "deleteTaskComment":
		var p struct {
			TaskID    string `json:"taskId"`
			CommentID string `json:"commentId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		synced, notice, err := s.sched.DeleteTaskComment(ctx, p.TaskID, p.CommentID)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"ok": true, "remoteSynced": synced, "notice": notice, "snapshot": snap}, nil

	case "closeTask":
		var p struct {
			TaskID     string `json:"taskId"`
			Note       string `json:"note"`
			SyncRemote bool   `json:"syncRemote"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.CloseTask(ctx, p.TaskID, p.Note, p.SyncRemote); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "probeDWS":
		sources.InvalidateDWSProbeCache()
		return s.sched.ProbeDWS(ctx), nil

	case "installDWS":
		res, st, err := s.sched.InstallDWS(ctx)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"install": res, "status": st, "snapshot": snap}, nil

	case "startDWSLogin":
		if err := s.sched.StartDWSLogin(ctx); err != nil {
			return nil, err
		}
		return map[string]bool{"started": true}, nil

	case "syncDingTalkNow":
		created, err := s.sched.SyncDingTalkNow(ctx)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"created": created, "snapshot": snap}, nil

	case "searchDingTalkGroups":
		var p struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.SearchDingTalkGroups(ctx, p.Query)

	case "polishDingTalkReply":
		var req domain.PolishReplyRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return s.sched.PolishDingTalkReply(ctx, req)

	case "sendDingTalkReply":
		var req domain.DingTalkReplyRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return s.sched.SendDingTalkReply(ctx, req, func(text string) error {
			if err := desktop.CopyTextToClipboard(text); err != nil {
				return err
			}
			_ = desktop.OpenDingTalk()
			return nil
		})

	case "copyText":
		var p struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := desktop.CopyTextToClipboard(p.Text); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil

	case "previewSound":
		var p struct {
			Preset string `json:"preset"`
			Volume int    `json:"volume"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.Volume <= 0 {
			p.Volume = 80
		}
		desktop.PlaySoundPreset(p.Preset, p.Volume)
		return map[string]bool{"ok": true}, nil

	case "syncSourceUpdate":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.SyncSourceUpdateToAgent(ctx, p.TaskID); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "pickAndAttachFile":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if s.ctrl == nil {
			return nil, errors.New("当前无桌面窗口控制器")
		}
		filePath, err := s.ctrl.PickFile(ctx, "选择附加给智能体的文件（单文件上限 50MB）")
		if err != nil || filePath == "" {
			return s.sched.Snapshot(ctx)
		}
		att, err := s.sched.AttachFile(ctx, p.TaskID, filePath)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"attachment": att, "snapshot": snap}, nil

	case "attachFilePaths":
		var p struct {
			TaskID string   `json:"taskId"`
			Paths  []string `json:"paths"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var attached []domain.Attachment
		for _, fp := range p.Paths {
			att, err := s.sched.AttachFile(ctx, p.TaskID, fp)
			if err != nil {
				return nil, err
			}
			attached = append(attached, att)
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"attachments": attached, "snapshot": snap}, nil

	case "attachText":
		var p struct {
			TaskID  string `json:"taskId"`
			Name    string `json:"name"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		att, err := s.sched.AttachText(ctx, p.TaskID, p.Name, p.Content)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"attachment": att, "snapshot": snap}, nil

	case "reviewAccept":
		var p struct {
			TaskID    string `json:"taskId"`
			Writeback bool   `json:"writeback"`
			Note      string `json:"note"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		hint, err := s.sched.ReviewAccept(ctx, p.TaskID, p.Writeback, p.Note)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"hint": hint, "snapshot": snap}, nil

	case "retryWriteback":
		var p struct {
			TaskID string `json:"taskId"`
			Note   string `json:"note"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		hint, err := s.sched.RetryWriteback(ctx, p.TaskID, p.Note)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"hint": hint, "snapshot": snap}, nil

	case "reviewRework":
		var p struct {
			TaskID    string           `json:"taskId"`
			Feedback  string           `json:"feedback"`
			StationID domain.StationID `json:"stationId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.ReviewRework(ctx, p.TaskID, p.Feedback, p.StationID); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "abortTask":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.AbortTask(ctx, p.TaskID); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "withdrawQueued":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.WithdrawQueued(ctx, p.TaskID); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "reorderQueue":
		var p struct {
			Order []string `json:"order"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.ReorderQueue(ctx, p.Order); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "archiveTask":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.ArchiveTask(ctx, p.TaskID); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "cleanupWorkspaces":
		cfg, _ := s.store.LoadSettings(ctx)
		removed, err := s.sched.Workspace().CleanupExpiredWorkspaces(ctx, cfg.RetentionDays)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"removed": removed, "snapshot": snap}, nil

	case "quitPlan":
		return s.sched.BuildQuitPlan(ctx), nil

	case "confirmQuit":
		var p struct {
			KeepDetachable bool `json:"keepDetachable"`
		}
		_ = json.Unmarshal(raw, &p)
		s.sched.PrepareQuit(ctx, p.KeepDetachable)
		if s.ctrl != nil {
			s.ctrl.ForceQuit()
		}
		return map[string]bool{"ok": true}, nil

	case "openFolder":
		var p struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Path) == "" {
			return nil, errors.New("路径为空")
		}
		absPath, absErr := filepath.Abs(strings.TrimSpace(p.Path))
		if absErr != nil {
			return nil, errors.New("无效目录路径")
		}
		info, stErr := os.Stat(absPath)
		if stErr != nil || !info.IsDir() {
			return nil, errors.New("目标目录不存在")
		}
		allowed := isPathUnder(absPath, s.store.RootDir())
		if !allowed {
			if cfg, cErr := s.store.LoadSettings(ctx); cErr == nil {
				for _, r := range cfg.Repos {
					if isPathUnder(absPath, r.Path) {
						allowed = true
						break
					}
				}
			}
		}
		// Also whitelist any persisted task's WorkspacePath (e.g., Orca-created worktrees outside cfg.Repos)
		if !allowed {
			if tasks, tErr := s.store.ListTasksLight(ctx); tErr == nil {
				for _, tk := range tasks {
					if tk.WorkspacePath != "" && isPathUnder(absPath, tk.WorkspacePath) {
						allowed = true
						break
					}
				}
			}
		}
		if !allowed {
			return nil, errors.New("安全限制：仅允许打开星舵数据目录、任务工作区或已登记仓库内的文件夹")
		}
		return map[string]bool{"ok": true}, desktop.OpenInExplorer(absPath)

	case "openExternalURL":
		var p struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.URL) == "" {
			return nil, errors.New("链接为空")
		}
		return map[string]bool{"ok": true}, desktop.OpenExternalURL(p.URL)

	case "appInfo":
		return buildinfo.Current(s.store.RootDir()), nil

	case "openDataDir":
		return map[string]bool{"ok": true}, desktop.OpenInExplorer(s.store.RootDir())

	case "checkUpdate":
		cCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return s.upd.Check(cCtx)

	case "downloadAndInstallUpdate":
		uCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		res, err := s.upd.DownloadAndInstall(uCtx, func(ev updater.ProgressEvent) {
			if s.ctrl != nil {
				s.ctrl.PushEvent("update:progress", ev)
			}
		})
		if err != nil {
			return nil, err
		}
		if res.NeedExit && s.ctrl != nil {
			go func() {
				time.Sleep(450 * time.Millisecond)
				s.ctrl.ForceQuit()
			}()
		}
		return res, nil

	case "winMinimize":
		if s.ctrl != nil {
			s.ctrl.Minimize()
		}
		return nil, nil

	case "winToggleMaximize":
		if s.ctrl != nil {
			s.ctrl.ToggleMaximize()
		}
		return nil, nil

	case "winClose":
		if s.ctrl != nil {
			s.ctrl.RequestClose()
		}
		return nil, nil

	default:
		return nil, fmt.Errorf("unknown action: %s", action)
	}
}

func isPathUnder(target, base string) bool {
	if strings.TrimSpace(base) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	if realBase, rErr := filepath.EvalSymlinks(absBase); rErr == nil {
		absBase = realBase
	}
	if realTarget, rErr := filepath.EvalSymlinks(absTarget); rErr == nil {
		absTarget = realTarget
	}
	if runtime.GOOS == "windows" {
		absBase = strings.ToLower(absBase)
		absTarget = strings.ToLower(absTarget)
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}
