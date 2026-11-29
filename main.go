package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"sync"

	"starhelm/internal/agents"
	"starhelm/internal/app"
	"starhelm/internal/buildinfo"
	"starhelm/internal/desktop"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

//go:embed ui
var embeddedUI embed.FS

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "StarHelm:", err)
		showFatalDialog("星舵 · StarHelm", err.Error())
		os.Exit(1)
	}
}

func run(args []string) error {
	var dataOverride string
	var isAutostart bool
	var noAutostartSync bool
	var extraAutostartArgs []string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--autostart":
			isAutostart = true
		case "--no-autostart-sync":
			noAutostartSync = true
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

	ctrl := desktop.NewController()
	single, alreadyRunning, err := desktop.AcquireSingleInstance(root, func() {
		ctrl.ShowAndFocus()
	})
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
		if cfg.AutostartEnabled && !noAutostartSync && !buildinfo.IsPortable() {
			_ = desktop.SetAutostart(true, cfg.AutostartSilent, extraAutostartArgs)
		}
		cfg.AutostartInitDone = true
		_ = st.SaveSettings(ctx, cfg)
	}

	pr := probe.New()
	sy := sources.NewSyncer(st)
	reg := agents.NewRegistry()
	sched := scheduler.New(st, pr, sy, reg, ctrl, func(ev string, payload any) {
		ctrl.PushEvent(ev, payload)
	})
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
		subWG.Add(2)
		go func() {
			defer subWG.Done()
			sched.SyncSources(ctx)
		}()
		go func() {
			defer subWG.Done()
			sched.RunBackgroundLoops(ctx)
		}()
		subWG.Wait()
	}()

	svc := app.NewService(st, sched, ctrl, extraAutostartArgs, noAutostartSync)
	uiFS, err := fs.Sub(embeddedUI, "ui")
	if err != nil {
		return err
	}

	startSilent := isAutostart && cfg.AutostartSilent
	doneRun := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			ctrl.ForceQuit()
		case <-doneRun:
		}
	}()
	runErr := ctrl.Run(uiFS, desktop.Options{
		StartSilent:    startSilent,
		CloseToTray:    cfg.CloseToTray,
		MinimizeToTray: cfg.MinimizeToTray,
		GlassEnabled:   cfg.GlassEnabled,
		BlurStrength:   cfg.BlurStrength,
		ColorMode:      cfg.ColorMode,
		OnSyncTray:     func() { sched.SyncSources(ctx) },
		OnToggleDND: func() {
			if _, err := st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
				c.DNDEnabled = !c.DNDEnabled
				return nil
			}); err == nil {
				ctrl.PushEvent("state:changed", nil)
			}
		},
		OnBeforeExit: func() bool {
			return sched.ActiveCountFast() == 0
		},
	}, svc.Call)
	close(doneRun)
	sched.PrepareQuit(context.Background(), true)
	cancel()
	bgWG.Wait()
	return runErr
}
