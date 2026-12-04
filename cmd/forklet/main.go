package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/app/singleinstance"
	"github.com/vivaui/viva/gfx"

	"github.com/bitwool/forklet/internal/core"
	"github.com/bitwool/forklet/internal/store"
	"github.com/bitwool/forklet/internal/supervisor"
	fui "github.com/bitwool/forklet/internal/ui"
)

const appInstanceID = "dev.forklet.app"

func init() {
	// macOS Cocoa requires Viva's event loop to start on the OS main thread.
	runtime.LockOSThread()
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func main() {
	startBackground := hasFlag(os.Args[1:], "--background")

	var (
		appMu       sync.Mutex
		runningApp  *app.Application
		mainWin     *app.Window
		view        *fui.ForkletUI
		pendingShow atomic.Bool
	)

	showMainWindow := func() {
		appMu.Lock()
		application := runningApp
		win := mainWin
		uiView := view
		appMu.Unlock()
		if application == nil || win == nil {
			pendingShow.Store(true)
			return
		}
		application.Post(func() {
			if !win.Closed() {
				if uiView != nil {
					uiView.Refresh()
				}
				win.Show()
			}
		})
	}

	// Single-instance claim: if another copy is already running, hand args to it and exit cleanly.
	// Skip claiming under custom FORKLET_DATA_DIR so isolated test/dev instances can coexist.
	if os.Getenv("FORKLET_DATA_DIR") == "" {
		claim, primary, err := singleinstance.SingleInstance(appInstanceID, os.Args[1:], func(args []string) {
			if !hasFlag(args, "--background") {
				showMainWindow()
			}
		})
		if err == nil {
			if !primary {
				return
			}
			defer claim.Close()
		}
	}

	paths, err := store.ResolvePaths()
	if err != nil {
		log.Fatalf("resolve paths: %v", err)
	}
	if err := paths.Ensure(); err != nil {
		log.Fatalf("ensure paths: %v", err)
	}
	instanceLock, err := core.AcquireInstanceLock(paths.RuntimeDir)
	if err != nil {
		log.Fatalf("%v", err)
	}
	defer instanceLock.Release()

	expectedSHA := core.PinnedDarwinArm64SHA256
	if os.Getenv("FORKLET_SKIP_SHA256") == "1" {
		expectedSHA = ""
	}

	sup, err := supervisor.New(supervisor.Options{
		Paths:          paths,
		MihomoBin:      store.ResolveMihomoBinary(),
		ExpectedSHA256: expectedSHA,
	})
	if err != nil {
		log.Fatalf("init supervisor: %v", err)
	}
	defer sup.Stop()

	var quitting atomic.Bool
	quitApp := func() {
		quitting.Store(true)
		appMu.Lock()
		application := runningApp
		appMu.Unlock()
		if application != nil {
			application.Quit()
		}
	}

	// Ensure clean shutdown on SIGINT / SIGTERM so no orphan core process or listener remains.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		quitting.Store(true)
		sup.Stop()
		instanceLock.Release()
		os.Exit(0)
	}()

	var inv app.Invalidator
	var canvas gfx.Canvas
	appMu.Lock()
	view = fui.New(sup, &inv)
	appMu.Unlock()

	err = app.RunApplication(func(application *app.Application) error {
		hasTray := false
		_, trayErr := application.AddStatusItem(app.StatusItemConfig{
			Tooltip: "Forklet — 多订阅固定端口",
			Icon:    buildStatusIcon(),
			OnClick: func(app.StatusClick) {
				showMainWindow()
			},
			Menu: func() []app.MenuItem {
				return buildTrayMenu(sup, showMainWindow, quitApp)
			},
		})
		if trayErr == nil {
			hasTray = true
		} else if !errors.Is(trayErr, app.ErrNoStatusArea) {
			log.Printf("add status item: %v", trayErr)
		}

		cfg := view.BuildAppConfig()
		if hasTray {
			cfg.OnCloseRequest = func(allow func()) {
				if quitting.Load() {
					allow()
					return
				}
				appMu.Lock()
				win := mainWin
				appMu.Unlock()
				if win != nil {
					win.Hide()
				}
			}
		}

		win, err := application.OpenWindow(cfg, &canvas)
		if err != nil {
			return err
		}

		appMu.Lock()
		runningApp = application
		mainWin = win
		appMu.Unlock()

		view.Refresh()

		// Start supervisor after OpenWindow so Invalidator is open and never drops early notifications.
		go func() {
			_ = sup.Start(context.Background())
		}()

		if startBackground && hasTray && !pendingShow.Load() {
			win.Hide()
		}
		return nil
	})
	sup.Stop()
	instanceLock.Release()
	if err != nil {
		log.Fatal(err)
	}
}
