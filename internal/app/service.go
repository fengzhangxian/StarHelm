package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"starhelm/internal/agents"
	"starhelm/internal/buildinfo"
	"starhelm/internal/codereview"
	"starhelm/internal/connect"
	"starhelm/internal/connectproto"
	"starhelm/internal/desktop"
	"starhelm/internal/domain"
	"starhelm/internal/holidays"
	"starhelm/internal/mcpserver"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	synceng "starhelm/internal/sync"
	"starhelm/internal/updater"
)

// Service is the single RPC facade wired to MyGo's window.starhelmCall bridge.
type Service struct {
	store             *store.Store
	sched             *scheduler.Scheduler
	ctrl              *desktop.Controller
	upd               *updater.Updater
	codeReviewMu      sync.Mutex
	codeReview        *codereview.Manager
	connect           *connect.Manager
	syncEngine        *synceng.Engine
	extraArgs         []string
	skipAutostartSync bool
	skillsMu          sync.Mutex
	skillsCache       []localSkillEntry
	skillsCacheAt     time.Time
	skillsGen         uint64
	selfUpdMu         sync.Mutex
	selfUpdInFlight   bool
	selfUpdState      string
	selfUpdProgress   int
	selfUpdTargetVer  string
	selfUpdError      string
	selfUpdUpdatedAt     time.Time
	selfUpdSeenReqIDs    map[string]time.Time
	updCacheMu           sync.RWMutex
	lastUpdCheck         updater.CheckResult
	lastUpdCheckAt       time.Time
	updCheckFn           func(ctx context.Context) (updater.CheckResult, error)
	updDownloadInstallFn           func(ctx context.Context, onProgress func(updater.ProgressEvent)) (updater.ApplyResult, error)
	updDownloadInstallForVersionFn func(ctx context.Context, targetVersion string, onProgress func(updater.ProgressEvent)) (updater.ApplyResult, error)
	updQuitFn               func()
	syncStatusFn            func(ctx context.Context) *domain.SyncStatus
	callRemoteOwnerActionFn func(ctx context.Context, targetHostID, action string, payload map[string]any, timeout time.Duration) (connectproto.MobileRPCResponse, error)
	holidaysMu              sync.RWMutex
	holidaysCache        map[string]string
	holidaysLoaded       bool
	holidaysVersion      atomic.Uint64
	remoteDiscoverMissMu     sync.Mutex
	remoteDiscoverMiss       map[string]time.Time
	remoteScreenPersistMu    sync.Mutex
	remoteScreenPersistState map[string]*remoteScreenPersistEntry
	remoteStreamPersistAt    map[string]time.Time
	remoteScreenFetchCounter atomic.Uint64
	manualAutoRunSeq         atomic.Uint64
	remoteScreenPersistWG    sync.WaitGroup
	remoteChatHintMu         sync.Mutex
	remoteChatActiveHints    map[string]remoteChatActiveHint
	shutdownCtx              context.Context
}

func widgetPeerDigest(syncStatus *domain.SyncStatus, selfHostID, selfHostName string, peers []domain.SyncPeerProfile) string {
	var b strings.Builder
	if syncStatus != nil && syncStatus.Enabled {
		b.WriteString("1|")
	} else {
		b.WriteString("0|")
	}
	b.WriteString(strings.TrimSpace(selfHostID))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(selfHostName))
	if len(peers) > 0 {
		sorted := append([]domain.SyncPeerProfile(nil), peers...)
		sort.Slice(sorted, func(i, j int) bool {
			return strings.ToLower(strings.TrimSpace(sorted[i].HostID)) < strings.ToLower(strings.TrimSpace(sorted[j].HostID))
		})
		for _, peer := range sorted {
			onlineFlag := "0"
			if peer.Online {
				onlineFlag = "1"
			}
			connFlag := "1"
			if peer.ConnectEnabled != nil && !*peer.ConnectEnabled {
				connFlag = "0"
			}
			fmt.Fprintf(&b, ";%s|%s|%s|%s|%d|%d",
				strings.TrimSpace(peer.HostID),
				strings.TrimSpace(peer.HostName),
				onlineFlag,
				connFlag,
				peer.ActiveRuns,
				peer.MaxConcurrency,
			)
		}
	}
	if syncStatus != nil && len(syncStatus.MemberAliases) > 0 {
		keys := make([]string, 0, len(syncStatus.MemberAliases))
		for k := range syncStatus.MemberAliases {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("|a:")
		for _, k := range keys {
			fmt.Fprintf(&b, "%s=%s,", strings.TrimSpace(k), strings.TrimSpace(syncStatus.MemberAliases[k]))
		}
	}
	return b.String()
}

func listTasksForWidgetFast(ctx context.Context, st *store.Store, doneLimit int) ([]domain.Task, error) {
	if q, ok := any(st).(interface {
		ListTasksForWidget(context.Context, int) ([]domain.Task, error)
	}); ok {
		return q.ListTasksForWidget(ctx, doneLimit)
	}
	return st.ListTasksLight(ctx)
}

func listTasksByStatusesFast(ctx context.Context, st *store.Store, statuses ...domain.TaskStatus) ([]domain.Task, error) {
	if q, ok := any(st).(interface {
		ListTasksByStatuses(context.Context, ...domain.TaskStatus) ([]domain.Task, error)
	}); ok {
		return q.ListTasksByStatuses(ctx, statuses...)
	}
	return st.ListTasksLight(ctx)
}

func hasAnyTaskFast(ctx context.Context, st *store.Store) (bool, error) {
	if q, ok := any(st).(interface {
		HasAnyTask(context.Context) (bool, error)
	}); ok {
		return q.HasAnyTask(ctx)
	}
	tasks, err := listTasksForWidgetFast(ctx, st, 1)
	if err != nil {
		return false, err
	}
	return len(tasks) > 0, nil
}

func (s *Service) leanTaskDelta(ctx context.Context, taskID string, extra map[string]any) map[string]any {
	out := make(map[string]any, len(extra)+2)
	for k, v := range extra {
		out[k] = v
	}
	// Terminal tasks (done/cancelled/archived) do not need heavy LiveScreen/Steps or remote Relay
	// blob hydration (which can block up to 15s) right after accept/close/edit completion.
	if s.store != nil {
		if meta, mErr := s.store.GetTaskMeta(ctx, taskID); mErr == nil && meta != nil &&
			(meta.Status == domain.StatusDone || meta.Status == domain.StatusCancelled || meta.Status == domain.StatusArchived) {
			out["task"] = meta
			out["stateVersion"] = s.sched.CurrentStateVersion()
			return out
		}
	}
	if tk, err := s.sched.TaskDetail(ctx, taskID); err == nil && tk != nil {
		out["task"] = tk
	} else if tk2, err2 := s.store.GetTask(ctx, taskID); err2 == nil && tk2 != nil {
		out["task"] = tk2
	}
	out["stateVersion"] = s.sched.CurrentStateVersion()
	return out
}

func (s *Service) emitStateChanged() {
	if s != nil && s.sched != nil {
		s.sched.EmitStateChanged()
		return
	}
	if s != nil && s.ctrl != nil {
		s.ctrl.PushEvent("state:changed", nil)
	}
}

// InvalidateCalendarHolidaysCache clears the in-memory statutory holidays cache so subsequent reads reload from KV.
func (s *Service) InvalidateCalendarHolidaysCache() {
	if s == nil {
		return
	}
	s.holidaysMu.Lock()
	s.holidaysCache = nil
	s.holidaysLoaded = false
	s.holidaysMu.Unlock()
	s.holidaysVersion.Add(1)
}

func (s *Service) SetCodeReviewManager(m *codereview.Manager) {
	s.codeReviewMu.Lock()
	s.codeReview = m
	s.codeReviewMu.Unlock()
}

func (s *Service) SetConnectManager(m *connect.Manager) {
	s.codeReviewMu.Lock()
	s.connect = m
	s.codeReviewMu.Unlock()
	s.wireWidgetRefreshHint(m)
	s.wireBootstrapMetaProvider(m)
	s.wireFlushTaskBlobs(m)
	s.wireRelayProfilePublish(m)
}

func (s *Service) wireRelayProfilePublish(conn *connect.Manager) {
	if s == nil || conn == nil {
		return
	}
	conn.SetOnRelayStateChanged(func(connected bool) {
		eng := s.currentSyncEngine()
		if eng == nil || !eng.IsEnabled() {
			return
		}
		pubCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = eng.PublishProfileNow(pubCtx)
	})
}

func (s *Service) connectEnabledForSync() bool {
	if s == nil {
		return false
	}
	if conn := s.currentConnectManager(); conn != nil && conn.PeerTunnelReachable() {
		return true
	}
	if s.store != nil {
		if cfg, err := s.store.LoadSettings(context.Background()); err == nil {
			if cfg.EffectiveConnectConfig().Enabled {
				return true
			}
		}
	}
	return false
}

func (s *Service) mobileConnectEnabledForSync() bool {
	if s == nil {
		return false
	}
	if s.store != nil {
		if cfg, err := s.store.LoadSettings(context.Background()); err == nil {
			return cfg.EffectiveConnectConfig().Enabled
		}
	}
	if conn := s.currentConnectManager(); conn != nil && conn.IsEnabled() {
		return true
	}
	return false
}

func (s *Service) localConnectRoutesForSync() []string {
	if s == nil {
		return nil
	}
	if conn := s.currentConnectManager(); conn != nil {
		return conn.LocalRouteURLs()
	}
	return nil
}

func (s *Service) wireFlushTaskBlobs(conn *connect.Manager) {
	if s == nil || conn == nil || s.sched == nil {
		return
	}
	conn.SetFlushTaskBlobsFn(s.sched.UploadTaskScreenAndStepsNow)
}

func (s *Service) currentCodeReviewManager() *codereview.Manager {
	s.codeReviewMu.Lock()
	m := s.codeReview
	s.codeReviewMu.Unlock()
	return m
}

func (s *Service) wireWidgetRefreshHint(conn *connect.Manager) {
	if s == nil || s.sched == nil {
		return
	}
	if conn == nil {
		s.sched.SetWidgetRefreshHint(nil)
		return
	}
	s.sched.SetWidgetRefreshHint(func(reason string) {
		if wn, ok := any(conn).(interface {
			NotifyWidgetRefresh(context.Context, string)
		}); ok {
			go wn.NotifyWidgetRefresh(context.Background(), reason)
		}
	})
}

func (s *Service) wireBootstrapMetaProvider(conn *connect.Manager) {
	if s == nil || conn == nil {
		return
	}
	conn.SetBootstrapMetaProvider(func(ctx context.Context) (connect.BootstrapMeta, error) {
		var meta connect.BootstrapMeta
		var cfg domain.AppSettings
		if s.store != nil {
			if loaded, err := s.store.LoadSettings(ctx); err == nil {
				cfg = loaded
				meta.Settings = cfg
				meta.HasSettings = true
			}
		}
		if s.sched != nil {
			meta.Stations = s.sched.StationsForSnapshot(cfg)
			meta.YunxiaoUserID, meta.YunxiaoUserName = s.sched.CachedYunxiaoUser()
			if meta.HasSettings {
				dwsSt := s.sched.GetDWSStatusFast(cfg)
				meta.DWSStatus = &dwsSt
			}
		} else if meta.HasSettings {
			dwsSt, _ := sources.GetCachedDWSStatus(cfg)
			meta.DWSStatus = &dwsSt
		}
		if cr := s.currentCodeReviewManager(); cr != nil {
			if st := cr.SummaryStats(ctx); st != nil {
				meta.CodeReviewStats = st
			}
		}
		return meta, nil
	})
}

func (s *Service) forceLocalAbortRemoteTask(ctx context.Context, taskID string, targetStatus domain.TaskStatus, phase string) bool {
	if s.store == nil || strings.TrimSpace(taskID) == "" {
		return false
	}
	changed := false
	_, _ = s.store.UpdateTask(ctx, strings.TrimSpace(taskID), func(cur *domain.Task) (bool, error) {
		switch cur.Status {
		case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusQueued:
			cur.Status = targetStatus
			cur.OwnerHostID = ""
			cur.OwnerHostName = ""
			cur.ActiveRunID = ""
			cur.ActiveCheckpoint = nil
			if targetStatus == domain.StatusInbox {
				cur.QueueOrder = 0
				cur.Phase = ""
			} else if phase != "" {
				cur.Phase = phase
			}
			cur.UpdatedAt = time.Now().UTC()
			changed = true
			return true, nil
		default:
			if strings.TrimSpace(cur.OwnerHostID) != "" {
				cur.OwnerHostID = ""
				cur.OwnerHostName = ""
				cur.ActiveRunID = ""
				cur.UpdatedAt = time.Now().UTC()
				changed = true
				return true, nil
			}
			return false, nil
		}
	})
	if changed {
		if eng := s.currentSyncEngine(); eng != nil && eng.IsEnabled() {
			eng.NotifyLocalWrite()
		}
		s.emitStateChanged()
	}
	return changed
}

func (s *Service) triggerFastPeerSyncPull() {
	if eng := s.currentSyncEngine(); eng != nil && eng.IsEnabled() {
		go func() {
			sCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			_ = eng.SyncOnce(sCtx)
		}()
	}
}

func (s *Service) snapshotAfterRemoteOwnerAction(ctx context.Context, taskID string, respData any, optimisticStatus domain.TaskStatus, clearOwner bool) (domain.Snapshot, error) {
	s.triggerFastPeerSyncPull()
	snap, err := s.sched.Snapshot(ctx)
	if err != nil {
		return snap, err
	}
	var remoteStatus domain.TaskStatus
	var remotePhase, remoteSummary string
	if mp, ok := respData.(map[string]any); ok {
		if tMap, ok := mp["task"].(map[string]any); ok && tMap != nil {
			if st, ok := tMap["st"].(string); ok && strings.TrimSpace(st) != "" {
				remoteStatus = domain.TaskStatus(strings.TrimSpace(st))
			} else if st, ok := tMap["status"].(string); ok && strings.TrimSpace(st) != "" {
				remoteStatus = domain.TaskStatus(strings.TrimSpace(st))
			}
			if ph, ok := tMap["phase"].(string); ok {
				remotePhase = ph
			}
			if sm, ok := tMap["summary"].(string); ok {
				remoteSummary = sm
			}
		}
	}
	targetStatus := remoteStatus
	if targetStatus == "" {
		targetStatus = optimisticStatus
	}
	if targetStatus == "" {
		return snap, nil
	}
	patched := false
	for i := range snap.Tasks {
		if snap.Tasks[i].ID != taskID {
			continue
		}
		if snap.Tasks[i].Status != targetStatus {
			snap.Tasks[i].Status = targetStatus
			patched = true
		}
		if remotePhase != "" {
			snap.Tasks[i].Phase = remotePhase
		}
		if remoteSummary != "" {
			snap.Tasks[i].Summary = remoteSummary
		}
		if targetStatus != domain.StatusNeedsMe {
			snap.Tasks[i].ActiveCheckpoint = nil
		}
		if clearOwner {
			snap.Tasks[i].OwnerHostID = ""
			snap.Tasks[i].OwnerHostName = ""
			snap.Tasks[i].ActiveRunID = ""
		}
		break
	}
	if patched {
		att := 0
		used := 0
		for _, t := range snap.Tasks {
			if t.Status.OccupiesSlot() {
				used++
			}
			if t.Status == domain.StatusNeedsMe || t.Status == domain.StatusReview {
				att++
			}
		}
		snap.UsedSlots = used
		snap.AttentionCnt = att
	}
	return snap, nil
}

func (s *Service) hostCapabilitiesSnapshot() (int, []domain.SyncPeerStation) {
	maxConc := 4
	var cfg domain.AppSettings
	if s != nil && s.store != nil {
		if loaded, err := s.store.LoadSettings(context.Background()); err == nil {
			cfg = loaded
			if loaded.MaxConcurrency > 0 {
				maxConc = loaded.MaxConcurrency
			}
		}
	}
	if s == nil || s.sched == nil {
		return maxConc, nil
	}
	probes := s.sched.StationsForSnapshot(cfg)
	if len(probes) == 0 {
		return maxConc, nil
	}
	out := make([]domain.SyncPeerStation, 0, len(probes))
	for _, st := range probes {
		var subAgents []string
		for _, sa := range st.SubAgents {
			if id := strings.TrimSpace(sa.ID); id != "" {
				subAgents = append(subAgents, id)
			}
		}
		defModel := ""
		if ov, ok := cfg.StationOverrides[st.ID]; ok {
			defModel = strings.TrimSpace(ov.DefaultModel)
		}
		out = append(out, domain.SyncPeerStation{
			ID:           st.ID,
			Name:         st.Name,
			Ready:        st.Ready,
			DefaultModel: defModel,
			SubAgents:    subAgents,
		})
	}
	return maxConc, out
}

func (s *Service) SetSyncEngine(e *synceng.Engine) {
	s.codeReviewMu.Lock()
	s.syncEngine = e
	s.codeReviewMu.Unlock()
	if e != nil {
		e.SetHostCapabilitiesProvider(s.hostCapabilitiesSnapshot)
		e.SetConnectEnabledProvider(s.connectEnabledForSync)
		e.SetMobileConnectEnabledProvider(s.mobileConnectEnabledForSync)
	}
}

func (s *Service) ensureSyncEngine() *synceng.Engine {
	s.codeReviewMu.Lock()
	if s.syncEngine != nil {
		eng := s.syncEngine
		s.codeReviewMu.Unlock()
		return eng
	}
	eng := synceng.NewEngine(synceng.EngineOptions{
		Store:                        s.store,
		HostCapabilitiesProvider:     s.hostCapabilitiesSnapshot,
		ConnectEnabledProvider:       s.connectEnabledForSync,
		MobileConnectEnabledProvider: s.mobileConnectEnabledForSync,
		LocalRoutesProvider:          s.localConnectRoutesForSync,
		OnMembersChanged: func(mCtx context.Context, grp domain.SyncSpaceGroup) {
			if conn := s.currentConnectManager(); conn != nil {
				conn.SyncSpaceMembers(mCtx, grp)
			}
		},
		OnRemoteUpdateCommand: s.HandleRemoteUpdateCommand,
		EmitFn: func(ev string, payload any) {
			if ev == "state:changed" {
				s.InvalidateCalendarHolidaysCache()
				s.emitStateChanged()
				s.codeReviewMu.Lock()
				cr := s.codeReview
				s.codeReviewMu.Unlock()
				if cr != nil {
					go cr.OnSyncChanged(context.Background())
				}
				return
			}
			if ev == "sync:status" {
				s.InvalidateCalendarHolidaysCache()
			}
			if s.ctrl != nil {
				s.ctrl.PushEvent(ev, payload)
			}
		},
	})
	s.syncEngine = eng
	s.codeReviewMu.Unlock()
	_ = eng.Init(context.Background())
	return eng
}

func (s *Service) ensureConnectManager() *connect.Manager {
	s.codeReviewMu.Lock()
	defer s.codeReviewMu.Unlock()
	if s.connect != nil {
		return s.connect
	}
	s.connect = connect.NewManager(connect.Options{
		Store: s.store,
		RPCFn: s.Call,
		SnapFn: func(ctx context.Context) (domain.Snapshot, error) {
			if s.sched != nil {
				return s.sched.Snapshot(ctx)
			}
			return domain.Snapshot{}, nil
		},
		EmitFn: func(ev string, payload any) {
			if s.ctrl != nil {
				s.ctrl.PushEvent(ev, payload)
			}
		},
	})
	conn := s.connect
	s.wireWidgetRefreshHint(conn)
	s.wireBootstrapMetaProvider(conn)
	s.wireFlushTaskBlobs(conn)
	s.wireRelayProfilePublish(conn)
	return conn
}

func (s *Service) ensureCodeReviewManager() *codereview.Manager {
	s.codeReviewMu.Lock()
	defer s.codeReviewMu.Unlock()
	if s.codeReview != nil {
		return s.codeReview
	}
	s.codeReview = codereview.NewManager(codereview.Options{
		Store: s.store,
		StationsFn: func() []domain.StationProbe {
			if s.sched != nil {
				return s.sched.StationProbesSnapshot()
			}
			return nil
		},
		EmitFn: func(ev string, payload any) {
			if s.ctrl != nil {
				s.ctrl.PushEvent(ev, payload)
			}
		},
	})
	return s.codeReview
}

func NewService(st *store.Store, sched *scheduler.Scheduler, ctrl *desktop.Controller, extraArgs []string, skipAutostartSync ...bool) *Service {
	skip := false
	if len(skipAutostartSync) > 0 {
		skip = skipAutostartSync[0]
	}
	svc := &Service{
		store:             st,
		sched:             sched,
		ctrl:              ctrl,
		upd:               updater.New(),
		extraArgs:         extraArgs,
		skipAutostartSync: skip,
	}
	if sched != nil {
		sched.SetRemoteAutomationTriggerFn(svc.triggerRemoteAutomation)
	}
	return svc
}

// Call routes frontend RPC actions to the backend domain services.
func (s *Service) Call(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	switch action {
	case "snapshot":
		return s.sched.Snapshot(ctx)

	case "getTaskDetail":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("任务 ID 不能为空")
		}
		tk, err := s.sched.TaskDetail(ctx, p.TaskID)
		if err != nil {
			return nil, err
		}
		if tk != nil && tk.ActiveCheckpoint == nil && tk.Status == domain.StatusNeedsMe {
			if remote, ok := s.resolveRemoteTaskOwner(ctx, tk.ID); ok {
				s.hydrateRemoteActiveCheckpoint(ctx, remote, tk)
			}
		}
		return map[string]any{"task": tk}, nil

	case "syncSources":
		sCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		sts := s.sched.SyncSources(sCtx)
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return sts, nil
		}
		return snap, nil

	case "refreshProbes":
		pCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		s.sched.RefreshProbes(pCtx)
		return s.sched.Snapshot(ctx)

	case "checkStationUpdates":
		var p struct {
			Force bool `json:"force"`
		}
		_ = json.Unmarshal(raw, &p)
		uCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		stations := s.sched.CheckStationUpdates(uCtx, p.Force)
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"stations": stations, "snapshot": snap}, nil

	case "installOrUpdateStation":
		var p struct {
			StationID domain.StationID `json:"stationId"`
			Mode      string           `json:"mode"` // install | update
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(string(p.StationID)) == "" {
			return nil, errors.New("工位 ID 不能为空")
		}
		aCtx, cancel := context.WithTimeout(context.Background(), 200*time.Second)
		defer cancel()
		res, err := s.sched.InstallOrUpdateStation(aCtx, p.StationID, p.Mode)
		if err != nil {
			return nil, err
		}
		if res.InstallerPath != "" {
			if err := desktop.OpenLocalFile(res.InstallerPath); err != nil {
				return nil, fmt.Errorf("安装包已下载至 %s，但自动拉起失败: %w", res.InstallerPath, err)
			}
		} else if res.OpenURL != "" {
			_ = desktop.OpenExternalURL(res.OpenURL)
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{
			"message":           res.Message,
			"openedUrl":         res.OpenURL,
			"launchedInstaller": res.InstallerPath != "",
			"snapshot":          snap,
		}, nil

	case "listSystemFonts":
		return map[string]any{"fonts": listSystemFonts()}, nil

	case "saveSettings":
		var incoming domain.AppSettings
		if err := json.Unmarshal(raw, &incoming); err != nil {
			return nil, err
		}
		var rawKeys map[string]json.RawMessage
		_ = json.Unmarshal(raw, &rawKeys)
		var prevCfg domain.AppSettings
		cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			prevCfg = *cur
			next := incoming
			if rawKeys != nil {
				if _, ok := rawKeys["dingTalkVoiceLearnEnabled"]; !ok {
					next.DingTalkVoiceLearnEnabled = cur.DingTalkVoiceLearnEnabled
				}
				if _, ok := rawKeys["dingTalkVoiceLearnIntervalHours"]; !ok {
					next.DingTalkVoiceLearnIntervalHours = cur.DingTalkVoiceLearnIntervalHours
				}
				if _, ok := rawKeys["shortcuts"]; !ok {
					next.Shortcuts = cur.Shortcuts
				}
			}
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
			if strings.TrimSpace(next.CloudAIAPIKey) == "" && next.HasCloudAIAPIKey {
				next.CloudAIAPIKey = cur.CloudAIAPIKey
			}
			next.HasCloudAIAPIKey = strings.TrimSpace(next.CloudAIAPIKey) != ""
			if strings.TrimSpace(string(next.RoleProfile)) != "" {
				next.RoleProfile = domain.NormalizeRoleProfile(string(next.RoleProfile))
			} else if cur.RoleProfile != "" {
				next.RoleProfile = cur.RoleProfile
			}
			if rawKeys != nil {
				if _, ok := rawKeys["defaultStreamView"]; !ok && strings.TrimSpace(cur.DefaultStreamView) != "" {
					next.DefaultStreamView = cur.DefaultStreamView
				}
			}
			next.DefaultStreamView = domain.NormalizeStreamViewMode(next.DefaultStreamView)
			if next.Features == nil {
				f := next.EffectiveFeatures()
				next.Features = &f
			}
			// Mark Dida365 feature migration complete whenever settings are explicitly saved so user toggles always persist.
			next.DidaFeatureMigrated = true
			// Preserve & normalize optional CodeReviewConfig; stamp EnabledAt on first activation so old MRs never flood.
			if next.CodeReview == nil && cur.CodeReview != nil {
				copied := *cur.CodeReview
				next.CodeReview = &copied
			}
			crNorm := domain.NormalizeCodeReviewConfig(next.CodeReview)
			if next.Features.CodeReview && !cur.EffectiveFeatures().CodeReview && strings.TrimSpace(crNorm.EnabledAt) == "" {
				crNorm.EnabledAt = time.Now().UTC().Format(time.RFC3339)
			}
			next.CodeReview = &crNorm
			if next.SplitMaxConcurrency < 1 {
				if cur.SplitMaxConcurrency > 0 {
					next.SplitMaxConcurrency = cur.SplitMaxConcurrency
				} else {
					next.SplitMaxConcurrency = 3
				}
			} else if next.SplitMaxConcurrency > 12 {
				next.SplitMaxConcurrency = 12
			}
			// Preserve custom split roles, member profiles & sync member aliases owned by dedicated RPCs so stale Settings modal drafts never overwrite concurrent edits
			next.SplitRoles = cur.SplitRoles
			next.SplitMemberProfiles = cur.SplitMemberProfiles
			next.SyncMemberAliases = cur.SyncMemberAliases
			if next.SplitRoleAssignees == nil && len(cur.SplitRoleAssignees) > 0 {
				next.SplitRoleAssignees = cur.SplitRoleAssignees
			}
			if next.SplitProjectRules == nil && len(cur.SplitProjectRules) > 0 {
				next.SplitProjectRules = cur.SplitProjectRules
			}
			if strings.TrimSpace(next.SplitGlobalRules) == "" && strings.TrimSpace(cur.SplitGlobalRules) != "" {
				next.SplitGlobalRules = cur.SplitGlobalRules
			}
			if strings.TrimSpace(next.SplitAmbiguityPolicy) == "" && strings.TrimSpace(cur.SplitAmbiguityPolicy) != "" {
				next.SplitAmbiguityPolicy = cur.SplitAmbiguityPolicy
			}
			// Never allow disabling all station capabilities when no custom agents are configured (prevents 0-station lockout).
			if !next.Features.CloudAIStation && !next.Features.CLIStations && len(next.CustomAgents) == 0 {
				next.Features.CloudAIStation = true
			}
			// Preserve masked per-station API keys (e.g. DeepSeek Harness override) & recompute HasAPIKey accurately
			if len(next.StationOverrides) > 0 {
				for k, v := range next.StationOverrides {
					if strings.TrimSpace(v.APIKey) == "" && v.HasAPIKey {
						if prevOv, ok := cur.StationOverrides[k]; ok {
							v.APIKey = prevOv.APIKey
						}
					}
					v.HasAPIKey = strings.TrimSpace(v.APIKey) != ""
					next.StationOverrides[k] = v
				}
			}
			// Preserve masked CustomAgent API keys, assign missing IDs, & recompute HasAPIKey accurately
			prevAgentsByID := make(map[string]domain.CustomAgentConfig, len(cur.CustomAgents))
			for _, pa := range cur.CustomAgents {
				prevAgentsByID[pa.ID] = pa
			}
			for i := range next.CustomAgents {
				if strings.TrimSpace(next.CustomAgents[i].ID) == "" {
					next.CustomAgents[i].ID = "ca_" + uuid.NewString()[:8]
				}
				if strings.TrimSpace(next.CustomAgents[i].APIKey) == "" && next.CustomAgents[i].HasAPIKey {
					if pa, ok := prevAgentsByID[next.CustomAgents[i].ID]; ok {
						next.CustomAgents[i].APIKey = pa.APIKey
					}
				}
				next.CustomAgents[i].HasAPIKey = strings.TrimSpace(next.CustomAgents[i].APIKey) != ""
			}
			// Preserve masked MCPServer Env / Headers, assign missing IDs, & recompute HasEnv/HasHeaders accurately
			prevMCPByID := make(map[string]domain.MCPServerConfig, len(cur.MCPServers))
			for _, pm := range cur.MCPServers {
				prevMCPByID[pm.ID] = pm
			}
			for i := range next.MCPServers {
				if strings.TrimSpace(next.MCPServers[i].ID) == "" {
					next.MCPServers[i].ID = "mcp_" + uuid.NewString()[:8]
				}
				if len(next.MCPServers[i].Env) == 0 && next.MCPServers[i].HasEnv {
					if pm, ok := prevMCPByID[next.MCPServers[i].ID]; ok {
						next.MCPServers[i].Env = pm.Env
					}
				}
				if len(next.MCPServers[i].Headers) == 0 && next.MCPServers[i].HasHeaders {
					if pm, ok := prevMCPByID[next.MCPServers[i].ID]; ok {
						next.MCPServers[i].Headers = pm.Headers
					}
				}
				next.MCPServers[i].HasEnv = len(next.MCPServers[i].Env) > 0
				next.MCPServers[i].HasHeaders = len(next.MCPServers[i].Headers) > 0
			}
			// Normalize & validate optional DefaultWorkspace and auto-register it into Repos
			if dw := strings.TrimSpace(next.DefaultWorkspace); dw != "" && dw != "__noncode__" {
				cleanDW := filepath.Clean(dw)
				info, stErr := os.Stat(cleanDW)
				if stErr != nil || !info.IsDir() {
					return fmt.Errorf("默认工作目录不存在或不是文件夹：%s", dw)
				}
				normDW := filepath.ToSlash(cleanDW)
				next.DefaultWorkspace = normDW
				_, gitErr := os.Stat(filepath.Join(cleanDW, ".git"))
				found := false
				for _, r := range next.Repos {
					if strings.EqualFold(r.Path, normDW) {
						found = true
						break
					}
				}
				if !found {
					next.Repos = append(next.Repos, domain.RepoEntry{Name: filepath.Base(cleanDW), Path: normDW, IsGit: gitErr == nil})
				}
			} else {
				next.DefaultWorkspace = dw
			}
			if next.Connect != nil {
				normConn := domain.NormalizeConnectConfig(next.Connect)
				next.Connect = &normConn
			}
			// Preserve server-owned DesktopWidget runtime bounds/state unless explicitly patched by dedicated widget RPCs
			// so stale Settings modal drafts never overwrite concurrent widget drags, locks, opacity, or enabled state.
			if cur.DesktopWidget != nil {
				mergedW := domain.NormalizeDesktopWidgetConfig(cur.DesktopWidget)
				if next.DesktopWidget != nil {
					if rawKeys != nil {
						if _, hasDW := rawKeys["desktopWidget"]; hasDW {
							mergedW.DueReminderEnabled = next.DesktopWidget.DueReminderEnabled
						}
					}
				}
				next.DesktopWidget = &mergedW
			} else {
				normWidget := domain.NormalizeDesktopWidgetConfig(next.DesktopWidget)
				next.DesktopWidget = &normWidget
			}
			if next.Sync != nil {
				if strings.TrimSpace(next.Sync.WebDAVPassword) == "" && cur.Sync != nil {
					next.Sync.WebDAVPassword = cur.Sync.WebDAVPassword
				}
				next.Sync.HasWebDAVPassword = strings.TrimSpace(next.Sync.WebDAVPassword) != ""
			} else if cur.Sync != nil {
				cp := *cur.Sync
				next.Sync = &cp
			}
			*cur = next
			return nil
		})
		if err != nil {
			return nil, err
		}
		s.invalidateSkillsCache()
		if s.sched != nil {
			s.sched.SetSplitMaxConcurrency(cfg.SplitMaxConcurrency)
		}
		prevSyncCreds := prevCfg.EffectiveSyncConfig().SyncCredentials
		nextSyncCreds := cfg.EffectiveSyncConfig().SyncCredentials
		if nextSyncCreds != prevSyncCreds {
			s.store.SetSyncCredentialsEnabled(nextSyncCreds)
			if nextSyncCreds {
				_ = s.store.EmitCredentialsSyncOp(ctx)
			}
		}
		if cr := s.currentCodeReviewManager(); cr != nil {
			cr.OnSettingsChanged()
		}
		if conn := s.currentConnectManager(); conn != nil {
			conn.OnSettingsChanged(ctx)
		}
		if eng := s.currentSyncEngine(); eng != nil {
			_ = eng.ReloadOptions(ctx)
			if nextSyncCreds && !prevSyncCreds {
				eng.NotifyLocalWrite()
			}
			if eng.IsEnabled() && prevCfg.EffectiveConnectConfig().Enabled != cfg.EffectiveConnectConfig().Enabled {
				go func(e *synceng.Engine) {
					pubCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					_ = e.PublishProfileNow(pubCtx)
				}(eng)
			}
		}
		if s.ctrl != nil {
			if cfg.MinimizeToTray != prevCfg.MinimizeToTray || cfg.CloseToTray != prevCfg.CloseToTray {
				s.ctrl.SetTrayBehavior(cfg.MinimizeToTray, cfg.CloseToTray)
			}
			if cfg.GlassEnabled != prevCfg.GlassEnabled || cfg.BlurStrength != prevCfg.BlurStrength || cfg.ColorMode != prevCfg.ColorMode || cfg.ThemeID != prevCfg.ThemeID {
				s.ctrl.ApplyVibrancy(cfg.GlassEnabled, cfg.BlurStrength, cfg.ColorMode)
				if cfg.DesktopWidget != nil && cfg.DesktopWidget.Enabled {
					s.ctrl.ApplyWidgetOptions(desktopWidgetOptionsFrom(*cfg.DesktopWidget, cfg.ColorMode))
				}
			}
			if strings.TrimSpace(cfg.QuickCaptureHotkey) != strings.TrimSpace(prevCfg.QuickCaptureHotkey) {
				s.ctrl.SetQuickCaptureHotkey(cfg.QuickCaptureHotkey)
			}
		}
		if !s.skipAutostartSync && !buildinfo.IsPortable() && (cfg.AutostartEnabled != prevCfg.AutostartEnabled || cfg.AutostartSilent != prevCfg.AutostartSilent) {
			_ = desktop.SetAutostart(cfg.AutostartEnabled, cfg.AutostartSilent, s.extraArgs)
		}
		stationPathChanged := false
		seenOv := make(map[domain.StationID]bool)
		for k, v := range cfg.StationOverrides {
			seenOv[k] = true
			pv := prevCfg.StationOverrides[k]
			if v.CustomPath != pv.CustomPath || v.CustomPort != pv.CustomPort || v.LaunchMode != pv.LaunchMode || v.Profile != pv.Profile {
				stationPathChanged = true
				break
			}
		}
		if !stationPathChanged {
			for k, pv := range prevCfg.StationOverrides {
				if !seenOv[k] && (pv.CustomPath != "" || pv.CustomPort != 0 || pv.LaunchMode != "" || pv.Profile != "") {
					stationPathChanged = true
					break
				}
			}
		}
		probesChanged := stationPathChanged ||
			cfg.EffectiveFeatures().CLIStations != prevCfg.EffectiveFeatures().CLIStations ||
			cfg.EffectiveFeatures().CloudAIStation != prevCfg.EffectiveFeatures().CloudAIStation ||
			cfg.EffectiveFeatures().Dida365 != prevCfg.EffectiveFeatures().Dida365 ||
			cfg.EffectiveFeatures().YunxiaoSource != prevCfg.EffectiveFeatures().YunxiaoSource ||
			cfg.CloudAIBaseURL != prevCfg.CloudAIBaseURL ||
			cfg.CloudAIAPIKey != prevCfg.CloudAIAPIKey ||
			cfg.CloudAIModel != prevCfg.CloudAIModel ||
			cfg.CloudAIProtocol != prevCfg.CloudAIProtocol ||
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
		// Always sync custom agents & dock visibility synchronously (<1ms) so the returned snapshot is immediately up-to-date.
		s.sched.RefreshCustomStationsFast(ctx)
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
		didaOn := cfg.EffectiveFeatures().Dida365
		didaEnabledNow := didaOn && !prevCfg.EffectiveFeatures().Dida365
		didaFiltersChanged := didaOn && (!reflect.DeepEqual(cfg.DidaIncludeLists, prevCfg.DidaIncludeLists) ||
			!reflect.DeepEqual(cfg.ExcludedDidaLists, prevCfg.ExcludedDidaLists) ||
			cfg.DidaIncludeInbox != prevCfg.DidaIncludeInbox ||
			!reflect.DeepEqual(cfg.DidaKinds, prevCfg.DidaKinds) ||
			!reflect.DeepEqual(cfg.DidaPriorities, prevCfg.DidaPriorities) ||
			!reflect.DeepEqual(cfg.DidaTags, prevCfg.DidaTags) ||
			cfg.DidaTimeRange != prevCfg.DidaTimeRange ||
			cfg.DidaStartDate != prevCfg.DidaStartDate ||
			cfg.DidaEndDate != prevCfg.DidaEndDate ||
			!reflect.DeepEqual(cfg.DidaStatuses, prevCfg.DidaStatuses))
		filtersChanged := didaEnabledNow || didaFiltersChanged ||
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
			go s.sched.PromoteQueue(context.Background())
		}
		s.sched.InvalidateDWSBinaryCache()
		s.sched.BumpStateVersion()
		return s.sched.Snapshot(ctx)

	case "startDidaOAuth":
		cfg, err := s.store.LoadSettings(ctx)
		if err != nil {
			return nil, err
		}
		ep := strings.TrimSpace(cfg.DidaEndpoint)
		if ep == "" {
			ep = "https://mcp.dida365.com"
		}
		res, err := sources.AuthorizeDidaOAuthWithHooks(ctx, ep, desktop.OpenExternalURL, func(authURL string, openErr error) {
			payload := map[string]any{"url": authURL}
			if openErr != nil {
				payload["openError"] = openErr.Error()
			}
			s.sched.EmitEvent("dida:oauth_url", payload)
		})
		if err != nil {
			return nil, err
		}
		if _, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			c.DidaEndpoint = ep
			c.DidaAuthMode = "oauth"
			c.DidaToken = res.AccessToken
			c.DidaRefreshToken = res.RefreshToken
			c.DidaTokenExpiresAt = res.ExpiresAt
			f := c.EffectiveFeatures()
			f.Dida365 = true
			c.Features = &f
			c.DidaFeatureMigrated = true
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

	case "cancelDidaOAuth":
		return map[string]bool{"cancelled": sources.CancelDidaOAuth()}, nil

	case "testSourceConnection":
		var p struct {
			SourceID string `json:"sourceId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		tCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		cfg, err := s.store.LoadSettings(tCtx)
		if err != nil {
			return nil, err
		}
		srcs, _ := probe.New().ProbeSources(tCtx, cfg)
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

	case "toggleStationDock":
		var p struct {
			StationID  domain.StationID `json:"stationId"`
			ShowInDock bool             `json:"showInDock"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if _, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			if domain.IsCustomStationID(p.StationID) {
				caID := domain.CustomAgentIDFromStation(p.StationID)
				for i := range c.CustomAgents {
					if c.CustomAgents[i].ID == caID {
						c.CustomAgents[i].ShowInDock = p.ShowInDock
						break
					}
				}
			} else {
				if c.StationOverrides == nil {
					c.StationOverrides = map[domain.StationID]domain.StationOverride{}
				}
				ov := c.StationOverrides[p.StationID]
				ov.StationID = p.StationID
				ov.HiddenInDock = !p.ShowInDock
				c.StationOverrides[p.StationID] = ov
			}
			return nil
		}); err != nil {
			return nil, err
		}
		s.sched.RefreshCustomStationsFast(ctx)
		return s.sched.Snapshot(ctx)

	case "testCustomAgent":
		var ca domain.CustomAgentConfig
		if err := json.Unmarshal(raw, &ca); err != nil {
			return nil, err
		}
		if strings.TrimSpace(ca.APIKey) == "" && ca.HasAPIKey && strings.TrimSpace(ca.ID) != "" {
			if cfg, err := s.store.LoadSettings(ctx); err == nil {
				for _, saved := range cfg.CustomAgents {
					if saved.ID == ca.ID {
						ca.APIKey = saved.APIKey
						break
					}
				}
			}
		}
		start := time.Now()
		tCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		reply, err := agents.RunCustomAgentSingleTurn(tCtx, ca, "You are a connectivity check. Reply briefly with OK.", "Ping", 0.1)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"ok":        true,
			"reply":     reply,
			"latencyMs": time.Since(start).Milliseconds(),
		}, nil

	case "discoverLocalMCPs":
		cfg, err := s.store.LoadSettings(ctx)
		if err != nil {
			return nil, err
		}
		previews, _ := probe.DiscoverLocalMCPConfigs(cfg.MCPServers)
		return map[string]any{"servers": previews}, nil

	case "importLocalMCPs":
		var p struct {
			Keys []string `json:"keys"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if len(p.Keys) == 0 {
			return nil, errors.New("请先选择要导入的 MCP 服务")
		}
		imported := 0
		if _, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			_, fullMap := probe.DiscoverLocalMCPConfigs(c.MCPServers)
			existingByName := make(map[string]int, len(c.MCPServers))
			for i, ex := range c.MCPServers {
				existingByName[strings.ToLower(strings.TrimSpace(ex.Name))] = i
			}
			for _, key := range p.Keys {
				srv, ok := fullMap[key]
				if !ok {
					continue
				}
				srv.ID = "mcp_" + uuid.NewString()[:8]
				srv.Enabled = true
				if idx, dup := existingByName[strings.ToLower(strings.TrimSpace(srv.Name))]; dup {
					srv.ID = c.MCPServers[idx].ID
					c.MCPServers[idx] = srv
				} else {
					existingByName[strings.ToLower(strings.TrimSpace(srv.Name))] = len(c.MCPServers)
					c.MCPServers = append(c.MCPServers, srv)
				}
				imported++
			}
			return nil
		}); err != nil {
			return nil, err
		}
		s.sched.RefreshCustomStationsFast(ctx)
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"imported": imported, "snapshot": snap}, nil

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
		s.invalidateSkillsCache()
		s.sched.BumpStateVersion()
		return s.sched.Snapshot(ctx)

	case "pickDefaultWorkspace":
		if s.ctrl == nil {
			return nil, errors.New("当前无桌面窗口控制器")
		}
		dir, err := s.ctrl.PickFolder(ctx, "选择默认工作目录（支持普通工作区或 Git 仓库）")
		if err != nil || dir == "" {
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{"path": "", "snapshot": snap}, nil
		}
		norm := filepath.ToSlash(filepath.Clean(dir))
		_, gitErr := os.Stat(filepath.Join(dir, ".git"))
		if _, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			c.DefaultWorkspace = norm
			for _, r := range c.Repos {
				if strings.EqualFold(r.Path, norm) {
					return nil
				}
			}
			c.Repos = append(c.Repos, domain.RepoEntry{Name: filepath.Base(dir), Path: norm, IsGit: gitErr == nil})
			return nil
		}); err != nil {
			return nil, err
		}
		s.invalidateSkillsCache()
		s.sched.BumpStateVersion()
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"path": norm, "snapshot": snap}, nil

	case "setDefaultWorkspace":
		var p struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		dw := strings.TrimSpace(p.Path)
		if dw != "" && dw != "__noncode__" {
			cleanDW := filepath.Clean(dw)
			info, stErr := os.Stat(cleanDW)
			if stErr != nil || !info.IsDir() {
				return nil, fmt.Errorf("默认工作目录不存在或不是文件夹：%s", dw)
			}
			norm := filepath.ToSlash(cleanDW)
			_, gitErr := os.Stat(filepath.Join(cleanDW, ".git"))
			_, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
				c.DefaultWorkspace = norm
				for _, r := range c.Repos {
					if strings.EqualFold(r.Path, norm) {
						return nil
					}
				}
				c.Repos = append(c.Repos, domain.RepoEntry{Name: filepath.Base(cleanDW), Path: norm, IsGit: gitErr == nil})
				return nil
			})
			if err != nil {
				return nil, err
			}
			s.invalidateSkillsCache()
		} else {
			if _, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
				c.DefaultWorkspace = dw
				return nil
			}); err != nil {
				return nil, err
			}
		}
		s.sched.BumpStateVersion()
		return s.sched.Snapshot(ctx)

	case "removeRepo":
		var p struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Path) == "" {
			return nil, errors.New("目录路径不能为空")
		}
		norm := filepath.ToSlash(filepath.Clean(strings.TrimSpace(p.Path)))
		_, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			next := make([]domain.RepoEntry, 0, len(c.Repos))
			for _, r := range c.Repos {
				if !strings.EqualFold(r.Path, norm) && !strings.EqualFold(r.Path, p.Path) {
					next = append(next, r)
				}
			}
			c.Repos = next
			if strings.EqualFold(c.DefaultWorkspace, norm) || strings.EqualFold(c.DefaultWorkspace, p.Path) {
				c.DefaultWorkspace = ""
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		s.invalidateSkillsCache()
		s.sched.BumpStateVersion()
		return s.sched.Snapshot(ctx)

	case "updateRepoMeta":
		var p struct {
			Path             string  `json:"path"`
			Description      *string `json:"description"`
			ExcludeFromSplit *bool   `json:"excludeFromSplit"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Path) == "" {
			return nil, errors.New("目录路径不能为空")
		}
		norm := filepath.ToSlash(filepath.Clean(strings.TrimSpace(p.Path)))
		_, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			for i := range c.Repos {
				rNorm := filepath.ToSlash(filepath.Clean(strings.TrimSpace(c.Repos[i].Path)))
				if strings.EqualFold(rNorm, norm) || strings.EqualFold(c.Repos[i].Path, p.Path) {
					if p.Description != nil {
						c.Repos[i].Description = strings.TrimSpace(*p.Description)
					}
					if p.ExcludeFromSplit != nil {
						c.Repos[i].ExcludeFromSplit = *p.ExcludeFromSplit
					}
					return nil
				}
			}
			return errors.New("未找到对应的已登记仓库")
		})
		if err != nil {
			return nil, err
		}
		s.sched.BumpStateVersion()
		return s.sched.Snapshot(ctx)

	case "savePromptTemplates":
		var p struct {
			Templates []domain.PromptTemplate `json:"templates"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		cleaned := make([]domain.PromptTemplate, 0, len(p.Templates))
		seenSlash := make(map[string]struct{}, len(p.Templates))
		for _, tpl := range p.Templates {
			lbl := strings.TrimSpace(tpl.Label)
			txt := strings.TrimSpace(tpl.Text)
			if txt == "" {
				continue
			}
			if lbl == "" {
				firstLine := strings.TrimSpace(strings.Split(txt, "\n")[0])
				if firstLine == "" {
					firstLine = txt
				}
				r := []rune(firstLine)
				if len(r) > 14 {
					lbl = string(r[:14]) + "…"
				} else {
					lbl = firstLine
				}
			}
			slash := strings.TrimSpace(tpl.Slash)
			slash = strings.TrimLeft(slash, "/\\")
			slash = strings.Join(strings.Fields(slash), "")
			if sr := []rune(slash); len(sr) > 24 {
				slash = string(sr[:24])
			}
			if slash != "" {
				lowSlash := strings.ToLower(slash)
				if _, dup := seenSlash[lowSlash]; dup {
					slash = ""
				} else {
					seenSlash[lowSlash] = struct{}{}
				}
			}
			cat := strings.TrimSpace(tpl.Category)
			if cr := []rune(cat); len(cr) > 12 {
				cat = string(cr[:12])
			}
			cleaned = append(cleaned, domain.PromptTemplate{
				Label:    lbl,
				Slash:    slash,
				Category: cat,
				Pinned:   tpl.Pinned,
				Text:     txt,
			})
			if len(cleaned) >= 50 {
				break
			}
		}
		if _, err := s.store.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			c.PromptTemplates = cleaned
			return nil
		}); err != nil {
			return nil, err
		}
		s.sched.BumpStateVersion()
		return s.sched.Snapshot(ctx)

	case "togglePinTask":
		var p struct {
			TaskID string `json:"taskId"`
			Pinned *bool  `json:"pinned"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("任务 ID 不能为空")
		}
		val, err := s.sched.SetTaskPinned(ctx, p.TaskID, p.Pinned)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"pinned": val, "taskId": strings.TrimSpace(p.TaskID), "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"pinned": val, "snapshot": snap}, nil

	case "toggleStarTask":
		var p struct {
			TaskID  string `json:"taskId"`
			Starred *bool  `json:"starred"`
			Lean    bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("任务 ID 不能为空")
		}
		val, err := s.sched.SetTaskStarred(ctx, p.TaskID, p.Starred)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"starred": val, "taskId": strings.TrimSpace(p.TaskID), "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"starred": val, "snapshot": snap}, nil

	case "batchTransitionTasks":
		var p struct {
			TaskIDs    []string `json:"taskIds"`
			StatusID   string   `json:"statusId"`
			StatusName string   `json:"statusName"`
			SyncRemote bool     `json:"syncRemote"`
			Note       string   `json:"note"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || len(p.TaskIDs) == 0 {
			return nil, errors.New("未选择要批量流转的任务")
		}
		s.bestEffortAbortRemoteActiveTasks(ctx, p.TaskIDs)
		succeeded, errs := s.sched.CloseTasksBatchWithStatus(ctx, p.TaskIDs, p.Note, p.SyncRemote, p.StatusID, p.StatusName)
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"succeeded": succeeded, "total": len(p.TaskIDs), "errors": errs, "snapshot": snap}, nil

	case "createLocalTask":
		var p struct {
			Title        string                   `json:"title"`
			Description  string                   `json:"description"`
			StartAt      string                   `json:"startAt"`
			Due          string                   `json:"due"`
			Priority     int                      `json:"priority"`
			IsCodeTask   bool                     `json:"isCodeTask"`
			TargetSource string                   `json:"targetSource"` // local | dida365 | yunxiao
			ProjectID    string                   `json:"projectId"`
			Tags         []string                 `json:"tags"`
			RepoPath     string                   `json:"repoPath"`
			SyncKey      string                   `json:"syncKey"`
			Attachments  []domain.AttachmentInput `json:"attachments"`
			FilePaths    []string                 `json:"filePaths"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if sk := strings.TrimSpace(p.SyncKey); sk != "" && s.store != nil {
			if existID, rErr := s.store.ResolveTaskIDBySyncKey(ctx, sk); rErr == nil && strings.TrimSpace(existID) != "" {
				return s.sched.Snapshot(ctx)
			}
		}
		if len(p.Attachments)+len(p.FilePaths) > 20 {
			return nil, errors.New("单次最多附加 20 个文件或截图")
		}
		title := strings.TrimSpace(p.Title)
		if title == "" {
			if len(p.Attachments) > 0 && strings.TrimSpace(p.Attachments[0].Name) != "" {
				title = "附件任务 · " + strings.TrimSpace(p.Attachments[0].Name)
			} else if len(p.FilePaths) > 0 && strings.TrimSpace(p.FilePaths[0]) != "" {
				title = "附件任务 · " + filepath.Base(strings.TrimSpace(p.FilePaths[0]))
			}
		}
		resolvedPaths := make([]string, 0, len(p.FilePaths))
		for _, fp := range p.FilePaths {
			fp = strings.TrimSpace(fp)
			if fp == "" {
				continue
			}
			absPath, aErr := s.resolveAllowedLocalFile(ctx, fp, "")
			if aErr != nil {
				return nil, aErr
			}
			resolvedPaths = append(resolvedPaths, absPath)
		}
		created, err := s.sched.CreateTaskWithSyncKey(ctx, p.TargetSource, title, p.Description, p.Due, p.ProjectID, p.Priority, p.IsCodeTask, p.SyncKey)
		if err != nil {
			return nil, err
		}
		if created != nil && strings.TrimSpace(p.StartAt) != "" {
			if updated, uErr := s.store.UpdateTask(ctx, created.ID, func(cur *domain.Task) (bool, error) {
				cur.StartAt = strings.TrimSpace(p.StartAt)
				return true, nil
			}); uErr == nil && updated != nil {
				created = updated
				s.sched.BumpStateVersion()
			}
		}
		if created != nil && (len(p.Tags) > 0 || strings.TrimSpace(p.RepoPath) != "") {
			_, _ = s.sched.UpdateTaskMetaExtras(ctx, created.ID, p.Tags, strings.TrimSpace(p.RepoPath))
		}
		var createdAttachments []domain.Attachment
		if created != nil {
			for _, att := range p.Attachments {
				if strings.TrimSpace(att.DataBase64) == "" {
					continue
				}
				savedAtt, aErr := s.sched.AttachBytes(ctx, created.ID, att, false)
				if aErr != nil {
					return nil, aErr
				}
				createdAttachments = append(createdAttachments, savedAtt)
			}
			for _, absPath := range resolvedPaths {
				savedAtt, aErr := s.sched.AttachFileWithMode(ctx, created.ID, absPath, false)
				if aErr != nil {
					return nil, aErr
				}
				createdAttachments = append(createdAttachments, savedAtt)
			}
		}
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return snap, err
		}
		if created != nil && len(createdAttachments) > 0 {
			for i := range snap.Tasks {
				if snap.Tasks[i].ID == created.ID && len(snap.Tasks[i].Attachments) == 0 {
					snap.Tasks[i].Attachments = createdAttachments
					break
				}
			}
		}
		return snap, nil

	case "getTaskScreen":
		var p struct {
			TaskID   string `json:"taskId"`
			SinceSeq uint64 `json:"sinceSeq"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("taskId 不能为空")
		}
		tid := strings.TrimSpace(p.TaskID)
		remote, ok, probedPeers := s.resolveOrDiscoverRemoteTaskOwnerDetailed(ctx, tid)
		if ok {
			return s.getRemoteTaskScreen(ctx, remote, p.SinceSeq), nil
		}
		var scr string
		var seq uint64
		isIncomingRPC := connect.IsIncomingPeerRPC(ctx) || connect.IsIncomingConnectRPC(ctx)
		if isIncomingRPC {
			scr, seq = s.sched.GetLiveOrStoredScreenReadOnly(ctx, tid)
		} else {
			scr, seq = s.sched.GetLiveOrStoredScreenWithSeq(ctx, tid)
		}
		var tk *domain.Task
		live := false
		if s.store != nil {
			if meta, tErr := s.store.GetTaskMeta(ctx, tid); tErr == nil && meta != nil {
				tk = meta
				if meta.Status == domain.StatusRunning || meta.Status == domain.StatusNeedsMe {
					live = true
				}
			}
		}
		if isIncomingRPC && p.SinceSeq > 0 && seq > 0 && seq == p.SinceSeq && strings.TrimSpace(scr) != "" {
			return map[string]any{"taskId": tid, "unchanged": true, "seq": seq, "live": live}, nil
		}
		if strings.TrimSpace(scr) == "" && !isIncomingRPC && !probedPeers && tk != nil {
			hasExecHistory := taskHasExecutionIndicator(tk) ||
				tk.Status == domain.StatusReview ||
				tk.Status == domain.StatusRunning ||
				tk.Status == domain.StatusNeedsMe ||
				tk.Status == domain.StatusPaused ||
				tk.Status == domain.StatusFailed ||
				tk.Status == domain.StatusShelved
			if hasExecHistory {
				if peerRes, ok := s.fetchScreenFromOnlinePeers(ctx, tid, tk); ok {
					return peerRes, nil
				}
			}
		}
		return map[string]any{"taskId": tid, "screen": scr, "dockScreen": "", "seq": seq, "live": live}, nil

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
		var extra struct {
			ForceLocal bool `json:"forceLocal"`
		}
		_ = json.Unmarshal(raw, &extra)
		targetHostID, targetHostName, syncKeys, isRemote, routeErr := s.resolveRemoteDispatchTarget(ctx, req, extra.ForceLocal)
		if routeErr != nil {
			return nil, routeErr
		}
		if isRemote {
			s.ensureTasksAndAttachmentsSyncedToPeer(ctx, targetHostID, req.TaskIDs, syncKeys)
			s.stageDispatchInlinePromptPathsForRemotePeer(ctx, &req, targetHostID, req.TaskIDs, syncKeys)
			payload := s.buildRemoteDispatchPayload(ctx, req, targetHostID, syncKeys)
			resp, err := s.callRemoteOwnerAction(ctx, targetHostID, "mobile.dispatchTask", payload, 25*time.Second)
			if err != nil {
				return nil, err
			}
			var taskObj any
			if mp, ok := resp.Data.(map[string]any); ok {
				taskObj = mp["task"]
			}
			if strings.EqualFold(strings.TrimSpace(req.Strategy), "merge") && len(req.TaskIDs) > 1 {
				if mirrored, ok := s.mirrorRemoteMergedBatchLocally(ctx, taskObj, req.TaskIDs, syncKeys, targetHostID, targetHostName); ok && mirrored != nil {
					taskObj = mirrored
				} else {
					s.stampLocalTasksAfterRemoteDispatch(ctx, req.TaskIDs, req.Strategy, targetHostID, targetHostName, req.StationID, resp.Data)
				}
			} else {
				s.stampLocalTasksAfterRemoteDispatch(ctx, req.TaskIDs, req.Strategy, targetHostID, targetHostName, req.StationID, resp.Data)
				if len(req.TaskIDs) == 1 {
					if taskObj != nil {
						taskObj = s.normalizeRemoteTaskForLocalUI(ctx, req.TaskIDs[0], taskObj)
					} else if s.store != nil {
						if tk, tErr := s.store.GetTaskMeta(ctx, req.TaskIDs[0]); tErr == nil && tk != nil {
							taskObj = tk
						}
					}
				}
			}
			snap, err := s.sched.Snapshot(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"task":           taskObj,
				"snapshot":       snap,
				"remoteHostId":   targetHostID,
				"remoteHostName": targetHostName,
			}, nil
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

	case "scheduleDispatch":
		var p struct {
			TaskID   string                 `json:"taskId"`
			RunAt    string                 `json:"runAt"`
			Dispatch domain.DispatchRequest `json:"dispatch"`
			Lean     bool                   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		runAt, err := scheduler.ParseFlexibleScheduleTime(p.RunAt)
		if err != nil {
			return nil, err
		}
		remoteSchedHostID := ""
		if rawTarget := strings.TrimSpace(p.Dispatch.TargetHostID); rawTarget != "" {
			resID, _, isSelf := s.resolveTargetHostIdentity(ctx, rawTarget)
			if !isSelf && resID != "" {
				p.Dispatch.TargetHostID = resID
				remoteSchedHostID = resID
				if p.Dispatch.IsCodeTask && strings.TrimSpace(p.Dispatch.RepoCanonicalID) == "" && strings.TrimSpace(p.Dispatch.RepoPath) != "" && strings.TrimSpace(p.Dispatch.RepoPath) != "__noncode__" {
					if cid := s.resolveRepoCanonicalIDForPath(ctx, "", p.Dispatch.RepoPath); cid != "" {
						p.Dispatch.RepoCanonicalID = cid
					}
				}
			} else if isSelf {
				p.Dispatch.TargetHostID = resID
			}
		}
		task, err := s.sched.ScheduleDispatch(ctx, p.TaskID, runAt, p.Dispatch)
		if err != nil {
			return nil, err
		}
		if remoteSchedHostID != "" {
			s.pushHotOpsToPeer(ctx, remoteSchedHostID)
		}
		if p.Lean {
			return map[string]any{"task": task, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "cancelScheduledDispatch":
		var p struct {
			TaskID string `json:"taskId"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		prevTargetHost := ""
		if s.store != nil {
			if cur, gErr := s.store.GetTaskMeta(ctx, p.TaskID); gErr == nil && cur != nil {
				prevTargetHost = strings.TrimSpace(cur.TargetHostID)
				if prevTargetHost == "" && cur.ScheduledDispatch != nil {
					prevTargetHost = strings.TrimSpace(cur.ScheduledDispatch.TargetHostID)
				}
			}
		}
		task, err := s.sched.CancelScheduledDispatch(ctx, p.TaskID)
		if err != nil {
			return nil, err
		}
		if prevTargetHost != "" {
			if resID, _, isSelf := s.resolveTargetHostIdentity(ctx, prevTargetHost); !isSelf && resID != "" {
				s.pushHotOpsToPeer(ctx, resID)
			}
		}
		if p.Lean {
			return map[string]any{"task": task, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		return s.sched.Snapshot(ctx)

	case "updateTaskRunConfig":
		var req domain.UpdateTaskRunConfigRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, req.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.updateTaskRunConfig", map[string]any{
				"taskId":   remote.TaskID,
				"syncKey":  remote.SyncKey,
				"model":    req.Model,
				"effort":   req.Effort,
				"mode":     req.PermissionMode,
				"sandbox":  req.Sandbox,
				"applyNow": req.ApplyNow,
			}, 20*time.Second)
			if err != nil {
				return nil, err
			}
			var remoteTask any
			if mp, ok := resp.Data.(map[string]any); ok {
				remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
			}
			snap, err := s.sched.Snapshot(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"task":           remoteTask,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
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

	case "adoptExternalSession":
		var req domain.AdoptExternalSessionRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return s.sched.AdoptExternalSession(ctx, req)

	case "syncDesktopSession":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.syncDesktopSession", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
			}, 20*time.Second)
			if err != nil {
				return nil, err
			}
			var remoteTask any
			hint := ""
			if mp, ok := resp.Data.(map[string]any); ok {
				remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
				if hv, ok := mp["hint"].(string); ok {
					hint = hv
				}
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"task":           remoteTask,
				"hint":           hint,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		sCtx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
		defer cancel()
		task, hint, err := s.sched.SyncDesktopSession(sCtx, p.TaskID)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "hint": hint, "snapshot": snap}, nil

	case "notifyFocusTask":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		tid := strings.TrimSpace(p.TaskID)
		if s.ctrl != nil {
			if tid != "" {
				s.ctrl.MarkVisible()
			}
			s.ctrl.SetFocusedTask(tid)
		}
		s.sched.SetFocusedTask(ctx, tid)
		s.syncRemoteScreenStreamForFocus(ctx, tid)
		return map[string]bool{"ok": true}, nil

	case "setVisibleTasks":
		var p struct {
			TaskIDs []string `json:"taskIds"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		s.sched.SetVisibleTasks(ctx, p.TaskIDs)
		return map[string]bool{"ok": true}, nil

	case "sendTerminalInput":
		var p struct {
			TaskID    string `json:"taskId"`
			Text      string `json:"text"`
			Enter     bool   `json:"enter"`
			Interrupt bool   `json:"interrupt"`
			Raw       bool   `json:"raw"`
			Immediate bool   `json:"immediate"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			s.ensureRemoteScreenStream(ctx, remote)
			if connMgr := s.currentConnectManager(); connMgr != nil {
				connMgr.PokeRemoteTaskScreenWatch(remote.TaskID)
			}
			payload := map[string]any{
				"taskId":    remote.TaskID,
				"syncKey":   remote.SyncKey,
				"text":      p.Text,
				"enter":     p.Enter,
				"interrupt": p.Interrupt,
				"raw":       p.Raw,
				"immediate": p.Immediate,
			}
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.sendTerminalInput", payload, 35*time.Second)
			if err != nil {
				return nil, err
			}
			screen := ""
			var seq uint64
			if mp, ok := resp.Data.(map[string]any); ok {
				if sv, ok := mp["screen"].(string); ok {
					screen = sv
				}
				switch v := mp["seq"].(type) {
				case uint64:
					seq = v
				case int64:
					if v > 0 {
						seq = uint64(v)
					}
				case int:
					if v > 0 {
						seq = uint64(v)
					}
				case float64:
					if v > 0 {
						seq = uint64(v)
					}
				case json.Number:
					if iv, nErr := v.Int64(); nErr == nil && iv > 0 {
						seq = uint64(iv)
					}
				}
			}
			out := map[string]any{
				"ok":             true,
				"screen":         screen,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}
			if seq > 0 {
				out["seq"] = seq
			}
			return out, nil
		}
		verBefore := s.sched.CurrentStateVersion()
		tCtx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		screen, err := s.sched.SendTerminalInputWithOpts(tCtx, p.TaskID, p.Text, p.Enter, p.Interrupt, p.Raw, p.Immediate)
		if err != nil {
			return nil, err
		}
		var seq uint64
		if screen != "" {
			if connect.IsIncomingPeerRPC(ctx) || connect.IsIncomingConnectRPC(ctx) {
				_, seq = s.sched.GetLiveOrStoredScreenReadOnly(ctx, p.TaskID)
			} else if alignedScr, alignedSeq := s.sched.GetLiveOrStoredScreenWithSeq(ctx, p.TaskID); alignedScr != "" {
				screen = alignedScr
				seq = alignedSeq
			}
		}
		resp := map[string]any{"ok": true, "screen": screen, "seq": seq}
		if verAfter := s.sched.CurrentStateVersion(); verAfter > verBefore {
			if tk, tErr := s.store.GetTaskMeta(ctx, p.TaskID); tErr == nil && tk != nil {
				resp["task"] = tk
				resp["stateVersion"] = verAfter
			}
		}
		return resp, nil

	case "loadTerminalHistory":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("任务 ID 不能为空")
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, rErr := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.loadTerminalHistory", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
			}, 15*time.Second)
			if rErr != nil {
				if !isPeerUnreachable(rErr) {
					return nil, rErr
				}
			} else {
				scr := ""
				if mp, ok := resp.Data.(map[string]any); ok {
					scr, _ = mp["screen"].(string)
				}
				if s.store != nil && strings.TrimSpace(scr) != "" {
					_ = s.store.SaveTaskScreen(ctx, p.TaskID, scr)
				}
				return map[string]any{
					"ok":             true,
					"screen":         scr,
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
		}
		tCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		screen, err := s.sched.LoadTerminalHistory(tCtx, p.TaskID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "screen": screen}, nil

	case "ptyAttach":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("任务 ID 不能为空")
		}
		return s.sched.AttachPTY(ctx, p.TaskID)

	case "ptyInput":
		var p struct {
			TaskID   string `json:"taskId"`
			Data     string `json:"data"`
			IsBase64 bool   `json:"isBase64"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("参数无效")
		}
		verBefore := s.sched.CurrentStateVersion()
		if err := s.sched.WritePTYInput(ctx, p.TaskID, p.Data, p.IsBase64); err != nil {
			return nil, err
		}
		resp := map[string]any{"ok": true}
		if verAfter := s.sched.CurrentStateVersion(); verAfter > verBefore {
			if tk, tErr := s.store.GetTaskMeta(ctx, p.TaskID); tErr == nil && tk != nil {
				resp["task"] = tk
				resp["stateVersion"] = verAfter
			}
		}
		return resp, nil

	case "ptyResize":
		var p struct {
			TaskID string `json:"taskId"`
			Cols   int    `json:"cols"`
			Rows   int    `json:"rows"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("参数无效")
		}
		if err := s.sched.ResizePTY(ctx, p.TaskID, p.Cols, p.Rows); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil

	case "listLocalSkills":
		skills := s.discoverLocalSkills(ctx)
		return map[string]any{"skills": skills}, nil

	case "replyCheckpoint":
		var p struct {
			TaskID      string                   `json:"taskId"`
			Options     []string                 `json:"options"`
			Answer      string                   `json:"answer"`
			Attachments []domain.AttachmentInput `json:"attachments"`
			Lean        bool                     `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			answerText := p.Answer
			if strings.TrimSpace(answerText) != "" {
				localRepo := s.resolveLocalRepoPathForInlineRewrite(ctx, "", "", remote.TaskID)
				if rewritten, n := s.stageInlinePromptPathsForRemotePeer(ctx, remote.OwnerHostID, remote.TaskID, remote.SyncKey, answerText, localRepo); n > 0 {
					answerText = rewritten
				}
			}
			payload := map[string]any{
				"taskId":      remote.TaskID,
				"syncKey":     remote.SyncKey,
				"options":     p.Options,
				"answer":      answerText,
				"attachments": p.Attachments,
			}
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.replyCheckpoint", payload, 20*time.Second)
			if err != nil {
				return nil, err
			}
			return s.snapshotAfterRemoteOwnerAction(ctx, p.TaskID, resp.Data, domain.StatusRunning, false)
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
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "sendSteer":
		var p struct {
			TaskID       string                   `json:"taskId"`
			Text         string                   `json:"text"`
			Attachments  []domain.AttachmentInput `json:"attachments"`
			Immediate    bool                     `json:"immediate"`
			ReturnDetail bool                     `json:"returnDetail"`
			Lean         bool                     `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			steerText := p.Text
			if strings.TrimSpace(steerText) != "" {
				localRepo := s.resolveLocalRepoPathForInlineRewrite(ctx, "", "", remote.TaskID)
				if rewritten, n := s.stageInlinePromptPathsForRemotePeer(ctx, remote.OwnerHostID, remote.TaskID, remote.SyncKey, steerText, localRepo); n > 0 {
					steerText = rewritten
				}
			}
			payload := map[string]any{
				"taskId":       remote.TaskID,
				"syncKey":      remote.SyncKey,
				"text":         steerText,
				"attachments":  p.Attachments,
				"immediate":    p.Immediate,
				"returnDetail": p.ReturnDetail || p.Lean,
			}
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.sendSteer", payload, 20*time.Second)
			if err != nil {
				return nil, err
			}
			if p.ReturnDetail || p.Lean {
				var tk any
				if mp, ok := resp.Data.(map[string]any); ok {
					tk = mp["task"]
				}
				if tk != nil {
					tk = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, tk)
				} else {
					tk, _ = s.sched.TaskDetail(ctx, remote.TaskID)
				}
				return map[string]any{
					"ok":             true,
					"task":           tk,
					"stateVersion":   s.sched.CurrentStateVersion(),
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			return s.sched.Snapshot(ctx)
		}
		if len(p.Attachments) > 0 {
			if _, err := s.sched.SendSteerWithAttachmentsOpts(ctx, p.TaskID, p.Text, p.Attachments, p.Immediate); err != nil {
				return nil, err
			}
		} else {
			if err := s.sched.SendSteerWithOpts(ctx, p.TaskID, p.Text, p.Immediate); err != nil {
				return nil, err
			}
		}
		if p.ReturnDetail || p.Lean {
			tk, _ := s.sched.TaskDetail(ctx, p.TaskID)
			return map[string]any{"ok": true, "task": tk, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		return s.sched.Snapshot(ctx)

	case "enqueueTaskMessage":
		var p struct {
			TaskID       string                   `json:"taskId"`
			Text         string                   `json:"text"`
			Attachments  []domain.AttachmentInput `json:"attachments"`
			ReturnDetail bool                     `json:"returnDetail"`
			Lean         bool                     `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			queuedText := p.Text
			if strings.TrimSpace(queuedText) != "" {
				localRepo := s.resolveLocalRepoPathForInlineRewrite(ctx, "", "", remote.TaskID)
				if rewritten, n := s.stageInlinePromptPathsForRemotePeer(ctx, remote.OwnerHostID, remote.TaskID, remote.SyncKey, queuedText, localRepo); n > 0 {
					queuedText = rewritten
				}
			}
			payload := map[string]any{
				"taskId":       remote.TaskID,
				"syncKey":      remote.SyncKey,
				"text":         queuedText,
				"attachments":  p.Attachments,
				"returnDetail": p.ReturnDetail || p.Lean,
			}
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.enqueueMessage", payload, 20*time.Second)
			if err != nil {
				return nil, err
			}
			if p.ReturnDetail || p.Lean {
				var tk any
				if mp, ok := resp.Data.(map[string]any); ok {
					tk = mp["task"]
				}
				if tk != nil {
					tk = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, tk)
				} else {
					tk, _ = s.sched.TaskDetail(ctx, remote.TaskID)
				}
				return map[string]any{
					"ok":             true,
					"task":           tk,
					"stateVersion":   s.sched.CurrentStateVersion(),
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			return s.sched.Snapshot(ctx)
		}
		if _, err := s.sched.EnqueueMessage(ctx, p.TaskID, p.Text, p.Attachments); err != nil {
			return nil, err
		}
		if p.ReturnDetail || p.Lean {
			tk, _ := s.sched.TaskDetail(ctx, p.TaskID)
			return map[string]any{"ok": true, "task": tk, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		return s.sched.Snapshot(ctx)

	case "removeQueuedMessage":
		var p struct {
			TaskID string `json:"taskId"`
			MsgID  string `json:"msgId"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.removeQueuedMessage", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
				"msgId":   p.MsgID,
				"lean":    true,
			}, 15*time.Second)
			if err != nil {
				return nil, err
			}
			s.triggerFastPeerSyncPull()
			if p.Lean {
				var remoteTask any
				if mp, ok := resp.Data.(map[string]any); ok {
					remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
				}
				if remoteTask == nil {
					remoteTask, _ = s.sched.TaskDetail(ctx, p.TaskID)
				}
				return map[string]any{
					"task":           remoteTask,
					"stateVersion":   s.sched.CurrentStateVersion(),
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			return s.sched.Snapshot(ctx)
		}
		if _, err := s.sched.RemoveQueuedMessage(ctx, p.TaskID, p.MsgID); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "sendQueuedMessageNow":
		var p struct {
			TaskID string `json:"taskId"`
			MsgID  string `json:"msgId"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.sendQueuedMessageNow", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
				"msgId":   p.MsgID,
				"lean":    true,
			}, 35*time.Second)
			if err != nil {
				return nil, err
			}
			s.triggerFastPeerSyncPull()
			if p.Lean {
				var remoteTask any
				if mp, ok := resp.Data.(map[string]any); ok {
					remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
				}
				if remoteTask == nil {
					remoteTask, _ = s.sched.TaskDetail(ctx, p.TaskID)
				}
				return map[string]any{
					"task":           remoteTask,
					"stateVersion":   s.sched.CurrentStateVersion(),
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			return s.sched.Snapshot(ctx)
		}
		tCtx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		if err := s.sched.SendQueuedMessageNow(tCtx, p.TaskID, p.MsgID); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "updateQueuedMessage":
		var p struct {
			TaskID string `json:"taskId"`
			MsgID  string `json:"msgId"`
			Text   string `json:"text"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.updateQueuedMessage", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
				"msgId":   p.MsgID,
				"text":    p.Text,
				"lean":    true,
			}, 15*time.Second)
			if err != nil {
				return nil, err
			}
			s.triggerFastPeerSyncPull()
			if p.Lean {
				var remoteTask any
				if mp, ok := resp.Data.(map[string]any); ok {
					remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
				}
				if remoteTask == nil {
					remoteTask, _ = s.sched.TaskDetail(ctx, p.TaskID)
				}
				return map[string]any{
					"task":           remoteTask,
					"stateVersion":   s.sched.CurrentStateVersion(),
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			return s.sched.Snapshot(ctx)
		}
		if _, err := s.sched.UpdateQueuedMessage(ctx, p.TaskID, p.MsgID, p.Text); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "reorderQueuedMessages":
		var p struct {
			TaskID     string   `json:"taskId"`
			OrderedIDs []string `json:"orderedIds"`
			Lean       bool     `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.reorderQueuedMessages", map[string]any{
				"taskId":     remote.TaskID,
				"syncKey":    remote.SyncKey,
				"orderedIds": p.OrderedIDs,
				"lean":       true,
			}, 15*time.Second)
			if err != nil {
				return nil, err
			}
			s.triggerFastPeerSyncPull()
			if p.Lean {
				var remoteTask any
				if mp, ok := resp.Data.(map[string]any); ok {
					remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
				}
				if remoteTask == nil {
					remoteTask, _ = s.sched.TaskDetail(ctx, p.TaskID)
				}
				return map[string]any{
					"task":           remoteTask,
					"stateVersion":   s.sched.CurrentStateVersion(),
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			return s.sched.Snapshot(ctx)
		}
		if _, err := s.sched.ReorderQueuedMessages(ctx, p.TaskID, p.OrderedIDs); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "cancelCurrentTurn":
		var p struct {
			TaskID string `json:"taskId"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.cancelCurrentTurn", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
			}, 15*time.Second)
			if err != nil {
				return nil, err
			}
			mode := ""
			if mp, ok := resp.Data.(map[string]any); ok {
				if mv, ok := mp["mode"].(string); ok {
					mode = mv
				}
			}
			snap, sErr := s.sched.Snapshot(ctx)
			if sErr != nil {
				return nil, sErr
			}
			return map[string]any{
				"mode":           mode,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		tCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		mode, err := s.sched.CancelCurrentTurn(tCtx, p.TaskID)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"mode": mode}), nil
		}
		snap, sErr := s.sched.Snapshot(ctx)
		if sErr != nil {
			return nil, sErr
		}
		return map[string]any{"mode": mode, "snapshot": snap}, nil

	case "attachBytes":
		var p struct {
			TaskID     string `json:"taskId"`
			Name       string `json:"name"`
			MimeType   string `json:"mimeType"`
			DataBase64 string `json:"dataBase64"`
			BlobSHA256 string `json:"blobSha256"`
			SizeBytes  int64  `json:"sizeBytes"`
			DeliverNow bool   `json:"deliverNow"`
			Lean       bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok && isRemoteTaskActiveOrDeliver(remote, p.DeliverNow) {
			var resp connectproto.MobileRPCResponse
			var err error
			if strings.TrimSpace(p.DataBase64) != "" {
				rawBytes, dErr := decodeAttachmentBase64(p.DataBase64)
				if dErr != nil {
					return nil, fmt.Errorf("附件数据解码失败: %w", dErr)
				}
				resp, _, err = s.pushAttachmentBytesToRemotePeer(ctx, remote.OwnerHostID, remote.TaskID, remote.SyncKey, p.Name, p.MimeType, rawBytes, p.BlobSHA256, p.DeliverNow, 30*time.Second)
			} else if cleanSHA := strings.ToLower(strings.TrimSpace(p.BlobSHA256)); cleanSHA != "" {
				if !isValidSHA256Hex(cleanSHA) {
					return nil, errors.New("附件 blobSha256 格式无效")
				}
				if p.SizeBytes > maxPeerBlobAttachBytes {
					return nil, fmt.Errorf("文件「%s」（%.1f MB）超过跨机传输 20MB 上限，请先点击「接管到本机」或使用较小文件", fallbackNonEmpty(strings.TrimSpace(p.Name), "附件"), float64(p.SizeBytes)/(1024*1024))
				}
				resp, err = s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.attachBytes", map[string]any{
					"taskId":     remote.TaskID,
					"syncKey":    remote.SyncKey,
					"name":       p.Name,
					"mimeType":   p.MimeType,
					"blobSha256": cleanSHA,
					"sizeBytes":  p.SizeBytes,
					"deliverNow": p.DeliverNow,
				}, 30*time.Second)
			} else {
				return nil, errors.New("附件内容为空")
			}
			if err != nil {
				return nil, err
			}
			var remoteAtt any
			remoteStoredPath := extractStoredPathFromPeerAttachResp(resp.Data)
			if mp, ok := resp.Data.(map[string]any); ok {
				remoteAtt = mp["attachment"]
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"attachment":     remoteAtt,
				"storedPath":     remoteStoredPath,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		resolvedDataB64 := p.DataBase64
		resolvedBlobSHA := strings.ToLower(strings.TrimSpace(p.BlobSHA256))
		if strings.TrimSpace(resolvedDataB64) == "" && resolvedBlobSHA != "" {
			if existingAtt, skipped, dErr := s.dedupeOrMaterializeLocalAttachment(ctx, p.TaskID, p.Name, p.MimeType, "", resolvedBlobSHA, p.DeliverNow); dErr != nil {
				return nil, dErr
			} else if skipped {
				if p.Lean {
					return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"attachment": existingAtt, "storedPath": existingAtt.StoredPath}), nil
				}
				snap, _ := s.sched.Snapshot(ctx)
				return map[string]any{"attachment": existingAtt, "storedPath": existingAtt.StoredPath, "snapshot": snap}, nil
			}
			blobData, dlErr := s.downloadVerifiedAttachmentBlob(ctx, resolvedBlobSHA, p.SizeBytes)
			if dlErr != nil {
				return nil, dlErr
			}
			if existingAtt, skipped, dErr := s.dedupeOrMaterializeLocalAttachmentBytes(ctx, p.TaskID, p.Name, p.MimeType, blobData, resolvedBlobSHA, p.DeliverNow); dErr != nil {
				return nil, dErr
			} else if skipped {
				if p.Lean {
					return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"attachment": existingAtt, "storedPath": existingAtt.StoredPath}), nil
				}
				snap, _ := s.sched.Snapshot(ctx)
				return map[string]any{"attachment": existingAtt, "storedPath": existingAtt.StoredPath, "snapshot": snap}, nil
			}
			resolvedDataB64 = base64.StdEncoding.EncodeToString(blobData)
		} else {
			existingAtt, skipped, dErr := s.dedupeOrMaterializeLocalAttachment(ctx, p.TaskID, p.Name, p.MimeType, resolvedDataB64, resolvedBlobSHA, p.DeliverNow)
			if dErr != nil {
				return nil, dErr
			}
			if skipped {
				if p.Lean {
					return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"attachment": existingAtt, "storedPath": existingAtt.StoredPath}), nil
				}
				snap, _ := s.sched.Snapshot(ctx)
				return map[string]any{"attachment": existingAtt, "storedPath": existingAtt.StoredPath, "snapshot": snap}, nil
			}
		}
		att, err := s.sched.AttachBytes(ctx, p.TaskID, domain.AttachmentInput{
			Name:       p.Name,
			MimeType:   p.MimeType,
			DataBase64: resolvedDataB64,
		}, p.DeliverNow)
		if err != nil {
			return nil, err
		}
		if resolvedBlobSHA != "" && !strings.EqualFold(strings.TrimSpace(att.BlobSHA256), resolvedBlobSHA) && s.store != nil {
			att.BlobSHA256 = resolvedBlobSHA
			_ = s.store.SaveAttachment(ctx, att)
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"attachment": att, "storedPath": att.StoredPath}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"attachment": att, "storedPath": att.StoredPath, "snapshot": snap}, nil

	case "removeAttachment":
		var p struct {
			TaskID       string `json:"taskId"`
			AttachmentID string `json:"attachmentId"`
			Lean         bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.removeAttachment", map[string]any{
				"taskId":       remote.TaskID,
				"syncKey":      remote.SyncKey,
				"attachmentId": p.AttachmentID,
				"lean":         true,
			}, 15*time.Second)
			if err != nil {
				return nil, err
			}
			s.triggerFastPeerSyncPull()
			var removed any
			var remoteTask any
			if mp, ok := resp.Data.(map[string]any); ok {
				removed = mp["removed"]
				remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
			}
			if p.Lean {
				if remoteTask == nil {
					remoteTask, _ = s.sched.TaskDetail(ctx, p.TaskID)
				}
				return map[string]any{
					"removed":        removed,
					"task":           remoteTask,
					"stateVersion":   s.sched.CurrentStateVersion(),
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"removed":        removed,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		att, err := s.sched.RemoveAttachment(ctx, p.TaskID, p.AttachmentID)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"removed": att}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"removed": att, "snapshot": snap}, nil

	case "readAttachmentPreview":
		var p struct {
			TaskID       string `json:"taskId"`
			AttachmentID string `json:"attachmentId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if _, hErr := s.tryHydrateTaskAttachment(ctx, p.TaskID, p.AttachmentID, ""); hErr != nil {
			return nil, hErr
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
		if strings.TrimSpace(req.StatusID) != "" || strings.TrimSpace(req.StatusName) != "" {
			s.bestEffortAbortRemoteActiveTask(ctx, req.TaskID)
		}
		task, err := s.sched.EditTask(ctx, req)
		if req.Lean && err == nil {
			return s.leanTaskDelta(ctx, req.TaskID, nil), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		if err != nil {
			return map[string]any{"task": task, "snapshot": snap, "syncError": err.Error()}, nil
		}
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "postponeTasks":
		var p struct {
			TaskIDs    []string          `json:"taskIds"`
			TargetDate string            `json:"targetDate"`
			Overrides  map[string]string `json:"overrides"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		updated, prevDue, err := s.sched.PostponeTasks(ctx, p.TaskIDs, p.TargetDate, p.Overrides)
		if err != nil {
			return nil, err
		}
		if len(updated) > 0 && s.currentConnectManager() != nil {
			selfHostID := strings.TrimSpace(s.currentSelfHostID(ctx))
			seen := make(map[string]struct{}, 4)
			var targets []string
			addPeer := func(rawID string) {
				hid := strings.TrimSpace(rawID)
				if hid == "" || (selfHostID != "" && strings.EqualFold(hid, selfHostID)) {
					return
				}
				key := strings.ToLower(hid)
				if _, exists := seen[key]; exists {
					return
				}
				seen[key] = struct{}{}
				targets = append(targets, hid)
			}
			for _, tk := range updated {
				addPeer(tk.OwnerHostID)
				addPeer(tk.TargetHostID)
			}
			if st := s.currentSyncStatus(ctx); st != nil {
				for _, peer := range st.Peers {
					if peer.Online && (peer.ConnectEnabled == nil || *peer.ConnectEnabled) {
						addPeer(peer.HostID)
					}
				}
			}
			for _, hid := range targets {
				targetHostID := hid
				go s.pushHotOpsToPeer(context.Background(), targetHostID)
			}
		}
		return map[string]any{
			"tasks":        updated,
			"prevDue":      prevDue,
			"count":        len(updated),
			"stateVersion": s.sched.CurrentStateVersion(),
		}, nil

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
		mCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		defer cancel()
		return s.sched.FetchTaskMeta(mCtx, p.TaskID, p.Force)

	case "previewSourceMedia":
		var p struct {
			TaskID     string `json:"taskId"`
			MediaID    string `json:"mediaId"`
			RemoteID   string `json:"remoteId"`
			RemoteURL  string `json:"remoteUrl"`
			Name       string `json:"name"`
			BlobSHA256 string `json:"blobSha256"`
			Thumb      bool   `json:"thumb"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		hint, cacheMediaID := s.resolveSourceMediaHint(ctx, p.TaskID, p.MediaID, p.RemoteID, p.RemoteURL, p.Name, p.BlobSHA256)
		res, err := s.sched.PreviewSourceMediaWithHint(ctx, p.TaskID, p.MediaID, p.Thumb, hint)
		if err == nil {
			return res, nil
		}
		if !connect.IsIncomingPeerRPC(ctx) {
			preferredHostID, syncKey := s.peerFallbackPreferredAndSyncKey(ctx, p.TaskID)
			payload := buildPeerSourceMediaPayload(p.TaskID, p.MediaID, syncKey, p.Thumb, hint)
			if _, resp, rErr := s.callAnyOnlineDesktopPeer(ctx, preferredHostID, "peer.previewSourceMedia", payload, 25*time.Second); rErr == nil && resp.OK && resp.Data != nil {
				// Best-effort persist into local source_media cache so future opens/previews work offline.
				_, _, _ = s.cacheRemoteSourceMediaFromResp(ctx, p.TaskID, cacheMediaID, resp.Data, !p.Thumb)
				return resp.Data, nil
			}
		}
		return nil, err

	case "previewInlineImage":
		var p struct {
			TaskID string `json:"taskId"`
			URL    string `json:"url"`
			Thumb  bool   `json:"thumb"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		res, err := s.sched.PreviewInlineURL(ctx, p.TaskID, p.URL, p.Thumb)
		if err == nil {
			return res, nil
		}
		if !connect.IsIncomingPeerRPC(ctx) {
			preferredHostID, syncKey := s.peerFallbackPreferredAndSyncKey(ctx, p.TaskID)
			payload := map[string]any{
				"taskId": p.TaskID,
				"url":    p.URL,
				"thumb":  p.Thumb,
			}
			if syncKey != "" {
				payload["syncKey"] = syncKey
			}
			if _, resp, rErr := s.callAnyOnlineDesktopPeer(ctx, preferredHostID, "peer.previewInlineImage", payload, 20*time.Second); rErr == nil && resp.OK && resp.Data != nil {
				return resp.Data, nil
			}
		}
		return nil, err

	case "openSourceMedia":
		var p struct {
			TaskID     string `json:"taskId"`
			MediaID    string `json:"mediaId"`
			RemoteID   string `json:"remoteId"`
			RemoteURL  string `json:"remoteUrl"`
			Name       string `json:"name"`
			BlobSHA256 string `json:"blobSha256"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		hint, cacheMediaID := s.resolveSourceMediaHint(ctx, p.TaskID, p.MediaID, p.RemoteID, p.RemoteURL, p.Name, p.BlobSHA256)
		m, err := s.sched.EnsureSourceMediaLocalWithHint(ctx, p.TaskID, p.MediaID, hint)
		if err != nil {
			if !connect.IsIncomingPeerRPC(ctx) {
				preferredHostID, syncKey := s.peerFallbackPreferredAndSyncKey(ctx, p.TaskID)
				payload := buildPeerSourceMediaPayload(p.TaskID, p.MediaID, syncKey, false, hint)
				if _, resp, rErr := s.callAnyOnlineDesktopPeer(ctx, preferredHostID, "peer.previewSourceMedia", payload, 25*time.Second); rErr == nil && resp.OK && resp.Data != nil {
					if localPath, name, cErr := s.cacheRemoteSourceMediaFromResp(ctx, p.TaskID, cacheMediaID, resp.Data, true); cErr == nil && strings.TrimSpace(localPath) != "" {
						m = domain.SourceMedia{LocalPath: localPath, Name: name}
						err = nil
					}
				}
			}
			if err != nil {
				return nil, err
			}
		}
		if isBlockedExecutablePath(m.LocalPath) {
			return nil, errors.New("安全限制：禁止直接运行远端来源的可执行程序或脚本（" + filepath.Base(m.LocalPath) + "）")
		}
		if isSafeEditableScriptExt(filepath.Ext(m.LocalPath)) {
			if err := desktop.OpenTextScriptSafe(m.LocalPath); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "localPath": m.LocalPath, "name": m.Name}, nil
		}
		if err := desktop.OpenLocalFile(m.LocalPath); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "localPath": m.LocalPath, "name": m.Name}, nil

	case "openLocalFile":
		var p struct {
			Path         string `json:"path"`
			TaskID       string `json:"taskId"`
			AttachmentID string `json:"attachmentId"`
			HostID       string `json:"hostId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || (strings.TrimSpace(p.Path) == "" && strings.TrimSpace(p.AttachmentID) == "") {
			return nil, errors.New("文件路径为空")
		}
		explicitHostID := strings.TrimSpace(p.HostID)
		selfHostID := strings.TrimSpace(s.currentSelfHostID(ctx))
		explicitRemoteHost := explicitHostID != "" && (selfHostID == "" || !strings.EqualFold(explicitHostID, selfHostID))
		// Allow opening any existing local directory clicked as a path pill directly in Explorer (reject UNC paths & executable bundles)
		if !explicitRemoteHost {
			if cleaned := cleanLocalFileRef(p.Path); cleaned != "" && !isUNCPath(cleaned) && filepath.IsAbs(cleaned) {
				if absDir, aErr := filepath.Abs(cleaned); aErr == nil && !isUNCPath(absDir) {
					if isBlockedExecutablePath(absDir) {
						return nil, errors.New("安全限制：禁止直接运行本地可执行程序或应用包（" + filepath.Base(absDir) + "），请在访达/资源管理器中查看")
					}
					if fi, sErr := os.Stat(absDir); sErr == nil && fi.IsDir() {
						return map[string]any{"ok": true, "localPath": absDir, "name": filepath.Base(absDir)}, desktop.OpenInExplorer(absDir)
					}
				}
			}
		}
		var absPath string
		var err error
		if strings.TrimSpace(p.AttachmentID) != "" && strings.TrimSpace(p.TaskID) != "" {
			if hydrated, hErr := s.tryHydrateTaskAttachment(ctx, p.TaskID, p.AttachmentID, p.Path); hErr != nil {
				return nil, hErr
			} else if hydrated != "" {
				absPath = hydrated
			}
		}
		if absPath == "" {
			fetchRemoteAndMaterialize := func() (string, bool) {
				if connect.IsIncomingPeerRPC(ctx) || strings.TrimSpace(p.Path) == "" {
					return "", false
				}
				preferredHostID, syncKey := s.peerFallbackPreferredAndSyncKey(ctx, p.TaskID)
				if explicitRemoteHost {
					preferredHostID = explicitHostID
				}
				payload := map[string]any{
					"taskId": p.TaskID,
					"path":   p.Path,
					"thumb":  false,
				}
				if syncKey != "" {
					payload["syncKey"] = syncKey
				}
				if _, resp, rErr := s.callAnyOnlineDesktopPeer(ctx, preferredHostID, "peer.previewLocalFile", payload, 25*time.Second); rErr == nil && resp.OK && resp.Data != nil {
					if cachedPath, _, mErr := s.materializeRemoteLocalFile(ctx, p.TaskID, p.Path, resp.Data); mErr == nil && strings.TrimSpace(cachedPath) != "" {
						return cachedPath, true
					}
				}
				return "", false
			}
			// For remote-owned tasks or automation runs from another host, fetch the freshest version from
			// the executing host first (unless the clicked path is already inside local StarHelm storage),
			// then fall back to Sync Space encrypted blob hydration (offline-capable!) and local disk/cache.
			preferRemoteFirst := false
			if !connect.IsIncomingPeerRPC(ctx) && strings.TrimSpace(p.Path) != "" {
				localRoot := ""
				if s.store != nil {
					localRoot = s.store.RootDir()
				}
				if !isPathUnderRootDir(localRoot, p.Path) {
					if explicitRemoteHost {
						preferRemoteFirst = true
					} else if strings.TrimSpace(p.TaskID) != "" {
						if _, isRemoteOwner := s.resolveRemoteTaskOwner(ctx, p.TaskID); isRemoteOwner {
							preferRemoteFirst = true
						}
					}
				}
			}
			if preferRemoteFirst {
				if cachedPath, ok := fetchRemoteAndMaterialize(); ok {
					absPath = cachedPath
					err = nil
				}
			}
			if absPath == "" && preferRemoteFirst && strings.TrimSpace(p.TaskID) != "" {
				// Executing host offline: hydrate synced output file from Sync Space encrypted blob!
				if hydrated, hErr := s.tryHydrateTaskAttachment(ctx, p.TaskID, "", p.Path); hErr == nil && hydrated != "" {
					if fi, sErr := os.Stat(hydrated); sErr == nil && !fi.IsDir() {
						absPath = hydrated
						err = nil
					}
				}
			}
			if absPath == "" {
				absPath, err = s.resolveAllowedLocalFile(ctx, p.Path, p.TaskID)
				if err != nil && !preferRemoteFirst {
					if cachedPath, ok := fetchRemoteAndMaterialize(); ok {
						absPath = cachedPath
						err = nil
					}
				}
				if err != nil {
					// Final offline fallback: check previously materialized deterministic remote_cache copy.
					if cached := s.findExistingRemoteCacheFile(p.TaskID, p.Path); cached != "" {
						absPath = cached
						err = nil
					}
				}
				if err != nil {
					return nil, err
				}
			}
		}
		if isBlockedExecutablePath(absPath) {
			return nil, errors.New("安全限制：禁止直接运行本地可执行程序或脚本（" + filepath.Base(absPath) + "），请在资源管理器或编辑器中查看")
		}
		if isSafeEditableScriptExt(filepath.Ext(absPath)) {
			return map[string]any{"ok": true, "localPath": absPath, "name": filepath.Base(absPath)}, desktop.OpenTextScriptSafe(absPath)
		}
		return map[string]any{"ok": true, "localPath": absPath, "name": filepath.Base(absPath)}, desktop.OpenLocalFile(absPath)

	case "revealLocalFile":
		var p struct {
			Path   string `json:"path"`
			TaskID string `json:"taskId"`
			HostID string `json:"hostId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Path) == "" {
			return nil, errors.New("文件路径为空")
		}
		if cleaned := cleanLocalFileRef(p.Path); cleaned != "" && !isUNCPath(cleaned) && filepath.IsAbs(cleaned) {
			if absDir, aErr := filepath.Abs(cleaned); aErr == nil && !isUNCPath(absDir) {
				if fi, sErr := os.Stat(absDir); sErr == nil && fi.IsDir() {
					if isBlockedExecutablePath(absDir) {
						return map[string]any{"ok": true, "localPath": absDir, "name": filepath.Base(absDir)}, desktop.RevealInExplorer(absDir)
					}
					return map[string]any{"ok": true, "localPath": absDir, "name": filepath.Base(absDir)}, desktop.OpenInExplorer(absDir)
				}
			}
		}
		absPath, err := s.resolveAllowedLocalFile(ctx, p.Path, p.TaskID)
		if err != nil && !connect.IsIncomingPeerRPC(ctx) {
			preferredHostID, syncKey := s.peerFallbackPreferredAndSyncKey(ctx, p.TaskID)
			if hid := strings.TrimSpace(p.HostID); hid != "" {
				selfID := strings.TrimSpace(s.currentSelfHostID(ctx))
				if selfID == "" || !strings.EqualFold(hid, selfID) {
					preferredHostID = hid
				}
			}
			payload := map[string]any{"taskId": p.TaskID, "path": p.Path, "thumb": false}
			if syncKey != "" {
				payload["syncKey"] = syncKey
			}
			if _, resp, rErr := s.callAnyOnlineDesktopPeer(ctx, preferredHostID, "peer.previewLocalFile", payload, 25*time.Second); rErr == nil && resp.OK && resp.Data != nil {
				if cachedPath, _, mErr := s.materializeRemoteLocalFile(ctx, p.TaskID, p.Path, resp.Data); mErr == nil && strings.TrimSpace(cachedPath) != "" {
					absPath = cachedPath
					err = nil
				}
			}
			if err != nil {
				if cached := s.findExistingRemoteCacheFile(p.TaskID, p.Path); cached != "" {
					absPath = cached
					err = nil
				}
			}
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "localPath": absPath, "name": filepath.Base(absPath)}, desktop.RevealInExplorer(absPath)

	case "startNativeFileDrag":
		var p struct {
			Path   string `json:"path"`
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Path) == "" {
			return nil, errors.New("文件路径为空")
		}
		absPath, err := s.resolveAllowedLocalFile(ctx, p.Path, p.TaskID)
		if err != nil {
			return nil, err
		}
		fi, sErr := os.Stat(absPath)
		if sErr != nil {
			return nil, errors.New("本地文件不存在：" + filepath.Base(absPath))
		}
		if fi.IsDir() {
			return nil, errors.New("仅支持拖拽文件（目录请使用打开或定位）")
		}
		effect, dErr := desktop.StartNativeFileDrag(absPath)
		if dErr != nil {
			return nil, dErr
		}
		return map[string]any{"ok": true, "effect": effect, "localPath": absPath, "name": filepath.Base(absPath)}, nil

	case "previewLocalImage":
		var p struct {
			Path     string `json:"path"`
			TaskID   string `json:"taskId"`
			BaseDir  string `json:"baseDir"`
			Thumb    bool   `json:"thumb"`
			MaxBytes int64  `json:"maxBytes"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Path) == "" {
			return nil, errors.New("图片路径为空")
		}
		tryRemotePreviewLocalImage := func(origErr error) (any, error) {
			if !connect.IsIncomingPeerRPC(ctx) {
				preferredHostID, syncKey := s.peerFallbackPreferredAndSyncKey(ctx, p.TaskID)
				payload := map[string]any{
					"taskId":   p.TaskID,
					"path":     p.Path,
					"baseDir":  p.BaseDir,
					"thumb":    p.Thumb,
					"maxBytes": p.MaxBytes,
				}
				if syncKey != "" {
					payload["syncKey"] = syncKey
				}
				if _, resp, rErr := s.callAnyOnlineDesktopPeer(ctx, preferredHostID, "peer.previewLocalImage", payload, 20*time.Second); rErr == nil && resp.OK && resp.Data != nil {
					return resp.Data, nil
				}
			}
			return nil, origErr
		}
		if trimmedPath := strings.TrimSpace(p.Path); strings.HasPrefix(trimmedPath, "source-media:") || strings.HasPrefix(trimmedPath, "dingtalk-file://") || strings.HasPrefix(trimmedPath, "dingtalk-media://") {
			mediaID := strings.TrimPrefix(trimmedPath, "source-media:")
			if strings.TrimSpace(p.TaskID) != "" && s.sched != nil {
				m, mErr := s.sched.EnsureSourceMediaLocal(ctx, p.TaskID, mediaID)
				if mErr != nil {
					return tryRemotePreviewLocalImage(mErr)
				}
				if strings.TrimSpace(m.LocalPath) != "" {
					p.Path = m.LocalPath
				}
			}
		}
		absPath, err := s.resolveAllowedLocalFileWithBaseDir(ctx, p.Path, p.TaskID, p.BaseDir)
		if err != nil {
			return tryRemotePreviewLocalImage(err)
		}
		ext := strings.ToLower(filepath.Ext(absPath))
		switch ext {
		case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".svg", ".ico", ".avif":
		default:
			return nil, errors.New("当前文件不是支持预览的图片格式")
		}
		fi, err := os.Stat(absPath)
		if err != nil || fi.IsDir() {
			return tryRemotePreviewLocalImage(errors.New("未找到本地图片文件：" + filepath.Base(absPath)))
		}
		if fi.Size() > 15*1024*1024 {
			return nil, errors.New("图片超过 15MB 预览上限，请直接用系统看图打开")
		}
		mt := mime.TypeByExtension(ext)
		if mt == "" {
			switch ext {
			case ".svg":
				mt = "image/svg+xml"
			case ".webp":
				mt = "image/webp"
			case ".avif":
				mt = "image/avif"
			default:
				mt = "image/png"
			}
		}
		wantThumb := (p.Thumb && fi.Size() > 96*1024) || (p.MaxBytes > 0 && fi.Size() > p.MaxBytes)
		if wantThumb && ext != ".svg" && ext != ".gif" && ext != ".ico" {
			if dataUrl, tErr := s.sched.ReadImageThumbnail(absPath, mt); tErr == nil && dataUrl != "" {
				return map[string]any{
					"dataUrl":   dataUrl,
					"name":      filepath.Base(absPath),
					"localPath": absPath,
					"mimeType":  mt,
					"size":      fi.Size(),
				}, nil
			}
		}
		if p.MaxBytes > 0 && fi.Size() > p.MaxBytes {
			return nil, fmt.Errorf("图片体积较大（%.1f MB），超出移动端单帧传输上限", float64(fi.Size())/1024.0/1024.0)
		}
		data, err := os.ReadFile(absPath)
		if err != nil {
			return nil, fmt.Errorf("读取图片失败: %w", err)
		}
		return map[string]any{
			"dataUrl":   "data:" + mt + ";base64," + base64.StdEncoding.EncodeToString(data),
			"name":      filepath.Base(absPath),
			"localPath": absPath,
			"mimeType":  mt,
			"size":      fi.Size(),
		}, nil

	case "previewLocalFile":
		var p struct {
			Path     string `json:"path"`
			TaskID   string `json:"taskId"`
			BaseDir  string `json:"baseDir"`
			HostID   string `json:"hostId"`
			Thumb    bool   `json:"thumb"`
			MaxBytes int64  `json:"maxBytes"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Path) == "" {
			return nil, errors.New("文件路径为空")
		}
		explicitHostID := strings.TrimSpace(p.HostID)
		selfHostID := strings.TrimSpace(s.currentSelfHostID(ctx))
		explicitRemoteHost := explicitHostID != "" && (selfHostID == "" || !strings.EqualFold(explicitHostID, selfHostID))
		tryRemotePreviewLocalFile := func(origErr error) (any, error) {
			if !connect.IsIncomingPeerRPC(ctx) {
				preferredHostID, syncKey := s.peerFallbackPreferredAndSyncKey(ctx, p.TaskID)
				if explicitRemoteHost {
					preferredHostID = explicitHostID
				}
				payload := map[string]any{
					"taskId":   p.TaskID,
					"path":     p.Path,
					"baseDir":  p.BaseDir,
					"thumb":    p.Thumb,
					"maxBytes": p.MaxBytes,
				}
				if syncKey != "" {
					payload["syncKey"] = syncKey
				}
				if _, resp, rErr := s.callAnyOnlineDesktopPeer(ctx, preferredHostID, "peer.previewLocalFile", payload, 20*time.Second); rErr == nil && resp.OK && resp.Data != nil {
					return resp.Data, nil
				}
			}
			return nil, origErr
		}
		if trimmedPath := strings.TrimSpace(p.Path); strings.HasPrefix(trimmedPath, "source-media:") || strings.HasPrefix(trimmedPath, "dingtalk-file://") || strings.HasPrefix(trimmedPath, "dingtalk-media://") {
			mediaID := strings.TrimPrefix(trimmedPath, "source-media:")
			if strings.TrimSpace(p.TaskID) != "" && s.sched != nil {
				m, mErr := s.sched.EnsureSourceMediaLocal(ctx, p.TaskID, mediaID)
				if mErr != nil {
					return tryRemotePreviewLocalFile(mErr)
				}
				if strings.TrimSpace(m.LocalPath) != "" {
					p.Path = m.LocalPath
				}
			}
		} else if !connect.IsIncomingPeerRPC(ctx) && strings.TrimSpace(p.Path) != "" {
			localRoot := ""
			if s.store != nil {
				localRoot = s.store.RootDir()
			}
			if !isPathUnderRootDir(localRoot, p.Path) {
				shouldPreferRemote := explicitRemoteHost
				if !shouldPreferRemote && strings.TrimSpace(p.TaskID) != "" {
					if _, isRemoteOwner := s.resolveRemoteTaskOwner(ctx, p.TaskID); isRemoteOwner {
						shouldPreferRemote = true
					}
				}
				if shouldPreferRemote {
					if data, rErr := tryRemotePreviewLocalFile(errors.New("remote_unavailable")); rErr == nil && data != nil {
						return data, nil
					}
				}
			}
		}
		absPath, err := s.resolveAllowedLocalFileWithBaseDir(ctx, p.Path, p.TaskID, p.BaseDir)
		if err != nil {
			if data, rErr := tryRemotePreviewLocalFile(err); rErr == nil && data != nil {
				return data, nil
			}
			if cached := s.findExistingRemoteCacheFile(p.TaskID, p.Path); cached != "" {
				absPath = cached
				err = nil
			} else {
				return nil, err
			}
		}
		if isBlockedExecutablePath(absPath) {
			return nil, errors.New("安全限制：不支持预览可执行程序或系统二进制（" + filepath.Base(absPath) + "）")
		}
		ext := strings.ToLower(filepath.Ext(absPath))
		fi, err := os.Stat(absPath)
		if err != nil || fi.IsDir() {
			return tryRemotePreviewLocalFile(errors.New("未找到本地文件：" + filepath.Base(absPath)))
		}
		mt := mime.TypeByExtension(ext)
		base := filepath.Base(absPath)

		// 1) Images: return dataUrl (auto-thumbnail if large for mobile E2EE transfer)
		switch ext {
		case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".svg", ".ico", ".avif":
			if fi.Size() > 15*1024*1024 {
				return nil, errors.New("图片超过 15MB 预览上限")
			}
			if mt == "" {
				switch ext {
				case ".svg":
					mt = "image/svg+xml"
				case ".webp":
					mt = "image/webp"
				case ".avif":
					mt = "image/avif"
				default:
					mt = "image/png"
				}
			}
			maxImg := p.MaxBytes
			if maxImg <= 0 {
				maxImg = 2 * 1024 * 1024
			}
			if (p.Thumb && fi.Size() > 96*1024) || fi.Size() > maxImg {
				if ext != ".svg" && ext != ".gif" && ext != ".ico" {
					if dataUrl, tErr := s.sched.ReadImageThumbnail(absPath, mt); tErr == nil && dataUrl != "" {
						return map[string]any{
							"kind":      "image",
							"name":      base,
							"localPath": absPath,
							"mimeType":  mt,
							"size":      fi.Size(),
							"dataUrl":   dataUrl,
						}, nil
					}
				}
			}
			if fi.Size() > maxImg {
				return map[string]any{
					"kind":      "binary",
					"name":      base,
					"localPath": absPath,
					"mimeType":  mt,
					"size":      fi.Size(),
				}, nil
			}
			data, rErr := os.ReadFile(absPath)
			if rErr != nil {
				return nil, fmt.Errorf("读取图片失败: %w", rErr)
			}
			return map[string]any{
				"kind":      "image",
				"name":      base,
				"localPath": absPath,
				"mimeType":  mt,
				"size":      fi.Size(),
				"dataUrl":   "data:" + mt + ";base64," + base64.StdEncoding.EncodeToString(data),
			}, nil
		}

		// 2) HTML pages: up to 1.5MB UTF-8 content for interactive WebView preview
		if ext == ".html" || ext == ".htm" {
			const maxHTML int64 = 1500 * 1024
			content, truncated, rErr := readTextFileBounded(absPath, maxHTML)
			if rErr != nil {
				return nil, fmt.Errorf("读取 HTML 文件失败: %w", rErr)
			}
			return map[string]any{
				"kind":      "html",
				"lang":      "html",
				"name":      base,
				"localPath": absPath,
				"mimeType":  "text/html",
				"size":      fi.Size(),
				"content":   content,
				"truncated": truncated,
			}, nil
		}

		// 3) Markdown, Diff, Code, and UTF-8 Text files (up to 512KB)
		const maxText int64 = 512 * 1024
		lang := detectPreviewCodeLang(ext, base)
		if ext == ".md" || ext == ".mdx" || ext == ".markdown" {
			content, truncated, rErr := readTextFileBounded(absPath, maxText)
			if rErr != nil {
				return nil, fmt.Errorf("读取 Markdown 文件失败: %w", rErr)
			}
			return map[string]any{
				"kind":      "markdown",
				"lang":      "markdown",
				"name":      base,
				"localPath": absPath,
				"mimeType":  "text/markdown",
				"size":      fi.Size(),
				"content":   content,
				"truncated": truncated,
			}, nil
		}
		if ext == ".diff" || ext == ".patch" {
			content, truncated, rErr := readTextFileBounded(absPath, maxText)
			if rErr != nil {
				return nil, fmt.Errorf("读取 Diff 文件失败: %w", rErr)
			}
			return map[string]any{
				"kind":      "diff",
				"lang":      "diff",
				"name":      base,
				"localPath": absPath,
				"mimeType":  "text/x-diff",
				"size":      fi.Size(),
				"content":   content,
				"truncated": truncated,
			}, nil
		}

		// Sniff first 8KB for text vs binary
		f, oErr := os.Open(absPath)
		if oErr != nil {
			return nil, fmt.Errorf("打开文件失败: %w", oErr)
		}
		head := make([]byte, 8192)
		n, _ := io.ReadFull(f, head)
		_ = f.Close()
		sample := head[:n]
		isText := (lang != "" && !bytes.Contains(sample, []byte{0})) || isUTF8TextSample(head, n)
		if isText {
			content, truncated, rErr := readTextFileBounded(absPath, maxText)
			if rErr != nil {
				return nil, fmt.Errorf("读取文本文件失败: %w", rErr)
			}
			if mt == "" {
				mt = "text/plain"
			}
			if lang == "" {
				lang = "text"
			}
			return map[string]any{
				"kind":      "code",
				"lang":      lang,
				"name":      base,
				"localPath": absPath,
				"mimeType":  mt,
				"size":      fi.Size(),
				"content":   content,
				"truncated": truncated,
			}, nil
		}
		if mt == "" {
			mt = "application/octet-stream"
		}
		resBin := map[string]any{
			"kind":      "binary",
			"name":      base,
			"localPath": absPath,
			"mimeType":  mt,
			"size":      fi.Size(),
		}
		// Include base64 bytes for compact binary files (<= 2.2MB, e.g. PDF/DOCX/ZIP) so mobile can save/share them.
		if fi.Size() > 0 && fi.Size() <= 2200*1024 {
			if rawBin, rErr := os.ReadFile(absPath); rErr == nil {
				resBin["dataBase64"] = base64.StdEncoding.EncodeToString(rawBin)
			}
		}
		return resBin, nil

	case "addTaskComment":
		var p struct {
			TaskID         string `json:"taskId"`
			Content        string `json:"content"`
			ReplyToID      string `json:"replyToId"`
			ReplyToAuthor  string `json:"replyToAuthor"`
			ReplyToSnippet string `json:"replyToSnippet"`
			Lean           bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		c, err := s.sched.AddTaskCommentWithReply(ctx, p.TaskID, p.Content, p.ReplyToID, p.ReplyToAuthor, p.ReplyToSnippet)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"comment": c}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"comment": c, "snapshot": snap}, nil

	case "editTaskComment":
		var p struct {
			TaskID    string `json:"taskId"`
			CommentID string `json:"commentId"`
			Content   string `json:"content"`
			Lean      bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		c, synced, notice, err := s.sched.EditTaskComment(ctx, p.TaskID, p.CommentID, p.Content)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"comment": c, "remoteSynced": synced, "notice": notice}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"comment": c, "remoteSynced": synced, "notice": notice, "snapshot": snap}, nil

	case "deleteTaskComment":
		var p struct {
			TaskID    string `json:"taskId"`
			CommentID string `json:"commentId"`
			Lean      bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		synced, notice, err := s.sched.DeleteTaskComment(ctx, p.TaskID, p.CommentID)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"ok": true, "remoteSynced": synced, "notice": notice}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"ok": true, "remoteSynced": synced, "notice": notice, "snapshot": snap}, nil

	case "closeTask":
		var p struct {
			TaskID                string                       `json:"taskId"`
			Note                  string                       `json:"note"`
			SyncRemote            bool                         `json:"syncRemote"`
			StatusID              string                       `json:"statusId"`
			StatusName            string                       `json:"statusName"`
			SubtaskIDs            *[]string                    `json:"subtaskIds,omitempty"`
			SubtaskStatuses       []domain.SubtaskTargetStatus `json:"subtaskStatuses,omitempty"`
			ReleaseStage          domain.ReleaseStage          `json:"releaseStage,omitempty"`
			ReleaseBatch          string                       `json:"releaseBatch,omitempty"`
			ReleaseNotes          string                       `json:"releaseNotes,omitempty"`
			DirectProd            bool                         `json:"directProd,omitempty"`
			MarkSourceReleasedIDs []string                     `json:"markSourceReleasedIds,omitempty"`
			Lean                  bool                         `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		s.bestEffortAbortRemoteActiveTask(ctx, p.TaskID)
		var selIDs []string
		hasSel := false
		if p.SubtaskIDs != nil {
			selIDs = *p.SubtaskIDs
			hasSel = true
		}
		if err := s.sched.CloseTaskWithSubtaskStatuses(ctx, p.TaskID, p.Note, p.SyncRemote, p.StatusID, p.StatusName, selIDs, hasSel, p.SubtaskStatuses); err != nil {
			return nil, err
		}
		if len(p.MarkSourceReleasedIDs) > 0 {
			if _, mErr := s.sched.MarkTasksReleased(ctx, domain.MarkReleasedRequest{
				TaskIDs: p.MarkSourceReleasedIDs,
				Batch:   p.ReleaseBatch,
				Notes:   p.ReleaseNotes,
			}); mErr != nil {
				return nil, mErr
			}
		} else if p.ReleaseStage != "" {
			if closedTask, gErr := s.store.GetTask(ctx, p.TaskID); gErr == nil && closedTask != nil &&
				closedTask.Status != domain.StatusCancelled &&
				(closedTask.Release == nil || (len(closedTask.Release.SourceTaskIDs) == 0 && closedTask.Release.DeployMode == "")) {
				effStage := p.ReleaseStage
				if strings.EqualFold(string(effStage), "none") {
					effStage = domain.ReleaseStageNone
				}
				if effStage != domain.ReleaseStageNone || (closedTask.Release != nil && closedTask.Release.Stage != "") {
					if _, stErr := s.sched.StageTaskReleaseFast(ctx, p.TaskID, effStage, p.ReleaseBatch, p.ReleaseNotes, p.DirectProd); stErr != nil {
						return nil, stErr
					}
				}
			}
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "generateCloseComment":
		var req domain.GenerateCloseCommentRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return s.sched.GenerateCloseComment(ctx, req)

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
		if err := s.sched.StartDWSLogin(ctx, desktop.OpenExternalURL); err != nil {
			return nil, err
		}
		return map[string]bool{"started": true}, nil

	case "cancelDWSLogin":
		return map[string]bool{"cancelled": s.sched.CancelDWSLogin()}, nil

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

	case "getDingTalkReplyContext":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.GetDingTalkReplyContext(ctx, p.TaskID)

	case "listDingTalkDirectory":
		var p struct {
			Refresh bool `json:"refresh"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		return s.sched.ListDingTalkDirectory(ctx, p.Refresh)

	case "listDingTalkGroupMembers":
		var p struct {
			GroupID   string `json:"groupId"`
			GroupName string `json:"groupName"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.ListDingTalkGroupMembers(ctx, p.GroupID, p.GroupName)

	case "polishDingTalkReply":
		var req domain.PolishReplyRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return s.sched.PolishDingTalkReply(ctx, req)

	case "getDingTalkVoiceProfile":
		return s.sched.GetDingTalkVoiceProfile(ctx), nil

	case "learnDingTalkVoice":
		var p struct {
			Force bool `json:"force"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		return s.sched.LearnDingTalkVoiceProfile(ctx, p.Force)

	case "clearDingTalkVoiceProfile":
		return s.sched.ClearDingTalkVoiceProfile(ctx)

	case "excludeDingTalkVoiceSample":
		var p struct {
			Text string `json:"text"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		if strings.TrimSpace(p.Text) != "" {
			s.sched.MarkDingTalkVoiceExcluded(ctx, "", p.Text)
		}
		return map[string]any{"ok": true}, nil

	case "sendDingTalkReply":
		var req domain.DingTalkReplyRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		for i := range req.Attachments {
			if fp := strings.TrimSpace(req.Attachments[i].Path); fp != "" {
				absPath, aErr := s.resolveAllowedLocalFile(ctx, fp, req.TaskID)
				if aErr != nil {
					return nil, aErr
				}
				req.Attachments[i].Path = absPath
				if strings.TrimSpace(req.Attachments[i].Name) == "" {
					req.Attachments[i].Name = filepath.Base(absPath)
				}
			}
		}
		var fallbackFn func(string) error
		if !req.NoDesktopFallback {
			fallbackFn = func(text string) error {
				if err := desktop.CopyTextToClipboard(text); err != nil {
					return err
				}
				_ = desktop.OpenDingTalk()
				return nil
			}
		}
		return s.sched.SendDingTalkReply(ctx, req, fallbackFn)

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

	case "copyImage":
		var p struct {
			DataURL   string `json:"dataUrl"`
			LocalPath string `json:"localPath"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var imgBytes []byte
		if du := strings.TrimSpace(p.DataURL); strings.HasPrefix(strings.ToLower(du), "data:") {
			if comma := strings.IndexByte(du, ','); comma > 0 {
				decoded, decErr := base64.StdEncoding.DecodeString(du[comma+1:])
				if decErr != nil {
					return nil, fmt.Errorf("图片数据解码失败: %w", decErr)
				}
				imgBytes = decoded
			}
		}
		if len(imgBytes) == 0 && strings.TrimSpace(p.LocalPath) != "" {
			lp := filepath.Clean(strings.TrimSpace(p.LocalPath))
			const maxClipImgBytes = 50 * 1024 * 1024
			fi, statErr := os.Stat(lp)
			if statErr != nil || fi.IsDir() {
				return nil, errors.New("本地图片文件不存在")
			}
			if fi.Size() > maxClipImgBytes {
				return nil, errors.New("图片超过 50MB 复制上限")
			}
			b, readErr := os.ReadFile(lp)
			if readErr != nil {
				return nil, readErr
			}
			imgBytes = b
		}
		if len(imgBytes) == 0 {
			return nil, errors.New("未提供可复制的图片数据")
		}
		if err := desktop.CopyImageToClipboard(imgBytes); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil

	case "readClipboardText":
		text, err := desktop.ReadClipboardText()
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "text": text}, nil

	case "recommendTaskBatches":
		var p struct {
			Refresh bool     `json:"refresh"`
			Engine  string   `json:"engine"`
			TaskIDs []string `json:"taskIds"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		return s.sched.RecommendTaskBatchesWithFilter(ctx, p.Refresh, p.Engine, p.TaskIDs)

	case "getMCPServerConfig":
		exePath, _ := os.Executable()
		customDir := len(s.extraArgs) > 0
		return mcpserver.BuildClientConfigs(exePath, s.store.RootDir(), customDir), nil

	case "listAutomations":
		return s.sched.ListAutomations(ctx)

	case "saveAutomation":
		var rule domain.AutomationRule
		if err := json.Unmarshal(raw, &rule); err != nil {
			return nil, err
		}
		return s.sched.SaveAutomation(ctx, rule)

	case "deleteAutomation":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("规则 ID 不能为空")
		}
		if err := s.sched.DeleteAutomation(ctx, p.ID); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil

	case "toggleAutomation":
		var p struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("规则 ID 不能为空")
		}
		return s.sched.ToggleAutomation(ctx, p.ID, p.Enabled)

	case "runAutomationNow":
		var p struct {
			ID            string `json:"id"`
			TriggerReason string `json:"triggerReason"`
			EventContext  string `json:"eventContext"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("规则 ID 不能为空")
		}
		if res, handled, err := s.tryForwardRunAutomationNow(ctx, strings.TrimSpace(p.ID), strings.TrimSpace(p.TriggerReason), p.EventContext); handled {
			return res, err
		}
		reason := strings.TrimSpace(p.TriggerReason)
		if reason == "" {
			reason = "manual"
		}
		return s.sched.RunAutomationNow(ctx, p.ID, reason, p.EventContext)

	case "listAutomationRuns":
		var p struct {
			AutomationID string `json:"automationId"`
			Limit        int    `json:"limit"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		return s.sched.ListAutomationRuns(ctx, p.AutomationID, p.Limit)

	case "deleteAutomationRun":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("执行记录 ID 不能为空")
		}
		if err := s.sched.DeleteAutomationRun(ctx, p.ID); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil

	case "deleteAutomationRuns":
		var p struct {
			IDs []string `json:"ids"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		deleted, err := s.sched.DeleteAutomationRuns(ctx, p.IDs)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "deleted": deleted}, nil

	case "clearAutomationRuns":
		var p struct {
			AutomationID string `json:"automationId"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		deleted, err := s.sched.ClearAutomationRuns(ctx, p.AutomationID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "deleted": deleted}, nil

	case "testAutomationCallback":
		var cb domain.AutomationCallback
		if err := json.Unmarshal(raw, &cb); err != nil {
			return nil, err
		}
		return s.sched.TestAutomationCallback(ctx, cb), nil

	case "generateAutomationDraft":
		var req domain.AutomationDraftRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return s.sched.GenerateAutomationDraft(ctx, req)

	case "cancelAutomationDraft":
		var p struct {
			RequestID string `json:"requestId"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		return map[string]bool{"ok": true, "cancelled": s.sched.CancelAutomationDraft(p.RequestID)}, nil

	case "listChatSessions":
		sessions, err := s.sched.ListChatSessions(ctx)
		if err != nil {
			return nil, err
		}
		return s.overlayRemoteChatSessionList(ctx, sessions), nil

	case "getChatSession":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("会话 ID 不能为空")
		}
		det, err := s.sched.GetChatSession(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		return s.overlayRemoteChatSessionDetail(ctx, det), nil

	case "createChatSession":
		var p struct {
			Title               string           `json:"title"`
			RepoPath            string           `json:"repoPath"`
			RepoCanonicalID     string           `json:"repoCanonicalId"`
			StationID           domain.StationID `json:"stationId"`
			TargetHostID        string           `json:"targetHostId"`
			IncludeWorkspaceCtx *bool            `json:"includeWorkspaceCtx"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		return s.sched.CreateChatSessionWithOptions(ctx, scheduler.CreateChatSessionOptions{
			Title:               p.Title,
			RepoPath:            p.RepoPath,
			RepoCanonicalID:     p.RepoCanonicalID,
			StationID:           p.StationID,
			TargetHostID:        p.TargetHostID,
			IncludeWorkspaceCtx: p.IncludeWorkspaceCtx,
		})

	case "updateChatSession":
		var patch scheduler.ChatSessionPatch
		if err := json.Unmarshal(raw, &patch); err != nil || strings.TrimSpace(patch.ID) == "" {
			return nil, errors.New("会话 ID 不能为空")
		}
		if patch.TargetHostID != nil {
			rawHost := strings.TrimSpace(*patch.TargetHostID)
			if rawHost != "" {
				resolvedID, _, isSelf := s.resolveTargetHostIdentity(ctx, rawHost)
				if isSelf {
					empty := ""
					patch.TargetHostID = &empty
				} else if resolvedID != "" {
					patch.TargetHostID = &resolvedID
				}
			}
		}
		return s.sched.UpdateChatSession(ctx, patch)

	case "generateChatTitle":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("会话 ID 不能为空")
		}
		if res, routed, rErr := s.routeRemoteChatTurnAction(ctx, p.ID, "peer.generateChatTitle", map[string]any{"id": p.ID}, false, false); routed && rErr == nil {
			return res, nil
		}
		return s.sched.GenerateChatSessionTitle(ctx, p.ID)

	case "deleteChatSession":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("会话 ID 不能为空")
		}
		if remoteHostID, _, localSess, isRemote := s.resolveChatRemoteTarget(ctx, p.ID, "", true); isRemote && localSess != nil {
			if strings.TrimSpace(localSess.ActiveHostID) != "" || s.getRemoteChatActiveHint(p.ID) != "" {
				_, _ = s.callRemoteOwnerAction(ctx, remoteHostID, "peer.stopChatTurn", map[string]any{
					"sessionId":      localSess.ID,
					"sessionSyncKey": strings.TrimSpace(localSess.SyncKey),
				}, 5*time.Second)
			}
			s.setRemoteChatActiveHint(p.ID, "")
		}
		if err := s.sched.DeleteChatSession(ctx, p.ID); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil

	case "sendChatMessage":
		var req domain.SendChatMessageRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if res, routed, err := s.routeRemoteSendChatMessage(ctx, req); routed {
			return res, err
		}
		return s.sched.SendChatMessage(ctx, req)

	case "stopChatTurn":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.SessionID) == "" {
			return nil, errors.New("会话 ID 不能为空")
		}
		if remoteHostID, _, localSess, isRemote := s.resolveChatRemoteTarget(ctx, p.SessionID, "", true); isRemote && localSess != nil {
			resp, rErr := s.callRemoteOwnerAction(ctx, remoteHostID, "peer.stopChatTurn", map[string]any{
				"sessionId":      localSess.ID,
				"sessionSyncKey": strings.TrimSpace(localSess.SyncKey),
			}, 10*time.Second)
			s.setRemoteChatActiveHint(p.SessionID, "")
			if rErr == nil && resp.OK {
				stopped := true
				if mp, ok := resp.Data.(map[string]any); ok {
					if sv, ok := mp["stopped"].(bool); ok {
						stopped = sv
					}
				}
				return map[string]any{"ok": true, "stopped": stopped, "remoteHostId": remoteHostID}, nil
			}
		}
		return map[string]bool{"ok": true, "stopped": s.sched.StopChatTurn(p.SessionID)}, nil

	case "regenerateChatMessage":
		var p struct {
			SessionID string `json:"sessionId"`
			MessageID string `json:"messageId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.SessionID) == "" {
			return nil, errors.New("会话 ID 不能为空")
		}
		if res, routed, err := s.routeRemoteChatTurnAction(ctx, p.SessionID, "peer.regenerateChatMessage", map[string]any{
			"messageId": p.MessageID,
		}, false, true); routed {
			return res, err
		}
		return s.sched.RegenerateChatMessage(ctx, p.SessionID, p.MessageID)

	case "editAndResendChatMessage":
		var p struct {
			SessionID string `json:"sessionId"`
			MessageID string `json:"messageId"`
			Content   string `json:"content"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.SessionID) == "" || strings.TrimSpace(p.MessageID) == "" {
			return nil, errors.New("会话 ID 和消息 ID 不能为空")
		}
		if res, routed, err := s.routeRemoteChatTurnAction(ctx, p.SessionID, "peer.editAndResendChatMessage", map[string]any{
			"messageId": p.MessageID,
			"content":   p.Content,
		}, false, true); routed {
			return res, err
		}
		return s.sched.EditAndResendChatMessage(ctx, p.SessionID, p.MessageID, p.Content)

	case "updateChatQueuedMessage":
		var p struct {
			SessionID string `json:"sessionId"`
			QueuedID  string `json:"queuedId"`
			Content   string `json:"content"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.SessionID) == "" || strings.TrimSpace(p.QueuedID) == "" {
			return nil, errors.New("会话 ID 和排队消息 ID 不能为空")
		}
		if res, routed, err := s.routeRemoteChatTurnAction(ctx, p.SessionID, "peer.updateChatQueuedMessage", map[string]any{
			"queuedId": p.QueuedID,
			"content":  p.Content,
		}, true, false); routed && err == nil {
			return res, nil
		}
		return s.sched.UpdateChatQueuedMessage(ctx, p.SessionID, p.QueuedID, p.Content)

	case "removeChatQueuedMessage":
		var p struct {
			SessionID string `json:"sessionId"`
			QueuedID  string `json:"queuedId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.SessionID) == "" || strings.TrimSpace(p.QueuedID) == "" {
			return nil, errors.New("会话 ID 和排队消息 ID 不能为空")
		}
		if res, routed, err := s.routeRemoteChatTurnAction(ctx, p.SessionID, "peer.removeChatQueuedMessage", map[string]any{
			"queuedId": p.QueuedID,
		}, true, false); routed && err == nil {
			return res, nil
		}
		return s.sched.RemoveChatQueuedMessage(ctx, p.SessionID, p.QueuedID)

	case "reorderChatQueuedMessages":
		var p struct {
			SessionID  string   `json:"sessionId"`
			OrderedIDs []string `json:"orderedIds"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.SessionID) == "" {
			return nil, errors.New("会话 ID 不能为空")
		}
		if res, routed, err := s.routeRemoteChatTurnAction(ctx, p.SessionID, "peer.reorderChatQueuedMessages", map[string]any{
			"orderedIds": p.OrderedIDs,
		}, true, false); routed && err == nil {
			return res, nil
		}
		return s.sched.ReorderChatQueuedMessages(ctx, p.SessionID, p.OrderedIDs)

	case "clearChatQueuedMessages":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.SessionID) == "" {
			return nil, errors.New("会话 ID 不能为空")
		}
		if res, routed, err := s.routeRemoteChatTurnAction(ctx, p.SessionID, "peer.clearChatQueuedMessages", nil, true, false); routed && err == nil {
			return res, nil
		}
		return s.sched.ClearChatQueuedMessages(ctx, p.SessionID)

	case "sendChatQueuedMessageNow":
		var p struct {
			SessionID string `json:"sessionId"`
			QueuedID  string `json:"queuedId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.SessionID) == "" || strings.TrimSpace(p.QueuedID) == "" {
			return nil, errors.New("会话 ID 和排队消息 ID 不能为空")
		}
		if res, routed, err := s.routeRemoteChatTurnAction(ctx, p.SessionID, "peer.sendChatQueuedMessageNow", map[string]any{
			"queuedId": p.QueuedID,
		}, true, true); routed {
			return res, err
		}
		return s.sched.SendChatQueuedMessageNow(ctx, p.SessionID, p.QueuedID)

	case "searchChatRefs":
		var p struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		return s.sched.SearchChatRefs(ctx, p.Query, p.Limit), nil

	case "convertChatToTask":
		var p struct {
			SessionID  string `json:"sessionId"`
			MessageID  string `json:"messageId"`
			CreateTask bool   `json:"createTask"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.SessionID) == "" {
			return nil, errors.New("会话 ID 不能为空")
		}
		return s.sched.ConvertChatToTask(ctx, p.SessionID, p.MessageID, p.CreateTask)

	case "previewSound":
		var p struct {
			Preset string `json:"preset"`
			Volume *int   `json:"volume"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		vol := 80
		if p.Volume != nil {
			vol = *p.Volume
		}
		if vol <= 0 {
			return map[string]bool{"ok": true}, nil
		}
		desktop.PlaySoundPreset(p.Preset, vol)
		if s.sched != nil {
			s.sched.RecordSoundAudit("ui_sound", p.Preset, "previewSound", "")
		}
		return map[string]bool{"ok": true}, nil

	case "syncSourceUpdate":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			if _, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.syncSourceUpdate", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
			}, 20*time.Second); err != nil {
				return nil, err
			}
			s.triggerFastPeerSyncPull()
			return s.sched.Snapshot(ctx)
		}
		if err := s.sched.SyncSourceUpdateToAgent(ctx, p.TaskID); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "dismissSourceUpdate":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.DismissSourceUpdate(ctx, p.TaskID); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "dismissSourceUpdates":
		var p struct {
			TaskIDs []string `json:"taskIds"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		cnt, err := s.sched.DismissSourceUpdates(ctx, p.TaskIDs)
		if err != nil {
			return nil, err
		}
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"dismissed": cnt, "snapshot": snap}, nil

	case "searchLinkableContexts":
		var p struct {
			TaskID string `json:"taskId"`
			Query  string `json:"query"`
			Kind   string `json:"kind"` // all | yunxiao | dingtalk
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		items, err := s.sched.SearchLinkableContexts(ctx, p.TaskID, p.Query, p.Kind)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items}, nil

	case "linkContextToTask":
		var p struct {
			TaskID  string               `json:"taskId"`
			Context domain.LinkedContext `json:"context"`
			Lean    bool                 `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("参数无效")
		}
		updated, linked, err := s.sched.LinkContextToTask(ctx, p.TaskID, p.Context)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"task": updated, "linked": linked, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": updated, "linked": linked, "snapshot": snap}, nil

	case "resolveLinkedContext":
		var p struct {
			TaskID    string `json:"taskId"`
			ContextID string `json:"contextId"`
			Action    string `json:"action"` // confirm | dismiss | unlink
			Lean      bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" || strings.TrimSpace(p.ContextID) == "" {
			return nil, errors.New("参数无效")
		}
		updated, err := s.sched.ResolveLinkedContext(ctx, p.TaskID, p.ContextID, p.Action)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"task": updated, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": updated, "snapshot": snap}, nil

	case "getLinkedContextDetail":
		var p struct {
			TaskID    string `json:"taskId"`
			ContextID string `json:"contextId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" || strings.TrimSpace(p.ContextID) == "" {
			return nil, errors.New("参数无效")
		}
		item, previews, err := s.sched.GetLinkedContextDetail(ctx, p.TaskID, p.ContextID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"context": item, "mediaPreviews": previews}, nil

	case "feedLinkedContextToAgent":
		var p struct {
			TaskID    string `json:"taskId"`
			ContextID string `json:"contextId"` // empty = feed all unfed confirmed linked contexts & latest source update
			Lean      bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("参数无效")
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.feedLinkedContextToAgent", map[string]any{
				"taskId":    remote.TaskID,
				"syncKey":   remote.SyncKey,
				"contextId": p.ContextID,
				"lean":      true,
			}, 20*time.Second)
			if err != nil {
				return nil, err
			}
			var mode any = "sent"
			var fedCount any = 1
			var tk any
			if mp, ok := resp.Data.(map[string]any); ok {
				if v, ok := mp["mode"]; ok {
					mode = v
				}
				if v, ok := mp["fedCount"]; ok {
					fedCount = v
				}
				tk = mp["task"]
			}
			if tk != nil {
				tk = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, tk)
			} else {
				tk, _ = s.sched.TaskDetail(ctx, remote.TaskID)
			}
			if p.Lean {
				return map[string]any{"mode": mode, "fedCount": fedCount, "task": tk, "stateVersion": s.sched.CurrentStateVersion()}, nil
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{"mode": mode, "fedCount": fedCount, "task": tk, "snapshot": snap}, nil
		}
		mode, fedCount, updated, err := s.sched.FeedLinkedContextToAgent(ctx, p.TaskID, p.ContextID)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"mode": mode, "fedCount": fedCount, "task": updated, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"mode": mode, "fedCount": fedCount, "task": updated, "snapshot": snap}, nil

	case "restoreSourceNotice":
		var p struct {
			TaskID  string `json:"taskId"`
			EventID string `json:"eventId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.RestoreSourceNotice(ctx, p.TaskID, p.EventID); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "deleteSourceNotices":
		var p struct {
			ActiveTaskIDs []string                    `json:"activeTaskIds"`
			Dismissed     []scheduler.SourceNoticeRef `json:"dismissed"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		deleted, err := s.sched.DeleteSourceNotices(ctx, p.ActiveTaskIDs, p.Dismissed)
		if err != nil {
			return nil, err
		}
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "deleted": deleted, "snapshot": snap}, nil

	case "pickAndAttachFile":
		var p struct {
			TaskID     string `json:"taskId"`
			DeliverNow *bool  `json:"deliverNow"`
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
		deliver := true
		if p.DeliverNow != nil {
			deliver = *p.DeliverNow
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok && isRemoteTaskActiveOrDeliver(remote, deliver) {
			att, err := s.forwardLocalFileToRemotePeer(ctx, remote, filePath, deliver)
			if err != nil {
				return nil, err
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"attachment":     att,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		att, err := s.sched.AttachFileWithMode(ctx, p.TaskID, filePath, deliver)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"attachment": att, "snapshot": snap}, nil

	case "attachFilePaths":
		var p struct {
			TaskID     string   `json:"taskId"`
			Paths      []string `json:"paths"`
			DeliverNow *bool    `json:"deliverNow"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if len(p.Paths) == 0 {
			return nil, errors.New("未提供附件路径")
		}
		if len(p.Paths) > 20 {
			return nil, errors.New("单次最多拖入 20 个附件")
		}
		deliver := true
		if p.DeliverNow != nil {
			deliver = *p.DeliverNow
		}
		resolvedPaths := make([]string, 0, len(p.Paths))
		for _, fp := range p.Paths {
			absPath, aErr := s.resolveAllowedLocalFile(ctx, fp, p.TaskID)
			if aErr != nil {
				return nil, aErr
			}
			resolvedPaths = append(resolvedPaths, absPath)
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok && isRemoteTaskActiveOrDeliver(remote, deliver) {
			attached := make([]any, 0, len(resolvedPaths))
			names := make([]string, 0, len(resolvedPaths))
			singleDeliver := deliver && len(resolvedPaths) == 1
			for _, absPath := range resolvedPaths {
				att, err := s.forwardLocalFileToRemotePeer(ctx, remote, absPath, singleDeliver)
				if err != nil {
					return nil, err
				}
				attached = append(attached, att)
				if mp, ok := att.(map[string]any); ok {
					nm, _ := mp["name"].(string)
					sp, _ := mp["storedPath"].(string)
					if nm != "" && sp != "" {
						names = append(names, fmt.Sprintf("%s（%s）", nm, sp))
					} else if nm != "" {
						names = append(names, nm)
					}
				}
			}
			if deliver && !singleDeliver && len(names) > 0 {
				msg := "【新增只读附件】" + strings.Join(names, "；")
				if _, sendErr := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.sendSteer", map[string]any{
					"taskId":  remote.TaskID,
					"syncKey": remote.SyncKey,
					"text":    msg,
				}, 20*time.Second); sendErr != nil {
					return nil, sendErr
				}
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"attachments":    attached,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		var attached []domain.Attachment
		var names []string
		// Stage all files quietly first so dropping N files sends ONE bundled steer message instead of N spam turns!
		for _, absPath := range resolvedPaths {
			att, err := s.sched.AttachFileWithMode(ctx, p.TaskID, absPath, false)
			if err != nil {
				return nil, err
			}
			attached = append(attached, att)
			names = append(names, fmt.Sprintf("%s（%s）", att.Name, att.StoredPath))
		}
		if deliver && len(attached) > 0 {
			msg := "【新增只读附件】" + strings.Join(names, "；")
			if sendErr := s.sched.SendSteer(ctx, p.TaskID, msg); sendErr != nil {
				return nil, sendErr
			}
			for i := range attached {
				attached[i].Delivered = true
				_ = s.store.SaveAttachment(ctx, attached[i])
			}
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"attachments": attached, "snapshot": snap}, nil

	case "attachText":
		var p struct {
			TaskID  string `json:"taskId"`
			Name    string `json:"name"`
			Content string `json:"content"`
			Lean    bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok && isRemoteTaskActiveOrDeliver(remote, true) {
			nm := strings.TrimSpace(p.Name)
			if nm == "" {
				nm = "note.txt"
			}
			resp, _, err := s.pushAttachmentBytesToRemotePeer(ctx, remote.OwnerHostID, remote.TaskID, remote.SyncKey, nm, "text/plain; charset=utf-8", []byte(p.Content), "", true, 25*time.Second)
			if err != nil {
				return nil, err
			}
			var remoteAtt any
			if mp, ok := resp.Data.(map[string]any); ok {
				remoteAtt = mp["attachment"]
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"attachment":     remoteAtt,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		att, err := s.sched.AttachText(ctx, p.TaskID, p.Name, p.Content)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"attachment": att}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"attachment": att, "snapshot": snap}, nil

	case "reviewAccept":
		var p struct {
			TaskID                string                       `json:"taskId"`
			Writeback             bool                         `json:"writeback"`
			Note                  string                       `json:"note"`
			StatusID              string                       `json:"statusId"`
			StatusName            string                       `json:"statusName"`
			SubtaskIDs            *[]string                    `json:"subtaskIds,omitempty"`
			SubtaskStatuses       []domain.SubtaskTargetStatus `json:"subtaskStatuses,omitempty"`
			ReleaseStage          domain.ReleaseStage          `json:"releaseStage,omitempty"`
			ReleaseBatch          string                       `json:"releaseBatch,omitempty"`
			ReleaseNotes          string                       `json:"releaseNotes,omitempty"`
			DirectProd            bool                         `json:"directProd,omitempty"`
			MarkSourceReleasedIDs []string                     `json:"markSourceReleasedIds,omitempty"`
			Lean                  bool                         `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			var (
				resp connectproto.MobileRPCResponse
				err  error
			)
			if s.isKnownOfflineDesktopPeer(ctx, remote.OwnerHostID) {
				err = &connect.PeerUnreachableError{HostID: remote.OwnerHostID, HostName: remote.OwnerName, Reason: "peer_offline"}
			} else {
				payload := map[string]any{
					"taskId":                remote.TaskID,
					"syncKey":               remote.SyncKey,
					"writeback":             p.Writeback,
					"note":                  p.Note,
					"statusId":              p.StatusID,
					"statusName":            p.StatusName,
					"subtaskIds":            p.SubtaskIDs,
					"subtaskStatuses":       p.SubtaskStatuses,
					"releaseStage":          p.ReleaseStage,
					"releaseBatch":          p.ReleaseBatch,
					"releaseNotes":          p.ReleaseNotes,
					"directProd":            p.DirectProd,
					"markSourceReleasedIds": p.MarkSourceReleasedIDs,
				}
				if p.SubtaskIDs != nil && len(*p.SubtaskIDs) > 0 {
					subSKs := make([]string, len(*p.SubtaskIDs))
					for i, sid := range *p.SubtaskIDs {
						subSKs[i] = s.resolveTaskSyncKey(ctx, sid, nil)
					}
					payload["subtaskSyncKeys"] = subSKs
				}
				if len(p.SubtaskStatuses) > 0 {
					stSKs := make([]string, len(p.SubtaskStatuses))
					for i, st := range p.SubtaskStatuses {
						stSKs[i] = s.resolveTaskSyncKey(ctx, st.TaskID, nil)
					}
					payload["subtaskStatusSyncKeys"] = stSKs
				}
				if len(p.MarkSourceReleasedIDs) > 0 {
					msSKs := make([]string, len(p.MarkSourceReleasedIDs))
					for i, mid := range p.MarkSourceReleasedIDs {
						msSKs[i] = s.resolveTaskSyncKey(ctx, mid, nil)
					}
					payload["markSourceReleasedSyncKeys"] = msSKs
				}
				acceptTimeout := 12 * time.Second
				if !p.Writeback {
					acceptTimeout = 6 * time.Second
				}
				resp, err = s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.reviewAccept", payload, acceptTimeout)
			}
			if err != nil {
				if !isPeerUnreachable(err) {
					return nil, err
				}
				// Peer offline -> clear remote ownership locally and fall through to local ReviewAcceptWithSubtaskStatuses!
				if s.store != nil {
					_, _ = s.store.UpdateTask(ctx, p.TaskID, func(cur *domain.Task) (bool, error) {
						if strings.TrimSpace(cur.OwnerHostID) == "" && strings.TrimSpace(cur.OwnerHostName) == "" && strings.TrimSpace(cur.ActiveRunID) == "" {
							return false, nil
						}
						cur.OwnerHostID = ""
						cur.OwnerHostName = ""
						cur.ActiveRunID = ""
						return true, nil
					})
				}
			} else {
				hint := ""
				var releaseRec any
				markedReleasedCount := 0
				if mp, ok := resp.Data.(map[string]any); ok {
					if hv, ok := mp["hint"].(string); ok {
						hint = hv
					}
					releaseRec = mp["release"]
					if mv, ok := mp["markedReleasedCount"].(float64); ok {
						markedReleasedCount = int(mv)
					}
				}
				snap, _ := s.snapshotAfterRemoteOwnerAction(ctx, p.TaskID, resp.Data, domain.StatusDone, true)
				return map[string]any{
					"hint":                hint,
					"release":             releaseRec,
					"markedReleasedCount": markedReleasedCount,
					"snapshot":            snap,
					"remoteHostId":        remote.OwnerHostID,
					"remoteHostName":      remote.OwnerName,
				}, nil
			}
		}
		var selIDs []string
		hasSel := false
		if p.SubtaskIDs != nil {
			selIDs = *p.SubtaskIDs
			hasSel = true
		}
		hint, err := s.sched.ReviewAcceptWithSubtaskStatuses(ctx, p.TaskID, p.Writeback, p.Note, p.StatusID, p.StatusName, selIDs, hasSel, p.SubtaskStatuses)
		if err != nil {
			return nil, err
		}
		var releaseRec *domain.ReleaseRecord
		markedReleasedCount := 0
		if len(p.MarkSourceReleasedIDs) > 0 {
			if n, mErr := s.sched.MarkTasksReleased(ctx, domain.MarkReleasedRequest{
				TaskIDs: p.MarkSourceReleasedIDs,
				Batch:   p.ReleaseBatch,
				Notes:   p.ReleaseNotes,
			}); mErr == nil {
				markedReleasedCount = n
			} else if hint == "" {
				hint = "已验收，但批量标记关联待发项失败：" + mErr.Error()
			} else {
				hint += "；批量标记关联待发项失败：" + mErr.Error()
			}
		} else if p.ReleaseStage != "" {
			if accTask, gErr := s.store.GetTask(ctx, p.TaskID); gErr == nil && accTask != nil &&
				accTask.Status != domain.StatusCancelled &&
				(accTask.Release == nil || (len(accTask.Release.SourceTaskIDs) == 0 && accTask.Release.DeployMode == "")) {
				effStage := p.ReleaseStage
				if strings.EqualFold(string(effStage), "none") {
					effStage = domain.ReleaseStageNone
				}
				if effStage != domain.ReleaseStageNone || (accTask.Release != nil && accTask.Release.Stage != "") {
					if rec, stErr := s.sched.StageTaskReleaseFast(ctx, p.TaskID, effStage, p.ReleaseBatch, p.ReleaseNotes, p.DirectProd); stErr == nil {
						releaseRec = rec
					} else if hint == "" {
						hint = "已验收，但更新待发清单失败：" + stErr.Error()
					} else {
						hint += "；更新待发清单失败：" + stErr.Error()
					}
				}
			}
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{
				"hint":                hint,
				"release":             releaseRec,
				"markedReleasedCount": markedReleasedCount,
			}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{
			"hint":                hint,
			"release":             releaseRec,
			"markedReleasedCount": markedReleasedCount,
			"snapshot":            snap,
		}, nil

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
			Lean      bool             `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			feedbackText := p.Feedback
			if strings.TrimSpace(feedbackText) != "" {
				localRepo := s.resolveLocalRepoPathForInlineRewrite(ctx, "", "", remote.TaskID)
				if rewritten, n := s.stageInlinePromptPathsForRemotePeer(ctx, remote.OwnerHostID, remote.TaskID, remote.SyncKey, feedbackText, localRepo); n > 0 {
					feedbackText = rewritten
				}
			}
			payload := map[string]any{
				"taskId":    remote.TaskID,
				"syncKey":   remote.SyncKey,
				"feedback":  feedbackText,
				"stationId": p.StationID,
			}
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.reviewRework", payload, 20*time.Second)
			if err != nil {
				return nil, err
			}
			return s.snapshotAfterRemoteOwnerAction(ctx, p.TaskID, resp.Data, domain.StatusRunning, false)
		}
		if err := s.sched.ReviewRework(ctx, p.TaskID, p.Feedback, p.StationID); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "abortTask":
		var p struct {
			TaskID string `json:"taskId"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveOrDiscoverRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.abortTask", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
			}, 15*time.Second)
			if err != nil {
				if isPeerUnreachable(err) {
					s.forceLocalAbortRemoteTask(ctx, p.TaskID, domain.StatusPaused, "已中止（原执行主机离线）")
					return s.sched.Snapshot(ctx)
				}
				return nil, err
			}
			return s.snapshotAfterRemoteOwnerAction(ctx, p.TaskID, resp.Data, domain.StatusPaused, true)
		}
		if err := s.sched.AbortTask(ctx, p.TaskID); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "appendSubtasks":
		var p struct {
			TaskID     string   `json:"taskId"`
			AddTaskIDs []string `json:"addTaskIds"`
			Note       string   `json:"note"`
			Lean       bool     `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			addSKs := make([]string, len(p.AddTaskIDs))
			for i, aid := range p.AddTaskIDs {
				addSKs[i] = s.resolveTaskSyncKey(ctx, aid, nil)
			}
			s.ensureTasksAndAttachmentsSyncedToPeer(ctx, remote.OwnerHostID, p.AddTaskIDs, addSKs)
			noteText := p.Note
			if strings.TrimSpace(noteText) != "" {
				localRepo := s.resolveLocalRepoPathForInlineRewrite(ctx, "", "", remote.TaskID)
				if rewritten, n := s.stageInlinePromptPathsForRemotePeer(ctx, remote.OwnerHostID, remote.TaskID, remote.SyncKey, noteText, localRepo); n > 0 {
					noteText = rewritten
				}
			}
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.appendSubtasks", map[string]any{
				"taskId":          remote.TaskID,
				"syncKey":         remote.SyncKey,
				"addTaskIds":      p.AddTaskIDs,
				"addTaskSyncKeys": addSKs,
				"note":            noteText,
				"lean":            true,
			}, 25*time.Second)
			if err != nil {
				return nil, err
			}
			s.triggerFastPeerSyncPull()
			var remoteRes any
			var remoteTask any
			if mp, ok := resp.Data.(map[string]any); ok {
				remoteRes = mp["result"]
				remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
			}
			if p.Lean {
				if remoteTask == nil {
					remoteTask, _ = s.sched.TaskDetail(ctx, p.TaskID)
				}
				return map[string]any{
					"result":         remoteRes,
					"task":           remoteTask,
					"stateVersion":   s.sched.CurrentStateVersion(),
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"result":         remoteRes,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		res, err := s.sched.AppendSubtasksToTask(ctx, p.TaskID, p.AddTaskIDs, p.Note)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"result": res}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"result": res, "snapshot": snap}, nil

	case "removeSubtask":
		var p struct {
			TaskID        string `json:"taskId"`
			SubtaskID     string `json:"subtaskId"`
			Note          string `json:"note"`
			RevertChanges bool   `json:"revertChanges"`
			Lean          bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.removeSubtask", map[string]any{
				"taskId":         remote.TaskID,
				"syncKey":        remote.SyncKey,
				"subtaskId":      p.SubtaskID,
				"subtaskSyncKey": s.resolveTaskSyncKey(ctx, p.SubtaskID, nil),
				"note":           p.Note,
				"revertChanges":  p.RevertChanges,
				"lean":           true,
			}, 25*time.Second)
			if err != nil {
				return nil, err
			}
			s.triggerFastPeerSyncPull()
			var remoteRes any
			var remoteTask any
			if mp, ok := resp.Data.(map[string]any); ok {
				remoteRes = mp["result"]
				remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
			}
			if p.Lean {
				if remoteTask == nil {
					remoteTask, _ = s.sched.TaskDetail(ctx, p.TaskID)
				}
				return map[string]any{
					"result":         remoteRes,
					"task":           remoteTask,
					"stateVersion":   s.sched.CurrentStateVersion(),
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"result":         remoteRes,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		res, err := s.sched.RemoveSubtaskFromTask(ctx, p.TaskID, p.SubtaskID, p.Note, p.RevertChanges)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"result": res}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"result": res, "snapshot": snap}, nil

	case "resetTaskToInbox":
		var p struct {
			TaskID string `json:"taskId"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.resetTaskToInbox", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
				"lean":    true,
			}, 15*time.Second)
			if err != nil {
				if !isPeerUnreachable(err) {
					return nil, err
				}
				s.forceLocalAbortRemoteTask(ctx, p.TaskID, domain.StatusCancelled, "")
			} else {
				if s.store != nil {
					rCtx := store.WithWriteOrigin(ctx, store.OriginRemoteSync)
					_, _ = s.store.UpdateTaskQuiet(rCtx, p.TaskID, func(cur *domain.Task) (bool, error) {
						cur.Status = domain.StatusInbox
						cur.OwnerHostID = ""
						cur.OwnerHostName = ""
						cur.ActiveRunID = ""
						cur.QueueOrder = 0
						cur.ActiveCheckpoint = nil
						return true, nil
					})
				}
				if p.Lean {
					var remoteTask any
					if mp, ok := resp.Data.(map[string]any); ok {
						remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
					}
					s.triggerFastPeerSyncPull()
					if remoteTask == nil {
						remoteTask, _ = s.sched.TaskDetail(ctx, p.TaskID)
					}
					return map[string]any{
						"task":           remoteTask,
						"stateVersion":   s.sched.CurrentStateVersion(),
						"remoteHostId":   remote.OwnerHostID,
						"remoteHostName": remote.OwnerName,
					}, nil
				}
				return s.snapshotAfterRemoteOwnerAction(ctx, p.TaskID, resp.Data, domain.StatusInbox, true)
			}
		} else {
			s.bestEffortAbortRemoteActiveTask(ctx, p.TaskID)
		}
		if err := s.sched.ResetTaskToInbox(ctx, p.TaskID); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "withdrawQueued":
		var p struct {
			TaskID string `json:"taskId"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.withdrawQueued", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
			}, 15*time.Second)
			if err != nil {
				if isPeerUnreachable(err) {
					s.forceLocalAbortRemoteTask(ctx, p.TaskID, domain.StatusInbox, "")
					return s.sched.Snapshot(ctx)
				}
				return nil, err
			}
			return s.snapshotAfterRemoteOwnerAction(ctx, p.TaskID, resp.Data, domain.StatusInbox, true)
		}
		if err := s.sched.WithdrawQueued(ctx, p.TaskID); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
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
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		remoteArchive, isRemoteArchive := s.resolveRemoteTaskOwner(ctx, p.TaskID)
		if s.bestEffortAbortRemoteActiveTask(ctx, p.TaskID) ||
			(isRemoteArchive && remoteArchive != nil && remoteArchive.Task != nil &&
				(remoteArchive.Task.Status == domain.StatusRunning || remoteArchive.Task.Status == domain.StatusNeedsMe || remoteArchive.Task.Status == domain.StatusQueued)) {
			s.forceLocalAbortRemoteTask(ctx, p.TaskID, domain.StatusCancelled, "")
		}
		if err := s.sched.ArchiveTask(ctx, p.TaskID); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "archiveAllHistory":
		count, err := s.sched.ArchiveAllHistory(ctx)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"count": count, "snapshot": snap}, nil

	case "deleteTask":
		var p struct {
			TaskID     string `json:"taskId"`
			SyncRemote bool   `json:"syncRemote"`
			Lean       bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		remoteDel, isRemoteDel := s.resolveRemoteTaskOwner(ctx, p.TaskID)
		if s.bestEffortAbortRemoteActiveTask(ctx, p.TaskID) ||
			(isRemoteDel && remoteDel != nil && remoteDel.Task != nil &&
				(remoteDel.Task.Status == domain.StatusRunning || remoteDel.Task.Status == domain.StatusNeedsMe || remoteDel.Task.Status == domain.StatusQueued)) {
			s.forceLocalAbortRemoteTask(ctx, p.TaskID, domain.StatusCancelled, "")
		}
		remoteSynced, remoteWarn, err := s.sched.DeleteTaskWithOptions(ctx, p.TaskID, p.SyncRemote)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			res := map[string]any{
				"deletedTaskId": p.TaskID,
				"stateVersion":  s.sched.CurrentStateVersion(),
			}
			if p.SyncRemote {
				res["remoteSynced"] = remoteSynced
				res["remoteWarning"] = remoteWarn
			}
			return res, nil
		}
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		if p.SyncRemote {
			return map[string]any{"snapshot": snap, "remoteSynced": remoteSynced, "remoteWarning": remoteWarn}, nil
		}
		return snap, nil

	case "deleteTasks":
		var p struct {
			TaskIDs    []string `json:"taskIds"`
			SyncRemote bool     `json:"syncRemote"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		abortedSet := make(map[string]bool)
		for _, abortedID := range s.bestEffortAbortRemoteActiveTasks(ctx, p.TaskIDs) {
			abortedSet[abortedID] = true
			s.forceLocalAbortRemoteTask(ctx, abortedID, domain.StatusCancelled, "")
		}
		for _, tid := range p.TaskIDs {
			tid = strings.TrimSpace(tid)
			if tid == "" || abortedSet[tid] {
				continue
			}
			if rem, ok := s.resolveRemoteTaskOwner(ctx, tid); ok && rem != nil && rem.Task != nil &&
				(rem.Task.Status == domain.StatusRunning || rem.Task.Status == domain.StatusNeedsMe || rem.Task.Status == domain.StatusQueued) {
				s.forceLocalAbortRemoteTask(ctx, tid, domain.StatusCancelled, "")
			}
		}
		deleted, remoteSynced, errs, err := s.sched.DeleteTasksWithOptions(ctx, p.TaskIDs, p.SyncRemote)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"deleted": deleted, "remoteSynced": remoteSynced, "errors": errs, "snapshot": snap}, nil

	case "shelveTask":
		var p struct {
			TaskID string `json:"taskId"`
			WakeAt string `json:"wakeAt"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var wakePtr *time.Time
		if strings.TrimSpace(p.WakeAt) != "" {
			wt, err := scheduler.ParseFlexibleScheduleTime(p.WakeAt)
			if err != nil {
				return nil, err
			}
			wakePtr = &wt
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.shelveTask", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
				"wakeAt":  p.WakeAt,
				"lean":    true,
			}, 15*time.Second)
			if err != nil {
				if !isPeerUnreachable(err) {
					return nil, err
				}
				// Peer unreachable -> fall back to local shelve (shelveTaskUntil clears OwnerHostID/OwnerHostName).
			} else {
				if s.store != nil {
					rCtx := store.WithWriteOrigin(ctx, store.OriginRemoteSync)
					_, _ = s.store.UpdateTaskQuiet(rCtx, p.TaskID, func(cur *domain.Task) (bool, error) {
						cur.Status = domain.StatusShelved
						cur.Phase = "已搁置"
						cur.OwnerHostID = ""
						cur.OwnerHostName = ""
						cur.ActiveRunID = ""
						cur.ActiveCheckpoint = nil
						cur.ShelvedUntil = wakePtr
						return true, nil
					})
				}
				if p.Lean {
					var remoteTask any
					if mp, ok := resp.Data.(map[string]any); ok {
						remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
					}
					s.triggerFastPeerSyncPull()
					if remoteTask == nil {
						remoteTask, _ = s.store.GetTaskMeta(ctx, p.TaskID)
					}
					return map[string]any{
						"task":           remoteTask,
						"stateVersion":   s.sched.CurrentStateVersion(),
						"remoteHostId":   remote.OwnerHostID,
						"remoteHostName": remote.OwnerName,
					}, nil
				}
				return s.snapshotAfterRemoteOwnerAction(ctx, p.TaskID, resp.Data, domain.StatusShelved, true)
			}
		}
		task, err := s.sched.ShelveTaskUntil(ctx, p.TaskID, wakePtr)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"task": task, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		return s.sched.Snapshot(ctx)

	case "shelveTasks":
		var p struct {
			TaskIDs []string `json:"taskIds"`
			WakeAt  string   `json:"wakeAt"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var wakePtr *time.Time
		if strings.TrimSpace(p.WakeAt) != "" {
			wt, err := scheduler.ParseFlexibleScheduleTime(p.WakeAt)
			if err != nil {
				return nil, err
			}
			wakePtr = &wt
		}
		s.bestEffortAbortRemoteActiveTasks(ctx, p.TaskIDs)
		count, err := s.sched.ShelveTasksUntil(ctx, p.TaskIDs, wakePtr)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"count": count, "snapshot": snap}, nil

	case "unshelveTask":
		var p struct {
			TaskID       string `json:"taskId"`
			TargetStatus string `json:"targetStatus"`
			Lean         bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		task, err := s.sched.UnshelveTask(ctx, p.TaskID, p.TargetStatus)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"task": task, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		return s.sched.Snapshot(ctx)

	case "reopenTask":
		var p struct {
			TaskID       string `json:"taskId"`
			TargetStatus string `json:"targetStatus"`
			Lean         bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		task, err := s.sched.ReopenTask(ctx, p.TaskID, p.TargetStatus)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"task": task, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		return s.sched.Snapshot(ctx)

	case "unarchiveTask":
		var p struct {
			TaskID       string `json:"taskId"`
			TargetStatus string `json:"targetStatus"`
			Lean         bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.UnarchiveTask(ctx, p.TaskID, p.TargetStatus); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "cleanupWorkspaces":
		cfg, _ := s.store.LoadSettings(ctx)
		removed, err := s.sched.Workspace().CleanupExpiredWorkspaces(ctx, cfg.RetentionDays)
		if err != nil {
			return nil, err
		}
		s.sched.RefreshRetentionDue(ctx)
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
		rawDir := strings.TrimSpace(p.Path)
		if isUNCPath(rawDir) {
			return nil, errors.New("安全限制：不支持直接打开网络 UNC 路径")
		}
		absPath, absErr := filepath.Abs(rawDir)
		if absErr != nil || isUNCPath(absPath) {
			return nil, errors.New("无效目录路径")
		}
		if isBlockedExecutablePath(absPath) {
			return nil, errors.New("安全限制：禁止直接运行本地可执行程序或应用包（" + filepath.Base(absPath) + "），请在访达/资源管理器中查看")
		}
		info, stErr := os.Stat(absPath)
		if stErr != nil || !info.IsDir() {
			return nil, errors.New("目标目录不存在")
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

	case "relaunchElevated":
		args := append(append([]string{}, s.extraArgs...), "--wait-relaunch")
		if err := desktop.RelaunchElevated(args); err != nil {
			return nil, err
		}
		if s.ctrl != nil {
			go func() {
				time.Sleep(120 * time.Millisecond)
				s.ctrl.ForceQuit()
			}()
		}
		return map[string]bool{"relaunching": true}, nil

	case "quitForReopen":
		if s.ctrl != nil {
			go func() {
				time.Sleep(180 * time.Millisecond)
				s.ctrl.ForceQuit()
			}()
		}
		return map[string]bool{"quitting": true}, nil

	case "appInfo":
		return buildinfo.Current(s.store.RootDir()), nil

	case "openDataDir":
		return map[string]bool{"ok": true}, desktop.OpenInExplorer(s.store.RootDir())

	case "checkUpdate":
		var p struct {
			ForceRefresh *bool `json:"forceRefresh"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		forceRefresh := true
		if p.ForceRefresh != nil {
			forceRefresh = *p.ForceRefresh
		}
		cCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return s.runUpdaterCheckCached(cCtx, forceRefresh)

	case "checkMultiHostUpdates":
		var p struct {
			PollOnly     bool `json:"pollOnly"`
			ForceRefresh bool `json:"forceRefresh"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		return s.checkMultiHostUpdates(ctx, p.PollOnly, p.ForceRefresh)

	case "triggerRemotePeerUpdate":
		var p struct {
			HostID        string `json:"hostId"`
			TargetVersion string `json:"targetVersion"`
			Force         bool   `json:"force"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		res := s.triggerOneRemotePeerUpdate(ctx, p.HostID, p.TargetVersion, p.Force)
		if !res.Accepted && !res.Busy && !res.AlreadyLatest && res.Status != "unsupported_version" && res.Error != "" {
			return res, errors.New(res.Error)
		}
		return res, nil

	case "triggerMultiHostUpdate":
		var p struct {
			HostIDs       []string `json:"hostIds"`
			IncludeSelf   bool     `json:"includeSelf"`
			TargetVersion string   `json:"targetVersion"`
			Force         bool     `json:"force"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.triggerMultiHostUpdate(ctx, p.HostIDs, p.IncludeSelf, p.TargetVersion, p.Force)

	case "peerTriggerSelfUpdate":
		var p struct {
			TargetVersion string `json:"targetVersion"`
			Force         bool   `json:"force"`
		}
		_ = json.Unmarshal(raw, &p)
		return s.StartControlledSelfUpdate(ctx, p.TargetVersion, p.Force, "connect"), nil

	case "peerGetSelfUpdateStatus":
		return s.GetSelfUpdateStatus(ctx), nil

	case "downloadAndInstallUpdate":
		var p struct {
			TargetVersion string `json:"targetVersion"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		targetVersion := strings.TrimSpace(p.TargetVersion)

		s.selfUpdMu.Lock()
		if s.selfUpdInFlight {
			s.selfUpdMu.Unlock()
			return nil, errors.New("更新已在进行中")
		}
		s.selfUpdInFlight = true
		s.selfUpdState = "downloading"
		s.selfUpdProgress = 5
		if targetVersion != "" {
			s.selfUpdTargetVer = targetVersion
		}
		s.selfUpdError = ""
		s.selfUpdUpdatedAt = time.Now().UTC()
		s.selfUpdMu.Unlock()

		defer func() {
			s.selfUpdMu.Lock()
			if s.selfUpdState != "restarting" {
				s.selfUpdInFlight = false
			}
			s.selfUpdMu.Unlock()
		}()

		uCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		s.reportSelfUpdateProgress("downloading", targetVersion, "", 5)
		res, err := s.runUpdaterDownloadAndInstallForVersion(uCtx, targetVersion, func(ev updater.ProgressEvent) {
			s.reportSelfUpdateProgress(mapProgressStageToSyncState(ev.Stage), targetVersion, "", ev.Percent)
			if s.ctrl != nil {
				s.ctrl.PushEvent("update:progress", ev)
			}
		})
		if err != nil {
			s.selfUpdMu.Lock()
			s.selfUpdInFlight = false
			s.selfUpdMu.Unlock()
			s.reportSelfUpdateProgress("failed", targetVersion, err.Error(), 0)
			return nil, err
		}
		if res.NeedExit {
			s.reportSelfUpdateProgress("restarting", targetVersion, "", 100)
			if s.ctrl != nil {
				go func() {
					time.Sleep(600 * time.Millisecond)
					if s.sched != nil {
						qCtx, qCancel := context.WithTimeout(context.Background(), 6*time.Second)
						s.sched.PrepareQuit(qCtx, true)
						qCancel()
					}
					s.ctrl.ForceQuit()
				}()
			}
		} else {
			s.selfUpdMu.Lock()
			s.selfUpdInFlight = false
			s.selfUpdMu.Unlock()
			s.reportSelfUpdateProgress("idle", targetVersion, "", 100)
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

	// ===== Smart Suite RPCs (#1-#10, #12-#15, #17-#22, #24-#26) =====
	case "analyzeTaskPreflight":
		var p struct {
			TaskID   string `json:"taskId"`
			RepoPath string `json:"repoPath"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.AnalyzeTaskPreflight(ctx, p.TaskID, p.RepoPath)

	case "findSimilarTasks":
		var p struct {
			TaskID string `json:"taskId"`
			Limit  int    `json:"limit"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.FindSimilarTasks(ctx, p.TaskID, p.Limit)

	case "detectWorkspaceConflicts":
		var p struct {
			TaskID     string `json:"taskId"`
			RepoPath   string `json:"repoPath"`
			BranchName string `json:"branchName"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.DetectWorkspaceConflicts(ctx, p.TaskID, p.RepoPath, p.BranchName)

	case "prepareTaskSplit":
		var p struct {
			TaskID           string `json:"taskId"`
			Mode             string `json:"mode"`
			YunxiaoProjectID string `json:"yunxiaoProjectId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.PrepareTaskSplitWithProject(ctx, p.TaskID, p.Mode, p.YunxiaoProjectID)

	case "splitTaskProposal":
		var p struct {
			TaskID            string                    `json:"taskId"`
			UseAI             *bool                     `json:"useAi"`
			Mode              string                    `json:"mode"`
			ExtraPrompt       string                    `json:"extraPrompt"`
			LockedRoles       []string                  `json:"lockedRoles"`
			InspectCode       bool                      `json:"inspectCode"`
			CodeInspectMode   string                    `json:"codeInspectMode"`
			RepoPath          string                    `json:"repoPath"`
			RepoPaths         []string                  `json:"repoPaths"`
			RepoCanonicalID   string                    `json:"repoCanonicalId"`
			RepoCanonicalIDs  []string                  `json:"repoCanonicalIds"`
			FilePaths         []string                  `json:"filePaths"`
			FilePathsExplicit bool                       `json:"filePathsExplicit"`
			DraftItems        []domain.SubtaskSplitItem  `json:"draftItems"`
			DraftRationale    string                     `json:"draftRationale"`
			RevisionHistory   []domain.SplitRevisionTurn `json:"revisionHistory"`
			FreshReset        bool                       `json:"freshReset"`
			ProjectRules      string                     `json:"projectRules"`
			Station           string                     `json:"station"`
			SubAgent          string                     `json:"subAgent"`
			Model             string                     `json:"model"`
			Effort            string                     `json:"effort"`
			YunxiaoProjectID      string                         `json:"yunxiaoProjectId"`
			MergedTaskIDs         []string                       `json:"mergedTaskIds"`
			MergedTaskIDsExplicit bool                           `json:"mergedTaskIdsExplicit"`
			AnalyzeOnly           bool                           `json:"analyzeOnly"`
			ClarifyFollowUp       bool                           `json:"clarifyFollowUp"`
			PreserveDraftItems    bool                           `json:"preserveDraftItems"`
			IgnoreAmbiguityBlock  bool                           `json:"ignoreAmbiguityBlock"`
			AmbiguityPolicy       string                         `json:"ambiguityPolicy"`
			Clarifications        []domain.SplitClarificationItem `json:"clarifications"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if !connect.IsIncomingPeerRPC(ctx) && s.currentConnectManager() != nil {
			sk := s.resolveTaskSyncKey(ctx, strings.TrimSpace(p.TaskID), nil)
			workKey := fmt.Sprintf("split:prep:%s:%d", fallbackNonEmpty(sk, strings.TrimSpace(p.TaskID)), s.manualAutoRunSeq.Add(1))
			if polID, _, polRemote := s.resolvePolicyTargetForWorkKey(ctx, workKey); polRemote && polID != "" {
				fwd := s.buildRemoteSplitPayload(ctx, raw, p.TaskID, nil, p.MergedTaskIDs, p.RepoPath, p.RepoPaths)
				s.pushHotOpsToPeer(ctx, polID)
				resp, callErr := s.callRemoteOwnerAction(ctx, polID, "mobile.splitTaskProposal", fwd, 150*time.Second)
				if callErr == nil {
					s.triggerFastPeerSyncPull()
					return resp.Data, nil
				}
				if !errors.Is(callErr, connect.ErrPeerTargetIsSelf) && !isPeerUnreachable(callErr) {
					return nil, callErr
				}
			}
		}
		p.RepoPath, p.RepoPaths = s.resolveLocalSplitRepoPaths(ctx, p.RepoPath, p.RepoCanonicalID, p.RepoPaths, p.RepoCanonicalIDs)
		useAI := true
		if p.UseAI != nil {
			useAI = *p.UseAI
		}
		return s.sched.SplitTaskProposalWithOptions(ctx, p.TaskID, domain.SplitProposalOptions{
			UseAI:             useAI,
			Mode:              p.Mode,
			ExtraPrompt:       p.ExtraPrompt,
			LockedRoles:       p.LockedRoles,
			InspectCode:       p.InspectCode,
			CodeInspectMode:   p.CodeInspectMode,
			RepoPath:          p.RepoPath,
			RepoPaths:         p.RepoPaths,
			FilePaths:         p.FilePaths,
			FilePathsExplicit: p.FilePathsExplicit,
			DraftItems:        p.DraftItems,
			DraftRationale:    p.DraftRationale,
			RevisionHistory:   p.RevisionHistory,
			FreshReset:        p.FreshReset,
			ProjectRules:      p.ProjectRules,
			Station:           p.Station,
			SubAgent:          p.SubAgent,
			Model:             p.Model,
			Effort:            p.Effort,
			YunxiaoProjectID:      p.YunxiaoProjectID,
			MergedTaskIDs:         p.MergedTaskIDs,
			MergedTaskIDsExplicit: p.MergedTaskIDsExplicit,
			AnalyzeOnly:           p.AnalyzeOnly,
			ClarifyFollowUp:       p.ClarifyFollowUp,
			PreserveDraftItems:    p.PreserveDraftItems,
			IgnoreAmbiguityBlock:  p.IgnoreAmbiguityBlock,
			AmbiguityPolicy:       p.AmbiguityPolicy,
			Clarifications:        p.Clarifications,
		})

	case "listSplitJobs":
		return map[string]any{
			"jobs":      s.sched.ListSplitJobSummaries(),
			"fullJobs":  s.sched.ListSplitJobs(),
		}, nil

	case "getSplitJob":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		job, ok := s.sched.GetSplitJob(p.TaskID)
		if !ok {
			return map[string]any{"job": nil}, nil
		}
		return map[string]any{"job": job}, nil

	case "startSplitJob":
		var p struct {
			TaskID            string                     `json:"taskId"`
			UseAI             *bool                      `json:"useAi"`
			Mode              string                     `json:"mode"`
			ExtraPrompt       string                     `json:"extraPrompt"`
			LockedRoles       []string                   `json:"lockedRoles"`
			InspectCode       bool                       `json:"inspectCode"`
			CodeInspectMode   string                     `json:"codeInspectMode"`
			RepoPath          string                     `json:"repoPath"`
			RepoPaths         []string                   `json:"repoPaths"`
			RepoCanonicalID   string                     `json:"repoCanonicalId"`
			RepoCanonicalIDs  []string                   `json:"repoCanonicalIds"`
			FilePaths         []string                   `json:"filePaths"`
			FilePathsExplicit bool                       `json:"filePathsExplicit"`
			DraftItems        []domain.SubtaskSplitItem  `json:"draftItems"`
			DraftRationale    string                     `json:"draftRationale"`
			RevisionHistory   []domain.SplitRevisionTurn `json:"revisionHistory"`
			FreshReset        bool                       `json:"freshReset"`
			ProjectRules      string                     `json:"projectRules"`
			Station           string                     `json:"station"`
			SubAgent          string                     `json:"subAgent"`
			Model             string                     `json:"model"`
			Effort            string                     `json:"effort"`
			YunxiaoProjectID      string                         `json:"yunxiaoProjectId"`
			MergedTaskIDs         []string                       `json:"mergedTaskIds"`
			MergedTaskIDsExplicit bool                           `json:"mergedTaskIdsExplicit"`
			AnalyzeOnly           bool                           `json:"analyzeOnly"`
			ClarifyFollowUp       bool                           `json:"clarifyFollowUp"`
			PreserveDraftItems    bool                           `json:"preserveDraftItems"`
			IgnoreAmbiguityBlock  bool                           `json:"ignoreAmbiguityBlock"`
			AmbiguityPolicy       string                         `json:"ambiguityPolicy"`
			Clarifications        []domain.SplitClarificationItem `json:"clarifications"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if !connect.IsIncomingPeerRPC(ctx) {
			sk := s.resolveTaskSyncKey(ctx, strings.TrimSpace(p.TaskID), nil)
			workKey := fmt.Sprintf("split:%s:%d", fallbackNonEmpty(sk, strings.TrimSpace(p.TaskID)), s.manualAutoRunSeq.Add(1))
			fwd := s.buildRemoteSplitPayload(ctx, raw, p.TaskID, nil, p.MergedTaskIDs, p.RepoPath, p.RepoPaths)
			if res, handled, err := s.tryForwardPolicySplitJobAction(ctx, "mobile.startSplitJob", p.TaskID, workKey, "", fwd, 35*time.Second); handled {
				return res, err
			}
		}
		p.RepoPath, p.RepoPaths = s.resolveLocalSplitRepoPaths(ctx, p.RepoPath, p.RepoCanonicalID, p.RepoPaths, p.RepoCanonicalIDs)
		useAI := true
		if p.UseAI != nil {
			useAI = *p.UseAI
		}
		job, err := s.sched.StartSplitJob(ctx, p.TaskID, domain.SplitProposalOptions{
			UseAI:             useAI,
			Mode:              p.Mode,
			ExtraPrompt:       p.ExtraPrompt,
			LockedRoles:       p.LockedRoles,
			InspectCode:       p.InspectCode,
			CodeInspectMode:   p.CodeInspectMode,
			RepoPath:          p.RepoPath,
			RepoPaths:         p.RepoPaths,
			FilePaths:         p.FilePaths,
			FilePathsExplicit: p.FilePathsExplicit,
			DraftItems:        p.DraftItems,
			DraftRationale:    p.DraftRationale,
			RevisionHistory:   p.RevisionHistory,
			FreshReset:        p.FreshReset,
			ProjectRules:      p.ProjectRules,
			Station:           p.Station,
			SubAgent:          p.SubAgent,
			Model:             p.Model,
			Effort:            p.Effort,
			YunxiaoProjectID:      p.YunxiaoProjectID,
			MergedTaskIDs:         p.MergedTaskIDs,
			MergedTaskIDsExplicit: p.MergedTaskIDsExplicit,
			AnalyzeOnly:           p.AnalyzeOnly,
			ClarifyFollowUp:       p.ClarifyFollowUp,
			PreserveDraftItems:    p.PreserveDraftItems,
			IgnoreAmbiguityBlock:  p.IgnoreAmbiguityBlock,
			AmbiguityPolicy:       p.AmbiguityPolicy,
			Clarifications:        p.Clarifications,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"job": job, "jobs": s.sched.ListSplitJobSummaries()}, nil

	case "batchStartSplitJobs":
		var p struct {
			TaskIDs          []string `json:"taskIds"`
			UseAI            *bool    `json:"useAi"`
			Mode             string   `json:"mode"`
			ExtraPrompt      string   `json:"extraPrompt"`
			LockedRoles      []string `json:"lockedRoles"`
			InspectCode      bool     `json:"inspectCode"`
			CodeInspectMode  string   `json:"codeInspectMode"`
			RepoPath         string   `json:"repoPath"`
			RepoPaths        []string `json:"repoPaths"`
			RepoCanonicalID  string   `json:"repoCanonicalId"`
			RepoCanonicalIDs []string `json:"repoCanonicalIds"`
			ProjectRules     string   `json:"projectRules"`
			Station          string   `json:"station"`
			SubAgent         string   `json:"subAgent"`
			Model            string   `json:"model"`
			Effort           string   `json:"effort"`
			YunxiaoProjectID string   `json:"yunxiaoProjectId"`
			AnalyzeOnly      bool     `json:"analyzeOnly"`
			AmbiguityPolicy  string   `json:"ambiguityPolicy"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if !connect.IsIncomingPeerRPC(ctx) && s.currentConnectManager() != nil && len(p.TaskIDs) > 0 {
			workKey := fmt.Sprintf("split:batch:%d", s.manualAutoRunSeq.Add(1))
			if polID, polName, polRemote := s.resolvePolicyTargetForWorkKey(ctx, workKey); polRemote && polID != "" {
				localBySyncKey := make(map[string]string, len(p.TaskIDs))
				localIDSet := make(map[string]bool, len(p.TaskIDs))
				for _, tid := range p.TaskIDs {
					cleanID := strings.TrimSpace(tid)
					if cleanID == "" {
						continue
					}
					localIDSet[cleanID] = true
					if sk := s.resolveTaskSyncKey(ctx, cleanID, nil); sk != "" {
						localBySyncKey[strings.ToLower(sk)] = cleanID
					}
				}
				fwd := s.buildRemoteSplitPayload(ctx, raw, "", p.TaskIDs, nil, p.RepoPath, p.RepoPaths)
				s.pushHotOpsToPeer(ctx, polID)
				resp, callErr := s.callRemoteOwnerAction(ctx, polID, "mobile.batchStartSplitJobs", fwd, 45*time.Second)
				if callErr == nil {
					out := map[string]any{
						"remoteHostId":   polID,
						"remoteHostName": fallbackNonEmpty(polName, polID),
					}
					if mp, ok := resp.Data.(map[string]any); ok {
						if rawStarted, has := mp["started"]; has && rawStarted != nil {
							if rawBytes, mErr := json.Marshal(rawStarted); mErr == nil {
								var summaries []domain.SplitJobSummary
								if uErr := json.Unmarshal(rawBytes, &summaries); uErr == nil {
									for i := range summaries {
										localID := strings.TrimSpace(summaries[i].TaskID)
										if !localIDSet[localID] {
											if sk := strings.ToLower(strings.TrimSpace(summaries[i].TaskSyncKey)); sk != "" {
												if mapped, ok := localBySyncKey[sk]; ok {
													localID = mapped
												}
											}
										}
										if localID != "" {
											summaries[i].TaskID = localID
											ownerID := strings.TrimSpace(summaries[i].OwnerHostID)
											if ownerID == "" {
												ownerID = polID
											}
											status := summaries[i].Status
											if status == "" {
												status = domain.SplitJobQueued
											}
											s.sched.MirrorRemoteSplitJob(domain.SplitJob{
												TaskID:      localID,
												TaskSyncKey: fallbackNonEmpty(summaries[i].TaskSyncKey, s.resolveTaskSyncKey(ctx, localID, nil)),
												TaskTitle:   summaries[i].TaskTitle,
												Status:      status,
												Stage:       summaries[i].Stage,
												OwnerHostID: ownerID,
												CreatedAt:   summaries[i].CreatedAt,
												UpdatedAt:   time.Now().UTC(),
											})
										}
									}
									out["started"] = summaries
								} else {
									out["started"] = rawStarted
								}
							} else {
								out["started"] = rawStarted
							}
						}
						for _, k := range []string{"skipped", "errors"} {
							if v, has := mp[k]; has {
								out[k] = v
							}
						}
					}
					out["jobs"] = s.sched.ListSplitJobSummaries()
					s.triggerFastPeerSyncPull()
					return out, nil
				}
				if !errors.Is(callErr, connect.ErrPeerTargetIsSelf) && !isPeerUnreachable(callErr) {
					return nil, callErr
				}
			}
		}
		p.RepoPath, p.RepoPaths = s.resolveLocalSplitRepoPaths(ctx, p.RepoPath, p.RepoCanonicalID, p.RepoPaths, p.RepoCanonicalIDs)
		useAI := true
		if p.UseAI != nil {
			useAI = *p.UseAI
		}
		res, err := s.sched.BatchStartSplitJobs(ctx, p.TaskIDs, domain.SplitProposalOptions{
			UseAI:            useAI,
			Mode:             p.Mode,
			ExtraPrompt:      p.ExtraPrompt,
			LockedRoles:      p.LockedRoles,
			InspectCode:      p.InspectCode,
			CodeInspectMode:  p.CodeInspectMode,
			RepoPath:         p.RepoPath,
			RepoPaths:        p.RepoPaths,
			ProjectRules:     p.ProjectRules,
			Station:          p.Station,
			SubAgent:         p.SubAgent,
			Model:            p.Model,
			Effort:           p.Effort,
			YunxiaoProjectID: p.YunxiaoProjectID,
			AnalyzeOnly:      p.AnalyzeOnly,
			AmbiguityPolicy:  p.AmbiguityPolicy,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"started": res.Started,
			"skipped": res.Skipped,
			"errors":  res.Errors,
			"jobs":    s.sched.ListSplitJobSummaries(),
		}, nil

	case "cancelSplitJob":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if !connect.IsIncomingPeerRPC(ctx) {
			if existing, found := s.sched.GetSplitJob(p.TaskID); found {
				ownerHost := strings.TrimSpace(existing.OwnerHostID)
				selfHost := s.currentSelfHostID(ctx)
				isRunning := existing.Status == domain.SplitJobQueued ||
					existing.Status == domain.SplitJobPreparing ||
					existing.Status == domain.SplitJobAnalyzing ||
					existing.Status == domain.SplitJobApplying
				if ownerHost != "" && selfHost != "" && !strings.EqualFold(ownerHost, selfHost) && isRunning {
					payload := map[string]any{
						"taskId":  existing.TaskID,
						"syncKey": strings.TrimSpace(existing.TaskSyncKey),
					}
					if resp, rErr := s.callRemoteOwnerAction(ctx, ownerHost, "mobile.cancelSplitJob", payload, 10*time.Second); rErr == nil && resp.OK {
						cancelled := true
						var remoteJob any
						if mp, ok := resp.Data.(map[string]any); ok {
							if cv, ok := mp["cancelled"].(bool); ok {
								cancelled = cv
							}
							remoteJob = mp["job"]
						}
						if cancelled {
							s.sched.CancelSplitJob(p.TaskID)
						}
						if rjMap, ok := remoteJob.(map[string]any); ok {
							rjCopy := make(map[string]any, len(rjMap))
							for k, v := range rjMap {
								rjCopy[k] = v
							}
							rjCopy["taskId"] = p.TaskID
							remoteJob = rjCopy
						}
						s.triggerFastPeerSyncPull()
						return map[string]any{
							"cancelled":      cancelled,
							"job":            remoteJob,
							"jobs":           s.sched.ListSplitJobSummaries(),
							"remoteHostId":   ownerHost,
							"remoteHostName": s.resolvePeerDisplayName(ctx, ownerHost),
						}, nil
					}
				}
			}
		}
		job, ok := s.sched.CancelSplitJob(p.TaskID)
		return map[string]any{"cancelled": ok, "job": job, "jobs": s.sched.ListSplitJobSummaries()}, nil

	case "retrySplitJob":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if !connect.IsIncomingPeerRPC(ctx) {
			sk := s.resolveTaskSyncKey(ctx, strings.TrimSpace(p.TaskID), nil)
			workKey := fmt.Sprintf("split:retry:%s:%d", fallbackNonEmpty(sk, strings.TrimSpace(p.TaskID)), s.manualAutoRunSeq.Add(1))
			mobileAction := "mobile.retrySplitJob"
			var fwd map[string]any
			if exJob, ok := s.sched.GetSplitJob(p.TaskID); ok {
				// Forward saved options via mobile.startSplitJob so a different policy host can run the retry
				// even if it never ran the original failed attempt, and local repo paths map via repoCanonicalId.
				opts := exJob.Options
				if len(exJob.DraftItems) > 0 {
					opts.DraftItems = exJob.DraftItems
				}
				if len(opts.Clarifications) == 0 && exJob.Proposal != nil && exJob.Proposal.Clarification != nil && len(exJob.Proposal.Clarification.Items) > 0 {
					opts.Clarifications = exJob.Proposal.Clarification.Items
				}
				retryReq := map[string]any{
					"taskId":                p.TaskID,
					"useAi":                 opts.UseAI,
					"mode":                  opts.Mode,
					"extraPrompt":           opts.ExtraPrompt,
					"lockedRoles":           opts.LockedRoles,
					"inspectCode":           opts.InspectCode,
					"codeInspectMode":       opts.CodeInspectMode,
					"filePaths":             opts.FilePaths,
					"filePathsExplicit":     opts.FilePathsExplicit,
					"draftItems":            opts.DraftItems,
					"draftRationale":        opts.DraftRationale,
					"revisionHistory":       opts.RevisionHistory,
					"freshReset":            opts.FreshReset,
					"projectRules":          opts.ProjectRules,
					"station":               opts.Station,
					"subAgent":              opts.SubAgent,
					"model":                 opts.Model,
					"effort":                opts.Effort,
					"yunxiaoProjectId":      opts.YunxiaoProjectID,
					"mergedTaskIds":         opts.MergedTaskIDs,
					"mergedTaskIdsExplicit": opts.MergedTaskIDsExplicit,
					"analyzeOnly":           opts.AnalyzeOnly,
					"clarifyFollowUp":       opts.ClarifyFollowUp,
					"preserveDraftItems":    opts.PreserveDraftItems,
					"ignoreAmbiguityBlock":  opts.IgnoreAmbiguityBlock,
					"ambiguityPolicy":       opts.AmbiguityPolicy,
					"clarifications":        opts.Clarifications,
				}
				if rawRetry, mErr := json.Marshal(retryReq); mErr == nil {
					mobileAction = "mobile.startSplitJob"
					fwd = s.buildRemoteSplitPayload(ctx, rawRetry, p.TaskID, nil, opts.MergedTaskIDs, opts.RepoPath, opts.RepoPaths)
				}
			}
			if fwd == nil {
				fwd = s.buildRemoteSplitPayload(ctx, raw, p.TaskID, nil, nil, "", nil)
			}
			if res, handled, err := s.tryForwardPolicySplitJobAction(ctx, mobileAction, p.TaskID, workKey, "", fwd, 35*time.Second); handled {
				return res, err
			}
		}
		job, err := s.sched.RetrySplitJob(ctx, p.TaskID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"job": job, "jobs": s.sched.ListSplitJobSummaries()}, nil

	case "dismissSplitJob":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		ok := s.sched.DismissSplitJob(p.TaskID)
		return map[string]any{"dismissed": ok, "jobs": s.sched.ListSplitJobSummaries()}, nil

	case "clearFinishedSplitJobs":
		cnt := s.sched.ClearFinishedSplitJobs()
		return map[string]any{"removed": cnt, "jobs": s.sched.ListSplitJobSummaries()}, nil

	case "updateSplitJobDraft":
		var p struct {
			TaskID string                    `json:"taskId"`
			Patch  domain.SplitJobDraftPatch `json:"patch"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		job, err := s.sched.UpdateSplitJobDraft(ctx, p.TaskID, p.Patch)
		if err != nil {
			return nil, err
		}
		return map[string]any{"job": job, "jobs": s.sched.ListSplitJobSummaries()}, nil

	case "applySplitJob":
		var p struct {
			TaskID        string                    `json:"taskId"`
			Items         []domain.SubtaskSplitItem `json:"items"`
			MergedTaskIDs *[]string                 `json:"mergedTaskIds"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var mergedIDs []string
		explicitMerged := p.MergedTaskIDs != nil
		if p.MergedTaskIDs != nil {
			mergedIDs = *p.MergedTaskIDs
		}
		job, err := s.sched.ApplySplitJobAsyncWithMerged(ctx, p.TaskID, p.Items, mergedIDs, explicitMerged)
		if err != nil {
			return nil, err
		}
		return map[string]any{"job": job, "jobs": s.sched.ListSplitJobSummaries()}, nil

	case "applyTaskSplit":
		var p struct {
			TaskID        string                    `json:"taskId"`
			Items         []domain.SubtaskSplitItem `json:"items"`
			MergedTaskIDs []string                  `json:"mergedTaskIds"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		res, err := s.sched.ApplyTaskSplitWithMerged(ctx, p.TaskID, p.Items, p.MergedTaskIDs)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{
			"created":        res.CreatedLocal,
			"splitChildren":  res.SplitChildren,
			"yunxiaoCreated": res.YunxiaoCreated,
			"yunxiaoFailed":  res.YunxiaoFailed,
			"warnings":       res.Warnings,
			"snapshot":       snap,
		}, nil

	case "refreshSplitChildren":
		var p struct {
			TaskID string `json:"taskId"`
			Lean   bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		rCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		defer cancel()
		res, err := s.sched.RefreshSplitChildrenEx(rCtx, p.TaskID)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			task, _ := s.store.GetTask(ctx, strings.TrimSpace(p.TaskID))
			return map[string]any{
				"splitChildren": res.SplitChildren,
				"addedCount":    res.AddedCount,
				"updatedCount":  res.UpdatedCount,
				"totalCount":    res.TotalCount,
				"task":          task,
				"stateVersion":  s.sched.CurrentStateVersion(),
			}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{
			"splitChildren": res.SplitChildren,
			"addedCount":    res.AddedCount,
			"updatedCount":  res.UpdatedCount,
			"totalCount":    res.TotalCount,
			"snapshot":      snap,
		}, nil

	case "syncSplitChildrenFromYunxiao":
		var p struct {
			TaskID        string   `json:"taskId"`
			WorkItemIDs   []string `json:"workItemIds"`
			EnterTracking bool     `json:"enterTracking"`
			Lean          bool     `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		rCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		defer cancel()
		res, err := s.sched.SyncYunxiaoSplitChildrenWithOptions(rCtx, p.TaskID, p.WorkItemIDs, p.EnterTracking)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			task, _ := s.store.GetTask(ctx, strings.TrimSpace(p.TaskID))
			return map[string]any{
				"splitChildren": res.SplitChildren,
				"addedCount":    res.AddedCount,
				"updatedCount":  res.UpdatedCount,
				"totalCount":    res.TotalCount,
				"warnings":      res.Warnings,
				"task":          task,
				"stateVersion":  s.sched.CurrentStateVersion(),
			}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{
			"splitChildren": res.SplitChildren,
			"addedCount":    res.AddedCount,
			"updatedCount":  res.UpdatedCount,
			"totalCount":    res.TotalCount,
			"warnings":      res.Warnings,
			"snapshot":      snap,
		}, nil

	case "refreshAllSplitParents":
		var p struct {
			Force bool `json:"force"`
		}
		_ = json.Unmarshal(raw, &p)
		refreshed, promoted := s.sched.RefreshTrackedSplitParents(ctx, p.Force)
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"refreshedParents": refreshed, "promotedParents": promoted, "snapshot": snap}, nil

	case "retrySplitChildYunxiao":
		var p struct {
			TaskID  string `json:"taskId"`
			ChildID string `json:"childId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		child, err := s.sched.RetrySplitChildYunxiao(ctx, p.TaskID, p.ChildID)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"child": child, "snapshot": snap}, nil

	case "removeSplitChild":
		var p struct {
			TaskID  string `json:"taskId"`
			ChildID string `json:"childId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		children, err := s.sched.RemoveSplitChild(ctx, p.TaskID, p.ChildID)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"splitChildren": children, "snapshot": snap}, nil

	case "clearSplitRoleAssignee":
		var p struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		saved, err := s.sched.ClearSplitRoleAssignee(ctx, p.Role)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"savedRoleAssignees": saved, "snapshot": snap}, nil

	case "saveSplitRoles":
		var p struct {
			Roles []domain.SplitRoleConfig `json:"roles"`
			Reset bool                     `json:"reset"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		roles := p.Roles
		if p.Reset {
			roles = nil
		}
		saved, err := s.sched.SaveSplitRoles(ctx, roles)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"splitRoles": saved, "snapshot": snap}, nil

	case "saveSplitMemberProfiles":
		var p struct {
			Profiles []domain.SplitMemberProfile `json:"profiles"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		saved, err := s.sched.SaveSplitMemberProfiles(ctx, p.Profiles)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"splitMemberProfiles": saved, "snapshot": snap}, nil

	case "saveSplitMaxConcurrency":
		var p struct {
			SplitMaxConcurrency int `json:"splitMaxConcurrency"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		saved, err := s.sched.SaveSplitMaxConcurrency(ctx, p.SplitMaxConcurrency)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"splitMaxConcurrency": saved, "snapshot": snap}, nil

	case "saveSplitAmbiguityPolicy":
		var p struct {
			SplitAmbiguityPolicy string `json:"splitAmbiguityPolicy"`
			Policy               string `json:"policy"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		rawPolicy := strings.TrimSpace(p.SplitAmbiguityPolicy)
		if rawPolicy == "" {
			rawPolicy = strings.TrimSpace(p.Policy)
		}
		saved, err := s.sched.SaveSplitAmbiguityPolicy(ctx, rawPolicy)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"splitAmbiguityPolicy": saved, "policy": saved, "snapshot": snap}, nil

	case "syncSplitClarification":
		var req domain.SyncSplitClarificationRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		res, err := s.sched.SyncSplitClarification(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		res["snapshot"] = snap
		return res, nil

	case "saveSplitProjectRules":
		var p struct {
			ProjectKey string `json:"projectKey"`
			Rules      string `json:"rules"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		savedRules, err := s.sched.SaveSplitProjectRules(ctx, p.ProjectKey, p.Rules)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"projectKey": strings.TrimSpace(p.ProjectKey), "rules": savedRules, "snapshot": snap}, nil

	case "setTaskSplitReviewed":
		var p struct {
			TaskID   string `json:"taskId"`
			Reviewed bool   `json:"reviewed"`
			Note     string `json:"note"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		task, err := s.sched.SetTaskSplitReviewed(ctx, p.TaskID, p.Reviewed, p.Note)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "handoffTaskWithoutSplit":
		var p struct {
			TaskID       string `json:"taskId"`
			AssigneeID   string `json:"assigneeId"`
			AssigneeName string `json:"assigneeName"`
			Note         string `json:"note"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		task, warn, err := s.sched.HandoffTaskWithoutSplit(ctx, p.TaskID, p.AssigneeID, p.AssigneeName, p.Note)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		res := map[string]any{"task": task, "snapshot": snap}
		if warn != "" {
			res["warning"] = warn
		}
		return res, nil

	case "adviseCheckpoint":
		var p struct {
			TaskID string `json:"taskId"`
			UseAI  *bool  `json:"useAi"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		useAI := true
		if p.UseAI != nil {
			useAI = *p.UseAI
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.adviseCheckpoint", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
				"useAi":   useAI,
			}, 35*time.Second)
			if err != nil {
				return nil, err
			}
			return resp.Data, nil
		}
		return s.sched.AdviseCheckpoint(ctx, p.TaskID, useAI)

	case "markReviewFindingsSent":
		var p struct {
			TaskID     string   `json:"taskId"`
			FindingIDs []string `json:"findingIds"`
			Indices    []int    `json:"indices"`
			Lean       bool     `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		tk, err := s.sched.MarkReviewFindingsSent(ctx, p.TaskID, p.FindingIDs, p.Indices)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"task": tk}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": tk, "snapshot": snap}, nil

	case "runCrossReview":
		var p struct {
			TaskID       string `json:"taskId"`
			UseAI        *bool  `json:"useAi"`
			TargetHostID string `json:"targetHostId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		useAI := true
		if p.UseAI != nil {
			useAI = *p.UseAI
		}
		if !connect.IsIncomingPeerRPC(ctx) {
			var remoteHostID, remoteHostName, remoteTaskID, remoteSyncKey string
			pinned := false
			explicitTarget := strings.TrimSpace(p.TargetHostID)
			if explicitTarget != "" {
				resID, resName, isSelf := s.resolveTargetHostIdentity(ctx, explicitTarget)
				if !isSelf && resID != "" {
					remoteHostID = resID
					remoteHostName = fallbackNonEmpty(resName, resID)
					remoteTaskID = strings.TrimSpace(p.TaskID)
					remoteSyncKey = s.resolveTaskSyncKey(ctx, remoteTaskID, nil)
					pinned = true
				}
			} else if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
				remoteHostID = remote.OwnerHostID
				remoteHostName = remote.OwnerName
				remoteTaskID = remote.TaskID
				remoteSyncKey = remote.SyncKey
				pinned = true
			} else {
				// Unowned task without a local workspace follows the space-wide Sync execution policy.
				canPolicyRoute := true
				if s.store != nil {
					if tk, tErr := s.store.GetTaskMeta(ctx, strings.TrimSpace(p.TaskID)); tErr == nil && tk != nil {
						if strings.TrimSpace(tk.OwnerHostID) != "" || strings.TrimSpace(tk.WorkspacePath) != "" {
							canPolicyRoute = false
						}
					}
				}
				if canPolicyRoute {
					sk := s.resolveTaskSyncKey(ctx, strings.TrimSpace(p.TaskID), nil)
					workKey := fmt.Sprintf("cross_review:%s:%d", fallbackNonEmpty(sk, strings.TrimSpace(p.TaskID)), s.manualAutoRunSeq.Add(1))
					if polID, polName, polRemote := s.resolvePolicyTargetForWorkKey(ctx, workKey); polRemote && polID != "" {
						remoteHostID = polID
						remoteHostName = fallbackNonEmpty(polName, polID)
						remoteTaskID = strings.TrimSpace(p.TaskID)
						remoteSyncKey = sk
					}
				}
			}
			if remoteHostID != "" && s.currentConnectManager() != nil {
				s.pushHotOpsToPeer(ctx, remoteHostID)
				resp, err := s.callRemoteOwnerAction(ctx, remoteHostID, "peer.runCrossReview", map[string]any{
					"taskId":  remoteTaskID,
					"syncKey": remoteSyncKey,
					"useAi":   useAI,
				}, 150*time.Second)
				if err != nil {
					if pinned || (!errors.Is(err, connect.ErrPeerTargetIsSelf) && !isPeerUnreachable(err)) {
						return nil, err
					}
				} else {
					var findings any
					engine := ""
					if mp, ok := resp.Data.(map[string]any); ok {
						findings = mp["findings"]
						if ev, ok := mp["engine"].(string); ok {
							engine = ev
						}
					}
					s.triggerFastPeerSyncPull()
					snap, _ := s.sched.Snapshot(ctx)
					return map[string]any{
						"findings":       findings,
						"engine":         engine,
						"snapshot":       snap,
						"remoteHostId":   remoteHostID,
						"remoteHostName": remoteHostName,
					}, nil
				}
			}
		}
		findings, engine, err := s.sched.RunCrossReview(ctx, p.TaskID, useAI)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"findings": findings, "engine": engine, "snapshot": snap}, nil

	case "parseQuickCapture":
		var p struct {
			RawText  string `json:"rawText"`
			HasImage bool   `json:"hasImage"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.ParseQuickCapture(ctx, p.RawText, p.HasImage)

	case "toggleDesktopWidget":
		var enabled bool
		var wCfg domain.DesktopWidgetConfig
		cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			n := domain.NormalizeDesktopWidgetConfig(cur.DesktopWidget)
			n.Enabled = !n.Enabled
			enabled = n.Enabled
			wCfg = n
			cur.DesktopWidget = &n
			return nil
		})
		if err != nil {
			return nil, err
		}
		if s.ctrl != nil {
			if enabled {
				s.ctrl.OpenWidget(desktopWidgetOptionsFrom(wCfg, cfg.ColorMode))
			} else {
				s.ctrl.CloseWidget()
			}
		}
		s.emitStateChanged()
		return map[string]any{"enabled": enabled, "config": wCfg}, nil

	case "previewDesktopWidgetOpacity":
		var p struct {
			Opacity int `json:"opacity"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if s.ctrl != nil {
			s.ctrl.PreviewWidgetOpacity(p.Opacity)
		}
		return map[string]any{"ok": true}, nil

	case "updateDesktopWidgetConfig":
		var patch struct {
			Enabled            *bool   `json:"enabled"`
			PinMode            *string `json:"pinMode"`
			Locked             *bool   `json:"locked"`
			Opacity            *int    `json:"opacity"`
			View               *string `json:"view"`
			StatusFilter       *string `json:"statusFilter"`
			Mode               *string `json:"mode"`
			FontSize           *string `json:"fontSize"`
			ThemeMode          *string `json:"themeMode"`
			DrawerWidth        *int    `json:"drawerWidth"`
			ShowCompleted      *bool   `json:"showCompleted"`
			DueReminderEnabled *bool   `json:"dueReminderEnabled"`
			X                  *int    `json:"x"`
			Y                  *int    `json:"y"`
			Width              *int    `json:"width"`
			Height             *int    `json:"height"`
		}
		if err := json.Unmarshal(raw, &patch); err != nil {
			return nil, err
		}
		var wCfg domain.DesktopWidgetConfig
		var mainRelevantChanged bool
		cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			prev := domain.NormalizeDesktopWidgetConfig(cur.DesktopWidget)
			n := prev
			if patch.Enabled != nil {
				n.Enabled = *patch.Enabled
			}
			if patch.PinMode != nil {
				n.PinMode = *patch.PinMode
			}
			if patch.Locked != nil {
				n.Locked = *patch.Locked
			}
			if patch.Opacity != nil {
				n.Opacity = *patch.Opacity
			}
			if patch.View != nil {
				n.View = *patch.View
			}
			if patch.StatusFilter != nil {
				n.StatusFilter = *patch.StatusFilter
			}
			if patch.Mode != nil {
				n.Mode = *patch.Mode
			}
			if patch.FontSize != nil {
				n.FontSize = *patch.FontSize
			}
			if patch.ThemeMode != nil {
				n.ThemeMode = *patch.ThemeMode
			}
			if patch.DrawerWidth != nil && *patch.DrawerWidth > 0 {
				n.DrawerWidth = *patch.DrawerWidth
			}
			if patch.ShowCompleted != nil {
				n.ShowCompleted = *patch.ShowCompleted
			}
			if patch.DueReminderEnabled != nil {
				n.DueReminderEnabled = *patch.DueReminderEnabled
			}
			if patch.X != nil && patch.Y != nil {
				n.X = *patch.X
				n.Y = *patch.Y
				n.HasBounds = true
			}
			if patch.Width != nil && *patch.Width > 0 {
				n.Width = *patch.Width
			}
			if patch.Height != nil && *patch.Height > 0 {
				n.Height = *patch.Height
			}
			explicitBounds := (patch.X != nil && patch.Y != nil) || (patch.Width != nil && *patch.Width > 0) || (patch.Height != nil && *patch.Height > 0)
			if !explicitBounds && s.ctrl != nil {
				if lx, ly, lw, lh, lHas, lDw := s.ctrl.CurrentWidgetBounds(); lHas && lw >= 280 && lh >= 280 {
					n.X = lx
					n.Y = ly
					n.Width = lw
					n.Height = lh
					n.HasBounds = true
					if patch.DrawerWidth == nil && lDw >= 280 {
						n.DrawerWidth = lDw
					}
				}
			}
			n = domain.NormalizeDesktopWidgetConfig(&n)
			mainRelevantChanged = (n.Enabled != prev.Enabled) || (n.DueReminderEnabled != prev.DueReminderEnabled) || (n.PinMode != prev.PinMode)
			wCfg = n
			cur.DesktopWidget = &n
			return nil
		})
		if err != nil {
			return nil, err
		}
		if s.ctrl != nil {
			wOpts := desktopWidgetOptionsFrom(wCfg, cfg.ColorMode)
			wOpts.BoundsExplicit = (patch.X != nil && patch.Y != nil) || (patch.Width != nil && *patch.Width > 0) || (patch.Height != nil && *patch.Height > 0)
			s.ctrl.ApplyWidgetOptions(wOpts)
		}
		if mainRelevantChanged {
			s.emitStateChanged()
		} else if s.sched != nil {
			s.sched.BumpStateVersion()
		}
		return map[string]any{"config": wCfg}, nil

	case "getDesktopWidgetState":
		var p struct {
			SinceVersion         uint64 `json:"sinceVersion"`
			SinceHolidaysVersion uint64 `json:"sinceHolidaysVersion"`
			SincePeerSig         string `json:"sincePeerSig"`
			KnownPeerSig         string `json:"knownPeerSig"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		curVer := uint64(0)
		if s.sched != nil {
			curVer = s.sched.CurrentStateVersion()
		}
		if s.store != nil {
			curVer += s.store.MutationSeq()
		}
		holVer := s.holidaysVersion.Load() + 1
		syncStatus := s.currentSyncStatus(ctx)
		selfHostID := s.currentSelfHostID(ctx)
		selfHostName := s.currentSelfHostName(ctx)
		peers := []domain.SyncPeerProfile{}
		if syncStatus != nil {
			if selfHostID == "" {
				selfHostID = strings.TrimSpace(syncStatus.HostID)
			}
			if hn := strings.TrimSpace(syncStatus.HostName); hn != "" {
				selfHostName = hn
			}
			if len(syncStatus.Peers) > 0 {
				peers = append([]domain.SyncPeerProfile(nil), syncStatus.Peers...)
			}
		}
		curPeerSig := widgetPeerDigest(syncStatus, selfHostID, selfHostName, peers)
		reqPeerSig := p.SincePeerSig
		if reqPeerSig == "" {
			reqPeerSig = p.KnownPeerSig
		}
		if p.SinceVersion > 0 && curVer > 0 && p.SinceVersion == curVer && p.SinceHolidaysVersion == holVer && reqPeerSig == curPeerSig {
			return map[string]any{
				"unchanged":       true,
				"stateVersion":    curVer,
				"holidaysVersion": holVer,
				"peerSig":         curPeerSig,
			}, nil
		}
		cfg, err := s.store.LoadSettings(ctx)
		if err != nil {
			return nil, err
		}
		lightTasks, err := listTasksForWidgetFast(ctx, s.store, 50)
		if err != nil {
			return nil, err
		}
		wCfg := domain.NormalizeDesktopWidgetConfig(cfg.DesktopWidget)
		defaultStation := ""
		for _, st := range s.sched.StationProbesSnapshot() {
			if st.Ready {
				defaultStation = string(st.ID)
				break
			}
		}
		type widgetTaskItem struct {
			ID                  string                  `json:"id"`
			Title               string                  `json:"title"`
			Status              domain.TaskStatus       `json:"st"`
			Source              domain.SourceKind       `json:"source"`
			SourceLabel         string                  `json:"srcLbl,omitempty"`
			StartAt             string                  `json:"start,omitempty"`
			DueAt               string                  `json:"due,omitempty"`
			Priority            int                     `json:"priority"`
			Pinned              bool                    `json:"pinned,omitempty"`
			Starred             bool                    `json:"starred,omitempty"`
			Tags                []string                `json:"tags,omitempty"`
			OwnerHostID         string                  `json:"ownerHostId,omitempty"`
			OwnerHostName       string                  `json:"ownerHostName,omitempty"`
			TargetHostID        string                  `json:"targetHostId,omitempty"`
			ScheduledDispatchAt *time.Time              `json:"scheduledDispatchAt,omitempty"`
			ScheduledDispatch   *domain.DispatchRequest `json:"scheduledDispatch,omitempty"`
			UpdatedAt           time.Time               `json:"updatedAt"`
			CompletedAt         *time.Time              `json:"completedAt,omitempty"`
		}
		didaEnabled := cfg.EffectiveFeatures().Dida365
		if cfg.Features != nil && !cfg.Features.Dida365 {
			didaEnabled = false
		}
		cleanWidgetSrcLbl := func(raw string) string {
			if didaEnabled {
				return raw
			}
			return strings.ReplaceAll(raw, "钉钉→滴答", "钉钉")
		}
		var activeItems []widgetTaskItem
		var shelvedItems []widgetTaskItem
		var doneItems []widgetTaskItem
		for _, t := range lightTasks {
			srcLbl := cleanWidgetSrcLbl(t.SourceLabel)
			if t.Status == domain.StatusArchived || t.Status == domain.StatusCancelled {
				continue
			}
			item := widgetTaskItem{
				ID:                  t.ID,
				Title:               t.Title,
				Status:              t.Status,
				Source:              t.Source,
				SourceLabel:         srcLbl,
				StartAt:             t.StartAt,
				DueAt:               t.DueAt,
				Priority:            t.Priority,
				Pinned:              t.Pinned,
				Starred:             t.Starred,
				Tags:                t.Tags,
				OwnerHostID:         t.OwnerHostID,
				OwnerHostName:       t.OwnerHostName,
				TargetHostID:        t.TargetHostID,
				ScheduledDispatchAt: t.ScheduledDispatchAt,
				ScheduledDispatch:   t.ScheduledDispatch,
				UpdatedAt:           t.UpdatedAt,
				CompletedAt:         t.CompletedAt,
			}
			switch t.Status {
			case domain.StatusShelved:
				shelvedItems = append(shelvedItems, item)
			case domain.StatusDone:
				doneItems = append(doneItems, item)
			default:
				activeItems = append(activeItems, item)
			}
		}
		sort.Slice(doneItems, func(i, j int) bool {
			ti, tj := doneItems[i].UpdatedAt, doneItems[j].UpdatedAt
			if doneItems[i].CompletedAt != nil {
				ti = *doneItems[i].CompletedAt
			}
			if doneItems[j].CompletedAt != nil {
				tj = *doneItems[j].CompletedAt
			}
			return ti.After(tj)
		})
		if len(doneItems) > 50 {
			doneItems = doneItems[:50]
		}
		widgetTasks := make([]widgetTaskItem, 0, len(activeItems)+len(shelvedItems)+len(doneItems))
		widgetTasks = append(widgetTasks, activeItems...)
		widgetTasks = append(widgetTasks, shelvedItems...)
		widgetTasks = append(widgetTasks, doneItems...)
		return map[string]any{
			"config":           wCfg,
			"themeId":          cfg.ThemeID,
			"colorMode":        cfg.ColorMode,
			"didaEnabled":      didaEnabled,
			"defaultStationId": defaultStation,
			"calendarHolidays": s.CalendarHolidays(ctx),
			"tasks":            widgetTasks,
			"syncStatus":       syncStatus,
			"selfHostId":       selfHostID,
			"selfHostName":     selfHostName,
			"peers":            peers,
			"stateVersion":     curVer,
			"holidaysVersion":  holVer,
			"peerSig":          curPeerSig,
		}, nil

	case "getCalendarHolidays":
		return map[string]any{"days": s.CalendarHolidays(ctx)}, nil

	case "refreshCalendarHolidays":
		var p struct {
			Force bool `json:"force"`
		}
		_ = json.Unmarshal(raw, &p)
		days, updated, err := s.RefreshCalendarHolidays(ctx, p.Force)
		if err != nil {
			return map[string]any{"days": days, "updated": updated, "warning": err.Error()}, nil
		}
		return map[string]any{"days": days, "updated": updated}, nil

	case "setDesktopWidgetLayout":
		var p struct {
			Mode          string `json:"mode"`
			DrawerOpen    bool   `json:"drawerOpen"`
			DrawerWidth   int    `json:"drawerWidth"`
			ModalExpanded bool   `json:"modalExpanded"`
		}
		_ = json.Unmarshal(raw, &p)
		side := "right"
		appliedW := p.DrawerWidth
		if s.ctrl != nil {
			side, appliedW = s.ctrl.SetWidgetLayout(p.Mode, p.DrawerOpen, p.DrawerWidth, p.ModalExpanded)
		}
		return map[string]any{"ok": true, "drawerSide": side, "drawerWidth": appliedW}, nil

	case "openDesktopWidgetDetail":
		var p struct {
			TaskID      string `json:"taskId"`
			DrawerWidth int    `json:"drawerWidth"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("taskId 不能为空")
		}
		side := "right"
		if s.ctrl != nil {
			side = s.ctrl.OpenWidgetDetail(strings.TrimSpace(p.TaskID), p.DrawerWidth)
		}
		return map[string]any{"ok": true, "side": side}, nil

	case "closeDesktopWidgetDetail":
		if s.ctrl != nil {
			s.ctrl.CloseWidgetDetail()
		}
		return map[string]any{"ok": true}, nil

	case "openDesktopWidgetCreate":
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		if s.ctrl != nil {
			s.ctrl.OpenWidgetCreate(payload)
		}
		return map[string]any{"ok": true}, nil

	case "closeDesktopWidgetCreate":
		if s.ctrl != nil {
			s.ctrl.CloseWidgetCreate()
		}
		return map[string]any{"ok": true}, nil

	case "toggleDesktopWidgetCreateMax":
		maximized := false
		if s.ctrl != nil {
			maximized = s.ctrl.ToggleWidgetCreateMaximize()
		}
		return map[string]any{"ok": true, "maximized": maximized}, nil

	case "openDesktopWidgetLightbox":
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
			return nil, errors.New("lightbox payload 不能为空")
		}
		if s.ctrl != nil {
			s.ctrl.OpenWidgetLightbox(payload)
		}
		return map[string]any{"ok": true}, nil

	case "closeDesktopWidgetLightbox":
		if s.ctrl != nil {
			s.ctrl.CloseWidgetLightbox()
		}
		return map[string]any{"ok": true}, nil

	case "toggleDesktopWidgetLightboxMax":
		maximized := false
		if s.ctrl != nil {
			maximized = s.ctrl.ToggleWidgetLightboxMaximize()
		}
		return map[string]any{"ok": true, "maximized": maximized}, nil

	case "openDesktopWidgetDispatch":
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		if payload == nil {
			payload = map[string]any{}
		}
		var seq uint64
		if v, ok := payload["seq"].(float64); ok && v > 0 {
			seq = uint64(v)
		}
		var taskIDs []string
		if rawIDs, ok := payload["taskIds"].([]any); ok {
			for _, it := range rawIDs {
				if idStr, ok := it.(string); ok && strings.TrimSpace(idStr) != "" {
					taskIDs = append(taskIDs, strings.TrimSpace(idStr))
				}
			}
		}
		lightTasks, _ := listTasksByStatusesFast(ctx, s.store, domain.StatusRunning, domain.StatusQueued, domain.StatusNeedsMe)
		runningByStation := map[string]int{}
		for _, t := range lightTasks {
			if t.Status == domain.StatusRunning || t.Status == domain.StatusQueued || t.Status == domain.StatusNeedsMe {
				if sid := string(t.StationID); sid != "" {
					runningByStation[sid]++
				}
			}
		}
		probes := s.sched.StationProbesSnapshot()
		stations := make([]map[string]any, 0, len(probes))
		for _, st := range probes {
			if !st.ShowInDock && !st.Ready {
				continue
			}
			stations = append(stations, map[string]any{
				"id":           string(st.ID),
				"name":         st.Name,
				"role":         st.Role,
				"ready":        st.Ready,
				"reason":       st.Reason,
				"runningCount": runningByStation[string(st.ID)],
			})
		}
		sort.SliceStable(stations, func(i, j int) bool {
			ri, _ := stations[i]["ready"].(bool)
			rj, _ := stations[j]["ready"].(bool)
			return ri && !rj
		})
		payload["stations"] = stations
		noActivate := true
		if v, ok := payload["noActivate"].(bool); ok {
			noActivate = v
		}
		if s.ctrl != nil {
			onDrop := func(dropIDs []string, inside bool, stID, stName string, ready bool) {
				dropCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				s.handleWidgetDispatchDropResult(dropCtx, dropIDs, inside, stID, stName, ready)
			}
			s.ctrl.OpenWidgetDispatch(seq, payload, len(stations), taskIDs, noActivate, onDrop)
		}
		return map[string]any{"ok": true, "stationCount": len(stations)}, nil

	case "closeDesktopWidgetDispatch":
		var p struct {
			Seq uint64 `json:"seq"`
		}
		_ = json.Unmarshal(raw, &p)
		if s.ctrl != nil {
			s.ctrl.CloseWidgetDispatch(p.Seq)
		}
		return map[string]any{"ok": true}, nil

	case "toggleDesktopWidgetDispatchMax":
		maximized := false
		if s.ctrl != nil {
			maximized = s.ctrl.ToggleWidgetDispatchMaximize()
		}
		return map[string]any{"ok": true, "maximized": maximized}, nil

	case "setDesktopWidgetDispatchCards":
		var p struct {
			Cards   []desktop.WidgetDispatchCardRect `json:"cards"`
			DockBox desktop.WidgetDispatchBox        `json:"dockBox"`
		}
		_ = json.Unmarshal(raw, &p)
		if s.ctrl != nil {
			s.ctrl.SetWidgetDispatchCards(p.Cards, p.DockBox)
		}
		return map[string]any{"ok": true}, nil

	case "updateDesktopWidgetDispatchHover":
		inside, inDockBox, stID, stName, ready := false, false, "", "", false
		if s.ctrl != nil {
			inside, inDockBox, stID, stName, ready = s.ctrl.UpdateWidgetDispatchHover()
		}
		return map[string]any{"inside": inside, "inDockBox": inDockBox, "stationId": stID, "stationName": stName, "ready": ready}, nil

	case "commitDesktopWidgetDispatchDrop":
		var p struct {
			TaskIDs []string `json:"taskIds"`
		}
		_ = json.Unmarshal(raw, &p)
		if s.ctrl == nil {
			return map[string]any{"dropped": false}, nil
		}
		claimed, inside, stID, stName, ready := s.ctrl.ClaimWidgetDispatchDrop()
		if !claimed {
			// Already handled by the native Win32 drag tracker!
			return map[string]any{"handledByNative": true}, nil
		}
		return s.handleWidgetDispatchDropResult(ctx, p.TaskIDs, inside, stID, stName, ready), nil

	case "dispatchWidgetTasksToStation":
		var p struct {
			TaskIDs   []string `json:"taskIds"`
			StationID string   `json:"stationId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.StationID) == "" {
			return nil, errors.New("stationId 不能为空")
		}
		return s.openWidgetDispatchPreflight(ctx, p.TaskIDs, strings.TrimSpace(p.StationID)), nil

	case "submitDesktopWidgetPreflight":
		pfCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		var p struct {
			TaskIDs           []string                 `json:"taskIds"`
			StationID         string                   `json:"stationId"`
			StationName       string                   `json:"stationName"`
			Strategy          string                   `json:"strategy"`
			RepoPath          string                   `json:"repoPath"`
			RepoCanonicalID   string                   `json:"repoCanonicalId"`
			IsCodeTask        bool                     `json:"isCodeTask"`
			Mode              string                   `json:"mode"`
			Model             string                   `json:"model"`
			Effort            string                   `json:"effort"`
			Sandbox           string                   `json:"sandbox"`
			SubAgent          string                   `json:"subAgent"`
			ExtraNotes        string                   `json:"extraNotes"`
			ReplaceExtraNotes bool                     `json:"replaceExtraNotes"`
			UseWorktree       bool                     `json:"useWorktree"`
			AutoCrossReview   bool                     `json:"autoCrossReview"`
			ScheduleRunAt     string                   `json:"scheduleRunAt"`
			TargetHostID      string                   `json:"targetHostId"`
			ForceLocal        bool                     `json:"forceLocal"`
			Attachments       []domain.AttachmentInput `json:"attachments"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.StationID) == "" {
			return nil, errors.New("参数无效：stationId 不能为空")
		}
		cleanIDs := make([]string, 0, len(p.TaskIDs))
		seen := map[string]bool{}
		for _, id := range p.TaskIDs {
			id = strings.TrimSpace(id)
			if id != "" && !seen[id] {
				seen[id] = true
				cleanIDs = append(cleanIDs, id)
			}
		}
		if len(cleanIDs) == 0 {
			return nil, errors.New("没有可派发的任务")
		}
		strat := strings.TrimSpace(p.Strategy)
		if len(cleanIDs) < 2 {
			strat = "single"
		} else if strat != "merge" && strat != "split" {
			strat = "merge"
		}
		permMode := domain.PermissionMode(strings.TrimSpace(p.Mode))
		if permMode == "" {
			permMode = domain.PermAutonomousLocal
		}
		stationID := domain.StationID(strings.TrimSpace(p.StationID))
		// Pre-validate attachments (count, size, base64 integrity) BEFORE any disk/DB mutation!
		validAtts := make([]domain.AttachmentInput, 0, len(p.Attachments))
		validAttBytes := make([][]byte, 0, len(p.Attachments))
		const maxPreflightAttCount = 20
		const maxPreflightAttSingle = 20 << 20
		const maxPreflightAttTotal = 25 << 20
		totalAttBytes := 0
		for _, att := range p.Attachments {
			b64 := strings.TrimSpace(att.DataBase64)
			if b64 == "" {
				continue
			}
			if len(validAtts) >= maxPreflightAttCount {
				return nil, fmt.Errorf("单次最多附加 %d 个参考文件或图片", maxPreflightAttCount)
			}
			decoded, dErr := decodeAttachmentBase64(b64)
			if dErr != nil {
				return nil, fmt.Errorf("附件「%s」解码失败：%w", att.Name, dErr)
			}
			if len(decoded) == 0 {
				return nil, fmt.Errorf("附件「%s」内容为空", att.Name)
			}
			if len(decoded) > maxPreflightAttSingle {
				return nil, fmt.Errorf("附件「%s」超过 20MB 单文件上限", att.Name)
			}
			totalAttBytes += len(decoded)
			if totalAttBytes > maxPreflightAttTotal {
				return nil, errors.New("本次参考附件总大小超过 25MB 上限")
			}
			validAtts = append(validAtts, att)
			validAttBytes = append(validAttBytes, decoded)
		}
		req := domain.DispatchRequest{
			TaskIDs:           cleanIDs,
			StationID:         stationID,
			Strategy:          strat,
			RepoPath:          strings.TrimSpace(p.RepoPath),
			RepoCanonicalID:   strings.TrimSpace(p.RepoCanonicalID),
			IsCodeTask:        p.IsCodeTask,
			PermissionMode:    permMode,
			Model:             strings.TrimSpace(p.Model),
			Effort:            strings.TrimSpace(p.Effort),
			Sandbox:           strings.TrimSpace(p.Sandbox),
			SubAgent:          strings.TrimSpace(p.SubAgent),
			ExtraNotes:        strings.TrimSpace(p.ExtraNotes),
			ReplaceExtraNotes: p.ReplaceExtraNotes,
			UseWorktree:       p.UseWorktree,
			AutoCrossReview:   p.AutoCrossReview,
			TargetHostID:      strings.TrimSpace(p.TargetHostID),
		}
		schedRunAt := strings.TrimSpace(p.ScheduleRunAt)
		if schedRunAt != "" && len(cleanIDs) != 1 {
			return nil, errors.New("预约开工仅支持单个任务")
		}
		isRemoteScheduled := false
		remoteSchedHostID := ""
		remoteSchedHostName := ""
		if schedRunAt != "" && req.TargetHostID != "" {
			resID, resName, isSelf := s.resolveTargetHostIdentity(pfCtx, req.TargetHostID)
			if !isSelf && resID != "" {
				req.TargetHostID = resID
				isRemoteScheduled = true
				remoteSchedHostID = resID
				remoteSchedHostName = resName
				if req.IsCodeTask && strings.TrimSpace(req.RepoCanonicalID) == "" && strings.TrimSpace(req.RepoPath) != "" && strings.TrimSpace(req.RepoPath) != "__noncode__" {
					if cid := s.resolveRepoCanonicalIDForPath(pfCtx, "", req.RepoPath); cid != "" {
						req.RepoCanonicalID = cid
					}
				}
			} else if isSelf {
				req.TargetHostID = resID
			}
		}
		if schedRunAt == "" {
			if targetHostID, targetHostName, syncKeys, isRemote, rErr := s.resolveRemoteDispatchTarget(pfCtx, req, p.ForceLocal); rErr != nil {
				return nil, rErr
			} else if isRemote {
				s.ensureTasksAndAttachmentsSyncedToPeer(pfCtx, targetHostID, cleanIDs, syncKeys)
				s.stageDispatchInlinePromptPathsForRemotePeer(pfCtx, &req, targetHostID, cleanIDs, syncKeys)
				if len(validAtts) > 0 {
					attachTargets := cleanIDs[:1]
					attachSKs := syncKeys[:1]
					if strat == "split" {
						attachTargets = cleanIDs
						attachSKs = syncKeys
					}
					uploadedBlobSHAs := make([]string, len(validAtts))
					for i, tid := range attachTargets {
						for attIdx, att := range validAtts {
							rawBytes := validAttBytes[attIdx]
							var aErr error
							if uploadedBlobSHAs[attIdx] != "" {
								_, aErr = s.callRemoteOwnerAction(pfCtx, targetHostID, "peer.attachBytes", map[string]any{
									"taskId":     tid,
									"syncKey":    attachSKs[i],
									"name":       att.Name,
									"mimeType":   att.MimeType,
									"blobSha256": uploadedBlobSHAs[attIdx],
									"sizeBytes":  int64(len(rawBytes)),
									"deliverNow": false,
								}, 30*time.Second)
							} else {
								var usedBlobSHA string
								_, usedBlobSHA, aErr = s.pushAttachmentBytesToRemotePeer(pfCtx, targetHostID, tid, attachSKs[i], att.Name, att.MimeType, rawBytes, "", false, 30*time.Second)
								if aErr == nil && usedBlobSHA != "" && int64(len(rawBytes)) > maxPeerDirectAttachBytes {
									uploadedBlobSHAs[attIdx] = usedBlobSHA
								}
							}
							if aErr != nil {
								return nil, fmt.Errorf("附加参考文件「%s」到远端主机失败：%w", att.Name, aErr)
							}
						}
					}
				}
				payload := s.buildRemoteDispatchPayload(pfCtx, req, targetHostID, syncKeys)
				resp, dErr := s.callRemoteOwnerAction(pfCtx, targetHostID, "mobile.dispatchTask", payload, 35*time.Second)
				if dErr != nil {
					return nil, dErr
				}
				if strings.EqualFold(strat, "merge") && len(cleanIDs) > 1 {
					var taskObj any
					if mp, ok := resp.Data.(map[string]any); ok {
						taskObj = mp["task"]
					}
					if _, ok := s.mirrorRemoteMergedBatchLocally(pfCtx, taskObj, cleanIDs, syncKeys, targetHostID, targetHostName); !ok {
						s.stampLocalTasksAfterRemoteDispatch(pfCtx, cleanIDs, strat, targetHostID, targetHostName, stationID, resp.Data)
					}
				} else {
					s.stampLocalTasksAfterRemoteDispatch(pfCtx, cleanIDs, strat, targetHostID, targetHostName, stationID, resp.Data)
				}
				stName := strings.TrimSpace(p.StationName)
				if stName == "" {
					stName = strings.TrimSpace(p.StationID)
				}
				res := map[string]any{
					"ok":             true,
					"dropped":        true,
					"scheduled":      false,
					"scheduledAt":    "",
					"stationId":      strings.TrimSpace(p.StationID),
					"stationName":    stName,
					"dispatched":     len(cleanIDs),
					"skipped":        0,
					"taskIds":        cleanIDs,
					"remoteHostId":   targetHostID,
					"remoteHostName": targetHostName,
				}
				if s.ctrl != nil {
					s.ctrl.FlashWidgetDispatchResultAndClose(res, 420*time.Millisecond)
					s.ctrl.EmitWidgetEvent("widget:dispatch-done", res)
				}
				return res, nil
			}
		}
		// Pre-validate station readiness & target task states before attaching files to avoid orphaned disk writes.
		if isRemoteScheduled {
			if stationID == "" {
				return nil, errors.New("跨端预约开工必须指定目标工位")
			}
		} else {
			stationReady := false
			for _, pr := range s.sched.StationProbesSnapshot() {
				if pr.ID == stationID {
					if !pr.Ready {
						reason := strings.TrimSpace(pr.Reason)
						if reason == "" {
							reason = "未就绪"
						}
						return nil, fmt.Errorf("工位「%s」当前不可用：%s", pr.Name, reason)
					}
					stationReady = true
					break
				}
			}
			if !stationReady {
				return nil, fmt.Errorf("未找到可用工位：%s", stationID)
			}
		}
		for _, id := range cleanIDs {
			t, tErr := s.store.GetTask(pfCtx, id)
			if tErr != nil {
				return nil, tErr
			}
			if t == nil {
				return nil, fmt.Errorf("任务不存在：%s", id)
			}
			if t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusQueued {
				return nil, fmt.Errorf("任务「%s」当前已有活跃执行实例，无法重复派发", t.Title)
			}
			if t.Status == domain.StatusArchived || t.ParentBatchID != "" {
				return nil, fmt.Errorf("任务「%s」已归档或已合并进批处理任务", t.Title)
			}
			if t.Status == domain.StatusDone || t.Status == domain.StatusReview {
				return nil, fmt.Errorf("任务「%s」已完成或待验收，无法直接派发", t.Title)
			}
			if len(cleanIDs) > 1 && strat != "split" && len(t.Subtasks) > 0 {
				return nil, fmt.Errorf("任务「%s」本身已是批处理任务，请选择「拆成独立任务」或移出该项", t.Title)
			}
		}
		// Attach reference files atomically (to primary task for single/merge — merge copies into batch — or to ALL tasks for split)
		// and roll back cleanly if any AttachBytes or Dispatch call fails!
		type attachedRec struct {
			taskID string
			attID  string
		}
		var attached []attachedRec
		rollbackAttachments := func() {
			for i := len(attached) - 1; i >= 0; i-- {
				_, _ = s.sched.RemoveAttachment(context.Background(), attached[i].taskID, attached[i].attID)
			}
		}
		if len(validAtts) > 0 {
			attachTargets := cleanIDs[:1]
			if strat == "split" {
				attachTargets = cleanIDs
			}
			for _, tid := range attachTargets {
				for _, att := range validAtts {
					savedAtt, aErr := s.sched.AttachBytes(pfCtx, tid, att, false)
					if aErr != nil {
						rollbackAttachments()
						return nil, fmt.Errorf("附加参考文件「%s」失败：%w", att.Name, aErr)
					}
					attached = append(attached, attachedRec{taskID: tid, attID: savedAtt.ID})
				}
			}
		}
		scheduled := false
		scheduledAtStr := ""
		if schedRunAt != "" {
			runAt, sErr := scheduler.ParseFlexibleScheduleTime(schedRunAt)
			if sErr != nil {
				rollbackAttachments()
				return nil, sErr
			}
			if _, err := s.sched.ScheduleDispatch(pfCtx, cleanIDs[0], runAt, req); err != nil {
				rollbackAttachments()
				return nil, err
			}
			scheduled = true
			scheduledAtStr = runAt.Local().Format("01-02 15:04")
		} else {
			if _, err := s.sched.Dispatch(pfCtx, req); err != nil {
				rollbackAttachments()
				return nil, err
			}
		}
		stName := strings.TrimSpace(p.StationName)
		if stName == "" {
			stName = strings.TrimSpace(p.StationID)
		}
		res := map[string]any{
			"ok":          true,
			"dropped":     true,
			"scheduled":   scheduled,
			"scheduledAt": scheduledAtStr,
			"stationId":   strings.TrimSpace(p.StationID),
			"stationName": stName,
			"dispatched":  len(cleanIDs),
			"skipped":     0,
			"taskIds":     cleanIDs,
		}
		if isRemoteScheduled {
			res["remoteHostId"] = remoteSchedHostID
			res["remoteHostName"] = fallbackNonEmpty(remoteSchedHostName, remoteSchedHostID)
		}
		if s.ctrl != nil {
			s.ctrl.FlashWidgetDispatchResultAndClose(res, 420*time.Millisecond)
			s.ctrl.EmitWidgetEvent("widget:dispatch-done", res)
		}
		return res, nil

	case "openMainSettingsTab":
		var p struct {
			Tab string `json:"tab"`
		}
		_ = json.Unmarshal(raw, &p)
		if s.ctrl != nil {
			s.ctrl.CloseWidgetDispatch(0)
			s.ctrl.ShowAndFocus()
			s.ctrl.PushEvent("app:open-settings-tab", map[string]any{"tab": strings.TrimSpace(p.Tab)})
		}
		return map[string]any{"ok": true}, nil

	case "focusMainTask":
		var p struct {
			TaskID string `json:"taskId"`
		}
		_ = json.Unmarshal(raw, &p)
		if s.ctrl != nil {
			s.ctrl.ShowAndFocus()
			if strings.TrimSpace(p.TaskID) != "" {
				s.ctrl.PushEvent("widget:focus-task", map[string]string{"taskId": strings.TrimSpace(p.TaskID)})
			}
		}
		return map[string]any{"ok": true}, nil

	case "postponeOverdueTasks":
		count, err := s.sched.PostponeOverdueTasks(ctx)
		if err != nil {
			return nil, err
		}
		if count > 0 && s.currentConnectManager() != nil {
			selfHostID := strings.TrimSpace(s.currentSelfHostID(ctx))
			if st := s.currentSyncStatus(ctx); st != nil {
				for _, peer := range st.Peers {
					hid := strings.TrimSpace(peer.HostID)
					if hid == "" || (selfHostID != "" && strings.EqualFold(hid, selfHostID)) {
						continue
					}
					if peer.Online && (peer.ConnectEnabled == nil || *peer.ConnectEnabled) {
						targetHostID := hid
						go s.pushHotOpsToPeer(context.Background(), targetHostID)
					}
				}
			}
		}
		return map[string]any{"count": count, "ok": true}, nil

	case "previewAgentRollback":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.previewAgentRollback", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
			}, 20*time.Second)
			if err != nil {
				return nil, err
			}
			return normalizeRemoteTaskIDField(resp.Data, remote.TaskID), nil
		}
		return s.sched.PreviewAgentRollback(ctx, p.TaskID)

	case "rollbackAgentChanges":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.rollbackAgentChanges", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
			}, 30*time.Second)
			if err != nil {
				return nil, err
			}
			var result any
			if mp, ok := resp.Data.(map[string]any); ok {
				result = normalizeRemoteTaskIDField(mp["result"], remote.TaskID)
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"result":         result,
				"snapshot":       snap,
				"remoteHostId":   remote.OwnerHostID,
				"remoteHostName": remote.OwnerName,
			}, nil
		}
		res, err := s.sched.RollbackAgentChanges(ctx, p.TaskID)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"result": res, "snapshot": snap}, nil

	case "getTaskFileDiff":
		var p struct {
			TaskID   string `json:"taskId"`
			FilePath string `json:"filePath"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.getTaskFileDiff", map[string]any{
				"taskId":   remote.TaskID,
				"syncKey":  remote.SyncKey,
				"filePath": p.FilePath,
			}, 20*time.Second)
			if err == nil {
				return normalizeRemoteTaskIDField(resp.Data, remote.TaskID), nil
			}
			if diff, okBlob := s.sched.GetTaskFileDiffFromBlob(ctx, p.TaskID, p.FilePath); okBlob {
				return diff, nil
			}
			if localRes, localErr := s.sched.GetTaskFileDiff(ctx, p.TaskID, p.FilePath); localErr == nil {
				return localRes, nil
			}
			if !connect.IsIncomingPeerRPC(ctx) {
				for _, peerID := range s.onlineDesktopPeerHostIDs(ctx) {
					if strings.EqualFold(strings.TrimSpace(peerID), strings.TrimSpace(remote.OwnerHostID)) {
						continue
					}
					if pResp, pErr := s.callRemoteOwnerAction(ctx, peerID, "peer.getTaskFileDiff", map[string]any{
						"taskId":   remote.TaskID,
						"syncKey":  remote.SyncKey,
						"filePath": p.FilePath,
					}, 12*time.Second); pErr == nil && pResp.OK && pResp.Data != nil {
						return normalizeRemoteTaskIDField(pResp.Data, remote.TaskID), nil
					}
				}
			}
			return nil, err
		}
		res, err := s.sched.GetTaskFileDiff(ctx, p.TaskID, p.FilePath)
		if err == nil {
			return res, nil
		}
		if diff, okBlob := s.sched.GetTaskFileDiffFromBlob(ctx, p.TaskID, p.FilePath); okBlob {
			return diff, nil
		}
		if !connect.IsIncomingPeerRPC(ctx) {
			syncKey := s.resolveTaskSyncKey(ctx, p.TaskID, nil)
			if _, pResp, pErr := s.callAnyOnlineDesktopPeer(ctx, "", "peer.getTaskFileDiff", map[string]any{
				"taskId":   p.TaskID,
				"syncKey":  syncKey,
				"filePath": p.FilePath,
			}, 15*time.Second); pErr == nil && pResp.OK && pResp.Data != nil {
				return normalizeRemoteTaskIDField(pResp.Data, p.TaskID), nil
			}
		}
		return nil, err

	case "generateReviewChecklist":
		var p struct {
			TaskID string `json:"taskId"`
			UseAI  *bool  `json:"useAi"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		useAI := true
		if p.UseAI != nil {
			useAI = *p.UseAI
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.generateReviewChecklist", map[string]any{
				"taskId":  remote.TaskID,
				"syncKey": remote.SyncKey,
				"useAi":   useAI,
			}, 45*time.Second)
			if err == nil {
				return normalizeRemoteTaskIDField(resp.Data, remote.TaskID), nil
			}
			if !isPeerUnreachable(err) {
				return nil, err
			}
		}
		return s.sched.GenerateReviewChecklist(ctx, p.TaskID, useAI)

	case "sendLineReviewFeedback":
		var p struct {
			TaskID   string `json:"taskId"`
			FilePath string `json:"filePath"`
			Line     int    `json:"line"`
			Comment  string `json:"comment"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			if _, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.sendLineReviewFeedback", map[string]any{
				"taskId":   remote.TaskID,
				"syncKey":  remote.SyncKey,
				"filePath": p.FilePath,
				"line":     p.Line,
				"comment":  p.Comment,
			}, 25*time.Second); err != nil {
				return nil, err
			}
			return s.sched.Snapshot(ctx)
		}
		if err := s.sched.SendLineReviewFeedback(ctx, p.TaskID, p.FilePath, p.Line, p.Comment); err != nil {
			return nil, err
		}
		return s.sched.Snapshot(ctx)

	case "scanWorktreeCleanup":
		var p struct {
			OlderThanDays int `json:"olderThanDays"`
		}
		_ = json.Unmarshal(raw, &p)
		return s.sched.ScanWorktreeCleanup(ctx, p.OlderThanDays)

	case "cleanWorktreeCandidates":
		var p struct {
			TaskIDs []string `json:"taskIds"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		res, err := s.sched.CleanWorktreeCandidates(ctx, p.TaskIDs)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"result": res, "snapshot": snap}, nil

	case "setTaskDependency":
		var p struct {
			TaskID       string `json:"taskId"`
			DependsOnID  string `json:"dependsOnId"`
			AutoDispatch bool   `json:"autoDispatch"`
			Lean         bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if _, err := s.sched.SetTaskDependency(ctx, p.TaskID, p.DependsOnID, p.AutoDispatch); err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, nil), nil
		}
		return s.sched.Snapshot(ctx)

	case "batchCloseTasks":
		var p domain.BatchCloseRequest
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if len(p.Items) > 0 {
			abortIDs := make([]string, 0, len(p.Items))
			for _, it := range p.Items {
				abortIDs = append(abortIDs, it.TaskID)
			}
			s.bestEffortAbortRemoteActiveTasks(ctx, abortIDs)
		}
		res, err := s.sched.BatchCloseTasks(ctx, p)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"result": res, "snapshot": snap}, nil

	case "listQualityLessons":
		return s.sched.ListQualityLessons(ctx)

	case "saveQualityLesson":
		var p domain.QualityLesson
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.SaveQualityLesson(ctx, p)

	case "deleteQualityLesson":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.DeleteQualityLesson(ctx, p.ID); err != nil {
			return nil, err
		}
		return s.sched.ListQualityLessons(ctx)

	case "analyzeReworkLessons":
		var p struct {
			UseAI *bool `json:"useAi"`
		}
		_ = json.Unmarshal(raw, &p)
		useAI := true
		if p.UseAI != nil {
			useAI = *p.UseAI
		}
		lessons, engine, err := s.sched.AnalyzeReworkLessons(ctx, useAI)
		if err != nil {
			return nil, err
		}
		return map[string]any{"lessons": lessons, "engine": engine}, nil

	case "getQualityRadar":
		var p struct {
			Days int `json:"days"`
		}
		_ = json.Unmarshal(raw, &p)
		return s.sched.GetQualityRadar(ctx, p.Days)

	case "globalSearch":
		var p struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.sched.GlobalSearch(ctx, p.Query, p.Limit)

	case "listAutomationTemplates":
		return s.sched.ListAutomationTemplates(), nil

	case "refreshTaskGitChanges":
		var p struct {
			TaskID       string `json:"taskId"`
			ForceRefresh bool   `json:"forceRefresh"`
			Lean         bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			return s.handleRemoteRefreshTaskGitChanges(ctx, remote, p.ForceRefresh, p.Lean)
		}
		files, branch, err := s.sched.RefreshTaskGitChanges(ctx, p.TaskID, p.ForceRefresh)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			if tk, gErr := s.store.GetTask(ctx, strings.TrimSpace(p.TaskID)); gErr == nil && tk != nil {
				return map[string]any{"files": files, "branch": branch, "task": tk, "stateVersion": s.sched.CurrentStateVersion()}, nil
			}
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"files": files, "branch": branch, "snapshot": snap}, nil

	case "getTaskDevOpsStatus":
		var p struct {
			TaskID       string `json:"taskId"`
			ForceRefresh bool   `json:"forceRefresh"`
			FilesOnly    bool   `json:"filesOnly"`
			Lean         bool   `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			if res, handled, err := s.handleRemoteTaskDevOpsStatus(ctx, remote, p.ForceRefresh, p.FilesOnly, p.Lean); handled {
				return res, err
			}
		}
		if p.FilesOnly {
			files, branch, err := s.sched.RefreshTaskGitChanges(ctx, p.TaskID, p.ForceRefresh)
			if err != nil {
				return nil, err
			}
			if p.Lean {
				if tk, gErr := s.store.GetTask(ctx, strings.TrimSpace(p.TaskID)); gErr == nil && tk != nil {
					return map[string]any{"files": files, "branch": branch, "task": tk, "stateVersion": s.sched.CurrentStateVersion()}, nil
				}
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{"files": files, "branch": branch, "snapshot": snap}, nil
		}
		st, err := s.sched.GetTaskDevOpsStatus(ctx, p.TaskID, p.ForceRefresh)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			if tk, gErr := s.store.GetTask(ctx, strings.TrimSpace(p.TaskID)); gErr == nil && tk != nil {
				return map[string]any{"devOps": st, "task": tk, "stateVersion": s.sched.CurrentStateVersion()}, nil
			}
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"devOps": st, "snapshot": snap}, nil

	case "listReleaseCenter":
		var p struct {
			RefreshGit bool `json:"refreshGit"`
		}
		_ = json.Unmarshal(raw, &p)
		return s.sched.ListReleaseCenter(ctx, p.RefreshGit)

	case "stageTaskRelease":
		var p struct {
			TaskID     string              `json:"taskId"`
			Stage      domain.ReleaseStage `json:"stage"`
			Batch      string              `json:"batch"`
			Notes      string              `json:"notes"`
			DirectProd bool                `json:"directProd"`
			Lean       bool                `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if remote, ok := s.resolveRemoteTaskOwner(ctx, p.TaskID); ok {
			resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.stageTaskRelease", map[string]any{
				"taskId":     remote.TaskID,
				"syncKey":    remote.SyncKey,
				"stage":      p.Stage,
				"batch":      p.Batch,
				"notes":      p.Notes,
				"directProd": p.DirectProd,
			}, 25*time.Second)
			if err == nil {
				var releaseRec any
				if mp, ok := resp.Data.(map[string]any); ok {
					releaseRec = mp["release"]
				}
				snap, _ := s.sched.Snapshot(ctx)
				return map[string]any{
					"release":        releaseRec,
					"snapshot":       snap,
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
			if !isPeerUnreachable(err) {
				return nil, err
			}
		}
		rec, err := s.sched.StageTaskRelease(ctx, p.TaskID, p.Stage, p.Batch, p.Notes, p.DirectProd)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return s.leanTaskDelta(ctx, p.TaskID, map[string]any{"release": rec}), nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"release": rec, "snapshot": snap}, nil

	case "saveReleaseManifest":
		var p struct {
			domain.SaveReleaseManifestRequest
			Lean bool `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		task, err := s.sched.SaveReleaseManifest(ctx, p.SaveReleaseManifestRequest)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"task": task, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "markTasksReleased":
		var req domain.MarkReleasedRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		count, err := s.sched.MarkTasksReleased(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"count": count, "snapshot": snap}, nil

	case "batchUpdateReleaseBatch":
		var req domain.UpdateReleaseBatchRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		count, err := s.sched.BatchUpdateReleaseBatch(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"count": count, "snapshot": snap}, nil

	case "saveReleaseVersionArchive":
		var req domain.SaveReleaseVersionArchiveRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		arch, err := s.sched.SaveReleaseVersionArchive(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"archive": arch, "snapshot": snap}, nil

	case "deleteReleaseVersionArchive":
		var p struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := s.sched.DeleteReleaseVersionArchive(ctx, p.Version); err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"snapshot": snap}, nil

	case "analyzeReleasePlan":
		var p struct {
			TaskIDs []string `json:"taskIds"`
			UseAI   *bool    `json:"useAI"`
		}
		if len(strings.TrimSpace(string(raw))) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
		}
		useAI := true
		if p.UseAI != nil {
			useAI = *p.UseAI
		}
		return s.sched.AnalyzeReleasePlan(ctx, p.TaskIDs, useAI)

	case "scanReleaseCollab":
		var p struct {
			IncludeAllRepos *bool `json:"includeAllRepos"`
			FetchRemote     *bool `json:"fetchRemote"`
		}
		if len(strings.TrimSpace(string(raw))) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
		}
		incAll := true
		if p.IncludeAllRepos != nil {
			incAll = *p.IncludeAllRepos
		}
		fetchRem := true
		if p.FetchRemote != nil {
			fetchRem = *p.FetchRemote
		}
		return s.sched.ScanReleaseCollab(ctx, incAll, fetchRem)

	case "adoptReleaseCollab":
		var p struct {
			Candidate domain.ReleaseCollabCandidate `json:"candidate"`
			Batch     string                        `json:"batch,omitempty"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		task, err := s.sched.AdoptReleaseCollab(ctx, p.Candidate, p.Batch)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "unblockTaskRelease":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		task, err := s.sched.UnblockTaskRelease(ctx, p.TaskID)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "parseReleaseCollabText":
		var req domain.ParseReleaseCollabTextRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if strings.TrimSpace(req.Text) == "" && strings.TrimSpace(req.FilePath) != "" {
			absPath, pErr := s.resolveAllowedLocalFile(ctx, req.FilePath, "")
			if pErr != nil {
				return nil, pErr
			}
			ext := strings.ToLower(filepath.Ext(absPath))
			switch ext {
			case ".md", ".markdown", ".txt", ".log", ".json", ".yml", ".yaml":
			default:
				return nil, fmt.Errorf("请拖入 Markdown（.md）或纯文本发版说明文件，当前文件类型：%s", ext)
			}
			fi, sErr := os.Stat(absPath)
			if sErr != nil {
				return nil, sErr
			}
			if fi.Size() > 512*1024 {
				return nil, errors.New("发版文档超过 512KB 上限，请精简后再解析")
			}
			data, rErr := os.ReadFile(absPath)
			if rErr != nil {
				return nil, rErr
			}
			req.Text = string(data)
			if strings.TrimSpace(req.FileName) == "" {
				req.FileName = filepath.Base(absPath)
			}
		}
		res, err := s.sched.ParseReleaseCollabText(ctx, req)
		if err != nil {
			return nil, err
		}
		if res != nil {
			if res.FileName == "" {
				res.FileName = strings.TrimSpace(req.FileName)
			}
			if res.SourceText == "" {
				res.SourceText = strings.TrimSpace(req.Text)
			}
		}
		return res, nil

	case "createReleaseDeployTask":
		var p struct {
			domain.CreateReleaseDeployTaskRequest
			TargetHostID    string `json:"targetHostId"`
			RepoCanonicalID string `json:"repoCanonicalId"`
			ForceLocal      bool   `json:"forceLocal"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		req := p.CreateReleaseDeployTaskRequest
		if !connect.IsIncomingPeerRPC(ctx) {
			var targetHostID, targetHostName string
			var isSelf, pinned bool
			if strings.TrimSpace(p.TargetHostID) != "" {
				targetHostID, targetHostName, isSelf = s.resolveTargetHostIdentity(ctx, p.TargetHostID)
				pinned = true
			} else if !p.ForceLocal {
				workKey := fmt.Sprintf("release:%s:%d", fallbackNonEmpty(strings.TrimSpace(req.Batch), fallbackNonEmpty(strings.TrimSpace(req.Mode), "deploy")), s.manualAutoRunSeq.Add(1))
				if polID, polName, polRemote := s.resolvePolicyTargetForWorkKey(ctx, workKey); polRemote && polID != "" {
					targetHostID, targetHostName = polID, polName
				}
			}
			if !isSelf && targetHostID != "" && (pinned || s.currentConnectManager() != nil) {
				fwd := map[string]any{}
				_ = json.Unmarshal(raw, &fwd)
				delete(fwd, "repoPath")
				delete(fwd, "targetHostId")
				if repoCID := s.resolveRepoCanonicalIDForPath(ctx, p.RepoCanonicalID, req.RepoPath); repoCID != "" {
					fwd["repoCanonicalId"] = repoCID
				} else {
					delete(fwd, "repoCanonicalId")
				}
				if len(req.TaskIDs) > 0 {
					sks := make([]string, len(req.TaskIDs))
					hasSK := false
					for i, tid := range req.TaskIDs {
						if sk := s.resolveTaskSyncKey(ctx, tid, nil); sk != "" {
							sks[i] = sk
							hasSK = true
						}
					}
					if hasSK {
						fwd["taskSyncKeys"] = sks
					}
				}
				if fvID := strings.TrimSpace(req.FromVerifyTaskID); fvID != "" {
					if fvSK := s.resolveTaskSyncKey(ctx, fvID, nil); fvSK != "" {
						fwd["fromVerifyTaskSyncKey"] = fvSK
					}
				}
				s.pushHotOpsToPeer(ctx, targetHostID)
				resp, err := s.callRemoteOwnerAction(ctx, targetHostID, "peer.createReleaseDeployTask", fwd, 45*time.Second)
				if err != nil {
					if pinned || (!errors.Is(err, connect.ErrPeerTargetIsSelf) && !isPeerUnreachable(err)) {
						return nil, err
					}
				} else {
					var taskObj any
					var analysisObj any
					if mp, ok := resp.Data.(map[string]any); ok {
						taskObj = mp["task"]
						analysisObj = mp["analysis"]
					}
					taskObj = s.mirrorRemoteCreatedTaskLocally(ctx, taskObj, targetHostID, targetHostName)
					s.triggerFastPeerSyncPull()
					snap, _ := s.sched.Snapshot(ctx)
					out := map[string]any{
						"task":           taskObj,
						"snapshot":       snap,
						"remoteHostId":   targetHostID,
						"remoteHostName": fallbackNonEmpty(targetHostName, targetHostID),
					}
					if analysisObj != nil {
						out["analysis"] = analysisObj
					}
					return out, nil
				}
			}
		}
		if strings.TrimSpace(req.RepoPath) == "" && strings.TrimSpace(p.RepoCanonicalID) != "" {
			if localRepo := s.resolveLocalRepoPathByCanonicalID(ctx, p.RepoCanonicalID); localRepo != "" {
				req.RepoPath = localRepo
			}
		}
		task, analysis, err := s.sched.CreateReleaseDeployTask(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "analysis": analysis, "snapshot": snap}, nil

	case "syncReleaseVerifyResult":
		var req domain.SyncReleaseVerifyRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		res, err := s.sched.SyncReleaseVerifyResult(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"result": res, "snapshot": snap}, nil

	case "checkReleaseDrift":
		var req domain.CheckReleaseDriftRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return s.sched.CheckReleaseDrift(ctx, req)

	case "updateReleaseStep":
		var p struct {
			domain.UpdateReleaseStepRequest
			Lean bool `json:"lean"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		task, err := s.sched.UpdateReleaseStep(ctx, p.UpdateReleaseStepRequest)
		if err != nil {
			return nil, err
		}
		if p.Lean {
			return map[string]any{"task": task, "stateVersion": s.sched.CurrentStateVersion()}, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "resumeReleaseDeploy":
		var req domain.ResumeReleaseDeployRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if !connect.IsIncomingPeerRPC(ctx) && s.currentConnectManager() != nil {
			var targetHostID, targetHostName, deploySyncKey string
			pinned := false
			if remote, ok := s.resolveRemoteTaskOwner(ctx, req.DeployTaskID); ok {
				targetHostID, targetHostName, deploySyncKey, pinned = remote.OwnerHostID, remote.OwnerName, remote.SyncKey, true
			} else {
				// Keep deploy tasks already owned by self (with local session/workspace) on this host;
				// only consult the Sync execution policy when the deploy task has no owner yet.
				isSelfOwned := false
				if s.store != nil {
					if tk, tErr := s.store.GetTaskMeta(ctx, strings.TrimSpace(req.DeployTaskID)); tErr == nil && tk != nil && strings.TrimSpace(tk.OwnerHostID) != "" {
						isSelfOwned = true
					}
				}
				if !isSelfOwned {
					deploySyncKey = s.resolveTaskSyncKey(ctx, req.DeployTaskID, nil)
					workKey := fmt.Sprintf("release:resume:%s:%d", fallbackNonEmpty(deploySyncKey, strings.TrimSpace(req.DeployTaskID)), s.manualAutoRunSeq.Add(1))
					if polID, polName, polRemote := s.resolvePolicyTargetForWorkKey(ctx, workKey); polRemote && polID != "" {
						targetHostID, targetHostName = polID, polName
					}
				}
			}
			if targetHostID != "" {
				fwd := map[string]any{
					"deployTaskId":      req.DeployTaskID,
					"deployTaskSyncKey": deploySyncKey,
					"syncKey":           deploySyncKey,
					"fromStepId":        req.FromStepID,
					"notes":             req.Notes,
				}
				s.pushHotOpsToPeer(ctx, targetHostID)
				resp, err := s.callRemoteOwnerAction(ctx, targetHostID, "peer.resumeReleaseDeploy", fwd, 45*time.Second)
				if err != nil {
					if pinned && !strings.Contains(err.Error(), "未向桌面节点开放") {
						return nil, err
					}
					if !pinned && !errors.Is(err, connect.ErrPeerTargetIsSelf) && !isPeerUnreachable(err) && !strings.Contains(err.Error(), "未向桌面节点开放") {
						return nil, err
					}
				} else {
					var taskObj any
					if mp, ok := resp.Data.(map[string]any); ok {
						taskObj = mp["task"]
					}
					taskObj = s.mirrorRemoteCreatedTaskLocally(ctx, taskObj, targetHostID, targetHostName)
					s.triggerFastPeerSyncPull()
					snap, _ := s.sched.Snapshot(ctx)
					return map[string]any{
						"task":           taskObj,
						"snapshot":       snap,
						"remoteHostId":   targetHostID,
						"remoteHostName": fallbackNonEmpty(targetHostName, targetHostID),
					}, nil
				}
			}
		}
		task, err := s.sched.ResumeReleaseDeploy(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "createReleaseRollback":
		var req domain.CreateReleaseRollbackRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if !connect.IsIncomingPeerRPC(ctx) && s.currentConnectManager() != nil {
			var targetHostID, targetHostName, deploySyncKey string
			pinned := false
			if remote, ok := s.resolveRemoteTaskOwner(ctx, req.DeployTaskID); ok {
				targetHostID, targetHostName, deploySyncKey, pinned = remote.OwnerHostID, remote.OwnerName, remote.SyncKey, true
			} else {
				// Keep deploy tasks already owned by self on this host; only consult policy when unowned.
				isSelfOwned := false
				if s.store != nil {
					if tk, tErr := s.store.GetTaskMeta(ctx, strings.TrimSpace(req.DeployTaskID)); tErr == nil && tk != nil && strings.TrimSpace(tk.OwnerHostID) != "" {
						isSelfOwned = true
					}
				}
				if !isSelfOwned {
					deploySyncKey = s.resolveTaskSyncKey(ctx, req.DeployTaskID, nil)
					workKey := fmt.Sprintf("release:rollback:%s:%d", fallbackNonEmpty(deploySyncKey, strings.TrimSpace(req.DeployTaskID)), s.manualAutoRunSeq.Add(1))
					if polID, polName, polRemote := s.resolvePolicyTargetForWorkKey(ctx, workKey); polRemote && polID != "" {
						targetHostID, targetHostName = polID, polName
					}
				}
			}
			if targetHostID != "" {
				fwd := map[string]any{}
				_ = json.Unmarshal(raw, &fwd)
				fwd["deployTaskSyncKey"] = deploySyncKey
				fwd["syncKey"] = deploySyncKey
				s.pushHotOpsToPeer(ctx, targetHostID)
				resp, err := s.callRemoteOwnerAction(ctx, targetHostID, "peer.createReleaseRollback", fwd, 45*time.Second)
				if err != nil {
					if pinned && !strings.Contains(err.Error(), "未向桌面节点开放") {
						return nil, err
					}
					if !pinned && !errors.Is(err, connect.ErrPeerTargetIsSelf) && !isPeerUnreachable(err) && !strings.Contains(err.Error(), "未向桌面节点开放") {
						return nil, err
					}
				} else {
					var taskObj any
					if mp, ok := resp.Data.(map[string]any); ok {
						taskObj = mp["task"]
					}
					taskObj = s.mirrorRemoteCreatedTaskLocally(ctx, taskObj, targetHostID, targetHostName)
					s.triggerFastPeerSyncPull()
					snap, _ := s.sched.Snapshot(ctx)
					return map[string]any{
						"task":           taskObj,
						"snapshot":       snap,
						"remoteHostId":   targetHostID,
						"remoteHostName": fallbackNonEmpty(targetHostName, targetHostID),
					}, nil
				}
			}
		}
		task, err := s.sched.CreateReleaseRollback(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"task": task, "snapshot": snap}, nil

	case "runReleaseAutoRegression":
		var req domain.RunReleaseAutoRegressionRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		sendToLive := req.SendToLive == nil || *req.SendToLive
		if sendToLive {
			if remote, ok := s.resolveRemoteTaskOwner(ctx, req.DeployTaskID); ok {
				resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.runReleaseAutoRegression", map[string]any{
					"deployTaskId":      remote.TaskID,
					"deployTaskSyncKey": remote.SyncKey,
					"syncKey":           remote.SyncKey,
					"checkIds":          req.CheckIDs,
					"sendToLive":        req.SendToLive,
				}, 35*time.Second)
				if err != nil {
					return nil, err
				}
				var remoteRes any
				var remoteTask any
				if mp, ok := resp.Data.(map[string]any); ok {
					remoteRes = mp["result"]
					remoteTask = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, mp["task"])
				}
				snap, _ := s.sched.Snapshot(ctx)
				return map[string]any{
					"result":         remoteRes,
					"task":           remoteTask,
					"snapshot":       snap,
					"remoteHostId":   remote.OwnerHostID,
					"remoteHostName": remote.OwnerName,
				}, nil
			}
		}
		res, err := s.sched.RunReleaseAutoRegression(ctx, req)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"result": res, "task": res.Task, "snapshot": snap}, nil

	case "applyRoleProfile":
		var p struct {
			RoleProfile          string               `json:"roleProfile"`
			Features             *domain.FeatureFlags `json:"features"`
			DefaultStreamView    string               `json:"defaultStreamView"`
			ApplyPromptTemplates bool                 `json:"applyPromptTemplates"`
			CompleteOnboarding   bool                 `json:"completeOnboarding"`
			CloudAIProtocol      string               `json:"cloudAiProtocol"`
			CloudAIBaseURL       string               `json:"cloudAiBaseUrl"`
			CloudAIAPIKey        string               `json:"cloudAiApiKey"`
			CloudAIModel         string               `json:"cloudAiModel"`
			CloudAISystemPrompt  string               `json:"cloudAiSystemPrompt"`
			DingTalkSelfAliases  []string             `json:"dingTalkSelfAliases"`
			DingTalkWatchGroups  []string             `json:"dingTalkWatchGroups"`
			Repos                []domain.RepoEntry   `json:"repos"`
			AutostartEnabled     *bool                `json:"autostartEnabled"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var prevCLI bool
		var prevYx bool
		var prevAutostart bool
		var prevAutostartSilent bool
		cfg, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			prevCLI = cur.EffectiveFeatures().CLIStations
			prevYx = cur.EffectiveFeatures().YunxiaoSource
			prevAutostart = cur.AutostartEnabled
			prevAutostartSilent = cur.AutostartSilent
			role := domain.NormalizeRoleProfile(p.RoleProfile)
			cur.RoleProfile = role
			if p.Features != nil {
				f := *p.Features
				if !f.CloudAIStation && !f.CLIStations && len(cur.CustomAgents) == 0 {
					f.CloudAIStation = true
				}
				cur.Features = &f
			} else {
				prevF := cur.EffectiveFeatures()
				f := domain.FeaturesForRole(role)
				f.CodeReview = prevF.CodeReview
				f.Dida365 = prevF.Dida365
				f.MatrixView = prevF.MatrixView
				f.SwimlaneView = prevF.SwimlaneView
				cur.Features = &f
			}
			if strings.TrimSpace(p.DefaultStreamView) != "" {
				cur.DefaultStreamView = domain.NormalizeStreamViewMode(p.DefaultStreamView)
			}
			if p.CompleteOnboarding {
				cur.OnboardingCompleted = true
			}
			if !cur.EffectiveFeatures().CodeWorkspace && strings.TrimSpace(cur.DefaultWorkspace) == "" {
				cur.DefaultWorkspace = "__noncode__"
			}
			if p.ApplyPromptTemplates || (p.CompleteOnboarding && len(cur.PromptTemplates) == 0) {
				cur.PromptTemplates = domain.DefaultPromptTemplatesForRole(role)
			}
			if proto := strings.ToLower(strings.TrimSpace(p.CloudAIProtocol)); proto == "openai" || proto == "anthropic" {
				cur.CloudAIProtocol = proto
			}
			if strings.TrimSpace(p.CloudAIBaseURL) != "" {
				cur.CloudAIBaseURL = strings.TrimSpace(p.CloudAIBaseURL)
			}
			if strings.TrimSpace(p.CloudAIAPIKey) != "" {
				cur.CloudAIAPIKey = strings.TrimSpace(p.CloudAIAPIKey)
				cur.HasCloudAIAPIKey = true
			}
			if strings.TrimSpace(p.CloudAIModel) != "" {
				cur.CloudAIModel = strings.TrimSpace(p.CloudAIModel)
			}
			if strings.TrimSpace(p.CloudAISystemPrompt) != "" {
				cur.CloudAISystemPrompt = strings.TrimSpace(p.CloudAISystemPrompt)
			}
			if len(p.DingTalkSelfAliases) > 0 {
				seen := map[string]bool{}
				var merged []string
				for _, rawA := range append(append([]string{}, cur.DingTalkSelfAliases...), p.DingTalkSelfAliases...) {
					a := strings.TrimSpace(rawA)
					if a == "" || seen[strings.ToLower(a)] {
						continue
					}
					seen[strings.ToLower(a)] = true
					merged = append(merged, a)
				}
				cur.DingTalkSelfAliases = merged
			}
			if len(p.DingTalkWatchGroups) > 0 {
				seen := map[string]bool{}
				var merged []string
				for _, rawG := range append(append([]string{}, cur.DingTalkWatchGroups...), p.DingTalkWatchGroups...) {
					g := strings.TrimSpace(rawG)
					if g == "" || seen[strings.ToLower(g)] {
						continue
					}
					seen[strings.ToLower(g)] = true
					merged = append(merged, g)
				}
				cur.DingTalkWatchGroups = merged
			}
			if len(p.Repos) > 0 {
				seenPath := map[string]bool{}
				for _, r := range cur.Repos {
					seenPath[strings.ToLower(filepath.Clean(strings.TrimSpace(r.Path)))] = true
				}
				for _, r := range p.Repos {
					rp := strings.TrimSpace(r.Path)
					if rp == "" {
						continue
					}
					cleanP := filepath.Clean(rp)
					key := strings.ToLower(cleanP)
					if seenPath[key] {
						continue
					}
					seenPath[key] = true
					name := strings.TrimSpace(r.Name)
					if name == "" {
						name = filepath.Base(cleanP)
					}
					cur.Repos = append(cur.Repos, domain.RepoEntry{Name: name, Path: cleanP})
				}
				if cur.EffectiveFeatures().CodeWorkspace && (strings.TrimSpace(cur.DefaultWorkspace) == "" || cur.DefaultWorkspace == "__noncode__") && len(cur.Repos) > 0 {
					cur.DefaultWorkspace = cur.Repos[0].Path
				}
			}
			if p.AutostartEnabled != nil {
				cur.AutostartEnabled = *p.AutostartEnabled
				cur.AutostartInitDone = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !s.skipAutostartSync && !buildinfo.IsPortable() && (cfg.AutostartEnabled != prevAutostart || cfg.AutostartSilent != prevAutostartSilent) {
			_ = desktop.SetAutostart(cfg.AutostartEnabled, cfg.AutostartSilent, s.extraArgs)
		}
		// For brand-new teammates finishing onboarding with zero tasks (including archived), seed 1 friendly role sample task.
		if p.CompleteOnboarding {
			if hasAny, lErr := hasAnyTaskFast(ctx, s.store); lErr == nil && !hasAny {
				_ = s.store.SaveTask(ctx, domain.SampleTaskForRole(cfg.EffectiveRoleProfile()))
			}
		}
		s.sched.RefreshCustomStationsFast(ctx)
		go s.sched.ReconcileDingTalk(context.Background())
		if (cfg.EffectiveFeatures().CLIStations != prevCLI) || (cfg.EffectiveFeatures().YunxiaoSource != prevYx) {
			go s.sched.RefreshProbes(context.Background())
		}
		s.sched.BumpStateVersion()
		return s.sched.Snapshot(ctx)

	case "testCloudAI":
		var p struct {
			Protocol string `json:"protocol"`
			BaseURL  string `json:"baseUrl"`
			APIKey   string `json:"apiKey"`
			Model    string `json:"model"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		cfg, _ := s.store.LoadSettings(ctx)
		ca, _ := cfg.EffectiveCloudAgentConfig()
		if proto := strings.ToLower(strings.TrimSpace(p.Protocol)); proto == "openai" || proto == "anthropic" {
			ca.Protocol = proto
		}
		if u := strings.TrimSpace(p.BaseURL); u != "" {
			ca.BaseURL = u
		}
		if k := strings.TrimSpace(p.APIKey); k != "" {
			ca.APIKey = k
			ca.HasAPIKey = true
		}
		if m := strings.TrimSpace(p.Model); m != "" {
			ca.Model = m
		}
		if strings.TrimSpace(ca.BaseURL) == "" || strings.TrimSpace(ca.Model) == "" {
			return map[string]any{"ok": false, "error": "请先填写云端 AI 接口地址与模型名"}, nil
		}
		t0 := time.Now()
		tCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		reply, err := agents.RunCustomAgentSingleTurn(tCtx, ca, "你是连通性测试助手。", "请只回复：OK", 0)
		ms := time.Since(t0).Milliseconds()
		if err != nil {
			return map[string]any{"ok": false, "latencyMs": ms, "error": err.Error()}, nil
		}
		return map[string]any{"ok": true, "latencyMs": ms, "reply": strings.TrimSpace(reply), "model": ca.Model}, nil

	case "listCodeReviews":
		mgr := s.ensureCodeReviewManager()
		items, stats, err := mgr.ListReviews(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items, "stats": stats}, nil

	case "getCodeReview":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("评审 ID 不能为空")
		}
		mgr := s.ensureCodeReviewManager()
		item, err := mgr.GetReview(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		repoPath := ""
		if item != nil {
			if cfg, cErr := s.store.LoadSettings(ctx); cErr == nil {
				want := strings.ToLower(strings.TrimSpace(item.RepoName))
				if want != "" {
					for _, r := range cfg.Repos {
						rn := strings.ToLower(strings.TrimSpace(r.Name))
						rb := strings.ToLower(strings.TrimSpace(filepath.Base(r.Path)))
						if rn == want || rb == want {
							repoPath = strings.TrimSpace(r.Path)
							break
						}
					}
				}
			}
		}
		return map[string]any{"item": item, "repoPath": repoPath}, nil

	case "getCodeReviewFileDiff":
		var p struct {
			ID       string `json:"id"`
			FilePath string `json:"filePath"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("评审 ID 不能为空")
		}
		mgr := s.ensureCodeReviewManager()
		dCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		res, err := mgr.GetReviewFileDiff(dCtx, p.ID, p.FilePath)
		if err != nil {
			return nil, err
		}
		return map[string]any{"file": res}, nil

	case "syncCodeReviews":
		mgr := s.ensureCodeReviewManager()
		sCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		stats, err := mgr.SyncNow(sCtx, true)
		items, _, _ := mgr.ListReviews(ctx)
		if err != nil {
			return map[string]any{"items": items, "stats": stats, "error": err.Error()}, err
		}
		return map[string]any{"items": items, "stats": stats}, nil

	case "triggerCodeReview":
		var p struct {
			Input   string `json:"input"`
			Repo    string `json:"repo"`
			LocalID string `json:"localId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mgr := s.ensureCodeReviewManager()
		if !connect.IsIncomingPeerRPC(ctx) {
			repoKey := strings.TrimSpace(p.Repo)
			lidKey := strings.TrimSpace(strings.TrimPrefix(p.LocalID, "#"))
			if strings.TrimSpace(p.Input) != "" {
				if _, rh, lid, ok := codereview.ParseManualMRInput(p.Input); ok {
					repoKey, lidKey = strings.TrimSpace(rh), strings.TrimSpace(strings.TrimPrefix(lid, "#"))
				}
			}
			workKey := fmt.Sprintf("cr:manual:%d", s.manualAutoRunSeq.Add(1))
			if lidKey != "" {
				workKey = fmt.Sprintf("cr:%s#%s:%d", fallbackNonEmpty(repoKey, "mr"), lidKey, s.manualAutoRunSeq.Add(1))
			}
			if res, handled, err := s.tryForwardPolicyCodeReview(ctx, mgr, "mobile.triggerCodeReview", workKey, map[string]any{
				"input":   p.Input,
				"repo":    p.Repo,
				"localId": p.LocalID,
			}, 35*time.Second); handled {
				return res, err
			}
		}
		tCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		item, err := mgr.TriggerManualReview(tCtx, p.Input, p.Repo, p.LocalID)
		if err != nil {
			return nil, err
		}
		items, stats, _ := mgr.ListReviews(ctx)
		return map[string]any{"item": item, "items": items, "stats": stats}, nil

	case "rerunCodeReview":
		var p struct {
			ID               string `json:"id"`
			RepoID           string `json:"repoId"`
			RepoName         string `json:"repoName"`
			LocalID          string `json:"localId"`
			ExtraInstruction string `json:"extraInstruction"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || (strings.TrimSpace(p.ID) == "" && strings.TrimSpace(p.LocalID) == "") {
			return nil, errors.New("评审 ID 不能为空")
		}
		mgr := s.ensureCodeReviewManager()
		targetID := strings.TrimSpace(p.ID)
		if connect.IsIncomingPeerRPC(ctx) && s.store != nil {
			if existing, _ := mgr.GetItem(ctx, targetID); existing == nil && strings.TrimSpace(p.LocalID) != "" {
				if byMR, _ := s.store.GetCodeReviewByMR(ctx, p.RepoID, p.RepoName, p.LocalID); byMR != nil {
					targetID = byMR.ID
				}
			}
		} else {
			s.notifyRemoteReviewerStop(ctx, mgr, targetID)
			fwdPayload := map[string]any{
				"id":               targetID,
				"extraInstruction": p.ExtraInstruction,
			}
			workKey := fmt.Sprintf("cr:rerun:%d", s.manualAutoRunSeq.Add(1))
			if existing, _ := mgr.GetItem(ctx, targetID); existing != nil {
				fwdPayload["repoId"] = existing.RepoID
				fwdPayload["repoName"] = existing.RepoName
				fwdPayload["localId"] = existing.LocalID
				if strings.TrimSpace(existing.LocalID) != "" {
					workKey = fmt.Sprintf("cr:%s#%s:%d", fallbackNonEmpty(existing.RepoName, fallbackNonEmpty(existing.RepoID, "mr")), strings.TrimSpace(existing.LocalID), s.manualAutoRunSeq.Add(1))
				}
			}
			if res, handled, err := s.tryForwardPolicyCodeReview(ctx, mgr, "mobile.rerunCodeReview", workKey, fwdPayload, 35*time.Second); handled {
				return res, err
			}
		}
		item, err := mgr.RerunReview(ctx, targetID, p.ExtraInstruction)
		if err != nil {
			return nil, err
		}
		items, stats, _ := mgr.ListReviews(ctx)
		return map[string]any{"item": item, "items": items, "stats": stats}, nil

	case "stopCodeReview":
		var p struct {
			ID       string `json:"id"`
			RepoID   string `json:"repoId"`
			RepoName string `json:"repoName"`
			LocalID  string `json:"localId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || (strings.TrimSpace(p.ID) == "" && strings.TrimSpace(p.LocalID) == "") {
			return nil, errors.New("评审 ID 不能为空")
		}
		mgr := s.ensureCodeReviewManager()
		targetID := strings.TrimSpace(p.ID)
		if connect.IsIncomingPeerRPC(ctx) && s.store != nil {
			if existing, _ := mgr.GetItem(ctx, targetID); existing == nil && strings.TrimSpace(p.LocalID) != "" {
				if byMR, _ := s.store.GetCodeReviewByMR(ctx, p.RepoID, p.RepoName, p.LocalID); byMR != nil {
					targetID = byMR.ID
				}
			}
		} else {
			s.notifyRemoteReviewerStop(ctx, mgr, targetID)
		}
		item, err := mgr.StopReview(ctx, targetID)
		if err != nil {
			return nil, err
		}
		items, stats, _ := mgr.ListReviews(ctx)
		return map[string]any{"item": item, "items": items, "stats": stats}, nil

	case "saveCodeReviewDraft":
		var p struct {
			ID       string                     `json:"id"`
			Summary  string                     `json:"summary"`
			Findings []domain.CodeReviewFinding `json:"findings"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("评审 ID 不能为空")
		}
		mgr := s.ensureCodeReviewManager()
		item, err := mgr.SaveDraft(ctx, p.ID, p.Summary, p.Findings)
		if err != nil {
			return nil, err
		}
		return map[string]any{"item": item}, nil

	case "linkCodeReviewTask":
		var p struct {
			ID             string `json:"id"`
			TaskID         string `json:"taskId"`
			WorkitemSerial string `json:"workitemSerial"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("评审 ID 不能为空")
		}
		mgr := s.ensureCodeReviewManager()
		item, err := mgr.LinkTask(ctx, p.ID, p.TaskID, p.WorkitemSerial)
		if err != nil {
			return nil, err
		}
		items, stats, _ := mgr.ListReviews(ctx)
		return map[string]any{"item": item, "items": items, "stats": stats}, nil

	case "generateCodeReviewBrief":
		var p struct {
			ID       string `json:"id"`
			RepoID   string `json:"repoId"`
			RepoName string `json:"repoName"`
			LocalID  string `json:"localId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || (strings.TrimSpace(p.ID) == "" && strings.TrimSpace(p.LocalID) == "") {
			return nil, errors.New("评审 ID 不能为空")
		}
		mgr := s.ensureCodeReviewManager()
		targetID := strings.TrimSpace(p.ID)
		if connect.IsIncomingPeerRPC(ctx) && s.store != nil {
			if existing, _ := mgr.GetItem(ctx, targetID); existing == nil && strings.TrimSpace(p.LocalID) != "" {
				if byMR, _ := s.store.GetCodeReviewByMR(ctx, p.RepoID, p.RepoName, p.LocalID); byMR != nil {
					targetID = byMR.ID
				}
			}
		} else {
			fwdPayload := map[string]any{"id": targetID}
			workKey := fmt.Sprintf("cr:brief:%d", s.manualAutoRunSeq.Add(1))
			if existing, _ := mgr.GetItem(ctx, targetID); existing != nil {
				fwdPayload["repoId"] = existing.RepoID
				fwdPayload["repoName"] = existing.RepoName
				fwdPayload["localId"] = existing.LocalID
				if strings.TrimSpace(existing.LocalID) != "" {
					workKey = fmt.Sprintf("cr:%s#%s:%d", fallbackNonEmpty(existing.RepoName, fallbackNonEmpty(existing.RepoID, "mr")), strings.TrimSpace(existing.LocalID), s.manualAutoRunSeq.Add(1))
				}
			}
			if res, handled, err := s.tryForwardPolicyCodeReview(ctx, mgr, "mobile.generateCodeReviewBrief", workKey, fwdPayload, 130*time.Second); handled {
				return res, err
			}
		}
		gCtx, cancel := context.WithTimeout(ctx, 130*time.Second)
		defer cancel()
		item, err := mgr.GenerateChangeBrief(gCtx, targetID)
		if err != nil {
			return nil, err
		}
		items, stats, _ := mgr.ListReviews(ctx)
		return map[string]any{"item": item, "items": items, "stats": stats}, nil

	case "submitCodeReview":
		var req domain.SubmitCodeReviewRequest
		if err := json.Unmarshal(raw, &req); err != nil || strings.TrimSpace(req.ID) == "" {
			return nil, errors.New("评审提交参数无效")
		}
		mgr := s.ensureCodeReviewManager()
		sCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		item, err := mgr.SubmitToYunxiao(sCtx, req)
		items, stats, _ := mgr.ListReviews(ctx)
		if err != nil {
			return map[string]any{"item": item, "items": items, "stats": stats}, err
		}
		return map[string]any{"item": item, "items": items, "stats": stats}, nil

	case "dismissCodeReview":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("评审 ID 不能为空")
		}
		mgr := s.ensureCodeReviewManager()
		item, err := mgr.DismissReview(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		items, stats, _ := mgr.ListReviews(ctx)
		return map[string]any{"item": item, "items": items, "stats": stats}, nil

	case "deleteCodeReview":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("评审 ID 不能为空")
		}
		mgr := s.ensureCodeReviewManager()
		if err := mgr.DeleteReview(ctx, p.ID); err != nil {
			return nil, err
		}
		items, stats, _ := mgr.ListReviews(ctx)
		return map[string]any{"items": items, "stats": stats}, nil

	case "addCodeReviewRule":
		var p struct {
			RepoKey  string `json:"repoKey"`
			RuleLine string `json:"ruleLine"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mgr := s.ensureCodeReviewManager()
		crCfg, err := mgr.AddReviewRule(ctx, p.RepoKey, p.RuleLine)
		if err != nil {
			return nil, err
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{"codeReview": crCfg, "snapshot": snap}, nil

	case "listCodeupRepos":
		var p struct {
			Search string `json:"search"`
		}
		_ = json.Unmarshal(raw, &p)
		mgr := s.ensureCodeReviewManager()
		rCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		repos, err := mgr.ListCodeupRepos(rCtx, p.Search)
		if err != nil {
			return nil, err
		}
		return map[string]any{"repos": repos}, nil

	case "getConnectStatus":
		mgr := s.ensureConnectManager()
		return map[string]any{"status": mgr.Status(ctx)}, nil

	case "startConnectPairing":
		mgr := s.ensureConnectManager()
		sess, err := mgr.StartPairingSession(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"pairing": sess, "status": mgr.Status(ctx)}, nil

	case "approveConnectPair":
		var p struct {
			ApprovalID string `json:"approvalId"`
			Approve    bool   `json:"approve"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mgr := s.ensureConnectManager()
		if err := mgr.ApprovePendingPair(ctx, p.ApprovalID, p.Approve); err != nil {
			return nil, err
		}
		return map[string]any{"status": mgr.Status(ctx)}, nil

	case "revokeConnectDevice":
		var p struct {
			DeviceID string `json:"deviceId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if strings.TrimSpace(p.DeviceID) == "" {
			return nil, errors.New("设备 ID 不能为空")
		}
		mgr := s.ensureConnectManager()
		if err := mgr.RevokeDevice(ctx, p.DeviceID); err != nil {
			return nil, err
		}
		return map[string]any{"status": mgr.Status(ctx)}, nil

	case "testConnectNotification":
		var p struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
		mgr := s.ensureConnectManager()
		return mgr.SendTestNotification(ctx, p.Title, p.Body)

	case "getSyncStatus":
		eng := s.ensureSyncEngine()
		return map[string]any{"status": eng.Status(ctx)}, nil

	case "getSyncJoinIdentity":
		eng := s.ensureSyncEngine()
		id, err := eng.GetJoinIdentity(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"identity": id}, nil

	case "createSyncSpace":
		var req synceng.CreateSpaceRequest
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
		}
		eng := s.ensureSyncEngine()
		phrase, st, err := eng.CreateSpace(ctx, req)
		if err != nil {
			return nil, err
		}
		if conn := s.currentConnectManager(); conn != nil {
			conn.OnSettingsChanged(ctx)
		}
		return map[string]any{"recoveryPhrase": phrase, "status": st}, nil

	case "startSyncPairing":
		eng := s.ensureSyncEngine()
		sess, err := eng.StartPairing(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"pairing": sess, "status": eng.Status(ctx)}, nil

	case "approveSyncMember":
		var p struct {
			RequestCode string                 `json:"requestCode"`
			Member      domain.SyncGroupMember `json:"member"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		member := p.Member
		if strings.TrimSpace(p.RequestCode) != "" {
			parsed, err := synceng.ParseSyncJoinRequest(p.RequestCode)
			if err != nil {
				return nil, err
			}
			member = parsed
		}
		if strings.TrimSpace(member.HostID) == "" || strings.TrimSpace(member.PubKey) == "" {
			return nil, errors.New("缺少新设备身份信息或入组身份码")
		}
		eng := s.ensureSyncEngine()
		grp, err := eng.ApproveJoinMember(ctx, member)
		if err != nil {
			return nil, err
		}
		return map[string]any{"group": grp, "status": eng.Status(ctx)}, nil

	case "previewSyncJoin":
		var p struct {
			PairURI string `json:"pairUri"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		eng := s.ensureSyncEngine()
		prev, err := eng.PreviewJoinSpace(ctx, p.PairURI)
		if err != nil {
			return nil, err
		}
		return map[string]any{"preview": prev}, nil

	case "joinSyncSpace":
		var p struct {
			PairURI  string `json:"pairUri"`
			Strategy string `json:"strategy"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		eng := s.ensureSyncEngine()
		st, err := eng.JoinSpace(ctx, p.PairURI, p.Strategy)
		if err != nil {
			return nil, err
		}
		if conn := s.currentConnectManager(); conn != nil {
			conn.OnSettingsChanged(ctx)
		}
		return map[string]any{"status": st}, nil

	case "recoverSyncSpace":
		var p struct {
			Phrase string `json:"phrase"`
			synceng.CreateSpaceRequest
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		eng := s.ensureSyncEngine()
		st, err := eng.RecoverSpaceWithMnemonic(ctx, p.Phrase, p.CreateSpaceRequest)
		if err != nil {
			return nil, err
		}
		if conn := s.currentConnectManager(); conn != nil {
			conn.OnSettingsChanged(ctx)
		}
		s.InvalidateCalendarHolidaysCache()
		s.emitStateChanged()
		return map[string]any{"status": st}, nil

	case "triggerSyncNow":
		eng := s.ensureSyncEngine()
		if err := eng.SyncNow(ctx); err != nil {
			return nil, err
		}
		s.InvalidateCalendarHolidaysCache()
		return map[string]any{"status": eng.Status(ctx)}, nil

	case "getSyncSpaceUsage":
		eng := s.currentSyncEngine()
		if eng == nil || !eng.IsEnabled() {
			return nil, errors.New("多端同步未启用，无法查看同步空间占用")
		}
		maint, ok := any(eng).(syncSpaceMaintenanceEngine)
		if !ok {
			return nil, errors.New("当前同步引擎暂不支持同步空间占用统计")
		}
		usage, err := maint.GetSpaceUsageBreakdown(ctx)
		if err != nil {
			return nil, err
		}
		out := make(map[string]any, len(usage)+3)
		for k, v := range usage {
			out[k] = v
		}
		out["ok"] = true
		out["usage"] = usage
		out["status"] = eng.Status(ctx)
		return out, nil

	case "peer.compactSnapshot", "peerCompactSnapshot", "compactSnapshot":
		eng := s.currentSyncEngine()
		if eng == nil || !eng.IsEnabled() {
			return nil, errors.New("多端同步未启用，无法执行快照压缩")
		}
		return compactSnapshotWithEngine(ctx, eng)

	case "compactSyncSpaceNow":
		eng := s.currentSyncEngine()
		if eng == nil || !eng.IsEnabled() {
			return nil, errors.New("多端同步未启用，无法执行同步空间清理")
		}
		maint, ok := any(eng).(syncSpaceMaintenanceEngine)
		if !ok {
			return nil, errors.New("当前同步引擎暂不支持同步空间清理")
		}
		var onlinePeers []domain.SyncPeerProfile
		if !connect.IsIncomingPeerRPC(ctx) {
			stBefore := s.currentSyncStatus(ctx)
			if stBefore == nil {
				stBefore = eng.Status(ctx)
			}
			selfID := strings.TrimSpace(s.currentSelfHostID(ctx))
			if selfID == "" && stBefore != nil {
				selfID = strings.TrimSpace(stBefore.HostID)
			}
			if stBefore != nil {
				seenPeers := make(map[string]bool, len(stBefore.Peers))
				for _, peer := range stBefore.Peers {
					hid := strings.TrimSpace(peer.HostID)
					if hid == "" || (selfID != "" && strings.EqualFold(hid, selfID)) {
						continue
					}
					if !peer.Online {
						continue
					}
					if peer.ConnectEnabled != nil && !*peer.ConnectEnabled {
						continue
					}
					role := strings.TrimSpace(peer.Role)
					if role != "" && role != domain.SyncRoleDesktopAdmin {
						continue
					}
					key := strings.ToLower(hid)
					if seenPeers[key] {
						continue
					}
					seenPeers[key] = true
					peer.HostID = hid
					onlinePeers = append(onlinePeers, peer)
				}
			}
		}
		compactedPeers := make([]string, 0, len(onlinePeers))
		if len(onlinePeers) > 0 {
			peerCtx, peerCancel := context.WithTimeout(ctx, 18*time.Second)
			var (
				wg     sync.WaitGroup
				peerMu sync.Mutex
				sem    = make(chan struct{}, 6)
			)
			for _, peer := range onlinePeers {
				pHostID := peer.HostID
				wg.Add(1)
				go func(hostID string) {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-peerCtx.Done():
						return
					}
					resp, callErr := s.callRemoteOwnerAction(peerCtx, hostID, "peer.compactSnapshot", map[string]any{}, 18*time.Second)
					if callErr == nil && resp.OK {
						peerMu.Lock()
						compactedPeers = append(compactedPeers, hostID)
						peerMu.Unlock()
					}
				}(pHostID)
			}
			wg.Wait()
			peerCancel()
			sort.Strings(compactedPeers)
		}
		report, err := maint.CompactAndGCNow(ctx)
		if err != nil {
			return nil, err
		}
		st := eng.Status(ctx)
		if s.ctrl != nil {
			s.ctrl.PushEvent("sync:status", st)
		}
		out := make(map[string]any, len(report)+5)
		for k, v := range report {
			out[k] = v
		}
		out["ok"] = true
		out["report"] = report
		out["status"] = st
		out["compactedPeers"] = compactedPeers
		out["peerCount"] = len(onlinePeers)
		return out, nil

	case "revokeSyncMember":
		var p struct {
			HostID string `json:"hostId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		eng := s.ensureSyncEngine()
		st, err := eng.RevokeMember(ctx, p.HostID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": st}, nil

	case "renameSyncMember":
		var p struct {
			HostID     string `json:"hostId"`
			CustomName string `json:"customName"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		eng := s.ensureSyncEngine()
		st, err := eng.SetMemberAlias(ctx, p.HostID, p.CustomName)
		if err != nil {
			return nil, err
		}
		if connMgr := s.currentConnectManager(); connMgr != nil && s.store != nil {
			go func() {
				pushCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				if pending, pErr := s.store.ListPendingSyncOps(pushCtx, 100); pErr == nil && len(pending) > 0 {
					connMgr.PushHotOpsToPeers(pushCtx, pending)
				}
			}()
		}
		if s.sched != nil {
			s.sched.BumpStateVersion()
		}
		s.emitStateChanged()
		var snap any
		if s.sched != nil {
			if sn, sErr := s.sched.Snapshot(ctx); sErr == nil {
				snap = sn
			}
		}
		return map[string]any{
			"ok":         true,
			"status":     st,
			"syncStatus": st,
			"snapshot":   snap,
		}, nil

	case "setSyncPreferredExecHost":
		var p struct {
			HostID string `json:"hostId"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		eng := s.ensureSyncEngine()
		type preferredHostSetter interface {
			SetPreferredExecHost(ctx context.Context, targetHostID string) (*domain.SyncStatus, error)
		}
		setter, ok := any(eng).(preferredHostSetter)
		if !ok {
			return nil, errors.New("当前版本同步引擎暂不支持设置首选执行主机")
		}
		st, err := setter.SetPreferredExecHost(ctx, p.HostID)
		if err != nil {
			return nil, err
		}
		if connMgr := s.currentConnectManager(); connMgr != nil && s.store != nil {
			go func() {
				pushCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				if pending, pErr := s.store.ListPendingSyncOps(pushCtx, 100); pErr == nil && len(pending) > 0 {
					connMgr.PushHotOpsToPeers(pushCtx, pending)
				}
			}()
		}
		if s.sched != nil {
			s.sched.BumpStateVersion()
		}
		s.emitStateChanged()
		var snap any
		if s.sched != nil {
			if sn, sErr := s.sched.Snapshot(ctx); sErr == nil {
				snap = sn
			}
		}
		return map[string]any{
			"ok":         true,
			"status":     st,
			"syncStatus": st,
			"snapshot":   snap,
		}, nil

	case "setSyncExecPolicy":
		var p struct {
			Mode      string   `json:"mode"`
			HostOrder []string `json:"hostOrder"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		eng := s.ensureSyncEngine()
		type execPolicySetter interface {
			SetExecPolicy(ctx context.Context, mode string, hostOrder []string) (*domain.SyncStatus, error)
		}
		setter, ok := any(eng).(execPolicySetter)
		if !ok {
			return nil, errors.New("当前版本同步引擎暂不支持设置同步执行策略")
		}
		st, err := setter.SetExecPolicy(ctx, p.Mode, p.HostOrder)
		if err != nil {
			return nil, err
		}
		if connMgr := s.currentConnectManager(); connMgr != nil && s.store != nil {
			go func() {
				pushCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				if pending, pErr := s.store.ListPendingSyncOps(pushCtx, 100); pErr == nil && len(pending) > 0 {
					connMgr.PushHotOpsToPeers(pushCtx, pending)
				}
			}()
		}
		s.codeReviewMu.Lock()
		cr := s.codeReview
		s.codeReviewMu.Unlock()
		if cr != nil {
			go cr.OnSyncChanged(context.Background())
		}
		if s.sched != nil {
			s.sched.BumpStateVersion()
		}
		s.emitStateChanged()
		var snap any
		if s.sched != nil {
			if sn, sErr := s.sched.Snapshot(ctx); sErr == nil {
				snap = sn
			}
		}
		return map[string]any{
			"ok":         true,
			"status":     st,
			"syncStatus": st,
			"snapshot":   snap,
		}, nil

	case "resolveMachineClone":
		var p struct {
			Mode string `json:"mode"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		eng := s.ensureSyncEngine()
		st, err := eng.ResolveMachineClone(ctx, p.Mode)
		if err != nil {
			return nil, err
		}
		if conn := s.currentConnectManager(); conn != nil {
			conn.OnSettingsChanged(ctx)
		}
		return map[string]any{"status": st}, nil

	case "scanSyncRepoMappings":
		eng := s.ensureSyncEngine()
		cnt, err := eng.ScanLocalRepoMappings(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"count": cnt, "status": eng.Status(ctx)}, nil

	case "saveSyncRepoMapping":
		var p struct {
			RepoCanonicalID string `json:"repoCanonicalId"`
			RepoName        string `json:"repoName"`
			LocalPath       string `json:"localPath"`
			WIPBranchMode   string `json:"wipBranchMode"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mappings, _ := s.store.ListLocalRepoMappings(ctx)
		var cur domain.LocalRepoMapping
		for _, m := range mappings {
			if m.RepoCanonicalID == p.RepoCanonicalID {
				cur = m
				break
			}
		}
		cur.RepoCanonicalID = p.RepoCanonicalID
		if p.RepoName != "" {
			cur.RepoName = p.RepoName
		}
		if p.LocalPath != "" {
			cur.LocalPath = p.LocalPath
		}
		if p.WIPBranchMode != "" {
			cur.WIPBranchMode = p.WIPBranchMode
		}
		cur.UpdatedAt = time.Now().UTC()
		if err := s.store.UpsertLocalRepoMapping(ctx, cur); err != nil {
			return nil, err
		}
		return map[string]any{"status": s.ensureSyncEngine().Status(ctx)}, nil

	case "migrateSyncMailbox":
		var req synceng.CreateSpaceRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		eng := s.ensureSyncEngine()
		st, err := eng.MigrateMailbox(ctx, req)
		if err != nil {
			return nil, err
		}
		if conn := s.currentConnectManager(); conn != nil {
			conn.OnSettingsChanged(ctx)
		}
		return map[string]any{"status": st}, nil

	case "setSyncOption":
		var p struct {
			Key   string `json:"key"`
			Value bool   `json:"value"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		_, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			sc := cur.EffectiveSyncConfig()
			switch p.Key {
			case "preferIntakeHost":
				sc.PreferIntakeHost = p.Value
			case "autoDeltaOnPause":
				sc.AutoDeltaOnPause = p.Value
			case "enableLanHotSync":
				sc.EnableLANHotSync = p.Value
			case "syncCredentials":
				sc.SyncCredentials = p.Value
			}
			cur.Sync = &sc
			return nil
		})
		if err != nil {
			return nil, err
		}
		if p.Key == "syncCredentials" {
			s.store.SetSyncCredentialsEnabled(p.Value)
			if p.Value {
				_ = s.store.EmitCredentialsSyncOp(ctx)
			}
		}
		if eng := s.currentSyncEngine(); eng != nil {
			_ = eng.ReloadOptions(ctx)
			if p.Key == "syncCredentials" && p.Value {
				eng.NotifyLocalWrite()
			}
		}
		if s.sched != nil {
			s.sched.BumpStateVersion()
		}
		return map[string]any{"status": s.ensureSyncEngine().Status(ctx)}, nil

	case "handoffTaskToLocal":
		var p struct {
			TaskID            string `json:"taskId"`
			ForceWithoutDelta bool   `json:"forceWithoutDelta,omitempty"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if _, ownerOnline, prepErr := s.bestEffortPeerHandoffPrepare(ctx, p.TaskID); ownerOnline && prepErr != nil && !p.ForceWithoutDelta {
			if !strings.Contains(strings.ToLower(prepErr.Error()), "not a git repository") {
				return nil, fmt.Errorf("无法从原执行主机获取最新工作区改动（%v），为防丢失未提交代码已中止接管；请待网络恢复后重试或选择强制接管", prepErr)
			}
		}
		eng := s.ensureSyncEngine()
		wtPath, hCtx, err := eng.HandoffTaskToLocal(ctx, p.TaskID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"worktreePath": wtPath, "handoffContext": hCtx, "status": eng.Status(ctx)}, nil

	case "exportTeamPreset":
		var p struct {
			PresetName          string `json:"presetName"`
			DefaultRole         string `json:"defaultRole"`
			IncludeSharedAPIKey bool   `json:"includeSharedApiKey"`
		}
		_ = json.Unmarshal(raw, &p)
		cfg, err := s.store.LoadSettings(ctx)
		if err != nil {
			return nil, err
		}
		preset := domain.BuildSanitizedTeamPreset(cfg, p.PresetName, domain.RoleProfile(p.DefaultRole), p.IncludeSharedAPIKey)
		b, err := json.MarshalIndent(preset, "", "  ")
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"preset":   preset,
			"json":     string(b),
			"filename": "starhelm-team-preset.json",
		}, nil

	case "importTeamPreset":
		var p struct {
			JSON               string `json:"json"`
			RoleOverride       string `json:"roleOverride"`
			CompleteOnboarding bool   `json:"completeOnboarding"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		var preset domain.TeamPreset
		if err := json.Unmarshal([]byte(strings.TrimSpace(p.JSON)), &preset); err != nil {
			return nil, fmt.Errorf("团队配置模板 JSON 解析失败：%v", err)
		}
		if preset.SchemaVersion <= 0 && preset.DefaultRole == "" && preset.CloudAIBaseURL == "" && len(preset.PromptTemplates) == 0 {
			return nil, errors.New("未识别到有效的星舵团队配置模板内容")
		}
		cfgImp, err := s.store.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			domain.ApplyTeamPreset(cur, preset, domain.RoleProfile(p.RoleOverride))
			if p.CompleteOnboarding {
				cur.OnboardingCompleted = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if p.CompleteOnboarding {
			if hasAny, lErr := hasAnyTaskFast(ctx, s.store); lErr == nil && !hasAny {
				_ = s.store.SaveTask(ctx, domain.SampleTaskForRole(cfgImp.EffectiveRoleProfile()))
			}
		}
		s.sched.RefreshCustomStationsFast(ctx)
		go s.sched.RefreshProbes(context.Background())
		go s.sched.ReconcileDingTalk(context.Background())
		s.sched.BumpStateVersion()
		snap, err := s.sched.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"preset": preset, "snapshot": snap}, nil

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

var fileLineSuffixRe = regexp.MustCompile(`(?:#L?\d+(?:-L?\d+)?|:\d+(?::\d+|-\d+)?)$`)

func isBlockedExecutableExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".exe", ".bat", ".cmd", ".ps1", ".psm1", ".vbs", ".vbe", ".jse", ".wsf", ".wsh",
		".msi", ".msp", ".lnk", ".scr", ".hta", ".reg", ".com", ".pif", ".cpl", ".msc", ".jar",
		".chm", ".url", ".inf", ".appref-ms", ".msix", ".appx", ".application",
		".sct", ".wsc", ".scf", ".iso", ".img", ".vhd", ".vhdx", ".xll",
		".library-ms", ".search-ms", ".settingcontent-ms",
		".command", ".tool", ".app", ".pkg", ".mpkg", ".dmg", ".action", ".workflow",
		".scpt", ".applescript", ".terminal", ".webloc", ".inetloc", ".desktop", ".appimage":
		return true
	}
	return false
}

func isBlockedBundleDirExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".app", ".workflow", ".action", ".pkg", ".mpkg":
		return true
	}
	return false
}

func hasBlockedBundleSegment(p string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(p))
	if cleaned == "" || cleaned == "." {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(cleaned), "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		trimmed := strings.TrimRight(seg, ". ")
		if isBlockedBundleDirExt(filepath.Ext(trimmed)) {
			return true
		}
	}
	return false
}

func isBlockedExecutablePath(absPath string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(absPath))
	if cleaned == "" || cleaned == "." {
		return false
	}
	if isBlockedExecutableExt(filepath.Ext(strings.TrimRight(cleaned, ". "))) || hasBlockedBundleSegment(cleaned) {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && strings.TrimSpace(resolved) != "" {
		resolvedClean := filepath.Clean(resolved)
		if isBlockedExecutableExt(filepath.Ext(strings.TrimRight(resolvedClean, ". "))) || hasBlockedBundleSegment(resolvedClean) {
			return true
		}
	}
	return false
}

// isSafeEditableScriptExt identifies source code script extensions that Windows ShellExecuteW("open")
// could execute via WSH / Python / Git Bash, so StarHelm opens them safely with "edit" or Explorer reveal!
func isSafeEditableScriptExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".js", ".cjs", ".mjs", ".py", ".pyw", ".sh", ".bash", ".zsh", ".rb", ".pl", ".php":
		return true
	}
	return false
}

func cleanLocalFileRef(raw string) string {
	// Trim wrapping backticks/quotes FIRST so `` `file:///D:/a.go#L10` `` and `` `a.go:42:5` `` parse cleanly!
	p := strings.Trim(strings.TrimSpace(raw), "`'\" ")
	if p == "" {
		return ""
	}
	// Strip line/column anchors BEFORE file:// parsing so '#' inside folder names (e.g. `D:/c#/main.cs#L12`) stays intact.
	p = fileLineSuffixRe.ReplaceAllString(p, "")
	if strings.HasPrefix(strings.ToLower(p), "file://") {
		rest := p[len("file://"):]
		if strings.HasPrefix(rest, "//") {
			// Preserve UNC form `file:////server/share` -> `//server/share` so isUNCPath rejects it cleanly.
		} else if strings.HasPrefix(rest, "/") {
			rest = strings.TrimPrefix(rest, "/")
			if runtime.GOOS != "windows" {
				rest = "/" + rest
			}
		} else if strings.HasPrefix(strings.ToLower(rest), "localhost/") {
			rest = rest[len("localhost/"):]
			if runtime.GOOS != "windows" {
				rest = "/" + rest
			}
		}
		if dec, dErr := url.PathUnescape(rest); dErr == nil {
			p = dec
		} else {
			p = rest
		}
	}
	p = fileLineSuffixRe.ReplaceAllString(p, "")
	p = strings.Trim(p, "`'\" ")
	return filepath.FromSlash(p)
}

func (s *Service) allowedLocalRoots(ctx context.Context, taskID string, includeAllTasks bool) []string {
	seen := map[string]bool{}
	var roots []string
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return
		}
		key := strings.ToLower(abs)
		if !seen[key] {
			seen[key] = true
			roots = append(roots, abs)
		}
	}
	if taskID != "" {
		if t, err := s.store.GetTaskMeta(ctx, taskID); err == nil && t != nil {
			add(t.WorkspacePath)
			add(t.RepoPath)
		}
	}
	add(s.store.RootDir())
	if cfg, err := s.store.LoadSettings(ctx); err == nil {
		for _, r := range cfg.Repos {
			add(r.Path)
		}
	}
	if includeAllTasks {
		if tasks, err := s.store.ListTasksLight(ctx); err == nil {
			for _, t := range tasks {
				add(t.WorkspacePath)
				add(t.RepoPath)
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".gemini", "antigravity-cli", "brain"))
	}
	return roots
}

func resolveInRoots(cleaned string, roots []string, noWalkRoot string, deadline time.Time) (string, bool) {
	if !filepath.IsAbs(cleaned) {
		slashCleaned := filepath.ToSlash(cleaned)
		normCleaned := strings.ToLower(slashCleaned)
		baseWanted := strings.ToLower(filepath.Base(cleaned))
		// Pass 1: fast direct join & Unicode-safe repo-prefix-stripped join across all allowed roots
		for _, r := range roots {
			cands := []string{filepath.Join(r, cleaned)}
			if first, rest, hasSlash := strings.Cut(slashCleaned, "/"); hasSlash && rest != "" && strings.EqualFold(first, filepath.Base(r)) {
				cands = append(cands, filepath.Join(r, filepath.FromSlash(rest)))
			}
			for _, cand := range cands {
				if !isPathUnder(cand, r) {
					continue
				}
				if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
					return cand, true
				}
			}
		}
		// Pass 2: fast bounded workspace walk (max depth 7, shared 250ms budget) for nested sub-repo or bare-filename refs
		skipDirs := map[string]bool{
			".git": true, "node_modules": true, "target": true, "dist": true, "out": true,
			"build": true, ".next": true, "vendor": true, ".venv": true, "venv": true,
			"__pycache__": true, ".idea": true, "thumb-cache": true, "source-media": true,
		}
		noWalkClean := strings.ToLower(filepath.Clean(noWalkRoot))
		for _, r := range roots {
			if noWalkRoot != "" && strings.ToLower(filepath.Clean(r)) == noWalkClean {
				continue
			}
			if time.Now().After(deadline) {
				break
			}
			var bestMatch string
			rootDepth := strings.Count(filepath.Clean(r), string(filepath.Separator))
			_ = filepath.WalkDir(r, func(p string, d os.DirEntry, wErr error) error {
				if wErr != nil {
					return nil
				}
				if time.Now().After(deadline) {
					return filepath.SkipAll
				}
				if d.IsDir() {
					if p != r && skipDirs[strings.ToLower(d.Name())] {
						return filepath.SkipDir
					}
					if strings.Count(filepath.Clean(p), string(filepath.Separator))-rootDepth > 7 {
						return filepath.SkipDir
					}
					return nil
				}
				if strings.ToLower(d.Name()) != baseWanted {
					return nil
				}
				normP := strings.ToLower(filepath.ToSlash(p))
				if strings.Contains(normCleaned, "/") {
					if strings.HasSuffix(normP, "/"+normCleaned) || normP == normCleaned {
						bestMatch = p
						return filepath.SkipAll
					}
				} else if bestMatch == "" {
					bestMatch = p
					return filepath.SkipAll
				}
				return nil
			})
			if bestMatch != "" && isPathUnder(bestMatch, r) {
				return bestMatch, true
			}
		}
		return "", false
	}
	absPath, err := filepath.Abs(cleaned)
	if err != nil {
		return "", false
	}
	for _, r := range roots {
		if isPathUnder(absPath, r) {
			return absPath, true
		}
	}
	return "", false
}

func isUNCPath(p string) bool {
	s := strings.TrimSpace(p)
	return strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `//`)
}

func (s *Service) resolveAllowedLocalFile(ctx context.Context, rawPath, taskID string) (string, error) {
	return s.resolveAllowedLocalFileWithBaseDir(ctx, rawPath, taskID, "")
}

func (s *Service) resolveAllowedLocalFileWithBaseDir(ctx context.Context, rawPath, taskID, baseDir string) (string, error) {
	cleaned := cleanLocalFileRef(rawPath)
	if cleaned == "" {
		return "", errors.New("文件路径为空")
	}
	if isUNCPath(cleaned) || isUNCPath(rawPath) {
		return "", errors.New("安全限制：不支持直接访问网络 UNC 路径")
	}

	// Build candidate paths supporting both raw and %XX URL-decoded filenames (common in Markdown exports/Obsidian).
	candidates := []string{cleaned}
	if strings.Contains(cleaned, "%") {
		if unesc, uErr := url.PathUnescape(filepath.ToSlash(cleaned)); uErr == nil {
			alt := filepath.FromSlash(unesc)
			if alt != "" && alt != cleaned && !isUNCPath(alt) {
				candidates = append(candidates, alt)
			}
		}
	}

	// 1) Absolute paths: check directly on disk.
	for _, cand := range candidates {
		if filepath.IsAbs(cand) {
			absPath, err := filepath.Abs(cand)
			if err != nil || isUNCPath(absPath) {
				continue
			}
			if fi, err := os.Stat(absPath); err == nil && !fi.IsDir() {
				return absPath, nil
			}
		}
	}
	if filepath.IsAbs(cleaned) {
		if strings.TrimSpace(taskID) != "" {
			if hydrated, hErr := s.tryHydrateTaskAttachment(ctx, taskID, "", cleaned); hErr == nil && hydrated != "" {
				if fi, sErr := os.Stat(hydrated); sErr == nil && !fi.IsDir() {
					return hydrated, nil
				}
			}
		}
		return "", errors.New("本地文件不存在：" + filepath.Base(cleaned))
	}

	// 2) Relative paths anchored to the opened Markdown/HTML file's parent directory (baseDir),
	// including ./, ../, and common sibling attachment folders (assets/images/attachments).
	cleanBase := cleanLocalFileRef(baseDir)
	if cleanBase != "" && !isUNCPath(cleanBase) && filepath.IsAbs(cleanBase) {
		if baseAbs, bErr := filepath.Abs(cleanBase); bErr == nil && !isUNCPath(baseAbs) {
			if bfi, sErr := os.Stat(baseAbs); sErr == nil {
				if !bfi.IsDir() {
					baseAbs = filepath.Dir(baseAbs)
				}
				searchDirs := []string{
					baseAbs,
					filepath.Join(baseAbs, "assets"),
					filepath.Join(baseAbs, "images"),
					filepath.Join(baseAbs, "img"),
					filepath.Join(baseAbs, "attachments"),
					filepath.Join(baseAbs, "media"),
					filepath.Join(baseAbs, "screenshots"),
					filepath.Dir(baseAbs),
				}
				for _, cand := range candidates {
					for _, dir := range searchDirs {
						joined := filepath.Clean(filepath.Join(dir, cand))
						if isUNCPath(joined) {
							continue
						}
						if fi, err := os.Stat(joined); err == nil && !fi.IsDir() {
							return joined, nil
						}
					}
				}
			}
		}
	}

	noWalkRoot := s.store.RootDir()
	// 3) Fast path: resolve relative paths inside active task workspace + RootDir + registered repos.
	primaryRoots := s.allowedLocalRoots(ctx, taskID, false)
	deadline := time.Now().Add(600 * time.Millisecond)
	for _, cand := range candidates {
		if match, ok := resolveInRoots(cand, primaryRoots, noWalkRoot, deadline); ok {
			if fi, err := os.Stat(match); err == nil && !fi.IsDir() {
				return match, nil
			}
		}
	}
	// 4) Slow fallback: include extra task workspaces within the shared deadline.
	allRoots := s.allowedLocalRoots(ctx, taskID, true)
	seenPrim := make(map[string]bool, len(primaryRoots))
	for _, r := range primaryRoots {
		seenPrim[strings.ToLower(r)] = true
	}
	var extraRoots []string
	for _, r := range allRoots {
		if !seenPrim[strings.ToLower(r)] {
			extraRoots = append(extraRoots, r)
		}
	}
	if len(extraRoots) > 0 {
		for _, cand := range candidates {
			if match, ok := resolveInRoots(cand, extraRoots, noWalkRoot, deadline); ok {
				if fi, err := os.Stat(match); err == nil && !fi.IsDir() {
					return match, nil
				}
			}
		}
	}
	if strings.TrimSpace(taskID) != "" {
		if hydrated, hErr := s.tryHydrateTaskAttachment(ctx, taskID, "", cleaned); hErr == nil && hydrated != "" {
			if fi, sErr := os.Stat(hydrated); sErr == nil && !fi.IsDir() {
				return hydrated, nil
			}
		}
	}
	return "", errors.New("未在工作区内找到本地文件：" + filepath.Base(cleaned))
}

// tryHydrateTaskAttachment resolves a synced task attachment on demand by decrypting its Sync Space
// blob via Scheduler.EnsureAttachmentAvailable when the local file is missing on this host.
func (s *Service) tryHydrateTaskAttachment(ctx context.Context, taskID, attachmentID, pathHint string) (string, error) {
	if s.store == nil || s.sched == nil {
		return "", nil
	}
	taskID = strings.TrimSpace(taskID)
	attachmentID = strings.TrimSpace(attachmentID)
	pathHint = strings.TrimSpace(pathHint)
	if taskID == "" || (attachmentID == "" && pathHint == "") {
		return "", nil
	}
	atts, err := s.store.ListAttachments(ctx, taskID)
	if err != nil || len(atts) == 0 {
		return "", nil
	}
	hintBase := ""
	hintCanonical := ""
	if pathHint != "" {
		cleanedHint := cleanLocalFileRef(pathHint)
		if cleanedHint != "" {
			hintBase = filepath.Base(cleanedHint)
			hintCanonical = canonicalRemoteFileCacheKey("", cleanedHint)
		} else {
			hintBase = filepath.Base(pathHint)
		}
	}
	var matched *domain.Attachment
	for i := range atts {
		a := &atts[i]
		if attachmentID != "" && a.ID == attachmentID {
			matched = a
			break
		}
		if pathHint == "" {
			continue
		}
		storedCanon := ""
		if a.StoredPath != "" {
			storedCanon = canonicalRemoteFileCacheKey("", a.StoredPath)
		}
		if a.ID == pathHint ||
			(hintCanonical != "" && storedCanon != "" && storedCanon == hintCanonical) ||
			(a.StoredPath != "" && strings.EqualFold(a.StoredPath, pathHint)) ||
			(a.Name != "" && strings.EqualFold(a.Name, pathHint)) ||
			(hintBase != "" && a.Name != "" && strings.EqualFold(a.Name, hintBase)) ||
			(hintBase != "" && a.StoredPath != "" && strings.EqualFold(filepath.Base(a.StoredPath), hintBase)) {
			matched = a
			break
		}
	}
	if matched == nil {
		return "", nil
	}
	if p := strings.TrimSpace(matched.StoredPath); p != "" {
		if fi, sErr := os.Stat(p); sErr == nil && !fi.IsDir() {
			return p, nil
		}
	}
	if strings.TrimSpace(matched.BlobSHA256) == "" {
		return "", nil
	}
	hydratedPath, hErr := s.sched.EnsureAttachmentAvailable(ctx, *matched)
	if hErr != nil {
		return "", hErr
	}
	hydratedPath = strings.TrimSpace(hydratedPath)
	if hydratedPath != "" && hydratedPath != matched.StoredPath {
		_ = s.store.UpdateAttachmentStoredPath(ctx, matched.ID, hydratedPath)
	}
	return hydratedPath, nil
}

// notifyRemoteReviewerStop asks the original reviewing host over E2EE Connect PeerClient (3s bounded)
// to cancel its active review goroutine and release the distributed MR review lease before local stop/rerun.
func (s *Service) notifyRemoteReviewerStop(ctx context.Context, mgr *codereview.Manager, itemID string) {
	if mgr == nil || connect.IsIncomingPeerRPC(ctx) {
		return
	}
	item, err := mgr.GetItem(ctx, strings.TrimSpace(itemID))
	if err != nil || item == nil {
		return
	}
	if item.Status != domain.CRStatusReviewing && item.Status != domain.CRStatusQueued {
		return
	}
	reviewerHostID := strings.TrimSpace(item.ReviewerHostID)
	if reviewerHostID == "" {
		return
	}
	selfHostID := s.currentSelfHostID(ctx)
	if selfHostID == "" || strings.EqualFold(reviewerHostID, selfHostID) {
		return
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil {
		return
	}
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	payload := map[string]any{
		"id":       item.ID,
		"repoId":   item.RepoID,
		"repoName": item.RepoName,
		"localId":  item.LocalID,
	}
	_, _ = connMgr.CallPeerAction(pCtx, reviewerHostID, "peer.stopCodeReview", payload, "cr-stop-"+uuid.NewString()[:8])
}

type localSkillEntry struct {
	Cmd    string `json:"cmd"`
	Name   string `json:"name"`
	Desc   string `json:"desc"`
	Source string `json:"source,omitempty"`
}

func readTextFileBounded(absPath string, maxBytes int64) (string, bool, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return "", false, err
	}
	truncated := int64(len(buf)) > maxBytes
	if truncated {
		buf = buf[:maxBytes]
		// Avoid splitting a multi-byte UTF-8 rune at the cut boundary
		for len(buf) > 0 && !utf8.Valid(buf) && len(buf) > int(maxBytes)-4 {
			buf = buf[:len(buf)-1]
		}
	}
	return string(bytes.TrimPrefix(buf, []byte{0xEF, 0xBB, 0xBF})), truncated, nil
}

// isUTF8TextSample reports whether the first n bytes read into head represent valid UTF-8 text
// without NUL bytes. When n == len(head) (the sniff buffer filled completely, e.g. 8 KB), up to
// 3 trailing bytes are trimmed if a multi-byte UTF-8 rune was split across the read boundary.
func isUTF8TextSample(head []byte, n int) bool {
	if n < 0 {
		n = 0
	}
	if n > len(head) {
		n = len(head)
	}
	sample := head[:n]
	if bytes.Contains(sample, []byte{0}) {
		return false
	}
	if n == len(head) && n > 0 {
		minLen := n - 3
		if minLen < 0 {
			minLen = 0
		}
		for len(sample) > minLen && !utf8.Valid(sample) {
			sample = sample[:len(sample)-1]
		}
		if len(sample) == 0 {
			return false
		}
	}
	return utf8.Valid(sample)
}

func detectPreviewCodeLang(ext, base string) string {
	switch ext {
	case ".go":
		return "go"
	case ".ts":
		return "ts"
	case ".tsx":
		return "tsx"
	case ".js", ".mjs", ".cjs":
		return "js"
	case ".jsx":
		return "jsx"
	case ".java":
		return "java"
	case ".kt", ".kts":
		return "kotlin"
	case ".py":
		return "python"
	case ".rs":
		return "rust"
	case ".c", ".h":
		return "c"
	case ".cpp", ".cc", ".hpp":
		return "cpp"
	case ".cs":
		return "csharp"
	case ".swift":
		return "swift"
	case ".dart":
		return "dart"
	case ".rb":
		return "ruby"
	case ".php":
		return "php"
	case ".json", ".jsonl":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".xml", ".plist", ".gradle":
		return "xml"
	case ".sql":
		return "sql"
	case ".css", ".scss", ".less":
		return "css"
	case ".vue":
		return "vue"
	case ".svelte":
		return "svelte"
	case ".sh", ".bash", ".zsh":
		return "bash"
	case ".ps1":
		return "powershell"
	case ".toml":
		return "toml"
	case ".ini", ".conf", ".properties", ".cfg":
		return "ini"
	case ".csv", ".tsv":
		return "csv"
	case ".txt", ".log", ".env":
		return "text"
	}
	low := strings.ToLower(base)
	switch low {
	case "dockerfile", "makefile", "procfile", ".gitignore", ".dockerignore":
		return "text"
	}
	return ""
}

func parseSkillFrontmatter(path string) (name, desc string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	buf := make([]byte, 2048)
	n, _ := f.Read(buf)
	if n <= 0 {
		return "", ""
	}
	txt := strings.TrimPrefix(strings.ReplaceAll(string(buf[:n]), "\r\n", "\n"), "\ufeff")
	lines := strings.Split(txt, "\n")
	inFM := false
	for idx, ln := range lines {
		tr := strings.TrimSpace(ln)
		if idx == 0 && tr == "---" {
			inFM = true
			continue
		}
		if inFM && tr == "---" {
			break
		}
		if !inFM {
			continue
		}
		if strings.HasPrefix(tr, "name:") && name == "" {
			name = strings.Trim(strings.TrimSpace(strings.TrimPrefix(tr, "name:")), `"'`)
		} else if strings.HasPrefix(tr, "description:") && desc == "" {
			d := strings.TrimSpace(strings.TrimPrefix(tr, "description:"))
			if d == ">-" || d == ">" || d == "|" || d == "|-" {
				var parts []string
				for j := idx + 1; j < len(lines); j++ {
					if strings.HasPrefix(lines[j], " ") || strings.HasPrefix(lines[j], "\t") {
						parts = append(parts, strings.TrimSpace(lines[j]))
					} else {
						break
					}
				}
				d = strings.Join(parts, " ")
			}
			desc = strings.Trim(d, `"'`)
		}
	}
	if len([]rune(desc)) > 110 {
		desc = string([]rune(desc)[:110]) + "…"
	}
	return strings.TrimSpace(name), strings.TrimSpace(desc)
}

func (s *Service) invalidateSkillsCache() {
	s.skillsMu.Lock()
	s.skillsGen++
	s.skillsCache = nil
	s.skillsCacheAt = time.Time{}
	s.skillsMu.Unlock()
}

func (s *Service) discoverLocalSkills(ctx context.Context) []localSkillEntry {
	s.skillsMu.Lock()
	if !s.skillsCacheAt.IsZero() && time.Since(s.skillsCacheAt) < 45*time.Second {
		cp := append([]localSkillEntry(nil), s.skillsCache...)
		s.skillsMu.Unlock()
		return cp
	}
	gen := s.skillsGen
	s.skillsMu.Unlock()

	var dirs []struct {
		dir string
		src string
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs,
			struct{ dir, src string }{filepath.Join(home, ".config", "magpie", "library", "skills"), "Magpie"},
			struct{ dir, src string }{filepath.Join(home, ".claude", "skills"), "Claude"},
			struct{ dir, src string }{filepath.Join(home, ".codex", "skills"), "Codex"},
			struct{ dir, src string }{filepath.Join(home, ".gemini", "config", "skills"), "Gemini"},
			struct{ dir, src string }{filepath.Join(home, ".gemini", "antigravity-cli", "builtin", "skills"), "Builtin"},
		)
	}
	if cfg, err := s.store.LoadSettings(ctx); err == nil {
		for _, r := range cfg.Repos {
			if strings.TrimSpace(r.Path) == "" {
				continue
			}
			dirs = append(dirs,
				struct{ dir, src string }{filepath.Join(r.Path, ".claude", "skills"), r.Name},
				struct{ dir, src string }{filepath.Join(r.Path, ".agents", "skills"), r.Name},
			)
		}
	}
	seen := map[string]bool{}
	seenDirs := map[string]bool{}
	out := make([]localSkillEntry, 0, 48)
	for _, entry := range dirs {
		ents, err := os.ReadDir(entry.dir)
		if err != nil {
			continue
		}
		for _, de := range ents {
			// Accept both real directories AND symlinked/NTFS-junctioned skill directories (used by Magpie & skill managers)!
			if !de.IsDir() && de.Type()&os.ModeSymlink == 0 {
				continue
			}
			dirKey := strings.ToLower(de.Name())
			if seenDirs[dirKey] {
				continue
			}
			skillMD := filepath.Join(entry.dir, de.Name(), "SKILL.md")
			if fi, err := os.Stat(skillMD); err != nil || fi.IsDir() {
				continue
			}
			seenDirs[dirKey] = true
			nm, desc := parseSkillFrontmatter(skillMD)
			if nm == "" {
				nm = de.Name()
			}
			key := strings.ToLower(nm)
			if seen[key] {
				continue
			}
			seen[key] = true
			if desc == "" {
				desc = "本地已安装技能"
			}
			out = append(out, localSkillEntry{
				Cmd:    "/" + nm,
				Name:   nm,
				Desc:   desc,
				Source: entry.src,
			})
		}
	}
	s.skillsMu.Lock()
	if s.skillsGen == gen {
		s.skillsCache = append([]localSkillEntry(nil), out...)
		s.skillsCacheAt = time.Now()
	}
	s.skillsMu.Unlock()
	return out
}

func (s *Service) openWidgetDispatchPreflight(ctx context.Context, taskIDs []string, stationID string) map[string]any {
	cfg, _ := s.store.LoadSettings(ctx)
	lightTasks, _ := listTasksByStatusesFast(ctx, s.store, domain.StatusRunning, domain.StatusQueued, domain.StatusNeedsMe)
	runningByStation := map[string]int{}
	for _, t := range lightTasks {
		if t.Status == domain.StatusRunning || t.Status == domain.StatusQueued || t.Status == domain.StatusNeedsMe {
			if sid := string(t.StationID); sid != "" {
				runningByStation[sid]++
			}
		}
	}

	didaEnabled := cfg.EffectiveFeatures().Dida365
	if cfg.Features != nil && !cfg.Features.Dida365 {
		didaEnabled = false
	}
	cleanSrcLbl := func(raw string) string {
		if didaEnabled {
			return raw
		}
		return strings.ReplaceAll(raw, "钉钉→滴答", "钉钉")
	}

	seen := map[string]bool{}
	validTasks := make([]map[string]any, 0, len(taskIDs))
	skippedNames := make([]string, 0)
	for _, rawID := range taskIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		t, err := s.store.GetTask(ctx, id)
		if err != nil || t == nil {
			continue
		}
		if t.ParentBatchID != "" || (t.Status != domain.StatusInbox && t.Status != domain.StatusShelved && t.Status != domain.StatusFailed && t.Status != domain.StatusCancelled && t.Status != domain.StatusPaused) {
			skippedNames = append(skippedNames, t.Title)
			continue
		}
		atts := make([]map[string]any, 0, len(t.Attachments))
		for _, a := range t.Attachments {
			atts = append(atts, map[string]any{
				"id":         a.ID,
				"name":       a.Name,
				"mimeType":   a.MimeType,
				"size":       a.SizeBytes,
				"storedPath": a.StoredPath,
			})
		}
		explicitRepoCID := ""
		if t.ScheduledDispatch != nil {
			explicitRepoCID = strings.TrimSpace(t.ScheduledDispatch.RepoCanonicalID)
		}
		repoCID := s.resolveRepoCanonicalIDForPath(ctx, explicitRepoCID, t.RepoPath)
		validTasks = append(validTasks, map[string]any{
			"id":                  t.ID,
			"title":               t.Title,
			"st":                  t.Status,
			"srcLbl":              cleanSrcLbl(t.SourceLabel),
			"source":              t.Source,
			"sourceProject":       t.SourceProject,
			"sourceStatus":        t.SourceStatus,
			"sourceRequester":     t.SourceRequester,
			"sourceAssignee":      t.SourceAssignee,
			"sourceCreatedAt":     t.SourceCreatedAt,
			"due":                 t.DueAt,
			"description":         t.Description,
			"fields":              t.Fields,
			"extraNotes":          t.ExtraNotes,
			"repoPath":            t.RepoPath,
			"repoCanonicalId":     repoCID,
			"isCodeTask":          t.IsCodeTask,
			"bay":                 t.StationID,
			"ownerHostId":         t.OwnerHostID,
			"ownerHostName":       t.OwnerHostName,
			"targetHostId":        t.TargetHostID,
			"scheduledDispatch":   t.ScheduledDispatch,
			"scheduledDispatchAt": t.ScheduledDispatchAt,
			"sessionId":           t.SessionID,
			"model":               t.Model,
			"effort":              t.Effort,
			"mode":                t.PermissionMode,
			"sandbox":             t.Sandbox,
			"subAgent":            t.SubAgent,
			"hasSubtasks":         len(t.Subtasks) > 0,
			"attachments":         atts,
		})
	}
	if len(validTasks) == 0 {
		errMsg := "所选任务当前状态不可派发（仅待派发/已搁置/失败/暂停/已取消任务可派发）"
		res := map[string]any{"ok": false, "dropped": true, "dispatched": 0, "error": errMsg}
		if s.ctrl != nil {
			s.ctrl.CloseWidgetDispatch(0)
			s.ctrl.EmitWidgetEvent("widget:dispatch-done", res)
		}
		return res
	}

	probes := s.sched.StationProbesSnapshot()
	stations := make([]map[string]any, 0, len(probes))
	for _, st := range probes {
		if !st.ShowInDock && !st.Ready && string(st.ID) != stationID {
			continue
		}
		ov := cfg.StationOverrides[st.ID]
		stations = append(stations, map[string]any{
			"id":              string(st.ID),
			"name":            st.Name,
			"role":            st.Role,
			"ready":           st.Ready,
			"reason":          st.Reason,
			"isCustom":        st.IsCustom,
			"availableModels": st.AvailableModels,
			"subAgents":       st.SubAgents,
			"runningCount":    runningByStation[string(st.ID)],
			"defaultModel":    ov.DefaultModel,
			"defaultEffort":   ov.DefaultEffort,
			"defaultMode":     string(ov.DefaultMode),
			"defaultSandbox":  ov.DefaultSandbox,
			"defaultSubAgent": ov.DefaultSubAgent,
		})
	}
	sort.SliceStable(stations, func(i, j int) bool {
		ri, _ := stations[i]["ready"].(bool)
		rj, _ := stations[j]["ready"].(bool)
		return ri && !rj
	})

	repos := make([]map[string]any, 0, len(cfg.Repos)+4)
	seenRepo := map[string]bool{}
	addRepoOpt := func(name, rawPath string, isGit bool, fromHistory bool) {
		cleanP := strings.TrimSpace(rawPath)
		if cleanP == "" || cleanP == "__noncode__" {
			return
		}
		norm := filepath.ToSlash(filepath.Clean(cleanP))
		key := strings.ToLower(norm)
		if seenRepo[key] {
			return
		}
		seenRepo[key] = true
		if name == "" {
			name = filepath.Base(cleanP)
		}
		repos = append(repos, map[string]any{
			"name":        name,
			"path":        norm,
			"isGit":       isGit,
			"fromHistory": fromHistory,
		})
	}
	for _, r := range cfg.Repos {
		addRepoOpt(r.Name, r.Path, r.IsGit, false)
	}
	isUNCPath := func(p string) bool {
		return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//")
	}
	if defWs := strings.TrimSpace(cfg.DefaultWorkspace); defWs != "" && defWs != "__noncode__" && !isUNCPath(defWs) {
		defNorm := filepath.ToSlash(filepath.Clean(defWs))
		if !seenRepo[strings.ToLower(defNorm)] {
			_, gitErr := os.Stat(filepath.Join(defWs, ".git"))
			addRepoOpt(filepath.Base(defWs), defWs, gitErr == nil, false)
		}
	}
	// Harvest valid existing local directories from most-recently-updated tasks (never re-stat failed/offline/UNC paths!)
	recentTasks := append([]domain.Task(nil), lightTasks...)
	sort.Slice(recentTasks, func(i, j int) bool {
		return recentTasks[i].UpdatedAt.After(recentTasks[j].UpdatedAt)
	})
	histAdded := 0
	probedFailed := map[string]bool{}
	for _, lt := range recentTasks {
		if histAdded >= 12 {
			break
		}
		rp := strings.TrimSpace(lt.RepoPath)
		if rp == "" || rp == "__noncode__" || isUNCPath(rp) {
			continue
		}
		norm := filepath.ToSlash(filepath.Clean(rp))
		key := strings.ToLower(norm)
		if seenRepo[key] || probedFailed[key] {
			continue
		}
		if info, err := os.Stat(rp); err == nil && info.IsDir() {
			_, gitErr := os.Stat(filepath.Join(rp, ".git"))
			addRepoOpt(filepath.Base(rp), rp, gitErr == nil, true)
			histAdded++
		} else {
			probedFailed[key] = true
		}
	}
	rawTpls := cfg.PromptTemplates
	if len(rawTpls) == 0 {
		rawTpls = domain.DefaultPromptTemplatesForRole(cfg.EffectiveRoleProfile())
	}
	templates := make([]map[string]any, 0, len(rawTpls))
	for _, tpl := range rawTpls {
		templates = append(templates, map[string]any{
			"label":    tpl.Label,
			"slash":    tpl.Slash,
			"category": tpl.Category,
			"pinned":   tpl.Pinned,
			"text":     tpl.Text,
		})
	}
	localSkills := s.discoverLocalSkills(ctx)
	wCfg := domain.NormalizeDesktopWidgetConfig(cfg.DesktopWidget)
	effFeats := cfg.EffectiveFeatures()
	syncStatus := s.currentSyncStatus(ctx)
	selfHostID := s.currentSelfHostID(ctx)
	selfHostName := s.currentSelfHostName(ctx)
	peers := []domain.SyncPeerProfile{}
	if syncStatus != nil {
		if selfHostID == "" {
			selfHostID = strings.TrimSpace(syncStatus.HostID)
		}
		if hn := strings.TrimSpace(syncStatus.HostName); hn != "" {
			selfHostName = hn
		}
		if len(syncStatus.Peers) > 0 {
			peers = append([]domain.SyncPeerProfile(nil), syncStatus.Peers...)
		}
	}
	preflightPayload := map[string]any{
		"stationId":              stationID,
		"tasks":                  validTasks,
		"skippedNames":           skippedNames,
		"stations":               stations,
		"repos":                  repos,
		"defaultWorkspace":       cfg.DefaultWorkspace,
		"promptTemplates":        templates,
		"skills":                 localSkills,
		"codeWorkspace":          effFeats.CodeWorkspace,
		"gitWorkbench":           effFeats.GitWorkbench,
		"autoCrossReviewDefault": cfg.AutoCrossReviewDefault,
		"didaEnabled":            didaEnabled,
		"colorMode":              cfg.ColorMode,
		"fontSize":               wCfg.FontSize,
		"themeMode":              wCfg.ThemeMode,
		"opacity":                wCfg.Opacity,
		"selfHostId":             selfHostID,
		"selfHostName":           selfHostName,
		"peers":                  peers,
		"syncStatus":             syncStatus,
	}
	if s.ctrl != nil {
		// Tell primary widget drag ended cleanly (keeping multi-selection until user confirms or cancels preflight)
		s.ctrl.EmitWidgetEvent("widget:dispatch-drag-ended", map[string]any{"preflight": true})
		s.ctrl.TransitionWidgetDispatchToPreflight(preflightPayload)
	}
	return map[string]any{
		"ok":           true,
		"preflight":    true,
		"stationId":    stationID,
		"taskCount":    len(validTasks),
		"tasks":        validTasks,
		"selfHostId":   selfHostID,
		"selfHostName": selfHostName,
		"peers":        peers,
		"syncStatus":   syncStatus,
	}
}

func (s *Service) handleWidgetDispatchDropResult(ctx context.Context, taskIDs []string, inside bool, stID, stName string, ready bool) map[string]any {
	if !inside || stID == "" {
		res := map[string]any{"dropped": false}
		if s.ctrl != nil {
			s.ctrl.CloseWidgetDispatch(0)
			s.ctrl.EmitWidgetEvent("widget:dispatch-done", res)
		}
		return res
	}
	if !ready {
		res := map[string]any{"dropped": true, "dispatched": 0, "stationId": stID, "stationName": stName, "error": "该工位当前未就绪"}
		if s.ctrl != nil {
			s.ctrl.CloseWidgetDispatch(0)
			s.ctrl.EmitWidgetEvent("widget:dispatch-done", res)
		}
		return res
	}
	// Transition smoothly into the StarHelm-matched "派发前补充信息" confirmation dialog right inside the centered floating window!
	return s.openWidgetDispatchPreflight(ctx, taskIDs, stID)
}

// CalendarHolidays returns the merged statutory holiday/makeup-workday map ("YYYY-MM-DD" -> "off"|"work")
// combining built-in 2025-2026 schedules with dynamically fetched and synced years.
func (s *Service) CalendarHolidays(ctx context.Context) map[string]string {
	if s == nil || s.store == nil {
		return holidays.BuiltinStatutoryDays()
	}
	s.holidaysMu.RLock()
	if s.holidaysLoaded && s.holidaysCache != nil {
		cached := s.holidaysCache
		s.holidaysMu.RUnlock()
		return cached
	}
	s.holidaysMu.RUnlock()

	raw, err := s.store.GetKV(ctx, holidays.KVKey)
	var days map[string]string
	if err != nil || strings.TrimSpace(raw) == "" {
		days = holidays.BuiltinStatutoryDays()
	} else {
		doc := holidays.ParseCacheDocument(raw)
		days = holidays.EffectiveDays(&doc)
	}
	s.holidaysMu.Lock()
	s.holidaysCache = days
	s.holidaysLoaded = true
	s.holidaysMu.Unlock()
	return days
}

// RefreshCalendarHolidays fetches missing/stale statutory holiday schedules for the current and next year
// (preferring configured Relay cache -> holiday-cn CDN mirrors -> timor.tech), persists them to shared KV,
// and notifies desktop & widget views if anything changed.
func (s *Service) RefreshCalendarHolidays(ctx context.Context, force bool) (map[string]string, bool, error) {
	if s == nil || s.store == nil {
		return holidays.BuiltinStatutoryDays(), false, nil
	}
	raw, _ := s.store.GetKV(ctx, holidays.KVKey)
	prev := holidays.ParseCacheDocument(raw)
	relayURL := ""
	if cfg, err := s.store.LoadSettings(ctx); err == nil {
		if cfg.Connect != nil && strings.TrimSpace(cfg.Connect.RelayURL) != "" {
			relayURL = strings.TrimSpace(cfg.Connect.RelayURL)
		} else if cfg.Sync != nil && strings.TrimSpace(cfg.Sync.RelayURL) != "" {
			relayURL = strings.TrimSpace(cfg.Sync.RelayURL)
		}
	}
	nowYear := time.Now().Year()
	nextDoc, changed, err := holidays.RefreshDocument(ctx, prev, []int{nowYear, nowYear + 1}, force, holidays.FetchOptions{
		RelayURL: relayURL,
	})
	if changed {
		if b, mErr := json.Marshal(nextDoc); mErr == nil {
			_ = s.store.SetKV(ctx, holidays.KVKey, string(b))
			s.InvalidateCalendarHolidaysCache()
			s.emitStateChanged()
		}
	}
	return holidays.EffectiveDays(&nextDoc), changed, err
}

// RunCalendarHolidaysLoop refreshes statutory holiday schedules shortly after startup and once every 24h.
func (s *Service) RunCalendarHolidaysLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Second):
	}
	rCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	_, _, _ = s.RefreshCalendarHolidays(rCtx, false)
	cancel()

	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tCtx, tCancel := context.WithTimeout(ctx, 25*time.Second)
			_, _, _ = s.RefreshCalendarHolidays(tCtx, false)
			tCancel()
		}
	}
}

func desktopWidgetOptionsFrom(cfg domain.DesktopWidgetConfig, colorMode string) desktop.WidgetOptions {
	return desktop.WidgetOptions{
		Enabled:         cfg.Enabled,
		PinMode:         cfg.PinMode,
		Locked:          cfg.Locked,
		Opacity:         cfg.Opacity,
		View:            cfg.View,
		StatusFilter:    cfg.StatusFilter,
		Mode:            cfg.Mode,
		DrawerWidth:     cfg.DrawerWidth,
		FontSize:        cfg.FontSize,
		ThemeMode:       cfg.ThemeMode,
		ShowCompleted:   cfg.ShowCompleted,
		X:               cfg.X,
		Y:               cfg.Y,
		Width:           cfg.Width,
		Height:          cfg.Height,
		HasBounds:       cfg.HasBounds,
		CreateX:           cfg.CreateX,
		CreateY:           cfg.CreateY,
		CreateWidth:       cfg.CreateWidth,
		CreateHeight:      cfg.CreateHeight,
		HasCreateBounds:   cfg.HasCreateBounds,
		DispatchX:         cfg.DispatchX,
		DispatchY:         cfg.DispatchY,
		DispatchWidth:     cfg.DispatchWidth,
		DispatchHeight:    cfg.DispatchHeight,
		HasDispatchBounds: cfg.HasDispatchBounds,
		ColorMode:         colorMode,
	}
}

func (s *Service) resolveSourceMediaHint(ctx context.Context, taskID, mediaID, remoteID, remoteURL, name, blobSHA256 string) (scheduler.SourceMediaLookupHint, string) {
	hint := scheduler.SourceMediaLookupHint{
		RemoteID:   strings.TrimSpace(remoteID),
		RemoteURL:  strings.TrimSpace(remoteURL),
		Name:       strings.TrimSpace(name),
		BlobSHA256: strings.ToLower(strings.TrimSpace(blobSHA256)),
	}
	cacheMediaID := strings.TrimSpace(mediaID)
	if s == nil || s.store == nil || strings.TrimSpace(taskID) == "" {
		return hint, cacheMediaID
	}
	tk, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || tk == nil || len(tk.SourceMedia) == 0 {
		return hint, cacheMediaID
	}
	normID := strings.TrimSpace(mediaID)
	normCanon := sources.CanonicalDingTalkMediaKey(normID)
	hintCanon := sources.CanonicalDingTalkMediaKey(hint.RemoteID)
	var matched *domain.SourceMedia
	for i := range tk.SourceMedia {
		sm := &tk.SourceMedia[i]
		smCanon := sources.CanonicalDingTalkMediaKey(sm.RemoteID)
		if (normID != "" && (sm.ID == normID || sm.RemoteID == normID || sm.RemoteURL == normID || (sm.BlobSHA256 != "" && strings.EqualFold(strings.TrimSpace(sm.BlobSHA256), normID)))) ||
			(normCanon != "" && smCanon != "" && smCanon == normCanon) ||
			(hint.RemoteID != "" && (sm.RemoteID == hint.RemoteID || sm.ID == hint.RemoteID || (hintCanon != "" && smCanon != "" && smCanon == hintCanon))) ||
			(hint.RemoteURL != "" && sm.RemoteURL == hint.RemoteURL) ||
			(hint.BlobSHA256 != "" && strings.EqualFold(strings.TrimSpace(sm.BlobSHA256), hint.BlobSHA256)) {
			matched = sm
			break
		}
	}
	if matched == nil {
		for i := range tk.SourceMedia {
			sm := &tk.SourceMedia[i]
			if (normID != "" && strings.TrimSpace(sm.Name) != "" && strings.EqualFold(strings.TrimSpace(sm.Name), normID)) ||
				(hint.Name != "" && strings.TrimSpace(sm.Name) != "" && strings.EqualFold(strings.TrimSpace(sm.Name), hint.Name)) {
				matched = sm
				break
			}
		}
	}
	if matched != nil {
		if strings.TrimSpace(matched.ID) != "" {
			cacheMediaID = strings.TrimSpace(matched.ID)
		}
		if hint.RemoteID == "" {
			hint.RemoteID = strings.TrimSpace(matched.RemoteID)
		}
		if hint.RemoteURL == "" {
			hint.RemoteURL = strings.TrimSpace(matched.RemoteURL)
		}
		if hint.Name == "" {
			hint.Name = strings.TrimSpace(matched.Name)
		}
		if hint.BlobSHA256 == "" {
			hint.BlobSHA256 = strings.ToLower(strings.TrimSpace(matched.BlobSHA256))
		}
	}
	return hint, cacheMediaID
}

func buildPeerSourceMediaPayload(taskID, mediaID, syncKey string, thumb bool, hint scheduler.SourceMediaLookupHint) map[string]any {
	payload := map[string]any{
		"taskId":  taskID,
		"mediaId": mediaID,
		"thumb":   thumb,
	}
	if syncKey != "" {
		payload["syncKey"] = syncKey
	}
	if hint.RemoteID != "" {
		payload["remoteId"] = hint.RemoteID
	}
	if hint.RemoteURL != "" {
		payload["remoteUrl"] = hint.RemoteURL
	}
	if hint.Name != "" {
		payload["name"] = hint.Name
	}
	if hint.BlobSHA256 != "" {
		payload["blobSha256"] = hint.BlobSHA256
	}
	return payload
}
