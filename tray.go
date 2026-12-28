package main

import (
	_ "embed"
	"log"
	"math"
	"runtime"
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
		if err != nil {
			if runtime.GOOS != "linux" {
				result = err
				mygo.App.Quit()
				return
			}
			log.Printf("Tray unavailable: %v", err)
			showLogs()
		} else {
			mygo.App.OnWillQuit(func(*mygo.QuitEvent) { tray.Destroy() })
			tray.OnClick(showLogs)
			if runtime.GOOS == "linux" {
				// Some AppIndicator hosts only offer a menu, not a click event.
				tray.SetMenu(mygo.NewMenu([]*mygo.MenuItem{{Label: "查看日志", Click: func(*mygo.MenuItem, *mygo.Window) { showLogs() }}}))
			}
		}
		go func() {
			err := run(player, dir, b)
			mygo.RunOnMain(func() {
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
