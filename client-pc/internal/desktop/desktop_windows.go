//go:build windows

package desktop

import (
	"context"
	"io/fs"
	"os"
	"runtime"
	"sync/atomic"
	"syscall"
	"unsafe"

	"fyne.io/systray"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	windowsoptions "github.com/wailsapp/wails/v2/pkg/options/windows"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"hsync/client-pc/internal/tray"
	"hsync/client-pc/internal/uiassets"
)

type desktopApp struct {
	svc      *Service
	ctx      context.Context
	quitting atomic.Bool
	trayDone chan struct{}
}

// Run starts the Wails desktop application.
func Run(opts Options) error {
	hideConsoleIfOwned()

	svc := NewService(opts.Version, opts.ConfigPath)
	app := &desktopApp{svc: svc, trayDone: make(chan struct{})}
	assets, err := fs.Sub(uiassets.FS, "dist")
	if err != nil {
		return err
	}
	return wails.Run(&options.App{
		Title:             "hsync",
		Width:             1000,
		Height:            720,
		MinWidth:          880,
		MinHeight:         600,
		StartHidden:       opts.StartHidden,
		HideWindowOnClose: true,
		BackgroundColour:  &options.RGBA{R: 15, G: 18, B: 25, A: 255},
		AssetServer:       &assetserver.Options{Assets: assets},
		Windows:           &windowsoptions.Options{Theme: windowsoptions.Dark},
		OnStartup: func(ctx context.Context) {
			app.ctx = ctx
			svc.SetContext(ctx)
			svc.Start()
			app.startTray()
		},
		OnBeforeClose: func(ctx context.Context) bool {
			if app.quitting.Load() {
				return false
			}
			wailsruntime.WindowHide(ctx)
			return true
		},
		OnShutdown: func(ctx context.Context) {
			app.quitting.Store(true)
			svc.Stop()
			systray.Quit()
		},
		Bind: []interface{}{svc},
	})
}

// SetContext stores the Wails runtime context for dialogs.
func (s *Service) SetContext(ctx context.Context) { s.ctx = ctx }

// PickDirectory opens the native folder picker. A non-existent default
// directory is ignored instead of failing the dialog.
func (s *Service) PickDirectory(current string) (string, error) {
	return wailsruntime.OpenDirectoryDialog(s.ctx, wailsruntime.OpenDialogOptions{
		Title:            "选择本地同步目录",
		DefaultDirectory: existingDirOrEmpty(current),
	})
}

func existingDirOrEmpty(dir string) string {
	if dir == "" {
		return ""
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

func (a *desktopApp) startTray() {
	go func() {
		// The Windows tray message loop must stay on one OS thread.
		runtime.LockOSThread()
		systray.Run(func() {
			systray.SetIcon(tray.Icon())
			systray.SetTitle("hsync")
			systray.SetTooltip("hsync 同步")

			// 左键单击托盘图标打开主界面；右键仍弹出菜单（默认行为）。
			systray.SetOnTapped(func() {
				wailsruntime.WindowShow(a.ctx)
			})

			mShow := systray.AddMenuItem("打开主界面", "Show hsync")
			mSync := systray.AddMenuItem("立即同步", "Sync now")
			mPause := systray.AddMenuItem("暂停同步", "Pause")
			mResume := systray.AddMenuItem("恢复同步", "Resume")
			systray.AddSeparator()
			mOpen := systray.AddMenuItem("打开本地目录", "Open sync folder")
			mQuit := systray.AddMenuItem("退出", "Quit")

			go func() {
				for {
					select {
					case <-a.trayDone:
						return
					case <-mShow.ClickedCh:
						wailsruntime.WindowShow(a.ctx)
					case <-mSync.ClickedCh:
						if a.svc.currentEngine() != nil {
							_ = a.svc.Rescan()
						}
					case <-mPause.ClickedCh:
						_ = a.svc.Pause()
					case <-mResume.ClickedCh:
						_ = a.svc.Resume()
					case <-mOpen.ClickedCh:
						_ = a.svc.OpenSyncFolder("")
					case <-mQuit.ClickedCh:
						a.quit()
					}
				}
			}()
		}, func() {
			close(a.trayDone)
		})
	}()
}

func (a *desktopApp) quit() {
	if a.quitting.Swap(true) {
		return
	}
	a.svc.Stop()
	systray.Quit()
	if a.ctx != nil {
		wailsruntime.Quit(a.ctx)
	}
}

// hideConsoleIfOwned hides the console window created when the GUI is
// double-clicked from Explorer, while keeping the terminal intact when the
// executable is started from a shell.
func hideConsoleIfOwned() {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	user32 := syscall.NewLazyDLL("user32.dll")
	getProcessList := kernel32.NewProc("GetConsoleProcessList")
	getWindow := kernel32.NewProc("GetConsoleWindow")
	showWindow := user32.NewProc("ShowWindow")

	var pids [2]uint32
	n, _, _ := getProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), 2)
	if n != 1 {
		return
	}
	hwnd, _, _ := getWindow.Call()
	if hwnd == 0 {
		return
	}
	const swHide = 0
	showWindow.Call(hwnd, swHide)
}
