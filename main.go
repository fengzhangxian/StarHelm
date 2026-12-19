package main

import (
	"context"
	"crypto/ed25519"
	"embed"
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
		deadline := time.Now().Add(8 * time.Second)
		for {
			single, alreadyRunning, err = desktop.AcquireSingleInstance(root, func() {
				ctrl.ShowAndFocus()
			})
			if err != nil || !alreadyRunning || time.Now().After(deadline) {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	} else {
		single, alreadyRunning, err = desktop.AcquireSingleInstance(root, func() {
			ctrl.ShowAndFocus()
		})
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
	defer st.Close()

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
			connMgr.BroadcastDesktopEvent(ev, payload)
			if mp, ok := payload.(map[string]any); ok {
				tid, _ := mp["taskId"].(string)
				title, _ := mp["title"].(string)
				msg, _ := mp["message"].(string)
				station, _ := mp["station"].(string)
				highRisk, _ := mp["highRisk"].(bool)
				switch ev {
				case "checkpoint:new":
					pTitle, pBody := connect.FormatScenarioPush("checkpoint", title, msg, station, highRisk)
					go connMgr.DispatchPushEvent(context.Background(), "checkpoint", "task", tid, pTitle, pBody)
				case "task:done":
					pTitle, pBody := connect.FormatScenarioPush("task_done", title, msg, station, false)
					go connMgr.DispatchPushEvent(context.Background(), "task_done", "task", tid, pTitle, pBody)
				case "task:failed":
					pTitle, pBody := connect.FormatScenarioPush("task_failed", title, msg, station, false)
					go connMgr.DispatchPushEvent(context.Background(), "task_failed", "task", tid, pTitle, pBody)
				}
			} else if inc, ok := payload.(domain.IncomingTasksPayload); ok && ev == "tasks:incoming" && len(inc.Tasks) > 0 {
				tid, pTitle, pBody := connect.FormatIncomingTasksPush(inc.Tasks)
				if pTitle != "" {
					go connMgr.DispatchPushEvent(context.Background(), "task_incoming", "task", tid, pTitle, pBody)
				}
			}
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
			ctrl.Notify(title, body, false)
			if connMgr != nil {
				pTitle, pBody := connect.FormatScenarioPush("code_review", title, body, "", false)
				go connMgr.DispatchPushEvent(context.Background(), "code_review", "codereview", "", pTitle, pBody)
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
		ScreenFn: sched.GetLiveOrStoredScreenWithSeq,
		EmitFn: func(ev string, payload any) {
			ctrl.PushEvent(ev, payload)
		},
	})
	sched.SetConnectStatusProvider(connMgr.Status)
	svc.SetConnectManager(connMgr)

	var syncEng *synceng.Engine
	syncEng = synceng.NewEngine(synceng.EngineOptions{
		Store: st,
		EmitFn: func(ev string, payload any) {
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
			for _, loser := range res.Losers {
				if loser.OwnerHostID == selfID && loser.RunID != "" {
					sched.PauseTaskForSyncConflict(cCtx, loser.RunID, res.Winner.OwnerHostName)
				}
			}
		},
	})
	_ = syncEng.Init(ctx)
	sched.SetSyncCoordinator(syncEng)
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
	// Recover any persisted crashed/interrupted active tasks synchronously (<1ms SQLite-only pass)
	// BEFORE the window opens so user dispatch/resume during initial CLI probing can never race recovery.
	sched.RecoverOnStartup(ctx)

	// Non-blocking startup bootstrap, initial source sync & periodic background watchdog
	// so the native window & Astrolabe boot splash open IMMEDIATELY (<500ms) instead of blocking 8s on CLI probes!
	var bgWG sync.WaitGroup
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		if err := sched.Bootstrap(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "StarHelm bootstrap:", err)
		}
		if ctx.Err() != nil {
			return
		}
		var subWG sync.WaitGroup
		subWG.Add(5)
		go func() {
			defer subWG.Done()
			// On a brand-new install still inside Onboarding, skip eager external source syncing until configured.
			if curCfg, cErr := st.LoadSettings(ctx); cErr == nil && curCfg.OnboardingCompleted {
				sched.SyncSources(ctx)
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
		go func() {
			defer subWG.Done()
			connMgr.RunLoop(ctx)
		}()
		go func() {
			defer subWG.Done()
			syncEng.RunLoop(ctx)
		}()
		subWG.Wait()
	}()

	single.SetRPCHandler(svc.Call)
	uiFS, err := fs.Sub(embeddedUI, "ui")
	if err != nil {
		return err
	}

	startSilent := isAutostart && cfg.AutostartSilent
	closeToTray := cfg.CloseToTray
	if notice := desktop.CheckDesktopPrivilegeNotice(); notice != nil && notice.Code == "uipi_lower_than_desktop" {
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
	wCfg := domain.NormalizeDesktopWidgetConfig(cfg.DesktopWidget)
	runErr := ctrl.Run(uiFS, desktop.Options{
		StartSilent:        startSilent,
		CloseToTray:        closeToTray,
		MinimizeToTray:     cfg.MinimizeToTray,
		GlassEnabled:       cfg.GlassEnabled,
		BlurStrength:       cfg.BlurStrength,
		ColorMode:          cfg.ColorMode,
		QuickCaptureHotkey: cfg.QuickCaptureHotkey,
		Widget: desktop.WidgetOptions{
			Enabled:       wCfg.Enabled,
			PinMode:       wCfg.PinMode,
			Locked:        wCfg.Locked,
			Opacity:       wCfg.Opacity,
			View:          wCfg.View,
			ShowCompleted: wCfg.ShowCompleted,
			X:             wCfg.X,
			Y:             wCfg.Y,
			Width:         wCfg.Width,
			Height:        wCfg.Height,
			HasBounds:     wCfg.HasBounds,
			ColorMode:     cfg.ColorMode,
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
			_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
				n := domain.NormalizeDesktopWidgetConfig(c.DesktopWidget)
				n.X = x
				n.Y = y
				n.Width = w
				n.Height = h
				n.HasBounds = true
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
	}, svc.Call)
	close(doneRun)
	// Release single-instance mutex & wake loopback immediately once the UI window exits so a relaunch
	// never blocks behind background teardown; bound shutdown to 8s so StarHelm never lingers as a zombie.
	single.Close()
	connMgr.Close()
	crMgr.Close()
	quitCtx, quitCancel := context.WithTimeout(context.Background(), 6*time.Second)
	sched.PrepareQuit(quitCtx, true)
	quitCancel()
	flushCtx, flushCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = syncEng.FlushPendingOps(flushCtx)
	flushCancel()
	cancel()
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
