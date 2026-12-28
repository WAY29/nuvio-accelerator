package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"math"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const appName = "Nuvio Accelerator"

//go:embed tray.png
var trayIcon []byte

func runTray(player, dir string, cfg streamConfig) error {
	b := newBridge(cfg)
	var logs logBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log.SetOutput(&logs)
	log.SetFlags(log.Ltime)
	mygo.App.SetName(appName)
	if runtime.GOOS == "darwin" {
		mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	}
	// Closing the log window releases its UI, not the running player session.
	mygo.App.OnWindowAllClosed(func() {})
	var result error
	mygo.App.WhenReady(func() {
		tray, err := mygo.NewTray(mygo.TrayOptions{
			ID: "nuvio-accelerator", Icon: trayIcon, ToolTip: appName + " · 点击查看日志",
		})
		var window *mygo.Window
		showLogs := func() {
			if window == nil || window.IsDestroyed() {
				window = logWindow(&logs, b)
			} else if window.IsMinimized() {
				window.Restore()
			}
			window.Focus()
		}
		setPlayerPath := func() {
			paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
				Title:       "选择 Nuvio 可执行文件",
				DefaultPath: player,
				ButtonLabel: "选择",
				Message:     "请选择 Nuvio 可执行文件；macOS 也可以选择 Nuvio.app。",
			})
			if err != nil {
				mygo.Dialog.Error("无法选择 Nuvio 路径", err.Error())
				return
			}
			if len(paths) == 0 {
				return
			}
			selected, err := normalizePlayerPath(paths[0])
			if err != nil {
				mygo.Dialog.Error("Nuvio 路径无效", err.Error())
				return
			}
			if err := savePlayerPath(filepath.Join(dir, playerPathFile), selected); err != nil {
				mygo.Dialog.Error("无法保存 Nuvio 路径", err.Error())
				return
			}
			_, _ = mygo.Dialog.Message(mygo.MessageOptions{
				Type:    mygo.MessageInfo,
				Title:   appName,
				Message: "Nuvio 路径已保存。",
				Detail:  "请重启加速器后生效。\n" + selected,
				Buttons: []string{"确定"},
			})
		}
		quit := func() {
			confirmation, err := mygo.Dialog.Message(mygo.MessageOptions{
				Type:               mygo.MessageQuestion,
				Title:              appName,
				Message:            "确定要退出加速器和 Nuvio 吗？",
				Detail:             "退出后，被加速器 Hook 的 Nuvio 将无法继续播放。",
				Buttons:            []string{"取消", "退出"},
				DefaultButton:      0,
				CancelButton:       0,
				DestructiveButtons: []int{1},
			})
			if err != nil {
				log.Printf("Exit confirmation: %v", err)
				return
			}
			if confirmation.Button == 1 {
				mygo.App.Quit()
			}
		}
		menu := mygo.NewMenu([]*mygo.MenuItem{
			{Label: "设置 Nuvio 路径", Click: func(*mygo.MenuItem, *mygo.Window) { setPlayerPath() }},
			{Label: "退出", Click: func(*mygo.MenuItem, *mygo.Window) { quit() }},
		})
		mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
			cancel()
			if tray != nil {
				tray.Destroy()
			}
		})
		if err != nil {
			if runtime.GOOS != "linux" {
				result = err
				mygo.App.Quit()
				return
			}
			log.Printf("Tray unavailable: %v", err)
			showLogs()
		} else {
			tray.OnClick(showLogs)
			if runtime.GOOS == "linux" {
				// Some AppIndicator hosts only offer a menu, not a click event.
				menu.Insert(0, &mygo.MenuItem{Label: "查看日志", Click: func(*mygo.MenuItem, *mygo.Window) { showLogs() }})
				menu.Insert(1, mygo.Separator())
				tray.SetMenu(menu)
			} else {
				tray.OnRightClick(func() {
					tray.SetMenu(menu)
					tray.PopUpMenu()
					tray.SetMenu(nil)
				})
			}
		}
		go func() {
			err := runContext(ctx, player, dir, b)
			if ctx.Err() != nil {
				return
			}
			mygo.RunOnMain(func() {
				var exit *exec.ExitError
				if err != nil && !errors.As(err, &exit) {
					log.Printf("Nuvio launch failed: %v", err)
					mygo.Dialog.Error("Nuvio 启动失败", err.Error())
					return
				}
				result = err
				mygo.App.Quit()
			})
		}()
	})
	if err := mygo.App.Run(); err != nil {
		return err
	}
	return result
}

func normalizePlayerPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" && strings.EqualFold(filepath.Ext(path), ".app") {
		path = filepath.Join(path, "Contents", "MacOS", "Nuvio")
	}
	if err := requireFile(path); err != nil {
		return "", fmt.Errorf("请选择 Nuvio 可执行文件: %w", err)
	}
	return path, nil
}

func logWindow(logs *logBuffer, b *bridge) *mygo.Window {
	var meter speedMeter
	var scroll ui.ScrollState
	var text string
	var copied bool
	icon, _ := ui.DecodeImage(trayIcon)
	view := ui.View(func(c *ui.Context) {
		theme := c.Theme()
		if current := logs.snapshot(); current != text {
			if scroll.Y >= scroll.MaxY {
				scroll.Y = math.MaxFloat32
			}
			text, copied = current, false
		}
		ui.Column(c).Fill().Padding(20).Gap(14).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Image(c, icon).Width(32).Height(32)
				ui.Text(c, "运行日志").FontSize(20).Bold()
				ui.Spacer(c)
				ui.Textf(c, "并发上限：%d", b.threads).FontSize(13).TextColor(theme.TextMuted)
			})
			ui.Text(c, meter.status(b.live.Load())).FontSize(13)
			ui.TextArea(c.Key("logs"), &text).Label("运行日志").ReadOnly(true).NoWrap().
				Font("Consolas").FontSize(14).LineHeight(1.5).Padding(12).Grow(1).TrackScroll(&scroll)
			ui.Row(c).AlignItems(ui.Center).Gap(12).Children(func() {
				notice := "复制诊断日志时会自动移除播放链接。"
				if copied {
					notice = "已复制日志，未包含播放链接。"
				}
				ui.Text(c, notice).Grow(1).FontSize(12).TextColor(theme.TextMuted)
				if ui.Button(c, "复制诊断日志").Clicked() {
					mygo.Clipboard.WriteText(diagnosticLog(text))
					copied = true
				}
			})
		})
	})
	w := mygo.NewWindow(mygo.WindowOptions{
		Title: appName, Width: 800, Height: 480, MinWidth: 520, MinHeight: 300,
		Content: view,
	})
	if err := w.SetIcon(trayIcon); err != nil {
		log.Printf("Window icon: %v", err)
	}
	logs.onChange(w.Invalidate)
	done := make(chan struct{})
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				w.Invalidate()
			}
		}
	}()
	w.OnClosed(func() { close(done); logs.onChange(nil) })
	return w
}
