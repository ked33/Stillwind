package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"sort"
	"time"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

type desktopActions struct {
	TransformMenu                          func([]core.MenuItem, map[string]any) []core.MenuItem
	Start, Stop, Restart, TUN, ToggleProxy func()
	Mode                                   func(string)
	Menu                                   func() []core.MenuItem
	Report                                 func(string)
}

type desktopSession struct {
	app, view  *core.Scope
	actions    desktopActions
	settings   *core.Signal[desktopSettings]
	tray       *desktop.Tray
	running    bool
	frame      desktopFrame
	maximized  bool
	canPersist bool
}

// desktopOptions runs before NSGo opens its main window, so remembered geometry
// and a hidden startup take effect on the first frame.
func desktopOptions() []nsgo.Option {
	if runtime.GOOS != "windows" {
		return nil
	}
	settings, err := readDesktopSettings()
	if err != nil {
		return nil
	}
	var options []nsgo.Option
	if settings.StartHidden {
		options = append(options, nsgo.StartHidden())
	}
	if settings.Frame.Width > 0 {
		options = append(options, nsgo.WindowFrame(nativeDesktopFrame(settings.Frame)))
	}
	if settings.Maximized {
		options = append(options, nsgo.WindowMaximized())
	}
	return options
}

func nativeDesktopFrame(frame desktopFrame) desktop.WindowFrame {
	return desktop.WindowFrame{X: core.Points(frame.X), Y: core.Points(frame.Y),
		Width: core.Points(frame.Width), Height: core.Points(frame.Height), Move: true}
}

// installDesktop requires nsgo.Run(App) with SetMainView; Windows' Root entry
// does not host native tray icons or global shortcuts.
func installDesktop(app, view *core.Scope, actions desktopActions) *desktopSession {
	if runtime.GOOS != "windows" {
		return nil
	}
	settings, err := readDesktopSettings()
	s := &desktopSession{app: app, view: view, actions: actions, frame: settings.Frame, maximized: settings.Maximized, canPersist: err == nil}
	s.settings = core.NewSignalFunc(app, settings, nil)
	s.tray = desktop.NewTray(app, desktop.TrayOptions{Icon: desktopTrayIcon(false), Tooltip: "Stillwind · 核心已停止",
		OnClick: s.toggleWindow, Menu: s.menu})
	if err != nil {
		s.report("无法读取桌面设置：" + err.Error())
	}
	if window := desktop.MainWindow(app); window != nil {
		window.OnClosing(app, func(close *desktop.WindowClosing) {
			if s.settings.Get().CloseToTray && s.tray.Visible() {
				close.Cancel()
				s.persist()
				window.Hide()
			}
		})
	}
	desktop.OnReopen(app, s.showWindow)
	app.Run(func() {
		app.OnQuit(func(context.Context) { s.persist() })
	})
	view.Effect(func() {
		frame := desktop.Frame(view)
		maximized := desktop.Maximized(view)
		if frame.Width >= 320 && frame.Height >= 240 && frame.Width <= 16384 && frame.Height <= 16384 && !maximized && !desktop.FullScreen(view) && !desktop.Minimized(view) {
			s.frame = desktopFrame{float64(frame.X), float64(frame.Y), float64(frame.Width), float64(frame.Height)}
		}
		s.maximized = maximized
	})
	app.Effect(func() {
		if !s.tray.Visible() {
			s.showWindow()
		}
	})
	app.Effect(func() {
		cfg := s.settings.Get()
		level := desktop.WindowLevelNormal
		if cfg.AlwaysOnTop {
			level = desktop.WindowLevelFloating
		}
		desktop.SetWindowLevel(view, level)
		desktop.SetWindowExcludedFromCapture(view, cfg.ExcludeCapture)
		desktop.SetFullScreen(view, cfg.FullScreen)
		if cfg.ExcludeCapture && !desktop.CanExcludeWindowsFromCapture(view) {
			s.report("当前系统不支持将窗口排除在截图和录屏之外")
		}
		var names []string
		for action := range cfg.HotKeys {
			names = append(names, action)
		}
		sort.Strings(names)
		for _, name := range names {
			action, key := name, cfg.HotKeys[name]
			registration := desktop.RegisterHotKey(app, key, func() { s.perform(action) })
			app.Effect(func() {
				switch registration.State() {
				case desktop.HotKeyTaken:
					s.report("快捷键已被占用：" + key)
				case desktop.HotKeyUnsupported:
					s.report("系统不支持此快捷键：" + key)
				}
			})
		}
	})
	view.Post(func() {
		if settings.StartMinimized && !settings.StartHidden {
			desktop.MinimizeWindow(view)
		}
		if settings.StartHidden && !s.tray.Visible() {
			s.showWindow()
			s.report("托盘暂不可用，已显示窗口")
		}
	})
	return s
}

func (s *desktopSession) report(message string) {
	if s != nil && s.actions.Report != nil {
		s.actions.Report(message)
	}
}

func (s *desktopSession) showWindow() {
	if s != nil {
		desktop.MainWindow(s.app).Focus()
	}
}

func (s *desktopSession) toggleWindow() {
	if s != nil {
		desktop.MainWindow(s.app).Toggle()
	}
}

func (s *desktopSession) setCoreState(running bool) {
	if s == nil {
		return
	}
	s.running = running
	s.tray.SetIcon(desktopTrayIcon(running), false)
	text := "Stillwind · 核心已停止"
	if running {
		text = "Stillwind · 核心运行中"
	}
	s.tray.SetTooltip(text)
	if s.actions.TransformMenu != nil {
		s.menu()
	}
}

func (s *desktopSession) perform(action string) {
	if s == nil {
		return
	}
	var fn func()
	switch action {
	case "window":
		fn = s.toggleWindow
	case "start":
		fn = s.actions.Start
	case "stop":
		fn = s.actions.Stop
	case "restart":
		fn = s.actions.Restart
	case "tun":
		fn = s.actions.TUN
	case "proxy":
		fn = s.actions.ToggleProxy
	case "fullscreen":
		fn = func() { desktop.ToggleFullScreen(s.view) }
	case "rule", "global", "direct":
		if s.actions.Mode != nil {
			fn = func() { s.actions.Mode(action) }
		}
	}
	if fn != nil {
		fn()
	}
}

func (s *desktopSession) menu() []core.MenuItem {
	items := []core.MenuItem{
		{Label: "显示 / 隐藏 Stillwind", OnSelect: s.toggleWindow},
		{Separator: true},
		{Label: "启动核心", Disabled: s.running || s.actions.Start == nil, OnSelect: s.actions.Start},
		{Label: "停止核心", Disabled: !s.running || s.actions.Stop == nil, OnSelect: s.actions.Stop},
		{Label: "重启核心", Disabled: !s.running || s.actions.Restart == nil, OnSelect: s.actions.Restart},
		{Label: "以 TUN 模式启动", Disabled: s.running || s.actions.TUN == nil, OnSelect: s.actions.TUN},
		{Label: "切换系统代理", Disabled: !s.running || s.actions.ToggleProxy == nil, OnSelect: s.actions.ToggleProxy},
	}
	var modes []core.MenuItem
	for _, pair := range [][2]string{{"rule", "规则模式"}, {"global", "全局模式"}, {"direct", "直连模式"}} {
		mode, label := pair[0], pair[1]
		modes = append(modes, core.MenuItem{Label: label, Disabled: !s.running || s.actions.Mode == nil,
			OnSelect: func() { s.perform(mode) }})
	}
	items = append(items, core.MenuItem{Label: "代理模式", Items: modes})
	if s.actions.Menu != nil {
		items = append(items, s.actions.Menu()...)
	}
	items = append(items, core.MenuItem{Separator: true},
		core.MenuItem{Label: "切换全屏", OnSelect: func() { s.perform("fullscreen") }},
		core.MenuItem{Label: "退出 Stillwind", OnSelect: func() { s.app.Quit() }})
	if s.actions.TransformMenu != nil {
		return s.actions.TransformMenu(items, map[string]any{"title": "Stillwind", "tooltip": s.trayText(), "running": s.running})
	}
	return items
}

func (s *desktopSession) trayText() string {
	if s.running {
		return "Stillwind · 核心运行中"
	}
	return "Stillwind · 核心已停止"
}

func (s *desktopSession) snapshot() desktopSettings {
	settings := s.settings.Get()
	settings.Frame, settings.Maximized = s.frame, s.maximized
	return settings
}

func (s *desktopSession) persist() {
	if !s.canPersist {
		return
	}
	path, err := desktopSettingsPath()
	if err == nil {
		err = writeJSON(path, s.snapshot())
	}
	if err != nil {
		s.report("无法保存桌面设置：" + err.Error())
	}
}

func (s *desktopSession) configure(text string) error {
	settings, err := parseDesktopSettings(text)
	if err != nil {
		return err
	}
	path, err := desktopSettingsPath()
	if err != nil {
		return err
	}
	if err := writeJSON(path, settings); err != nil {
		return err
	}
	s.canPersist = true
	if settings.Frame.Width > 0 {
		desktop.SetWindowFrame(s.view, nativeDesktopFrame(settings.Frame))
		s.frame = settings.Frame
	}
	desktop.SetMaximized(s.view, settings.Maximized)
	s.maximized = settings.Maximized
	s.settings.Set(settings)
	return nil
}

func (s *desktopSession) settingsJSON() string {
	if s == nil {
		return "{}"
	}
	data, _ := json.MarshalIndent(s.snapshot(), "", "  ")
	return string(data)
}

func (s *desktopSession) startupDelay() time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(s.settings.Get().StartupDelay) * time.Second
}

func (s *desktopSession) launchAtLogin(done func(bool)) {
	if s != nil {
		desktop.LaunchAtLogin(s.app, done)
	}
}

func (s *desktopSession) setLaunchAtLogin(on bool, done func(bool)) {
	if s != nil {
		desktop.SetLaunchAtLogin(s.app, on)
		desktop.LaunchAtLogin(s.app, done)
	}
}

func (s *desktopSession) requestAdministrator() error {
	if err := prepareDesktopElevation(); err != nil {
		return err
	}
	s.app.Quit()
	return nil
}

func desktopTrayIcon(running bool) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	ink := color.NRGBA{R: 96, G: 112, B: 128, A: 255}
	if running {
		ink = color.NRGBA{R: 28, G: 176, B: 124, A: 255}
	}
	for y := 3; y < 29; y++ {
		for x := 3; x < 29; x++ {
			dx, dy := x-16, y-16
			if dx*dx+dy*dy < 169 {
				img.SetNRGBA(x, y, ink)
			}
		}
	}
	for y := 8; y < 24; y++ {
		for x := 12; x < 20; x++ {
			if y < 11 || y > 20 || x < 15 {
				img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}
	var output bytes.Buffer
	_ = png.Encode(&output, img)
	return output.Bytes()
}

// Set the theme on the view scope before constructing controls. Existing NSGo
// controls follow SetTheme; labels should use tr when the view is rebuilt.
func applyNativeAppearance(cx *core.Scope, settings nativeSettings) error {
	appearance := core.AppearanceSystem
	switch settings.Appearance {
	case "light":
		appearance = core.AppearanceLight
	case "dark":
		appearance = core.AppearanceDark
	}
	cx.SetAppearance(appearance)
	cx.SetFontScale(settings.FontScale)
	theme := core.DefaultTheme()
	theme.Sans = settings.Font
	var primary, secondary core.Color
	var err error
	if settings.PrimaryColor != "" {
		primary, err = core.ParseColor(settings.PrimaryColor)
		if err != nil {
			return err
		}
	}
	if settings.SecondaryColor != "" {
		secondary, err = core.ParseColor(settings.SecondaryColor)
		if err != nil {
			return err
		}
	}
	for _, palette := range []*core.Palette{&theme.Light, &theme.Dark} {
		if primary != 0 {
			palette.Accent = primary
			palette.AccentHover = core.RGB(0xffffff).Faded(.12).Over(primary)
			palette.AccentPressed = core.RGB(0x000000).Faded(.12).Over(primary)
			palette.AccentText = core.RGB(0xffffff)
			r, g, b, _ := primary.Components()
			if .2126*r+.7152*g+.0722*b > .65 {
				palette.AccentText = core.RGB(0x1f1f1f)
			}
			palette.Selection, palette.Focus = primary.Faded(.24), primary.Faded(.65)
		}
		if secondary != 0 {
			palette.SetColor("secondary", secondary)
			palette.Focus = secondary.Faded(.65)
		}
	}
	cx.SetTheme(theme)
	return nil
}

func openNativeDataDir(cx *core.Scope, done func(bool)) error {
	address, err := nativeDataDirURL()
	if err != nil {
		return err
	}
	cx.OpenURL(address, done)
	return nil
}
