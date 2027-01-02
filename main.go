package main

import (
	"context"
	"crypto/ed25519"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/app"
	"starhelm/internal/buildinfo"
	"starhelm/internal/codereview"
	"starhelm/internal/connect"
	"starhelm/internal/connectproto"
	"starhelm/internal/desktop"
	"starhelm/internal/domain"
	"starhelm/internal/mcpserver"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	synceng "starhelm/internal/sync"
	"starhelm/internal/sysutil"
)

//go:embed ui
var embeddedUI embed.FS

const mainWindowBoundsKVKey = "main_window_bounds_v1"

func main() {
	isMCP := false
	for _, a := range os.Args[1:] {
		if a == "--mcp" {
			isMCP = true
			break
		}
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "StarHelm:", err)
		if !isMCP {
			showFatalDialog("星舵 · StarHelm", err.Error())
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	// On macOS/Linux GUI launches (.app bundle), hydrate login-shell PATH + Homebrew/nvm/local tool dirs
	// before probing CLIs or spawning MCP/agent subprocesses.
	sysutil.HydrateUserPATH()
	// Suppress detached CLI background auto-updaters (e.g. `agy.exe --bg-updater`) across all child
	// processes so Windows GUI launches never flash Windows Terminal windows on WinSta0\Default.
	if os.Getenv("AGY_CLI_DISABLE_AUTO_UPDATE") == "" {
		_ = os.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "true")
	}
	if os.Getenv("DISABLE_AUTOUPDATER") == "" {
		_ = os.Setenv("DISABLE_AUTOUPDATER", "1")
	}
	if os.Getenv("DISABLE_AUTO_UPDATE") == "" {
		_ = os.Setenv("DISABLE_AUTO_UPDATE", "true")
	}

	var dataOverride string
	var isAutostart bool
	var noAutostartSync bool
	var isMCPMode bool
	var waitRelaunch bool
	var extraAutostartArgs []string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--mcp":
			isMCPMode = true
		case "--autostart":
			isAutostart = true
		case "--no-autostart-sync":
			noAutostartSync = true
		case "--wait-relaunch":
			waitRelaunch = true
		case "--data-dir":
			if i+1 < len(args) {
				dataOverride = args[i+1]
				extraAutostartArgs = []string{"--data-dir", dataOverride}
				noAutostartSync = true // Isolated data-dir launches must not mutate the user's real autostart key
				i++
			}
		}
	}

	root, err := buildinfo.ResolveDataRoot(dataOverride)
	if err != nil {
		return err
	}
	if isMCPMode {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		return mcpserver.RunStdio(ctx, root, os.Stdin, os.Stdout)
	}

	ctrl := desktop.NewController()
	var single *desktop.SingleInstance
	var alreadyRunning bool
	if waitRelaunch {
		deadline := time.Now().Add(15 * time.Second)
		for {
			single, alreadyRunning, err = desktop.AcquireSingleInstanceWithWake(root, ctrl.ShowAndFocus, true)
			if err != nil || !alreadyRunning || time.Now().After(deadline) {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	} else {
		single, alreadyRunning, err = desktop.AcquireSingleInstanceWithWake(root, ctrl.ShowAndFocus, false)
	}
	if err != nil {
		return err
	}
	if alreadyRunning {
		return nil
	}
	defer single.Close()

	st, err := store.Open(root)
	if err != nil {
		return err
	}
	var closeStoreOnce sync.Once
	closeStore := func() {
		closeStoreOnce.Do(func() {
			_ = st.Close()
		})
	}
	defer closeStore()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	cfg, err := st.LoadSettings(ctx)
	if err != nil {
		return err
	}
	// First launch: enable autostart + silent-to-tray by default (skip in portable mode to keep host zero-footprint)
	if !cfg.AutostartInitDone {
		initOK := true
		if cfg.AutostartEnabled && !noAutostartSync && !buildinfo.IsPortable() {
			if err := desktop.SetAutostart(true, cfg.AutostartSilent, extraAutostartArgs); err != nil {
				initOK = false
			}
		}
		if initOK {
			cfg.AutostartInitDone = true
			_ = st.SaveSettings(ctx, cfg)
		}
	}

	pr := probe.New()
	sy := sources.NewSyncer(st)
	reg := agents.NewRegistry()
	var connMgr *connect.Manager
	emitAll := func(ev string, payload any) {
		ctrl.PushEvent(ev, payload)
		if connMgr != nil {
			connMgr.NotifyMobileEvent(context.Background(), ev, payload)
		}
	}
	sched := scheduler.New(st, pr, sy, reg, ctrl, emitAll)
	ctrl.SetOnVisibilityRestored(sched.ClearSentScreenHashes)
	if waitRelaunch && desktop.CheckDesktopPrivilegeNotice() != nil {
		desktop.MarkRelaunchDidNotElevate()
	}
	sched.SetPrivilegeNoticeProvider(desktop.CheckDesktopPrivilegeNotice)
	crMgr := codereview.NewManager(codereview.Options{
		Store:      st,
		StationsFn: sched.StationProbesSnapshot,
		EmitFn:     emitAll,
		NotifyFn: func(title, body string) {
			sched.NotifyWithSound(context.Background(), title, body, "attention")
			if connMgr != nil {
				go connMgr.NotifyCodeReviewAlert(context.Background(), title, body)
			}
		},
	})
	sched.SetCodeReviewStatsProvider(crMgr.SummaryStats)
	svc := app.NewService(st, sched, ctrl, extraAutostartArgs, noAutostartSync || buildinfo.IsPortable())
	svc.SetCodeReviewManager(crMgr)
	connMgr = connect.NewManager(connect.Options{
		Store:    st,
		RPCFn:    svc.Call,
		SnapFn:   sched.Snapshot,
		ScreenFn: sched.GetLiveOrStoredScreenReadOnly,
		EmitFn: func(ev string, payload any) {
			ctrl.PushEvent(ev, payload)
		},
	})
	sched.SetConnectStatusProvider(connMgr.Status)
	connMgr.SetOnRemoteWatchChanged(sched.SetRemoteWatchedTasks)
	svc.SetConnectManager(connMgr)

	var syncEng *synceng.Engine
	syncEng = synceng.NewEngine(synceng.EngineOptions{
		Store: st,
		EmitFn: func(ev string, payload any) {
			if ev == "state:changed" {
				sched.EmitStateChanged()
				return
			}
			emitAll(ev, payload)
		},
		OnMembersChanged: func(mCtx context.Context, grp domain.SyncSpaceGroup) {
			connMgr.SyncSpaceMembers(mCtx, grp)
		},
		OnHotOpsPush: func(hCtx context.Context, ops []domain.SyncOp) {
			connMgr.PushHotOpsToPeers(hCtx, ops)
		},
		LocalRoutesProvider:    connMgr.LocalRouteURLs,
		ConnectEnabledProvider: connMgr.IsEnabled,
		OnDualRunConflict: func(cCtx context.Context, res synceng.DualRunResolution) {
			selfID := syncEng.SelfHostID()
			if res.Winner.OwnerHostID == selfID {
				return
			}
			for _, loser := range res.Losers {
				if loser.OwnerHostID == selfID && loser.RunID != "" {
					sched.PauseTaskForSyncConflict(cCtx, loser.RunID, res.Winner.OwnerHostName)
				}
			}
		},
		OnRemoteChanges: func(rCtx context.Context, summary store.RemoteSyncChangeSummary) {
			sched.InvalidateAutomationsCache()
			if summary.SplitJobsChanged {
				sched.ReloadSplitJobsFromStore(rCtx)
			}
			if summary.HasPendingScheduleOrShelve {
				sched.MarkPendingTaskSchedules()
			}
			if summary.DingTalkVoiceChanged {
				sched.InvalidateDingTalkVoiceCache()
			}
			if summary.SettingsChanged {
				svc.InvalidateCalendarHolidaysCache()
				sched.RefreshCustomStationsFast(rCtx)
				sched.ReconcileDingTalk(rCtx)
			}
			for _, tid := range summary.TerminatedTaskIDs {
				sched.AbortLocalRunIfActive(rCtx, tid)
			}
		},
		OnRemoteUpdateCommand: func(rCtx context.Context, cmd domain.RemoteUpdateCommand) {
			svc.HandleRemoteUpdateCommand(rCtx, cmd)
		},
	})
	_ = syncEng.Init(ctx)
	sched.SetSyncCoordinator(syncEng)
	sched.SetAttachmentHydrator(syncEng.EnsureAttachmentLocal)
	sched.SetBlobTransfer(syncEng.UploadBlob, syncEng.DownloadBlob)
	crMgr.SetSyncCoordinator(syncEng)
	connMgr.SetSyncCoordinator(syncEng)
	connMgr.SetOnMobileDevicePaired(func(pCtx context.Context, dev domain.PairedMobileDevice) {
		if !syncEng.IsEnabled() || strings.TrimSpace(dev.DevicePubKey) == "" {
			return
		}
		go func() {
			aCtx, aCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer aCancel()
			memberHostID := dev.ID
			if pubB, err := connectproto.DecodeB64(dev.DevicePubKey); err == nil && len(pubB) == ed25519.PublicKeySize {
				memberHostID = connectproto.DeriveHostID(ed25519.PublicKey(pubB))
			}
			_, _ = syncEng.ApproveJoinMember(aCtx, domain.SyncGroupMember{
				HostID:   memberHostID,
				HostName: dev.Name,
				Role:     domain.SyncRoleMobileClient,
				PubKey:   dev.DevicePubKey,
			})
		}()
	})
	svc.SetSyncEngine(syncEng)
	if !syncEng.IsEnabled() {
		// Single-PC mode: recover any persisted crashed/interrupted active tasks synchronously (<1ms SQLite-only pass)
		// BEFORE the window opens so user dispatch/resume during initial CLI probing can never race recovery.
		sched.RecoverOnStartup(ctx)
	}

	// Non-blocking startup bootstrap, initial source sync & periodic background watchdog
	// so the native window & Astrolabe boot splash open IMMEDIATELY (<500ms) instead of blocking 8s on CLI probes!
	var bgWG sync.WaitGroup
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		var subWG sync.WaitGroup
		defer subWG.Wait()
		// Start LAN/Relay Connect and calendar holiday loops immediately BEFORE the 6s initial SyncOnce gate
		// so Connect & local startup never stall when Relay/WebDAV is slow at boot.
		subWG.Add(2)
		go func() {
			defer subWG.Done()
			connMgr.RunLoop(ctx)
		}()
		go func() {
			defer subWG.Done()
			svc.RunCalendarHolidaysLoop(ctx)
		}()

		if syncEng.IsEnabled() {
			// Multi-host mode: pull peer CRDT ops FIRST (bounded 6s) BEFORE RecoverOnStartup, Bootstrap,
			// SyncSourcesBackground, and crMgr.RunLoop so restarting PCs see remote completions, host ownership,
			// and postponed due dates before mutating local task/review state or polling Dida365 / Yunxiao.
			initSyncCtx, initCancel := context.WithTimeout(ctx, 6*time.Second)
			_ = syncEng.SyncOnce(initSyncCtx)
			initCancel()
			if ctx.Err() != nil {
				return
			}
			sched.RecoverOnStartup(ctx)
		}
		subWG.Add(1)
		go func() {
			defer subWG.Done()
			syncEng.RunLoop(ctx)
		}()

		pathWaitCtx, pathWaitCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		sysutil.WaitUserPATHHydrated(pathWaitCtx)
		pathWaitCancel()

		if err := sched.Bootstrap(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "StarHelm bootstrap:", err)
		}
		if ctx.Err() == nil {
			subWG.Add(3)
			go func() {
				defer subWG.Done()
				// On a brand-new install still inside Onboarding, skip eager external source syncing until configured.
				if curCfg, cErr := st.LoadSettings(ctx); cErr == nil && curCfg.OnboardingCompleted {
					sched.SyncSourcesBackground(ctx)
				}
			}()
			go func() {
				defer subWG.Done()
				sched.RunBackgroundLoops(ctx)
			}()
			go func() {
				defer subWG.Done()
				crMgr.RunLoop(ctx)
			}()
		}
	}()

	single.SetRPCHandler(svc.Call)
	uiFS, err := fs.Sub(embeddedUI, "ui")
	if err != nil {
		return err
	}

	startSilent := isAutostart && cfg.AutostartSilent
	closeToTray := cfg.CloseToTray
	if desktop.IsDesktopUIPIBlocked() {
		// Tray icon registration is blocked by Windows UIPI when StarHelm is lower integrity than explorer.exe;
		// disable CloseToTray so closing the window never leaves the app hidden with no tray icon.
		closeToTray = false
	}
	doneRun := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			ctrl.ForceQuit()
		case <-doneRun:
		}
	}()
	var shutdownOnce sync.Once
	runShutdown := func(sessionEnding bool) {
		shutdownOnce.Do(func() {
			// Single-instance mutex stays held until LIFO defers finish after bgWG.Wait() and closeStore(),
			// preventing a relaunching instance from opening SQLite concurrently during teardown.
			crMgr.Close()
			if sessionEnding {
				// Windows WM_ENDSESSION grants ~5s before forced termination: run PrepareQuit and
				// FlushPendingOps in parallel within a shared 2.8s budget, then close SQLite before returning.
				endCtx, endCancel := context.WithTimeout(context.Background(), 2800*time.Millisecond)
				var endWG sync.WaitGroup
				endWG.Add(2)
				go func() {
					defer endWG.Done()
					sched.PrepareQuit(endCtx, true)
				}()
				go func() {
					defer endWG.Done()
					_ = syncEng.FlushPendingOps(endCtx)
				}()
				endWG.Wait()
				endCancel()
				syncEng.Close()
				connMgr.Close()
				cancel()
				closeStore()
				return
			}
			// Run PrepareQuit (draining remoteWBWG) and FlushPendingOps BEFORE connMgr.Close()
			// so LAN hot-op push remains active during shutdown flush.
			quitCtx, quitCancel := context.WithTimeout(context.Background(), 6*time.Second)
			sched.PrepareQuit(quitCtx, true)
			quitCancel()
			flushCtx, flushCancel := context.WithTimeout(context.Background(), 4*time.Second)
			_ = syncEng.FlushPendingOps(flushCtx)
			flushCancel()
			syncEng.Close()
			connMgr.Close()
			cancel()
		})
	}
	var mainBounds desktop.MainWindowBounds
	if raw, kvErr := st.GetKV(ctx, mainWindowBoundsKVKey); kvErr == nil && strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &mainBounds)
	}
	wCfg := domain.NormalizeDesktopWidgetConfig(cfg.DesktopWidget)
	runErr := ctrl.Run(uiFS, desktop.Options{
		StartSilent:        startSilent,
		CloseToTray:        closeToTray,
		MinimizeToTray:     cfg.MinimizeToTray,
		GlassEnabled:       cfg.GlassEnabled,
		BlurStrength:       cfg.BlurStrength,
		ColorMode:          cfg.ColorMode,
		QuickCaptureHotkey: cfg.QuickCaptureHotkey,
		MainBounds:         mainBounds,
		OnMainBounds: func(b desktop.MainWindowBounds) {
			if !b.HasBounds {
				return
			}
			raw, mErr := json.Marshal(b)
			if mErr != nil {
				return
			}
			wCtx, wCancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
			defer wCancel()
			_ = st.SetKV(wCtx, mainWindowBoundsKVKey, string(raw))
		},
		Widget: desktop.WidgetOptions{
			Enabled:         wCfg.Enabled,
			PinMode:         wCfg.PinMode,
			Locked:          wCfg.Locked,
			Opacity:         wCfg.Opacity,
			View:            wCfg.View,
			StatusFilter:    wCfg.StatusFilter,
			Mode:            wCfg.Mode,
			DrawerWidth:     wCfg.DrawerWidth,
			FontSize:        wCfg.FontSize,
			ThemeMode:       wCfg.ThemeMode,
			ShowCompleted:   wCfg.ShowCompleted,
			X:               wCfg.X,
			Y:               wCfg.Y,
			Width:           wCfg.Width,
			Height:          wCfg.Height,
			HasBounds:       wCfg.HasBounds,
			CreateX:           wCfg.CreateX,
			CreateY:           wCfg.CreateY,
			CreateWidth:       wCfg.CreateWidth,
			CreateHeight:      wCfg.CreateHeight,
			HasCreateBounds:   wCfg.HasCreateBounds,
			DispatchX:         wCfg.DispatchX,
			DispatchY:         wCfg.DispatchY,
			DispatchWidth:     wCfg.DispatchWidth,
			DispatchHeight:    wCfg.DispatchHeight,
			HasDispatchBounds: wCfg.HasDispatchBounds,
			ColorMode:         cfg.ColorMode,
		},
		OnSyncTray: func() { sched.SyncSources(ctx) },
		OnToggleDND: func() {
			if _, err := st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
				c.DNDEnabled = !c.DNDEnabled
				return nil
			}); err == nil {
				ctrl.PushEvent("state:changed", nil)
			}
		},
		OnToggleWidget: func() {
			_, _ = svc.Call(ctx, "toggleDesktopWidget", nil)
		},
		OnWidgetBounds: func(x, y, w, h int) {
			wCtx, wCancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
			defer wCancel()
			_, _ = st.UpdateSettings(wCtx, func(c *domain.AppSettings) error {
				n := domain.NormalizeDesktopWidgetConfig(c.DesktopWidget)
				n.X = x
				n.Y = y
				n.Width = w
				n.Height = h
				n.HasBounds = true
				n = domain.NormalizeDesktopWidgetConfig(&n)
				c.DesktopWidget = &n
				return nil
			})
		},
		OnWidgetDetailWidth: func(width int) {
			wCtx, wCancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
			defer wCancel()
			_, _ = st.UpdateSettings(wCtx, func(c *domain.AppSettings) error {
				n := domain.NormalizeDesktopWidgetConfig(c.DesktopWidget)
				n.DrawerWidth = width
				n = domain.NormalizeDesktopWidgetConfig(&n)
				c.DesktopWidget = &n
				return nil
			})
		},
		OnWidgetCreateBounds: func(x, y, w, h int) {
			wCtx, wCancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
			defer wCancel()
			_, _ = st.UpdateSettings(wCtx, func(c *domain.AppSettings) error {
				n := domain.NormalizeDesktopWidgetConfig(c.DesktopWidget)
				n.CreateX = x
				n.CreateY = y
				n.CreateWidth = w
				n.CreateHeight = h
				n.HasCreateBounds = true
				n = domain.NormalizeDesktopWidgetConfig(&n)
				c.DesktopWidget = &n
				return nil
			})
		},
		OnWidgetDispatchBounds: func(x, y, w, h int) {
			wCtx, wCancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
			defer wCancel()
			_, _ = st.UpdateSettings(wCtx, func(c *domain.AppSettings) error {
				n := domain.NormalizeDesktopWidgetConfig(c.DesktopWidget)
				n.DispatchX = x
				n.DispatchY = y
				n.DispatchWidth = w
				n.DispatchHeight = h
				n.HasDispatchBounds = true
				n = domain.NormalizeDesktopWidgetConfig(&n)
				c.DesktopWidget = &n
				return nil
			})
		},
		OnWidgetClosed: func() {
			_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
				n := domain.NormalizeDesktopWidgetConfig(c.DesktopWidget)
				n.Enabled = false
				c.DesktopWidget = &n
				return nil
			})
			ctrl.PushEvent("state:changed", nil)
		},
		OnBeforeExit: func() bool {
			return sched.ActiveCountFast() == 0
		},
		OnSessionEnding: func() {
			runShutdown(true)
		},
	}, svc.Call)
	close(doneRun)
	runShutdown(false)
	bgDone := make(chan struct{})
	go func() {
		bgWG.Wait()
		close(bgDone)
	}()
	select {
	case <-bgDone:
	case <-time.After(3 * time.Second):
	}
	return runErr
}
