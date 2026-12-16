//go:build windows

// Package tray provides the Windows notification-area icon and menu.
package tray

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"

	"fyne.io/systray"

	"hsync/client-pc/internal/syncer"
)

// Run starts the tray icon and blocks until the user quits it.
func Run(ctx context.Context, cancel context.CancelFunc, eng *syncer.Engine, configPath string) error {
	onReady := func() {
		systray.SetIcon(Icon())
		systray.SetTitle("hsync")
		systray.SetTooltip(fmt.Sprintf("hsync: %s", eng.Device().Name))

		// 左键单击托盘图标立即同步；右键仍弹出菜单（默认行为）。
		systray.SetOnTapped(func() {
			eng.TriggerAll()
		})

		mSync := systray.AddMenuItem("立即同步", "Sync now")
		systray.AddSeparator()
		mConfig := systray.AddMenuItem("打开配置目录", "Open config folder")
		mQuit := systray.AddMenuItem("退出", "Quit")

		go func() {
			for {
				select {
				case <-ctx.Done():
					systray.Quit()
					return
				case <-mSync.ClickedCh:
					eng.TriggerAll()
				case <-mConfig.ClickedCh:
					openFolder(filepath.Dir(configPath))
				case <-mQuit.ClickedCh:
					cancel()
					systray.Quit()
					return
				}
			}
		}()
	}
	onExit := func() {
		cancel()
	}
	systray.Run(onReady, onExit)
	return nil
}

func openFolder(dir string) {
	_ = exec.Command("explorer", dir).Start()
}
